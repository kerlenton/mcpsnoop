---
name: mcpsnoop
description: >-
  Records and checks what an MCP client and an MCP server really say to each other over stdio or
  Streamable HTTP. Use when an MCP server has to be debugged, tested or reviewed, and the question
  is about the wire: a tool the client does not show or never calls, a call that hangs or times
  out, a schema a client rejects, missing or loosened tool annotations, instruction-like text in
  tool descriptions or results, a tool list that changed between versions, the protocol revision,
  or how much context the tool list costs. Gives a pass or fail verdict with an exit code, a JSON
  report, SARIF for code scanning, replay of a recorded session against a server, and a comparison
  of what real clients sent. No model and no API key.
license: MIT
metadata:
  author: kerlenton
  homepage: https://github.com/kerlenton/mcpsnoop
---

# mcpsnoop

mcpsnoop sits between an MCP client and an MCP server and records every
JSON-RPC frame. It never changes what either side sends. The capture becomes a
verdict: `check` exits non-zero on what you gate on, and `--check` on a wrapped
command gives that verdict from the same run. Everything below runs without a
terminal. The live view, `mcpsnoop` with no arguments, needs one.

## Before you start

- The binary: `npx -y mcpsnoop --version`, or `brew install mcpsnoop`. Every
  `mcpsnoop` below can be written `npx -y mcpsnoop`.
- mcpsnoop sees only the traffic that passes through it. You cannot wrap your own
  MCP connection from inside a session. When the user's client has to be the one
  talking, rewrite its config with `wrap` and ask the user to restart that client.
- Bytes are reported, never tokens. Do not convert them to tokens unless the user
  asks for an estimate.
- Credentials: pass `--redact-secrets` when the capture leaves the machine.

## 1. Record a session

### You drive the server yourself

Pipe JSON-RPC lines into the shim. Closing stdin ends the session.

```bash
printf '%s\n' \
  '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"mcpsnoop-skill","version":"1.0"}}}' \
  '{"jsonrpc":"2.0","method":"notifications/initialized"}' \
  '{"jsonrpc":"2.0","id":2,"method":"tools/list"}' \
  '{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"TOOL","arguments":{}}}' \
  | mcpsnoop --trace-file mcp.jsonl -- <server command>
```

- Read `tools/list` first, then call tools with arguments their schemas accept.
  A call with empty arguments fails validation and tests nothing.
- The server's stderr passes through to yours. The shim exits with the server's
  exit code, so a server that fails to start is visible right away.
- The capture goes to `mcp.jsonl` in the current directory. Keep it out of git
  unless the user wants it committed for CI. A trace file is appended to, so
  name a new one for each run: `check` judges every session a file holds, and
  `export` writes the first. `--check` always judges the session of its own run.

### The user's client has to be the one talking

When the problem is how a specific client behaves, Claude Code, Cursor, VS Code
or Claude Desktop, rewrite that client's config so the server starts through
mcpsnoop:

```bash
mcpsnoop wrap <server> --client claude-code --dry-run   # show the change
mcpsnoop wrap <server> --client claude-code             # write it
mcpsnoop unwrap <server> --client claude-code           # put it back
```

`--client` takes `claude-desktop` (the default), `claude-code`, `cursor` or
`copilot`. `--scope project` edits the project config instead of the one in the
home directory. Then ask the user to restart the client and use the server.
With no file named, `check` and `export` read the newest session.

In OpenCode, add the plugin instead and no config has to be edited. It starts
every local MCP server through mcpsnoop:

```json
{ "plugin": ["file:///Users/you/mcpsnoop/plugins/opencode/index.js"] }
```

### Streamable HTTP

```bash
mcpsnoop http --target http://localhost:3000/mcp --listen :7000 --trace-file mcp.jsonl
```

Point the client at port 7000 and use it as usual.

## 2. Read the verdict

Fastest: add `--check` to any shim command of the previous section. The check
runs when the server exits and the process exits with the check's code.

```bash
printf '%s\n' "$INITIALIZE" "$TOOLS_LIST" \
  | mcpsnoop --check --report report.json --format json --fail-on annotations,instruction -- node dist/index.js
```

Exit code 0 means the check passed, 1 means a finding you gated on, 2 means the
check could not run. A server that exits non-zero skips the check, and its exit
code is the result. The report goes to the file `--report` names. Name a file
whenever you read the report in JSON, JUnit or SARIF, because stderr also
carries the server's own stderr.

Without `--check`, run the check yourself:

```bash
mcpsnoop check mcp.jsonl                    # text, and the exit code
mcpsnoop check --format json mcp.jsonl       # for a script
mcpsnoop check --format sarif mcp.jsonl > check.sarif
```

Exit code 0 means the check passed, 1 means a finding you gated on. The default
gate is `error,invalid,warn`. Add signals with `--fail-on`, comma separated:

| Signal | Fails when |
|---|---|
| `error`, `invalid`, `warn` | on by default: failed calls and JSON-RPC errors, frames that are not valid JSON-RPC, protocol warnings |
| `pending`, `late-result`, `duplicate` | a request never answered, a result after its cancellation, a call that may have run twice |
| `mismatch` | routing headers and body disagree |
| `annotations` | a tool declares no behaviour hint, or not all three of `readOnlyHint`, `destructiveHint`, `openWorldHint` |
| `instruction`, `injection` | a tool description, or a tool result, reads as an instruction to the model |
| `schema` | an input schema uses a dialect or keyword some clients reject |
| `revision` | the server does not list protocol revision 2026-07-28 |
| `drift`, `loosened` | tool definitions differ from the recorded baseline, or an annotation claims less risk than before |
| `deprecated`, `incomplete` | retired methods are still used, or frames are missing from the capture |
| `deadline` | a call ran past a wait its own client applies, or a server was slower to start than the client allows |

Budgets, off unless set: `--max-tool-def-bytes`, `--max-tools`,
`--max-tool-desc-bytes` for the tool list, `--max-duration`,
`--max-server-duration` and `--max-round-trips` for calls, `--expect-tool` and
`--forbid-tool` for what the session must and must not call.

The text report lists every finding with its tool name. Quote the finding, not
your summary of it, when you report to the user.

## 3. Read the frames

```bash
mcpsnoop export -T text -o - mcp.jsonl    # every frame, readable
mcpsnoop export -T json -o - mcp.jsonl     # the capture as one JSON document
```

The text export prints each frame with its direction, method and duration, then
the frame itself. When a finding needs context, read the frames around it before
drawing a conclusion.

## 4. Compare, replay, keep a baseline

```bash
mcpsnoop diff before.jsonl after.jsonl --exit-code     # did the server regress?
mcpsnoop replay before.jsonl --exit-code -- <server command>
mcpsnoop baseline mcp.jsonl --accept                   # trust this tool list
mcpsnoop clients --format markdown                     # what each real client sent
```

`replay` drives the server with the client side of a recording and fails when
the server got worse than in the recording. Over Streamable HTTP pass
`--target <url>` instead of a command.

## 5. What to do with a finding

| Finding | Usual fix on the server |
|---|---|
| `annotations: unannotated` | add `annotations` with `title`, `readOnlyHint`, `destructiveHint`, `openWorldHint` and `idempotentHint` |
| `annotations: implicitHints` | spell out all three of `readOnlyHint`, `destructiveHint`, `openWorldHint` as booleans |
| `instruction` in a description | remove the imperative text. A description says what the tool does, it does not tell the model what to do |
| `injection` in a tool result | the server puts model-directed text into its results. Remove it, or move it to the server's `instructions` |
| `schema` | move to draft 2020-12 or the dialect the finding names, and drop the keyword it reports |
| `pending` | a request is never answered. Find the method in the frames and check the server's handler |
| `pending` on the client side | the request went out and nothing came back within the client's deadline. Compare with `deadline` |
| `revision` | add `server/discover` with `supportedVersions`, or say plainly that the server stays on the older handshake |
| `duplicate` | a call was sent twice. Check whether the server's side effects are idempotent |

Fix the server, record again, and compare the two verdicts.

## In CI

Check a committed capture, or replay it against every build without a model:

```yaml
- uses: kerlenton/mcpsnoop@v0.30.0
  with:
    session: tests/mcp/session.jsonl
    fail-on: error,invalid,warn,annotations,instruction,injection
```

Every input of the action is listed in `action.yml`.

## Limits

- stdio and Streamable HTTP only. The removed HTTP and SSE transport is not supported.
- A capture holds what the client and the server sent, not what the model saw.
  Tool results the client rewrites, hides or truncates before the model reads
  them are not in the capture.
- The TUI needs a terminal. In a script, a hook or a CI job use the commands
  above.
