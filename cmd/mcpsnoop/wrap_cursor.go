package main

import (
	"path/filepath"

	"github.com/kerlenton/mcpsnoop/internal/paths"
)

// cursorClient is the --client value for Cursor.
const cursorClient = "cursor"

// Cursor reads ~/.cursor/mcp.json for every project and .cursor/mcp.json for the
// one it sits in, both under mcpServers. A stdio entry there names its type
// explicitly, and wrap leaves that key as it found it.
func init() {
	registerWrapClient(wrapClient{
		name:        cursorClient,
		display:     "Cursor",
		serversKey:  "mcpServers",
		configPath:  paths.CursorConfig,
		projectPath: projectFile(filepath.Join(".cursor", "mcp.json")),
		restartHint: "restart Cursor, since it reads mcp.json when it starts",
	})
}
