package main

import "github.com/kerlenton/mcpsnoop/internal/paths"

// copilotClient is the --client value for GitHub Copilot in VS Code.
const copilotClient = "copilot"

// VS Code's Copilot reads user-scoped servers from mcp-config.json under
// COPILOT_HOME, or ~/.copilot when that is unset, and the servers a team shares
// from a .mcp.json at the workspace root, the file and mcpServers key Claude
// Code reads at project scope. The older .vscode/mcp.json and profile mcp.json
// use another key, servers, and are not reached here.
func init() {
	registerWrapClient(wrapClient{
		name:        copilotClient,
		display:     "GitHub Copilot",
		serversKey:  "mcpServers",
		configPath:  paths.CopilotConfig,
		projectPath: projectFile(".mcp.json"),
		restartHint: "stop the server and start it again in VS Code, or start a new session",
	})
}
