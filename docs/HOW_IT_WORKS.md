# How it works

The client starts `mcpsnoop -- <server>`. The wrapper forwards stdio traffic, records a local trace and sends a copy to the live hub. Start the wrapper or the terminal view first. For [HTTP](sessions/CONNECTIONS.md), the client connects to a reverse proxy.

[All guides](README.md) · [Record a session](../README.md#record-a-session) · [Storage](POST_MORTEM.md) · [Capture format](CAPTURE_FORMAT.md)

<details>
<summary>How frames reach the live terminal view</summary>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="../assets/architecture-dark.svg">
    <img alt="mcpsnoop sits in the pipe between your AI client and your MCP servers, copying every JSON-RPC frame to a live terminal UI" src="../assets/architecture-light.svg" width="760">
  </picture>
</p>

</details>

## Memory and storage limits

| Resource | Default limit | What happens at the limit |
| --- | --- | --- |
| History on startup | 100 sessions | Older files remain on disk. Use `--history-limit N` or `0` for all sessions. |
| Frame bodies per live session | 64 MiB | Oldest bodies are released first. Rows and verdicts remain visible. |
| Frames per live session | 200,000 | Older rows leave the view. Running totals still include their calls. |

The footer counts frames available only on disk. The inspector marks released bodies. Replay with `r` requires the original parameters.

`open`, `check`, `export` and `diff` read full logs. A terminal export also reads the file. Allow enough memory for large traces.

### Remove old sessions

`prune` runs only when requested. Start with a dry run.

```bash
mcpsnoop prune --older-than 30d --dry-run   # list what would go, remove nothing
mcpsnoop prune --older-than 30d             # delete after confirming
mcpsnoop prune --older-than 72h --yes       # skip the prompt in a script
```

`--older-than` is required (there is no default that would delete anything) and
accepts a day count like `30d` or a Go duration like `72h`. Tool baselines are
left alone, since a baseline is keyed by server label rather than by session.
