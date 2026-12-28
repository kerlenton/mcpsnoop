---
name: mcpsnoop
description: >-
  Record and inspect MCP sessions over stdio or Streamable HTTP. Use when a tool is
  missing, fails, times out or changes across releases. Check schemas, annotations,
  protocol warnings, context budgets and model-directed text. Compare clients,
  replay a session against a test server and report findings as text, JSON or SARIF.
license: MIT
metadata:
  author: kerlenton
  homepage: https://github.com/kerlenton/mcpsnoop
---

# mcpsnoop

Use `check` on a saved capture or `--check` on a wrapped command. Report the request, response and exit status that support the diagnosis.

## Before you start

- Verify `mcpsnoop --version` or use `npx -y mcpsnoop` in place of `mcpsnoop`. Installation options include npm, Homebrew and Go.
- Inspect an existing capture first. A wrapper only sees traffic after a client reconnects.
- Use trusted servers and disposable data. Calls and replay can change state. Review recorded commands before running them.
- Keep recordings private. `--redact-secrets` is best effort. Inspect any excerpt for credentials, identifiers and private arguments before sharing.
- Report sizes in bytes. Estimate tokens only when requested.

## 1. Record a session

### You drive the server yourself

Start with discovery. Replace `node dist/index.js` with the trusted server's launch command. Use a fresh trace path.

```bash
printf '%s\n' \
  '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"mcpsnoop-skill","version":"1.0"}}}' \
  '{"jsonrpc":"2.0","method":"notifications/initialized"}' \
  '{"jsonrpc":"2.0","id":2,"method":"tools/list"}' \
  | mcpsnoop --trace-file mcp.jsonl -- node dist/index.js
```

Read `mcpsnoop export -T text mcp.jsonl`. For a real call, let a client complete initialization, then send arguments that match the advertised schema.

- The server's stderr passes through to yours. The shim exits with the server's
  exit code, so a server that fails to start is visible right away.
- The capture goes to `mcp.jsonl` in the current directory. Keep it out of git
  unless the user wants it committed for CI. A trace file is appended to, so
  name a new one for each run: `check` judges every session a file holds, and
  `export` writes the first. `--check` always judges the session of its own run.

### The user's client has to be the one talking

Preview the change with `mcpsnoop wrap my-server --client claude-code --dry-run`. Replace `my-server` with the configured name. Supported clients are `claude-desktop` (default), `claude-code`, `cursor` and `copilot`.

1. Apply the approved change by removing `--dry-run`. Use `--scope project` only for shared project settings.
2. Restart the client and reproduce the issue. Locate its saved log.
3. When finished, run `mcpsnoop unwrap my-server --client claude-code` with the same scope and restart the client.

For OpenCode, see the [plugin setup](https://github.com/kerlenton/mcpsnoop/blob/main/docs/AGENTS.md#opencode).

### Streamable HTTP

```bash
mcpsnoop http --target http://localhost:3000/mcp --listen 127.0.0.1:7000 --trace-file mcp.jsonl
```

Point the client at `http://127.0.0.1:7000/mcp` and use it as usual.

## 2. Read the verdict

```bash
mcpsnoop check mcp.jsonl
mcpsnoop check --format json mcp.jsonl
mcpsnoop check --format sarif mcp.jsonl > check.sarif
```

`0` means the selected checks passed, `1` means findings and `2` means no verdict. The default is `error,invalid,warn`. `--fail-on` replaces the whole list. To include timeouts alongside the defaults, use `--fail-on error,invalid,warn,deadline`.

For one stdio run, add `--check --report report.json --format json` before `--`. If the server exits nonzero, the wrapper skips the check and propagates the server's status. Look at stderr before interpreting that code.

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

Use JSON for all findings. Text output limits the number of frames shown. Cite the relevant frame number and quote only reviewed excerpts.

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
mcpsnoop replay before.jsonl --exit-code -- node dist/index.js
mcpsnoop baseline mcp.jsonl                            # inspect the baseline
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
| `injection` in a tool result | inspect the source of the flagged text and keep untrusted data separate from instructions |
| `schema` | move to draft 2020-12 or the dialect the finding names, and drop the keyword it reports |
| `pending` | a request is never answered. Find the method in the frames and check the server's handler |
| `pending` on the client side | the request went out and nothing came back within the client's deadline. Compare with `deadline` |
| `revision` | add `server/discover` with `supportedVersions`, or say plainly that the server stays on the older handshake |
| `duplicate` | a call was sent twice. Check whether the server's side effects are idempotent |

Verify whether the client, server or fixture needs to change. Record the corrected interaction and compare both verdicts.

## In CI

Check a committed, reviewed capture in GitHub Actions.

```yaml
- uses: kerlenton/mcpsnoop@v0.32.1
  with:
    upload-sarif: false
    session: tests/mcp/session.jsonl
    fail-on: error,invalid,warn,annotations,instruction,injection
```

For regression testing, [replay against the current build](https://github.com/kerlenton/mcpsnoop/blob/main/docs/CI.md#replay-a-recording-against-every-build).

## Limits

- stdio and Streamable HTTP only. The removed HTTP and SSE transport is not supported.
- A capture holds what the client and the server sent, not what the model saw.
  Tool results the client rewrites, hides or truncates before the model reads
  them are not in the capture.
- The TUI needs a terminal. In a script, a hook or a CI job use the commands
  above.
