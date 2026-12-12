package main

import "github.com/kerlenton/mcpsnoop/internal/paths"

// claudeCodeClient is the --client value for Claude Code.
const claudeCodeClient = "claude-code"

// Claude Code keeps user-scoped servers in ~/.claude.json and project-scoped
// ones in a .mcp.json at the project root, under the same mcpServers key. Its
// third scope, local, files a project's servers under that project's path inside
// ~/.claude.json and is not reached here: pass --config for a config holding a
// plain mcpServers object.
//
// Both files name a stdio server by command and args alone. Claude Code reads an
// entry with no type as stdio, so nothing else in the entry has to change.
func init() {
	registerWrapClient(wrapClient{
		name:        claudeCodeClient,
		display:     "Claude Code",
		serversKey:  "mcpServers",
		configPath:  paths.ClaudeCodeConfig,
		projectPath: projectFile(".mcp.json"),
		restartHint: "reconnect the server from /mcp in Claude Code, or start Claude Code again",
	})
}
