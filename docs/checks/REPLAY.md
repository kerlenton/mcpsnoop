# How replay compares builds

A replay sends the recorded client messages to a new server and saves its replies. It can exercise real side effects. Use a trusted test server with disposable data.

[All guides](../README.md) · [CI setup](../CI.md#replay-a-recording-against-every-build) · [Regression criteria](#regression-criteria) · [HTTP](#http-requests)

## Run a comparison

```bash
mcpsnoop replay tests/mcp/session.jsonl --out replayed.jsonl --exit-code -- node dist/index.js
```

Use a fresh output path. The report lists skipped calls, missing replies and new server requests that the recording could not answer. [Check the output](../CI.md#check-a-capture) to catch failures that already existed in the original.

## Regression criteria

`replay --exit-code` and `diff --exit-code` flag these changes.

| Change | Example |
| --- | --- |
| Removed tool | A client still calls a name the new server no longer lists. |
| Changed tool contract | The description, title, input or output schema, or annotations changed. |
| Worse call outcome | A previously successful call fails or goes unanswered. |
| Slower response | The duration changes by at least 100 ms and a factor of two by default. |

Added tools, fixes, speedups and icon-only changes do not fail the comparison. Use `mcpsnoop diff --duration-threshold 250ms --duration-ratio 3 old.jsonl new.jsonl` to adjust the thresholds for a saved comparison.

## What gets sent

- **Order.** Replay preserves concurrent requests and dependencies between replies. It skips model thinking time.
- **Server-generated values.** Replay compares old and new answers to learn cursors, `requestState`, task IDs and record IDs in structured content or text. It substitutes new values in later requests. Names, titles, descriptions, schemas and metadata stay fixed, so a renamed tool remains visible.
- **Server requests.** Replay answers sampling and elicitation requests with the recorded client replies under the current request IDs. It answers pings as they arrive.
- **Cancellation.** Replay waits the recorded delay and cancels only if the server has not answered. A client disconnect translates to `notifications/cancelled` when replaying over stdio.

## Limits and exclusions

| Option | Effect |
| --- | --- |
| `--wait` | Wait up to 10 seconds for an individual reply by default. |
| `--timeout` | Stop the entire replay after five minutes by default. The report identifies a timeout. |
| `--read-only` | Send only tool calls marked `readOnlyHint` in the recording's tool list. |
| `--skip-tool` | Exclude a named tool. Repeat the flag to exclude more tools. |
| `--allow-redacted` | Allow replay of a redacted recording. Placeholders may reach the server. |

Skipping a call also skips dependent retries, cancellations and tasks. Prefer a new recording with synthetic data over one containing redaction placeholders.

## HTTP requests

A recording can cross transports in either direction. Use `--target` to select Streamable HTTP. A command after `--` starts the service. Omit it if the endpoint is running. Each outgoing client frame uses its own POST.

- **Sessions.** The session id a 2025 server assigns goes on every later
  request, a GET stream is opened when the recording had one, and the session
  ends with a DELETE.
- **The server's requests.** Those on an event stream are answered with POSTs
  of their own, and its pings as they come.
- **Headers.** A 2026 request carries `MCP-Protocol-Version`, `Mcp-Method` and
  `Mcp-Name` read from the body actually sent, and the `Mcp-Param` headers its
  tool's listing declares, read the way a client reads them. A tool that gained
  or renamed an annotation since the recording gets the header it now requires.
- **Cancellations.** A 2026 request is cancelled by closing the stream its
  answer comes on, which is the only cancellation that revision has over HTTP,
  and the capture records the client leaving the exchange.
- **Credentials.** Use `--header` to supply authorization. The proxy omits the `Authorization` header from the recording. Payloads and other metadata can still contain sensitive data.

[Replay a single HTTP call in the terminal](../sessions/CONNECTIONS.md#replay-a-call-captured-over-http)
