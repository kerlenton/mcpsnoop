# Retries and deadlines

A timeout tells you when the client stopped waiting. Check the request sequence before retrying a call that can change data.

[All guides](../README.md) · [Signal index](../CI.md#what-each-signal-catches) · [Duplicate calls](#duplicate-calls) · [Client deadlines](#client-deadlines)

## Duplicate calls

If a client cancels a request and sends the same arguments again, the first call may already have changed data. A retry can add a second note even if the first call timed out. See [MCP issue #3394](https://github.com/modelcontextprotocol/modelcontextprotocol/issues/3394).

`duplicate` flags the repeated tool call when the client cancelled the earlier call, or when the first call was outstanding at retry time and never received a reply. The report distinguishes calls that received two answers.

The TypeScript 1.32.1, Python 2.3.0 and Go 1.8.0 SDK clients tested here cancel on timeout. On stdio, look for `notifications/cancelled` before the repeated call.

```
duplicate calls:
  frame 41, add_note was called again with the same arguments after the client cancelled the call on frame 39, and the server answered both, so it ran twice
```

In this recording the Go SDK 1.8.0 client in the
[client matrix](../../clientmatrix/README.md) gave up on `add_note` after 300ms and
sent it again. The Go SDK 1.8.0 server answered the cancelled call anyway, and
`count_notes` then reported two notes.

### When a repeat is excluded

These cases do not trigger the signal.

- The tool declares `readOnlyHint` or `idempotentHint`, which is what the hints are for.
- The earlier call was answered before the repeat went out.
- The earlier call was answered after all and never cancelled. That is what two
  identical calls sent in parallel on purpose look like, and a client that gave
  up without cancelling looks the same, so neither is reported.
- The earlier call was refused, or the repeat itself failed.
- The earlier call was waiting on the user or had become a task, since the server
  had said it had not done the work yet, or was doing it.
- The arguments went through mcpsnoop's own redaction, since two different
  secrets read the same once both are the placeholder.

An error answering a call the client had already cancelled does not count as a
failure, because it is usually the cancellation reported back. The Go SDK turns
a cancelled handler into an `isError` result, and that says nothing about
whether the work was done before the handler noticed.

On Streamable HTTP under 2026-07-28 closing the response stream is the
cancellation. It leaves no frame, so mcpsnoop records the client leaving the
exchange, the call reads as cancelled, and a repeat of it is judged the way a
repeat after `notifications/cancelled` is. In a capture written before 0.28.0
such a call reads as never answered. mcpsnoop numbers every HTTP exchange,
so a 401 or a 403 settles the call it refused. A repeat after authorizing again,
which the authorization spec tells a client to do, is not reported, and the
refused call reads as failed rather than as one still waiting for an answer. A
5xx from something in front of the server says nothing about whether the server
ran the call, so a repeat after one is reported.

Repeats are matched within one session. A stdio server that crashed and was
restarted is a new capture, and the spec says requests in flight are lost and
may be retried against the fresh process, so such a retry is not compared with
the call it repeats.

```bash
mcpsnoop check --fail-on duplicate session.jsonl
```

`duplicate` is opt-in, since the wire can only ever show that the work may have
happened twice and sometimes that it did. The fix is on the server. Make the
tool safe to repeat and declare `idempotentHint`, or have it recognise a repeat
by a key carried in the arguments. `mcpsnoop clients` counts the repeats each
client made, and `export` carries them under `summary.duplicates`.

## Client deadlines

`deadline` uses the session's `clientInfo` to look up the client's default timeouts.
It checks answered requests only. A cancellation tells you how long the client
waited, but the server might still be working.

For Claude Code, mcpsnoop checks two limits.

- **Startup (30 s).** This covers `initialize` or `server/discover`.
  [`MCP_TIMEOUT`](https://code.claude.com/docs/en/env-vars) defaults to 30,000 ms.
- **Other HTTP requests (60 s).** The [timer](https://code.claude.com/docs/en/mcp#time-limits-on-mcp-tool-calls)
  runs until the first response byte. Stdio has no per-request timer.

Checked on 9 December 2026. Each is a default the user can raise, so a finding
says what the client does out of the box. A tool call as a whole is not judged,
because Claude Code's default limit for one is about 28 hours.

```bash
mcpsnoop check --fail-on deadline session.jsonl
```

```
calls past a client's limit:
  frame 2, initialize (id 1) took 31s; Claude Code gives a server 30s to start by default
  frame 9, tools/call search (id 4) took 1m1s; Claude Code gives each request to an HTTP server 60s by default
```

On replay, this check tells you whether a new server build would exceed the
recorded client’s default timeout.

Clients without known limits get no verdict. To support another client,
add its defaults and a source to `clientLimits` in
[`check_deadline.go`](../../cmd/mcpsnoop/check_deadline.go) and document them here.
