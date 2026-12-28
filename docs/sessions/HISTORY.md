# Compare clients and servers

These commands summarize recorded traffic. A client, server or tool you have never captured will not appear in the results.

[All guides](../README.md) · [Failure rates](#failure-rates) · [Clients](#client-behavior) · [Inventory](#server-inventory)

## Failure rates

A successful run can hide an intermittent failure. In the example below, `run_query` failed three times in 13 calls across 16 logs.

```bash
mcpsnoop stats
mcpsnoop stats --since 7d --label prod
mcpsnoop stats --limit 20 --format json
```

```
read 16 logs of 16 in ~/.local/state/mcpsnoop/sessions

SERVER       TOOL          CALLS   ERR  PROTO    FAIL%       SESS       p50      p95      p99      DEF
flaky-demo   run_query        13     3      0    23.1%       3/13     434ms    519ms    519ms     195B
docs-mirror  run_query         3     1      0    33.3%        1/3     357ms    434ms    434ms     195B
docs-mirror  search_docs      12     0      0     0.0%        0/3     377ms    386ms    386ms     200B
flaky-demo   search_docs      52     0      0     0.0%       0/13      42ms     58ms      59ms    200B
```

Read `ERR` and `PROTO` separately for tool and protocol errors. `SESS` counts sessions with failures out of sessions that called the tool. Several failures may belong to the same run.

A row groups the recorded server identity and label. For stdio the identity includes the command and working directory. For HTTP it uses the endpoint. This keeps staging and production separate when you label them differently and distinguishes checkouts that share a command name.

If two servers share a label, `SERVER` includes the directory or endpoint. JSON includes `command`, `cwd` and `endpoint` for every row.

### Reading the totals

- By default `stats` reads the newest 100 logs. Check the header for the number scanned. Use `--limit` to change the window.
- The command loads one capture at a time and includes every session in it.
- Percentiles use individual durations across sessions. A multi-request operation counts once. Pending calls increase `CALLS` but have no duration.
- A successful scan returns `0` even with failures in the data. Use [`check`](../CI.md#check-a-capture) to fail a job.

## Client behavior

Compare observed requests by client name and version. An unused capability may simply mean that the scenario never exercised it.

```bash
mcpsnoop clients
mcpsnoop clients --since 7d --label my-server
mcpsnoop clients --format markdown claude.jsonl codex.jsonl > CLIENTS.md
```

<details>
<summary>Example output for two client versions</summary>

```
read 2 named logs, 2 sessions with client traffic

oldie 0.9
  sessions                 1 (stdio)
  revision                 2025-11-25
  opens with               initialize
  names itself             in initialize
  declares                 elicitation, roots, sampling
  lists                    tools/list ×1
  re-fetches inside ttlMs  none
  trace context            0 of 4 requests
  tool calls               1 (1 no hints)
  progress tokens          0 of 1 tool calls
  multi round-trip         not exercised
  elicitation answers      decline 1
  server requests          elicitation/create answered ×1, roots/list error -32601 ×1
  cancellations            none
  calls in flight          others 1 at a time
  repeated calls           none
  deprecated in use        logging ×1
  protocol warnings        none

probe 1.4.0
  sessions                 1 (stdio)
  revision                 2026-07-28
  opens with               server/discover, then stateless
  names itself             on 5 of 5 requests
  declares                 elicitation (form, url)
  lists                    tools/list ×2
  re-fetches inside ttlMs  1
  trace context            4 of 5 requests
  tool calls               2 (2 no hints)
  progress tokens          1 of 2 tool calls
  multi round-trip         1 input_required, 1 retried
  elicitation answers      accept 1
  server requests          none
  cancellations            none
  calls in flight          others 1 at a time
  repeated calls           none
  deprecated in use        none
  protocol warnings        none
```

</details>

Each block represents the name and version in `clientInfo`. Unidentified clients stay separate from named clients.

| Field | How to read it |
| --- | --- |
| `names itself` | Identity arrives in `initialize` on 2025-11-25 or per-request `_meta` on 2026-07-28. |
| `opens with` | A discovery probe followed by `initialize` indicates fallback to the older handshake. |
| `multi round-trip` | Count input requests, retries and missing or altered `requestState`. |
| `server requests` | Check how a client answered or refused older server-initiated requests. |
| `cancellations` | Includes HTTP responses abandoned by closing the stream. |
| `trace context` | Counts W3C `traceparent` values in `_meta` or HTTP headers. |
| `re-fetches inside ttlMs` | Look for reads or listings repeated inside the freshness window. |
| `deprecated in use` | Features deprecated by the 2026-07-28 revision. |
| `tool calls` | Groups by declared effects. Unlisted tools have no observed hints. |
| `calls in flight` | Peak overlapping answered calls, split by read-only hints. |
| `repeated calls` | [Retries with uncertain outcomes](../checks/CALLS.md#duplicate-calls) and calls answered twice. |

With no named files, `clients` scans local sessions with the same `--since`, `--label` and `--limit` controls as `stats`. Naming files restricts the comparison to those inputs. An unreadable named log is an error. A successful read returns `0` regardless of what clients did.

Use `--format markdown` to produce a table with a column per client. Pipes and escape sequences in client names are quoted.

[Run the same scenario across clients](../../clientmatrix/README.md)

## Server inventory

List servers that have run through this copy of mcpsnoop. Inventory reads recordings, so a configured server with no recorded traffic is absent.

```bash
mcpsnoop inventory
mcpsnoop inventory --tools          # also count what each server last advertised
mcpsnoop inventory --format json    # for something else to read
```

The table groups stdio servers by recorded command and working directory, and HTTP servers by endpoint. Results are sorted by name for comparison across runs.

- **Labels.** Two labels on the same server share a row. [Tool baselines](../checks/BASELINES.md) use labels, so those same runs have separate baselines.
- **Redaction.** A scrubbed command is marked and kept separate from an unredacted one. The display quotes control characters and arguments containing spaces.
- **Tool counts.** The default scan reads the metadata envelope from each log. `--tools` also reads each server's newest log through a bounded window. Check the reason beside a missing count before concluding a server has no tools.
- **Coverage.** The header distinguishes empty and unreadable logs. Files outside the sessions directory are absent, and the earliest observed date depends on which logs you retained. Inventory does not scan the network or search client configuration files.
