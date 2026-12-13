package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/kerlenton/mcpsnoop/internal/proxy"
)

// discover is the discovery request the 2026-07-28 revision documents, with
// nothing in the body but the standard _meta.
const discover = `{"jsonrpc":"2.0","id":0,"method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"cli","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}}}`

// TestCheckCountsAnswersWithoutTheCurrentRevision. The 2026-07-28 revision makes
// server/discover mandatory, so how a server answers it says which protocol it
// has reached. Three answers fall short and three do not, and a capture that
// never asked cannot say.
func TestCheckCountsAnswersWithoutTheCurrentRevision(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	stdio := string(proxy.TransportStdio)
	ask := func(session string, answer string) []proxy.Envelope {
		return []proxy.Envelope{
			timedEnvelope(session, 1, 0, proxy.ClientToServer, stdio, discover),
			timedEnvelope(session, 2, 1, proxy.ServerToClient, stdio, answer),
		}
	}
	var envelopes []proxy.Envelope
	envelopes = append(envelopes,
		ask("s1", `{"jsonrpc":"2.0","id":0,"error":{"code":-32601,"message":"Method not found"}}`)...)
	envelopes = append(envelopes,
		ask("s2", `{"jsonrpc":"2.0","id":0,"error":{"code":-32602,"message":"Invalid request parameters"}}`)...)
	envelopes = append(envelopes,
		ask("s3", `{"jsonrpc":"2.0","id":0,"result":{"supportedVersions":["2025-06-18","2025-11-25"]}}`)...)
	envelopes = append(envelopes,
		ask("s4", `{"jsonrpc":"2.0","id":0,"result":{"supportedVersions":["2026-07-28","2025-11-25"]}}`)...)
	// s5 never answers, which the pending signal reports.
	envelopes = append(envelopes, timedEnvelope("s5", 1, 0, proxy.ClientToServer, stdio, discover))
	// s6 shakes hands on a legacy revision and is never asked.
	envelopes = append(envelopes, timedEnvelope("s6", 1, 0, proxy.ClientToServer, stdio, limitsHandshake))
	envelopes = append(envelopes, timedEnvelope("s6", 2, 1, proxy.ServerToClient, stdio, limitsAnswer))
	log := encodeCheckLog(t, envelopes...)

	// Counted on every run. The refused answers are errors in their own right, so
	// the default gate fails on those and not on this signal.
	_, stdout, _ := executeCheck(t, []string{"-"}, log)
	if got := strings.Count(stdout, "revision_findings=1"); got != 3 {
		t.Fatalf("%d sessions count a finding, want 3, one each for s1, s2 and s3:\n%s", got, stdout)
	}
	if got := strings.Count(stdout, "revision_findings=0"); got != 3 {
		t.Fatalf("%d sessions count none, want 3, for s4, s5 and s6:\n%s", got, stdout)
	}

	code, stdout, _ := executeCheck(t, []string{"--fail-on", "revision", "-"}, log)
	if code != 1 || !strings.Contains(stdout, "check failed: revision") {
		t.Fatalf("exit = %d under --fail-on revision, want 1\n%s", code, stdout)
	}
	for _, want := range []string{
		"servers on no revision as new as 2026-07-28:",
		"server/discover answered Method not found, so the server predates 2026-07-28, which made the method mandatory",
		"server/discover was refused with code -32602 (Invalid request parameters)",
		"server/discover lists 2025-11-25 as its newest revision, and not 2026-07-28",
	} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("stdout missing %q:\n%s", want, stdout)
		}
	}

	_, sarif, _ := executeCheck(t, []string{"--format", "sarif", "--fail-on", "revision", "-"}, log)
	results := sarifResultsFor(decodeCheckSARIF(t, sarif), "mcpsnoop/revision")
	if len(results) != 3 || results[0].Level != "error" {
		t.Fatalf("revision results = %+v, want three at error", results)
	}
	if want := "session s3 frame 2: server/discover lists 2025-11-25 as its newest revision, and not 2026-07-28"; results[2].Message.Text != want {
		t.Fatalf("result = %q, want %q", results[2].Message.Text, want)
	}

	_, jsonOut, _ := executeCheck(t, []string{"--format", "json", "-"}, log)
	var report checkJSONReport
	if err := json.Unmarshal([]byte(jsonOut), &report); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, jsonOut)
	}
	counts := map[string]int{}
	for _, session := range report.Sessions {
		counts[session.ID] = session.Counts["revision"]
	}
	if counts["s1"] != 1 || counts["s2"] != 1 || counts["s3"] != 1 || counts["s4"] != 0 || counts["s5"] != 0 || counts["s6"] != 0 {
		t.Fatalf("revision counts per session = %v", counts)
	}
}
