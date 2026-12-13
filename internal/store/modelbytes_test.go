package store

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/kerlenton/mcpsnoop/internal/proxy"
)

// Bytes is everything a server sent for a tool. ModelBytes is the same tool
// with only name, description and inputSchema kept, which is what the clients
// measured for this pass on. The two agree exactly when a server advertises
// nothing else, and differ by whatever else it put in.
func TestToolCostModelBytesKeepsWhatClientsPassOn(t *testing.T) {
	cases := []struct {
		name  string
		tool  string // exactly as it appears in the tools/list bytes
		model string // the object ModelBytes measures, compacted
		rest  bool   // the tool advertises fields clients do not pass on
	}{
		{"everything else advertised",
			`{ "name": "x", "description": "Search", "inputSchema": { "type": "object" }, "outputSchema": {"type":"object"}, "icons": [{"src":"data:image/png;base64,AAAA"}], "annotations": {"readOnlyHint": true}, "title": "X", "_meta": {"ui": {"c": "d"}} }`,
			`{"name":"x","description":"Search","inputSchema":{"type":"object"}}`, true},
		{"only the three",
			`{ "name": "y", "description": "Search", "inputSchema": { "type": "object" } }`,
			`{"name":"y","description":"Search","inputSchema":{"type":"object"}}`, false},
		{"name alone",
			`{"name":"z"}`,
			`{"name":"z"}`, false},
		{"null fields are absent",
			`{"name":"n","description":null,"inputSchema":null,"title":"T"}`,
			`{"name":"n"}`, true},
		{"markup spelled as sent",
			`{"name":"m","description":"Search & filter <query>","inputSchema":{}}`,
			`{"name":"m","description":"Search & filter <query>","inputSchema":{}}`, false},
	}
	var tools string
	for _, tc := range cases {
		tools += tc.tool + ","
	}
	raw := `{"jsonrpc":"2.0","id":1,"result":{"tools":[` + tools[:len(tools)-1] + `]}}`
	s := New()
	s.Ingest(proxy.Envelope{
		SessionID: "s1", ServerLabel: "srv", Seq: 1, TS: time.Now(),
		Direction: proxy.ClientToServer, Transport: proxy.TransportStdio,
		Raw: json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`),
	})
	s.Ingest(proxy.Envelope{
		SessionID: "s1", ServerLabel: "srv", Seq: 2, TS: time.Now(),
		Direction: proxy.ServerToClient, Transport: proxy.TransportStdio,
		Raw: json.RawMessage(raw),
	})
	defs, ok := s.ToolDefinitions("s1")
	if !ok || len(defs) != len(cases) {
		t.Fatalf("expected %d tool definitions, got %d %v", len(cases), len(defs), ok)
	}
	var sumBytes, sumModel int
	for i, tc := range cases {
		cost := defs[i].Cost
		if cost.ModelBytes != len(tc.model) {
			t.Errorf("%s: ModelBytes = %d, want %d (%s)", tc.name, cost.ModelBytes, len(tc.model), tc.model)
		}
		if tc.rest && cost.ModelBytes >= cost.Bytes {
			t.Errorf("%s: ModelBytes = %d should be below Bytes = %d", tc.name, cost.ModelBytes, cost.Bytes)
		}
		if !tc.rest && cost.ModelBytes != cost.Bytes {
			t.Errorf("%s: ModelBytes = %d should equal Bytes = %d", tc.name, cost.ModelBytes, cost.Bytes)
		}
		sumBytes += cost.Bytes
		sumModel += cost.ModelBytes
	}
	list, ok := s.ToolCosts("s1")
	if !ok {
		t.Fatal("ToolCosts returned false")
	}
	if list.Bytes != sumBytes || list.ModelBytes != sumModel {
		t.Fatalf("list = %d/%d bytes, want %d/%d", list.Bytes, list.ModelBytes, sumBytes, sumModel)
	}
}

// A definition that cannot be read as an object has no three fields to keep,
// so it counts whole rather than as nothing.
func TestToolCostModelBytesFallsBackToTheWholeDefinition(t *testing.T) {
	if got := modelFacingLen(json.RawMessage(`[1,2]`)); got != len(`[1,2]`) {
		t.Fatalf("modelFacingLen([1,2]) = %d, want 5", got)
	}
	if got := modelFacingLen(json.RawMessage(`{"name":"x",`)); got != len(`{"name":"x",`) {
		t.Fatalf("modelFacingLen(broken) = %d, want %d", got, len(`{"name":"x",`))
	}
}
