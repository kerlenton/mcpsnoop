<a id="trying-mcpsnoop-for-real"></a>

# Try a published MCP server

Use the Everything test server to see a real handshake and tool calls. For a local walkthrough that needs no client or model, [run the demo](../README.md#try-it-now).

[All guides](README.md) · [Setup](#setup) · [Watch](#watch-it-live) · [Clean up](#clean-up)

## Setup

Install [mcpsnoop](../README.md#install) and Node.js with npm. Make sure the client can find `mcpsnoop` and `npx`. Choose **one** setup below. Only launch packages you trust.

### Claude Code

```bash
claude mcp add everything -- mcpsnoop -- npx -y @modelcontextprotocol/server-everything
```

If you already have an entry called `everything`, use the existing-entry instructions below.

### A client with JSON configuration

Merge this entry into the existing `mcpServers` object. Use an absolute path for `command` if your desktop client has a different PATH. For a temporary setup without a global install, use `npx` as the command and prepend `"-y", "mcpsnoop"` to the arguments.

```json
{
  "mcpServers": {
    "everything": {
      "command": "mcpsnoop",
      "args": ["--", "npx", "-y", "@modelcontextprotocol/server-everything"]
    }
  }
}
```

### An existing entry

```bash
mcpsnoop wrap everything --dry-run
mcpsnoop wrap everything
```

The default client is Claude Desktop. mcpsnoop backs up `claude_desktop_config.json` with a `.mcpsnoop.bak` suffix, updates the selected entry and uses the binary's full path. Keys inside the edited entry may change order.

Use `--client claude-code`, `--client cursor` or `--client copilot` for other clients. Check `mcpsnoop help wrap` before using `--scope project`. Project scope does not create a backup. Shared entries use a bare command, so every contributor needs `mcpsnoop` on PATH.

## Watch it live

1. Run `mcpsnoop` in a terminal. Keep the default state directory for both processes.
2. Restart the client and start a new conversation. Look for a session with a handshake.
3. Ask the client to use the test server.

   > Use the everything MCP server to echo a short message, add 40 and 2, then run its long-running operation.

4. Open the session with `Enter` and filter with `/` followed by `method:tools/call`. Open a request and press `x` for its reply.

Expect quick replies for the first calls and progress notifications for the longer one. If you see only a handshake, make sure the client actually called a server tool.

## Clean up

If you used `wrap`, run `mcpsnoop unwrap everything` with the same client and scope. The backup is removed when the last entry is unwrapped. If you added a new test entry manually or with the client CLI, remove just that entry. Restart the client.

[Open the saved session](POST_MORTEM.md) · [Record your own server](../README.md#record-a-session)
