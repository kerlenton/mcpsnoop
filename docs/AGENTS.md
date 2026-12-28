# Agents and mcpsnoop

Use the skill to let an agent inspect recordings or test a server. Use the OpenCode plugin to record local stdio sessions automatically.

[All guides](README.md) · [Skill](#the-skill) · [Claude Code](#claude-code) · [OpenCode](#opencode) · [Other clients](#any-other-client)

## The skill

```bash
npx skills add kerlenton/mcpsnoop
```

The [mcpsnoop skill](../skills/mcpsnoop/SKILL.md) walks an agent through recording, checking, inspecting and comparing sessions. The CLI can run headlessly. A server or client may still require its own credentials.

For an agent that reads `AGENTS.md` or `CLAUDE.md`, you can also add a short project instruction.

```markdown
When investigating an MCP failure, inspect a saved capture with
`mcpsnoop check session.jsonl` and `mcpsnoop export -T text session.jsonl`.
Cite the relevant request and response. Remove private arguments from excerpts.
Use an isolated test server for replay because calls can repeat writes.
```

## Claude Code

The Claude Code plugin includes the same skill.

```bash
claude plugin marketplace add kerlenton/mcpsnoop
claude plugin install mcpsnoop@mcpsnoop
```

## OpenCode

[Install mcpsnoop](../README.md#install) and use a local checkout of the [plugin](../plugins/opencode). Add its absolute file URL to your OpenCode configuration.

```json
{
  "plugin": ["file:///Users/you/mcpsnoop/plugins/opencode/index.js"]
}
```

The plugin wraps local stdio servers at launch. Remote servers and commands that already start with mcpsnoop stay unchanged. Run `mcpsnoop` to [find recorded sessions](POST_MORTEM.md).

| Setting | Effect |
| --- | --- |
| `MCPSNOOP_OPENCODE=off` | Leave the servers unchanged for this run. |
| `MCPSNOOP_BIN` | Use a specific binary when mcpsnoop is outside PATH. |

If the binary is missing, the plugin reports it once on stderr and starts the servers normally.

## Any other client

Configure [a stdio wrapper](../README.md#record-a-session) or [a local HTTP proxy](sessions/CONNECTIONS.md#run-as-an-http-proxy). Restart the client, reproduce the issue and [compare captured client behavior](sessions/HISTORY.md#client-behavior) by name and version.
