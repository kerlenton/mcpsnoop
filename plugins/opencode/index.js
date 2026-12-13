// mcpsnoop for OpenCode. Every local stdio MCP server in the configuration
// starts through mcpsnoop, so its traffic is recorded without a change to the
// server or to how the user wrote the config.
//
// OpenCode hands a plugin its merged configuration before anything connects, in
// the `config` hook. Rewriting a server's command there is the whole trick.
// Captures go to mcpsnoop's own session directory, so `mcpsnoop` with no
// arguments shows them beside the sessions of every other client.
//
// Settings, all optional:
//   MCPSNOOP_OPENCODE=off   leave every server as the user wrote it
//   MCPSNOOP_BIN=<path>     the mcpsnoop binary, when it is not on PATH
//
// This module exports the plugin and nothing else. OpenCode calls every function
// a plugin module exports as if it were a plugin, so a helper exported from
// here would run as one.

import { plugin as mcpsnoop } from "./lib.js"

export const McpsnoopOpenCode = mcpsnoop
