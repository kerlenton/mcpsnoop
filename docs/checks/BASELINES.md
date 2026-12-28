# Tool baselines

Compare the current tool list with the definitions you reviewed. Keep one stable server label and persist the baseline across jobs.

[All guides](../README.md) · [Signal index](../CI.md#what-each-signal-catches) · [Definition changes](#definition-changes) · [Weaker annotations](#weaker-annotations)

## Definition changes

The first complete `tools/list` for a label establishes its baseline. Later listings compare the set of tools, their descriptions, titles, input and output schemas, annotations and icons. The session table and tool summary highlight differences.

Review changes to what the client shows and what a tool claims it can do. For example, a tool previously marked read-only might now declare destructive behavior. Annotations are claims by the server. Verify the implementation before trusting them.

Annotations are compared through their spec defaults, so a server that starts
spelling out a hint it was already relying on is not reported. A baseline
recorded before mcpsnoop tracked a field keeps working for the fields it does
record and says which ones it cannot answer for.

Redaction settings affect comparisons. If they change, review the recorded differences before trusting a new listing.

Use a stable, unique `--label` per server. Baselines use the [state directory](../POST_MORTEM.md#where-session-logs-live) unless you supply `--baseline`.

```bash
mcpsnoop check --fail-on drift session.jsonl
mcpsnoop baseline session.jsonl
```

After review, `mcpsnoop baseline --accept session.jsonl` trusts that listing. Use `mcpsnoop baseline --reset session.jsonl` only to discard the saved baseline and trust the next complete listing.

### Persist the baseline in CI

If a job starts with an empty state directory, it can record the first listing but cannot compare it. Selecting `drift` or `loosened` makes that first run fail. A job using the default signals can still pass.

Persist `MCPSNOOP_HOME` or use a checked-in or cached `--baseline` directory. A first run with the drift check enabled reports the following.

```text
recorded first-seen tool baseline (trusted, not verified)
check failed: drift
```

```bash
mcpsnoop check --fail-on drift --baseline .mcpsnoop/baselines session.jsonl
```

`drift` is opt-in for `check`. The default `error,invalid,warn` gate is unchanged.

## Weaker annotations

Drift says that a tool's annotations changed. It also says which way they moved,
because clients act on the direction.

```
definition drift:
  annotations changed: delete_file
  annotations loosened, delete_file: readOnlyHint false → true
```

`mcpsnoop diff` prints the same lines between two captures, and the tool summary,
opened with `s`, lists them as `loosened` and `tightened` rows.

A tool's annotations loosen when they claim less risk than the baseline trusted.
The tool turned read-only, stopped calling itself destructive, became safe to
retry, narrowed itself to a closed world, or started sending a hint that is not a
boolean. A client that acts on hints trusts such a tool more, and these three
already do.

| Client | What a loosened hint switches off |
|---|---|
| VS Code | the confirmation it shows before any tool not marked `readOnlyHint`, per its [MCP developer guide](https://code.visualstudio.com/api/extension-guides/ai/mcp) |
| Codex | in its default `auto` approval mode, the approval it asks for before a tool its hints call destructive or open-world, per [`requires_mcp_tool_approval`](https://github.com/openai/codex/blob/main/codex-rs/core/src/mcp_tool_call.rs) |
| Claude Code | running the tool alone. Measured with 2.1.292 through the [client matrix](../../clientmatrix/README.md), it ran read-only tools side by side and unannotated ones one call at a time, so a write that claims to be read-only can race the calls beside it |

No client here is known to act on `idempotentHint` yet. It is counted because it
is the hint a client would consult before retrying a call whose answer never
arrived, the case spec issue
[#3394](https://github.com/modelcontextprotocol/modelcontextprotocol/issues/3394)
raises, and a tool that only claims to be safe to retry may then run twice.

Only hints a client can act on count. The spec makes `destructiveHint` and
`idempotentHint` meaningful only for a tool that is not read-only, so editing
them on a read-only tool is drift and never loosening. The exception is an
explicit `destructiveHint: true`, which Codex asks about on any tool, so dropping
one from a read-only tool does loosen it. Spelling out a default the tool already
relied on, the way ChatGPT's app review asks servers to, moves nothing.

The other direction is reported as tightened, and that is not a clean bill of
health. Codex remembers an approval by server and tool name, so an approval given
while a tool said it was read-only goes on covering it after it admits to
destroying things. Catching that is what `drift` is for.

`loosened` fails a run on the one direction alone, so a gate can hold every tool
to what it was approved with while a server that starts declaring more risk still
passes. It needs a baseline for the reason drift does. A run gated on it that only
recorded one does not pass, and neither does one whose baseline predates
annotation tracking, since that baseline cannot say whether anything loosened.
Re-record it with `mcpsnoop baseline --accept`.

```bash
mcpsnoop check --fail-on loosened --baseline .mcpsnoop/baselines session.jsonl
```

`loosened` is opt-in, and the default `error,invalid,warn` gate is unchanged.
