package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kerlenton/mcpsnoop/internal/proxy"
)

// stubShimCheck replaces the shim and the check with recorders, so a test can
// see what --check was handed without a server or a session on disk.
func stubShimCheck(code int, gotPath, gotFormat, gotFailOn *string, ran *bool) func() {
	origShim, origCheck := runShimFn, checkLogFn
	runShimFn = func([]string, string, string, bool, proxy.RedactConfig, traceOptions) int { return code }
	checkLogFn = func(logPath, sessionID, format, failOn, reportPath string) int {
		*ran = true
		*gotPath, *gotFormat, *gotFailOn = logPath, format, failOn
		return 1
	}
	return func() { runShimFn, checkLogFn = origShim, origCheck }
}

// captureOut runs fn with stdout and stderr replaced by pipes and returns what
// was written to each.
func captureOut(t *testing.T, fn func()) (string, string) {
	t.Helper()
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	savedOut, savedErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outW, errW
	type captured struct{ text string }
	outDone, errDone := make(chan captured, 1), make(chan captured, 1)
	go func() {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(outR)
		outDone <- captured{buf.String()}
	}()
	go func() {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(errR)
		errDone <- captured{buf.String()}
	}()
	fn()
	os.Stdout, os.Stderr = savedOut, savedErr
	_ = outW.Close()
	_ = errW.Close()
	return (<-outDone).text, (<-errDone).text
}

func withStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stderr
	os.Stderr = w
	done := make(chan string, 1)
	go func() {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r)
		done <- buf.String()
	}()
	fn()
	os.Stderr = saved
	_ = w.Close()
	return <-done
}

func TestShimCheckHandsTheSessionToTheCheckAndExitsWithItsCode(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	var gotPath, gotFormat, gotFailOn string
	ran := false
	defer stubShimCheck(0, &gotPath, &gotFormat, &gotFailOn, &ran)()
	stderr := withStderr(t, func() {
		if c := execute([]string{"--check", "--trace-file", "cap.jsonl", "--format", "json", "--fail-on", "annotations,instruction", "--", "server", "--port", "7000"}); c != 1 {
			t.Errorf("execute = %d, want the check's 1", c)
		}
	})
	if !ran {
		t.Fatal("the check did not run")
	}
	if gotFormat != "json" || gotFailOn != "annotations,instruction" {
		t.Fatalf("check got format %q and fail-on %q, want json and annotations,instruction", gotFormat, gotFailOn)
	}
	// The stubbed shim wrote no session, so there is no log to name. The real
	// shim records its own path in shimLogPath, which the next test covers.
	if gotPath != "" {
		t.Fatalf("check got log path %q from a shim that recorded nothing, want empty", gotPath)
	}
	if stderr != "" {
		t.Errorf("nothing should reach stderr when the stubbed check prints nothing, got %q", stderr)
	}
}

func TestShimCheckIsSkippedWhenTheServerFails(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	var gotPath, gotFormat, gotFailOn string
	ran := false
	defer stubShimCheck(3, &gotPath, &gotFormat, &gotFailOn, &ran)()
	stderr := withStderr(t, func() {
		if c := execute([]string{"--check", "--", "server"}); c != 3 {
			t.Errorf("execute = %d, want the server's 3", c)
		}
	})
	if ran {
		t.Fatal("the check ran although the server exited non-zero")
	}
	if want := "mcpsnoop: server exited with code 3, check skipped\n"; stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}

func TestShimCheckFlagsNeedCheckAndATrace(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	var command []string
	defer stubShim(&command)()
	for _, args := range [][]string{
		{"--fail-on", "error", "--", "server"},
		{"--format", "json", "--", "server"},
		{"--report", "report.json", "--", "server"},
		{"--check", "--no-trace", "--", "server"},
	} {
		stderr := withStderr(t, func() {
			if c := execute(args); c != 2 {
				t.Errorf("execute(%v) = %d, want 2", args[:2], c)
			}
		})
		if stderr == "" {
			t.Errorf("execute(%v) said nothing about why it refused", args[:2])
		}
	}
	if command != nil {
		t.Fatalf("the shim ran for %v, want nothing to start", command)
	}
}

// TestCheckFlagsNeedAWrappedCommand. With no wrapped command the root command
// opens the TUI, which would take --check and its flags and say nothing. An
// agent that left the command out gets the reason instead of a terminal error.
func TestCheckFlagsNeedAWrappedCommand(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	orig := runHubFn
	opened := false
	runHubFn = func(int, string) int {
		opened = true
		return 0
	}
	defer func() { runHubFn = orig }()
	for _, args := range [][]string{
		{"--check"},
		{"--format", "json"},
		{"--fail-on", "error"},
		{"--report", "report.json"},
	} {
		stderr := withStderr(t, func() {
			if c := execute(args); c != 2 {
				t.Errorf("execute(%v) = %d, want 2", args, c)
			}
		})
		if !strings.Contains(stderr, "need a wrapped command") {
			t.Errorf("execute(%v) said %q", args, stderr)
		}
	}
	if opened {
		t.Fatal("the TUI was opened although --check had no wrapped command")
	}
}

func TestRunCheckOnLogReportsToStderrInJSON(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "cap.jsonl")
	writeCheckLog(t, path, checkErrorEnvelopes()...)
	stdout, stderr := captureOut(t, func() {
		if code := runCheckOnLog(path, "", "json", "", ""); code != 1 {
			t.Errorf("runCheckOnLog = %d, want 1 for two errors", code)
		}
	})
	if stdout != "" {
		t.Errorf("stdout holds %q, want nothing: a report there would corrupt the protocol for a client", stdout)
	}
	var report struct {
		Outcome       string   `json:"outcome"`
		FailedSignals []string `json:"failed_signals"`
	}
	if err := json.Unmarshal([]byte(stderr), &report); err != nil {
		t.Fatalf("stderr is not one JSON document: %v\n%s", err, stderr)
	}
	if report.Outcome != "failed" || len(report.FailedSignals) != 1 || report.FailedSignals[0] != "error" {
		t.Errorf("report = %+v, want outcome failed on error", report)
	}
}

func TestRunCheckOnLogPassesACleanSession(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "cap.jsonl")
	writeCheckLog(t, path,
		checkEnvelope(1, proxy.ClientToServer, `{"jsonrpc":"2.0","id":1,"method":"ping"}`),
		proxy.Envelope{SessionID: "s1", ServerLabel: "srv", Seq: 2, TS: time.Unix(2, 0), Direction: proxy.ServerToClient,
			Raw: json.RawMessage(`{"jsonrpc":"2.0","id":1,"result":{}}`)})
	stdout, stderr := captureOut(t, func() {
		if code := runCheckOnLog(path, "", "", "", ""); code != 0 {
			t.Errorf("runCheckOnLog = %d, want 0", code)
		}
	})
	if stdout != "" {
		t.Errorf("stdout holds %q, want nothing", stdout)
	}
	if want := "check passed\n"; !bytes.HasSuffix([]byte(stderr), []byte(want)) {
		t.Errorf("stderr = %q, want it to end with %q", stderr, want)
	}
}

func TestRunCheckOnLogNamesAMissingLog(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	captureOut(t, func() {
		if code := runCheckOnLog(filepath.Join(t.TempDir(), "nope.jsonl"), "", "", "", ""); code != 2 {
			t.Errorf("runCheckOnLog = %d, want 2 for a log that is not there", code)
		}
	})
}

func TestShimRecordsThePathItWrites(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	defer func(prev string) { shimLogPath = prev }(shimLogPath)
	sink, _ := traceSink("sess-1", "", false, proxy.RedactConfig{}, traceOptions{})
	defer sink.Close()
	if shimLogPath == "" {
		t.Fatal("traceSink did not record the session log path")
	}
	if _, err := os.Stat(shimLogPath); err != nil {
		t.Fatalf("the recorded path %s is not a file the shim opened: %v", shimLogPath, err)
	}
}

func TestRunCheckOnLogWritesTheReportToTheFile(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "cap.jsonl")
	writeCheckLog(t, path, checkErrorEnvelopes()...)
	report := filepath.Join(t.TempDir(), "new", "report.json")
	stdout, stderr := captureOut(t, func() {
		if code := runCheckOnLog(path, "", "json", "", report); code != 1 {
			t.Errorf("runCheckOnLog = %d, want 1", code)
		}
	})
	if stdout != "" || stderr != "" {
		t.Errorf("stdout %q and stderr %q, want both empty with --report", stdout, stderr)
	}
	data, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Outcome string `json:"outcome"`
	}
	// The report file holds one JSON document and nothing of the server's stderr.
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("report is not one JSON document: %v\n%s", err, data)
	}
	if parsed.Outcome != "failed" {
		t.Errorf("outcome = %q, want failed", parsed.Outcome)
	}
}

func TestRunCheckOnLogRefusesAReportItCannotOpen(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	orig := reportFileFn
	reportFileFn = func(string, int, os.FileMode) (*os.File, error) {
		return nil, os.ErrPermission
	}
	defer func() { reportFileFn = orig }()
	if code := runCheckOnLog("", "", "", "", "report.json"); code != 2 {
		t.Errorf("runCheckOnLog = %d, want 2", code)
	}
}

// TestShimCheckJudgesTheSessionJustRecorded. A --trace-file is appended to, so
// the second of two runs against the same file finds the first run's session in
// it too. The verdict is about the run that just ended, or a session that
// failed once keeps every later run red, however clean those are.
func TestShimCheckJudgesTheSessionJustRecorded(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "cap.jsonl")
	var runs int
	// A shim that records a session the way the real one does, through its own
	// traceSink, and then says the server exited cleanly.
	run := func(t *testing.T, envelopes func(sessionID string) []proxy.Envelope) (int, string) {
		t.Helper()
		runs++
		sessionID := fmt.Sprintf("run-%d", runs)
		orig := runShimFn
		runShimFn = func([]string, string, string, bool, proxy.RedactConfig, traceOptions) int {
			sink, _ := traceSink(sessionID, path, false, proxy.RedactConfig{}, traceOptions{})
			for _, e := range envelopes(sessionID) {
				sink.Emit(e)
			}
			_ = sink.Close()
			return 0
		}
		defer func() { runShimFn = orig }()
		var code int
		_, stderr := captureOut(t, func() {
			code = execute([]string{"--check", "--trace-file", path, "--fail-on", "error", "--", "server"})
		})
		return code, stderr
	}
	at := func(sessionID string, seq uint64, direction proxy.Direction, raw string) proxy.Envelope {
		return proxy.Envelope{SessionID: sessionID, ServerLabel: "srv", Seq: seq, TS: time.Unix(int64(seq), 0), Direction: direction, Raw: json.RawMessage(raw)}
	}
	broken := func(id string) []proxy.Envelope {
		return []proxy.Envelope{
			at(id, 1, proxy.ClientToServer, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"missing"}}`),
			at(id, 2, proxy.ServerToClient, `{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"missing"}}`),
		}
	}
	clean := func(id string) []proxy.Envelope {
		return []proxy.Envelope{
			at(id, 1, proxy.ClientToServer, `{"jsonrpc":"2.0","id":1,"method":"ping"}`),
			at(id, 2, proxy.ServerToClient, `{"jsonrpc":"2.0","id":1,"result":{}}`),
		}
	}

	if code, stderr := run(t, broken); code != 1 {
		t.Fatalf("first run = %d, want 1 for a call that ended in an error:\n%s", code, stderr)
	}
	code, stderr := run(t, clean)
	if code != 0 {
		t.Fatalf("second run = %d, want 0 for a clean session, whatever the first run held:\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "session run-2:") || strings.Contains(stderr, "session run-1:") {
		t.Fatalf("the report is not about the session just recorded:\n%s", stderr)
	}
}

// TestShimCheckRefusesASessionThatNeverReachedTheLog. A run whose session did
// not reach the trace file has not been checked, and exits 2 rather than
// passing for having nothing to report.
func TestShimCheckRefusesASessionThatNeverReachedTheLog(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "cap.jsonl")
	writeCheckLog(t, path, checkEnvelope(1, proxy.ClientToServer, `{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	orig := runShimFn
	runShimFn = func([]string, string, string, bool, proxy.RedactConfig, traceOptions) int {
		sink, _ := traceSink("gone", path, false, proxy.RedactConfig{}, traceOptions{})
		_ = sink.Close()
		return 0
	}
	defer func() { runShimFn = orig }()
	var code int
	_, stderr := captureOut(t, func() {
		code = execute([]string{"--check", "--trace-file", path, "--", "server"})
	})
	if code != 2 || !strings.Contains(stderr, "mcpsnoop check: the log holds no session gone") {
		t.Fatalf("execute = %d, stderr = %q, want 2 and the session named", code, stderr)
	}
}

// TestRunCheckOnLogJudgesOneSessionOfALogThatHoldsSeveral. The same at the
// level of the check itself, with the report in JSON, which a script reads.
func TestRunCheckOnLogJudgesOneSessionOfALogThatHoldsSeveral(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "cap.jsonl")
	writeCheckLog(t, path, append([]proxy.Envelope{
		{SessionID: "clean", ServerLabel: "srv", Seq: 1, TS: time.Unix(1, 0), Direction: proxy.ClientToServer, Raw: json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)},
		{SessionID: "clean", ServerLabel: "srv", Seq: 2, TS: time.Unix(2, 0), Direction: proxy.ServerToClient, Raw: json.RawMessage(`{"jsonrpc":"2.0","id":1,"result":{}}`)},
	}, checkErrorEnvelopes()...)...)

	for name, tc := range map[string]struct {
		sessionID string
		want      int
		sessions  []string
	}{
		"every session":       {sessionID: "", want: 1, sessions: []string{"clean", "s1"}},
		"the clean one":       {sessionID: "clean", want: 0, sessions: []string{"clean"}},
		"the one with errors": {sessionID: "s1", want: 1, sessions: []string{"s1"}},
		"one the log lacks":   {sessionID: "s9", want: 2, sessions: nil},
	} {
		var code int
		_, stderr := captureOut(t, func() {
			code = runCheckOnLog(path, tc.sessionID, "json", "", "")
		})
		if code != tc.want {
			t.Errorf("%s: runCheckOnLog = %d, want %d:\n%s", name, code, tc.want, stderr)
		}
		if tc.sessions == nil {
			continue
		}
		var report struct {
			Sessions []struct {
				ID string `json:"id"`
			} `json:"sessions"`
		}
		if err := json.Unmarshal([]byte(stderr), &report); err != nil {
			t.Errorf("%s: stderr is not one JSON document: %v\n%s", name, err, stderr)
			continue
		}
		var ids []string
		for _, s := range report.Sessions {
			ids = append(ids, s.ID)
		}
		if strings.Join(ids, ",") != strings.Join(tc.sessions, ",") {
			t.Errorf("%s: the report holds sessions %q, want %q", name, ids, tc.sessions)
		}
	}
}
