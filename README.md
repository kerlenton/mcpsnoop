<p align="center">
  <img src="assets/png/mcpsnoop-lockup.png" alt="mcpsnoop" width="440">
</p>

**Wireshark for MCP.** mcpsnoop sits between your AI client and your MCP server and records every JSON-RPC frame they exchange, with no change to either side. See what your client actually sends, debug the call that fails, replay a real session against every build, fail CI on what you find, or send it to your tracing backend as OpenTelemetry spans.

[![CI](https://github.com/kerlenton/mcpsnoop/actions/workflows/ci.yml/badge.svg)](https://github.com/kerlenton/mcpsnoop/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/kerlenton/mcpsnoop.svg)](https://pkg.go.dev/github.com/kerlenton/mcpsnoop)
[![MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)
[![Marketplace](https://img.shields.io/badge/marketplace-mcpsnoop-blue?logo=github)](https://github.com/marketplace/actions/mcpsnoop)

## Try it now

```bash
npx -y mcpsnoop demo
```

It plays a scripted session into the terminal UI: a client connects, the server's tools appear, calls go through, and one fails. No MCP server, model or API key is involved, and nothing lands among your own sessions. When it ends, press `enter` to open the session, `G` to reach its last call, `enter` again to read the failed call, and `x` to jump between its request and its response. `?` lists the keys, and `ctrl+c` leaves.

![mcpsnoop demo](docs/demo.gif)

## The problem

The official [MCP Inspector](https://github.com/modelcontextprotocol/inspector) connects as its own client, so it never sees what *your* client (Cursor, Claude Code, Codex) actually sends your server. And anything that waits for a request to arrive can't show the call the model never made, or made with the wrong arguments. When a tool silently isn't called, capabilities don't line up, or a call just hangs, you're left digging through logs and guessing.

**mcpsnoop sits in the real data path instead.** Wrap your server command with it and watch every JSON-RPC frame live, as your real client and server talk.

## Quick start with your own server

Wrap the server in your client's MCP config. Everything after `--` is the command that launches it today, be it `python server.py`, `npx -y @scope/server` or a compiled binary.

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

Then use your client as usual and open the live view. No flags, no socket paths, no startup order to remember: the shim and the view find each other on their own, and the view backfills past sessions from disk.

```bash
mcpsnoop
```

Or let mcpsnoop edit the config for you. Claude Desktop is the default, and Claude Code, Cursor and GitHub Copilot take `--client`. `--scope project` edits the config inside the project instead of the one in your home directory.

```bash
mcpsnoop wrap my-server                            # route my-server through mcpsnoop
mcpsnoop unwrap my-server                          # put it back
mcpsnoop wrap my-server --client claude-code       # ~/.claude.json
mcpsnoop wrap my-server --client cursor            # ~/.cursor/mcp.json
mcpsnoop wrap my-server --client copilot           # ~/.copilot/mcp-config.json
mcpsnoop wrap my-server --client claude-code --scope project   # .mcp.json, run it from the project root
```

A server you reach over Streamable HTTP is a reverse proxy instead.

```bash
mcpsnoop http --target http://localhost:3000/mcp --listen :7000
```

No server of your own? [Try it for real](docs/TRY_IT.md) against a published test server, driven by your own client.

### Install

```bash
npx mcpsnoop -- node build/index.js                 # npm, no Go toolchain needed
brew install mcpsnoop                               # Homebrew
go install github.com/kerlenton/mcpsnoop/cmd/mcpsnoop@latest
```

The npm package ships no code of its own: six platform packages each carry one build, and npm installs the one that matches your machine, so there is nothing to download at install time and nothing to unblock in a proxy. `npm i -g mcpsnoop` keeps it around. Prebuilt binaries for every platform are on the [releases page](https://github.com/kerlenton/mcpsnoop/releases), and `mcpsnoop completion <shell> --help` has the setup steps for bash, zsh, fish and PowerShell.

## Inspect, replay and test

Everything below works on a capture, live or saved.

| To | |
|---|---|
| read a frame and the verdict on it, in the bytes as sent | `enter` on it in the view |
| see what the tool list costs in context | `s` in the view, or `mcpsnoop check --max-tool-def-bytes 25000 capture.jsonl` |
| take a session out | `mcpsnoop export -T text\|json\|html\|har\|otlp capture.jsonl` |
| drive a server with a real client's session | `mcpsnoop replay capture.jsonl -- node build/index.js` |
| fail on errors, invalid frames and protocol warnings | `mcpsnoop check capture.jsonl` |
| compare two sessions | `mcpsnoop diff before.jsonl after.jsonl --exit-code` |

A replay sends the client's side of a recording to the server and compares what came back with the recording. A tool removed or changed, a call that fails or goes unanswered, or one that got notably slower is a regression. No model and no API key run. [Using mcpsnoop](docs/USING.md) has the keys, the filters, replay, and what each command does, and [From a failing call to a regression test](docs/DEBUGGING.md) walks the whole path: capture, find the call, cut it down, redact it, and turn it into the test.

Every request also becomes a span that follows the [OpenTelemetry semantic conventions for MCP](https://github.com/open-telemetry/semantic-conventions-genai/tree/main/model/mcp), and live tool metrics for Prometheus are one flag away. Both are in [docs/OPENTELEMETRY.md](docs/OPENTELEMETRY.md).

```bash
mcpsnoop export -T otlp -o trace.json                                              # spans from a capture
mcpsnoop --otlp-endpoint http://localhost:4318/v1/traces -- node build/index.js    # spans as calls complete
```

## In CI

This page is also the listing for the [mcpsnoop GitHub Action](https://github.com/marketplace/actions/mcpsnoop), so here is the whole of it. It checks a captured session, files every finding as a code scanning alert, and fails the job on what you gated on.

```yaml
permissions:
  security-events: write
  contents: read

steps:
  - uses: kerlenton/mcpsnoop@v0.32.0
    with:
      session: artifacts/session.jsonl
```

No capture to hand? Record one session with your own client once, commit it, and let the action replay it against every build. The replay is checked like any capture, and the job also fails when the server got worse than in the recording. A server reached over Streamable HTTP gets `target` with its endpoint, and a recording replays over either transport.

```yaml
steps:
  - uses: kerlenton/mcpsnoop@v0.32.0
    with:
      replay: tests/mcp/claude-code-session.jsonl
      server: node dist/index.js
```

Pin whichever release you want. The newest is on the [releases page](https://github.com/kerlenton/mcpsnoop/releases). Every input and output is in [The GitHub Action](#the-github-action) further down, and every signal the check can fail on is in [docs/CI.md](docs/CI.md).

## Agents

An agent that has to debug, test or review an MCP server can drive mcpsnoop itself, and get a verdict and an exit code without a terminal.

```bash
npx skills add kerlenton/mcpsnoop
```

Claude Code gets the same skill as a plugin, and OpenCode has a plugin that records every local MCP server on its own. The skill, both plugins and a few lines to keep in `AGENTS.md` or `CLAUDE.md` are in [docs/AGENTS.md](docs/AGENTS.md).

## How it compares

Each of these answers a different question, and where a tool sits decides which questions it can answer.

| Tool | Where it sits | What it is for |
|---|---|---|
| [MCP Inspector](https://github.com/modelcontextprotocol/inspector) | its own client, connected to your server | trying a server by hand, in a browser or from a scriptable CLI |
| [Snyk Agent Scan](https://github.com/snyk/agent-scan) | its own client, launching or connecting to the servers in your configs to read their tools | scanning agents, MCP servers and skills on your machine for prompt injection and vulnerabilities |
| [MCP Observatory](https://github.com/KryptosAI/mcp-observatory) | its own client, launching your server to test, record and verify it | security and regression testing in CI, with attack simulation, schema drift, and record, replay and verify |
| [mcprec](https://github.com/erphq/mcprec) | on the wire, between client and server | recording a session once and replaying it as a test fixture without the network |
| mcpsnoop | on the wire, between client and server | watching what your real client and server say, replaying a real client's session against each build, failing CI on it, and exporting it as OpenTelemetry |

A tool that is its own client sees the calls it makes, not the ones your client makes, so it cannot show the call your model never made or made with the wrong arguments. A scanner reads a definition before you trust it. mcpsnoop watches what happens once you have, including whether the definition changes later.

## How it works

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/architecture-dark.svg">
      <img alt="mcpsnoop sits in the pipe between your AI client and your MCP servers, copying every JSON-RPC frame to a live terminal UI" src="assets/architecture-light.svg" width="760">
  </picture>
</p>

mcpsnoop is two roles in one binary. `mcpsnoop -- <server>` is the transparent shim your client spawns, forwarding bytes verbatim while shipping a copy of every frame to the hub. `mcpsnoop` with no arguments is that hub and its live view. They pair through a well-known socket and on-disk logs, so neither has to start first. Each session is saved as a JSONL capture, one file per run, under your state directory, and every command above reads those. What bounds its memory and its disk is in [docs/HOW_IT_WORKS.md](docs/HOW_IT_WORKS.md), and where the logs are is in [Review past sessions](docs/POST_MORTEM.md).

## The GitHub Action

Everything below is what the action does for you. It installs mcpsnoop, checks the capture, files the findings in the Security tab, and fails the job on what you gated on.

```yaml
permissions:
  security-events: write
  contents: read

steps:
  - uses: kerlenton/mcpsnoop@v0.32.0
    with:
      session: artifacts/session.jsonl
```

Pin a release, whichever one you want. The newest is on the [releases page](https://github.com/kerlenton/mcpsnoop/releases). There is no floating `v1`, deliberately. The pinned release is also the binary the action installs, so the two can never disagree and there is no version default to go stale.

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

Outputs are `outcome`, `sarif`, `exit-code` and `capture`, the path of the capture that was checked, which with `replay` is the one the replay wrote and worth keeping as an artifact. `outcome` is `passed`, `findings`, or `error`, and the third is worth handling separately. It means nothing was checked, which is not the same as nothing being found. **A run that could not check fails the job whatever `fail-on-findings` says**, because a pipeline that goes green having verified nothing is worse than one that fails.

The job needs `security-events: write`, or the upload answers 403. Set `upload-sarif: false` in a repository without code scanning. Running the same check without the action, the signals it can fail on and the exit codes are in [docs/CI.md](docs/CI.md).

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

## Privacy and security

mcpsnoop runs the server command you wrap, so only wrap servers you trust, and run untrusted ones in a container. It never executes anything you didn't put in your client config, and it opens no connection of its own: the ones it uses are the ones your configuration names, the server's command, an `--otlp-endpoint` or a `--target`.

For remote workflows, use SSH tunnelling or SSH file transfer so transport auth, encryption, host verification, key rotation, and audit policy stay in your existing SSH setup.

### What a capture holds

Captured frames can include prompts, tool arguments, credentials, and tool results, and a session log records what the client and the server sent with nothing held back. `Authorization` is never recorded on HTTP. [docs/REDACTION.md](docs/REDACTION.md) covers scrubbing the rest, while you capture or afterwards, and a recording made with redaction on is refused by `replay` unless you say otherwise. Read a capture before you commit it. To report a vulnerability, see [SECURITY.md](SECURITY.md).

### What a capture can do to your terminal

A capture is data the other side chose. Frames and stderr lines can carry terminal escape sequences, and a terminal acts on whatever it is handed, which runs from a scrambled display through OSC 52 writing your system clipboard. mcpsnoop keeps only the colour sequences it generates itself and drops every other escape before a frame reaches your terminal. Table cells quote control characters so you can see they were there, the inspector spells them out in full, and the clipboard copy carries the escaped form, so nothing is hidden from you and nothing runs.

## Contributing

Issues and pull requests are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md) for the details.

## License

[MIT](LICENSE)
