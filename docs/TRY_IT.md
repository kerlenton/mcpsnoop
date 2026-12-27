# Trying mcpsnoop for real

You don't need to write a server. Wrap a **published** one with `mcpsnoop` and
drive it with your own client. The `everything` test server works best. Its tools
have no local equivalent, so the client has to call them over MCP. A filesystem
server is a poorer choice, because clients like Claude or Cursor often use their
own native file tools and you would see only the handshake.

## Setup

Put mcpsnoop on your PATH.

```bash
npm i -g mcpsnoop
```

Or `go install github.com/kerlenton/mcpsnoop/cmd/mcpsnoop@latest` if you have a
Go toolchain, or `brew install mcpsnoop`.

Wrap the server with mcpsnoop in your client. For Claude Code, one command does
it.

```bash
claude mcp add everything -- mcpsnoop -- npx -y @modelcontextprotocol/server-everything
```

Nothing here needs mcpsnoop installed globally. `npx mcpsnoop -- <server>` works
the same way, which is worth knowing when you paste a wrap into someone else's
setup instructions.

For Claude Desktop, add the server to your `claude_desktop_config.json` as usual,
then let mcpsnoop make the same wrap for you.

```bash
mcpsnoop wrap everything
```

That backs the config up to `claude_desktop_config.json.mcpsnoop.bak` and
rewrites only the `everything` entry, into this.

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

`command` gets the full path to the mcpsnoop binary rather than the bare name
above, because Claude Desktop launches servers with the desktop session's PATH,
which usually does not include `~/go/bin`. Editing the file by hand works just as
well. When you're done, `mcpsnoop unwrap everything` puts it back, and removes the
backup once no server is wrapped any more. Restart Claude Desktop after either,
since MCP servers are launched once at startup.

Inside a rewritten entry the keys come back in alphabetical order, and every other
byte of the file is left as it was. `mcpsnoop help wrap` describes both.

Add the server to Claude Code, Cursor or GitHub Copilot the same way and name
the client: `mcpsnoop wrap everything --client claude-code`. `--scope project`
edits the `.mcp.json` a team shares, or `.cursor/mcp.json` for Cursor, and writes
the bare name `mcpsnoop` there, so every machine that checks the project out has
to find it on its own PATH.

## Watch it live

1. Run `mcpsnoop` in one terminal. The TUI opens and waits for MCP traffic.
2. Start a **new** client session, since MCP servers load at session start. The
   `everything` session shows up live with the handshake.
3. Ask the client to exercise the tools.

   > Use the everything MCP server to echo a short message, add 40 and 2, then
   > run its long-running operation.

4. Drill into a frame with `enter`, filter with `/`, inspect capabilities with
   `c`, see what servers asked the user for with `l`, replay a call with `r`,
   or edit its params and replay with `R`. A session captured over HTTP needs
   `mcpsnoop open --replay-target <url>` before `r` will send anywhere, since a
   capture records the endpoint stripped of anything credential-shaped.

Frames stream in as the client works. The quick calls come back OK, and the long
one sends progress notifications and shows a visibly higher latency.

The shim your client spawns and the TUI both use the default home, so they find
each other with no wiring. Leave `MCPSNOOP_HOME` unset.
