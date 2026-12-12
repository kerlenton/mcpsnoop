package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/kerlenton/mcpsnoop/internal/proxy"
)

func decodeCheckJSON(t *testing.T, stdout string) checkJSONReport {
	t.Helper()
	var report checkJSONReport
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, stdout)
	}
	if len(report.Sessions) != 1 {
		t.Fatalf("sessions = %d, want exactly one:\n%s", len(report.Sessions), stdout)
	}
	return report
}

// TestCheckJSONAgreesWithTheGateAndSARIF. The text report, the SARIF report and
// the exit code are three readings of one run, and a fourth that counted
// differently or named another frame would leave a consumer choosing which to
// believe.
func TestCheckJSONAgreesWithTheGateAndSARIF(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	log := encodeCheckLog(t, everySignalEnvelopes()...)

	_, textOut, _ := executeCheck(t, []string{"-"}, log)
	_, sarifOut, _ := executeCheck(t, []string{"--format", "sarif", "-"}, log)
	code, first, _ := executeCheck(t, []string{"--format", "json", "-"}, log)
	if code != 1 {
		t.Fatalf("exit = %d, want 1: the report must not change the verdict\n%s", code, first)
	}
	report := decodeCheckJSON(t, first)
	if report.SchemaVersion != checkJSONVersion {
		t.Fatalf("schema_version = %d, want %d", report.SchemaVersion, checkJSONVersion)
	}
	if report.Outcome != "failed" {
		t.Fatalf("outcome = %q, want failed under the default gate", report.Outcome)
	}
	session := report.Sessions[0]
	if session.ID != "s1" || session.Label != "srv" || session.File != "" {
		t.Fatalf("session = %q label %q file %q, want s1, srv, and no file for stdin", session.ID, session.Label, session.File)
	}

	// Every signal is counted, and each count is the one the text report prints.
	// drift and loosened are the two the text summary line leaves out.
	for _, signal := range checkSignalOrder {
		if _, ok := session.Counts[string(signal)]; !ok {
			t.Fatalf("counts has no entry for %s:\n%s", signal, first)
		}
		if signal == checkDrift || signal == checkLoosened {
			continue
		}
		if want := checkTextSignalCount(t, textOut, checkTextCountField(signal)); session.Counts[string(signal)] != want {
			t.Fatalf("%s = %d in JSON, %d in the text report", signal, session.Counts[string(signal)], want)
		}
	}

	// The default gate is error, invalid and warn, so each of the three is failed
	// exactly when it counted something.
	var want []string
	for _, signal := range []checkSignal{checkError, checkInvalid, checkWarn} {
		if session.Counts[string(signal)] > 0 {
			want = append(want, string(signal))
		}
	}
	if strings.Join(session.Failed, ",") != strings.Join(want, ",") {
		t.Fatalf("failed = %v, want %v", session.Failed, want)
	}
	if strings.Join(report.FailedSignals, ",") != strings.Join(want, ",") {
		t.Fatalf("failed_signals = %v, want the session's own %v", report.FailedSignals, want)
	}

	// One JSON finding per SARIF result, in the same order and with the same words.
	results := decodeCheckSARIF(t, sarifOut).Runs[0].Results
	if len(results) != len(session.Findings) {
		t.Fatalf("sarif reports %d results and json %d findings", len(results), len(session.Findings))
	}
	for i, finding := range session.Findings {
		if finding.Signal == "" || finding.Text == "" {
			t.Fatalf("finding %d names no signal or says nothing: %+v", i, finding)
		}
		if results[i].RuleID != sarifRuleID(checkSignal(finding.Signal)) ||
			!strings.Contains(results[i].Message.Text, finding.Text) {
			t.Fatalf("sarif result %q does not match json finding %+v", results[i].Message.Text, finding)
		}
	}

	_, again, _ := executeCheck(t, []string{"--format", "json", "-"}, log)
	if again != first {
		t.Fatal("two runs over one log produced different reports")
	}
}

// TestCheckJSONListsEveryFinding. The text report lists twenty frames per signal
// and leaves the rest to a count. The JSON report is what a consumer reads
// instead of a log, so it holds all of them, each with the frame to open.
func TestCheckJSONListsEveryFinding(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	const failed = frameFindingsShown + 5
	var envelopes []proxy.Envelope
	for i := 1; i <= failed; i++ {
		envelopes = append(envelopes,
			checkEnvelope(uint64(2*i-1), proxy.ClientToServer,
				fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"search"}}`, i)),
			checkEnvelope(uint64(2*i), proxy.ServerToClient,
				fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"error":{"code":-32000,"message":"boom"}}`, i)),
		)
	}
	log := encodeCheckLog(t, envelopes...)

	_, textOut, _ := executeCheck(t, []string{"-"}, log)
	if !strings.Contains(textOut, fmt.Sprintf("and %d more", failed-frameFindingsShown)) {
		t.Fatalf("the text report must cap the list for this test to mean anything:\n%s", textOut)
	}
	_, jsonOut, _ := executeCheck(t, []string{"--format", "json", "-"}, log)
	session := decodeCheckJSON(t, jsonOut).Sessions[0]
	if len(session.Findings) != failed {
		t.Fatalf("findings = %d, want all %d", len(session.Findings), failed)
	}
	for i, finding := range session.Findings {
		// Each error is anchored at the response that carried it, every second frame.
		if finding.Signal != "error" || finding.Seq != uint64(2*i+2) {
			t.Fatalf("finding %d = %+v, want an error on frame %d", i, finding, 2*i+2)
		}
	}
}

// TestCheckJSONPassesAndFailsOnAssertions. A clean run writes empty lists where
// a failed one writes names, never null, so a consumer never has to tell the two
// apart. An assertion carries no signal, and still fails the run.
func TestCheckJSONPassesAndFailsOnAssertions(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	log := encodeCheckLog(t, everySignalEnvelopes()...)

	code, out, _ := executeCheck(t, []string{"--format", "json", "--fail-on", "incomplete", "-"}, log)
	if code != 0 {
		t.Fatalf("exit = %d, want 0 with no dropped frames\n%s", code, out)
	}
	report := decodeCheckJSON(t, out)
	if report.Outcome != "passed" || len(report.FailedSignals) != 0 || len(report.Sessions[0].Failed) != 0 || len(report.Sessions[0].Assertions) != 0 {
		t.Fatalf("a passing run must write passed and empty lists:\n%s", out)
	}
	if !strings.Contains(out, `"failed_signals": []`) || !strings.Contains(out, `"assertions": []`) {
		t.Fatalf("an empty list must be written as [], not null:\n%s", out)
	}

	code, out, _ = executeCheck(t, []string{"--format", "json", "--fail-on", "incomplete", "--expect-tool", "never_called", "-"}, log)
	if code != 1 {
		t.Fatalf("exit = %d, want 1 for a broken assertion\n%s", code, out)
	}
	report = decodeCheckJSON(t, out)
	want := `expected tool "never_called" was never called`
	if report.Outcome != "failed" || len(report.FailedSignals) != 0 || len(report.Sessions[0].Assertions) != 1 || report.Sessions[0].Assertions[0] != want {
		t.Fatalf("outcome %q failed_signals %v assertions %v, want failed, none, and %q", report.Outcome, report.FailedSignals, report.Sessions[0].Assertions, want)
	}
}

// TestCheckJSONNamesTheFileOfEachSession. Several captures are checked in one
// run, and a consumer acting on a finding has to know which log to open.
func TestCheckJSONNamesTheFileOfEachSession(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	dir := t.TempDir()
	quiet := []proxy.Envelope{
		{SessionID: "s2", ServerLabel: "other", Seq: 1, TS: time.Unix(1, 0), Direction: proxy.ClientToServer,
			Raw: json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)},
		{SessionID: "s2", ServerLabel: "other", Seq: 2, TS: time.Unix(2, 0), Direction: proxy.ServerToClient,
			Raw: json.RawMessage(`{"jsonrpc":"2.0","id":1,"result":{}}`)},
	}
	writeCheckLog(t, filepath.Join(dir, "a.jsonl"), checkErrorEnvelopes()...)
	writeCheckLog(t, filepath.Join(dir, "b.jsonl"), quiet...)

	_, out, _ := executeCheck(t, []string{"--format", "json", dir}, "")
	var report checkJSONReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, out)
	}
	if len(report.Sessions) != 2 {
		t.Fatalf("sessions = %d, want 2:\n%s", len(report.Sessions), out)
	}
	first, second := report.Sessions[0], report.Sessions[1]
	if first.ID != "s1" || first.Label != "srv" || first.File != filepath.Join(dir, "a.jsonl") {
		t.Fatalf("first session = %q %q %q", first.ID, first.Label, first.File)
	}
	if second.ID != "s2" || second.Label != "other" || second.File != filepath.Join(dir, "b.jsonl") {
		t.Fatalf("second session = %q %q %q", second.ID, second.Label, second.File)
	}
	// One session failed and the other did not, and the run fails on the one.
	if strings.Join(first.Failed, ",") != "error" || len(second.Failed) != 0 || report.Outcome != "failed" {
		t.Fatalf("first failed %v, second failed %v, outcome %q", first.Failed, second.Failed, report.Outcome)
	}
	if second.Baseline.Created {
		t.Fatal("a session that never advertised a tool recorded no baseline")
	}
}

// TestCheckJSONPaysForNoLineIndex. Only SARIF points a reader at a line of the
// log. The JSON report names a frame by its seq, which every envelope carries.
func TestCheckJSONPaysForNoLineIndex(t *testing.T) {
	if checkFormatJSON.needsLineIndex() {
		t.Fatal("the json report names frames by seq and must not build the per-frame line index")
	}
}

// TestCheckJSONReportMatchesItsSchema holds docs/check-report.schema.json to the
// report, both ways: a field the schema does not describe, or a description of
// a field no report carries, fails here rather than in somebody's importer.
func TestCheckJSONReportMatchesItsSchema(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	log := encodeCheckLog(t, everySignalEnvelopes()...)
	_, out, _ := executeCheck(t, []string{"--format", "json", "--expect-tool", "never_called", "-"}, log)

	schemaPath := filepath.Join("..", "..", "docs", "check-report.schema.json")
	raw, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatalf("%s is not valid JSON Schema: %v", schemaPath, err)
	}
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource(schemaPath, doc); err != nil {
		t.Fatal(err)
	}
	compiled, err := compiler.Compile(schemaPath)
	if err != nil {
		t.Fatal(err)
	}
	instance, err := jsonschema.UnmarshalJSON(strings.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if err := compiled.Validate(instance); err != nil {
		t.Fatalf("the report does not match its schema: %v\n%s", err, out)
	}

	var schema any
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	described := map[string]bool{}
	collectSchemaProperties(schema, described)
	for _, typ := range []reflect.Type{
		reflect.TypeFor[checkJSONReport](),
		reflect.TypeFor[checkJSONSession](),
		reflect.TypeFor[checkJSONFinding](),
		reflect.TypeFor[checkJSONBaseline](),
	} {
		for f := range typ.Fields() {
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if !described[name] {
				t.Errorf("%s.%s is written as %q and described by no schema property", typ.Name(), f.Name, name)
			}
			delete(described, name)
		}
	}
	if len(described) > 0 {
		names := make([]string, 0, len(described))
		for name := range described {
			names = append(names, name)
		}
		sort.Strings(names)
		t.Errorf("the schema describes fields no report carries: %s", strings.Join(names, ", "))
	}
}

// collectSchemaProperties gathers the name of every property the schema
// describes, at any depth.
func collectSchemaProperties(node any, into map[string]bool) {
	switch value := node.(type) {
	case map[string]any:
		if props, ok := value["properties"].(map[string]any); ok {
			for name := range props {
				into[name] = true
			}
		}
		for _, child := range value {
			collectSchemaProperties(child, into)
		}
	case []any:
		for _, child := range value {
			collectSchemaProperties(child, into)
		}
	}
}

// TestCheckJSONSeparatesABaselineFromFindings. A first run records the tool
// baseline and compares nothing, and the gate counts that as a failure for a
// run that selected drift or loosened, since one that verified nothing must not
// pass. A count of one would tell a reader of the report that a tool definition
// moved when none did, so the state belongs to baseline and the counts stay at
// what was found.
func TestCheckJSONSeparatesABaselineFromFindings(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	log := toolsListLog(t, `{"name":"search","inputSchema":{"type":"object"}}`)

	_, out, _ := executeCheck(t, []string{"--format", "json", "-"}, log)
	report := decodeCheckJSON(t, out)
	session := report.Sessions[0]
	if report.Outcome != "passed" || len(report.FailedSignals) != 0 || !session.Baseline.Created {
		t.Fatalf("a default run must pass, fail nothing and say the baseline was recorded:\n%s", out)
	}
	if session.Counts["drift"] != 0 || session.Counts["loosened"] != 0 {
		t.Fatalf("nothing was compared, so nothing changed, got drift=%d loosened=%d:\n%s",
			session.Counts["drift"], session.Counts["loosened"], out)
	}

	for _, signal := range []string{"drift", "loosened"} {
		// The run above left a baseline behind, so start from an empty state
		// directory again, the way an ephemeral CI does on every run.
		t.Setenv("MCPSNOOP_HOME", t.TempDir())
		code, out, _ := executeCheck(t, []string{"--format", "json", "--fail-on", signal, "-"}, log)
		if code != 1 {
			t.Fatalf("exit = %d under --fail-on %s with no baseline to compare, want 1\n%s", code, signal, out)
		}
		report := decodeCheckJSON(t, out)
		session := report.Sessions[0]
		if report.Outcome != "failed" || strings.Join(report.FailedSignals, ",") != signal ||
			strings.Join(session.Failed, ",") != signal || !session.Baseline.Created {
			t.Fatalf("the run must fail on %s and name it, with the cause under baseline:\n%s", signal, out)
		}
		if session.Counts[signal] != 0 {
			t.Fatalf("counts.%s = %d, want 0 since no tool definition changed:\n%s", signal, session.Counts[signal], out)
		}
		for _, finding := range session.Findings {
			// An unverified baseline is a fact about the run and not a finding
			// about the traffic, so it is not listed as one.
			if finding.Signal == signal {
				t.Fatalf("the report lists the unverified baseline as a %s finding: %+v", signal, finding)
			}
		}
	}

	// Once a baseline exists and the definitions are unchanged, the selected
	// signal passes and the report says nothing moved.
	dir := t.TempDir()
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	_, _, _ = executeCheck(t, []string{"--format", "json", "--baseline", dir, "-"}, log)
	code, out, _ := executeCheck(t, []string{"--format", "json", "--fail-on", "drift,loosened", "--baseline", dir, "-"}, log)
	if report := decodeCheckJSON(t, out); code != 0 || report.Sessions[0].Baseline.Created || report.Sessions[0].Counts["drift"] != 0 {
		t.Fatalf("a compared baseline with no change must pass:\n%s", out)
	}
}
