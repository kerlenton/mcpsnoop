package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kerlenton/mcpsnoop/internal/exporter"
	hubpkg "github.com/kerlenton/mcpsnoop/internal/hub"
	"github.com/kerlenton/mcpsnoop/internal/paths"
	"github.com/kerlenton/mcpsnoop/internal/proxy"
	"github.com/kerlenton/mcpsnoop/internal/store"
	"github.com/kerlenton/mcpsnoop/internal/tui"
)

func TestLabelFor(t *testing.T) {
	cases := []struct {
		cmd  []string
		want string
	}{
		{[]string{"npx", "-y", "@modelcontextprotocol/server-everything"}, "server-everything"},
		{[]string{"npx", "-y", "@modelcontextprotocol/server-filesystem", "/Users/me/code"}, "server-filesystem"},
		{[]string{"node", "build/index.js"}, "index.js"},
		{[]string{"python3", "-m", "my_mcp_server"}, "my_mcp_server"},
		{[]string{"uvx", "some-mcp"}, "some-mcp"},
		{[]string{"./bin/myserver"}, "myserver"},
		{[]string{"deno", "run", "-A", "server.ts"}, "server.ts"},
	}
	for _, c := range cases {
		if got := labelFor(c.cmd); got != c.want {
			t.Errorf("labelFor(%v) = %q, want %q", c.cmd, got, c.want)
		}
	}
}

// TestNewSessionIDIsUniquePerRun is the regression for a reused PID silently
// discarding a whole session. The hub deduplicates on a per-session high-water
// mark of Seq, so two runs sharing an id lose the second one entirely, with no
// gap reported and nothing on screen. Uniqueness therefore has to hold per run,
// which the PID cannot give, since it repeats.
func TestNewSessionIDIsUniquePerRun(t *testing.T) {
	const runs = 1000
	seen := make(map[string]bool, runs)
	for range runs {
		id := newSessionID("server.py")
		if seen[id] {
			t.Fatalf("two runs produced the same session id %q; a repeat here is the bug", id)
		}
		seen[id] = true
	}
}

// TestNewSessionIDGivesEachRunItsOwnLog covers the other half of the collision:
// the id is also the log file name, so two runs sharing one would append into a
// single file and leave one capture holding two sessions whose Seq both start
// at 1.
func TestNewSessionIDGivesEachRunItsOwnLog(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	first, second := newSessionID("server.py"), newSessionID("server.py")
	if paths.SessionLogPath(first) == paths.SessionLogPath(second) {
		t.Fatalf("two runs must not share a log file: %s", paths.SessionLogPath(first))
	}
}

// TestNewSessionIDStaysReadable keeps the id greppable and matchable to a
// process. It is what a person types into `mcpsnoop open` and what the shim
// prints on startup, so the label has to lead and the PID has to survive.
func TestNewSessionIDStaysReadable(t *testing.T) {
	id := newSessionID("server.py")
	if !strings.HasPrefix(id, "server.py-") {
		t.Fatalf("session id %q should start with the label", id)
	}
	if !strings.Contains(id, fmt.Sprintf("-%d-", os.Getpid())) {
		t.Fatalf("session id %q should still carry the pid", id)
	}
	// The id becomes a file name under the sessions directory, so the suffix
	// must not introduce a separator. (A label that does is issue #155.)
	if strings.ContainsAny(id, `/\`) {
		t.Fatalf("session id %q must be usable as a file name", id)
	}
}

// stubShim replaces the shim runner so routing tests can capture the wrapped
// command without spawning a process, and returns a restore func.
func stubShim(capture *[]string) func() {
	orig := runShimFn
	runShimFn = func(command []string, _, _ string, _ bool, _ proxy.RedactConfig, _ traceOptions) int {
		*capture = command
		return 0
	}
	return func() { runShimFn = orig }
}

func TestExecuteStampsHARCreatorVersion(t *testing.T) {
	// har.go defaults exporter.Version to "dev" so `go install` builds still
	// stamp something. execute() must overwrite it with the real binary version,
	// the same source the help overlay uses, or every tagged HAR reads "dev".
	var got []string
	defer stubShim(&got)()

	exporter.Version = "stale"
	if code := execute([]string{"--", "server"}); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if exporter.Version != appVersion() {
		t.Fatalf("HAR creator version = %q, want appVersion() %q", exporter.Version, appVersion())
	}
}

func TestRootPassesWrappedCommandThroughUntouched(t *testing.T) {
	var got []string
	defer stubShim(&got)()

	if code := execute([]string{"--label", "x", "--", "node", "server.js", "--inspect"}); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	want := []string{"node", "server.js", "--inspect"}
	if !slices.Equal(got, want) {
		t.Fatalf("wrapped command = %v, want %v", got, want)
	}
}

func TestRootDashDashDoesNotDispatchSubcommand(t *testing.T) {
	// `mcpsnoop -- http` must run a server named http, not the http subcommand.
	var got []string
	defer stubShim(&got)()

	if code := execute([]string{"--", "http"}); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if !slices.Equal(got, []string{"http"}) {
		t.Fatalf("wrapped command = %v, want [http]", got)
	}
}

func TestRootWithoutDashDashStopsAtFirstPositional(t *testing.T) {
	// Without `--`, the wrapped command's own flags must not be parsed by mcpsnoop.
	var got []string
	defer stubShim(&got)()

	if code := execute([]string{"node", "server.js", "--inspect"}); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	want := []string{"node", "server.js", "--inspect"}
	if !slices.Equal(got, want) {
		t.Fatalf("wrapped command = %v, want %v", got, want)
	}
}

// A label names files: it flows verbatim into the session id and so into the
// trace path under SessionsDir, so `--label ../../evil` would write the trace
// outside the state dir and produce a session `open` cannot find again. It must
// be rejected up front with a clear error, not sanitised into a different label
// that would silently re-key the tool baseline.
func TestRootRejectsPathHostileLabel(t *testing.T) {
	for _, label := range []string{"../../evil", "srv/one", `srv\one`, "nul\x00label"} {
		var got []string
		restore := stubShim(&got)

		code := execute([]string{"--label", label, "--", "node", "server.js"})
		restore()
		if code != 2 {
			t.Fatalf("--label %q exit = %d, want 2", label, code)
		}
		if got != nil {
			t.Fatalf("the shim must not run under a rejected label %q, ran %v", label, got)
		}
	}

	// An ordinary label still wraps the command.
	var got []string
	defer stubShim(&got)()
	if code := execute([]string{"--label", "server-everything", "--", "node", "server.js"}); code != 0 {
		t.Fatalf("exit = %d, want 0 for a plain label", code)
	}
}

// The same rule holds for a label read from .mcpsnoop.toml, which is exactly
// the generated-or-shared file the check exists for.
func TestRootRejectsPathHostileLabelFromConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".mcpsnoop.toml"), []byte("label = \"../../evil\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	var got []string
	defer stubShim(&got)()
	if code := execute([]string{"--", "node", "server.js"}); code != 2 {
		t.Fatalf("exit = %d, want 2 for a hostile config label", code)
	}
	if got != nil {
		t.Fatalf("the shim must not run under a rejected config label, ran %v", got)
	}
}

// TestHTTPRejectsPathHostileLabel checks the http command applies the same rule
// as the shim. It stubs the proxy rather than letting the command reach
// RunHTTP: without the stub, a run where the check fails to fire binds the real
// listen address and blocks until the package timeout, so the test that is meant
// to report one bad label instead takes the whole package down with it.
func TestHTTPRejectsPathHostileLabel(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	ran := false
	defer stubHTTP(&ran)()

	cmd := newHTTPCmd()
	cmd.SetArgs([]string{"--label", "../../evil", "--target", "http://localhost:1/mcp"})
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true

	err := cmd.Execute()
	var code exitCode
	if !errors.As(err, &code) || int(code) != 2 {
		t.Fatalf("http --label ../../evil = %v, want exit code 2", err)
	}
	if ran {
		t.Fatal("a rejected label must be refused before the proxy starts")
	}
}

// stubHTTP replaces the proxy runner and returns a function restoring it.
func stubHTTP(ran *bool) func() {
	prev := runHTTPFn
	runHTTPFn = func(context.Context, proxy.HTTPConfig) error {
		*ran = true
		return nil
	}
	return func() { runHTTPFn = prev }
}

func TestRootNoArgsRunsHubNotShim(t *testing.T) {
	hub := false
	gotLimit := -1
	gotMetrics := "unset"
	origHub := runHubFn
	runHubFn = func(limit int, metrics string) int {
		hub = true
		gotLimit = limit
		gotMetrics = metrics
		return 0
	}
	defer func() { runHubFn = origHub }()

	origShim := runShimFn
	runShimFn = func([]string, string, string, bool, proxy.RedactConfig, traceOptions) int {
		t.Fatal("shim ran for bare mcpsnoop, want hub")
		return 0
	}
	defer func() { runShimFn = origShim }()

	if code := execute(nil); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if !hub {
		t.Fatal("bare mcpsnoop did not launch the hub")
	}
	if gotLimit != hubpkg.DefaultBackfillLimit {
		t.Fatalf("history limit = %d, want default %d", gotLimit, hubpkg.DefaultBackfillLimit)
	}
	if gotMetrics != "" {
		t.Fatalf("default metrics listener = %q, want disabled", gotMetrics)
	}
}

func TestRootHistoryLimitConfiguresHub(t *testing.T) {
	gotLimit := -1
	origHub := runHubFn
	runHubFn = func(limit int, _ string) int {
		gotLimit = limit
		return 0
	}
	defer func() { runHubFn = origHub }()

	if code := execute([]string{"--history-limit", "7"}); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if gotLimit != 7 {
		t.Fatalf("history limit = %d, want 7", gotLimit)
	}
}

func TestRootMetricsListenIsHubOnlyAndOptIn(t *testing.T) {
	var got string
	orig := runHubFn
	runHubFn = func(_ int, listen string) int {
		got = listen
		return 0
	}
	defer func() { runHubFn = orig }()

	if code := execute([]string{"--metrics-listen", "127.0.0.1:9464"}); code != 0 {
		t.Fatalf("hub with metrics listener exit = %d, want 0", code)
	}
	if got != "127.0.0.1:9464" {
		t.Fatalf("metrics listener = %q, want explicit address", got)
	}

	var ran bool
	origShim := runShimFn
	runShimFn = func([]string, string, string, bool, proxy.RedactConfig, traceOptions) int {
		ran = true
		return 0
	}
	defer func() { runShimFn = origShim }()
	if code := execute([]string{"--metrics-listen", "127.0.0.1:9464", "--", "server"}); code != 2 {
		t.Fatalf("shim with metrics listener exit = %d, want 2", code)
	}
	if ran {
		t.Fatal("metrics listener must not instantiate the shim path")
	}
}

func TestRedactKeysFlagParsesCommaSeparatedAndRepeatedValues(t *testing.T) {
	var flag redactKeysFlag
	if err := flag.Set("token, api_key"); err != nil {
		t.Fatal(err)
	}
	if err := flag.Set("password"); err != nil {
		t.Fatal(err)
	}

	cfg := redactConfig(false, flag, nil, nil)
	if cfg.CommonSecrets {
		t.Fatal("CommonSecrets = true, want false")
	}
	if got, want := cfg.Keys, []string{"token", "api_key", "password"}; !slices.Equal(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
	if got := flag.String(); got != "token,api_key,password" {
		t.Fatalf("String() = %q, want token,api_key,password", got)
	}
}

func TestRedactKeysFlagConfigEnablesCommonSecretsPreset(t *testing.T) {
	var flag redactKeysFlag
	if err := flag.Set("custom_secret"); err != nil {
		t.Fatal(err)
	}

	cfg := redactConfig(true, flag, nil, nil)
	if !cfg.CommonSecrets {
		t.Fatal("CommonSecrets = false, want true")
	}
	if got, want := cfg.Keys, []string{"custom_secret"}; !slices.Equal(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
}

func TestExportRedactsCapturedSessionWithoutModifyingInput(t *testing.T) {
	input, original := writeUnredactedSession(t)
	output := filepath.Join(t.TempDir(), "session.json")
	if err := os.WriteFile(output, bytes.Repeat([]byte("stale"), 2048), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"export", input, "--format", "json"}
	args = append(args, capturedSessionRedactionFlags()...)
	args = append(args, "--output", output)

	if code := execute(args); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	got, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(got) {
		t.Fatalf("export did not replace the existing output cleanly:\n%s", got)
	}
	assertCapturedSessionRedacted(t, got)
	assertFileUnchanged(t, input, original)
}

func TestExportRejectsSourceAsOutputWithoutModifyingInput(t *testing.T) {
	t.Run("path", func(t *testing.T) {
		input, original := writeUnredactedSession(t)
		if code := execute([]string{"export", input, "--redact-secrets", "--output", input}); code != 1 {
			t.Fatalf("exit = %d, want 1", code)
		}
		assertFileUnchanged(t, input, original)
	})

	t.Run("hard link", func(t *testing.T) {
		input, original := writeUnredactedSession(t)
		output := filepath.Join(t.TempDir(), "same-session.jsonl")
		if err := os.Link(input, output); err != nil {
			t.Skipf("hard links unavailable: %v", err)
		}
		if code := execute([]string{"export", input, "--redact-secrets", "--output", output}); code != 1 {
			t.Fatalf("exit = %d, want 1", code)
		}
		assertFileUnchanged(t, input, original)
	})

	t.Run("stdin file", func(t *testing.T) {
		input, original := writeUnredactedSession(t)
		in, err := os.Open(input)
		if err != nil {
			t.Fatal(err)
		}
		defer in.Close()

		cmd := newExportCmd()
		cmd.SetIn(in)
		cmd.SetArgs([]string{"-", "--redact-secrets", "--output", input})
		cmd.SilenceErrors = true
		err = cmd.Execute()
		var code exitCode
		if !errors.As(err, &code) || code != 1 {
			t.Fatalf("error = %v, want exit status 1", err)
		}
		assertFileUnchanged(t, input, original)
	})
}

func TestOpenRedactsCapturedSessionInMemoryWithoutModifyingInput(t *testing.T) {
	input, original := writeUnredactedSession(t)
	var opened *store.Store
	previous := runOpenTUIFn
	runOpenTUIFn = func(_ context.Context, st *store.Store, _ ...tui.Option) error {
		opened = st
		return nil
	}
	defer func() { runOpenTUIFn = previous }()

	args := []string{"open", input}
	args = append(args, capturedSessionRedactionFlags()...)
	if code := execute(args); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if opened == nil {
		t.Fatal("open did not pass a store to the TUI")
	}
	events := opened.Timeline("s1")
	if len(events) != 1 {
		t.Fatalf("timeline has %d events, want 1", len(events))
	}
	assertCapturedSessionRedacted(t, events[0].Raw)
	assertFileUnchanged(t, input, original)
}

func TestCapturedSessionReadDefaultsRemainUnredacted(t *testing.T) {
	input, original := writeUnredactedSession(t)
	output := filepath.Join(t.TempDir(), "session.json")
	if code := execute([]string{"export", input, "--format", "json", "--output", output}); code != 0 {
		t.Fatalf("export exit = %d, want 0", code)
	}
	exported, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"common-secret", "key-secret", "value-only-789", "path-secret"} {
		if !bytes.Contains(exported, []byte(secret)) {
			t.Fatalf("default export omitted %q:\n%s", secret, exported)
		}
	}

	var opened *store.Store
	previous := runOpenTUIFn
	runOpenTUIFn = func(_ context.Context, st *store.Store, _ ...tui.Option) error {
		opened = st
		return nil
	}
	defer func() { runOpenTUIFn = previous }()
	if code := execute([]string{"open", input}); code != 0 {
		t.Fatalf("open exit = %d, want 0", code)
	}
	if opened == nil {
		t.Fatal("open did not pass a store to the TUI")
	}
	events := opened.Timeline("s1")
	if len(events) != 1 {
		t.Fatalf("timeline has %d events, want 1", len(events))
	}
	for _, secret := range []string{"common-secret", "key-secret", "value-only-789", "path-secret"} {
		if !bytes.Contains(events[0].Raw, []byte(secret)) {
			t.Fatalf("default open omitted %q:\n%s", secret, events[0].Raw)
		}
	}
	assertFileUnchanged(t, input, original)
}

func TestCapturedSessionCommandsExposeRedactionFlags(t *testing.T) {
	exportCmd, openCmd := newExportCmd(), newOpenCmd()
	for _, flag := range []string{"redact-secrets", "redact-key", "redact-value", "redact-path"} {
		if exportCmd.Flags().Lookup(flag) == nil {
			t.Errorf("export command is missing --%s", flag)
		}
		if openCmd.Flags().Lookup(flag) == nil {
			t.Errorf("open command is missing --%s", flag)
		}
	}
}

func writeUnredactedSession(t *testing.T) (string, []byte) {
	t.Helper()
	input := filepath.Join(t.TempDir(), "session.jsonl")
	env := proxy.Envelope{
		SessionID:   "s1",
		ServerLabel: "server",
		Seq:         1,
		TS:          time.Unix(1, 0),
		Direction:   proxy.ClientToServer,
		Transport:   proxy.TransportStdio,
		Raw:         json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"lookup","arguments":{"authorization":"common-secret","project_token":"key-secret","note":"value-only-789","nested":{"private":"path-secret"},"keep":"visible"}}}`),
	}
	line, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	original := append(line, '\n')
	if err := os.WriteFile(input, original, 0o600); err != nil {
		t.Fatal(err)
	}
	return input, original
}

func capturedSessionRedactionFlags() []string {
	return []string{
		"--redact-secrets",
		"--redact-key", "project_token",
		"--redact-value", `value-only-[0-9]+`,
		"--redact-path", "$.params.arguments.nested.private",
	}
}

func assertCapturedSessionRedacted(t *testing.T, got []byte) {
	t.Helper()
	for _, secret := range []string{"common-secret", "key-secret", "value-only-789", "path-secret"} {
		if bytes.Contains(got, []byte(secret)) {
			t.Errorf("redacted view still contains %q:\n%s", secret, got)
		}
	}
	if !bytes.Contains(got, []byte("[REDACTED]")) {
		t.Errorf("redacted view does not contain the redaction marker:\n%s", got)
	}
	if !bytes.Contains(got, []byte("visible")) {
		t.Errorf("redacted view omitted the safe value:\n%s", got)
	}
}

func assertFileUnchanged(t *testing.T, path string, want []byte) {
	t.Helper()
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, want) {
		t.Fatal("read command modified the captured session")
	}
}

func TestResolveOpenSessionPathSupportsSessionIDNewestAndStdin(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("MCPSNOOP_HOME", stateDir)

	older := paths.SessionLogPath("older")
	newer := paths.SessionLogPath("newer")
	if err := os.WriteFile(older, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newer, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	olderTime := time.Date(2026, 7, 9, 12, 0, 0, 0, time.UTC)
	newerTime := olderTime.Add(time.Hour)
	if err := os.Chtimes(older, olderTime, olderTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(newer, newerTime, newerTime); err != nil {
		t.Fatal(err)
	}

	path, usedStdin, err := resolveOpenSessionPath("newer")
	if err != nil {
		t.Fatal(err)
	}
	if usedStdin || path != newer {
		t.Fatalf("resolveOpenSessionPath(\"newer\") = %q, %v; want %q, false", path, usedStdin, newer)
	}

	path, usedStdin, err = resolveOpenSessionPath("")
	if err != nil {
		t.Fatal(err)
	}
	if usedStdin || path != newer {
		t.Fatalf("resolveOpenSessionPath(\"\") = %q, %v; want newest %q, false", path, usedStdin, newer)
	}

	// An existing path outside the sessions directory passes through unchanged.
	external := filepath.Join(t.TempDir(), "capture.jsonl")
	if err := os.WriteFile(external, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path, usedStdin, err = resolveOpenSessionPath(external)
	if err != nil {
		t.Fatal(err)
	}
	if usedStdin || path != external {
		t.Fatalf("resolveOpenSessionPath(%q) = %q, %v; want it unchanged, false", external, path, usedStdin)
	}

	path, usedStdin, err = resolveOpenSessionPath("-")
	if err != nil {
		t.Fatal(err)
	}
	if !usedStdin || path != "" {
		t.Fatalf("resolveOpenSessionPath(\"-\") = %q, %v; want empty path, true", path, usedStdin)
	}
}

func TestRedactValuesFlagParsesRepeatedRegexes(t *testing.T) {
	var flag redactValuesFlag
	if err := flag.Set(`sk-[A-Za-z0-9]+`); err != nil {
		t.Fatal(err)
	}
	if err := flag.Set(`Bearer\s+\S+`); err != nil {
		t.Fatal(err)
	}

	cfg := redactConfig(false, nil, flag, nil)
	if got, want := cfg.ValuePatterns, []string{`sk-[A-Za-z0-9]+`, `Bearer\s+\S+`}; !slices.Equal(got, want) {
		t.Fatalf("ValuePatterns = %v, want %v", got, want)
	}
	if got := flag.String(); got != `sk-[A-Za-z0-9]+,Bearer\s+\S+` {
		t.Fatalf("String() = %q, want repeated regexes", got)
	}
}

func TestRedactValuesFlagRejectsInvalidRegex(t *testing.T) {
	var flag redactValuesFlag
	if err := flag.Set(`[`); err == nil {
		t.Fatal("Set returned nil, want invalid regex error")
	}
}

func TestRedactPathsFlagParsesRepeatedJSONPaths(t *testing.T) {
	var flag redactPathsFlag
	if err := flag.Set("$.params.arguments.password"); err != nil {
		t.Fatal(err)
	}
	if err := flag.Set("$.result.token"); err != nil {
		t.Fatal(err)
	}

	if got, want := flag.String(), "$.params.arguments.password,$.result.token"; got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
	cfg := redactConfig(false, nil, nil, flag)
	if len(cfg.Paths) != 2 {
		t.Fatalf("len(Paths) = %d, want 2", len(cfg.Paths))
	}
}

func TestRedactPathsFlagRejectsInvalidJSONPath(t *testing.T) {
	var flag redactPathsFlag
	if err := flag.Set("$.["); err == nil {
		t.Fatal("Set returned nil, want invalid JSONPath error")
	}
}

func TestOTLPHeadersFlagParsesRepeatedValues(t *testing.T) {
	var flag otlpHeadersFlag
	for _, value := range []string{
		"Authorization=Bearer test-token",
		"X-Tenant=team-a",
		"X-Tenant=team-b",
	} {
		if err := flag.Set(value); err != nil {
			t.Fatal(err)
		}
	}
	header := http.Header(flag)
	if got := header.Get("Authorization"); got != "Bearer test-token" {
		t.Fatalf("Authorization = %q", got)
	}
	if got := header.Values("X-Tenant"); !slices.Equal(got, []string{"team-a", "team-b"}) {
		t.Fatalf("X-Tenant = %v", got)
	}
}

func TestOTLPHeadersFlagRejectsMalformedValues(t *testing.T) {
	for _, value := range []string{"Authorization", "=token", "Bad Header=value", "X-Test=one\ntwo"} {
		var flag otlpHeadersFlag
		if err := flag.Set(value); err == nil {
			t.Fatalf("Set(%q) returned nil", value)
		}
	}
}

// TestNoTraceRefusesAnOTLPEndpoint covers the combination that used to run and
// send nothing. no-trace turns every observer off, the OTLP sink with them, so
// whoever also passed an endpoint got silence and a collector to debug. Refused
// up front instead, and only when there is an endpoint, since no-trace alone is
// the pure passthrough it has always been.
func TestNoTraceRefusesAnOTLPEndpoint(t *testing.T) {
	_, err := parseTraceOptions("http://127.0.0.1:4318/v1/traces", nil, true)
	if err == nil {
		t.Fatal("no-trace with an OTLP endpoint was accepted and would send nothing")
	}
	if !strings.Contains(err.Error(), "no-trace") || !strings.Contains(err.Error(), ".mcpsnoop.toml") {
		t.Fatalf("the refusal should name no-trace and where it can come from, got %q", err)
	}
	if _, err := parseTraceOptions("", nil, true); err != nil {
		t.Fatalf("no-trace without an endpoint is a plain passthrough, got %v", err)
	}
}

func TestParseTraceOptionsValidatesEndpointAndHeaderDependency(t *testing.T) {
	for _, endpoint := range []string{"collector:4318/v1/traces", "ftp://collector/v1/traces", "http:///v1/traces"} {
		if _, err := parseTraceOptions(endpoint, nil, false); err == nil {
			t.Fatalf("parseTraceOptions(%q) returned nil error", endpoint)
		}
	}
	if _, err := parseTraceOptions("", otlpHeadersFlag{"Authorization": {"Bearer token"}}, false); err == nil {
		t.Fatal("header without endpoint returned nil error")
	}
	got, err := parseTraceOptions("https://collector.example/v1/traces", otlpHeadersFlag{"Authorization": {"Bearer token"}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if got.OTLPEndpoint != "https://collector.example/v1/traces" || got.OTLPHeaders.Get("Authorization") != "Bearer token" {
		t.Fatalf("trace options = %+v", got)
	}
}

func TestProxyCommandsExposeLiveOTLPFlags(t *testing.T) {
	root := newRootCmd()
	for _, name := range []string{"otlp-endpoint", "otlp-header"} {
		if root.Flags().Lookup(name) == nil {
			t.Fatalf("root command is missing --%s", name)
		}
	}
	httpCmd, _, err := root.Find([]string{"http"})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"otlp-endpoint", "otlp-header"} {
		if httpCmd.Flags().Lookup(name) == nil {
			t.Fatalf("http command is missing --%s", name)
		}
	}
}

func TestTraceSinkStreamsCompletedCallToOTLP(t *testing.T) {
	received := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer test-token" {
			t.Errorf("Authorization = %q", got)
		}
		var payload struct {
			ResourceSpans []struct {
				ScopeSpans []struct {
					Spans []json.RawMessage `json:"spans"`
				} `json:"scopeSpans"`
			} `json:"resourceSpans"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode payload: %v", err)
		} else if len(payload.ResourceSpans) != 1 || len(payload.ResourceSpans[0].ScopeSpans) != 1 || len(payload.ResourceSpans[0].ScopeSpans[0].Spans) != 1 {
			t.Errorf("unexpected OTLP payload: %+v", payload)
		}
		received <- struct{}{}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	traceFile := filepath.Join(t.TempDir(), "session.jsonl")
	sink, _ := traceSink("s1", traceFile, false, proxy.RedactConfig{}, traceOptions{
		OTLPEndpoint: server.URL,
		OTLPHeaders:  http.Header{"Authorization": {"Bearer test-token"}},
	})
	defer sink.Close()
	started := time.Unix(1_700_000_000, 0)
	sink.Emit(proxy.Envelope{
		SessionID: "s1", ServerLabel: "inventory", Seq: 1, TS: started,
		Direction: proxy.ClientToServer,
		Raw:       json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"lookup"}}`),
	})
	sink.Emit(proxy.Envelope{
		SessionID: "s1", ServerLabel: "inventory", Seq: 2, TS: started.Add(20 * time.Millisecond),
		Direction: proxy.ServerToClient,
		Raw:       json.RawMessage(`{"jsonrpc":"2.0","id":1,"result":{"content":[]}}`),
	})

	select {
	case <-received:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for live OTLP delivery")
	}
	// The file is written by the sink's own goroutine, so it is read once that
	// goroutine is done. Reading before Close read whatever had landed by then.
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(traceFile); err != nil {
		t.Fatal(err)
	} else if len(data) == 0 {
		t.Fatal("durable trace file is empty")
	}
}

func TestTraceSinkRedactsFileAndLiveSocket(t *testing.T) {
	stateDir := filepath.Join(os.TempDir(), fmt.Sprintf("mcpsnoop-test-%d", os.Getpid()))
	if err := os.RemoveAll(stateDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	t.Setenv("MCPSNOOP_HOME", stateDir)

	ln, err := net.Listen("unix", paths.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	live := make(chan proxy.Envelope, 1)
	acceptErr := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			acceptErr <- err
			return
		}
		defer conn.Close()

		var env proxy.Envelope
		if err := json.NewDecoder(conn).Decode(&env); err != nil {
			acceptErr <- err
			return
		}
		live <- env
	}()

	traceFile := filepath.Join(t.TempDir(), "session.jsonl")
	path, err := proxy.ParseRedactPath("$.params.token")
	if err != nil {
		t.Fatal(err)
	}
	sink, _ := traceSink("s1", traceFile, false, proxy.RedactConfig{Paths: []proxy.RedactPath{path}}, traceOptions{})
	closed := false
	t.Cleanup(func() {
		if !closed {
			_ = sink.Close()
		}
	})

	sink.Emit(proxy.Envelope{
		SessionID: "s1",
		Direction: proxy.ClientToServer,
		Raw:       json.RawMessage(`{"params":{"token":"secret","keep":"visible"}}`),
	})

	select {
	case got := <-live:
		assertRawTokenRedacted(t, got.Raw)
	case err := <-acceptErr:
		t.Fatal(err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for redacted live socket envelope")
	}

	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	closed = true

	data, err := os.ReadFile(traceFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "secret") {
		t.Fatalf("trace contains unredacted secret: %s", data)
	}
	var got proxy.Envelope
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("trace is invalid JSONL envelope: %v", err)
	}
	assertRawTokenRedacted(t, got.Raw)
}

func assertRawTokenRedacted(t *testing.T, raw json.RawMessage) {
	t.Helper()
	if strings.Contains(string(raw), "secret") {
		t.Fatalf("raw payload contains unredacted secret: %s", raw)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("raw payload is invalid JSON: %v", err)
	}
	params := payload["params"].(map[string]any)
	if params["token"] != "[REDACTED]" {
		t.Fatalf("token = %v, want redacted", params["token"])
	}
	if params["keep"] != "visible" {
		t.Fatalf("keep = %v, want visible", params["keep"])
	}
}

// TestExportWritesToANonRegularOutput. Dropping O_TRUNC from the open so the
// same-file check could run first turned an ignored flag into an explicit
// ftruncate, and ftruncate refuses a pipe with EINVAL. That broke every shape a
// shell builds a descriptor for, `-o /dev/stdout` inside a pipeline and
// `-o >(cmd)` most of all, which worked on the commit before.
func TestExportWritesToANonRegularOutput(t *testing.T) {
	input, original := writeUnredactedSession(t)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	read := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(r)
		read <- b
	}()

	path := fmt.Sprintf("/dev/fd/%d", w.Fd())
	code := execute([]string{"export", input, "--output", path})
	_ = w.Close()
	if code != 0 {
		t.Fatalf("export to %s exit = %d, want 0", path, code)
	}
	if got := <-read; !json.Valid(got) {
		t.Fatalf("export to a pipe wrote %d bytes and they are not the export:\n%s", len(got), got)
	}
	assertFileUnchanged(t, input, original)
}

// TestExportLeavesTheTargetAloneWhenItFails. The export is renamed into place
// once it succeeds, so a run that dies partway leaves the previous file whole
// rather than the stub an up-front truncate would have left.
func TestExportLeavesTheTargetAloneWhenItFails(t *testing.T) {
	output := filepath.Join(t.TempDir(), "previous.json")
	const previous = `{"kept":true}`
	if err := os.WriteFile(output, []byte(previous), 0o600); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(t.TempDir(), "broken.jsonl")
	if err := os.WriteFile(broken, []byte("{not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if code := execute([]string{"export", broken, "--output", output}); code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	got, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != previous {
		t.Fatalf("a failed export replaced the previous one: %q", got)
	}
	entries, err := os.ReadDir(filepath.Dir(output))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("a failed export left its temporary file behind: %v", entries)
	}
}

// TestExportFromAPipeDoesNotZeroTheSource. The same-file check cannot see which
// file is behind a pipe, so `cat log | mcpsnoop export - -o log` used to
// truncate the log while cat was still reading it, leaving nothing at all and
// blaming the input for being corrupt. Writing through a temporary file means
// the source is read in full first.
func TestExportFromAPipeDoesNotZeroTheSource(t *testing.T) {
	// Bigger than a pipe buffer on purpose. Below that the writer finishes before
	// the destination is touched and the bug hides, which is why a small fixture
	// makes this test pass against the very code it is meant to catch.
	input := filepath.Join(t.TempDir(), "big.jsonl")
	var source []byte
	for seq := 1; len(source) < 512*1024; seq++ {
		line, err := json.Marshal(proxy.Envelope{
			SessionID: "s1", ServerLabel: "server", Seq: uint64(seq),
			TS: time.Unix(1, 0), Direction: proxy.ClientToServer, Transport: proxy.TransportStdio,
			Raw: json.RawMessage(fmt.Sprintf(
				`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"lookup","arguments":{"pad":%q}}}`,
				seq, strings.Repeat("x", 512))),
		})
		if err != nil {
			t.Fatal(err)
		}
		source = append(append(source, line...), '\n')
	}
	if err := os.WriteFile(input, source, 0o600); err != nil {
		t.Fatal(err)
	}

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	// Streamed off disk rather than out of memory, because that is what `cat log |`
	// does and it is the whole mechanism. A writer holding its own copy never
	// notices the file being truncated underneath it, so it would pass against the
	// very code this test exists to catch.
	streaming, err := os.Open(input)
	if err != nil {
		t.Fatal(err)
	}
	defer streaming.Close()
	go func() {
		defer w.Close()
		_, _ = io.Copy(w, streaming)
	}()

	cmd := newExportCmd()
	cmd.SetIn(r)
	cmd.SetArgs([]string{"-", "--output", input})
	cmd.SilenceErrors = true
	if err := cmd.Execute(); err != nil {
		t.Fatalf("export = %v, want success", err)
	}
	got, err := os.ReadFile(input)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 {
		t.Fatal("the source was zeroed out from under the reader")
	}
	if !json.Valid(got) {
		t.Fatalf("the source holds neither its own contents nor a complete export:\n%s", got)
	}
}

// TestExportIntoANonWritableDirectory. The atomic write needs to create a
// temporary file beside the destination, which a directory that is not writable
// refuses even when the destination file itself is. A CI artifact directory with
// a pre-created placeholder is that shape, and it worked before the atomic write.
func TestExportIntoANonWritableDirectory(t *testing.T) {
	input, original := writeUnredactedSession(t)
	dir := filepath.Join(t.TempDir(), "ro")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "out.json")
	if err := os.WriteFile(output, []byte("placeholder"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(dir, 0o700) }()
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}

	if code := execute([]string{"export", input, "--output", output}); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	got, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(got) {
		t.Fatalf("the export did not reach the destination:\n%s", got)
	}
	assertFileUnchanged(t, input, original)
}

// TestTraceSinkReportsOnlyTheFileSinkDrops. The shim's "the trace is incomplete"
// line is the one signal that means a capture cannot be trusted, and it was
// totalling every child sink. The live socket fills its buffer whenever no hub is
// running, which is the ordinary case, and an OTLP endpoint that is down is a
// delivery problem rather than a hole in the trace, so the message fired
// routinely on captures whose file held every frame.
func TestTraceSinkReportsOnlyTheFileSinkDrops(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())

	t.Run("the file sink is reported apart from the fan-out", func(t *testing.T) {
		sink, file := traceSink("sess-1", "", false, proxy.RedactConfig{}, traceOptions{})
		defer sink.Close()
		if file == nil {
			t.Fatal("the durable file sink must be reported separately")
		}
		if any(file) == any(sink) {
			t.Fatal("reporting the fan-out is what made a live socket with no hub read as a hole in the trace")
		}
	})

	// With no file to write, nothing can be missing from it, so the shim has
	// nothing to say however much the other sinks drop.
	t.Run("no file sink means nothing to call incomplete", func(t *testing.T) {
		// A missing directory is made now, so the path runs through a regular file,
		// which no directory can be made under and no trace can be opened beneath.
		blocker := filepath.Join(t.TempDir(), "blocker")
		if err := os.WriteFile(blocker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		sink, file := traceSink("sess-2", filepath.Join(blocker, "t.jsonl"),
			false, proxy.RedactConfig{}, traceOptions{})
		defer sink.Close()
		if file != nil {
			t.Fatal("there is no durable trace here, so there is no drop count to report")
		}
	})

	t.Run("tracing off has no sinks at all", func(t *testing.T) {
		_, file := traceSink("sess-3", "", true, proxy.RedactConfig{}, traceOptions{})
		if file != nil {
			t.Fatal("--no-trace writes nothing, so nothing can be incomplete")
		}
	})
}

// TestOpenRejectsAMalformedReplayHeader catches a typo at the flag rather than
// dropping it at send time, where the resulting 401 told the operator to pass
// the credential they had already passed.
func TestOpenRejectsAMalformedReplayHeader(t *testing.T) {
	t.Setenv("MCPSNOOP_HOME", t.TempDir())
	for _, value := range []string{"Authorization Bearer sk", "  : value", ""} {
		cmd := newOpenCmd()
		cmd.SetArgs([]string{"--replay-target", "https://h/mcp", "--replay-header", value, "-"})
		var stdout, stderr bytes.Buffer
		cmd.SetOut(&stdout)
		cmd.SetErr(&stderr)
		cmd.SilenceErrors, cmd.SilenceUsage = true, true

		err := cmd.Execute()
		var code exitCode
		if err == nil || !errors.As(err, &code) || int(code) != 2 {
			t.Fatalf("--replay-header %q exited %v, want a usage error", value, err)
		}
		if !strings.Contains(stderr.String(), "is not a header") {
			t.Fatalf("--replay-header %q: stderr %q", value, stderr.String())
		}
	}
}
