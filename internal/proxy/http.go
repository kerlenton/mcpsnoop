package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kerlenton/mcpsnoop/internal/jsonwire"
)

// HTTPConfig configures a transparent MCP streamable-HTTP proxy run.
type HTTPConfig struct {
	// Listen is the address mcpsnoop serves on, e.g. ":7000".
	Listen string
	// Target is the real MCP server endpoint, e.g. "http://localhost:3000/mcp".
	Target string
	// Label identifies this server in the hub/TUI.
	Label string
	// SessionID uniquely identifies this proxy instance.
	SessionID string
	// Sink receives observed envelopes (best-effort). If nil, tracing is off.
	Sink Sink

	// stopGrace is how long the exchanges in flight get once ctx is done, and
	// then how long their handlers get to notice that what was left was closed.
	// Zero is httpStopGrace. A test shortens it.
	stopGrace time.Duration
}

// httpStopGrace is how long the exchanges in flight get once ctx is done. It
// was two seconds before it was named, and a stop that has to wait it out
// waits it out here.
const httpStopGrace = 2 * time.Second

// RunHTTP runs a reverse proxy in front of an MCP streamable-HTTP server,
// observing every JSON-RPC frame in both directions (plain JSON responses and
// text/event-stream SSE) while forwarding traffic transparently. It blocks
// until ctx is cancelled, then gives the exchanges in flight two seconds to
// finish. Whatever is still open at the end of that is closed from this side,
// the client's connection and the target's, and what a stream so cut had not
// sent is not recorded. Nothing reaches the sink after RunHTTP returns, and a
// stream mcpsnoop itself cut is not recorded as the client leaving it.
func RunHTTP(ctx context.Context, cfg HTTPConfig) error {
	// The sink is wrapped so the recording can be ended from here. The replay
	// serves NewHTTPHandler itself and tears its own server down, so it has
	// nothing to end.
	recording := &endedSink{Sink: cfg.Sink}
	if recording.Sink == nil {
		recording.Sink = NopSink()
	}
	cfg.Sink = recording
	handler, err := NewHTTPHandler(cfg)
	if err != nil {
		return err
	}
	inFlight := &countedHandler{Handler: handler}

	srv := &http.Server{Addr: cfg.Listen, Handler: inFlight}
	grace := cfg.stopGrace
	if grace <= 0 {
		grace = httpStopGrace
	}
	// serving ends when Serve returns for any reason, so the goroutine below
	// stops waiting on ctx for a listener that never came up.
	serving := make(chan struct{})
	shut := make(chan struct{})
	go func() {
		defer close(shut)
		select {
		case <-ctx.Done():
		case <-serving:
			return
		}
		// Background, since ctx is already done and the exchanges in flight need
		// its deadline to be one they can outlive.
		shutCtx, cancel := context.WithTimeout(context.Background(), grace)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()
	serveErr := srv.ListenAndServe()
	close(serving)
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		return serveErr
	}
	// Serve returns as soon as Shutdown has closed the listener. Shutdown itself
	// is still holding the door for the exchanges in flight, and that grace is
	// the whole of it: returning here let the caller close the sink under a
	// handler that was still recording, and a stream cut by that lost its tail
	// to a sink that had stopped counting.
	<-shut
	// Shutdown gives back with the exchanges done or with its time up, and on
	// the time up it leaves every connection as it found it. A stream the server
	// never ends, a subscription or a long call, then outlived RunHTTP on both
	// sides of the proxy. So what is left is closed from here. Close shuts the
	// sockets, which cancels what the handlers were waiting on, and they get the
	// same grace again to finish.
	recording.stopping.Store(true)
	_ = srv.Close()
	inFlight.wait(grace)
	// With the handlers done or given up on, the recording ends: a frame from
	// one that outlasted even that does not reach a sink the caller has closed.
	recording.ended.Store(true)
	return nil
}

// countedHandler is the proxy's handler with a count of the handlers running,
// which http.Server keeps to itself and Close does not wait for.
type countedHandler struct {
	http.Handler
	running sync.WaitGroup
}

func (h *countedHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.running.Add(1)
	defer h.running.Done()
	h.Handler.ServeHTTP(w, r)
}

// wait gives the handlers still running at most patience.
func (h *countedHandler) wait(patience time.Duration) {
	done := make(chan struct{})
	go func() {
		h.running.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(patience):
	}
}

// endedSink is the sink of one RunHTTP. Once stopping is set, mcpsnoop is
// closing what is left itself, and a handler that then reports the client
// leaving is reporting mcpsnoop's own doing. That frame is not passed on: the
// call it names reads as open when the capture ends, which is what it was.
// Once ended, nothing reaches the sink.
type endedSink struct {
	Sink
	stopping atomic.Bool
	ended    atomic.Bool
}

func (s *endedSink) Emit(e Envelope) {
	if s.ended.Load() || (e.Abandoned && s.stopping.Load()) {
		return
	}
	s.Sink.Emit(e)
}

// NewHTTPHandler is the recording reverse proxy RunHTTP serves, for a caller
// that serves it itself. A session replay over HTTP puts one in front of the
// server under test on a port of its own, so the capture it leaves is written by
// the same code that records a live session. cfg.Listen is not used.
func NewHTTPHandler(cfg HTTPConfig) (http.Handler, error) {
	if cfg.Target == "" {
		return nil, errors.New("proxy: empty target")
	}
	target, err := url.Parse(cfg.Target)
	if err != nil {
		return nil, err
	}
	sink := cfg.Sink
	if sink == nil {
		sink = NopSink()
	}
	return httpProxyHandler(target, newHTTPEmitter(cfg, sink)), nil
}

// mcpMethodHeader and mcpNameHeader are the SEP-2243 Streamable HTTP routing
// headers a client sets so a gateway can route without parsing the JSON-RPC body.
const (
	mcpMethodHeader          = "Mcp-Method"
	mcpNameHeader            = "Mcp-Name"
	mcpProtocolVersionHeader = "MCP-Protocol-Version"
)

// route carries the routing headers observed on a request, empty when the frame
// is a response or the client did not send them. batch marks a frame
// split out of a JSON-RPC batch array, which routing headers cannot address.
type route struct {
	method          string // Mcp-Method
	name            string // Mcp-Name
	protocolVersion string // MCP-Protocol-Version (request-scoped, not per operation)
	params          []MCPParamHeader
	batch           bool
	// conn identifies the client connection this frame was observed on. One proxy
	// process carries every client that connects to it, and JSON-RPC id
	// uniqueness is scoped to the sender rather than to the wire, so two
	// conforming clients both starting at id 1 collided in one id space.
	conn string
	// exchange numbers the HTTP request this frame belongs to. See
	// Envelope.Exchange.
	exchange uint64
	// undelivered marks the proxy's own 502 for a request that never reached the
	// target. See Envelope.Undelivered.
	undelivered bool
	// abandoned marks the client leaving the exchange before its answer. See
	// Envelope.Abandoned.
	abandoned bool
	truncated bool   // the observed copy was cut at the frame-size cap
	status    int    // HTTP status of the response carrying this frame
	challenge string // WWW-Authenticate on that response
	// headers are the spec-mandated transport headers of this frame. A pointer so
	// a frame mcpsnoop captured with none is distinguishable from a log written
	// before it recorded them at all.
	headers *TransportHeaders
	// trace is the request's W3C trace context headers, nil when it sent none.
	trace *TraceContext
}

// wwwAuthenticateHeader carries the challenge on a 401. It is kept verbatim
// because it names the auth scheme and, under the MCP authorization spec, the
// resource metadata URL a client is meant to follow next.
const wwwAuthenticateHeader = "WWW-Authenticate"

// newHTTPEmitter returns an emit function bound to a session and sink.
func newHTTPEmitter(cfg HTTPConfig, sink Sink) func(Direction, []byte, route) {
	// The lock is held across the emit, not just the increment, the same way
	// RunStdio holds one. An atomic counter makes every Seq distinct but says
	// nothing about the order they reach the sink in, and two concurrent requests
	// arriving as 6 then 5 make the store's gap detector infer a dropped frame:
	// it advances lastSeq to 6, counts five missing, and then ignores 5 entirely
	// because it is no longer greater. A capture that lost nothing then fails
	// check --fail-on incomplete.
	var (
		seqMu    sync.Mutex
		seq      uint64
		metaSent bool
	)
	// The meta frame is built once here and emitted on the first observed frame
	// rather than at startup, so a proxy nobody has called yet leaves a zero-byte
	// log. ResolveSessionPath skips those on purpose: a bare check or export means
	// the last real capture, and a listener started an hour ago and never used is
	// the newest file in the directory. Emitting eagerly would put one line in it
	// and walk straight back into the bug that skip exists for.
	//
	// jsonwire, because this and RunStdio's copy are the only Envelope.Raw the
	// proxy builds instead of copying, and a target containing & would otherwise be
	// the one escaped frame in an otherwise verbatim log.
	metaRaw, metaErr := jsonwire.Marshal(SessionMeta{Target: EndpointForLog(cfg.Target)})
	return func(dir Direction, body []byte, r route) {
		raw, text := splitObserved(body)
		env := Envelope{
			SessionID:          cfg.SessionID,
			ServerLabel:        cfg.Label,
			TS:                 time.Now(),
			Direction:          dir,
			Transport:          TransportHTTP,
			Text:               text,
			MCPMethod:          r.method,
			MCPName:            r.name,
			MCPProtocolVersion: r.protocolVersion,
			MCPParamHeaders:    slices.Clone(r.params),
			Batch:              r.batch,
			ConnID:             r.conn,
			Exchange:           r.exchange,
			Undelivered:        r.undelivered,
			Abandoned:          r.abandoned,
			Truncated:          r.truncated,
			Status:             r.status,
			AuthChallenge:      r.challenge,
			TransportHeaders:   r.headers,
			TraceContext:       r.trace,
		}
		if raw != nil {
			env.Raw = append([]byte(nil), raw...)
		}
		seqMu.Lock()
		defer seqMu.Unlock()
		// Under the same lock as the frame it precedes, so the meta reaches the sink
		// first and takes seq 1 with no window for a second goroutine to claim it.
		// Its timestamp is the frame's own, since the frame read the clock before
		// taking the lock and a later reading here would order seq 1 after seq 2.
		if !metaSent {
			metaSent = true
			if metaErr == nil {
				seq++
				sink.Emit(Envelope{
					SessionID:   cfg.SessionID,
					ServerLabel: cfg.Label,
					Seq:         seq,
					TS:          env.TS,
					Direction:   DirectionMeta,
					Transport:   TransportHTTP,
					Raw:         metaRaw,
				})
			}
		}
		seq++
		env.Seq = seq
		sink.Emit(env)
	}
}

func mcpParamHeaders(header http.Header) []MCPParamHeader {
	var params []MCPParamHeader
	for name, values := range header {
		if !strings.HasPrefix(strings.ToLower(name), "mcp-param-") {
			continue
		}
		for _, value := range values {
			params = append(params, MCPParamHeader{Name: name, Value: value})
		}
	}
	slices.SortStableFunc(params, func(a, b MCPParamHeader) int {
		if n := strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); n != 0 {
			return n
		}
		return strings.Compare(a.Name, b.Name)
	})
	return params
}

// bodyTap forwards an HTTP body verbatim while copying at most cap bytes for
// observation, so a huge upload or response is never held whole in memory. When
// the body runs past cap the extra bytes still forward, but the observed copy is
// flagged truncated. onDone fires exactly once, on EOF or Close, with the copy.
type bodyTap struct {
	rc     io.ReadCloser
	cap    int
	onDone func(observed []byte, truncated, complete bool)

	// readMu is held across every read of rc, so Close reading a body nobody has
	// started on can never run beside a reader. Close only ever tries it, since a
	// reader can sit in Read for as long as the client takes to send.
	readMu sync.Mutex
	// net/http may Close a request body from a goroutine other than the one
	// reading it (e.g. on cancellation), so the buffer and flags are guarded.
	mu      sync.Mutex
	buf     bytes.Buffer
	cut     bool
	done    bool
	started bool // some read of rc has begun
	// ended says rc reached its end, after which a read answers EOF itself. The
	// transport reads a body of known length once more after its last byte, to
	// check nothing follows, and by then the target may have answered and the
	// reverse proxy written the answer's header, which is when net/http closes
	// the request body under its handler. That read then failed, the transport
	// took the failure for a broken connection and closed it, and an answer
	// still streaming on it was cut off mid-way.
	ended bool
}

func newBodyTap(rc io.ReadCloser, cap int, onDone func(observed []byte, truncated, complete bool)) *bodyTap {
	return &bodyTap{rc: rc, cap: cap, onDone: onDone}
}

func (t *bodyTap) Read(p []byte) (int, error) {
	t.readMu.Lock()
	defer t.readMu.Unlock()
	return t.read(p)
}

// read is Read for a caller already holding readMu.
func (t *bodyTap) read(p []byte) (int, error) {
	t.mu.Lock()
	t.started = true
	ended := t.ended
	t.mu.Unlock()
	if ended {
		return 0, io.EOF
	}
	n, err := t.rc.Read(p)
	if errors.Is(err, io.EOF) {
		t.mu.Lock()
		t.ended = true
		t.mu.Unlock()
	}
	if n > 0 {
		t.mu.Lock()
		if room := t.cap - t.buf.Len(); room <= 0 {
			t.cut = true
		} else if n > room {
			t.buf.Write(p[:room])
			t.cut = true
		} else {
			t.buf.Write(p[:n])
		}
		t.mu.Unlock()
	}
	if err != nil { // EOF or a read error both end the body
		t.finish()
	}
	return n, err
}

func (t *bodyTap) Close() error {
	// A transport that gives up before sending, a target that refused the
	// connection say, closes the body without reading it. The client still sent
	// the request, so the copy is read before letting go, as far as the cap, or
	// the 502 that follows answers a request nobody can see.
	//
	// Only a body no read has begun on, and only when no reader holds it. A Close
	// racing a reader, which net/http does on cancellation, leaves the copy to that
	// reader. Waiting for it instead could wait as long as the client takes to
	// send, and reading beside it would split the bytes between the two.
	if t.readMu.TryLock() {
		t.mu.Lock()
		unread := !t.started && !t.done
		t.mu.Unlock()
		if unread {
			_, _ = io.Copy(io.Discard, io.LimitReader(readerFunc(t.read), int64(t.cap)+1))
		}
		t.readMu.Unlock()
	}
	t.finish()
	return t.rc.Close()
}

// readerFunc adapts a read function to io.Reader.
type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// finish delivers the observed copy exactly once, on EOF, a read error, or Close,
// whichever comes first. The snapshot is taken under the lock so it is never read
// while Read is writing, but onDone runs outside the lock since it emits into the
// sink and must not hold the tap.
func (t *bodyTap) finish() {
	t.mu.Lock()
	if t.done {
		t.mu.Unlock()
		return
	}
	t.done = true
	observed := append([]byte(nil), t.buf.Bytes()...)
	truncated := t.cut
	// complete says the body ran to its end. One a reader abandoned or lost
	// midway holds a fragment of whatever frame was being sent, and the caller
	// decides whether that fragment is a frame anybody was sent.
	complete := t.ended
	t.mu.Unlock()
	t.onDone(observed, truncated, complete)
}

// observeBody emits the observed copy of a body. A truncated copy is incomplete,
// so it is emitted as one flagged frame rather than split and parsed as if whole.
func observeBody(emit func(Direction, []byte, route), dir Direction, observed []byte, truncated bool, rt route) {
	if truncated {
		rt.truncated = true
		emit(dir, observed, rt)
		return
	}
	// A response with an empty body still says something, and until now it said
	// it to nobody: emitFrames returns early on empty, so a 401 challenge and the
	// 202 that acknowledges a notification produced no envelope at all. Emit one
	// frame carrying just the status. Gated on the status being set, which is
	// true only for responses, so an empty request body stays silent.
	if rt.status != 0 && len(bytes.TrimSpace(observed)) == 0 {
		emit(dir, nil, rt)
		return
	}
	emitFrames(emit, dir, observed, rt)
}

// appendForwardedFor reproduces what a Director-based ReverseProxy did on its
// own: add this hop to the client's X-Forwarded-For chain rather than replace
// it. Rewrite strips the inbound value before it is called, so without this the
// target would stop seeing where a request came from.
func appendForwardedFor(r *httputil.ProxyRequest) {
	hop, _, err := net.SplitHostPort(r.In.RemoteAddr)
	if err != nil {
		return // no address to add, which is not a reason to invent one
	}
	if prior := r.In.Header.Values("X-Forwarded-For"); len(prior) > 0 {
		hop = strings.Join(prior, ", ") + ", " + hop
	}
	r.Out.Header.Set("X-Forwarded-For", hop)
}

// joinChallenges keeps every WWW-Authenticate line a response carried. Get
// returns only the first, so a server offering Bearer alongside DPoP lost half
// of what it said, on the one response header this proxy keeps verbatim because
// a 401 without it is a dead end. RFC 9110 makes several field lines equivalent
// to one comma-joined line, so a reader parses the join exactly as it would have
// parsed the lines.
func joinChallenges(values []string) string {
	return strings.Join(values, ", ")
}

// httpProxyHandler builds the reverse-proxy handler that taps request and
// response bodies. Exposed (unexported) for testing with httptest.
func httpProxyHandler(target *url.URL, emit func(Direction, []byte, route)) http.Handler {
	rp := &httputil.ReverseProxy{
		// Rewrite rather than the deprecated Director, and deliberately not
		// SetXForwarded. This proxy sits in the real data path, so a migration off
		// a deprecated hook has to leave the target seeing exactly what it saw
		// before. Rewrite's own defaults do not: it strips the client's
		// X-Forwarded-* headers, and SetXForwarded would replace the forwarding
		// chain with this one hop and invent an X-Forwarded-Host and
		// X-Forwarded-Proto the target never used to receive.
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme = target.Scheme
			r.Out.URL.Host = target.Host
			r.Out.Host = target.Host
			if target.Path != "" && target.Path != "/" {
				r.Out.URL.Path = target.Path
			}
			// Rewrite drops query parameters net/url cannot parse. Dropping part of
			// a request is the one thing a transparent proxy must not do, so the
			// query the client wrote is put back verbatim.
			r.Out.URL.RawQuery = r.In.URL.RawQuery
			// mcpsnoop has to read the response body to observe it, so it must not
			// arrive compressed. Force identity rather than let the client's gzip
			// preference reach the target and turn every observed frame into noise.
			// identity is always acceptable to the client.
			r.Out.Header.Set("Accept-Encoding", "identity")
			appendForwardedFor(r)
			// The routing headers are not hop-by-hop, so the reverse proxy forwards
			// them to the target verbatim; nothing here touches them.
		},
		ModifyResponse: func(resp *http.Response) error {
			// The status and the challenge ride every frame observed on this
			// response, so the transport layer is visible even when the body is not.
			rt := route{
				status:    resp.StatusCode,
				challenge: joinChallenges(resp.Header.Values(wwwAuthenticateHeader)),
				// Read a few lines below to pick the SSE branch, and until now
				// discarded afterwards, so nothing could check the rule it decides.
				headers: &TransportHeaders{ContentType: resp.Header.Get("Content-Type")},
			}
			var st *exchangeState
			if resp.Request != nil {
				rt.conn = resp.Request.RemoteAddr
				rt.exchange = exchangeOf(resp.Request)
				st = exchangeStateOf(resp.Request)
			}
			stream := strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream")
			if !stream {
				// A body that is not a stream is the whole answer, or a failure in its
				// place, so the server is done with the request whatever the client
				// does with the body.
				st.answer()
			}
			// Defensive fallback. If the target ignored the identity request and
			// still compressed the body, skip observation rather than push binary
			// into a frame. Forwarding is untouched, the client gets the original body.
			if enc := resp.Header.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "identity") {
				return nil
			}
			// The request the proxy sent, whose context ends when the client's does or
			// when mcpsnoop shuts down, and at no other time. It is how a stream the
			// client cut is told from one the target lost.
			outbound := resp.Request
			clientLeft := func() bool {
				return outbound != nil && outbound.Context().Err() != nil
			}
			if stream {
				// Streaming case, tap SSE data frames as bytes flow to the client. The
				// answer is one event among them, and until it passes the request is
				// still open, which is what the client closing the stream ends.
				watched := st.watch(emit)
				tap := newSSETap(resp.Body, maxFrameBytes, func(data []byte, truncated, complete bool) {
					// An event the client cut off in the middle never reached it as one,
					// so it is not a frame the server sent. Recorded anyway, the fragment
					// read as an invalid frame on the protocol channel, which is a
					// warning, and a warning fails a default check on a session that was
					// clean. The departure is what describes this exchange, and the
					// handler records that below. A stream the target lost mid-event is
					// the server's doing and is recorded as it always was.
					if !complete && clientLeft() {
						return
					}
					r := rt
					if truncated {
						// A cut event is a fragment, so it is emitted whole and flagged
						// rather than split and parsed as if complete. emit routes it
						// through splitObserved, which puts a fragment in Text: Raw is a
						// json.RawMessage and an invalid one makes the envelope fail to
						// marshal in the sinks.
						r.truncated = true
						watched(ServerToClient, data, r)
						return
					}
					emitFrames(watched, ServerToClient, data, r)
				})
				tap.onCut = st.cut
				resp.Body = tap
				return nil
			}
			// Plain JSON case. Stream the body through a tap that copies at most
			// maxFrameBytes for observation, so it is never buffered whole. The body
			// passes through unchanged, so Content-Length stays correct with no rewrite.
			resp.Body = newBodyTap(resp.Body, maxFrameBytes, func(observed []byte, truncated, complete bool) {
				if !complete && clientLeft() && len(observed) > 0 {
					// Same as an event above: the client left inside the body, so it
					// never got this frame. The status still did reach it, and a status
					// with no message of its own is worth a frame on its own.
					observeBody(emit, ServerToClient, nil, false, rt)
					return
				}
				observeBody(emit, ServerToClient, observed, truncated, rt)
			})
			return nil
		},
		// A target that refuses the connection, times out, or speaks garbage never
		// reaches ModifyResponse: the reverse proxy synthesises a 502 and writes it
		// straight to the client. Pointing mcpsnoop at the wrong port is a common
		// first mistake, and an empty screen is the worst possible answer to it.
		ErrorHandler: func(w http.ResponseWriter, req *http.Request, err error) {
			// A cancelled context means the client went away or mcpsnoop is shutting
			// down, not that the target failed. ReverseProxy routes both through here
			// because a cancelled request context surfaces as a RoundTrip error, and
			// srv.Shutdown cancels whatever is still in flight. Inventing a 502 out of
			// a normal disconnect would count an error and fail a check run on a clean
			// session, which is the failure mode this whole change exists to avoid.
			// A deadline is not excluded: a target that timed out did fail.
			if !errors.Is(err, context.Canceled) {
				// A dial that failed means the request never left mcpsnoop, so the target
				// cannot have run it. Anything later, a timeout or garbage back, may have
				// reached it.
				var dial *net.OpError
				undelivered := errors.As(err, &dial) && dial.Op == "dial"
				exchangeStateOf(req).answer()
				emit(ServerToClient, nil, route{status: http.StatusBadGateway, conn: req.RemoteAddr,
					exchange: exchangeOf(req), undelivered: undelivered})
			}
			w.WriteHeader(http.StatusBadGateway)
		},
	}

	var exchanges atomic.Uint64
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Numbered before anything is observed and carried on the context, which the
		// reverse proxy hands to both the outgoing request and the error handler, so
		// the request and whatever comes back for it share one number.
		exchange := exchanges.Add(1)
		st := &exchangeState{}
		ctx := context.WithValue(r.Context(), exchangeKey{}, exchange)
		r = r.WithContext(context.WithValue(ctx, exchangeStateKey{}, st))
		if r.Body != nil && r.Method == http.MethodPost {
			rt := route{
				exchange:        exchange,
				method:          r.Header.Get(mcpMethodHeader),
				name:            r.Header.Get(mcpNameHeader),
				protocolVersion: r.Header.Get(mcpProtocolVersionHeader),
				headers: &TransportHeaders{
					Accept:      r.Header.Get("Accept"),
					ContentType: r.Header.Get("Content-Type"),
					Origin:      r.Header.Get("Origin"),
				},
				params: mcpParamHeaders(r.Header),
				conn:   r.RemoteAddr,
				trace:  traceContextOf(r.Header),
			}
			// Same streaming tap for the request body, so a large upload is forwarded
			// without being held in memory whole. A client that leaves before it has
			// sent the whole request leaves a fragment that no server read as a
			// frame, so the fragment is not recorded as one.
			watched := st.watch(emit)
			r.Body = newBodyTap(r.Body, maxFrameBytes, func(observed []byte, truncated, complete bool) {
				if !complete && r.Context().Err() != nil {
					return
				}
				observeBody(watched, ClientToServer, observed, truncated, rt)
			})
		}
		// The request context ends when the client's connection does, and a stream
		// the client stopped reading ends without the server ending it. Either way
		// before the answer, the client gave up on the request, which is recorded
		// since nothing on the wire says so otherwise. Deferred, because a stream
		// cut short makes the reverse proxy abort the handler with a panic.
		defer func() {
			if st.abandoned(r.Context().Err() != nil) {
				emit(ClientToServer, nil, route{exchange: exchange, conn: r.RemoteAddr, abandoned: true,
					protocolVersion: r.Header.Get(mcpProtocolVersionHeader)})
			}
		}()
		rp.ServeHTTP(w, r)
	})
}

// exchangeState is what one exchange has shown so far, enough to tell a client
// that gave up on its request from one that was answered and then went away.
type exchangeState struct {
	mu       sync.Mutex
	request  bool // the POST carried a JSON-RPC request
	answered bool // its answer, or a failure in its place, came back
	cutShort bool // the stream carrying the answer ended without the server ending it
}

// exchangeStateKey carries an exchange's state on its request context.
type exchangeStateKey struct{}

// exchangeStateOf returns the state the handler keeps for r's exchange, nil for
// a request that never passed through it. Every method takes a nil state.
func exchangeStateOf(r *http.Request) *exchangeState {
	st, _ := r.Context().Value(exchangeStateKey{}).(*exchangeState)
	return st
}

// watch wraps emit so the exchange learns from each frame it passes whether the
// client sent a request and whether its answer came back.
func (st *exchangeState) watch(emit func(Direction, []byte, route)) func(Direction, []byte, route) {
	if st == nil {
		return emit
	}
	return func(dir Direction, body []byte, rt route) {
		if msg, ok := ParseRPC(body); ok {
			st.mu.Lock()
			switch {
			case dir == ClientToServer && msg.Method != "" && len(msg.ID) > 0:
				st.request = true
			case dir == ServerToClient && msg.IsResponse():
				st.answered = true
			}
			st.mu.Unlock()
		}
		emit(dir, body, rt)
	}
}

func (st *exchangeState) answer() {
	if st == nil {
		return
	}
	st.mu.Lock()
	st.answered = true
	st.mu.Unlock()
}

func (st *exchangeState) cut() {
	if st == nil {
		return
	}
	st.mu.Lock()
	st.cutShort = true
	st.mu.Unlock()
}

// abandoned reports whether the client left before its request was answered.
func (st *exchangeState) abandoned(clientGone bool) bool {
	if st == nil {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.request && !st.answered && (clientGone || st.cutShort)
}

// traceContextOf reads a request's W3C trace context headers as sent. Both are
// kept verbatim and judged by whoever reads them, since a proxy that dropped a
// malformed one would hide the very thing a reader might be chasing.
func traceContextOf(header http.Header) *TraceContext {
	tc := TraceContext{Traceparent: header.Get("Traceparent"), Tracestate: strings.Join(header.Values("Tracestate"), ",")}
	if tc.Traceparent == "" && tc.Tracestate == "" {
		return nil
	}
	return &tc
}

// exchangeKey carries an exchange's number on its request context.
type exchangeKey struct{}

// exchangeOf returns the number the handler gave the exchange r belongs to, or
// zero for a request that never passed through it.
func exchangeOf(r *http.Request) uint64 {
	exchange, _ := r.Context().Value(exchangeKey{}).(uint64)
	return exchange
}

// emitFrames emits one envelope per JSON-RPC message in body, splitting a batch
// array into its elements. A request's routing headers describe a single
// operation, so they cannot be copied onto every batch element (that would
// fabricate a method mismatch on all but the matching one). Instead each element
// is flagged as batched and the routing headers ride only the first, letting the
// store surface a single "invalid on a batch" warning rather than per-element
// noise. The protocol version is request-scoped, so it rides every element.
func emitFrames(emit func(Direction, []byte, route), dir Direction, body []byte, rt route) {
	b := bytes.TrimSpace(body)
	if len(b) == 0 {
		return
	}
	if b[0] == '[' {
		var arr []json.RawMessage
		if json.Unmarshal(b, &arr) == nil {
			for i, m := range arr {
				// The status and the challenge belong to the response as a whole, not
				// to one operation in it, so unlike the routing headers they ride every
				// element. Dropping them here would make a batched response the one
				// place the transport layer went missing again.
				// The trace context describes the HTTP request, so like the protocol
				// version it is true of every element the request carried.
				er := route{batch: true, protocolVersion: rt.protocolVersion, status: rt.status,
					challenge: rt.challenge, conn: rt.conn, exchange: rt.exchange, trace: rt.trace}
				if i == 0 {
					er.method, er.name, er.params = rt.method, rt.name, rt.params
				}
				emit(dir, m, er)
			}
			return
		}
	}
	emit(dir, b, rt)
}

// sseTap passes SSE bytes through unchanged while extracting each event's
// `data:` payload (one JSON-RPC message per event) for observation.
//
// cap bounds what is kept, never what is forwarded, and it bounds two distinct
// pathologies with one number: a server that never sends a newline, which would
// grow lineBuf, and a stream that never sends its terminating blank line, which
// would grow dataBuf. Either cut sets truncated, so a fragment is reported as
// short rather than read as a corrupted frame.
type sseTap struct {
	rc        io.ReadCloser
	cap       int
	onData    func(data []byte, truncated, complete bool)
	lineBuf   bytes.Buffer
	dataBuf   bytes.Buffer
	truncated bool
	// ended says the server ended the stream, and onCut, when set, hears about a
	// stream closed before that, which is the client or mcpsnoop letting go.
	ended bool
	onCut func()
}

func newSSETap(rc io.ReadCloser, cap int, onData func(data []byte, truncated, complete bool)) *sseTap {
	return &sseTap{rc: rc, cap: cap, onData: onData}
}

func (t *sseTap) Read(p []byte) (int, error) {
	n, err := t.rc.Read(p)
	if n > 0 {
		t.feed(p[:n])
	}
	if errors.Is(err, io.EOF) {
		t.ended = true
	}
	return n, err
}

func (t *sseTap) feed(b []byte) {
	for _, c := range b {
		switch c {
		case '\n':
			t.line(t.lineBuf.Bytes())
			t.lineBuf.Reset()
		case '\r':
			// ignore
		default:
			// Cap the observed line so a server that never sends a newline cannot
			// grow this buffer without bound. Forwarding is unaffected.
			if t.lineBuf.Len() < t.cap {
				t.lineBuf.WriteByte(c)
			} else {
				t.truncated = true
			}
		}
	}
}

func (t *sseTap) line(l []byte) {
	if len(l) == 0 { // blank line ends an event
		if t.dataBuf.Len() > 0 {
			t.onData(append([]byte(nil), t.dataBuf.Bytes()...), t.truncated, true)
			t.dataBuf.Reset()
			t.truncated = false
		}
		return
	}
	if rest, ok := bytes.CutPrefix(l, []byte("data:")); ok {
		// Trim the optional single space before measuring, so the cap bounds the
		// payload rather than the payload plus SSE framing.
		rest = bytes.TrimPrefix(rest, []byte(" "))
		room := t.cap - t.dataBuf.Len()
		if room <= 0 {
			t.truncated = true
			return
		}
		if t.dataBuf.Len() > 0 {
			// A multi-line event joins its data fields with a newline, and that
			// newline counts against the cap like any other kept byte.
			t.dataBuf.WriteByte('\n')
			room--
		}
		if len(rest) > room {
			t.dataBuf.Write(rest[:room])
			t.truncated = true
			return
		}
		t.dataBuf.Write(rest)
	}
	// other SSE fields (event:, id:, retry:) are ignored
}

func (t *sseTap) Close() error {
	// flush any trailing partial event
	if t.lineBuf.Len() > 0 {
		t.line(t.lineBuf.Bytes())
		t.lineBuf.Reset()
	}
	if t.dataBuf.Len() > 0 {
		// The stream stopped short of the blank line that ends an event, so the
		// client never dispatched it, whatever cut the stream. complete says so.
		t.onData(append([]byte(nil), t.dataBuf.Bytes()...), t.truncated, t.ended)
		t.dataBuf.Reset()
		t.truncated = false
	}
	if !t.ended && t.onCut != nil {
		t.onCut()
	}
	return t.rc.Close()
}
