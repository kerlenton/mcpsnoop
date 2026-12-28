# Checking sessions in CI

Use `replay --exit-code` to catch regressions against a known-good session. Use `check` to catch failures in a single run, including a call that failed in both versions. The [GitHub Action](../README.md#the-github-action) runs both when you supply `replay`.

[All guides](README.md) · [Replay](#replay-a-recording-against-every-build) · [Check a capture](#check-a-capture) · [Docker](#docker-and-gitlab-ci) · [Exit codes](#exit-codes) · [Signals](#what-each-signal-catches) · [Reports](checks/REPORTS.md)

## Replay a recording against every build

[Record a passing session](../README.md#record-a-session) with synthetic data. Review the JSONL and save it as `tests/mcp/session.jsonl`. Build your server before the replay step.

> **Replay can repeat writes.** Use an isolated test environment. `--read-only` relies on the recording's tool hints. Use `--skip-tool` to exclude specific tools. Neither option makes an untrusted server safe.

### GitHub Actions

```yaml
steps:
  # after the steps that check out and build the server
  - uses: kerlenton/mcpsnoop@v0.32.0
    with:
      upload-sarif: false
      replay: tests/mcp/session.jsonl
      server: node dist/index.js
```

These examples disable SARIF uploads. To publish findings to code scanning, [configure the action permissions](../README.md#the-github-action).

### Other CI systems

With `mcpsnoop` on PATH, run the same two checks from your repository root. A shell with `set -e` would normally stop at the first regression. This example runs the check after a regression and fails the job if either command fails.

```bash
set -e
output_dir="$(mktemp -d)"
out="$output_dir/replayed.jsonl"
regression=0
mcpsnoop replay tests/mcp/session.jsonl --out "$out" --exit-code -- node dist/index.js || regression=$?
mcpsnoop check "$out"
exit "$regression"
```

[How replay handles state, timing and skipped calls](checks/REPLAY.md) · [Build a regression fixture](DEBUGGING.md#7-make-it-a-test)

### Over HTTP

Set `target` to a test endpoint. Include `server` to start it in this step or omit it for a running service. The default startup timeout is 30 seconds.

```yaml
steps:
  - uses: kerlenton/mcpsnoop@v0.32.0
    with:
      upload-sarif: false
      replay: tests/mcp/session.jsonl
      target: http://localhost:3000/mcp
      server: node dist/http.js
      replay-args: '--header "Authorization: Bearer ${{ secrets.MCP_TOKEN }}"'
```

```bash
mcpsnoop replay tests/mcp/session.jsonl --target http://localhost:3000/mcp \
  --out replayed.jsonl --exit-code -- node dist/http.js
```

[HTTP sessions, headers and cancellation](checks/REPLAY.md#http-requests) · [Replay a single call](sessions/CONNECTIONS.md#replay-a-call-captured-over-http)

## Check a capture

```bash
mcpsnoop check artifacts/session.jsonl
mcpsnoop check --fail-on error,invalid,warn,pending artifacts/session.jsonl
mcpsnoop check --expect-tool search --forbid-tool delete --max-duration 2s artifacts/
```

Pass a session ID, a JSONL file, a directory or several paths. Use `-` for stdin. Omitting the input selects the newest saved session. Each session is checked separately. A failure in any session fails the run. Empty files in a directory are skipped.

**`--fail-on` replaces the defaults.** Keep `error,invalid,warn` in the list if you want those signals to keep failing the job. Assertions apply independently.

### Docker and GitLab CI

Check a recording from the repository root without installing mcpsnoop.
The container reads a single file mounted read-only.

```bash
docker run --rm \
  --mount "type=bind,src=$PWD/tests/mcp/session.jsonl,dst=/session.jsonl,readonly" \
  kerlenton/mcpsnoop:0.32.0 check /session.jsonl
```

The same Linux image is available for amd64 and arm64 from
[Docker Hub](https://hub.docker.com/r/kerlenton/mcpsnoop) and
[GHCR](https://github.com/kerlenton/mcpsnoop/pkgs/container/mcpsnoop).
The default entrypoint is `mcpsnoop`. Clear it so GitLab Runner can start its shell.

```yaml
check-mcp:
  image:
    name: ghcr.io/kerlenton/mcpsnoop:0.32.0
    entrypoint: [""]
  script:
    - mcpsnoop check tests/mcp/session.jsonl
```

The image runs as UID 65534. The recording must be readable by that user.
`check` reads the file offline. For `replay`, use a reachable test server over
[HTTP](#over-http) or supply a server binary and its runtime in a derived image.
The image includes a shell and CA certificates. It does not include Node.js or Python.

## Exit codes

| `mcpsnoop check` | Meaning | Pipeline action |
| --- | --- | --- |
| `0` | All selected checks passed. | Keep the report if useful. |
| `1` | A selected signal or assertion failed. | Publish findings and fail the job. |
| `2` | No verdict. Check the path, input and flags. | Fail the job and skip the empty report. |

In replay mode the action's `exit-code` output covers only `check`. Read `outcome` for the combined result. A changed tool can fail replay while the new session passes `check`.

## What each signal catches

Every run counts all signals. Start with the defaults, then add checks for the behavior you need.

### Default signals

| Signal | What triggers it |
| --- | --- |
| `error` | A JSON-RPC error, failed task, `isError` result or HTTP error. [Error types](sessions/INSPECTION.md#tool-and-protocol-errors) |
| `invalid` | Invalid JSON-RPC on the protocol channel or a stdio switch to HTTP/2. [Connection switches](sessions/INSPECTION.md#connection-switches) |
| `warn` | A frame violates a protocol expectation. <a id="check-the-transport-headers-the-spec-makes-mandatory"></a><a id="catch-a-feature-neither-side-negotiated"></a><a id="a-session-that-fell-back-to-the-handshake"></a><a id="catch-a-tool-list-no-client-can-read"></a><a id="catch-a-result-that-breaks-its-own-outputschema"></a><a id="detect-a-client-that-mangles-server-state"></a>[Protocol rules](checks/PROTOCOL.md) · [Tool contracts](checks/TOOLS.md) |

### Optional signals

| Signal | What triggers it |
| --- | --- |
| `pending` | The capture ended before a request got a response. [Inspect the last frames](USING.md#filtering-the-stream) |
| `late-result` | A reply arrived after cancellation. [Filter by status](USING.md#filtering-the-stream) |
| `duplicate` | A client repeated a call before it knew the outcome. <a id="catch-a-call-that-may-have-run-twice"></a>[Duplicate calls](checks/CALLS.md#duplicate-calls) |
| `deadline` | An answered request exceeded a known client default. <a id="catch-a-call-the-client-stopped-waiting-for"></a>[Client deadlines](checks/CALLS.md#client-deadlines) |
| `mismatch` | A routing header conflicts with the body, accompanies a batch or is missing when required. <a id="catch-a-routing-header-that-disagrees-with-the-body"></a>[Routing headers](checks/PROTOCOL.md#routing-headers) |
| `deprecated` | The session used a deprecated feature. <a id="flag-deprecated-protocol-features"></a>[Deprecated features](checks/PROTOCOL.md#deprecated-features) |
| `revision` | The discovery response did not advertise 2026-07-28, or discovery failed. <a id="catch-a-server-behind-the-current-revision"></a>[Protocol revision](checks/PROTOCOL.md#protocol-revision) |
| `incomplete` | Dropped frames make the observed counts lower bounds. [Capture format](CAPTURE_FORMAT.md#the-envelope) |
| `drift` | The tool list or a definition changed against the baseline. <a id="detect-tool-definition-drift"></a>[Definition changes](checks/BASELINES.md#definition-changes) |
| `loosened` | A tool now claims less risk than it did when approved. <a id="catch-annotations-that-loosened-after-approval"></a>[Weaker annotations](checks/BASELINES.md#weaker-annotations) |
| `schema` | A schema uses a dialect or keyword that some clients reject. <a id="flag-schema-constructs-clients-handle-badly"></a>[Schema portability](checks/TOOLS.md#schema-portability) |
| `annotations` | A tool omits behavior hints or makes contradictory claims. <a id="lint-tool-annotations"></a>[Annotations](checks/TOOLS.md#annotations) |
| `instruction` | A tool description appears to direct the model. <a id="flag-a-description-that-instructs-the-model"></a>[Descriptions](checks/TOOLS.md#descriptions) |
| `injection` | Results, logs or stderr include model-directed text or invisible characters. <a id="catch-text-addressed-to-the-model"></a>[Results and logs](checks/TOOLS.md#results-and-logs) |

Persist a [reviewed baseline](checks/BASELINES.md#persist-the-baseline-in-ci) for `drift` and `loosened`. An initial run has nothing to compare against.

## Assertions and reports

| Task | Guide |
| --- | --- |
| <a id="assert-what-must-and-must-not-happen"></a>Require or forbid a call | [Tool assertions](checks/BUDGETS.md#required-and-forbidden-tools) |
| <a id="tell-the-servers-latency-from-the-users"></a>Separate server time from user wait | [Latency and round trips](checks/BUDGETS.md#latency-and-round-trips) |
| <a id="keep-the-tool-list-inside-a-context-budget"></a>Limit definitions, descriptions or tool counts | [Tool list budgets](checks/BUDGETS.md#tool-list-budgets) |
| <a id="report-it-where-ci-already-looks"></a>Choose a report format | [Text, JUnit, SARIF and JSON](checks/REPORTS.md) |
| <a id="or-wire-it-up-yourself"></a>Upload results before failing a job | [Manual SARIF upload](checks/REPORTS.md#manual-sarif-upload) |

## Record an agent run in CI

If Claude Code already runs in your job, wrap the server in `claude_args`. This example requires agent credentials and uses your account. The replay workflow above can run without a model.

```yaml
steps:
  # after the steps that check out and build the server
  - uses: anthropics/claude-code-action@v1
    with:
      anthropic_api_key: ${{ secrets.ANTHROPIC_API_KEY }}
      prompt: Create a note that says hello, read it back, then list every note.
      claude_args: |
        --mcp-config '{"mcpServers":{"notes":{"command":"npx","args":["-y","mcpsnoop@0.32.0","--trace-file","${{ runner.temp }}/mcp/notes.jsonl","--","node","${{ github.workspace }}/dist/index.js"]}}}'
        --allowedTools mcp__notes__create_note,mcp__notes__get_note,mcp__notes__list_notes
  - uses: kerlenton/mcpsnoop@v0.32.0
    if: ${{ !cancelled() }}
    with:
      upload-sarif: false
      session: ${{ runner.temp }}/mcp
      args: --expect-tool create_note --expect-tool get_note
```

Set a different `--trace-file` for each server. The wrapper creates the parent directory and appends to existing files. Give the check step the whole directory. For HTTP, use `mcpsnoop http --trace-file`.

`!cancelled()` lets the check run even after an agent failure. The two `--expect-tool` assertions catch runs where the model skipped a required call.

### A verdict from the same run

A script that drives a stdio server can use `mcpsnoop --check -- node dist/index.js`. Pipe the client's JSON-RPC messages to stdin. The check runs on this session alone when the server exits successfully.

If the server exits nonzero, mcpsnoop skips the check and returns the server's code. Inspect stderr to distinguish a server failure from a finding. Stdout carries protocol frames. Add `--format json --report report.json` for a separate machine-readable verdict.

## Comparing sessions

```bash
mcpsnoop diff --exit-code old.jsonl new.jsonl
```

Compare two recordings by ID or path without starting a server. `diff` pairs calls by tool and arguments, even if their order changes. Replay pairs calls by request ID so it can account for values the server assigned during the new run.

[Regression criteria and timing thresholds](checks/REPLAY.md#regression-criteria)
