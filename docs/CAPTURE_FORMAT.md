# The capture format

A JSONL capture stores one envelope per line. Each envelope represents an observed message, transport event, stderr line or session description. Use the [JSON Schema](capture.schema.json) to validate a single envelope.

[All guides](README.md) · [Reader rules](#reading-a-capture) · [Fields](#the-envelope) · [stdio](#on-stdio) · [HTTP](#on-http) · [Examples](#examples)

## What stays stable

- Fields keep their meanings. Ignore new fields you do not recognize.
- For older captures, check when the field was introduced before interpreting a missing value.
- Skip envelopes with unknown `direction` or `transport` values.
- There is no file version number. Detect features by field presence.

## Where captures come from

Both the stdio wrapper and the HTTP proxy normally write one file per session. [Find a saved recording](POST_MORTEM.md#where-session-logs-live) or use `--trace-file` for a custom path. Reusing a path appends sessions. `check` reads all of them and `export` selects the first.

Treat the session ID (`<label>-<pid>-<random hex>`) as opaque.

## Reading a capture

Each line is one compact JSON object, UTF-8 with one exception. mcpsnoop writes
a frame the way it arrived, so a peer that sent invalid UTF-8 inside a JSON
string leaves those bytes in the line. A reader that insists on valid UTF-8
loses that frame, so decide what to do with one before you meet it.

Within a session, `seq` starts at 1 and rises by one for each envelope in the
order mcpsnoop read the frames, and a session's lines are written in that order.
A frame takes its place before mcpsnoop passes it on, so whatever either peer
sent in answer to a frame comes after it. A stdio capture written before 0.28.0
numbered a frame once it had been passed on, and a client quick enough could
have its answer come first. A jump in `seq` means envelopes never reached the
file, because the writer's queue was full or because the shim was stopped while
a frame it had read was still going out to a client that would not take it. The
shim says how many on stderr as it exits, and counts the last one only there,
since no envelope follows it to show the gap. mcpsnoop counts every jump as
missing frames, which `check --fail-on incomplete` gates on, so count them too
rather than assuming a capture is whole.

`ts` is when mcpsnoop read the frame, in RFC 3339 with the machine's UTC offset
and up to nanosecond precision. It is not when the client or the server sent
the frame, and two envelopes can carry the same `ts`.

## The envelope

<a id="required-fields"></a>

The first six fields, from `session_id` through `transport`, appear in every
envelope. Fields from `raw` onward are optional. Optional booleans appear only
when true.

The table follows the order on disk. Each description includes the field type
and the first mcpsnoop version that wrote it.

| Field | Meaning |
| --- | --- |
| `session_id` | string · since 0.1.0<br>The session the envelope belongs to |
| `server_label` | string · since 0.1.0<br>The `--label` given to mcpsnoop, or else a name taken from the server command on stdio and the target's host on HTTP |
| `seq` | integer · since 0.1.0<br>The envelope's position in its session, from 1 |
| `ts` | string · since 0.1.0<br>When mcpsnoop read it |
| `direction` | string · since 0.1.0<br>`c2s`, `s2c`, `stderr` or `meta`, described below |
| `transport` | string · since 0.1.0<br>`stdio` or `http` |
| `raw` | <a id="optional-fields"></a>any JSON · since 0.1.0<br>The frame, when it arrived as valid JSON |
| `text` | string · since 0.1.0<br>A stderr line, a protocol line that was not valid JSON, or the kept part of a frame cut at 16 MiB |
| `mcp_method` | string · since 0.11.0<br>The `Mcp-Method` header of an HTTP request |
| `mcp_name` | string · since 0.11.0<br>The `Mcp-Name` header of an HTTP request |
| `mcp_protocol_version` | string · since 0.11.0<br>The `MCP-Protocol-Version` header of an HTTP request |
| `mcp_param_headers` | array · since 0.17.0<br>The `Mcp-Param-*` headers of an HTTP request, described below |
| `batch` | boolean · since 0.11.0<br>The frame was one element of a JSON-RPC batch on HTTP |
| `conn_id` | string · since 0.18.0<br>The client end of the TCP connection an HTTP frame travelled on, as `host:port` |
| `exchange` | integer · since 0.26.0<br>Numbers the HTTP request a frame belongs to, from 1. The request's frame and every frame of its response share it |
| `undelivered` | boolean · since 0.26.0<br>On mcpsnoop's own 502, the target refused the connection, so the request never reached it |
| `abandoned` | boolean · since 0.28.0<br>On a `c2s` envelope with no message, the client left the exchange before the answer to its request came back |
| `truncated` | boolean · since 0.12.0<br>This copy of the frame was cut at 16 MiB. The whole frame still reached the other side |
| `redacted` | boolean · since 0.17.0<br>mcpsnoop's own redaction rewrote this envelope |
| `status` | integer · since 0.15.0<br>The HTTP status of the response a server frame arrived on |
| `auth_challenge` | string · since 0.15.0<br>That response's `WWW-Authenticate`, every challenge joined with `, ` |
| `transport_headers` | object · since 0.19.0<br>The HTTP headers the transport specification makes rules about, described below |
| `trace_context` | object · since 0.28.0<br>The W3C trace context headers of an HTTP request, described below |
| `http2_switch` | boolean · since 0.31.0<br>The client sent the HTTP/2 preface on stdio (revision 2027-03-30). This `c2s` envelope has no message. `text` holds the preface. Protocol recording stops here for both peers. |

### MCP parameter headers

Each entry of `mcp_param_headers` is an object.

| Field | Meaning |
| --- | --- |
| `name` | string · since 0.17.0<br>Header name in Go’s canonical spelling, such as `Mcp-Param-Region`. Compare names case-insensitively. |
| `value` | string · since 0.17.0<br>The header's value |
| `redacted` | boolean · since 0.18.0<br>mcpsnoop's own redaction replaced the value |

### Transport headers

`transport_headers` is an object. A request carries what the client sent,
and a server frame carries the response's `content_type`. An empty object is a
response that had no `Content-Type`.

| Field | Meaning |
| --- | --- |
| `accept` | string · since 0.19.0<br>The request's `Accept` |
| `content_type` | string · since 0.19.0<br>The frame's own `Content-Type`, the request's on a client frame and the response's on a server frame |
| `origin` | string · since 0.19.0<br>The request's `Origin` |

### Trace context

`trace_context` is the trace context an HTTP request carried in its headers,
which is where OpenTelemetry's HTTP instrumentation puts it. It rides every
element of a batch, and it is absent from a request that sent neither header.
`baggage` is left out on purpose, since it is data a client forwards about its
own work, often its user, and a span needs none of it.

| Field | Meaning |
| --- | --- |
| `traceparent` | string · since 0.28.0<br>The request's `traceparent`, as sent and not validated |
| `tracestate` | string · since 0.28.0<br>The request's `tracestate`, several lines joined with commas |

## Directions

`c2s` is a frame from the client to the server, and `s2c` one from the server to
the client. On HTTP an `s2c` envelope can also stand for a response that carried
no message at all, which [On HTTP](#on-http) describes.

`stderr` is one line the server wrote to its stderr, in `text`. It only exists on
stdio, and an empty line has no `text`.

`meta` is the session's own description and always the first envelope, with
`seq` 1. On stdio it is written when the server starts. On HTTP it is written
together with the first frame, so a proxy nobody called leaves an empty file. Its
`raw` is an object.

| Field | Meaning |
| --- | --- |
| `command` | array of strings, or null · since 0.1.0<br>The server command on stdio, and `null` on HTTP |
| `cwd` | string · since 0.1.0<br>The directory the server ran in, on stdio |
| `target` | string · since 0.20.0<br>HTTP endpoint with userinfo, query values and fragment removed. Use it to identify the server, never to connect. |

## raw and text

A frame that arrived as valid JSON is in `raw` as a JSON value, not as a string.
mcpsnoop removes its insignificant whitespace and otherwise writes it as it
arrived. Member order, repeated member names, the spelling of numbers and string
escapes are all kept, and `<`, `>` and `&` are not escaped. U+2028 and U+2029
inside strings may be written as `\u2028` and `\u2029`, which decodes to the
same string. `raw` holds whatever JSON value arrived, which is usually an
object and on stdio can be a batch array.

A line on the protocol channel that is not valid JSON goes to `text` with the
same direction. That is how a server logging to stdout shows up, and `check`
reports it as `invalid`.

A frame over 16 MiB reaches the other side whole, but mcpsnoop keeps only its
first 16 MiB. A cut frame is not valid JSON, so the kept part goes to `text`, and
`truncated` says why.

## On stdio

Each line on the server's stdin and stdout is one envelope, and so is each line
on its stderr. A JSON-RPC batch is one line and so one envelope, whose `raw` is
the array.

A client that speaks the 2027-03-30 revision can turn the connection into HTTP/2.
It sends the 24-byte connection preface of RFC 9113 where a JSON-RPC line was
due. mcpsnoop records that as one `c2s` envelope with `http2_switch` set and the
preface in `text`, and nothing from either side after it. The frames still reach
both sides. `check` reports the envelope as `invalid`, so that a gate does not
pass a session of which it has only the start.

## On HTTP

Only the body of a POST is recorded on the client side. A GET that opens a
stream and a DELETE that ends a session leave no `c2s` envelope, though what the
server sends back on them is recorded under that exchange.

A JSON response gives one `s2c` envelope per message, and a `text/event-stream`
response gives one per event, taken from its `data` lines.

A batch in either direction gives one envelope per element, each with `batch`
set. `mcp_method`, `mcp_name` and `mcp_param_headers` describe a single
operation, so they ride the first element only, while `mcp_protocol_version`,
`conn_id`, `exchange`, `status` and `auth_challenge` ride every element. Batch
elements carry no `transport_headers`.

A response with no message gives one `s2c` envelope with its `status` and
neither `raw` nor `text`. The 202 that acknowledges a notification looks like
that, and so does a bare 401 or 502.

When the target cannot be reached, mcpsnoop answers the client with a 502 of its
own and records it the same way, adding `undelivered` when the connection was
never made. A timeout is not undelivered, because the target may have received
the request before it stopped answering.

When the client leaves an exchange before the answer to the request it carried
comes back, by closing its connection or the event stream the answer was coming
on, mcpsnoop records one `c2s` envelope with that `exchange`, `abandoned` set,
and neither `raw` nor `text`. On 2026-07-28 that is how a client cancels a
request over HTTP, and the server must treat it as a cancellation. On earlier
revisions it is a disconnect, which the server should not.

mcpsnoop asks the target for an uncompressed response. One that arrives
compressed anyway is passed to the client and not recorded.

An HTTP capture never holds `Authorization`, cookies, `Mcp-Session-Id`,
`Last-Event-ID`, `Host`, or any header the tables above do not name.

## Redaction

Redaction is off unless you ask for it. With `--redact-secrets`, `--redact-key`,
`--redact-path` or `--redact-value`, mcpsnoop replaces what they match with the
string `[REDACTED]` before the envelope is written, and marks the envelope
`redacted`. An `Mcp-Param-*` value or an `Mcp-Name` that mirrors a scrubbed body
value is scrubbed with it. The marker is there so a reader can tell mcpsnoop's
placeholder from a peer that really sent those bytes. [Redaction](REDACTION.md)
has the rest.

## What a capture does not hold

- When the server process started or exited, or how it exited.
- When an HTTP connection opened or closed.
- When the client or the server wrote a frame, as opposed to when mcpsnoop saw
  it.
- Anything either side sent after a stdio connection switched to HTTP/2, which
  is what the `http2_switch` envelope says happened.

## Examples

A stdio session. The client initializes, lists the tools and calls one, and the
server writes a line to stderr before it answers.

<details>
<summary>View the stdio recording</summary>

```jsonl
{"session_id":"weather-97982-dac9f34a7100","server_label":"weather","seq":1,"ts":"2026-10-14T21:25:13.785116+03:00","direction":"meta","transport":"stdio","raw":{"command":["python3","server.py"],"cwd":"/home/me/weather"}}
{"session_id":"weather-97982-dac9f34a7100","server_label":"weather","seq":2,"ts":"2026-10-14T21:25:13.785269+03:00","direction":"c2s","transport":"stdio","raw":{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"example-client","version":"1.0.0"}}}}
{"session_id":"weather-97982-dac9f34a7100","server_label":"weather","seq":3,"ts":"2026-10-14T21:25:13.785284+03:00","direction":"c2s","transport":"stdio","raw":{"jsonrpc":"2.0","method":"notifications/initialized"}}
{"session_id":"weather-97982-dac9f34a7100","server_label":"weather","seq":4,"ts":"2026-10-14T21:25:13.785293+03:00","direction":"c2s","transport":"stdio","raw":{"jsonrpc":"2.0","id":1,"method":"tools/list"}}
{"session_id":"weather-97982-dac9f34a7100","server_label":"weather","seq":5,"ts":"2026-10-14T21:25:13.785296+03:00","direction":"c2s","transport":"stdio","raw":{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_forecast","arguments":{"city":"Lisbon"}}}}
{"session_id":"weather-97982-dac9f34a7100","server_label":"weather","seq":6,"ts":"2026-10-14T21:25:13.850331+03:00","direction":"stderr","transport":"stdio","text":"weather server starting"}
{"session_id":"weather-97982-dac9f34a7100","server_label":"weather","seq":7,"ts":"2026-10-14T21:25:13.850433+03:00","direction":"s2c","transport":"stdio","raw":{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},"serverInfo":{"name":"weather","version":"1.0.0"}}}}
{"session_id":"weather-97982-dac9f34a7100","server_label":"weather","seq":8,"ts":"2026-10-14T21:25:13.850477+03:00","direction":"s2c","transport":"stdio","raw":{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"get_forecast","description":"Forecast for a city","inputSchema":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]},"annotations":{"readOnlyHint":true,"openWorldHint":true}}]}}}
{"session_id":"weather-97982-dac9f34a7100","server_label":"weather","seq":9,"ts":"2026-10-14T21:25:13.850494+03:00","direction":"s2c","transport":"stdio","raw":{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"Sunny, 21C"}]}}}
```

</details>

The same server over HTTP at 2025-11-25. Each request came on its own
connection, and the 202 that acknowledges the notification has no body, so its
envelope has a status and no message.

<details>
<summary>View the HTTP recording</summary>

```jsonl
{"session_id":"weather-98275-8200bb024c85","server_label":"weather","seq":1,"ts":"2026-10-14T21:27:16.645031+03:00","direction":"meta","transport":"http","raw":{"command":null,"target":"http://127.0.0.1:47811/mcp"}}
{"session_id":"weather-98275-8200bb024c85","server_label":"weather","seq":2,"ts":"2026-10-14T21:27:16.645031+03:00","direction":"c2s","transport":"http","raw":{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"example-client","version":"1.0.0"}}},"conn_id":"127.0.0.1:59145","exchange":1,"transport_headers":{"accept":"application/json, text/event-stream","content_type":"application/json"}}
{"session_id":"weather-98275-8200bb024c85","server_label":"weather","seq":3,"ts":"2026-10-14T21:27:16.645887+03:00","direction":"s2c","transport":"http","raw":{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},"serverInfo":{"name":"weather","version":"1.0.0"}}},"conn_id":"127.0.0.1:59145","exchange":1,"status":200,"transport_headers":{"content_type":"application/json"}}
{"session_id":"weather-98275-8200bb024c85","server_label":"weather","seq":4,"ts":"2026-10-14T21:27:16.656554+03:00","direction":"c2s","transport":"http","raw":{"jsonrpc":"2.0","method":"notifications/initialized"},"mcp_protocol_version":"2025-11-25","conn_id":"127.0.0.1:59147","exchange":2,"transport_headers":{"accept":"application/json, text/event-stream","content_type":"application/json"}}
{"session_id":"weather-98275-8200bb024c85","server_label":"weather","seq":5,"ts":"2026-10-14T21:27:16.656805+03:00","direction":"s2c","transport":"http","conn_id":"127.0.0.1:59147","exchange":2,"status":202,"transport_headers":{}}
{"session_id":"weather-98275-8200bb024c85","server_label":"weather","seq":6,"ts":"2026-10-14T21:27:16.665248+03:00","direction":"c2s","transport":"http","raw":{"jsonrpc":"2.0","id":1,"method":"tools/list"},"mcp_protocol_version":"2025-11-25","conn_id":"127.0.0.1:59149","exchange":3,"transport_headers":{"accept":"application/json, text/event-stream","content_type":"application/json"}}
{"session_id":"weather-98275-8200bb024c85","server_label":"weather","seq":7,"ts":"2026-10-14T21:27:16.66547+03:00","direction":"s2c","transport":"http","raw":{"jsonrpc":"2.0","id":1,"result":{"tools":[]}},"conn_id":"127.0.0.1:59149","exchange":3,"status":200,"transport_headers":{"content_type":"application/json"}}
```

</details>
