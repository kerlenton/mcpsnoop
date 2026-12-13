package main

import (
	"strings"
	"testing"

	"github.com/kerlenton/mcpsnoop/internal/proxy"
)

// TestCheckPassesASessionAClientTookBackToTheHandshake. Found by recording a
// popular server. The client probed with server/discover, as 2026-07-28 tells it
// to on stdio, the server answered Method not found, and the session went on with
// a 2025-06-18 handshake, after which the server asked for its roots. A default
// run failed on two warnings, on a session that broke no rule of its revision.
func TestCheckPassesASessionAClientTookBackToTheHandshake(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	log := encodeCheckLog(t,
		checkEnvelope(1, proxy.ClientToServer, `{"jsonrpc":"2.0","id":0,"method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"cli","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}}}`),
		checkEnvelope(2, proxy.ServerToClient, `{"jsonrpc":"2.0","id":0,"error":{"code":-32601,"message":"Method not found"}}`),
		checkEnvelope(3, proxy.ClientToServer, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{"roots":{"listChanged":false}},"clientInfo":{"name":"cli","version":"1"}}}`),
		checkEnvelope(4, proxy.ServerToClient, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"srv","version":"1"}}}`),
		checkEnvelope(5, proxy.ServerToClient, `{"jsonrpc":"2.0","id":2,"method":"roots/list"}`),
		checkEnvelope(6, proxy.ClientToServer, `{"jsonrpc":"2.0","id":2,"result":{"roots":[{"uri":"file:///sandbox","name":"sandbox"}]}}`),
	)

	// The refused probe is still an error, so the run is gated on the warnings.
	code, stdout, _ := executeCheck(t, []string{"--fail-on", "warn", "-"}, log)
	if code != 0 || !strings.Contains(stdout, "check passed") {
		t.Fatalf("the session breaks no rule of the revision it settled on, want a pass:\n%s", stdout)
	}
	if got := checkTextSignalCount(t, stdout, "warnings"); got != 0 {
		t.Fatalf("warnings = %d, want 0:\n%s", got, stdout)
	}
	// The refusal of the probe is an error, and the deprecated feature is still
	// named, as a note that never fails the run.
	_, jsonOut, _ := executeCheck(t, []string{"--format", "json", "-"}, log)
	report := decodeCheckJSON(t, jsonOut)
	session := report.Sessions[0]
	if session.Counts["error"] != 1 || session.Counts["deprecated"] != 1 || session.Counts["warn"] != 0 {
		t.Fatalf("counts = %v, want one error for the refused probe, one deprecated note and no warning", session.Counts)
	}
}
