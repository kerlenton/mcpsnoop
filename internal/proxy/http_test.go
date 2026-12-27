package proxy

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"
)

// slowByteReader yields one byte per Read with a small delay, so a Read and a
// concurrent Close overlap long enough for the race detector to see the tap's
// shared state if it is unguarded.
type slowByteReader struct {
	data  []byte
	pos   int
	delay time.Duration
}

func (r *slowByteReader) Read(p []byte) (int, error) {
	time.Sleep(r.delay)
	if r.pos >= len(r.data) || len(p) == 0 {
		if r.pos >= len(r.data) {
			return 0, io.EOF
		}
		return 0, nil
	}
	p[0] = r.data[r.pos]
	r.pos++
	return 1, nil
}

func (r *slowByteReader) Close() error { return nil }

// TestBodyTapConcurrentReadAndClose drives Read and Close from two goroutines,
// which net/http can do on a request body. onDone must fire exactly once, and the
// shared buffer and done flag must not race (fails under -race before the fix).
func TestBodyTapConcurrentReadAndClose(t *testing.T) {
	var count atomic.Int32
	tap := newBodyTap(&slowByteReader{data: bytes.Repeat([]byte("x"), 400), delay: 20 * time.Microsecond}, 10,
		func([]byte, bool, bool) { count.Add(1) })

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _, _ = io.Copy(io.Discard, tap) }()
	go func() {
		defer wg.Done()
		time.Sleep(time.Millisecond) // let some reads run first, then close mid-stream
		_ = tap.Close()
	}()
	wg.Wait()

	if got := count.Load(); got != 1 {
		t.Fatalf("onDone fired %d times, want exactly 1", got)
	}
}

// parkedReader holds every Read until released and records whether two Reads
// ever ran at once, which is the state a Close racing the transport's first read
// of a request body finds.
type parkedReader struct {
	release  chan struct{}
	inFlight atomic.Int32
	overlap  atomic.Bool
	mu       sync.Mutex
	data     []byte
}

func (r *parkedReader) Read(p []byte) (int, error) {
	if r.inFlight.Add(1) > 1 {
		r.overlap.Store(true)
	}
	defer r.inFlight.Add(-1)
	<-r.release
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

func (r *parkedReader) Close() error { return nil }

// TestBodyTapNeverReadsBesideAReader. Close reads a body nobody has started on,
// so a request the proxy never delivered is still recorded, but net/http can
// Close from one goroutine while another sits in the first Read waiting for the
// client. Reading then would run two reads of one body at once, which raced in CI
// and splits the bytes between the two, and waiting for the reader could wait as
// long as the client takes. Close has to do neither.
func TestBodyTapNeverReadsBesideAReader(t *testing.T) {
	r := &parkedReader{release: make(chan struct{}), data: []byte(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)}
	var fired atomic.Int32
	tap := newBodyTap(r, 1024, func([]byte, bool, bool) { fired.Add(1) })

	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		_, _ = io.Copy(io.Discard, tap)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for r.inFlight.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the reader never reached its first Read")
		}
		time.Sleep(time.Millisecond)
	}

	closed := make(chan struct{})
	go func() {
		defer close(closed)
		_ = tap.Close()
	}()
	select {
	case <-closed:
	case <-time.After(time.Second):
		close(r.release)
		t.Fatal("Close waited for a reader parked in Read")
	}
	close(r.release)
	<-readerDone

	if r.overlap.Load() {
		t.Fatal("Close read the body beside a reader that was already in Read")
	}
	if got := fired.Load(); got != 1 {
		t.Fatalf("onDone fired %d times, want exactly 1", got)
	}
}

// emitterTo adapts a captureSink into the emit func httpProxyHandler expects.
func emitterTo(sink *captureSink) func(Direction, []byte, route) {
	return func(d Direction, raw []byte, rt route) {
		sink.Emit(Envelope{Direction: d, Raw: append([]byte(nil), raw...), MCPMethod: rt.method, MCPName: rt.name, MCPProtocolVersion: rt.protocolVersion, MCPParamHeaders: rt.params, Batch: rt.batch, Truncated: rt.truncated, Status: rt.status, AuthChallenge: rt.challenge, Exchange: rt.exchange, Abandoned: rt.abandoned})
	}
}

// TestBodyTapForwardsFullyAndBoundsObservation covers the memory bound: the tap
// yields every byte to the forwarder while copying at most cap bytes for
// observation, flagging the copy truncated once the body runs past cap. Bytes are
// checked against the original, never against the (bounded) observed copy.
func TestBodyTapForwardsFullyAndBoundsObservation(t *testing.T) {
	run := func(t *testing.T, rc io.ReadCloser, input []byte, cap int, wantTrunc bool) {
		var observed []byte
		var truncated bool
		tap := newBodyTap(rc, cap, func(o []byte, tr, _ bool) {
			observed = append([]byte(nil), o...)
			truncated = tr
		})
		got, err := io.ReadAll(tap)
		if err != nil {
			t.Fatal(err)
		}
		_ = tap.Close()
		// Byte-for-byte forwarding is unchanged, whether or not the copy was cut.
		if !bytes.Equal(got, input) {
			t.Fatalf("forwarded %q, want the full %q", got, input)
		}
		if truncated != wantTrunc {
			t.Fatalf("truncated = %v, want %v", truncated, wantTrunc)
		}
		want := input
		if wantTrunc {
			want = input[:cap]
		}
		if !bytes.Equal(observed, want) {
			t.Fatalf("observed %q, want %q", observed, want)
		}
	}

	input := []byte("0123456789abcdef") // 16 bytes
	t.Run("under cap", func(t *testing.T) {
		run(t, io.NopCloser(bytes.NewReader(input)), input, 100, false)
	})
	t.Run("over cap", func(t *testing.T) {
		run(t, io.NopCloser(bytes.NewReader(input)), input, 10, true)
	})
	t.Run("over cap across single-byte reads", func(t *testing.T) {
		run(t, io.NopCloser(iotest.OneByteReader(bytes.NewReader(input))), input, 10, true)
	})
}

func TestHTTPProxyJSON(t *testing.T) {
	const wantResp = `{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, wantResp)
	}))
	defer backend.Close()

	target, _ := url.Parse(backend.URL)
	sink := &captureSink{}
	front := httptest.NewServer(httpProxyHandler(target, emitterTo(sink)))
	defer front.Close()

	reqBody := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	resp, err := http.Post(front.URL, "application/json", strings.NewReader(reqBody))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, _ := io.ReadAll(resp.Body)
	if string(got) != wantResp {
		t.Fatalf("client got %q, want %q", got, wantResp)
	}

	c2s := sink.byDir(ClientToServer)
	s2c := sink.byDir(ServerToClient)
	if len(c2s) != 1 || string(c2s[0].Raw) != reqBody {
		t.Fatalf("c2s = %+v", c2s)
	}
	if len(s2c) != 1 || string(s2c[0].Raw) != wantResp {
		t.Fatalf("s2c = %+v", s2c)
	}
}

func TestHTTPProxyObservesIdentityDespiteClientGzip(t *testing.T) {
	const msg = `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			// A server that would compress if asked. mcpsnoop must have forced
			// identity in the Director, so this branch should not be taken.
			w.Header().Set("Content-Encoding", "gzip")
			gz := gzip.NewWriter(w)
			_, _ = gz.Write([]byte(msg))
			_ = gz.Close()
			return
		}
		_, _ = io.WriteString(w, msg)
	}))
	defer backend.Close()

	target, _ := url.Parse(backend.URL)
	sink := &captureSink{}
	front := httptest.NewServer(httpProxyHandler(target, emitterTo(sink)))
	defer front.Close()

	req, _ := http.NewRequest(http.MethodPost, front.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Encoding", "gzip") // the client prefers gzip
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	s2c := sink.byDir(ServerToClient)
	if len(s2c) != 1 {
		t.Fatalf("s2c frames = %d, want 1", len(s2c))
	}
	if string(s2c[0].Raw) != msg {
		t.Fatalf("observed frame = raw %q text %q, want the decoded JSON %q", s2c[0].Raw, s2c[0].Text, msg)
	}
}

func TestHTTPProxySkipsObservingAStillCompressedBody(t *testing.T) {
	const msg = `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A stubborn server that compresses even though identity was requested.
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		_, _ = gz.Write([]byte(msg))
		_ = gz.Close()
	}))
	defer backend.Close()

	target, _ := url.Parse(backend.URL)
	sink := &captureSink{}
	front := httptest.NewServer(httpProxyHandler(target, emitterTo(sink)))
	defer front.Close()

	resp, err := http.Post(front.URL, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	// The body is still compressed, so mcpsnoop observes nothing for it rather than
	// pushing binary noise into a frame.
	if s2c := sink.byDir(ServerToClient); len(s2c) != 0 {
		t.Fatalf("expected no observed s2c frame for a compressed body, got %+v", s2c)
	}
}

func TestHTTPProxyForwardsAndCapturesRoutingHeaders(t *testing.T) {
	var gotMethod, gotName, gotRegion string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotName = r.Header.Get("Mcp-Method"), r.Header.Get("Mcp-Name")
		gotRegion = r.Header.Get("Mcp-Param-Region")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}))
	defer backend.Close()

	target, _ := url.Parse(backend.URL)
	sink := &captureSink{}
	front := httptest.NewServer(httpProxyHandler(target, emitterTo(sink)))
	defer front.Close()

	req, _ := http.NewRequest(http.MethodPost, front.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo"}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", "echo")
	req.Header["mCp-pArAm-Region"] = []string{"us-west1"}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	// Forwarded verbatim to the target.
	if gotMethod != "tools/call" || gotName != "echo" || gotRegion != "us-west1" {
		t.Fatalf("target received Mcp-Method=%q Mcp-Name=%q Mcp-Param-Region=%q", gotMethod, gotName, gotRegion)
	}
	// Captured onto the observed client->server frame.
	c2s := sink.byDir(ClientToServer)
	if len(c2s) != 1 || c2s[0].MCPMethod != "tools/call" || c2s[0].MCPName != "echo" {
		t.Fatalf("captured frame headers = %+v", c2s)
	}
	if got := c2s[0].MCPParamHeaders; !reflect.DeepEqual(got, []MCPParamHeader{{Name: "Mcp-Param-Region", Value: "us-west1"}}) {
		t.Fatalf("captured parameter headers = %+v", got)
	}
}

// TestMCPParamHeadersMatchThePrefixAndSort exercises the prefix match and the
// ordering on a synthetic map. It is not a statement about the wire: net/http
// canonicalises every field name before mcpsnoop sees it, so a real request can
// never produce the uncanonicalised keys below. The test one above sends real
// bytes and correctly expects the canonical spelling back.
func TestMCPParamHeadersMatchThePrefixAndSort(t *testing.T) {
	header := http.Header{
		"mCp-pArAm-Zone":   {"west"},
		"MCP-PARAM-Region": {"us", "backup"},
		"X-Other":          {"ignored"},
	}
	want := []MCPParamHeader{
		{Name: "MCP-PARAM-Region", Value: "us"},
		{Name: "MCP-PARAM-Region", Value: "backup"},
		{Name: "mCp-pArAm-Zone", Value: "west"},
	}
	if got := mcpParamHeaders(header); !reflect.DeepEqual(got, want) {
		t.Fatalf("mcpParamHeaders() = %+v, want %+v", got, want)
	}
}

func TestHTTPProxyForwardsAndCapturesProtocolVersion(t *testing.T) {
	var gotVersion string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotVersion = r.Header.Get("MCP-Protocol-Version")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}))
	defer backend.Close()

	target, _ := url.Parse(backend.URL)
	sink := &captureSink{}
	front := httptest.NewServer(httpProxyHandler(target, emitterTo(sink)))
	defer front.Close()

	req, _ := http.NewRequest(http.MethodPost, front.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	// Forwarded verbatim to the target.
	if gotVersion != "2026-07-28" {
		t.Fatalf("target received MCP-Protocol-Version=%q, want 2026-07-28", gotVersion)
	}
	// Captured onto the observed client->server frame.
	c2s := sink.byDir(ClientToServer)
	if len(c2s) != 1 || c2s[0].MCPProtocolVersion != "2026-07-28" {
		t.Fatalf("captured frame protocol version = %+v", c2s)
	}
}

func TestHTTPProxyWithoutRoutingHeadersDegrades(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}))
	defer backend.Close()

	target, _ := url.Parse(backend.URL)
	sink := &captureSink{}
	front := httptest.NewServer(httpProxyHandler(target, emitterTo(sink)))
	defer front.Close()

	// No routing headers (an older client): the frame's header fields stay empty.
	resp, err := http.Post(front.URL, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	c2s := sink.byDir(ClientToServer)
	if len(c2s) != 1 || c2s[0].MCPMethod != "" || c2s[0].MCPName != "" || c2s[0].MCPProtocolVersion != "" {
		t.Fatalf("absent headers should stay empty, got %+v", c2s)
	}
}

func TestHTTPProxyBatchHeadersRideFirstElementOnly(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[{"jsonrpc":"2.0","id":1,"result":{}},{"jsonrpc":"2.0","id":2,"result":{}}]`)
	}))
	defer backend.Close()

	target, _ := url.Parse(backend.URL)
	sink := &captureSink{}
	front := httptest.NewServer(httpProxyHandler(target, emitterTo(sink)))
	defer front.Close()

	// A batch carrying routing headers: the headers name one operation but the
	// batch has two, so they cannot be copied onto every element.
	batch := `[{"jsonrpc":"2.0","id":1,"method":"tools/list"},{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"echo"}}]`
	req, _ := http.NewRequest(http.MethodPost, front.URL, strings.NewReader(batch))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Mcp-Method", "tools/list")
	req.Header.Set("Mcp-Name", "search")
	req.Header.Set("Mcp-Param-Region", "us-west1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	c2s := sink.byDir(ClientToServer)
	if len(c2s) != 2 {
		t.Fatalf("expected 2 split batch frames, got %d: %+v", len(c2s), c2s)
	}
	if !c2s[0].Batch || !c2s[1].Batch {
		t.Fatalf("both batch elements should be flagged batched: %+v", c2s)
	}
	// Headers ride only the first element, so the store flags the batch once
	// rather than fabricating a per-element method mismatch on the rest.
	if c2s[0].MCPMethod != "tools/list" || c2s[0].MCPName != "search" {
		t.Fatalf("first element should carry the headers, got %+v", c2s[0])
	}
	if c2s[1].MCPMethod != "" || c2s[1].MCPName != "" {
		t.Fatalf("later elements must not carry the headers, got %+v", c2s[1])
	}
	if len(c2s[0].MCPParamHeaders) != 1 || c2s[0].MCPParamHeaders[0].Value != "us-west1" {
		t.Fatalf("first element should carry parameter headers, got %+v", c2s[0])
	}
	if len(c2s[1].MCPParamHeaders) != 0 {
		t.Fatalf("later elements must not carry parameter headers, got %+v", c2s[1])
	}
}

func TestHTTPProxyTargetPathIsEndpoint(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" {
			t.Fatalf("backend path = %q, want /mcp", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}))
	defer backend.Close()

	target, _ := url.Parse(backend.URL + "/mcp")
	sink := &captureSink{}
	front := httptest.NewServer(httpProxyHandler(target, emitterTo(sink)))
	defer front.Close()

	resp, err := http.Post(front.URL+"/mcp", "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
}

func TestHTTPProxySSE(t *testing.T) {
	msgs := []string{
		`{"jsonrpc":"2.0","id":1,"result":{"step":1}}`,
		`{"jsonrpc":"2.0","method":"notifications/progress","params":{"p":0.5}}`,
	}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("backend ResponseWriter is not a Flusher")
		}
		for _, m := range msgs {
			fmt.Fprintf(w, "data: %s\n\n", m)
			fl.Flush()
		}
	}))
	defer backend.Close()

	target, _ := url.Parse(backend.URL)
	sink := &captureSink{}
	front := httptest.NewServer(httpProxyHandler(target, emitterTo(sink)))
	defer front.Close()

	resp, err := http.Post(front.URL, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call"}`))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if !strings.Contains(string(body), `"step":1`) {
		t.Fatalf("client did not receive SSE payload: %q", body)
	}
	s2c := sink.byDir(ServerToClient)
	if len(s2c) != 2 {
		t.Fatalf("expected 2 SSE frames observed, got %d: %+v", len(s2c), s2c)
	}
	if string(s2c[0].Raw) != msgs[0] || string(s2c[1].Raw) != msgs[1] {
		t.Fatalf("SSE frames mismatch: %q / %q", s2c[0].Raw, s2c[1].Raw)
	}
}

func TestSSETapMultiChunk(t *testing.T) {
	var got []string
	tap := newSSETap(io.NopCloser(strings.NewReader("")), maxFrameBytes, func(d []byte, _, _ bool) { got = append(got, string(d)) })
	// Feed split across arbitrary chunk boundaries.
	for _, chunk := range []string{"data: {\"a\":", "1}\n", "\nda", "ta: {\"b\":2}\n\n"} {
		tap.feed([]byte(chunk))
	}
	if len(got) != 2 || got[0] != `{"a":1}` || got[1] != `{"b":2}` {
		t.Fatalf("sseTap parsed %v", got)
	}
}

func TestSSETapMultilineData(t *testing.T) {
	var got []string
	tap := newSSETap(io.NopCloser(strings.NewReader("")), maxFrameBytes, func(d []byte, _, _ bool) { got = append(got, string(d)) })

	tap.feed([]byte("data: first line\ndata: second line\n\n"))

	if len(got) != 1 || got[0] != "first line\nsecond line" {
		t.Fatalf("sseTap parsed %v", got)
	}
}

// TestSSETapFlagsTruncated checks that an SSE event whose observed copy exceeds
// the cap is reported as truncated rather than parsed as a whole frame.
//
// The assertion is the invariant, not an exact length. One cap now bounds two
// distinct pathologies, a line that never ends and an event that never ends, so
// where the cut lands depends on which one is hit first; pinning a number would
// test that arithmetic rather than the contract.
func TestSSETapFlagsTruncated(t *testing.T) {
	const observeCap = 16

	var observed []byte
	var truncated bool
	tap := newSSETap(io.NopCloser(strings.NewReader("")), observeCap, func(d []byte, tr, _ bool) {
		observed = append([]byte(nil), d...)
		truncated = tr
	})
	tap.feed([]byte("data: " + strings.Repeat("x", 32) + "\n\n"))

	if !truncated {
		t.Fatal("expected truncated=true for an oversized SSE event")
	}
	if len(observed) == 0 || len(observed) > observeCap {
		t.Fatalf("observed len = %d, want between 1 and %d", len(observed), observeCap)
	}
}

// TestSSETapKeepsAWholeEventUnflagged pins the other side, since a cap that is
// always tripped would satisfy the test above while flagging every frame of a
// real session.
func TestSSETapKeepsAWholeEventUnflagged(t *testing.T) {
	const msg = `{"jsonrpc":"2.0","id":1,"result":{}}`

	var observed []byte
	var truncated bool
	tap := newSSETap(io.NopCloser(strings.NewReader("")), maxFrameBytes, func(d []byte, tr, _ bool) {
		observed = append([]byte(nil), d...)
		truncated = tr
	})
	tap.feed([]byte("data: " + msg + "\n\n"))

	if truncated {
		t.Fatal("an event well inside the cap must not be flagged")
	}
	if string(observed) != msg {
		t.Fatalf("observed %q, want the whole event %q", observed, msg)
	}
}

// TestHTTPObservesAnEmptyBodiedFailure is the regression. A 401 carries its
// challenge in a header and no body, and emitFrames returns early on an empty
// body, so the most common failure of a remote MCP server produced no envelope
// at all: an empty session with no explanation.
func TestHTTPObservesAnEmptyBodiedFailure(t *testing.T) {
	const challenge = `Bearer resource_metadata="https://auth.example/.well-known/oauth-protected-resource"`
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set(wwwAuthenticateHeader, challenge)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer backend.Close()

	target, _ := url.Parse(backend.URL)
	sink := &captureSink{}
	front := httptest.NewServer(httpProxyHandler(target, emitterTo(sink)))
	defer front.Close()

	resp, err := http.Post(front.URL, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("the client must still receive the real status, got %d", resp.StatusCode)
	}

	s2c := sink.byDir(ServerToClient)
	if len(s2c) != 1 {
		t.Fatalf("a 401 with no body must still produce one frame; producing none is the bug, got %d", len(s2c))
	}
	if s2c[0].Status != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", s2c[0].Status)
	}
	if s2c[0].AuthChallenge != challenge {
		t.Fatalf("the challenge should survive verbatim, got %q", s2c[0].AuthChallenge)
	}
	if len(s2c[0].Raw) != 0 {
		t.Fatalf("a bodiless response should carry no raw bytes, got %q", s2c[0].Raw)
	}
}

// TestHTTPObservesAnUnreachableTarget covers the path that never reaches
// ModifyResponse: the reverse proxy synthesises the 502 itself and writes it
// straight to the client. Pointing mcpsnoop at the wrong port is a common first
// mistake, and an empty screen is the worst answer to it.
func TestHTTPObservesAnUnreachableTarget(t *testing.T) {
	// Closed before use, so the address is real and nothing is listening on it.
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	target, _ := url.Parse(dead.URL)
	dead.Close()

	sink := &captureSink{}
	front := httptest.NewServer(httpProxyHandler(target, emitterTo(sink)))
	defer front.Close()

	resp, err := http.Post(front.URL, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("the client should get the synthesised 502, got %d", resp.StatusCode)
	}

	s2c := sink.byDir(ServerToClient)
	if len(s2c) != 1 {
		t.Fatalf("an unreachable target must not be silent, got %d frames", len(s2c))
	}
	if s2c[0].Status != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", s2c[0].Status)
	}
}

// TestHTTPStatusRidesEveryBatchElement pins the response-scoped half of the
// route. Routing headers describe one operation so they ride only the first
// element, but the status belongs to the response as a whole, and dropping it
// would make a batched response the one place the transport layer went missing.
func TestHTTPStatusRidesEveryBatchElement(t *testing.T) {
	const body = `[{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"nope"}},{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"nope"}}]`
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, body)
	}))
	defer backend.Close()

	target, _ := url.Parse(backend.URL)
	sink := &captureSink{}
	front := httptest.NewServer(httpProxyHandler(target, emitterTo(sink)))
	defer front.Close()

	resp, err := http.Post(front.URL, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.ReadAll(resp.Body)

	s2c := sink.byDir(ServerToClient)
	if len(s2c) != 2 {
		t.Fatalf("a two-element batch should split into two frames, got %d", len(s2c))
	}
	for i, env := range s2c {
		if env.Status != http.StatusInternalServerError {
			t.Fatalf("batch element %d lost the status: %d", i, env.Status)
		}
	}
}

// TestHTTPDoesNotInventAFailureOnClientCancellation. ReverseProxy routes a
// cancelled request context through ErrorHandler exactly like an unreachable
// target, because a cancelled context surfaces as a RoundTrip error. A 502
// counts as an error, so a client that simply hung up, or a shutdown that
// cancelled what was still in flight, would fail a check run on an otherwise
// clean session.
func TestHTTPDoesNotInventAFailureOnClientCancellation(t *testing.T) {
	arrived, release := make(chan struct{}), make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(arrived)
		<-release // never answers before the client gives up
	}))
	// LIFO: the handler is released before Close waits on it.
	defer backend.Close()
	defer close(release)

	target, _ := url.Parse(backend.URL)
	sink := &captureSink{}
	// Wrapped so the test can wait for the proxy handler to unwind instead of
	// sleeping: once ServeHTTP has returned, ErrorHandler has run if it ran at all.
	proxied := httpProxyHandler(target, emitterTo(sink))
	done := make(chan struct{})
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		proxied.ServeHTTP(w, r)
	}))
	defer front.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, front.URL,
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		<-arrived
		cancel()
	}()
	if _, err := http.DefaultClient.Do(req); err == nil {
		t.Fatal("the cancelled request should not have completed")
	}
	<-done

	for _, env := range sink.byDir(ServerToClient) {
		t.Fatalf("a client hanging up is not a target failure, got status %d", env.Status)
	}
}

// TestHTTPKeepsAFastAnswersStream. The transport reads a request body of known
// length once more after its last byte, to check nothing follows it. A target
// that answers the moment it has the body can have its answer arriving before
// that read, and net/http closes the request body under a handler as soon as
// the handler starts answering, so the read failed. The transport took that
// for a broken connection and closed it, and an event stream still on it was
// cut off after its first event. Rare on a quiet machine and seen in CI, so the
// body here closes on the answer the way net/http's does, and the race always
// goes the bad way.
func TestHTTPKeepsAFastAnswersStream(t *testing.T) {
	const (
		request = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"slow"}}`
		first   = `{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":1,"progress":1}}`
		last    = `{"jsonrpc":"2.0","id":1,"result":{"content":[]}}`
	)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\n", first)
		w.(http.Flusher).Flush()
		time.Sleep(100 * time.Millisecond)
		fmt.Fprintf(w, "data: %s\n\n", last)
	}))
	defer backend.Close()
	target, _ := url.Parse(backend.URL)

	answering := make(chan struct{})
	rec := &answerSignal{ResponseRecorder: httptest.NewRecorder(), started: answering}
	req := httptest.NewRequest(http.MethodPost, "http://mcpsnoop/mcp", nil)
	req.Body = &closesOnAnswer{data: []byte(request), answering: answering}
	req.ContentLength = int64(len(request))
	httpProxyHandler(target, emitterTo(&captureSink{})).ServeHTTP(rec, req)

	if got := rec.Body.String(); !strings.Contains(got, last) {
		t.Fatalf("the answer was cut off after its first event: %q", got)
	}
}

// answerSignal is a ResponseRecorder that says when the handler began answering.
type answerSignal struct {
	*httptest.ResponseRecorder
	started chan struct{}
	once    sync.Once
}

func (a *answerSignal) WriteHeader(code int) {
	a.once.Do(func() { close(a.started) })
	a.ResponseRecorder.WriteHeader(code)
}

// closesOnAnswer is a request body as net/http serves one. Its last bytes come
// with EOF, and once the handler begins answering it is closed, so a read after
// that fails.
type closesOnAnswer struct {
	data      []byte
	answering chan struct{}
	read      bool
}

func (b *closesOnAnswer) Read(p []byte) (int, error) {
	if !b.read {
		b.read = true
		return copy(p, b.data), io.EOF
	}
	select {
	case <-b.answering:
	case <-time.After(2 * time.Second):
	}
	return 0, http.ErrBodyReadAfterClose
}

func (b *closesOnAnswer) Close() error { return nil }

// TestHTTPRecordsAClientThatLeftBeforeItsAnswer. On 2026-07-28 a client over
// HTTP cancels a request by closing the stream its answer is coming on, and
// nothing on the wire says so but the closing. So the proxy records it, once,
// on the request's exchange, whether the client left before the server began
// answering or in the middle of a stream. A client that got its answer and then
// left, and one that never sent a request, have nothing to give up on.
func TestHTTPRecordsAClientThatLeftBeforeItsAnswer(t *testing.T) {
	const (
		request      = `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"slow"}}`
		notification = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
		progress     = `{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":1,"progress":1}}`
		answer       = `{"jsonrpc":"2.0","id":7,"result":{"content":[]}}`
	)
	cases := []struct {
		name string
		body string
		// serve answers the request, and is released when the test ends.
		serve     func(w http.ResponseWriter, release <-chan struct{})
		readFirst bool // the client reads one event before it leaves
		abandoned bool
	}{
		{
			name: "before the server began answering",
			body: request,
			serve: func(w http.ResponseWriter, release <-chan struct{}) {
				<-release
			},
			abandoned: true,
		},
		{
			name: "in the middle of the stream",
			body: request,
			serve: func(w http.ResponseWriter, release <-chan struct{}) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "data: %s\n\n", progress)
				w.(http.Flusher).Flush()
				<-release
			},
			readFirst: true,
			abandoned: true,
		},
		{
			name: "after the answer came on the stream",
			body: request,
			serve: func(w http.ResponseWriter, release <-chan struct{}) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "data: %s\n\n", answer)
				w.(http.Flusher).Flush()
				<-release
			},
			readFirst: true,
		},
		{
			name: "with no request to give up on",
			body: notification,
			serve: func(w http.ResponseWriter, release <-chan struct{}) {
				<-release
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			release := make(chan struct{})
			arrived := make(chan struct{}, 1)
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				select {
				case arrived <- struct{}{}:
				default:
				}
				tc.serve(w, release)
			}))
			defer backend.Close()

			target, _ := url.Parse(backend.URL)
			sink := &captureSink{}
			proxied := httpProxyHandler(target, emitterTo(sink))
			done := make(chan struct{})
			front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(done)
				proxied.ServeHTTP(w, r)
			}))
			defer front.Close()
			// Released before either server closes, since Close waits for every
			// handler, and on a failure the proxy's can still be waiting on the
			// target's, which waits on this.
			defer close(release)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, front.URL, strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("MCP-Protocol-Version", "2026-07-28")
			if tc.readFirst {
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				line, _ := bufio.NewReader(resp.Body).ReadString('\n')
				if !strings.HasPrefix(line, "data: ") {
					t.Fatalf("first line %q", line)
				}
				cancel()
				resp.Body.Close()
			} else {
				go func() {
					<-arrived
					cancel()
				}()
				if resp, err := http.DefaultClient.Do(req); err == nil {
					resp.Body.Close()
				}
			}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("the proxy never noticed the client leave")
			}

			var left []Envelope
			for _, env := range sink.byDir(ClientToServer) {
				if env.Abandoned {
					left = append(left, env)
				}
			}
			switch {
			case !tc.abandoned && len(left) != 0:
				t.Fatalf("recorded a client giving up with nothing to give up on: %+v", left)
			case tc.abandoned && len(left) != 1:
				t.Fatalf("recorded %d departures, want one: %+v", len(left), sink.byDir(ClientToServer))
			case tc.abandoned && (len(left[0].Raw) != 0 || left[0].Exchange == 0 || left[0].MCPProtocolVersion != "2026-07-28"):
				t.Fatalf("the departure should name the exchange and carry no frame: %+v", left[0])
			}
		})
	}
}

// freeAddress returns an address that was listening a moment ago, for RunHTTP
// to take.
func freeAddress(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

// streamTarget is a server that answers with an event stream it never ends. It
// is for one request: arrived gets a value once the proxy has reached it, and
// done closes once the proxy lets go of it, which is what a stop has to bring
// about.
func streamTarget(t *testing.T) (server *httptest.Server, arrived <-chan struct{}, done <-chan struct{}) {
	t.Helper()
	hits := make(chan struct{}, 1)
	finished := make(chan struct{})
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(finished)
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{\"progressToken\":7,\"progress\":1}}\n\n")
		w.(http.Flusher).Flush()
		select {
		case hits <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
			// A stop that never comes fails the test, by the waits it does
			// on done, rather than hanging the cleanup below.
		}
	}))
	t.Cleanup(server.Close)
	return server, hits, finished
}

// runProxy serves RunHTTP on addr in a goroutine. It returns what stops it and
// the channel that gets the moment it returned.
func runProxy(t *testing.T, addr, target string, sink Sink, grace time.Duration) (stop context.CancelFunc, returned <-chan time.Time) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	back := make(chan time.Time, 1)
	go func() {
		_ = RunHTTP(ctx, HTTPConfig{Listen: addr, Target: target, SessionID: "s", Sink: sink, stopGrace: grace})
		back <- time.Now()
	}()
	return cancel, back
}

// requestWhenUp sends a request to the proxy at addr and reads the body it
// gets in the background. RunHTTP makes its own listener, so the first attempt
// can lose a race with it: refused is retried until the proxy is up, and
// anything else is a failure. The channel closes once the body has been read
// to its end.
func requestWhenUp(t *testing.T, method, addr, contentType, body string) (*http.Response, <-chan struct{}) {
	t.Helper()
	var resp *http.Response
	for attempt := range 200 {
		req, err := http.NewRequestWithContext(context.Background(), method, "http://"+addr+"/mcp", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Accept", "application/json, text/event-stream")
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		resp, err = http.DefaultClient.Do(req)
		if err == nil {
			break
		}
		if attempt == 199 {
			t.Fatalf("the proxy never came up: %v", err)
		}
		time.Sleep(25 * time.Millisecond)
	}
	// Before the target's Close, which waits for its handler, which waits on
	// the proxy: cleanups run in reverse.
	t.Cleanup(func() { _ = resp.Body.Close() })
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		_, _ = io.Copy(io.Discard, resp.Body)
	}()
	return resp, drained
}

// timedSink stamps every envelope with when it arrived.
type timedSink struct {
	mu   sync.Mutex
	seen []time.Time
}

func (s *timedSink) Emit(Envelope) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = append(s.seen, time.Now())
}

func (s *timedSink) Close() error { return nil }

// after counts the envelopes that arrived after t. Nothing marks the end of a
// goroutine that emitted nothing, so a zero from it catches a late frame rather
// than proving there was none.
func (s *timedSink) after(t time.Time) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, at := range s.seen {
		if at.After(t) {
			n++
		}
	}
	return n
}

// TestRunHTTPHoldsTheDoorForExchangesInFlight. Serve returns the moment
// Shutdown closes the listener, while Shutdown is what waits for the exchanges
// in flight, and RunHTTP used to return on the first. The caller then closed
// the sink under handlers that were still recording, so the two seconds of
// grace the shutdown names were never given, and the tail of a stream was lost
// to a sink that had stopped counting drops.
func TestRunHTTPHoldsTheDoorForExchangesInFlight(t *testing.T) {
	backend, arrived, _ := streamTarget(t)
	sink := &timedSink{}
	addr := freeAddress(t)
	stop, returned := runProxy(t, addr, backend.URL, sink, 0)
	resp, drained := requestWhenUp(t, http.MethodGet, addr, "", "")
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream never reached the target")
	}

	stop()
	// The stream is still open, so the exchange is still in flight, and the
	// grace has two seconds to run.
	select {
	case <-returned:
		t.Fatal("RunHTTP returned while an exchange was still in flight")
	case <-time.After(200 * time.Millisecond):
	}
	// Ending the stream ends the exchange, which is what the grace waits for.
	ended := time.Now()
	_ = resp.Body.Close()
	select {
	case at := <-returned:
		// A clean stop does not sit out its grace. The exchange ended, and
		// RunHTTP followed.
		if took := at.Sub(ended); took >= httpStopGrace {
			t.Fatalf("RunHTTP returned %s after the last exchange ended, so it waited out its grace", took)
		}
		// What the handler still had to record was recorded before the return.
		time.Sleep(50 * time.Millisecond)
		if late := sink.after(at); late != 0 {
			t.Fatalf("%d frame(s) reached the sink after RunHTTP returned", late)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunHTTP did not return once the last exchange ended")
	}
	<-drained
}

// TestRunHTTPCutsWhatOutlastsTheGrace. Shutdown waits for the exchanges in
// flight and gives up at its deadline, and giving up is all it does: it leaves
// every connection as it found it. A stream the server never ends, a
// subscription or a long call, then outlived RunHTTP on both sides of the
// proxy, and went on recording into a sink the caller had closed.
func TestRunHTTPCutsWhatOutlastsTheGrace(t *testing.T) {
	backend, arrived, targetDone := streamTarget(t)
	sink := &timedSink{}
	const grace = 300 * time.Millisecond
	addr := freeAddress(t)
	stop, returned := runProxy(t, addr, backend.URL, sink, grace)
	_, drained := requestWhenUp(t, http.MethodGet, addr, "", "")
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream never reached the target")
	}

	stoppedAt := time.Now()
	stop()
	var at time.Time
	select {
	case at = <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("RunHTTP did not return once the grace ran out")
	}
	// A stream that is still open is given the whole of the grace. Shutdown's
	// deadline is a timer, so this is a bound the proxy cannot come in under.
	if took := at.Sub(stoppedAt); took < grace {
		t.Fatalf("RunHTTP returned %s after the stop, before the %s grace had run out", took, grace)
	}
	// Both sides are closed from the proxy, so the target's handler sees its
	// request end, and the client's copy of the stream ends.
	select {
	case <-targetDone:
	case <-time.After(2 * time.Second):
		t.Error("the target was still streaming after RunHTTP returned")
	}
	select {
	case <-drained:
	case <-time.After(2 * time.Second):
		t.Error("the client was still connected after RunHTTP returned")
	}
	time.Sleep(50 * time.Millisecond)
	if late := sink.after(at); late != 0 {
		t.Fatalf("%d frame(s) reached the sink after RunHTTP returned", late)
	}
}

// TestRunHTTPDoesNotRecordItsOwnStopAsTheClientLeaving. The proxy records a
// client that leaves an exchange before its answer, since on 2026-07-28 that is
// how a client cancels. A stop of the proxy closes the same connection from the
// other end, and the handler that watched it could not tell the two apart: it
// reported the client leaving a call that mcpsnoop itself cut, and the call
// read as cancelled when the capture ended. What happened is that it was open.
func TestRunHTTPDoesNotRecordItsOwnStopAsTheClientLeaving(t *testing.T) {
	backend, arrived, targetDone := streamTarget(t)
	sink := &captureSink{}
	addr := freeAddress(t)
	stop, returned := runProxy(t, addr, backend.URL, sink, 300*time.Millisecond)
	const request = `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"slow"}}`
	requestWhenUp(t, http.MethodPost, addr, "application/json", request)
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("the request never reached the target")
	}

	stop()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("RunHTTP did not return once the grace ran out")
	}
	// The handler reports once it is cancelled, so it has to be cancelled
	// before there is anything of its to read.
	select {
	case <-targetDone:
	case <-time.After(2 * time.Second):
		t.Fatal("the target was still streaming, so no handler had been cancelled")
	}
	client := sink.byDir(ClientToServer)
	if len(client) != 1 || client[0].Abandoned {
		t.Fatalf("the client's side of the capture is %+v, want the request alone and no departure", client)
	}
}

// TestHTTPDoesNotRecordAFrameACutStreamNeverFinished. On 2026-07-28 a client over
// HTTP cancels by closing the stream its answer is coming on. A stream cut
// inside an event, or inside a body, leaves a fragment the client never got as
// one frame, and the taps used to hand it on as one. Not valid JSON, it read as
// an invalid frame on the protocol channel, which is a warning, and a warning
// fails a default check on a session that was clean. The departure is what
// describes that exchange. An answer the target itself ended inside a frame is
// the server's doing, and is recorded as it always was.
func TestHTTPDoesNotRecordAFrameACutStreamNeverFinished(t *testing.T) {
	const (
		request  = `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"slow"}}`
		fragment = `{"jsonrpc":"2.0","id":7,"result":{"conte`
	)
	cases := []struct {
		name        string
		contentType string
		prefix      string // the SSE field before the fragment, none for a plain body
		clientCuts  bool   // the client closes the stream; otherwise the target ends it
		recorded    bool   // whether the fragment is a frame in the capture
		departures  int    // how many times the client's leaving is recorded
	}{
		// A stream the client closes before the answer passed is a departure. A
		// plain body is the whole answer as far as the headers go, so the exchange
		// is answered and the client leaving it is nothing to give up on.
		{name: "an event the client cut", contentType: "text/event-stream", prefix: "data: ", clientCuts: true, departures: 1},
		{name: "a body the client cut", contentType: "application/json", clientCuts: true},
		{name: "an event the target ended", contentType: "text/event-stream", prefix: "data: ", recorded: true},
		{name: "a body the target ended", contentType: "application/json", recorded: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			release := make(chan struct{})
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				w.Header().Set("Content-Type", tc.contentType)
				fmt.Fprint(w, tc.prefix+fragment)
				w.(http.Flusher).Flush()
				if tc.clientCuts {
					<-release
				}
			}))
			defer backend.Close()
			target, _ := url.Parse(backend.URL)
			sink := &captureSink{}
			proxied := httpProxyHandler(target, emitterTo(sink))
			done := make(chan struct{})
			front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(done)
				proxied.ServeHTTP(w, r)
			}))
			// Released before either server closes, since Close waits for every
			// handler, and on a failure the proxy's can still be waiting on the
			// target's, which waits on this.
			defer close(release)
			defer front.Close()

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, front.URL, strings.NewReader(request))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("MCP-Protocol-Version", "2026-07-28")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			// The fragment has come through before anything is cut or ended.
			if got, err := io.ReadAll(io.LimitReader(resp.Body, int64(len(tc.prefix+fragment)))); err != nil || string(got) != tc.prefix+fragment {
				t.Fatalf("the client read %q, %v, want the fragment", got, err)
			}
			if tc.clientCuts {
				cancel()
			} else if _, err := io.ReadAll(resp.Body); err != nil {
				t.Fatal(err)
			}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("the proxy never finished the exchange")
			}

			var fragments, departures int
			for _, env := range sink.envs {
				switch {
				case env.Abandoned:
					departures++
				case env.Direction == ServerToClient && strings.Contains(string(env.Raw), "conte"):
					fragments++
				}
			}
			if departures != tc.departures {
				t.Fatalf("recorded %d departures, want %d: %+v", departures, tc.departures, sink.byDir(ClientToServer))
			}
			if tc.recorded && fragments != 1 {
				t.Fatalf("the fragment is in %d frames, want the one the target ended inside it", fragments)
			}
			if !tc.recorded && fragments != 0 {
				t.Fatalf("recorded %d frame(s) the client never got whole: %+v", fragments, sink.byDir(ServerToClient))
			}
		})
	}
}

// TestProxyForwardsTheRequestUnchanged pins what the target actually receives.
// mcpsnoop sits in the real data path and CONTRIBUTING calls that transparency
// invariant, so this exists to make any change to the forwarding path, including
// a mechanical one like migrating off a deprecated hook, prove it altered
// nothing. Only Accept-Encoding is deliberately rewritten, because an observer
// cannot read a compressed body.
func TestProxyForwardsTheRequestUnchanged(t *testing.T) {
	var got *http.Request
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Clone(r.Context())
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}))
	defer target.Close()
	u, err := url.Parse(target.URL)
	if err != nil {
		t.Fatal(err)
	}

	var conns []string
	front := httptest.NewServer(httpProxyHandler(u, func(_ Direction, _ []byte, rt route) {
		if rt.conn != "" {
			conns = append(conns, rt.conn)
		}
	}))
	defer front.Close()

	req, err := http.NewRequest(http.MethodPost, front.URL+"/mcp?a=1&raw=%zz&b=2",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Method", "ping")
	req.Header.Set("Origin", "http://localhost:1234")
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	if got == nil {
		t.Fatal("the target was never reached")
	}
	if got.Host != u.Host {
		t.Fatalf("Host = %q, want the target's %q", got.Host, u.Host)
	}
	// The routing headers and everything else the client wrote arrive verbatim.
	for header, want := range map[string]string{
		"Accept":          "application/json, text/event-stream",
		"Mcp-Method":      "ping",
		"Origin":          "http://localhost:1234",
		"Accept-Encoding": "identity",
	} {
		if got := got.Header.Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
	// This hop is appended to whatever chain the client sent rather than replacing
	// it, and no X-Forwarded-Host or X-Forwarded-Proto is invented.
	if xff := got.Header.Get("X-Forwarded-For"); !strings.HasPrefix(xff, "203.0.113.9, ") {
		t.Errorf("X-Forwarded-For = %q, want the client's chain with this hop appended", xff)
	}
	for _, invented := range []string{"X-Forwarded-Host", "X-Forwarded-Proto", "Forwarded"} {
		if v := got.Header.Get(invented); v != "" {
			t.Errorf("%s = %q, a header the target never used to see", invented, v)
		}
	}
	// A query the net/url parser rejects still reaches the target, since dropping
	// part of a request is exactly what a transparent proxy must not do.
	if got.URL.RawQuery != "a=1&raw=%zz&b=2" {
		t.Errorf("RawQuery = %q, want it forwarded byte for byte", got.URL.RawQuery)
	}
	// The observed frames carry the client's address, which is what keeps two
	// clients that both start at JSON-RPC id 1 in separate id spaces.
	if len(conns) == 0 || conns[0] == "" {
		t.Fatalf("no frame carried a connection identity: %v", conns)
	}
}

// TestProxyCapturesTheSpecMandatedHeaders. check already gates on routing
// headers, but the rest of the transport's mandatory headers reached no frame,
// so no signal could be written against them. Content-Type was the sharpest
// case: the response side already read it to pick the SSE branch and then threw
// it away.
func TestProxyCapturesTheSpecMandatedHeaders(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}))
	defer target.Close()
	u, err := url.Parse(target.URL)
	if err != nil {
		t.Fatal(err)
	}

	var got []Envelope
	front := httptest.NewServer(httpProxyHandler(u, func(dir Direction, body []byte, rt route) {
		got = append(got, Envelope{Direction: dir, TransportHeaders: rt.headers})
	}))
	defer front.Close()

	req, err := http.NewRequest(http.MethodPost, front.URL+"/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://localhost:1234")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	var request, response *TransportHeaders
	for _, e := range got {
		if e.Direction == ClientToServer {
			request = e.TransportHeaders
		} else {
			response = e.TransportHeaders
		}
	}
	if request == nil {
		t.Fatal("the client frame carried no transport headers")
	}
	for field, want := range map[string]string{
		"Accept":      "application/json, text/event-stream",
		"ContentType": "application/json",
		"Origin":      "http://localhost:1234",
	} {
		var got string
		switch field {
		case "Accept":
			got = request.Accept
		case "ContentType":
			got = request.ContentType
		case "Origin":
			got = request.Origin
		}
		if got != want {
			t.Errorf("%s = %q, want %q", field, got, want)
		}
	}
	if response == nil || response.ContentType != "application/json" {
		t.Fatalf("the response frame did not carry its Content-Type: %+v", response)
	}
	// A pointer, not a value, so a log written before this existed stays
	// distinguishable from a request that genuinely carried none.
	if got := (&Envelope{}).TransportHeaders; got != nil {
		t.Fatalf("an envelope with nothing captured is not nil: %+v", got)
	}
}

// TestProxyKeepsEveryAuthChallenge. AuthChallenge is the one response header
// this proxy keeps verbatim, because a 401 without it is a dead end. Reading it
// with Header.Get kept only the first line, so a server offering DPoP beside
// Bearer had half its answer dropped before anything could read it.
func TestProxyKeepsEveryAuthChallenge(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("WWW-Authenticate", `Bearer realm="mcp", resource_metadata="https://x/.well-known/oauth-protected-resource"`)
		w.Header().Add("WWW-Authenticate", `DPoP algs="ES256"`)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"error":{"code":-32001,"message":"unauthorized"}}`)
	}))
	defer target.Close()
	u, err := url.Parse(target.URL)
	if err != nil {
		t.Fatal(err)
	}

	var challenge string
	front := httptest.NewServer(httpProxyHandler(u, func(dir Direction, _ []byte, rt route) {
		if dir == ServerToClient && rt.challenge != "" {
			challenge = rt.challenge
		}
	}))
	defer front.Close()

	req, err := http.NewRequest(http.MethodPost, front.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	for _, want := range []string{"Bearer", "resource_metadata", "DPoP", "ES256"} {
		if !strings.Contains(challenge, want) {
			t.Errorf("the captured challenge lost %q: %q", want, challenge)
		}
	}
}

// TestHTTPFramesReachTheSinkInSequenceOrder. An atomic counter makes every Seq
// distinct but says nothing about the order frames reach the sink in. Two
// concurrent requests arriving as 6 then 5 make the store's gap detector infer a
// dropped frame, and a capture that lost nothing then fails check --fail-on
// incomplete. RunStdio has held a lock across the emit for this reason since it
// hit the same thing.
func TestHTTPFramesReachTheSinkInSequenceOrder(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}))
	defer target.Close()
	u, err := url.Parse(target.URL)
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var seen []uint64
	// The sink is deliberately slow. Holding the lock across the emit serializes
	// these by construction, while releasing it after the increment lets every
	// waiting goroutine pile into the sink at once, so the reorder is reliable
	// rather than a race the test has to be lucky to catch.
	emit := newHTTPEmitter(HTTPConfig{SessionID: "s1", Label: "l"}, &orderSink{fn: func(e Envelope) {
		time.Sleep(time.Millisecond)
		mu.Lock()
		seen = append(seen, e.Seq)
		mu.Unlock()
	}})
	front := httptest.NewServer(httpProxyHandler(u, emit))
	defer front.Close()

	var wg sync.WaitGroup
	for i := range 60 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			req, err := http.NewRequest(http.MethodPost, front.URL+"/mcp",
				strings.NewReader(`{"jsonrpc":"2.0","id":`+strconv.Itoa(i)+`,"method":"ping"}`))
			if err != nil {
				return
			}
			if resp, err := http.DefaultClient.Do(req); err == nil {
				resp.Body.Close()
			}
		}(i)
	}
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	// The store's own gap arithmetic, run over the order the sink actually saw.
	var last, missing uint64
	for _, s := range seen {
		if s > last {
			if expected := last + 1; s > expected {
				missing += s - expected
			}
			last = s
		}
	}
	if missing > 0 {
		t.Fatalf("a capture that lost nothing reports %d missing frames out of %d, arrival order %v",
			missing, len(seen), seen)
	}
}

type orderSink struct{ fn func(Envelope) }

func (o *orderSink) Emit(e Envelope) { o.fn(e) }
func (o *orderSink) Close() error    { return nil }

// TestHTTPEmitterWritesNothingUntilTheFirstFrame is the reason the meta frame is
// built at startup but emitted lazily. ResolveSessionPath skips zero-byte logs so
// that a bare check or export means the last real capture rather than a listener
// somebody started and never called, and that listener is always the newest file
// in the sessions directory. Emitting eagerly would put a line in it and defeat
// the skip.
func TestHTTPEmitterWritesNothingUntilTheFirstFrame(t *testing.T) {
	sink := &captureSink{}
	emit := newHTTPEmitter(HTTPConfig{SessionID: "s", Label: "l", Target: "https://h/mcp"}, sink)

	if got := len(sink.byDir(DirectionMeta)); got != 0 {
		t.Fatalf("an idle proxy emitted %d meta frames, want 0", got)
	}

	emit(ClientToServer, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`), route{})

	meta := sink.byDir(DirectionMeta)
	if len(meta) != 1 {
		t.Fatalf("meta frames after the first request = %d, want 1", len(meta))
	}
	if meta[0].Seq != 1 {
		t.Fatalf("meta Seq = %d, want 1, since the store reads the session from the frame before the traffic", meta[0].Seq)
	}
	if meta[0].Transport != TransportHTTP {
		t.Fatalf("meta Transport = %q, want %q", meta[0].Transport, TransportHTTP)
	}
	if meta[0].SessionID != "s" || meta[0].ServerLabel != "l" {
		t.Fatalf("meta identity = %q/%q, want s/l", meta[0].SessionID, meta[0].ServerLabel)
	}

	first := sink.byDir(ClientToServer)
	if len(first) != 1 || first[0].Seq != 2 {
		t.Fatalf("first traffic frame = %+v, want one frame at Seq 2", first)
	}
	// The meta borrows the frame's own timestamp rather than reading the clock
	// under the lock. The frame reads it before locking, so a second reading here
	// would always be later and seq 1 would sort after seq 2.
	if !meta[0].TS.Equal(first[0].TS) {
		t.Fatalf("meta TS %v is not the frame's own %v", meta[0].TS, first[0].TS)
	}

	emit(ServerToClient, []byte(`{"jsonrpc":"2.0","id":1,"result":{}}`), route{})
	if got := len(sink.byDir(DirectionMeta)); got != 1 {
		t.Fatalf("meta frames after a second request = %d, want it emitted exactly once", got)
	}
}

// TestHTTPEmitterRecordsTheStrippedEndpoint checks the bytes that actually reach
// the log, not just EndpointForLog's return value, since the meta frame is the
// only place a target is written down and redaction is off by default.
func TestHTTPEmitterRecordsTheStrippedEndpoint(t *testing.T) {
	sink := &captureSink{}
	emit := newHTTPEmitter(HTTPConfig{SessionID: "s", Target: "https://u:sk-live-secret@api.example.com:8443/mcp?api_key=sk-live-secret&tenant=acme#frag"}, sink)
	emit(ClientToServer, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`), route{})

	meta := sink.byDir(DirectionMeta)
	if len(meta) != 1 {
		t.Fatalf("meta frames = %d, want 1", len(meta))
	}
	if strings.Contains(string(meta[0].Raw), "sk-live-secret") {
		t.Fatalf("the log carries the credential: %s", meta[0].Raw)
	}
	var got SessionMeta
	if err := json.Unmarshal(meta[0].Raw, &got); err != nil {
		t.Fatalf("meta frame is not a SessionMeta: %v", err)
	}
	const want = "https://[stripped]@api.example.com:8443/mcp?api_key=[stripped]&tenant=[stripped]"
	if got.Target != want {
		t.Fatalf("Target = %q, want %q", got.Target, want)
	}
	if len(got.Command) != 0 || got.CWD != "" {
		t.Fatalf("an HTTP session recorded a command to run: %+v", got)
	}
}

// TestHTTPTargetFragmentReachesNeitherTheServerNorTheLog pins the assumption
// behind dropping the fragment, which is that it was never on the wire to begin
// with. If Go ever forwarded it, dropping it would be losing something.
func TestHTTPTargetFragmentReachesNeitherTheServerNorTheLog(t *testing.T) {
	seen := make(chan string, 1)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case seen <- r.URL.RequestURI() + "|" + r.URL.Fragment:
		default:
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}))
	defer backend.Close()

	targetURL := backend.URL + "/mcp#never-sent"
	target, err := url.Parse(targetURL)
	if err != nil {
		t.Fatal(err)
	}
	sink := &captureSink{}
	front := httptest.NewServer(httpProxyHandler(target, newHTTPEmitter(HTTPConfig{SessionID: "s", Target: targetURL}, sink)))
	defer front.Close()

	resp, err := http.Post(front.URL+"/mcp", "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	got := <-seen
	if strings.Contains(got, "never-sent") {
		t.Fatalf("the backend saw the fragment in %q, so dropping it from the log loses what was on the wire", got)
	}
	meta := sink.byDir(DirectionMeta)
	if len(meta) != 1 || strings.Contains(string(meta[0].Raw), "never-sent") {
		t.Fatalf("meta = %+v, want exactly one frame with no fragment", meta)
	}
}

// TestEveryFrameOfAnExchangeCarriesItsNumber. A 401 or a 502 carries no JSON-RPC
// id, so without a number shared with the request it answers, the call it
// refused stayed pending for the rest of the capture and read as hung. The
// number has to reach every path a response can take, a plain body, a bodiless
// status, a batch split into elements, and the proxy's own 502.
func TestEveryFrameOfAnExchangeCarriesItsNumber(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case strings.Contains(string(body), `"refuse"`):
			w.Header().Set("WWW-Authenticate", `Bearer realm="mcp"`)
			w.WriteHeader(http.StatusUnauthorized)
		case strings.HasPrefix(string(body), "["):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[{"jsonrpc":"2.0","id":2,"result":{}},{"jsonrpc":"2.0","id":3,"result":{}}]`)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
		}
	}))
	u, err := url.Parse(target.URL)
	if err != nil {
		t.Fatal(err)
	}

	type frame struct {
		dir         Direction
		exchange    uint64
		status      int
		undelivered bool
	}
	var mu sync.Mutex
	var frames []frame
	front := httptest.NewServer(httpProxyHandler(u, func(dir Direction, _ []byte, rt route) {
		mu.Lock()
		frames = append(frames, frame{dir, rt.exchange, rt.status, rt.undelivered})
		mu.Unlock()
	}))
	defer front.Close()

	post := func(body string) {
		t.Helper()
		resp, err := http.Post(front.URL+"/mcp", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	post(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	post(`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"refuse"}}`)
	post(`[{"jsonrpc":"2.0","id":2,"method":"ping"},{"jsonrpc":"2.0","id":3,"method":"ping"}]`)
	// The target goes away, so the proxy answers this one itself.
	target.Close()
	post(`{"jsonrpc":"2.0","id":4,"method":"ping"}`)

	mu.Lock()
	defer mu.Unlock()
	byExchange := make(map[uint64][]frame)
	for _, f := range frames {
		if f.exchange == 0 {
			t.Fatalf("a frame carried no exchange number: %+v", f)
		}
		byExchange[f.exchange] = append(byExchange[f.exchange], f)
	}
	if len(byExchange) != 4 {
		t.Fatalf("exchanges = %d, want one per request: %+v", len(byExchange), frames)
	}
	statuses := map[int]bool{}
	for exchange, fs := range byExchange {
		requests, responses := 0, 0
		for _, f := range fs {
			if f.dir == ClientToServer {
				requests++
			} else {
				responses++
				statuses[f.status] = true
			}
		}
		if requests == 0 || responses == 0 {
			t.Errorf("exchange %d has %d request and %d response frames, want both sides", exchange, requests, responses)
		}
	}
	for _, status := range []int{http.StatusOK, http.StatusUnauthorized, http.StatusBadGateway} {
		if !statuses[status] {
			t.Errorf("no response with status %d was tied to its request: %+v", status, frames)
		}
	}
	// The one request mcpsnoop never delivered, because the target was gone, is
	// the one marked so, and its 502 is the only frame carrying the mark.
	for _, f := range frames {
		if f.undelivered != (f.status == http.StatusBadGateway) {
			t.Errorf("frame %+v: undelivered should mark exactly the proxy's own 502 for a refused connection", f)
		}
	}
}
