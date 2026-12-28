<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/brand/lockup-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="assets/brand/lockup-light.svg">
  <img src="assets/brand/lockup-light.svg" alt="mcpsnoop" width="252">
</picture>

**Catch breaking changes in MCP servers.** Record a real client session once. Replay it against your next build in CI to spot changed tools, failed calls and slower responses without running the model again.

[Demo](#try-it-now) · [Quick start](#quick-start-with-your-own-server) · [GitHub Action](#the-github-action) · [Docs](docs/README.md)

<a id="the-problem"></a>

## What a replay catches

[Context7 MCP](https://github.com/upstash/context7/blob/master/packages/mcp/CHANGELOG.md#200) listed two tools in both releases. After the upgrade, clients that call `resolve-library-id` with just `libraryName` are missing a required argument.

```diff
- 1.0.33  libraryName
+ 2.0.0   libraryName, query
```

Both sessions passed `mcpsnoop check` with its default settings. Replaying the same recording with `mcpsnoop replay --exit-code` returned **0** on 1.0.33 and **1** on 2.0.0.

<details>
<summary>See the recorded diff and what was tested</summary>

We compared npm releases of `@upstash/context7-mcp` over stdio using `initialize`, `notifications/initialized` and `tools/list`. The example above summarizes the required fields. Here is the tools section of `mcpsnoop diff`.

```text
tools:
  added: query-docs
  removed: get-library-docs
  description changed: resolve-library-id
  input schema changed: resolve-library-id
```

We recorded discovery on 1.0.33 and sent no `tools/call` requests. These changes may be intentional in a major release. Check callers of `get-library-docs` against the new input schema before switching to `query-docs`.

</details>

## Try it now

Run a scripted session locally with Node.js and npm. No model, API key or MCP server required.

```bash
npx -y mcpsnoop demo
```

The last call fails on purpose. Once the demo ends, press `Enter`, then `G`, then `Enter` to inspect it. Use `x` to switch between request and response. Press `Ctrl+C` to exit.

![The mcpsnoop terminal shows a client session, tool calls and a failed request](docs/demo.gif)

## Quick start with your own server

### Install

Choose one of these commands to install `mcpsnoop`.

**npm**

```bash
npm install -g mcpsnoop
```

**Homebrew**

```bash
brew install mcpsnoop
```

**Go**

```bash
go install github.com/kerlenton/mcpsnoop/cmd/mcpsnoop@latest
```

You can also [download a prebuilt binary](https://github.com/kerlenton/mcpsnoop/releases).

### Record a session

Use a trusted test server with synthetic data. Captures can contain prompts, arguments, results and credentials. [Review the recording](docs/REDACTION.md) before sharing or committing it.

In your client's MCP config, put the server's usual command after `--`. This example assumes a local Node.js server.

```json
{
  "mcpServers": {
    "my-server": {
      "command": "mcpsnoop",
      "args": ["--", "node", "dist/index.js"]
    }
  }
}
```

Reconnect your client and exercise a workflow that should keep working. Run `mcpsnoop` in a terminal, select the session and press `y` to copy its log path. Save a reviewed, known-good test recording as `tests/mcp/session.jsonl`.

[Find a saved session](docs/POST_MORTEM.md) · [Use a published test server](docs/TRY_IT.md) · [Configure clients and HTTP](docs/USING.md)

<a id="inspect-replay-and-test"></a>

### Replay against the next build

Build the new server first. Replace `node dist/index.js` with its launch command. **Replay can repeat writes.** Use an isolated test environment.

```bash
mcpsnoop replay tests/mcp/session.jsonl --out replayed.jsonl --exit-code -- node dist/index.js
```

`replay --exit-code` compares the new run with the recording. It returns `1` when a tool disappears or changes, a call starts failing or goes unanswered, or a response gets significantly slower.

Run `mcpsnoop check replayed.jsonl` to inspect the new run on its own. By default it flags errors, invalid frames and protocol warnings. It can catch a call that failed in **both** runs.

## In CI

After checkout and build, add this step to your GitHub Actions job. Use a reviewed test recording committed to the repository.

```yaml
- uses: kerlenton/mcpsnoop@v0.32.0
  with:
    replay: tests/mcp/session.jsonl
    server: node dist/index.js
    upload-sarif: false
```

The action replays the session and checks the new capture. This example keeps code scanning uploads off. [Other CI systems](docs/CI.md#replay-a-recording-against-every-build) can run the same CLI commands.

## The GitHub Action

Already recorded a session earlier in the job? Use `session` to check it directly. This example uploads findings to GitHub code scanning. Grant the job `security-events: write` and `contents: read`, or disable the upload.

```yaml
- uses: kerlenton/mcpsnoop@v0.32.0
  with:
    session: artifacts/session.jsonl
    upload-sarif: true
```

Pin a full release tag from the [releases page](https://github.com/kerlenton/mcpsnoop/releases). The [Marketplace action](https://github.com/marketplace/actions/mcpsnoop) installs the matching binary by default.

<details>
<summary>Inputs, outputs and failure behavior</summary>

| Input | Purpose |
| --- | --- |
| `session` | Check a JSONL capture or directory relative to the repository root. Choose either `session` or `replay`. |
| `replay` | Replay a committed recording and check the resulting capture. |
| `server` | Command to start the stdio server. With `target`, optionally starts the HTTP server. |
| `target` | Streamable HTTP endpoint for replay. |
| `replay-args` | Extra replay flags such as `--read-only`. The action manages `--out`. |
| `fail-on` | Comma-separated check signals. Defaults to `error,invalid,warn`. |
| `args` | Extra check flags. The action manages `--format`. |
| `upload-sarif` | Upload results to code scanning. Defaults to `true`. |
| `category` | Code scanning category. Defaults to `mcpsnoop`. Vary it across matrix jobs. |
| `fail-on-findings` | Fail on gated findings. Defaults to `true`. A check that cannot run always fails the job. |
| `version` | Override the binary version. Defaults to the action's release tag. |
| `install` | Defaults to `true`. Set to `false` if the binary is already on PATH. |

Read `outcome` for the verdict (`passed`, `findings` or `error`). The `exit-code` output belongs to `mcpsnoop check` alone. It can be `0` even when replay detects a regression and the job fails. The `sarif` and `capture` outputs give the report and capture paths.

See [action.yml](action.yml) and the [CI guide](docs/CI.md) for details.

</details>

## How it works

mcpsnoop forwards JSON-RPC traffic between your client and server and saves a local JSONL trace. The terminal can inspect live traffic or reopen a saved session. Replay uses the client's recorded messages to drive another build.

[Architecture and storage](docs/HOW_IT_WORKS.md) · [Capture format](docs/CAPTURE_FORMAT.md) · [Go reference](https://pkg.go.dev/github.com/kerlenton/mcpsnoop)

<a id="agents"></a>

## Documentation

[Browse all guides and references](docs/README.md)

| Task | Guide |
| --- | --- |
| Turn a failed call into a regression test | [Debugging walkthrough](docs/DEBUGGING.md) |
| Inspect, filter, compare and export sessions | [Using mcpsnoop](docs/USING.md) |
| Configure checks, assertions, JUnit and SARIF | [CI guide](docs/CI.md) |
| Export traces and metrics | [OpenTelemetry and Prometheus](docs/OPENTELEMETRY.md) |
| Set up agent skills and plugins | [Agents](docs/AGENTS.md) |
| Explore tool definitions from 32 servers | [MCP server study](docs/servers-2026-12.md) |

## Privacy and security

Only wrap servers you trust. Keep production credentials and private captures out of source control. [Redaction](docs/REDACTION.md) is best effort. By default, replay refuses recordings made with redaction enabled. Prefer a fresh capture with synthetic values. For remote access, use SSH tunnelling or file transfer.

[Report a vulnerability](SECURITY.md) · [Contribute](CONTRIBUTING.md) · [MIT license](LICENSE)
