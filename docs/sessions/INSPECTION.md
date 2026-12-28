# Investigate a session

Open a saved trace with `mcpsnoop open session.jsonl`. Press `/` to filter the stream, `Enter` to inspect a frame and `x` to switch between the request and response.

[All guides](../README.md) · [User input](#user-input) · [Errors](#tool-and-protocol-errors) · [HTTP/2](#connection-switches) · [Context](#tool-definition-size)

## User input

Press `l` to inspect questions a server asked the user. In JSON, text and HTML exports, look for `elicitations`.

With multi round-trip requests, a question can arrive in an `InputRequiredResult` and the answer in `inputResponses` under a different ID. mcpsnoop links a retry to its original request. A declined form might explain an apparent tool failure.

```
tools/call login_legacy [form] creds: decline after 3s
  password string
```

Each entry identifies the operation, mode, message, requested fields, decision and elapsed time. Missing answers stay pending, even when a later round asks for the same field. The summary alone does not change the verdict.

- Forms list property names and types. A redacted subschema has an unknown type.
- URL prompts include the URL and host. Check both before sharing.
- The summary omits submitted values. Raw frames may still contain them.
- The message, URL and field list have size limits independent of the live frame budget. Truncated messages are marked.

## Tool and protocol errors

| Result | In the tool summary | JSON field |
| --- | --- | --- |
| The tool returned `isError`, for example after rejecting an argument | Warning color | `tool_errors` |
| A JSON-RPC error or a failed task without a reason | Red | `protocol_errors` |

`ERR` shows protocol errors first when both occur. Both count toward `errors` and can fail `check --fail-on error`.

```bash
mcpsnoop export -T json | jq '.summary.tools[] | {name, errors, protocol_errors, tool_errors}'
```

## Connection switches

A client using the 2027-03-30 revision can switch a stdio connection to HTTP/2 by sending its 24-byte preface. mcpsnoop continues forwarding traffic but stops decoding it. Look for an `http/2` row, a message on stderr and an `invalid` finding. If the client supports pinning revisions, use 2026-07-28 or earlier to capture the full exchange.

## Tool definition size

Press `s` to compare the full definition size with the fields the model may receive. The client decides how much context to load.

The `definitions` line is what this server's `tools/list` weighs before a
single call is made. The first number is everything the server sent. The second
is the part that becomes a tool definition for the model: the name, the
description and the input schema, and nothing else. Claude Code 2.1.346, Codex
0.177.3, Gemini CLI 0.73.0 and OpenCode 1.19.6, each run against a stand-in for
the model API, pass those three fields on and none of the rest, so output
schemas, icons, annotations, titles and `_meta` sit in the first number and not
in the second. For GitHub's MCP server v2.3.0 that is 201 KB against 50 KB. A
client that holds MCP tools back until the model asks for one, Claude Code by
default and Codex with a search tool among them, sends names alone at first.
For those the second number is what a tool costs once it is loaded, not what
the first request carries.

The `DEF` column breaks the first number down per
tool and `RESULT` is what each tool's answers have cost so far. The table stays
sorted by errors and latency, so scan `DEF` to find the expensive definitions.
The export lists them heaviest first. A line under the table names the single
heaviest result, which a total hides.

Definition figures are the JSON with insignificant whitespace removed, so a
server that pretty-prints its `tools/list` is not counted as more expensive than
one that does not, and the same server measures the same across captures.
`RESULT` is the bytes as they arrived, since a result is a one-off payload rather than
a contract worth normalising.

```bash
mcpsnoop export -T json | jq '.summary.definitions'
```

The export separates description and schema bytes per tool. `model_bytes` is the second figure in the `definitions` line for each tool and the entire list. Use `mcpsnoop diff` to identify changed definitions and compare their exports to measure the change.

Sizes are exact byte counts. Token estimates depend on the model. An unfinished `tools/list` gives only a lower bound.

[Set a CI budget](../checks/BUDGETS.md#tool-list-budgets) · [Compare 32 servers](../servers-2026-12.md)
