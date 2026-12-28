# Using mcpsnoop

Run `mcpsnoop demo` to explore a disposable session without a server or API key. Press `Enter`, `G` and `Enter` to inspect the last call. Press `x` to see the other side of the exchange.

[All guides](README.md) · [Commands](#commands) · [Keys](#keybindings) · [Filters](#filtering-the-stream) · [Export](#exporting-sessions) · [Configuration](#config-file)

## Commands

Run `mcpsnoop help <command>` for flags and defaults.

| Command | What it does |
|---|---|
| `mcpsnoop -- <server>` | wrap a stdio server as a transparent shim |
| `mcpsnoop` | open the live TUI |
| `mcpsnoop --metrics-listen <addr>` | run a headless hub and expose live Prometheus metrics |
| `mcpsnoop http --target <url>` | proxy a Streamable HTTP server |
| `mcpsnoop export` | render a session to JSON, HTML, text, HAR or OTLP |
| `mcpsnoop check` | [check a session](CI.md#check-a-capture) against signals and assertions |
| `mcpsnoop baseline` | inspect, accept, or reset trusted tool definitions |
| `mcpsnoop diff` | compare tools and calls across two captured sessions |
| `mcpsnoop open` | open a saved session in the TUI |
| `mcpsnoop mock <session>` | serve a captured session back as a stdio MCP server |
| `mcpsnoop replay <session> -- <server>` | drive a server, over stdio or Streamable HTTP, with the client side of a recorded session, and compare the result with the recording |
| `mcpsnoop inventory` | list every server that has run through mcpsnoop on this machine |
| `mcpsnoop stats` | fold every stored capture into one row per server and tool |
| `mcpsnoop clients` | show what each MCP client actually did on the wire, by name and version |
| `mcpsnoop prune` | delete saved session logs older than a cutoff |
| `mcpsnoop wrap <server>` | route one of a client's MCP servers through mcpsnoop. Use `--client` for Claude Code, Cursor or GitHub Copilot |
| `mcpsnoop unwrap <server>` | put that server's entry back the way it was |
| `mcpsnoop remote <user@host>` | print the SSH tunnel command |
| `mcpsnoop demo` | play a scripted session |

## Keybindings

Press `?` in the terminal for the complete list. A key acts on the current selection.

| Task | Keys |
| --- | --- |
| Navigate | `j` / `k` move, `g` / `G` jump to first or last, `Ctrl+F` / `Ctrl+B` page |
| Change sessions | `[` / `]` select the previous or next session |
| Inspect | `Enter` opens the selection, `Esc` goes back, `x` jumps between a request and its reply |
| Search | `/` filters the stream or searches a frame, `n` / `N` step through matches |
| Analyze | `c` capabilities, `s` tool summary, `l` user prompts, `i` interaction timing |
| Control the view | `p` pause, `f` follow, `Shift` + column key sort, `Ctrl+L` clear view, `Esc` restore |
| Copy or export | `y` copies the selected log path or frame JSON, `e` exports HTML, `:` opens commands |
| Replay | `r` sends a call, `R` edits it first. Both can repeat writes. |
| Delete | `Ctrl+D` on a session removes its saved log. |

Open a frame to see its full warning or observation above the payload. The stream column may truncate long messages.

## Filtering the stream

Press `/` in the stream. Space-separated filters must all match. Plain text searches methods, tools, IDs and payloads.

| Token | Filters by | Example |
|---|---|---|
| `tool:` | tool name | `tool:search` |
| `method:` | JSON-RPC method | `method:tools/call` |
| `id:` | request id, and any retry continuing it | `id:7` |
| `task:` | task id | `task:01J...` |
| `dir:` | direction (`c2s`, `s2c`, `stderr`) | `dir:s2c` |
| `kind:` | frame type (`req`, `resp`, `notify`, `stderr`, `invalid`, `transport`) | `kind:invalid` |
| `status:` | call outcome (`ok`, `error`, `cancel`, `late`, `cancelled`, `pending`, `bad`, `warn`, `mismatch`, or an HTTP status like `401`) | `status:error` |

Type the filter on the left. The comments explain what it selects.

```text
tool:search status:pending        # in-flight calls to one search tool
status:cancel                     # calls the client gave up on (status:cancelled is a cancelled task)
status:late                       # results that arrived after the cancellation
method:tools/call status:error    # tool calls that failed
dir:s2c kind:req                  # server-initiated requests (servers before 2026-07-28)
```

For the 2026-07-28 revision, look for [linked retries](sessions/INSPECTION.md#user-input) instead of server-initiated requests. The client can supply additional input under a new request ID.

## Exporting sessions

```bash
mcpsnoop export -T html -o session.html session.jsonl
```

Omit the input for the newest session or pass `-` to read JSONL from stdin. Without `-o` the result goes to stdout. [Review exported data](REDACTION.md) before sharing it.

| Format | What you get |
|---|---|
| `json` | correlated calls, per-tool counts and p50/p95/p99 latency, slowest calls, capabilities, and raw frames |
| `html` | a self-contained browser file with search and collapsible JSON |
| `text` | a pretty plain-text dump |
| `har` | one entry per correlated call, openable in browser devtools and anything else that reads HAR |
| `otlp` | OTLP JSON with a span per correlated call, carrying the OpenTelemetry semantic conventions for MCP. See [span fields](OPENTELEMETRY.md#what-the-spans-carry) |

MCP is not HTTP, so a HAR entry's URL, status code, and timings are a deliberate
mapping of each call rather than a wire transcript.

```bash
mcpsnoop export -T html -o out.html                    # an HTML file to open in a browser
mcpsnoop export -T text server.py-48213-7f3a1c9e2b04   # a specific session, as text
mcpsnoop export -T json | jq                           # the newest session, piped to jq
mcpsnoop export -T har -o session.har                  # a HAR file to open in browser devtools
mcpsnoop export -T otlp -o trace.json                  # import into an OTLP-compatible tracing backend
```

In the TUI, press `e` for HTML or use `:export json|html|text|har|otlp [path]`. To replay, keep the original JSONL recording.

## Related guides

| Task | Where to look |
| --- | --- |
| <a id="run-as-an-http-proxy"></a>[Proxy a server](sessions/CONNECTIONS.md#run-as-an-http-proxy) | `mcpsnoop http` |
| <a id="replay-a-call-captured-over-http"></a>[Replay one HTTP call](sessions/CONNECTIONS.md#replay-a-call-captured-over-http) | `open --replay-target` |
| <a id="watching-from-another-machine"></a>[Connect over SSH](sessions/CONNECTIONS.md#watching-from-another-machine) | <a id="live-view"></a><a id="post-mortem"></a>[Live view](sessions/CONNECTIONS.md#live-view) or [saved logs](sessions/CONNECTIONS.md#post-mortem) |
| <a id="see-what-a-server-asked-your-user-for"></a>[Review user prompts](sessions/INSPECTION.md#user-input) | `l` in the terminal |
| <a id="tell-a-broken-server-from-a-tool-that-says-no"></a>[Identify the error type](sessions/INSPECTION.md#tool-and-protocol-errors) | `protocol_errors` and `tool_errors` |
| <a id="tell-a-short-capture-from-a-switched-connection"></a>[Explain a short trace](sessions/INSPECTION.md#connection-switches) | HTTP/2 switch |
| <a id="see-what-the-server-costs-you-in-context"></a>[Measure tool definitions](sessions/INSPECTION.md#tool-definition-size) | `s` in the terminal |
| <a id="find-the-tool-that-fails-one-run-in-four"></a>[Find intermittent failures](sessions/HISTORY.md#failure-rates) | `mcpsnoop stats` |
| <a id="see-what-each-client-actually-sends"></a>[Compare client behavior](sessions/HISTORY.md#client-behavior) | `mcpsnoop clients` |
| <a id="see-which-servers-have-actually-run-here"></a>[List observed servers](sessions/HISTORY.md#server-inventory) | `mcpsnoop inventory` |

## Config file

The shim reads `.mcpsnoop.toml` only in the working directory. Use a [trusted directory](../SECURITY.md). Here are all supported keys.

```toml
label = "filesystem"
trace-file = "trace.jsonl"
redact-secrets = true
redact-key = "token,authorization"
redact-value = "sk-[A-Za-z0-9]+"
redact-path = "$.params.arguments.password"
no-trace = false
```

Repeat `redact-key`, `redact-value` or `redact-path` on separate lines to add rules. Command-line flags take precedence. For example, `--redact-key` replaces the entire configured key list. The warning on stderr names the flag and number of skipped rules without printing their contents.
