import assert from "node:assert/strict"
import { test } from "node:test"
import fs from "node:fs"
import os from "node:os"
import path from "node:path"

import * as entry from "./index.js"
import { alreadyWrapped, findMcpsnoop, labelFor, plugin, wrapCommand, wrapServers } from "./lib.js"

test("labelFor gives mcpsnoop a label it accepts", () => {
  assert.equal(labelFor("github"), "github")
  assert.equal(labelFor("a/b\\c"), "a-b-c")
  assert.equal(labelFor("--server"), "server")
  assert.equal(labelFor("tab\there"), "tab-here")
  const long = labelFor("x".repeat(300))
  assert.ok(Buffer.from(long).length <= 64)
})

test("wrapCommand puts mcpsnoop in front and keeps the rest", () => {
  assert.deepEqual(wrapCommand(["node", "dist/index.js", "--port", "7000"], "/bin/mcpsnoop", "srv"), [
    "/bin/mcpsnoop",
    "--label",
    "srv",
    "--",
    "node",
    "dist/index.js",
    "--port",
    "7000",
  ])
})

test("a command that already starts mcpsnoop is left alone", () => {
  assert.equal(alreadyWrapped(["mcpsnoop", "--", "node", "s.js"]), true)
  assert.equal(alreadyWrapped(["npx", "-y", "mcpsnoop", "--", "node", "s.js"]), true)
  assert.equal(alreadyWrapped(["bunx", "mcpsnoop@0.30.0", "--", "node", "s.js"]), true)
  assert.equal(alreadyWrapped(["node", "server.js"]), false)
  const command = ["mcpsnoop", "--", "node", "s.js"]
  assert.equal(wrapCommand(command, "/bin/mcpsnoop", "srv"), command)
})

test("wrapServers rewrites local servers only, once, and leaves the rest", () => {
  const mcp = {
    github: { type: "local", command: ["node", "github.js"] },
    remote: { type: "remote", url: "https://example.com/mcp" },
    off: { type: "local", enabled: false, command: ["node", "off.js"] },
    mine: { type: "local", command: ["mcpsnoop", "--label", "mine", "--", "node", "mine.js"] },
  }
  assert.deepEqual(wrapServers(mcp, "/bin/mcpsnoop"), ["github"])
  assert.deepEqual(mcp.github.command, ["/bin/mcpsnoop", "--label", "github", "--", "node", "github.js"])
  assert.deepEqual(mcp.remote, { type: "remote", url: "https://example.com/mcp" })
  assert.deepEqual(mcp.off.command, ["node", "off.js"])
  assert.deepEqual(mcp.mine.command, ["mcpsnoop", "--label", "mine", "--", "node", "mine.js"])
  // A second pass, as on a config reload, changes nothing.
  assert.deepEqual(wrapServers(mcp, "/bin/mcpsnoop"), [])
})

test("findMcpsnoop takes the binary from the environment or from PATH", () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "mcpsnoop-plugin-"))
  try {
    const bin = path.join(dir, "mcpsnoop")
    fs.writeFileSync(bin, "#!/bin/sh\nexit 0\n", { mode: 0o755 })
    assert.equal(findMcpsnoop({ PATH: dir }), bin)
    assert.equal(findMcpsnoop({ PATH: dir, MCPSNOOP_BIN: "/elsewhere/mcpsnoop" }), "/elsewhere/mcpsnoop")
    assert.equal(findMcpsnoop({ PATH: path.join(dir, "missing") }), null)
  } finally {
    fs.rmSync(dir, { recursive: true, force: true })
  }
})

test("the plugin rewrites the servers it is handed and can be switched off", async () => {
  const saved = { bin: process.env.MCPSNOOP_BIN, off: process.env.MCPSNOOP_OPENCODE }
  try {
    process.env.MCPSNOOP_BIN = "/bin/mcpsnoop"
    delete process.env.MCPSNOOP_OPENCODE
    const hooks = await plugin()
    const config = { mcp: { github: { type: "local", command: ["node", "github.js"] } } }
    await hooks.config(config)
    assert.deepEqual(config.mcp.github.command, ["/bin/mcpsnoop", "--label", "github", "--", "node", "github.js"])

    process.env.MCPSNOOP_OPENCODE = "off"
    const off = await plugin()
    const untouched = { mcp: { github: { type: "local", command: ["node", "github.js"] } } }
    await (off.config ?? (async () => {}))(untouched)
    assert.deepEqual(untouched.mcp.github.command, ["node", "github.js"])
  } finally {
    if (saved.bin === undefined) delete process.env.MCPSNOOP_BIN
    else process.env.MCPSNOOP_BIN = saved.bin
    if (saved.off === undefined) delete process.env.MCPSNOOP_OPENCODE
    else process.env.MCPSNOOP_OPENCODE = saved.off
  }
})

test("the module OpenCode loads exports the plugin and nothing else", () => {
  // OpenCode calls every exported function as a plugin, so one more export is
  // one more plugin run.
  assert.deepEqual(Object.keys(entry), ["McpsnoopOpenCode"])
  assert.equal(typeof entry.McpsnoopOpenCode, "function")
})
