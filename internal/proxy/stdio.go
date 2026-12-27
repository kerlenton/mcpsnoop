package proxy

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/kerlenton/mcpsnoop/internal/jsonwire"
)

// http2Preface is the 24 bytes a client writes to start HTTP/2 on a connection
// (RFC 9113, section 3.4). On a stdio server's stdin they are due at two points
// only, the first byte of the stream and the byte after the client's first
// request, and they start the framing of the 2027-03-30 revision of MCP. From
// there on both pipes carry HTTP/2 frames and no more newline-delimited
// JSON-RPC.
const http2Preface = "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"

// http2SwitchNotice says on stderr what the switch means for the recording.
const http2SwitchNotice = "mcpsnoop: the client switched this stdio connection to HTTP/2, the framing of MCP 2027-03-30. mcpsnoop forwards it unchanged but does not decode it, so nothing after this point is recorded."

// switchWatch is the HTTP/2 switch of one stdio session, shared by its two
// protocol pumps. Only the client can start it, so only the pump that reads the
// client looks for the preface. Both stop decoding at it, since the server
// answers in frames from its first byte back. A nil one never switches.
type switchWatch struct {
	http2 atomic.Bool
}

func (w *switchWatch) switched() bool { return w != nil && w.http2.Load() }

func (w *switchWatch) start() { w.http2.Store(true) }

func cwd() string {
	d, _ := os.Getwd()
	return d
}

// StdioConfig configures a transparent stdio proxy run.
type StdioConfig struct {
	// Command is the wrapped server command and its arguments, e.g.
	// {"node", "build/index.js"}.
	Command []string
	// Label identifies this server in the hub/TUI.
	Label string
	// SessionID uniquely identifies this proxy process instance.
	SessionID string
	// Sink receives observed envelopes (best-effort). If nil, tracing is off.
	Sink Sink

	// In/Out/Err default to the process's os.Stdin/os.Stdout/os.Stderr. They are
	// exposed for testing.
	In  io.Reader
	Out io.Writer
	Err io.Writer
}

// maxFrameBytes caps a single JSON-RPC line we will buffer while peeking. The
// data path itself is unbounded (we stream in chunks), this only bounds the
// copy we hand to the Sink so a pathological line can't blow up memory.
//
// The taps take their cap as an argument rather than reading this directly, so a
// test can exercise the truncation path without a global to mutate. newBodyTap
// already worked that way; pumpFrames and sseTap now match it.
const maxFrameBytes = 16 << 20 // 16 MiB

// stopGrace is how long the server gets to shut down between the SIGTERM that
// passes a stop on and the kill. The TypeScript and Python SDKs kill the
// wrapper 2 seconds after their own SIGTERM, so it has to be shorter than that,
// or a server that ignores the signal would outlive the wrapper.
const stopGrace = time.Second

// StdioResult is how a stdio run ended.
type StdioResult struct {
	// ExitCode is the server's own exit code, -1 when a signal ended it.
	ExitCode int
	// Unrecorded is how many frames the pumps read and the run ended without
	// recording. Only a stop leaves any, and Unrecorded says so rather than
	// letting a capture that is short read as whole.
	Unrecorded int
}

// RunStdio spawns the wrapped server and proxies stdio transparently between the
// client (our stdin/stdout) and the server, observing every newline-delimited
// JSON-RPC frame. It returns the server's exit code and any startup error.
//
// Cancelling ctx stops the server with a SIGTERM, and with a kill once stopGrace
// has passed.
//
// The shutdown contract. Without a stop the run ends when the server has closed
// its stdout and stderr and every frame read from them has reached the sink. A
// stop bounds that. The server gets stopGrace to exit and close its pipes by
// itself, after which this side of them is closed and the pumps get stopGrace
// again. A pump still running then is held by the writer it forwards to, and
// nothing here can interrupt a writer or wait it out, so the run ends without
// it. The frame it had read is not in the capture and counts in Unrecorded,
// and nothing the pumps settle after the return reaches the sink, so a caller
// can close it and read a drop count that is final. What the server wrote past
// the moment its pipes were closed is not captured at all.
//
// Transparency contract. Bytes are forwarded verbatim and ordering is preserved,
// observation is best-effort and never blocks or alters the data path.
func RunStdio(ctx context.Context, cfg StdioConfig) (StdioResult, error) {
	if len(cfg.Command) == 0 {
		return StdioResult{ExitCode: 1}, errors.New("proxy: empty command")
	}
	in := orReader(cfg.In, os.Stdin)
	out := orWriter(cfg.Out, os.Stdout)
	// The server's stderr and the notice for an HTTP/2 switch reach errOut from two
	// goroutines, so the two take turns. An os.File needs no such help and the
	// buffer of a test does.
	errOut := &syncWriter{Writer: orWriter(cfg.Err, os.Stderr)}
	sink := cfg.Sink
	if sink == nil {
		sink = NopSink()
	}

	cmd := exec.CommandContext(ctx, cfg.Command[0], cfg.Command[1:]...)
	cmd.Env = os.Environ()
	cmd.Cancel = func() error {
		// Windows can send no signal but the kill, so it gets that at once.
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = stopGrace

	srvStdin, err := cmd.StdinPipe()
	if err != nil {
		return StdioResult{ExitCode: 1}, err
	}
	srvStdout, err := cmd.StdoutPipe()
	if err != nil {
		return StdioResult{ExitCode: 1}, err
	}
	srvStderr, err := cmd.StderrPipe()
	if err != nil {
		return StdioResult{ExitCode: 1}, err
	}

	if err := cmd.Start(); err != nil {
		return StdioResult{ExitCode: 1}, err
	}

	// rec numbers every frame and hands it to the sink under one lock, in the
	// order the frames were read rather than the order they were observed. Three
	// pumps record at once, the client, the server and stderr, and an atomic
	// counter only makes each number unique, not the order they reach the sink in.
	// The store infers a dropped frame from a forward jump in Seq, so a pair that
	// arrived swapped was counted as loss on a capture that had lost nothing, and
	// that invented figure reached check --fail-on incomplete, the JSON export,
	// the HAR comment, the OTLP attributes and the TUI banner alike.
	rec := newRecorder(sink)
	frame := func(dir Direction, raw []byte, text string, truncated bool) *Envelope {
		env := &Envelope{
			SessionID:   cfg.SessionID,
			ServerLabel: cfg.Label,
			Direction:   dir,
			Transport:   TransportStdio,
			Truncated:   truncated,
			Text:        text,
		}
		if raw != nil {
			// Copy, because the underlying buffer is reused by the next read.
			env.Raw = append([]byte(nil), raw...)
		}
		return env
	}

	// observe routes a framed protocol line to Raw when it is valid JSON, or to
	// Text otherwise, so a stray non-JSON line still reaches the hub instead of
	// failing to encode. Forwarding is unaffected, the bytes are already written
	// downstream before observe runs.
	//
	// A truncated line takes the same route, and must: it is a fragment, so it is
	// never valid JSON, and Envelope.Raw is a json.RawMessage that both sinks
	// encode with encoding/json. Putting a fragment there makes the envelope fail
	// to marshal, and the sinks answer that differently but both badly. AsyncSink
	// discards the write, so the frame never reaches the trace file; SocketSink
	// reads the error as the hub having gone away and drops the connection. The
	// flag is what says the copy is short; splitObserved decides where the bytes
	// go.
	observe := func(dir Direction) func(place, []byte, bool) {
		return func(p place, line []byte, truncated bool) {
			raw, text := splitObserved(line)
			rec.fill(p, frame(dir, raw, text, truncated))
		}
	}

	// Emit the session meta first (seq 1) so the hub can replay this server.
	// jsonwire: this is the one Envelope.Raw the proxy builds rather than copies,
	// and a command or cwd containing & would otherwise be the only escaped frame
	// in an otherwise verbatim log.
	if meta, mErr := jsonwire.Marshal(SessionMeta{Command: cfg.Command, CWD: cwd()}); mErr == nil {
		rec.fill(rec.take(), frame(DirectionMeta, meta, "", false))
	}

	// client -> server. Deliberately NOT awaited below. This pump blocks reading the
	// client's stdin, which stays open as long as the client is alive, so if the
	// server exits on its own this read never returns. Waiting on it would hang
	// cmd.Wait and the exit code would never be reported. We wait only on the two
	// server-side pumps, which end when the server closes its stdout/stderr (i.e.
	// when it exits). The detached write racing cmd.Wait closing the pipe is safe.
	// os.File is internally locked and the write just returns an error, ending the
	// pump. The process exits right after RunStdio returns anyway.
	//
	// Both protocol pumps share the switch to HTTP/2. The client's pump is the one
	// that can see it start, and it answers with one frame that says so and the
	// same sentence on stderr. After that the frames pass undecoded, so the capture
	// ends on that frame instead of on binary read as lines.
	watch := &switchWatch{}
	onSwitch := func(p place, preface []byte) {
		env := frame(ClientToServer, nil, string(preface), false)
		env.HTTP2Switch = true
		rec.fill(p, env)
		fmt.Fprintln(errOut, http2SwitchNotice)
	}
	go func() {
		// Closing the server's stdin signals EOF so it can shut down cleanly.
		defer srvStdin.Close()
		pumpFrames(in, srvStdin, maxFrameBytes, rec, observe(ClientToServer), watch, true, onSwitch)
	}()

	var wg sync.WaitGroup
	wg.Add(2)

	// server -> client
	go func() {
		defer wg.Done()
		pumpFrames(srvStdout, out, maxFrameBytes, rec, observe(ServerToClient), watch, false, nil)
	}()

	// server stderr -> our stderr (forwarded) + observed line-by-line
	go func() {
		defer wg.Done()
		pumpLines(srvStderr, errOut, rec, func(p place, line string) {
			rec.fill(p, frame(ServerStderr, nil, line, false))
		})
	}()

	pumped := make(chan struct{})
	go func() {
		wg.Wait()
		close(pumped)
	}()
	select {
	case <-pumped:
	case <-ctx.Done():
		// A server started through a launcher, npx say, can leave a child holding
		// its pipes open after the launcher is gone. cmd.Wait closes our ends.
		select {
		case <-pumped:
		case <-time.After(stopGrace):
		}
	}
	waitErr := cmd.Wait()
	var unrecorded int
	select {
	case <-pumped:
		// A frame the server sent last can be waiting on a client frame read before
		// it, whose pump is not awaited above. It reaches the sink before the caller
		// closes it.
		rec.flush(time.Second)
	case <-time.After(stopGrace):
		// Wait has closed this side of the pipes, so a pump still running is
		// blocked writing to the client or to stderr. Nothing can interrupt that
		// and the stop has to stay bounded, so the run ends with the frame it
		// holds left out of the capture, which abandon says rather than drops
		// silently.
	}
	unrecorded = rec.abandon()

	var ee *exec.ExitError
	if errors.As(waitErr, &ee) {
		return StdioResult{ExitCode: ee.ExitCode(), Unrecorded: unrecorded}, nil
	}
	// A server that exits 0 after being stopped is reported as the context's
	// error, and it did exit 0.
	if waitErr != nil && !errors.Is(waitErr, ctx.Err()) {
		return StdioResult{ExitCode: 1, Unrecorded: unrecorded}, waitErr
	}
	return StdioResult{Unrecorded: unrecorded}, nil
}

// pumpFrames copies src->dst losslessly while splitting on newlines for
// observation. Each complete line (without the trailing newline) is passed to
// observe, along with the place it took in rec and whether the observed copy was
// cut at observeCap. The exact bytes read are always written to dst first, so a
// slow or failing observer can never affect the forwarded stream. Lines longer
// than observeCap are still forwarded in full, only the copy is short.
//
// The place is taken just before the chunk that ends a line is forwarded, which
// is the last moment before the other peer has the whole line and can answer
// it. Whatever it answers is read after that, takes a later place, and so is
// recorded after the line. observe must settle the place, and a line that is
// not observed has its place let go here.
//
// The flag matters as much as the copy. A cut line is not valid JSON, so without
// it the store reads the fragment as a stray non-JSON line and reports the
// stream as corrupted, which is a diagnosis about the server rather than about
// the observer's own cap.
//
// switched is the switch to HTTP/2 of the session, and nil for a stream that
// cannot make one. fromClient is the pump that reads the client, which is the
// only side that sends the preface. A line that starts like the preface is
// forwarded as it arrives, like every other, and only its observation waits for
// the bytes that say whether it is the preface, since no JSON-RPC line starts
// with them. onSwitch gets the preface and its place once it is whole, before
// the server can have answered it. From then on both pumps forward what they
// read and observe nothing, after finishing a line already begun.
func pumpFrames(src io.Reader, dst io.Writer, observeCap int, rec *recorder, observe func(p place, line []byte, truncated bool), switched *switchWatch, fromClient bool, onSwitch func(p place, preface []byte)) {
	r := bufio.NewReaderSize(src, 64<<10)
	var pending []byte // accumulated bytes of the current (unterminated) line
	var truncated bool

	// track keeps a chunk that was forwarded for observation, and observes the
	// line it ends. p is the place taken before the chunk was forwarded, when it
	// ends a line.
	track := func(part []byte, p place, taken bool) {
		switch room := observeCap - len(pending); {
		case room <= 0:
			truncated = true
		case len(part) > room:
			pending = append(pending, part[:room]...)
			truncated = true
		default:
			pending = append(pending, part...)
		}
		if part[len(part)-1] != '\n' {
			return
		}
		// The chunk ends the line, but the copy may not: once the cap is
		// reached the terminator is among the bytes we stopped taking. Strip
		// only what is actually present, or a truncated line loses a byte of
		// its own content to a terminator that never made it into the copy.
		line := pending
		if len(line) > 0 && line[len(line)-1] == '\n' {
			line = line[:len(line)-1]
			if len(line) > 0 && line[len(line)-1] == '\r' {
				line = line[:len(line)-1]
			}
		}
		if len(line) > 0 {
			observe(p, line, truncated)
		} else {
			rec.drop(p)
		}
		pending = nil
		truncated = false
	}

	// pass forwards a chunk and keeps it for observation.
	pass := func(part []byte) (failed bool) {
		taken := part[len(part)-1] == '\n'
		var p place
		if taken {
			p = rec.take()
		}
		if writeChunk(dst, part) {
			if taken {
				rec.drop(p)
			}
			return true
		}
		track(part, p, taken)
		return false
	}

	// cand is the start of a line that is the start of the HTTP/2 preface as far
	// as it goes, shorter than the preface: forwarded, and observed only once the
	// bytes after it say which of the two it is. candPlace is the place of its
	// first line, taken before that line was forwarded, once it has ended.
	var cand []byte
	var candPlace place
	var candTaken bool

	// settleCand observes a candidate that was an ordinary line after all, one
	// line of it at a time. The first has its place already. A later one takes
	// its place once its bytes are out, which is late by the rule above and
	// costs nothing, since the line is not JSON-RPC and no peer answers it.
	settleCand := func() {
		for len(cand) > 0 {
			piece := cand
			if i := bytes.IndexByte(cand, '\n'); i >= 0 {
				piece, cand = cand[:i+1], cand[i+1:]
			} else {
				cand = nil
			}
			var p place
			taken := false
			if piece[len(piece)-1] == '\n' {
				if candTaken {
					p, taken, candTaken = candPlace, true, false
				} else {
					p, taken = rec.take(), true
				}
			}
			track(piece, p, taken)
		}
		if candTaken {
			rec.drop(candPlace)
			candTaken = false
		}
	}

	// openCand forwards the first bytes of a candidate and keeps them. The place
	// of the candidate's first line is taken before that line is forwarded, as
	// for any line. It is the switch frame's place if the candidate is the
	// preface.
	openCand := func(first []byte) (failed bool) {
		if first[len(first)-1] == '\n' && !candTaken {
			candPlace, candTaken = rec.take(), true
		}
		if writeChunk(dst, first) {
			if candTaken {
				rec.drop(candPlace)
				candTaken = false
			}
			return true
		}
		cand = append(cand, first...)
		return false
	}

	for {
		chunk, err := r.ReadSlice('\n')
		if fromClient && len(chunk) > 0 && !switched.switched() {
			// A candidate is settled by the bytes that follow it, and those are
			// looked at before they are forwarded, so a preface that ends in this
			// chunk is known before the server can answer it.
			if len(cand) > 0 {
				n := len(cand) + prefaceMatchAt(chunk, len(cand))
				switch {
				case n == len(http2Preface):
					tail := len(http2Preface) - len(cand)
					preface := append(cand, chunk[:tail]...)
					p := candPlace
					if !candTaken {
						p = rec.take()
					}
					cand, candTaken = nil, false
					switched.start()
					if writeChunk(dst, chunk) {
						rec.drop(p)
						return
					}
					onSwitch(p, preface)
					chunk = nil
				case n == len(cand)+len(chunk):
					// Still the start of the preface, and nothing more.
					if openCand(chunk) {
						return
					}
					chunk = nil
				default:
					settleCand()
				}
			} else if len(pending) == 0 && err == nil {
				// A line starts in this chunk. At the end of the stream nothing
				// is left to decide a start that looks like the preface, and it
				// is an unterminated line like any other.
				switch n := prefaceMatch(chunk); {
				case n == len(http2Preface):
					p := rec.take()
					switched.start()
					if writeChunk(dst, chunk) {
						rec.drop(p)
						return
					}
					onSwitch(p, chunk[:n])
					chunk = nil
				case n == len(chunk):
					if openCand(chunk) {
						return
					}
					chunk = nil
				}
			}
		}
		// Both pipes carry HTTP/2 frames from the switch on. They pass as they
		// are, once a line the server had begun is finished.
		if switched.switched() && len(pending) == 0 {
			if len(chunk) > 0 && writeChunk(dst, chunk) {
				return
			}
			if err != nil && err != bufio.ErrBufferFull {
				return
			}
			continue
		}
		if len(chunk) > 0 && pass(chunk) {
			return
		}
		if err == bufio.ErrBufferFull {
			continue // line longer than the buffer, keep reading
		}
		if err != nil {
			// A candidate the stream ends inside was an ordinary line.
			settleCand()
			if len(pending) > 0 {
				observe(rec.take(), pending, truncated)
			}
			return
		}
	}
}

// prefaceMatch returns how many of b's first bytes are the start of the HTTP/2
// preface, so len(http2Preface) means b starts with the whole of it.
func prefaceMatch(b []byte) int { return prefaceMatchAt(b, 0) }

// prefaceMatchAt returns how many of b's first bytes continue the preface from
// its byte at, which is how many of the bytes before b matched.
func prefaceMatchAt(b []byte, at int) int {
	n := min(len(b), len(http2Preface)-at)
	for i := range n {
		if b[i] != http2Preface[at+i] {
			return i
		}
	}
	return n
}

// writeChunk forwards bytes and observes nothing.
func writeChunk(dst io.Writer, b []byte) (failed bool) {
	if _, err := dst.Write(b); err != nil {
		return true
	}
	if f, ok := dst.(interface{ Flush() error }); ok {
		_ = f.Flush()
	}
	return false
}

// syncWriter is a writer two goroutines write to, each with whole lines.
type syncWriter struct {
	mu sync.Mutex
	io.Writer
}

func (w *syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.Writer.Write(p)
}

// pumpLines copies src->dst and reports each complete line as a string, with the
// place it took in rec, taken the way pumpFrames takes one.
func pumpLines(src io.Reader, dst io.Writer, rec *recorder, observe func(p place, line string)) {
	r := bufio.NewReaderSize(src, 64<<10)
	var pending []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(chunk) > 0 {
			ends := chunk[len(chunk)-1] == '\n'
			var p place
			if ends {
				p = rec.take()
			}
			if _, werr := dst.Write(chunk); werr != nil {
				if ends {
					rec.drop(p)
				}
				return
			}
			if len(pending) < maxFrameBytes {
				pending = append(pending, chunk...)
			}
			if ends {
				// Same care as pumpFrames: past the cap the copy no longer ends with
				// the terminator, so strip only what is there. Stderr is text and
				// goes to Text either way, so a cut line costs a byte rather than a
				// misdiagnosis, but the arithmetic should still be honest.
				line := pending
				if len(line) > 0 && line[len(line)-1] == '\n' {
					line = line[:len(line)-1]
					if len(line) > 0 && line[len(line)-1] == '\r' {
						line = line[:len(line)-1]
					}
				}
				observe(p, string(line))
				pending = nil
			}
		}
		if err == bufio.ErrBufferFull {
			continue // line longer than the buffer, keep reading
		}
		if err != nil {
			if len(pending) > 0 {
				observe(rec.take(), string(pending))
			}
			return
		}
	}
}

// recorder numbers frames in the order they were read and hands them to the
// sink in that order.
//
// A pump forwards a line before it observes it, so that observing can never
// hold up the data path, and the other peer can answer the line the moment it
// is forwarded. Numbering frames as they were observed let that answer, read and
// observed by the other pump, take the earlier number while the line was still
// being observed, and the capture showed a client answering a request it had
// not yet been sent. A replay plans from that order, and sent the answer first.
//
// So a line takes its place just before it is forwarded, and the sink gets
// frames in place order. One observed early waits for those before it, which
// costs the capture a moment and never costs the data path anything. A forward
// blocked on a peer that stopped reading holds back the frames after it until
// it completes, which delays what the capture shows and not what either peer
// receives.
type recorder struct {
	sink Sink

	mu      sync.Mutex
	next    uint64               // the next place to hand out
	emitted uint64               // every place below this is settled
	seq     uint64               // the last Seq handed to the sink
	settled map[uint64]*Envelope // places settled out of turn, nil for one let go
	// finished is set when the run gave up on the pumps. Nothing a pump settles
	// from then on reaches the sink, so the caller can close it and read a drop
	// count that is final.
	finished bool
}

// place is a frame's position in the capture and the time it was read.
type place struct {
	n  uint64
	ts time.Time
}

func newRecorder(sink Sink) *recorder {
	return &recorder{sink: sink, settled: map[uint64]*Envelope{}}
}

// take hands out the next place. Every place taken has to be settled, by fill or
// drop, or no frame after it reaches the sink. After abandon it still hands one
// out, since a pump that has not noticed the end keeps taking, and nothing
// settles there.
func (r *recorder) take() place {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := place{n: r.next, ts: time.Now()}
	r.next++
	return p
}

// fill settles a place with its frame, stamped with the time the frame was read.
func (r *recorder) fill(p place, env *Envelope) {
	env.TS = p.ts
	r.settle(p, env)
}

// drop settles a place that holds no frame, a line that was never forwarded or
// was empty.
func (r *recorder) drop(p place) {
	r.settle(p, nil)
}

// settle records a place's outcome and emits every frame now in turn. Seq is
// given out here rather than with the place, so a place let go leaves no gap the
// store would count as a lost frame.
func (r *recorder) settle(p place, env *Envelope) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.finished {
		return
	}
	r.settled[p.n] = env
	r.drain()
}

// drain emits every frame now in turn, and returns at the first place still
// outstanding.
func (r *recorder) drain() {
	for r.emitted < r.next {
		env, ok := r.settled[r.emitted]
		if !ok {
			return
		}
		delete(r.settled, r.emitted)
		r.emitted++
		r.emit(env)
	}
}

func (r *recorder) emit(env *Envelope) {
	if env == nil {
		return
	}
	r.seq++
	env.Seq = r.seq
	r.sink.Emit(*env)
}

// abandon gives up on the pumps and walks the places still outstanding, in
// order. A frame settled behind one that was never settled goes out, and the
// place that was never settled takes a Seq and no envelope, the way a frame a
// full sink dropped does, so a reader of the capture sees a frame is missing
// wherever another follows it. A pump holds such a place only between reading a
// line and settling it, so it is a frame that was read and, the run having been
// stopped, not recorded. It returns how many were left that way.
func (r *recorder) abandon() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.finished = true
	left := 0
	for r.emitted < r.next {
		var env *Envelope
		if settled, ok := r.settled[r.emitted]; ok {
			delete(r.settled, r.emitted)
			env = settled
		} else {
			r.seq++
			left++
		}
		r.emitted++
		r.emit(env)
	}
	return left
}

// flush waits, for at most patience, until every place taken so far is settled.
func (r *recorder) flush(patience time.Duration) {
	r.mu.Lock()
	target := r.next
	r.mu.Unlock()
	deadline := time.Now().Add(patience)
	for {
		r.mu.Lock()
		done := r.emitted >= target
		r.mu.Unlock()
		if done || time.Now().After(deadline) {
			return
		}
		time.Sleep(time.Millisecond)
	}
}

func orReader(r io.Reader, def io.Reader) io.Reader {
	if r != nil {
		return r
	}
	return def
}

func orWriter(w io.Writer, def io.Writer) io.Writer {
	if w != nil {
		return w
	}
	return def
}
