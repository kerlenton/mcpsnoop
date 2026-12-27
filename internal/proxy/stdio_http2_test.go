package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// http2Frames stands in for what a client writes after the preface, an empty
// SETTINGS frame and then frames with a newline inside their bytes. Nothing
// decodes them, so only their shape matters: binary, and cut by a newline where
// a line reader would split them.
const http2Frames = "\x00\x00\x00\x04\x00\x00\x00\x00\x00" +
	"\x00\x00\x0c\x01\x04\x00\x00\x00\x01\x0b/replay\n\x00\x00\x00\x04\x08\x00\x00\x00\x00"

// http2Helper returns the command of TestStdioHTTP2HelperServer for a test. The
// server echoes its first lines lines, keeps the next skip bytes, and echoes
// the rest. A server that echoed the preface back would put pieces of it on the
// server's side of the pumps before the switch could be known, which no real
// server does, since it answers a preface with frames and only once the preface
// is whole.
func http2Helper(t *testing.T, lines, skip int) []string {
	t.Helper()
	t.Setenv("MCPSNOOP_HTTP2_HELPER", fmt.Sprintf("lines=%d,skip=%d", lines, skip))
	return []string{os.Args[0], "-test.run=^TestStdioHTTP2HelperServer$"}
}

// TestStdioHTTP2HelperServer is that server, run as a subprocess. It says so on
// stderr once 16 of the bytes it keeps have arrived.
func TestStdioHTTP2HelperServer(t *testing.T) {
	spec := os.Getenv("MCPSNOOP_HTTP2_HELPER")
	if spec == "" {
		return
	}
	var lines, skip int
	if _, err := fmt.Sscanf(spec, "lines=%d,skip=%d", &lines, &skip); err != nil {
		os.Exit(2)
	}
	r := bufio.NewReader(os.Stdin)
	for range lines {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			_, _ = os.Stdout.Write(line)
		}
		if err != nil {
			os.Exit(0)
		}
	}
	kept := make([]byte, skip)
	if _, err := io.ReadFull(r, kept[:min(16, skip)]); err != nil {
		os.Exit(3)
	}
	fmt.Fprintln(os.Stderr, "helper: got 16 bytes")
	if _, err := io.ReadFull(r, kept[min(16, skip):]); err != nil {
		os.Exit(3)
	}
	_, _ = io.Copy(os.Stdout, r)
	os.Exit(0)
}

// runStdio feeds input through a wrapped command and returns what the client
// got, what the sink was given and what went to stderr.
func runStdio(t *testing.T, command []string, input string) (string, *captureSink, string) {
	t.Helper()
	return runStdioReader(t, command, strings.NewReader(input))
}

func runStdioReader(t *testing.T, command []string, in io.Reader) (string, *captureSink, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	sink := &captureSink{}
	run, err := RunStdio(context.Background(), StdioConfig{
		Command:   command,
		Label:     "test",
		SessionID: "http2",
		Sink:      sink,
		In:        in,
		Out:       &out,
		Err:       &errOut,
	})
	if err != nil || run.ExitCode != 0 {
		t.Fatalf("RunStdio: code %d, %v", run.ExitCode, err)
	}
	return out.String(), sink, errOut.String()
}

// pacedReader hands out its parts one per read with a pause before each, the
// way a peer writes in pieces.
type pacedReader struct {
	parts []string
	gap   time.Duration
	done  int
}

func (r *pacedReader) Read(p []byte) (int, error) {
	if r.done == len(r.parts) {
		return 0, io.EOF
	}
	if r.done > 0 {
		time.Sleep(r.gap)
	}
	n := copy(p, r.parts[r.done])
	r.done++
	return n, nil
}

// TestStdioHTTP2PrefaceAtByteZero. A client that speaks only the 2027-03-30
// revision sends the preface as its first bytes. The pump must say so in one
// frame and on stderr, and from there on pass the frames of both directions
// without reading them as lines.
func TestStdioHTTP2PrefaceAtByteZero(t *testing.T) {
	rest := http2Frames + "\n" + http2Frames
	out, sink, errOut := runStdio(t, http2Helper(t, 0, len(http2Preface)), http2Preface+rest)
	if out != rest {
		t.Fatalf("passthrough mismatch:\n got: %q\nwant: %q", out, rest)
	}

	c2s := sink.byDir(ClientToServer)
	if len(c2s) != 1 {
		t.Fatalf("c2s frames = %d, want the one that says the client switched: %+v", len(c2s), c2s)
	}
	sw := c2s[0]
	if !sw.HTTP2Switch || sw.Text != "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n" || len(sw.Raw) != 0 {
		t.Fatalf("switch frame: http2_switch=%v text=%q raw=%q", sw.HTTP2Switch, sw.Text, sw.Raw)
	}
	if sw.Seq != 2 {
		t.Fatalf("switch frame is seq %d, want 2, after the session meta", sw.Seq)
	}
	// The failure the Text route exists for: the envelope has to encode.
	if err := json.NewEncoder(bytes.NewBuffer(nil)).Encode(sw); err != nil {
		t.Fatalf("switch envelope failed to encode: %v", err)
	}
	if got := sink.byDir(ServerToClient); len(got) != 0 {
		t.Fatalf("s2c frames = %d, want none: what came back is HTTP/2 and nothing after the switch is decoded: %+v", len(got), got)
	}
	if n := strings.Count(errOut, http2SwitchNotice); n != 1 {
		t.Fatalf("the notice is on stderr %d times, want once:\n%s", n, errOut)
	}
}

// TestStdioHTTP2PrefaceAfterTheFirstRequest. A client that speaks more than one
// revision asks the server what it speaks first, and sends the preface after
// that one request. Everything before the switch is recorded as before, the
// switch is one frame, and nothing after it.
func TestStdioHTTP2PrefaceAfterTheFirstRequest(t *testing.T) {
	const probe = `{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`
	input := probe + "\n" + http2Preface + http2Frames

	out, sink, errOut := runStdio(t, http2Helper(t, 1, len(http2Preface)), input)
	if out != probe+"\n"+http2Frames {
		t.Fatalf("passthrough mismatch:\n got: %q", out)
	}
	c2s := sink.byDir(ClientToServer)
	if len(c2s) != 2 {
		t.Fatalf("c2s frames = %d, want the probe and the switch: %+v", len(c2s), c2s)
	}
	if string(c2s[0].Raw) != probe || c2s[0].HTTP2Switch {
		t.Fatalf("first frame: raw=%q http2_switch=%v, want the probe", c2s[0].Raw, c2s[0].HTTP2Switch)
	}
	if !c2s[1].HTTP2Switch || c2s[1].Seq != 3 {
		t.Fatalf("second frame: http2_switch=%v seq=%d, want the switch at seq 3", c2s[1].HTTP2Switch, c2s[1].Seq)
	}
	// The server may have echoed the probe before the switch was seen, so one
	// frame can have been recorded from it, and it is the probe if so. What it
	// echoed after that is never recorded.
	for _, e := range sink.byDir(ServerToClient) {
		if string(e.Raw) != probe || e.HTTP2Switch {
			t.Fatalf("an s2c frame after the switch was decoded: raw=%q text=%q", e.Raw, e.Text)
		}
	}
	if n := strings.Count(errOut, http2SwitchNotice); n != 1 {
		t.Fatalf("the notice is on stderr %d times, want once:\n%s", n, errOut)
	}
}

// TestStdioHTTP2SwitchKeepsBothSidesForwarding. After the switch the frames
// arrive in pieces, spread out and with a line break inside them, on the way to
// the server and so on the way back from one that echoes. Every piece passes as
// it is, none is read as a line, and the server's stderr keeps flowing.
func TestStdioHTTP2SwitchKeepsBothSidesForwarding(t *testing.T) {
	probe := `{"jsonrpc":"2.0","id":1,"method":"server/discover"}` + "\n"
	pieces := []string{http2Frames[:17], "a\nb\xffc", "\n" + http2Frames + "\n"}
	in := &pacedReader{parts: append([]string{probe + http2Preface}, pieces...), gap: 80 * time.Millisecond}
	out, sink, errOut := runStdioReader(t, http2Helper(t, 1, len(http2Preface)), in)

	want := probe + strings.Join(pieces, "")
	if out != want {
		t.Fatalf("passthrough mismatch:\n got: %q\nwant: %q", out, want)
	}
	var switches int
	for _, e := range sink.envs {
		if e.HTTP2Switch {
			switches++
		}
	}
	if switches != 1 {
		t.Fatalf("switch frames = %d, want 1", switches)
	}
	// The probe may have been echoed before the switch was seen. Nothing the
	// server sent after it is read as a line.
	for _, e := range sink.byDir(ServerToClient) {
		if string(e.Raw) != strings.TrimSpace(probe) {
			t.Fatalf("a frame from the server was read as a line: raw=%q text=%q", e.Raw, e.Text)
		}
	}
	for _, line := range []string{"helper: got 16 bytes", http2SwitchNotice} {
		if n := strings.Count(errOut, line); n != 1 {
			t.Fatalf("%q is on stderr %d times, want once:\n%s", line, n, errOut)
		}
	}
}

// forwardsAsItArrives writes the first line of the preface, waits until the
// wrapped server says it has those 16 bytes, writes rest, and returns what the
// client got, what the sink was given and what went to stderr. A pump that held
// a start of the preface back until more of it arrived fails here by timeout.
func forwardsAsItArrives(t *testing.T, rest string) (string, *captureSink, string) {
	t.Helper()
	command := http2Helper(t, 0, len(http2Preface))
	inR, inW := io.Pipe()
	var out bytes.Buffer
	errOut := &syncWriter{Writer: &bytes.Buffer{}}
	sink := &captureSink{}
	done := make(chan error, 1)
	go func() {
		_, err := RunStdio(context.Background(), StdioConfig{
			Command:   command,
			Label:     "test",
			SessionID: "http2",
			Sink:      sink,
			In:        inR,
			Out:       &out,
			Err:       errOut,
		})
		done <- err
	}()
	stderr := func() string {
		errOut.mu.Lock()
		defer errOut.mu.Unlock()
		return errOut.Writer.(*bytes.Buffer).String()
	}
	go func() { _, _ = inW.Write([]byte(http2Preface[:16])) }()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(stderr(), "helper: got 16 bytes") {
		if time.Now().After(deadline) {
			inW.Close()
			<-done
			t.Fatal("the first line of the preface did not reach the server until more of it was written")
		}
		time.Sleep(5 * time.Millisecond)
	}
	go func() {
		_, _ = inW.Write([]byte(rest))
		_ = inW.Close()
	}()
	if err := <-done; err != nil {
		t.Fatalf("RunStdio: %v", err)
	}
	return out.String(), sink, stderr()
}

// TestStdioForwardsThePrefaceAsItArrives. Only the recording of a line that
// starts like the preface waits for the bytes that say what it is. The bytes go
// out as they are read, since a client may write the preface in pieces and a
// server that has part of it is waiting for the rest.
func TestStdioForwardsThePrefaceAsItArrives(t *testing.T) {
	out, sink, errOut := forwardsAsItArrives(t, http2Preface[16:]+http2Frames)
	if out != http2Frames {
		t.Fatalf("passthrough mismatch:\n got: %q", out)
	}
	c2s := sink.byDir(ClientToServer)
	if len(c2s) != 1 || !c2s[0].HTTP2Switch || c2s[0].Text != http2Preface {
		t.Fatalf("c2s frames = %+v, want the one that says the client switched, with the whole preface", c2s)
	}
	if got := sink.byDir(ServerToClient); len(got) != 0 {
		t.Fatalf("s2c frames = %d, want none: %+v", len(got), got)
	}
	if n := strings.Count(errOut, http2SwitchNotice); n != 1 {
		t.Fatalf("the notice is on stderr %d times, want once:\n%s", n, errOut)
	}
}

// TestStdioForwardsALookAlikeAsItArrives is the other outcome of the same wait.
// The line was not the preface, and it is recorded as the non-JSON line it is.
func TestStdioForwardsALookAlikeAsItArrives(t *testing.T) {
	const frame = `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"
	rest := "not a switch\n" + frame
	// The server keeps the rest of the 24 bytes it was told to keep, which are
	// the first 8 of rest, and echoes what follows.
	out, sink, errOut := forwardsAsItArrives(t, rest)
	if out != rest[8:] {
		t.Fatalf("passthrough mismatch:\n got: %q\nwant: %q", out, rest[8:])
	}
	var texts []string
	for _, e := range sink.byDir(ClientToServer) {
		if e.HTTP2Switch {
			t.Fatalf("a line that is not the preface was taken for the switch: %+v", e)
		}
		if len(e.Raw) == 0 {
			texts = append(texts, e.Text)
		}
	}
	if !slices.Equal(texts, []string{"PRI * HTTP/2.0", "not a switch"}) {
		t.Fatalf("non-JSON lines recorded = %q", texts)
	}
	if strings.Contains(errOut, http2SwitchNotice) {
		t.Fatalf("the switch was announced:\n%s", errOut)
	}
}

// TestStdioLineThatStartsLikeThePreface. A line can begin with the first bytes
// of the preface and not be it, and the stream can end inside them. Neither is
// a switch: the bytes are a non-JSON line like any other, and they reach the
// server unchanged.
func TestStdioLineThatStartsLikeThePreface(t *testing.T) {
	const firstLine = "PRI * HTTP/2.0\r\n"
	const frame = `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"
	for name, tc := range map[string]struct {
		in   string
		want []string
	}{
		"the next bytes are not the preface":   {in: firstLine + "not a switch\n" + frame, want: []string{"PRI * HTTP/2.0", "not a switch"}},
		"the stream ends inside it":            {in: "PRI * HT", want: []string{"PRI * HT"}},
		"the stream ends at its first line":    {in: firstLine, want: []string{"PRI * HTTP/2.0"}},
		"it comes after other bytes":           {in: "xx" + http2Preface + "\n", want: []string{"xxPRI * HTTP/2.0", "SM"}},
		"its third line is not the preface":    {in: firstLine + "\r\nSX\r\n", want: []string{"PRI * HTTP/2.0", "SX"}},
		"the stream ends before its last line": {in: firstLine + "\r\nSM\r\n", want: []string{"PRI * HTTP/2.0", "SM"}},
	} {
		out, sink, errOut := runStdio(t, []string{"cat"}, tc.in)
		if out != tc.in {
			t.Fatalf("%s: passthrough mismatch:\n got: %q\nwant: %q", name, out, tc.in)
		}
		var texts []string
		for _, e := range sink.byDir(ClientToServer) {
			if e.HTTP2Switch {
				t.Fatalf("%s: a line that is not the preface was taken for the switch: %+v", name, e)
			}
			if len(e.Raw) == 0 {
				texts = append(texts, e.Text)
			}
		}
		if !slices.Equal(texts, tc.want) {
			t.Fatalf("%s: non-JSON lines recorded = %q, want %q", name, texts, tc.want)
		}
		if strings.Contains(errOut, http2SwitchNotice) {
			t.Fatalf("%s: the switch was announced:\n%s", name, errOut)
		}
	}
}

// TestStdioPrefaceFromTheServerIsNotASwitch. Only a client sends the preface.
// From the server it is a stray line on stdout, which is what it was before.
func TestStdioPrefaceFromTheServerIsNotASwitch(t *testing.T) {
	const frame = `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"
	out, sink, errOut := runStdio(t, []string{"/bin/sh", "-c", "printf 'PRI * HTTP/2.0\\r\\n\\r\\nSM\\r\\n\\r\\n'; cat"}, frame)
	if out != http2Preface+frame {
		t.Fatalf("passthrough mismatch: %q", out)
	}
	for _, e := range sink.envs {
		if e.HTTP2Switch {
			t.Fatalf("the server's own bytes were taken for the switch: %+v", e)
		}
	}
	if strings.Contains(errOut, http2SwitchNotice) {
		t.Fatalf("the switch was announced:\n%s", errOut)
	}
}

func TestPrefaceMatch(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int
	}{
		{"", 0},
		{"PRI ", 4},
		{http2Preface, len(http2Preface)},
		{http2Preface + "\x00\x00", len(http2Preface)},
		{"PRI * HTTP/2.0\r\nX", 16},
		{"{", 0},
		{"pRI * HTTP/2.0", 0},
	} {
		if got := prefaceMatch([]byte(tc.in)); got != tc.want {
			t.Errorf("prefaceMatch(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
}
