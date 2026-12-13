package store

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/kerlenton/mcpsnoop/internal/proxy"
)

// TestHTTP2SwitchEndsTheCaptureAsAnInvalidFrame. The frame where the client
// switched a stdio connection to HTTP/2 is an invalid frame, since the gate has
// to fail a session of which the capture holds only the start, and it says what
// happened rather than that some line was not JSON.
func TestHTTP2SwitchEndsTheCaptureAsAnInvalidFrame(t *testing.T) {
	s := New()
	t0 := time.Now()
	s.Ingest(proxy.Envelope{SessionID: "s1", ServerLabel: "srv", Seq: 1, TS: t0, Direction: proxy.ClientToServer,
		Raw: json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"server/discover"}`)})
	ev := s.Ingest(proxy.Envelope{SessionID: "s1", ServerLabel: "srv", Seq: 2, TS: t0, Direction: proxy.ClientToServer,
		Transport: "stdio", Text: "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n", HTTP2Switch: true})
	if ev.Kind != EventInvalid || !ev.HTTP2Switch {
		t.Fatalf("kind %d http2_switch %v, want an invalid frame that says it is the switch", ev.Kind, ev.HTTP2Switch)
	}
	if ev.Observation != HTTP2SwitchObservation {
		t.Fatalf("observation = %q, want %q", ev.Observation, HTTP2SwitchObservation)
	}
	if ev.Text != "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n" {
		t.Fatalf("text = %q, want the preface as it was sent", ev.Text)
	}
	if ev.Warning != "" || ev.Errored {
		t.Fatalf("the switch is neither a protocol warning nor a call error: warning %q errored %v", ev.Warning, ev.Errored)
	}
	// The request before the switch was never answered in the capture, so it is
	// what the session shows as pending, and nothing else is counted.
	if v := s.Sessions()[0]; v.Pending != 1 || v.Errors != 0 {
		t.Fatalf("pending %d errors %d, want 1 and 0", v.Pending, v.Errors)
	}
}
