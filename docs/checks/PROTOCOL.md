# Protocol and transport checks

Use the negotiated revision and transport to interpret a warning. A missing header can mean different things on different revisions.

[All guides](../README.md) · [Signal index](../CI.md#what-each-signal-catches) · [Routing headers](#routing-headers) · [HTTP requirements](#http-requirements) · [Extension negotiation](#extension-negotiation) · [Deprecated features](#deprecated-features) · [Handshake fallback](#handshake-fallback) · [Protocol revision](#protocol-revision) · [Request state](#request-state)

## Routing headers

On Streamable HTTP a gateway routes on `Mcp-Method` and `Mcp-Name`
while the server reads the body, so a header that disagrees with the body means
the two are looking at two different requests. The `mismatch` signal covers that,
a header riding a batch it cannot address, and a required header missing
entirely.

In 2026-07-28 a missing routing header is a validation failure, and a compliant
server rejects the request with `400` and `-32020`. mcpsnoop raises it only once
the session is known to speak that revision or later, since earlier revisions do
not define these headers at all and omitting them there is correct.

One header is older. From 2025-06-18 a client has to repeat the negotiated
revision in `MCP-Protocol-Version` on every POST after the initialize handshake,
notifications and its answers to the server included, and a POST without it is a
`mismatch` as well. A legacy request names no revision of its own, so mcpsnoop
goes by the handshake, and stays quiet when one capture holds handshakes that
settled on different revisions, since it cannot tell which client sent what.

A server's own `-32020` rejection counts as the same signal whenever mcpsnoop's
checks agree with it or could not be made, as for a tool that was never listed,
a header value the transport would not carry unencoded, a batch, or a frame
redaction rewrote. When they compared every header and found each one
consistent, the rejection is the server's mistake, such as expecting the
`Mcp-Param` header of a null argument that the spec tells the client to leave
out, and it is a `warn` on the response instead. So is a `-32020` that came with
any HTTP status but `400`.

A name or resource URI that will not fit in an HTTP field value travels Base64 in
a `=?base64?…?=` sentinel, which is decoded before the comparison, so a client
that encodes correctly is never flagged.

On HTTP `tools/call` requests mcpsnoop also shows each `Mcp-Param-{Name}` header
and, when the matching advertised tool definition is known, compares it with the
annotated argument path. Nested properties, the Base64 sentinel, booleans and
numeric-equivalent safe integers are handled without string-comparison false
positives. Unknown parameter headers and sessions without a matching tool
definition stay observational. Key- and value-based redaction applies to captured
parameter-header values before they reach a sink, and a value mcpsnoop scrubbed
itself is never reported as a disagreement.

## HTTP requirements

mcpsnoop checks two transport headers on Streamable HTTP exchanges.

| Rule | Reported as |
|---|---|
| the client MUST send an `Accept` listing both `application/json` and `text/event-stream` | `warn` on the request |
| a server answering a JSON-RPC request MUST return `Content-Type: application/json` or `text/event-stream` | `warn` on the response |

Both rules apply to 2025-11-25 and 2026-07-28. `Origin` is recorded too, since
servers MUST validate it and MUST answer `403` when it is invalid, but
mcpsnoop cannot know your allowed origins so it shows the value rather than
judging it. The same clause lets that `403` carry a JSON-RPC error with no `id`,
since the server refuses before it reads the request, so such an error settles
the request it refused and is not reported. An error with no `id` anywhere else
still settles the one request its exchange carried, and is reported for leaving
out an id that was there to be read.

Wildcards count. A client sending `*/*` has offered both types and is never
reported, and a `charset` parameter on a `Content-Type` is ignored. A log
captured before mcpsnoop recorded these headers stays silent rather than
reporting every frame in it for a header nobody wrote down, and stdio never has
them at all.

`Authorization` is deliberately not captured. Turning a challenge into token
facts is its own problem and putting a bearer token on disk is not the answer to
it. `Mcp-Session-Id` and `Last-Event-ID` are not captured either. The
2026-07-28 revision removed both and tells a server to ignore them, so there is
no rule left to check.

## Extension negotiation

SEP-2133 moved optional features out of the core protocol and into extensions,
advertised in the `extensions` map of each side's capabilities. Tasks is one of
them, so on 2026-07-28 a `tasks/get`, a `notifications/tasks` or a `tools/call`
answered with a task handle only means anything when the other side said it
speaks Tasks.

When it did not, the spec is explicit. The supporting party MUST either fall
back to core behaviour or reject the request. Doing it anyway is why a feature
appears to be wired up and then quietly does nothing, and what a reader gets
instead is a `-32601` or a `-32021` several frames later, or a task that never
progresses. mcpsnoop warns on the frame that reached for the extension and names
which side never advertised it.

```
tool "slow" answered with a task handle uses the io.modelcontextprotocol/tasks
extension, which the client never advertised
```

It is a `warn`, so a default `check` run fails on it. It stays quiet whenever the
capture cannot show what was negotiated, which is a capture that starts after the
handshake or one whose capabilities your own redaction scrubbed, and on revisions
before 2026-07-28, where `tasks/*` are core protocol and using them is correct.

## Deprecated features

The 2026-07-28 revision deprecates Roots, Sampling, and Logging. They keep working
for at least a year, so mcpsnoop marks them rather than treating them as errors.
The stream, the capability inspector, and the export all flag them, and each marker
names the replacement.

Two of the three are now reachable only through a multi round-trip request, where
the method name sits inside the server's `inputRequests` map rather than on the
frame itself. Those are flagged too, so a server that moved to the new pattern
does not silently stop reporting.

```bash
mcpsnoop check --fail-on deprecated session.jsonl
```

Like `drift`, `deprecated` is opt-in. A default run reports the count and stays
green, so a session using a still-legal deprecated feature never turns CI red on
its own.

## Handshake fallback

On stdio the specification tells a client that speaks both eras to send
`server/discover` first and to fall back to `initialize` when the server refuses
it. The probe carries 2026-07-28, and an initialize the server accepts settles the
connection on an older revision. mcpsnoop judges what follows by that revision: a
server-initiated `roots/list` is then legal and draws the `deprecated` note alone,
whereas on a connection that stayed on 2026-07-28 it would be a warning, since
that revision replaced server-initiated requests with multi round-trip requests. A
refused probe with no handshake after it changes nothing, because nothing has
settled the connection on an older revision.

## Protocol revision

The 2026-07-28 revision made the protocol stateless and made `server/discover`
mandatory. It also tells a client that speaks both eras to send that request
first on stdio and to fall back to `initialize` when the server refuses it. So the
answer to one request says which protocol a server has reached, where the
negotiated revision of a handshake says nothing: a server on both eras answers
the handshake with the older one by design.

`revision` reads every `server/discover` in a capture and reports the three
answers that fall short.

```
servers on no revision as new as 2026-07-28:
  frame 3, server/discover answered Method not found, so the server predates 2026-07-28, which made the method mandatory
  frame 3, server/discover was refused with code -32602 (Invalid request parameters)
  frame 3, server/discover lists 2025-11-25 as its newest revision, and not 2026-07-28
```

```bash
mcpsnoop check --fail-on revision session.jsonl
```

A server behind the current revision still works, since every client keeps the
older handshake. What it costs is the stateless model, the per-request metadata,
and for a client that probes first a refused request at the start of every
session. A capture that never sent `server/discover` gets no verdict, and a
request still waiting for its answer is the `pending` signal's to report.

## Request state

In a multi round-trip exchange the client must echo the opaque `requestState` unchanged. mcpsnoop compares the issued and returned values and marks violations on the retry.

| Reported | Means |
|---|---|
| `MRTR retry changed requestState` | the client sent back something other than what the server issued |
| `MRTR retry is missing requestState` | the server issued one and the retry omitted it |
| `MRTR retry invented requestState` | the retry carried one the server never issued |

These findings trigger `warn`, so the default check fails. The warning omits the state value. Handle the underlying capture as sensitive.

### How retries are matched

When several requests could match, mcpsnoop first looks for operations whose `requestState` presence agrees with the retry. It checks for violations if none agree. A client may abandon an exchange entirely, for example after a user declines a request.

- If the original reply contained `requestState` but no `inputRequests`, a changed state can leave no matching keys. The retry may appear as a separate call.
- mcpsnoop keeps up to 64 open exchanges for linking. It retires the oldest when the limit is exceeded. Retired operations still count as pending and later retries appear as separate calls.
- Check `N unlinked` in the stream footer or `session.retired_exchanges` in the export before comparing operation counts.
