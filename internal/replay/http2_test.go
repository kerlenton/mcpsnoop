package replay

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/kerlenton/mcpsnoop/internal/proxy"
)

// TestPlanSkipsTheHTTP2Switch. The frame that says the client switched to HTTP/2
// is not a message to send, and nothing the client sent after it is in the
// recording. The replay sends what came before and says why it stops.
func TestPlanSkipsTheHTTP2Switch(t *testing.T) {
	rec := &Recording{frames: []proxy.Envelope{
		{Seq: 1, TS: time.Unix(1, 0), Direction: proxy.ClientToServer, Raw: json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)},
		{Seq: 2, TS: time.Unix(2, 0), Direction: proxy.ServerToClient, Raw: json.RawMessage(`{"jsonrpc":"2.0","id":1,"result":{}}`)},
		{Seq: 3, TS: time.Unix(3, 0), Direction: proxy.ClientToServer, Transport: "stdio", Text: "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n", HTTP2Switch: true},
	}}
	steps, _, _ := plan(rec)
	if len(steps) != 2 {
		t.Fatalf("steps = %d, want the ping and the switch: %+v", len(steps), steps)
	}
	if steps[0].skip != "" || len(steps[0].elements) != 1 {
		t.Fatalf("the ping before the switch is not replayed: skip %q, %d elements", steps[0].skip, len(steps[0].elements))
	}
	if steps[1].skip != "the client switched the connection to HTTP/2 here, which a replay does not speak" || len(steps[1].elements) != 0 {
		t.Fatalf("the switch step: skip %q, %d elements", steps[1].skip, len(steps[1].elements))
	}
}
