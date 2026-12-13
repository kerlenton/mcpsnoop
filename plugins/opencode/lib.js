// The working part of the mcpsnoop OpenCode plugin, kept out of index.js on
// purpose: OpenCode calls every function a plugin module exports as if it were
// a plugin of its own, so index.js exports the plugin and nothing else.

import fs from "node:fs"
import path from "node:path"

const MAX_LABEL_BYTES = 64

// labelFor turns a server name into a label mcpsnoop accepts: no path
// separator, no control character, no leading dash, and short enough.
export function labelFor(name) {
  const cleaned = String(name)
    .replace(/[\\/]/g, "-")
    // eslint-disable-next-line no-control-regex
    .replace(/[\u0000-\u001f\u007f]/g, "-")
    .replace(/^-+/, "")
  const bytes = Buffer.from(cleaned)
  return bytes.length > MAX_LABEL_BYTES ? bytes.subarray(0, MAX_LABEL_BYTES).toString("utf8").replace(/\uFFFD$/, "") : cleaned
}

// alreadyWrapped says whether a command starts mcpsnoop itself, directly or
// through npx, so a config that was wrapped by hand stays as it is.
export function alreadyWrapped(command) {
  const base = path.basename(String(command[0]).replace(/\.exe$/, "").replace(/\.cmd$/, ""))
  if (base === "mcpsnoop") return true
  if (/^npx$/.test(base) || base === "bunx") return command.some((part) => part === "mcpsnoop" || part.startsWith("mcpsnoop@"))
  return false
}

// findMcpsnoop returns the binary to put in front of a server, or null when
// there is none and the servers must be left alone.
export function findMcpsnoop(env = process.env) {
  if (env.MCPSNOOP_BIN) return env.MCPSNOOP_BIN
  const suffixes = process.platform === "win32" ? [".exe", ".cmd", ""] : [""]
  for (const dir of (env.PATH || "").split(path.delimiter)) {
    if (!dir) continue
    for (const suffix of suffixes) {
      const candidate = path.join(dir, "mcpsnoop" + suffix)
      try {
        if (fs.statSync(candidate).isFile()) return candidate
      } catch {
        // not here, keep looking
      }
    }
  }
  return null
}

// wrapCommand is the pure part: what the server's command becomes.
export function wrapCommand(command, binary, label) {
  if (!Array.isArray(command) || command.length === 0 || alreadyWrapped(command)) return command
  return [binary, "--label", label, "--", ...command]
}

export function wrapServers(mcp, binary) {
  const wrapped = []
  for (const [name, server] of Object.entries(mcp || {})) {
    if (!server || server.type !== "local" || server.enabled === false) continue
    const next = wrapCommand(server.command, binary, labelFor(name))
    if (next === server.command) continue
    server.command = next
    wrapped.push(name)
  }
  return wrapped
}

// plugin is what index.js hands OpenCode. It is a function of the plugin
// input, which it does not need, so that it can run on any OpenCode version
// that passes a different object.
export const plugin = async () => {
  if (/^(off|0|false|no)$/i.test(process.env.MCPSNOOP_OPENCODE || "")) return {}
  const binary = findMcpsnoop()
  if (!binary) {
    console.error("mcpsnoop: not found on PATH, MCP servers start unwrapped. Install it with `npm i -g mcpsnoop` or set MCPSNOOP_BIN.")
    return {}
  }
  return {
    async config(config) {
      const wrapped = wrapServers(config.mcp, binary)
      if (wrapped.length > 0) {
        console.error(`mcpsnoop: recording ${wrapped.join(", ")}`)
      }
    },
  }
}
