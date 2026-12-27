package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// captureSink collects envelopes for assertions.
type captureSink struct {
	mu   sync.Mutex
	envs []Envelope
}

func (c *captureSink) Emit(e Envelope) {
	c.mu.Lock()
	c.envs = append(c.envs, e)
	c.mu.Unlock()
}
func (c *captureSink) Close() error { return nil }

func (c *captureSink) byDir(d Direction) []Envelope {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []Envelope
	for _, e := range c.envs {
		if e.Direction == d {
			out = append(out, e)
		}
	}
	return out
}

// TestStdioTransparency uses `cat` as the wrapped "server", it echoes stdin to
// stdout. The proxy must pass bytes through verbatim and observe both
// directions.
func TestStdioTransparency(t *testing.T) {
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ping"}}` + "\n" +
		`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n"

	var out bytes.Buffer
	sink := &captureSink{}

	run, err := RunStdio(context.Background(), StdioConfig{
		Command:   []string{"cat"},
		Label:     "test",
		SessionID: "test-1",
		Sink:      sink,
		In:        strings.NewReader(input),
		Out:       &out,
		Err:       &bytes.Buffer{},
	})
	if err != nil {
		t.Fatalf("RunStdio: %v", err)
	}
	if run.ExitCode != 0 {
		t.Fatalf("exit code = %d, want 0", run.ExitCode)
	}

	// Passthrough must be byte-identical (cat echoes input to output).
	if out.String() != input {
		t.Fatalf("passthrough mismatch:\n got: %q\nwant: %q", out.String(), input)
	}

	c2s := sink.byDir(ClientToServer)
	s2c := sink.byDir(ServerToClient)
	if len(c2s) != 2 {
		t.Fatalf("c2s frames = %d, want 2", len(c2s))
	}
	if len(s2c) != 2 {
		t.Fatalf("s2c frames = %d, want 2", len(s2c))
	}

	// The first c2s frame should parse as a tools/call request.
	msg, ok := ParseRPC(c2s[0].Raw)
	if !ok {
		t.Fatalf("first c2s frame did not parse as JSON-RPC: %q", c2s[0].Raw)
	}
	if !msg.IsRequest() || msg.Method != "tools/call" {
		t.Fatalf("first frame: method=%q isRequest=%v, want tools/call request", msg.Method, msg.IsRequest())
	}
	// The second is a notification.
	msg2, _ := ParseRPC(c2s[1].Raw)
	if !msg2.IsNotification() {
		t.Fatalf("second frame should be a notification, got %+v", msg2)
	}
}

// TestStdioReportsExitCodeWhenServerExitsWithClientIdle guards the hang where the
// wrapped server exits on its own while the client keeps stdin open. The
// client->server pump blocks on that idle stdin forever, so RunStdio must await
// only the server-side pumps or it never reaps the process or reports the code.
func TestStdioReportsExitCodeWhenServerExitsWithClientIdle(t *testing.T) {
	blocked := make(chan struct{})
	defer close(blocked) // release the detached pump at test end
	in := readerFunc(func([]byte) (int, error) { <-blocked; return 0, io.EOF })

	type result struct {
		code int
		err  error
	}
	done := make(chan result, 1)
	go func() {
		run, err := RunStdio(context.Background(), StdioConfig{
			Command:   []string{"sh", "-c", "exit 3"},
			SessionID: "exit-test",
			Sink:      &captureSink{},
			In:        in,
			Out:       &bytes.Buffer{},
			Err:       &bytes.Buffer{},
		})
		done <- result{run.ExitCode, err}
	}()

	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("RunStdio: %v", r.err)
		}
		if r.code != 3 {
			t.Fatalf("exit code = %d, want 3", r.code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunStdio hung waiting on the idle client->server pump")
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// TestStdioStopLetsTheServerShutDown cancels the context, which is what SIGTERM
// and Ctrl-C do to the wrapper. The server gets a SIGTERM and a second to act on
// it, its own exit code is the one reported, and neither a server that ignores
// the signal nor a child left holding its pipes keeps the wrapper waiting.
func TestStdioStopLetsTheServerShutDown(t *testing.T) {
	for _, tc := range []struct {
		name   string
		script string // prints one line once it is ready to be stopped
		want   int
		killed bool // only the kill after the grace ends it
	}{
		{name: "exits with its own code", script: `trap "exit 7" TERM; echo ready; while :; do sleep 0.05; done`, want: 7},
		{name: "exits 0", script: `trap "exit 0" TERM; echo ready; while :; do sleep 0.05; done`, want: 0},
		{name: "ignores the signal", script: `trap "" TERM; echo ready; while :; do sleep 0.05; done`, want: -1, killed: true},
		{name: "leaves a child holding the pipes", script: `sleep 30 & echo ready; wait`, want: -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			blocked := make(chan struct{})
			defer close(blocked) // release the detached pump at test end
			in := readerFunc(func([]byte) (int, error) { <-blocked; return 0, io.EOF })

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			stopped := make(chan time.Time, 1)
			out := writerFunc(func(p []byte) (int, error) {
				select {
				case stopped <- time.Now():
					cancel()
				default:
				}
				return len(p), nil
			})

			type result struct {
				code, unrecorded int
				err              error
			}
			done := make(chan result, 1)
			go func() {
				run, err := RunStdio(ctx, StdioConfig{
					Command:   []string{"sh", "-c", tc.script},
					SessionID: "stop-test",
					Sink:      &captureSink{},
					In:        in,
					Out:       out,
					Err:       io.Discard,
				})
				done <- result{run.ExitCode, run.Unrecorded, err}
			}()

			select {
			case r := <-done:
				if r.err != nil {
					t.Fatalf("RunStdio after a stop: %v", r.err)
				}
				if r.code != tc.want {
					t.Fatalf("exit code after a stop = %d, want %d", r.code, tc.want)
				}
				if r.unrecorded != 0 {
					t.Fatalf("%d frame(s) read before the stop were left out of the capture, want 0", r.unrecorded)
				}
				if took := time.Since(<-stopped); tc.killed && took < time.Second {
					t.Fatalf("the server was killed %s after the stop, want at least 1s", took)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("RunStdio still had not returned 10s after the stop")
			}
		})
	}
}

// TestStdioStopReportsAFrameLeftOutOfTheCapture stops the server while its last
// stderr line is going out to a writer that will not take it. Nothing can
// interrupt such a writer and the stop has to stay bounded, so the run ends
// without the line. The result has to say so, and must not leave the sink to
// find out later: the caller closes the sink and reads the drop count once, and
// a frame reaching it after that was lost with the capture reading as whole. A
// frame the server sent behind the line goes out with a Seq that shows the gap.
func TestStdioStopReportsAFrameLeftOutOfTheCapture(t *testing.T) {
	// On TERM the server writes the stderr line, waits for a word from the
	// client, answers on stdout and exits 0. The word is sent only once the line
	// is stuck in the writer, so the answer takes a later place whatever the
	// scheduling.
	const script = `trap "echo final >&2; read go; echo '{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"content\":[]}}'; exit 0" TERM; echo ready; while :; do sleep 0.05; done`

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stuck := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	errW := writerFunc(func(p []byte) (int, error) {
		once.Do(func() { close(stuck) })
		<-release
		return len(p), nil
	})
	goAhead := make(chan struct{})
	blocked := make(chan struct{})
	defer close(blocked) // release the detached pump at test end
	sent := false
	in := readerFunc(func(p []byte) (int, error) {
		if !sent {
			<-goAhead
			sent = true
			return copy(p, "go\n"), nil
		}
		<-blocked
		return 0, io.EOF
	})
	var stoppedAt time.Time
	var stopOnce sync.Once
	out := writerFunc(func(p []byte) (int, error) {
		stopOnce.Do(func() {
			stoppedAt = time.Now()
			cancel()
		})
		return len(p), nil
	})
	var captured bytes.Buffer
	sink := NewAsyncSink(&captured, 0)

	done := make(chan StdioResult, 1)
	failed := make(chan error, 1)
	go func() {
		run, err := RunStdio(ctx, StdioConfig{
			Command:   []string{"sh", "-c", script},
			SessionID: "left-out",
			Sink:      sink,
			In:        in,
			Out:       out,
			Err:       errW,
		})
		done <- run
		failed <- err
	}()

	select {
	case <-stuck:
	case <-time.After(10 * time.Second):
		t.Fatal("the server's last stderr line never reached the writer")
	}
	close(goAhead)
	var run StdioResult
	select {
	case run = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("RunStdio still had not returned 10s after the stop")
	}
	if err := <-failed; err != nil {
		t.Fatalf("RunStdio after a stop: %v", err)
	}
	if run.ExitCode != 0 {
		t.Fatalf("exit code after a stop = %d, want 0", run.ExitCode)
	}
	if run.Unrecorded != 1 {
		t.Fatalf("Unrecorded = %d, want the 1 frame the stuck writer held", run.Unrecorded)
	}
	if took := time.Since(stoppedAt); took < stopGrace {
		t.Fatalf("RunStdio returned %s after the stop, without giving the stuck pump its grace", took)
	}

	if n := sink.Dropped(); n != 0 {
		t.Fatalf("the sink dropped %d envelope(s) before it was closed, want 0", n)
	}
	if err := sink.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	var got []string
	for line := range strings.Lines(captured.String()) {
		var env Envelope
		if err := json.Unmarshal([]byte(line), &env); err != nil {
			t.Fatalf("captured line %q does not decode: %v", line, err)
		}
		frame := env.Text
		if len(env.Raw) > 0 {
			frame = string(env.Raw)
		}
		if env.Direction == DirectionMeta {
			frame = "" // the session's description, which names this machine
		}
		if frame != "" {
			frame = " " + frame
		}
		got = append(got, fmt.Sprintf("%d %s%s", env.Seq, env.Direction, frame))
	}
	want := []string{
		"1 meta",
		"2 s2c ready",
		"4 c2s go",
		`5 s2c {"jsonrpc":"2.0","id":1,"result":{"content":[]}}`,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the capture holds\n%s\nwant\n%s\nwith the stderr line's Seq left out", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// Nothing marks the end of a pump, so this can catch a late emit but cannot
	// prove there was none. TestRecorderAbandonEndsTheRecording holds the
	// recorder to that.
	close(release)
	time.Sleep(100 * time.Millisecond)
	if n := sink.Dropped(); n != 0 {
		t.Fatalf("the sink was handed %d envelope(s) after it was closed, so the count the caller read was not final", n)
	}
}

// TestRecorderAbandonEndsTheRecording holds the recorder to what a stop relies
// on. abandon emits what was settled behind an outstanding place, leaves a gap
// where the outstanding place was and says so, and from then on nothing a pump
// settles reaches the sink, so the drop count a caller reads after closing the
// sink is final.
func TestRecorderAbandonEndsTheRecording(t *testing.T) {
	sink := &captureSink{}
	rec := newRecorder(sink)
	outstanding := rec.take()
	behind := rec.take()
	rec.fill(behind, &Envelope{Direction: ServerStderr, Text: "behind"})
	if len(sink.envs) != 0 {
		t.Fatalf("a frame settled behind an outstanding place was emitted %d time(s), want it to wait", len(sink.envs))
	}

	if left := rec.abandon(); left != 1 {
		t.Fatalf("abandon reported %d frame(s) left out, want 1", left)
	}
	if len(sink.envs) != 1 || sink.envs[0].Text != "behind" || sink.envs[0].Seq != 2 {
		t.Fatalf("after abandon the sink holds %+v, want \"behind\" alone at Seq 2, behind the gap", sink.envs)
	}

	rec.fill(outstanding, &Envelope{Direction: ServerStderr, Text: "late"})
	rec.fill(rec.take(), &Envelope{Direction: ServerToClient, Text: "later"})
	if len(sink.envs) != 1 {
		t.Fatalf("the sink was handed %d envelope(s) after abandon, want none", len(sink.envs)-1)
	}
}

// TestParseRPCResponse checks response classification.
func TestParseRPCResponse(t *testing.T) {
	msg, ok := ParseRPC([]byte(`{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`))
	if !ok || !msg.IsResponse() {
		t.Fatalf("expected a response, got ok=%v msg=%+v", ok, msg)
	}
	emsg, ok := ParseRPC([]byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"no"}}`))
	if !ok || !emsg.IsResponse() || emsg.Error == nil {
		t.Fatalf("expected an error response, got ok=%v msg=%+v", ok, emsg)
	}
}

// TestStdioNonJSONLine feeds a stray non-JSON line through `cat`, which echoes
// it, so the line appears in both directions. A json.RawMessage cannot hold
// non-JSON bytes, so the shim must carry the line as Text, otherwise the
// envelope fails to encode and the frame is silently dropped before the hub.
func TestStdioNonJSONLine(t *testing.T) {
	const stray = "[debug] not json-rpc"
	input := stray + "\n" +
		`{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"

	var out bytes.Buffer
	sink := &captureSink{}
	run, err := RunStdio(context.Background(), StdioConfig{
		Command:   []string{"cat"},
		Label:     "test",
		SessionID: "test-nonjson",
		Sink:      sink,
		In:        strings.NewReader(input),
		Out:       &out,
		Err:       &bytes.Buffer{},
	})
	if err != nil || run.ExitCode != 0 {
		t.Fatalf("RunStdio: err=%v code=%d", err, run.ExitCode)
	}
	if out.String() != input {
		t.Fatalf("passthrough mismatch:\n got: %q\nwant: %q", out.String(), input)
	}

	for _, dir := range []Direction{ClientToServer, ServerToClient} {
		envs := sink.byDir(dir)
		if len(envs) != 2 {
			t.Fatalf("%s frames = %d, want 2", dir, len(envs))
		}
		got := envs[0]
		if len(got.Raw) != 0 || got.Text != stray {
			t.Fatalf("%s stray line: raw=%q text=%q, want it carried as Text %q", dir, got.Raw, got.Text, stray)
		}
		// The real failure mode this guards, the envelope must actually encode.
		if err := json.NewEncoder(io.Discard).Encode(got); err != nil {
			t.Fatalf("%s stray envelope failed to encode: %v", dir, err)
		}
		// The following JSON-RPC line still travels in Raw and parses.
		if _, ok := ParseRPC(envs[1].Raw); !ok {
			t.Fatalf("%s second frame should parse as JSON-RPC, raw=%q", dir, envs[1].Raw)
		}
	}
}

// TestPumpFramesFlagsTruncated checks that stdio observation marks an oversized
// line as truncated, so the store reports a capped copy rather than diagnosing
// the server's stream as corrupted.
//
// The cap is an argument rather than a package variable a test lowers: mutating
// shared state to reach a branch leaves the branch reachable from anywhere, and
// this package runs its taps from goroutines.
func TestPumpFramesFlagsTruncated(t *testing.T) {
	const observeCap = 32
	line := strings.Repeat("x", 48) + "\n"

	var out bytes.Buffer
	var truncated bool
	var observed []byte
	pumpFrames(strings.NewReader(line), &out, observeCap, newRecorder(NopSink()), func(_ place, l []byte, tr bool) {
		observed = append([]byte(nil), l...)
		truncated = tr
	}, nil, false, nil)

	// Forwarding first: the observer's cap must never reach the data path.
	if out.String() != line {
		t.Fatalf("passthrough mismatch: got %q want %q", out.String(), line)
	}
	if !truncated {
		t.Fatal("expected truncated=true for an oversized stdio line")
	}
	if len(observed) != observeCap {
		t.Fatalf("observed len = %d, want %d", len(observed), observeCap)
	}
	// The copy stops short of the terminator, so nothing may be stripped as one.
	// Every byte here is content, and a line that lost one to terminator handling
	// would come back shorter than the cap.
	if strings.Trim(string(observed), "x") != "" {
		t.Fatalf("a truncated copy lost content to terminator stripping: %q", observed)
	}
}

// TestPumpFramesLeavesAWholeLineUnflagged pins the other side. A cap that always
// trips would satisfy the test above while flagging every frame of a real
// session, and the terminator must still be stripped when it is actually there.
func TestPumpFramesLeavesAWholeLineUnflagged(t *testing.T) {
	const frame = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`

	var out bytes.Buffer
	var truncated bool
	var observed []byte
	pumpFrames(strings.NewReader(frame+"\r\n"), &out, maxFrameBytes, newRecorder(NopSink()), func(_ place, l []byte, tr bool) {
		observed = append([]byte(nil), l...)
		truncated = tr
	}, nil, false, nil)

	if truncated {
		t.Fatal("a line well inside the cap must not be flagged")
	}
	if string(observed) != frame {
		t.Fatalf("observed %q, want the frame without its CRLF: %q", observed, frame)
	}
}

// TestTruncatedFrameSurvivesTheSink is the regression the truncation flag turns
// on. Envelope.Raw is a json.RawMessage, and both sinks encode the envelope with
// encoding/json, which validates it. A truncated frame is a fragment and so is
// never valid JSON, so putting one in Raw makes the whole envelope fail to
// marshal. The two sinks answer that differently and both badly: AsyncSink
// discards the write, so the frame never reaches the trace file, and SocketSink
// reads the error as the hub having gone away and drops the connection.
//
// splitObserved is what keeps that from happening: a fragment goes to Text,
// which encodes fine, and the flag is what says the copy is short.
func TestTruncatedFrameSurvivesTheSink(t *testing.T) {
	// Valid JSON in full, a fragment once capped, which is the shape of every
	// frame this path exists for.
	full := `{"jsonrpc":"2.0","id":1,"result":{"content":"` + strings.Repeat("y", 64) + `"}}`
	fragment := full[:40]
	if json.Valid([]byte(fragment)) {
		t.Fatal("this test needs a prefix that is not valid JSON on its own")
	}

	var buf bytes.Buffer
	sink := NewAsyncSink(&buf, 16)
	raw, text := splitObserved([]byte(fragment))
	sink.Emit(Envelope{
		SessionID: "s1", ServerLabel: "srv", Seq: 1, TS: time.Now(),
		Direction: ServerToClient, Transport: TransportStdio,
		Raw: raw, Text: text, Truncated: true,
	})
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}

	var env Envelope
	if err := json.Unmarshal(buf.Bytes(), &env); err != nil {
		t.Fatalf("the truncated frame never reached the sink: %v (wrote %q)", err, buf.String())
	}
	if !env.Truncated {
		t.Fatal("the frame should arrive flagged truncated")
	}
	if len(env.Raw) != 0 {
		t.Fatalf("a fragment must not travel in Raw, it is not valid JSON: %s", env.Raw)
	}
	if env.Text != fragment {
		t.Fatalf("the fragment should survive in Text, got %q", env.Text)
	}
}

// TestStdioSeqReachesTheSinkInOrder. Three pumps call emit at once, the client,
// the server and stderr. An atomic counter only makes each number unique, not the
// order they reach the sink in, and the store infers a dropped frame from a
// forward jump in Seq, so a pair that arrived swapped was counted as loss on a
// capture that had lost nothing. That invented figure reached
// `check --fail-on incomplete`, the JSON export, the HAR comment, the OTLP
// attributes and the TUI banner alike.
func TestStdioSeqReachesTheSinkInOrder(t *testing.T) {
	const frames = 8000
	var input strings.Builder
	for i := range frames {
		fmt.Fprintf(&input, `{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"ping"}}`+"\n", i+1)
	}
	// A wrapped server that echoes every line and writes to stderr at the same
	// time, so all three pumps are live together.
	script := `while IFS= read -r line; do printf '%s\n' "$line"; printf 'noise\n' >&2; done`

	sink := &orderedSink{}
	run, err := RunStdio(context.Background(), StdioConfig{
		Command:   []string{"/bin/sh", "-c", script},
		Label:     "test",
		SessionID: "order-1",
		Sink:      sink,
		In:        strings.NewReader(input.String()),
		Out:       io.Discard,
		Err:       io.Discard,
	})
	if err != nil {
		t.Fatalf("RunStdio: %v", err)
	}
	if run.ExitCode != 0 {
		t.Fatalf("exit code = %d, want 0", run.ExitCode)
	}
	if sink.outOfOrder > 0 {
		t.Fatalf("%d of %d envelopes reached the sink out of Seq order, which the store counts as dropped frames",
			sink.outOfOrder, sink.count)
	}
	if sink.count < frames {
		t.Fatalf("only %d envelopes observed, want at least %d", sink.count, frames)
	}
}

// TestStdioRecordsALineBeforeTheAnswerToIt. A peer can answer a line the moment
// it is forwarded, and the pump on the other side then records the answer while
// the first pump is still on its way to recording the line. Numbered as they
// were observed, the capture showed a client answering a request it had not yet
// been sent, and a replay, which plans from that order, sent the answer before
// the request it answers.
//
// The client here answers the server's request from inside the write that
// delivers it, and holds that write until its answer is recorded, or until it
// has waited long enough to know the answer is held back, which forces the
// interleaving rather than hoping for it.
func TestStdioRecordsALineBeforeTheAnswerToIt(t *testing.T) {
	const (
		request = `{"jsonrpc":"2.0","id":"q1","method":"roots/list"}`
		answer  = `{"jsonrpc":"2.0","id":"q1","result":{"roots":[]}}`
	)
	sink := &captureSink{}
	inR, inW := io.Pipe()
	client := &answeringClient{sink: sink, in: inW, trigger: request, answer: answer}

	run, err := RunStdio(context.Background(), StdioConfig{
		Command:   []string{"/bin/sh", "-c", `printf '%s\n' '` + request + `'; IFS= read -r line`},
		Label:     "test",
		SessionID: "causal-1",
		Sink:      sink,
		In:        inR,
		Out:       client,
		Err:       io.Discard,
	})
	if err != nil || run.ExitCode != 0 {
		t.Fatalf("RunStdio: code %d, %v", run.ExitCode, err)
	}
	var asked, answered *Envelope
	sink.mu.Lock()
	defer sink.mu.Unlock()
	for i, e := range sink.envs {
		switch {
		case e.Direction == ServerToClient && string(e.Raw) == request:
			asked = &sink.envs[i]
		case e.Direction == ClientToServer && string(e.Raw) == answer:
			answered = &sink.envs[i]
		}
	}
	if asked == nil || answered == nil {
		t.Fatalf("missing frames in %+v", sink.envs)
	}
	if asked.Seq >= answered.Seq || answered.TS.Before(asked.TS) {
		t.Fatalf("the answer was recorded at seq %d, %s, before the request it answers at seq %d, %s",
			answered.Seq, answered.TS.Format(time.RFC3339Nano), asked.Seq, asked.TS.Format(time.RFC3339Nano))
	}
}

// answeringClient is a client that answers a line the moment it arrives.
type answeringClient struct {
	sink    *captureSink
	in      *io.PipeWriter
	trigger string
	answer  string
	buf     bytes.Buffer
}

func (c *answeringClient) Write(p []byte) (int, error) {
	c.buf.Write(p)
	if !strings.Contains(c.buf.String(), c.trigger+"\n") {
		return len(p), nil
	}
	c.buf.Reset()
	go func() {
		_, _ = c.in.Write([]byte(c.answer + "\n"))
		_ = c.in.Close()
	}()
	// Held until the answer is recorded, which is the interleaving that inverted
	// the capture, or until it is plainly being held back for the request.
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) && len(c.sink.byDir(ClientToServer)) == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	return len(p), nil
}

type orderedSink struct {
	mu         sync.Mutex
	last       uint64
	count      int
	outOfOrder int
}

func (s *orderedSink) Emit(e Envelope) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.Seq <= s.last {
		s.outOfOrder++
	}
	s.last = e.Seq
	s.count++
}

func (s *orderedSink) Close() error { return nil }
