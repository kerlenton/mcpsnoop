<p align="center">
  <img src="assets/png/mcpsnoop-lockup.png" alt="mcpsnoop" width="440">
</p>

**Wireshark for MCP.** mcpsnoop sits between your AI client and your MCP server
and records every JSON-RPC frame they exchange, with no change to either side.
Watch it live in your terminal, fail CI on what it finds, or send it to your
tracing backend as OpenTelemetry spans.

[![CI](https://github.com/kerlenton/mcpsnoop/actions/workflows/ci.yml/badge.svg)](https://github.com/kerlenton/mcpsnoop/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/kerlenton/mcpsnoop.svg)](https://pkg.go.dev/github.com/kerlenton/mcpsnoop)
[![MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)
[![Marketplace](https://img.shields.io/badge/marketplace-mcpsnoop-blue?logo=github)](https://github.com/marketplace/actions/mcpsnoop)

## For agents

If you are an agent that has to debug, test or review an MCP server, install
the skill and follow it:

```bash
npx skills add kerlenton/mcpsnoop
```

Or keep these lines in `AGENTS.md` or `CLAUDE.md`:

```markdown
When an MCP server misbehaves, or has to be checked, use mcpsnoop (`npx -y mcpsnoop`).
Run `mcpsnoop --check -- <server command>`, piping the JSON-RPC requests into it.
Exit code 1 means findings, printed at the end. Read the frames with
`mcpsnoop export -T text`. Do not guess from logs.
```

In Claude Code the plugin brings the same skill:

```bash
claude plugin marketplace add kerlenton/mcpsnoop
claude plugin install mcpsnoop@mcpsnoop
```

In OpenCode the plugin goes further and records every local MCP server on its
own:

```json
{
  "plugin": ["file:///Users/you/mcpsnoop/plugins/opencode/index.js"]
}
```

<p align="center">
  <img src="docs/demo.gif" alt="mcpsnoop demo">
</p>

## The problem

The official [MCP Inspector](https://github.com/modelcontextprotocol/inspector)
connects as its own client, so it never sees what *your* client (Cursor, Claude
Code, Codex) actually sends your server. And anything that waits for a request
to arrive can't show the call the model never made, or made with the wrong
arguments. When a tool silently isn't called, capabilities don't line up, or a
call just hangs, you're left digging through logs and guessing.

**mcpsnoop sits in the real data path instead.** Wrap your server command with
it and watch every JSON-RPC frame live, as your real client and server talk.

## In CI

This page is also the listing for the [mcpsnoop GitHub Action](https://github.com/marketplace/actions/mcpsnoop),
so here is the whole of it. It checks a captured session, files every finding as
a code scanning alert, and fails the job on what you gated on.

```yaml
permissions:
  security-events: write
  contents: read

steps:
  - uses: kerlenton/mcpsnoop@v0.31.0
    with:
      session: artifacts/session.jsonl
```

No capture to hand? Record one session with your own client once, commit it,
and let the action replay it against every build. No model and no API key run
in CI. The replay is checked like any capture, and the job also fails when the
server got worse than in the recording. A server reached over Streamable HTTP
gets `target` with its endpoint, and a recording replays over either transport.

```yaml
steps:
  - uses: kerlenton/mcpsnoop@v0.31.0
    with:
      replay: tests/mcp/claude-code-session.jsonl
      server: node dist/index.js
```

Pin whichever release you want. The newest is on the
[releases page](https://github.com/kerlenton/mcpsnoop/releases). Every input and
output is in [The GitHub Action](#the-github-action) further down, and every
signal the check can fail on is in [docs/CI.md](docs/CI.md).

## OpenTelemetry

MCP revision 2026-07-28 deprecates protocol-level Logging and tells
implementations to move to `stderr` on stdio, or to OpenTelemetry for structured
observability. mcpsnoop covers both without touching the client or the server.
A stdio server's `stderr` lines show up in the stream beside its frames, and
every request becomes a span that follows the
[OpenTelemetry semantic conventions for MCP](https://github.com/open-telemetry/semantic-conventions-genai/tree/main/model/mcp).

```bash
mcpsnoop export -T otlp -o trace.json   # spans from a capture
mcpsnoop --otlp-endpoint http://localhost:4318/v1/traces -- node build/index.js   # spans as calls complete
```

A tool call arrives as a span named `tools/call search`, carrying
`mcp.method.name`, `gen_ai.tool.name` and `error.type`, so it lands in a
dashboard built for MCP rather than one built for mcpsnoop. Live tool metrics for
Prometheus are one flag away. Both are in
[docs/OPENTELEMETRY.md](docs/OPENTELEMETRY.md).

## Quick start

See it right away, with nothing to set up.

```bash
mcpsnoop demo
```

To use it for real, wrap your server in your client's MCP config.

```json
{
  "mcpServers": {
    "my-server": {
      "command": "mcpsnoop",
      "args": ["--", "node", "build/index.js"]
    }
  }
}
```

Everything after `--` is the command that normally launches your server. Swap in
whatever you already use, like `python server.py`, `npx -y @scope/server`, or a
compiled binary.

On Claude Desktop you don't have to make that edit by hand.

```bash
mcpsnoop wrap my-server     # route my-server through mcpsnoop
mcpsnoop unwrap my-server   # put it back
```

`wrap` finds `claude_desktop_config.json`, copies it to
`claude_desktop_config.json.mcpsnoop.bak` the first time, and rewrites only that
one server's entry, so your formatting and every other server are left alone.
Inside the rewritten entry the keys come back in alphabetical order. `unwrap`
restores the file, and removes the backup once no server is wrapped any more.
Restart Claude Desktop after either, since MCP servers are launched once at
startup.

Claude Code, Cursor and GitHub Copilot take the same command with `--client`, and
`--scope project` edits the config inside the project instead of the one in your
home directory.

```bash
mcpsnoop wrap my-server --client claude-code   # ~/.claude.json
mcpsnoop wrap my-server --client cursor        # ~/.cursor/mcp.json
mcpsnoop wrap my-server --client copilot       # ~/.copilot/mcp-config.json
mcpsnoop wrap my-server --client claude-code --scope project   # .mcp.json, run it from the project root
```

A project config is read on every machine that checks it out, so the entry there
names `mcpsnoop` with no path and each machine has to find it on its own PATH.
No backup is taken beside it, since version control holds the original.

## The OpenCode plugin

In OpenCode nothing has to be edited. The plugin in
[`plugins/opencode`](plugins/opencode) starts every local stdio MCP server of
the configuration through mcpsnoop, so every session is recorded from the first
one on, and `mcpsnoop` with no arguments lists them beside the sessions of every
other client. One file, no dependencies, and it leaves a server alone that
already starts with mcpsnoop.

```json
{
  "plugin": ["file:///Users/you/mcpsnoop/plugins/opencode/index.js"]
}
```

OpenCode takes a plugin from a local path or from npm, so until the plugin is
published it needs a checkout. `MCPSNOOP_OPENCODE=off` leaves the servers as
written for one run, and `MCPSNOOP_BIN` names the binary when it is not on PATH.
Without mcpsnoop installed the servers start unwrapped and the plugin says so
once, on stderr.

Then use your client as usual and open the UI.

```bash
mcpsnoop
```

No flags, no socket paths, no startup order to remember. The shim and the UI find
each other on their own, and the UI backfills past sessions from disk.

For a streamable-HTTP server, run mcpsnoop as a reverse proxy.

```bash
mcpsnoop http --target http://localhost:3000/mcp --listen :7000
```

The HTTP status of every response shows in the stream, so a response that carries
no JSON-RPC message of its own is still a visible frame rather than nothing. That
covers the 401 challenge, the 403 on a rejected Origin, the 202 that acknowledges
a notification, and the 502 when the target cannot be reached at all. A 401's
`WWW-Authenticate` header is kept verbatim and shown in the inspector, since it
names the auth scheme and the resource metadata to go to next. Filter by status
with `status:401` in the TUI, or by any failure with `status:err`. A 4xx or 5xx
counts as an error, so a default `mcpsnoop check` run fails on it, and the call it
answered reads as failed rather than as one still waiting.

No server of your own? [Try it for real](docs/TRY_IT.md) against a published
test server, driven by your own client. To inspect a session after it happened,
see [review past sessions from logs](docs/POST_MORTEM.md).

## Install

### npm

No Go toolchain needed. Most MCP servers are written in Node or Python, so this
is the shortest way in.

```bash
npx mcpsnoop -- node build/index.js
```

The npm package ships no code of its own. Six platform packages each carry one
build, and npm installs the single one that matches your machine, so there is
nothing to download at install time and nothing to unblock in a proxy. To keep it
around rather than fetching it each run, `npm i -g mcpsnoop`.

### Homebrew

```bash
brew install mcpsnoop
```

### Go

```bash
go install github.com/kerlenton/mcpsnoop/cmd/mcpsnoop@latest
```

Prebuilt binaries for every platform are on the [Releases](https://github.com/kerlenton/mcpsnoop/releases) page.

mcpsnoop ships completions for bash, zsh, fish, and PowerShell. Run
`mcpsnoop completion <shell> --help` for the setup steps, which cover enabling
completion and the install path for your OS.

## Commands

| Command | What it does |
|---|---|
| `mcpsnoop -- <server>` | wrap a stdio server as a transparent shim |
| `mcpsnoop` | open the live TUI |
| `mcpsnoop --metrics-listen <addr>` | run a headless hub and expose live Prometheus metrics |
| `mcpsnoop http --target <url>` | proxy a streamable-HTTP server |
| `mcpsnoop export` | render a session to json, html, text, har, or otlp |
| `mcpsnoop check` | fail CI on errors, invalid frames, warnings such as a tool result breaking its own outputSchema, routing mismatches, hung calls, late results, calls that may have run twice, tool drift, annotations that loosened or say nothing, descriptions that steer the model, text in a result that addresses it, a call past what its client waits, a server behind the current protocol revision, or a latency or context budget |
| `mcpsnoop baseline` | inspect, accept, or reset trusted tool definitions |
| `mcpsnoop diff` | compare tools and calls across two captured sessions |
| `mcpsnoop open` | open a saved session in the TUI |
| `mcpsnoop mock <session>` | serve a captured session back as a stdio MCP server |
| `mcpsnoop replay <session> -- <server>` | drive a server, over stdio or Streamable HTTP, with the client side of a recorded session, and compare the result with the recording |
| `mcpsnoop inventory` | list every server that has run through mcpsnoop on this machine |
| `mcpsnoop stats` | fold every stored capture into one row per server and tool |
| `mcpsnoop clients` | show what each MCP client actually did on the wire, by name and version |
| `mcpsnoop prune` | delete saved session logs older than a cutoff |
| `mcpsnoop wrap <server>` | route one of a client's MCP servers through mcpsnoop: Claude Desktop by default, or Claude Code, Cursor or GitHub Copilot with `--client` |
| `mcpsnoop unwrap <server>` | put that server's entry back the way it was |
| `mcpsnoop remote <user@host>` | print the SSH tunnel command |
| `mcpsnoop demo` | play a scripted session |

Run `mcpsnoop help` for the full list, or `mcpsnoop help <command>` for the flags of one.

## How it compares

Each of these answers a different question, and where a tool sits decides which
questions it can answer.

| Tool | Where it sits | What it is for |
|---|---|---|
| [MCP Inspector](https://github.com/modelcontextprotocol/inspector) | its own client, connected to your server | trying a server by hand, in a browser or from a scriptable CLI |
| [Snyk Agent Scan](https://github.com/snyk/agent-scan) | its own client, launching or connecting to the servers in your configs to read their tools | scanning agents, MCP servers and skills on your machine for prompt injection and vulnerabilities |
| [MCP Observatory](https://github.com/KryptosAI/mcp-observatory) | its own client, launching your server to test, record and verify it | security and regression testing in CI, with attack simulation, schema drift, and record, replay and verify |
| [mcprec](https://github.com/erphq/mcprec) | on the wire, between client and server | recording a session once and replaying it as a test fixture without the network |
| mcpsnoop | on the wire, between client and server | watching what your real client and server say, replaying a real client's session against each build, failing CI on it, and exporting it as OpenTelemetry |

A tool that is its own client sees the calls it makes, not the ones your client
makes, so it cannot show the call your model never made or made with the wrong
arguments. A scanner reads a definition before you trust it. mcpsnoop watches
what happens once you have, including whether the definition changes later.

## How it works

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/architecture-dark.svg">
    <img alt="mcpsnoop sits in the pipe between your AI client and your MCP servers, copying every JSON-RPC frame to a live terminal UI" src="assets/architecture-light.svg" width="760">
  </picture>
</p>

mcpsnoop is two roles in one binary. `mcpsnoop -- <server>` is the transparent
shim your client spawns, forwarding bytes verbatim while shipping a copy of every
frame to the hub. `mcpsnoop` with no arguments is that hub and its live TUI. They
pair through a well-known socket and on-disk logs, so neither has to start first.

Because it sits in the actual pipe, not off to the side like the Inspector, it
sees exactly what your real client and server say to each other, whatever the
server is written in. What bounds its memory and its disk is in
[docs/HOW_IT_WORKS.md](docs/HOW_IT_WORKS.md).

## The GitHub Action

Everything below is what the action does for you. It installs mcpsnoop, checks
the capture, files the findings in the Security tab, and fails the job on what
you gated on.

```yaml
permissions:
  security-events: write
  contents: read

steps:
  - uses: kerlenton/mcpsnoop@v0.31.0
    with:
      session: artifacts/session.jsonl
```

Pin a release, whichever one you want. The newest is on the
[releases page](https://github.com/kerlenton/mcpsnoop/releases). There is no
floating `v1`, deliberately. The pinned release is also the binary the action
installs, so the two can never disagree and there is no version default to go
stale.

| Input | |
|---|---|
| `session` | the `.jsonl` capture to check, or a directory of them, relative to the repository root. Give this or `replay` |
| `replay` | a committed recording to replay against `server` or `target`, which then has its capture checked and fails the job on a regression too |
| `server` | the command that starts the server under test, quoted as on a command line. Required with `replay` for a stdio server. With `target` it starts an HTTP server first, and can be left out when one is already running |
| `target` | the Streamable HTTP endpoint to replay against, such as `http://localhost:3000/mcp`. A credential goes in `replay-args` as `--header`, and the step log shows its value hidden |
| `replay-args` | any other `replay` flags, such as `--read-only`. `--out` is refused, since the action decides where the capture goes |
| `fail-on` | as `--fail-on`, defaulting to what the CLI defaults to |
| `args` | any other `check` flags, quoted as on a command line. `--format` is refused, since the action reads the report |
| `upload-sarif` | send the report to code scanning. `true` |
| `category` | the code scanning namespace. `mcpsnoop`. Vary it per leg of a matrix, or the legs overwrite each other |
| `fail-on-findings` | fail the job on a finding. `true`. Set `false` to file the alerts and let code scanning's required check decide |
| `version` | which mcpsnoop to install. Defaults to the release you pinned |
| `install` | `false` when mcpsnoop is already on PATH, which is the way in on a platform no release is built for |

Outputs are `outcome`, `sarif`, `exit-code` and `capture`, the path of the
capture that was checked, which with `replay` is the one the replay wrote and
worth keeping as an artifact. `outcome` is `passed`,
`findings`, or `error`, and the third is worth handling separately. It means
nothing was checked, which is not the same as nothing being found. **A run that
could not check fails the job whatever `fail-on-findings` says**, because a
pipeline that goes green having verified nothing is worse than one that fails.

The job needs `security-events: write`, or the upload answers 403. Set
`upload-sarif: false` in a repository without code scanning. Running the same
check without the action, the signals it can fail on and the exit codes are in
[docs/CI.md](docs/CI.md).

## Documentation

| Page | What is in it |
|---|---|
| [What an MCP server sends before its first call](docs/servers-2026-12.md) | 32 popular MCP servers and the newest release of 22 of them, measured: what the tool list weighs and where the bytes sit, how to ask for fewer tools, what a missing hint costs in three clients, and what the audit found in mcpsnoop itself |
| [Checking sessions in CI](docs/CI.md) | replaying a recording against every build, every signal `check` can fail on, exit codes, assertions, JUnit, SARIF and JSON reports, comparing two sessions, and wiring it up without the action |
| [OpenTelemetry and Prometheus](docs/OPENTELEMETRY.md) | the spans and what they carry, streaming them to a collector, and live tool metrics |
| [Using mcpsnoop](docs/USING.md) | keys, filtering, export formats, replay, what a server asked your user for, cost in context, stats across captures, what each client actually sends, the server inventory, remote machines and the config file |
| [Redaction](docs/REDACTION.md) | scrubbing secrets, during capture or from a capture you already have |
| [How it works](docs/HOW_IT_WORKS.md) | memory bounds, the history limit, and pruning old logs |
| [Try it for real](docs/TRY_IT.md) | a published test server, driven by your own client |
| [Review past sessions](docs/POST_MORTEM.md) | where session logs live and how to open one after the fact |
| [The capture format](docs/CAPTURE_FORMAT.md) | what each line of a session log holds and what will never change about it, with a JSON Schema for tools that read captures |

## Security

mcpsnoop runs the server command you wrap, so only wrap servers you trust, and
run untrusted ones in a container. It never executes anything you didn't put in
your client config.

For remote workflows, use SSH tunnelling or SSH file transfer so transport auth,
encryption, host verification, key rotation, and audit policy stay in your
existing SSH setup.

### What a capture can do to your terminal

A capture is data the other side chose. Frames and stderr lines can carry
terminal escape sequences, and a terminal acts on whatever it is handed, which
runs from a scrambled display through OSC 52 writing your system clipboard.
mcpsnoop keeps only the colour sequences it generates itself and drops every
other escape before a frame reaches your terminal. Table cells quote control
characters so you can see they were there, the inspector spells them out in
full, and the clipboard copy carries the escaped form, so nothing is hidden
from you and nothing runs.

### What a capture holds

Captured frames can include prompts, tool arguments, credentials, and tool
results. [docs/REDACTION.md](docs/REDACTION.md) covers scrubbing them, while you
capture or afterwards. To report a vulnerability, see [SECURITY.md](SECURITY.md).

## Contributing

Issues and pull requests are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md) for
the details.

## License

[MIT](LICENSE)
