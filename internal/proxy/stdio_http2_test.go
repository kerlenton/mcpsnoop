package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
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

// runStdio proxy's input through a wrapped command and returns what the client
// got, what the sink was given and what went to stderr.
func runStdio(t *testing.T, command []string, input string) (string, *captureSink, string) {
	t.Helper()
	return runStdioReader(t, command, strings.NewReader(input))
}

func runStdioReader(t *testing.T, command []string, in io.Reader) (string, *captureSink, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	sink := &captureSink{}
	code, err := RunStdio(context.Background(), StdioConfig{
		Command:   command,
		Label:     "test",
		SessionID: "http2",
		Sink:      sink,
		In:        in,
		Out:       &out,
		Err:       &errOut,
	})
	if err != nil || code != 0 {
		t.Fatalf("RunStdio: code %d, %v", code, err)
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
// revision sends the preface as its first bytes. The pump must tell the server
// at once, say so in one frame and on stderr, and from there on pass the frames
// of both directions without reading them as lines. `cat` echoes everything, so
// the same bytes come back on the server's side.
func TestStdioHTTP2PrefaceAtByteZero(t *testing.T) {
	input := http2Preface + http2Frames + "\n" + http2Frames
	out, sink, errOut := runStdio(t, []string{"cat"}, input)
	if out != input {
		t.Fatalf("passthrough mismatch:\n got: %q\nwant: %q", out, input)
	}

	c2s := sink.byDir(ClientToServer)
	if len(c2s) != 1 {
		t.Fatalf("c2s frames = %d, want the one that says the client switched: %+v", len(c2s), c2s)
	}
	sw := c2s[0]
	if !sw.HTTP2Switch || sw.Text != http2Preface || len(sw.Raw) != 0 {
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
		t.Fatalf("s2c frames = %d, want none: the echo is HTTP/2 and nothing after the switch is decoded: %+v", len(got), got)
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

	out, sink, errOut := runStdio(t, []string{"cat"}, input)
	if out != input {
		t.Fatalf("passthrough mismatch:\n got: %q\nwant: %q", out, input)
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
	// `cat` may have echoed the probe before the switch was seen, so one frame
	// can have been recorded from the server, and it is the probe if so. The
	// frames echoed after it are never recorded.
	for _, e := range sink.byDir(ServerToClient) {
		if string(e.Raw) != probe || e.HTTP2Switch {
			t.Fatalf("s2c frame after the switch was decoded: raw=%q text=%q", e.Raw, e.Text)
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
	parts := []string{
		probe + http2Preface,
		http2Frames[:17],
		"a\nb\xffc",
		"\n" + http2Frames + "\n",
	}
	in := &pacedReader{parts: parts, gap: 80 * time.Millisecond}
	out, sink, errOut := runStdioReader(t, []string{"/bin/sh", "-c", `printf 'server: got it\n' >&2; cat`}, in)

	want := strings.Join(parts, "")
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
	// The switch was seen before the probe reached the server, so nothing it
	// sent back was read as a line.
	if got := sink.byDir(ServerToClient); len(got) != 0 {
		t.Fatalf("s2c frames = %d, want none: %+v", len(got), got)
	}
	for _, line := range []string{"server: got it", http2SwitchNotice} {
		if n := strings.Count(errOut, line); n != 1 {
			t.Fatalf("%q is on stderr %d times, want once:\n%s", line, n, errOut)
		}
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
		"the next bytes are not the preface": {in: firstLine + "not a switch\n" + frame, want: []string{"PRI * HTTP/2.0", "not a switch"}},
		"the stream ends inside it":          {in: "PRI * HT", want: []string{"PRI * HT"}},
		"the stream ends at its first line":  {in: firstLine, want: []string{"PRI * HTTP/2.0"}},
		"it comes after other bytes":         {in: "xx" + http2Preface + "\n", want: []string{"xxPRI * HTTP/2.0", "SM"}},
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
	out, sink, errOut := runStdio(t, []string{"/bin/sh", "-c", "printf 'PRI * HTTP/2.0\\r\\n\\r\\nSM\\r\\n\\r\\n'; cat"}, "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"ping\"}\n")
	if out != http2Preface+"{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"ping\"}\n" {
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
