# mcpsnoop documentation

Record one session with your MCP client. Use the same recording to debug a failure, compare server builds or check a release in CI.

[Install](../README.md#install) · [Run the demo](../README.md#try-it-now) · [Command reference](USING.md#commands) · [Exit codes](CI.md#exit-codes)

## Start here

| What are you trying to do? | Start with |
| --- | --- |
| See a real tool call without writing a server | [Connect a test server](TRY_IT.md) |
| Test the next build of your own server | [Record a session](../README.md#record-a-session) → [Replay in CI](CI.md#replay-a-recording-against-every-build) |
| Reproduce a bug someone reported | [Find the recording](POST_MORTEM.md) → [Turn a failed call into a test](DEBUGGING.md) |
| Share a trace with a teammate | [Redact and review a copy](REDACTION.md#scrub-a-capture-you-already-have) |

## Work with a session

| Task | Guide |
| --- | --- |
| Navigate, filter and export frames | [Terminal and CLI](USING.md) |
| Set up a reverse proxy, replay one HTTP call or connect over SSH | [HTTP and SSH](sessions/CONNECTIONS.md) |
| Explain a failure, inspect user prompts or measure context size | [Session inspection](sessions/INSPECTION.md) |
| Find intermittent failures and see which clients or servers were involved | [Session history](sessions/HISTORY.md) |
| Configure a skill or plugin | [Agent integrations](AGENTS.md) |

## Test a release

| Task | Guide |
| --- | --- |
| Pick a command or configure a job | [CI guide](CI.md) · [GitHub Action](../README.md#the-github-action) |
| Understand regression criteria, timing and skipped calls | [Replay behavior](checks/REPLAY.md) |
| Investigate a finding | [Signal index](CI.md#what-each-signal-catches) · [Protocol](checks/PROTOCOL.md) · [Tools](checks/TOOLS.md) · [Baselines](checks/BASELINES.md) · [Retries](checks/CALLS.md) |
| Require specific tools or set latency and size limits | [Assertions and budgets](checks/BUDGETS.md) |
| Publish findings or parse results | [JUnit, SARIF and JSON](checks/REPORTS.md) · [JSON schema](check-report.schema.json) |
| Send spans or scrape live metrics | [OpenTelemetry and Prometheus](OPENTELEMETRY.md) |

## Reference and research

- [How recording works](HOW_IT_WORKS.md) explains the proxy, live view and retention limits.
- [Capture format](CAPTURE_FORMAT.md) documents the [JSONL schema](capture.schema.json) for readers and exporters.
- [Client matrix](../clientmatrix/README.md) compares clients against the same reference server.
- [32-server study](servers-2026-12.md) examines what servers advertised in December 2026.

[Project overview](../README.md) · [Contributing](../CONTRIBUTING.md) · [Releases](../RELEASING.md) · [Security](../SECURITY.md)
