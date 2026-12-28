# mcpsnoop

**Catch breaking changes in MCP servers.** Record a session with a real client and replay it against your next build. The npm package runs the same Go binary as the standalone release.

## Try it now

```bash
npx -y mcpsnoop demo
```

The scripted demo needs no API key or model. Press `Enter`, `G` and `Enter` to inspect the intentional failure. Use `x` to switch between the request and reply.

## Record and replay

Install the CLI if you use it regularly.

```bash
npm install -g mcpsnoop
```

[Wrap your server in the MCP client](https://github.com/kerlenton/mcpsnoop#record-a-session). Run `mcpsnoop` in a terminal and press `y` on the session to copy its log path.

Review the recording before saving it as `tests/mcp/session.jsonl`. Use synthetic data and an isolated test server. Replay can repeat writes.

```bash
mcpsnoop replay tests/mcp/session.jsonl --out replayed.jsonl --exit-code -- node dist/index.js
```

A regression returns exit code `1`. Check the new session independently with `mcpsnoop check replayed.jsonl`.

## What this package is

npm selects one of six optional `@mcpsnoop` packages for macOS, Linux or Windows on x64 or arm64. The launcher needs no Go toolchain or postinstall download and works with `--ignore-scripts`.

## Documentation

[All guides](https://github.com/kerlenton/mcpsnoop/tree/main/docs) · [Streamable HTTP](https://github.com/kerlenton/mcpsnoop/blob/main/docs/sessions/CONNECTIONS.md) · [CI](https://github.com/kerlenton/mcpsnoop/blob/main/docs/CI.md) · [Other install options](https://github.com/kerlenton/mcpsnoop#install) · [MIT](https://github.com/kerlenton/mcpsnoop/blob/main/LICENSE)
