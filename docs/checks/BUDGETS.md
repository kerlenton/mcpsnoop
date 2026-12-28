# Assertions and budgets

Add assertions to `mcpsnoop check` to enforce what a session must do. Assertions are off by default. They run alongside the selected signals and return exit code `1` on failure.

[All guides](../README.md) · [CI guide](../CI.md) · [Timing](#latency-and-round-trips) · [Tool list](#tool-list-budgets)

## Required and forbidden tools

```bash
mcpsnoop check --expect-tool search --forbid-tool delete --max-duration 2s run.jsonl
```

The client must call `search` at least once, must never call `delete` and must complete each tool call within two seconds. Repeat either tool flag to name more tools.

## Latency and round trips

If `book_flight` spends 1.2 seconds on the server and 37 seconds waiting for input, `--max-duration 5s` fails. Use `--max-server-duration 5s` to measure the server's share alone.

| Flag | Measures | When evaluated |
| --- | --- | --- |
| `--max-duration` | Elapsed time including client and user delays | Completed calls |
| `--max-server-duration` | Time held by the server across linked requests | Completed calls |
| `--max-round-trips` | Number of requests in one operation | Includes operations in progress |

```bash
mcpsnoop check --max-server-duration 1s session.jsonl   # the server's share alone
mcpsnoop check --max-round-trips 2 session.jsonl        # how chatty a tool is
```

```
assertion failed: 1 tool call exceeded the 1s server budget (worst: tool "book_flight" held for 1.2s)
assertion failed: 1 tool call exceeded the 2 round trip budget (worst: tool "book_flight" took 3)
```

Press `i` for the breakdown or inspect `interactions` in JSON, HTML or text exports. The tool summary shows `TRIPS`. HAR puts server time under `wait` and client time under `blocked`.

The live store keeps totals as frames arrive. It can release older frames, so an individual hop breakdown may be partial. A task that settles outside its original request can also have an incomplete breakdown. Ambiguous retries stay separate. A single request has no per-hop breakdown.

## Tool list budgets

Limit the size of the definitions a client fetched with `tools/list`. These checks use compact JSON bytes. Actual model input depends on the client.

```bash
mcpsnoop check --max-tool-def-bytes 20000 --max-tools 40 --max-tool-desc-bytes 1024 session.jsonl
```

```
assertion failed: the tool list weighs 23812 bytes across 53 tools, over the 20000 byte budget; heaviest: "search" at 2911 bytes, "fetch" at 2204 bytes, "run" at 1998 bytes
assertion failed: the tool list advertises 53 tools, over the 40 tool budget
assertion failed: 3 tool descriptions exceed the description budget of 1024 bytes; largest: tool "search" at 2900 bytes
```

| Flag | Fails when |
|---|---|
| `--max-tool-def-bytes <n>` | the advertised tool definitions weigh more than `n` bytes in total |
| `--max-tools <n>` | the server advertises more than `n` tools |
| `--max-tool-desc-bytes <n>` | one or more advertised descriptions are longer than `n` bytes |

mcpsnoop measures all captured pages. If the listing stops early, the report describes the partial list. **A capture without a tool listing passes these budgets.** Make sure the fixture exercises discovery.

The total includes the entire definition, including icons and output schemas. [The tool summary](../sessions/INSPECTION.md#tool-definition-size) also reports `model_bytes` for the name, description and input schema. There is no budget for that subset.

Use `--bytes-per-token` to display a token estimate. The comparison still uses bytes.

```bash
mcpsnoop check --max-tool-def-bytes 20000 --bytes-per-token 4 session.jsonl
```

```
assertion failed: the tool list weighs 23812 bytes (about 5953 tokens) across 53 tools, over the 20000 byte budget (about 5000 tokens); heaviest: "search" at 2911 bytes (about 728 tokens), "fetch" at 2204 bytes (about 551 tokens), "run" at 1998 bytes (about 500 tokens)
```

[Report formats](REPORTS.md) include failed assertions.
