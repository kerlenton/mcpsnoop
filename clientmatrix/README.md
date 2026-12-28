# Client matrix

Run multiple MCP clients against the same reference server and compare the traffic mcpsnoop records. The fixed Go SDK scenario works without an account.

[All guides](../docs/README.md) · [Read the comparison](../docs/sessions/HISTORY.md#client-behavior) · [Scenario](scenario.md)

## Run it

From the repository root, use Go and Bash to record two protocol revisions.

```bash
make build
clientmatrix/run.sh go-sdk
clientmatrix/run.sh go-sdk-2025-11-25
./mcpsnoop clients --format markdown clientmatrix/captures/*.jsonl
```

The script builds temporary binaries and replaces the selected client's recording in `clientmatrix/captures/`. This directory is ignored by Git. Pass a second argument to `run.sh` to choose a different output directory.

### Optional Claude Code run

`clientmatrix/run.sh claude-code` runs the [scenario](scenario.md) headlessly using your Claude Code account and consumes usage. It also needs Python 3. Rerun `./mcpsnoop clients` to include the new capture.

## How it works

The reference server uses the official Go SDK. Its tools exercise different parts of the protocol.

| Part | What it draws out |
|---|---|
| `echo` tool | the baseline call, and the `_meta` a client sends on it |
| `confirm_action` tool | an elicitation, through multi round-trip requests under 2026-07-28 and through `elicitation/create` under older revisions |
| `slow_task` tool | progress tokens, and cancellation when a client gives up |
| `echo_read` and `slow_read` tools | the same two marked `readOnlyHint`, so whether calls asked for at once are sent at once shows |
| `add_note`, `count_notes` and `clear_notes` tools | one declared effect each, additive, read-only and destructive, every hint spelled out. `add_note` records its note before it answers, so a client that gives up on it and sends it again adds the note twice |
| `list_roots` tool | what a client reports as its roots, through multi round-trip requests or `roots/list` |
| `unlock_tool` and the `bonus_tool` it adds | whether a tool added mid-conversation is picked up, through `subscriptions/listen` under 2026-07-28 |
| `greeting` prompt and `ref://about` resource | whether a client lists and reads them |
| `ttlMs` of one minute on every list | whether a client re-lists inside the window |

The Go client cancels an `add_note` call after 300 ms and retries it. Since the server stores the note before replying, both attempts can take effect. Inspect the [duplicate signal](../docs/checks/CALLS.md#duplicate-calls) or read [MCP issue #3394](https://github.com/modelcontextprotocol/modelcontextprotocol/issues/3394).

## Add a client

Configure the client to launch `mcpsnoop --label ref --trace-file <capture> -- <refserver>`. Run the same scenario, check the capture and add the working command to [run.sh](run.sh).

## Over HTTP

The reference server also serves `/mcp`. It routes requests by `MCP-Protocol-Version` to a stateless handler for 2026-07-28 or a stateful one for older revisions. Replay a saved stdio run against that endpoint.

```bash
bin="$(mktemp -d)/refserver"
(cd clientmatrix && go build -o "$bin" ./refserver)
./mcpsnoop replay clientmatrix/captures/go-sdk.jsonl --target http://127.0.0.1:8931/mcp \
  --exit-code -- "$bin" -http 127.0.0.1:8931
```

## What it does not measure

The matrix shows messages that crossed the connection. A client may hide, render or truncate results afterwards. A model may skip requested tools, and a headless run may answer prompts differently from a person.
