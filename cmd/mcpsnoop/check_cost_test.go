package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/kerlenton/mcpsnoop/internal/proxy"
)

// sizedToolsLog is one session advertising one tool per description length
// given, named tool-1, tool-2 and so on in that order.
func sizedToolsLog(t *testing.T, descriptionLengths ...int) string {
	t.Helper()
	tools := make([]string, 0, len(descriptionLengths))
	for i, length := range descriptionLengths {
		tools = append(tools, fmt.Sprintf(`{"name":"tool-%d","description":%q,"inputSchema":{"type":"object"}}`,
			i+1, strings.Repeat("x", length)))
	}
	return toolsListLog(t, tools...)
}

// weighedBytes reads the total a budget failure names back out of its message.
func weighedBytes(t *testing.T, stdout string) int {
	t.Helper()
	match := regexp.MustCompile(`weighs (\d+) bytes`).FindStringSubmatch(stdout)
	if match == nil {
		t.Fatalf("no weight in the output:\n%s", stdout)
	}
	n, err := strconv.Atoi(match[1])
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// TestCheckToolDefBudget. The budget is on the bytes the client was handed, and
// a failure names the tools the weight is in, heaviest first.
func TestCheckToolDefBudget(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	log := sizedToolsLog(t, 100, 200, 300)

	if code, stdout, _ := executeCheck(t, []string{"--max-tool-def-bytes", "100000", "-"}, log); code != 0 {
		t.Fatalf("exit = %d under a budget the list fits, want 0\n%s", code, stdout)
	}
	// Off by default, and counted on no run that did not ask.
	if code, stdout, _ := executeCheck(t, []string{"-"}, log); code != 0 || strings.Contains(stdout, "weighs") {
		t.Fatalf("a run without a budget must pass and say nothing about weight:\n%s", stdout)
	}

	code, stdout, _ := executeCheck(t, []string{"--max-tool-def-bytes", "1", "-"}, log)
	if code != 1 {
		t.Fatalf("exit = %d under a budget the list is over, want 1\n%s", code, stdout)
	}
	total := weighedBytes(t, stdout)
	if want := fmt.Sprintf("assertion failed: the tool list weighs %d bytes across 3 tools, over the 1 byte budget", total); !strings.Contains(stdout, want) {
		t.Fatalf("stdout missing %q:\n%s", want, stdout)
	}
	// Heaviest first: each name comes after the one before it.
	order := []string{`"tool-3" at `, `"tool-2" at `, `"tool-1" at `}
	at := 0
	for _, want := range order {
		if i := strings.Index(stdout[at:], want); i < 0 {
			t.Fatalf("the heaviest tools must be named heaviest first, missing %q:\n%s", want, stdout)
		} else {
			at += i
		}
	}
	if code, _, _ := executeCheck(t, []string{"--max-tool-def-bytes", strconv.Itoa(total - 1), "-"}, log); code != 1 {
		t.Fatalf("exit = %d one byte under the weight, want 1", code)
	}
	if code, _, _ := executeCheck(t, []string{"--max-tool-def-bytes", strconv.Itoa(total), "-"}, log); code != 0 {
		t.Fatalf("exit = %d at exactly the weight, want 0", code)
	}
}

// TestCheckToolCountAndDescriptionBudgets. Each budget is its own flag and its
// own sentence, and one that is not set judges nothing.
func TestCheckToolCountAndDescriptionBudgets(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	log := sizedToolsLog(t, 100, 5000, 6000)

	if code, stdout, _ := executeCheck(t, []string{"--max-tools", "3", "-"}, log); code != 0 {
		t.Fatalf("exit = %d with three tools under a three tool budget, want 0\n%s", code, stdout)
	}
	code, stdout, _ := executeCheck(t, []string{"--max-tools", "2", "-"}, log)
	if code != 1 || !strings.Contains(stdout, "assertion failed: the tool list advertises 3 tools, over the 2 tool budget") {
		t.Fatalf("exit = %d, want 1 naming the count:\n%s", code, stdout)
	}

	code, stdout, _ = executeCheck(t, []string{"--max-tool-desc-bytes", "1024", "-"}, log)
	if code != 1 {
		t.Fatalf("exit = %d with two descriptions over the budget, want 1\n%s", code, stdout)
	}
	// A description is measured JSON encoded, so its quotes are two of the bytes.
	if want := "assertion failed: 2 tool descriptions exceed the description budget of 1024 bytes; largest: tool \"tool-3\" at 6002 bytes"; !strings.Contains(stdout, want) {
		t.Fatalf("stdout missing %q:\n%s", want, stdout)
	}
	// The description budget alone says nothing about the count or the weight.
	if strings.Contains(stdout, "advertises") || strings.Contains(stdout, "weighs") {
		t.Fatalf("a description budget must not report the other two:\n%s", stdout)
	}
	if code, _, _ := executeCheck(t, []string{"--max-tool-desc-bytes", "6002", "-"}, log); code != 0 {
		t.Fatalf("exit = %d with every description inside the budget, want 0", code)
	}
}

// TestCheckToolBudgetsNameAnEstimateOnlyWhenAsked. Bytes are what was measured.
// A token count depends on the model, so it is an estimate, it is labelled as
// one, and a run that named no ratio gets none.
func TestCheckToolBudgetsNameAnEstimateOnlyWhenAsked(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	log := sizedToolsLog(t, 100, 200, 300)

	_, plain, _ := executeCheck(t, []string{"--max-tools", "1", "-"}, log)
	if strings.Contains(plain, "tokens") {
		t.Fatalf("no ratio was given, so no token count may appear:\n%s", plain)
	}
	_, stdout, _ := executeCheck(t, []string{"--max-tool-def-bytes", "400", "--bytes-per-token", "4", "-"}, log)
	total := weighedBytes(t, stdout)
	want := fmt.Sprintf("the tool list weighs %d bytes (about %d tokens) across 3 tools, over the 400 byte budget (about 100 tokens)",
		total, (total+2)/4)
	if !strings.Contains(stdout, want) {
		t.Fatalf("stdout missing %q:\n%s", want, stdout)
	}
	if code, stdout, _ := executeCheck(t, []string{"--bytes-per-token", "-1", "-"}, log); code != 2 || stdout != "" {
		t.Fatalf("a negative ratio = exit %d with stdout %q, want 2 and nothing on stdout", code, stdout)
	}
}

// TestCheckToolBudgetsJudgeOnlyThePagesSeen. A listing that never finished has
// a cost so far rather than a total, and the message must not pass the first
// off as the second.
func TestCheckToolBudgetsJudgeOnlyThePagesSeen(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	log := encodeCheckLog(t,
		checkEnvelope(1, proxy.ClientToServer, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`),
		checkEnvelope(2, proxy.ServerToClient,
			`{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"first","inputSchema":{"type":"object"}}],"nextCursor":"page-2"}}`),
	)

	code, stdout, _ := executeCheck(t, []string{"--max-tool-def-bytes", "1", "-"}, log)
	if code != 1 || !strings.Contains(stdout, "the tool list so far weighs ") || strings.Contains(stdout, "the tool list weighs ") {
		t.Fatalf("an unfinished listing must be reported as what was seen so far:\n%s", stdout)
	}
}

// TestCheckToolBudgetsNeedNoListing. A session that never listed its tools
// advertised nothing, so there is nothing to weigh and nothing to fail on.
func TestCheckToolBudgetsNeedNoListing(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	log := encodeCheckLog(t,
		checkEnvelope(1, proxy.ClientToServer, `{"jsonrpc":"2.0","id":1,"method":"ping"}`),
		checkEnvelope(2, proxy.ServerToClient, `{"jsonrpc":"2.0","id":1,"result":{}}`),
	)
	if code, stdout, _ := executeCheck(t, []string{"--max-tool-def-bytes", "1", "--max-tools", "1", "-"}, log); code != 0 {
		t.Fatalf("exit = %d for a session with no tool list, want 0\n%s", code, stdout)
	}
}

// TestCheckToolBudgetsReachEveryFormat. An assertion fails the run in every
// format, so it has to be readable in every format too.
func TestCheckToolBudgetsReachEveryFormat(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	log := sizedToolsLog(t, 100, 100)
	const want = "the tool list advertises 2 tools, over the 1 tool budget"

	_, junit, _ := executeCheck(t, []string{"--format", "junit", "--max-tools", "1", "-"}, log)
	if !strings.Contains(junit, `<failure message="`+want+`" type="mcpsnoop.check.assertion"`) {
		t.Fatalf("junit does not name the broken budget:\n%s", junit)
	}
	code, sarif, _ := executeCheck(t, []string{"--format", "sarif", "--max-tools", "1", "-"}, log)
	results := sarifResultsFor(decodeCheckSARIF(t, sarif), sarifAssertionRuleID)
	if code != 1 || len(results) != 1 || !strings.Contains(results[0].Message.Text, want) || results[0].Level != "error" {
		t.Fatalf("sarif results = %+v, want one error naming the broken budget", results)
	}
	_, jsonOut, _ := executeCheck(t, []string{"--format", "json", "--max-tools", "1", "-"}, log)
	report := decodeCheckJSON(t, jsonOut)
	if report.Outcome != "failed" || len(report.FailedSignals) != 0 || len(report.Sessions[0].Assertions) != 1 {
		t.Fatalf("json must fail the run on the assertion alone:\n%s", jsonOut)
	}
}
