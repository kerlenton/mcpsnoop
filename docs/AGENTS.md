# Agents and mcpsnoop

An agent that has to debug, test or review an MCP server can drive mcpsnoop
itself. Nothing on this page needs a terminal, a model or an API key: each
command prints a verdict and exits with a code.

## The skill

```bash
npx skills add kerlenton/mcpsnoop
```

[The skill](../skills/mcpsnoop/SKILL.md) teaches an agent the whole workflow:
wrap the server with `--check`, pipe the JSON-RPC requests into it, read the
exit code, and read the frames with `export` rather than guessing from logs. It
is for any agent that reads `AGENTS.md` or `CLAUDE.md`.

The smallest version of it is a few lines to keep in either file:

```markdown
When an MCP server misbehaves, or has to be checked, use mcpsnoop (`npx -y mcpsnoop`).
Run `mcpsnoop --check -- <server command>`, piping the JSON-RPC requests into it.
Exit code 1 means findings, or a server that exited with 1; the last line says which.
Read the frames with `mcpsnoop export -T text`. Do not guess from logs.
```

The other exit codes are `0` for a pass and `2` for a run that could not check at
all, which is not a pass. [Checking sessions in CI](CI.md) has all of them.

## Claude Code

In Claude Code the plugin brings the same skill:

```bash
claude plugin marketplace add kerlenton/mcpsnoop
claude plugin install mcpsnoop@mcpsnoop
```

## OpenCode

In OpenCode nothing has to be edited. The plugin in
[`plugins/opencode`](../plugins/opencode) starts every local stdio MCP server of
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

## Any other client

Every client that launches a stdio server, Codex and Gemini CLI among them, can
be pointed at `mcpsnoop -- <server command>` in its own MCP configuration, and a
client that reaches a server over Streamable HTTP goes through
`mcpsnoop http --target <url>`. [Using mcpsnoop](USING.md#see-what-each-client-actually-sends)
shows what `mcpsnoop clients` then reports about each of them by name and
version.
