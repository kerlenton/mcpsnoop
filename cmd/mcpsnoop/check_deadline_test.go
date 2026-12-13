package main

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kerlenton/mcpsnoop/internal/proxy"
)

// limitBase is when every deadline fixture starts. The envelopes number their
// seconds from it, since a limit is about how long a call took.
var limitBase = time.Unix(1_800_000_000, 0)

// timedEnvelope is checkEnvelope at a chosen number of seconds after limitBase.
func timedEnvelope(sessionID string, seq uint64, after int, direction proxy.Direction, transport, raw string) proxy.Envelope {
	return proxy.Envelope{
		SessionID: sessionID, ServerLabel: "srv", Seq: seq, TS: limitBase.Add(time.Duration(after) * time.Second),
		Direction: direction, Transport: transport, Raw: json.RawMessage(raw),
	}
}

const (
	limitsHandshake = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"claude-code","version":"2.1.314"}}}`
	limitsAnswer    = `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18","capabilities":{},"serverInfo":{"name":"srv","version":"1.0.0"}}}`
)

// TestCheckCountsCallsPastAClientsLimit. A client that documents how long it
// waits lets check say which calls it would have given up on, and a client
// that does not gets no verdict rather than somebody else's number.
func TestCheckCountsCallsPastAClientsLimit(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	stdio, http := string(proxy.TransportStdio), string(proxy.TransportHTTP)
	// callFrom is a tools/call from a client that names itself on the request, the
	// way a 2026-07-28 client does, so a session with no handshake still has one.
	callFrom := func(client string, id int) string {
		return `{"jsonrpc":"2.0","id":` + strconv.Itoa(id) + `,"method":"tools/call","params":{"name":"search","_meta":{"io.modelcontextprotocol/clientInfo":{"name":"` +
			client + `","version":"0.1"}}}}`
	}
	plainCall := func(id int) string {
		return `{"jsonrpc":"2.0","id":` + strconv.Itoa(id) + `,"method":"tools/call","params":{"name":"search"}}`
	}
	log := encodeCheckLog(t,
		// s1, Claude Code over stdio. A handshake inside the limit, and a tool call
		// far past 60s that is fine, because a stdio server has no per-request timer.
		timedEnvelope("s1", 1, 0, proxy.ClientToServer, stdio, limitsHandshake),
		timedEnvelope("s1", 2, 2, proxy.ServerToClient, stdio, limitsAnswer),
		timedEnvelope("s1", 3, 10, proxy.ClientToServer, stdio, plainCall(2)),
		timedEnvelope("s1", 4, 80, proxy.ServerToClient, stdio, `{"jsonrpc":"2.0","id":2,"result":{"content":[]}}`),
		// s2, Claude Code over stdio, a server that took 31s to answer initialize.
		timedEnvelope("s2", 1, 0, proxy.ClientToServer, stdio, limitsHandshake),
		timedEnvelope("s2", 2, 31, proxy.ServerToClient, stdio, limitsAnswer),
		// s3, Claude Code over HTTP, a request that took 61s.
		timedEnvelope("s3", 1, 0, proxy.ClientToServer, http, callFrom("claude-code", 4)),
		timedEnvelope("s3", 2, 61, proxy.ServerToClient, http, `{"jsonrpc":"2.0","id":4,"result":{"content":[]}}`),
		// s4, the same slow request over HTTP, from a client that names itself but
		// has no documented limit.
		timedEnvelope("s4", 1, 0, proxy.ClientToServer, http, callFrom("my-agent", 4)),
		timedEnvelope("s4", 2, 61, proxy.ServerToClient, http, `{"jsonrpc":"2.0","id":4,"result":{"content":[]}}`),
		// s5, a request the client cancelled. How long it waited says nothing about
		// how long the server would have needed.
		timedEnvelope("s5", 1, 0, proxy.ClientToServer, http, callFrom("claude-code", 5)),
		timedEnvelope("s5", 2, 70, proxy.ClientToServer, http, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":5}}`),
		// s6, exactly at the limit, which is inside it.
		timedEnvelope("s6", 1, 0, proxy.ClientToServer, stdio, limitsHandshake),
		timedEnvelope("s6", 2, 30, proxy.ServerToClient, stdio, limitsAnswer),
	)

	code, stdout, _ := executeCheck(t, []string{"-"}, log)
	if code != 0 {
		t.Fatalf("exit = %d on the default gate, want 0\n%s", code, stdout)
	}
	// Counted on a default run, once for s2 and once for s3, and nowhere else.
	if got := strings.Count(stdout, "deadline_findings=1"); got != 2 {
		t.Fatalf("%d sessions count a call past a limit, want 2:\n%s", got, stdout)
	}
	if got := strings.Count(stdout, "deadline_findings=0"); got != 4 {
		t.Fatalf("%d sessions count none, want 4:\n%s", got, stdout)
	}

	code, stdout, _ = executeCheck(t, []string{"--fail-on", "deadline", "-"}, log)
	if code != 1 || !strings.Contains(stdout, "check failed: deadline") {
		t.Fatalf("exit = %d under --fail-on deadline, want 1\n%s", code, stdout)
	}
	for _, want := range []string{
		"calls past a client's limit:",
		"initialize (id 1) took 31s; Claude Code gives a server 30s to start by default",
		"tools/call search (id 4) took 1m1s; Claude Code gives each request to an HTTP server 60s by default",
	} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("stdout missing %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "took 1m10s") || strings.Contains(stdout, "id 2) took") {
		t.Fatalf("a stdio tool call or a cancelled call was judged:\n%s", stdout)
	}

	_, sarif, _ := executeCheck(t, []string{"--format", "sarif", "--fail-on", "deadline", "-"}, log)
	results := sarifResultsFor(decodeCheckSARIF(t, sarif), "mcpsnoop/deadline")
	if len(results) != 2 || results[0].Level != "error" {
		t.Fatalf("deadline results = %+v, want two at error", results)
	}
	if want := "session s2 frame 2: initialize (id 1) took 31s; Claude Code gives a server 30s to start by default"; results[0].Message.Text != want {
		t.Fatalf("result = %q, want %q", results[0].Message.Text, want)
	}
	if want := "session s3 frame 2: tools/call search (id 4) took 1m1s; Claude Code gives each request to an HTTP server 60s by default"; results[1].Message.Text != want {
		t.Fatalf("result = %q, want %q", results[1].Message.Text, want)
	}

	_, jsonOut, _ := executeCheck(t, []string{"--format", "json", "-"}, log)
	var report checkJSONReport
	if err := json.Unmarshal([]byte(jsonOut), &report); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, jsonOut)
	}
	counts := map[string]int{}
	for _, session := range report.Sessions {
		counts[session.ID] = session.Counts["deadline"]
	}
	if counts["s1"] != 0 || counts["s2"] != 1 || counts["s3"] != 1 || counts["s4"] != 0 || counts["s5"] != 0 || counts["s6"] != 0 {
		t.Fatalf("deadline counts per session = %v, want only s2 and s3 at 1", counts)
	}
}

// TestCheckJudgesASlowHTTPStartupByTheStartupLimitAlone. An initialize over
// HTTP is past both of Claude Code's limits at 61s, but a request that starts a
// server is judged by the startup limit alone, so it is one finding, not two.
func TestCheckJudgesASlowHTTPStartupByTheStartupLimitAlone(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	http := string(proxy.TransportHTTP)
	log := encodeCheckLog(t,
		timedEnvelope("s1", 1, 0, proxy.ClientToServer, http, limitsHandshake),
		timedEnvelope("s1", 2, 61, proxy.ServerToClient, http, limitsAnswer),
	)

	_, jsonOut, _ := executeCheck(t, []string{"--format", "json", "-"}, log)
	var report checkJSONReport
	if err := json.Unmarshal([]byte(jsonOut), &report); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, jsonOut)
	}
	if len(report.Sessions) != 1 || report.Sessions[0].Counts["deadline"] != 1 {
		t.Fatalf("deadline count for a slow HTTP initialize = %+v, want 1", report.Sessions)
	}

	_, stdout, _ := executeCheck(t, []string{"--fail-on", "deadline", "-"}, log)
	if want := "initialize (id 1) took 1m1s; Claude Code gives a server 30s to start by default"; !strings.Contains(stdout, want) {
		t.Fatalf("stdout missing %q:\n%s", want, stdout)
	}
	if strings.Contains(stdout, "each request to an HTTP server") {
		t.Fatalf("initialize was also judged by the per-request limit:\n%s", stdout)
	}
}
