# Review past sessions from logs

Run `mcpsnoop`, select a session and press `y` to copy the log path. Use `mcpsnoop open` to view the newest recording directly.

[All guides](README.md) · [Paths](#where-session-logs-live) · [Inspect](#review-the-captured-stream) · [Custom path](#capture-to-a-known-file)

## Where session logs live

Each saved session normally has its own [JSONL file](CAPTURE_FORMAT.md). The first applicable location wins.

1. With `--trace-file`, use the exact path you supplied.
2. If `MCPSNOOP_HOME` is set, look in `$MCPSNOOP_HOME/sessions/`.
3. Otherwise, if `XDG_STATE_HOME` is set, look in `$XDG_STATE_HOME/mcpsnoop/sessions/`.
4. The default directory is `~/.local/state/mcpsnoop/sessions/`.

In the last three cases, the filename is `<session-id>.jsonl`.

## Open a past session

```bash
mcpsnoop open
mcpsnoop open server.py-48213-7f3a1c9e2b04
mcpsnoop open ./session.jsonl
```

The live view loads the newest 100 sessions by default. Use `/` to filter session names, `:` to jump by name or `open` with a path for older files. Use `mcpsnoop open -` to [read a log over SSH](sessions/CONNECTIONS.md#post-mortem).

## Review the captured stream

1. Press `Enter` to open the session and `/` to filter by `status:error`.
2. Press `Enter` on a frame. Search its JSON with `/` or press `x` to see its pair.
3. Press `y` to copy a frame. Review it for private data before pasting elsewhere.

[All filters and shortcuts](USING.md#filtering-the-stream) · [Trace a failing call](DEBUGGING.md)

## Capture to a known file

```bash
mcpsnoop --trace-file ./mcpsnoop-session.jsonl -- node dist/index.js
```

Use a **fresh filename for every run**. The wrapper appends to existing files. `check` reads every session in a file, while `export` selects the first.

The session still appears live, but a file outside the sessions directory will not appear automatically at the next start. Open it by path.

## What to include in a bug report

Share the client and server versions, the transport, a sanitized launch command and the filter that exposed the failure. Include only the smallest [reviewed excerpt](REDACTION.md#scrub-a-capture-you-already-have). Keep full recordings private.

[Storage and cleanup](HOW_IT_WORKS.md#memory-and-storage-limits) · [Report a bug](../CONTRIBUTING.md#reporting-bugs-and-proposing-features)
