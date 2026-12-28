# HTTP and SSH

Use a local reverse proxy for Streamable HTTP. For a server on another machine, keep the capture there and forward the live view or copy a saved log.

[All guides](../README.md) · [Proxy](#run-as-an-http-proxy) · [Replay one call](#replay-a-call-captured-over-http) · [SSH](#watching-from-another-machine)

## Run as an HTTP proxy

Start the proxy and set the client's MCP endpoint to `http://127.0.0.1:7000/mcp`. Replace the target with your server's URL.

```bash
mcpsnoop http --target http://localhost:3000/mcp --listen 127.0.0.1:7000
```

The session label defaults to the target host. Filter by `status:401` to inspect an authentication challenge or `status:err` to see failures. The stream shows HTTP responses even without a JSON-RPC body.

| Status | What to inspect |
| --- | --- |
| 202 | A notification was accepted. |
| 401 | The inspector preserves `WWW-Authenticate`. |
| 403 | Check whether the server rejected the origin. |
| 502 | Check connectivity to the target. |

A 4xx or 5xx response counts as an error in a default `check`. The proxy omits `Authorization` and strips userinfo, query values and the fragment from the saved endpoint. Review paths, query keys and payloads for secrets.

## Replay a call captured over HTTP

Choose a test endpoint explicitly. HTTP captures have no server command and the saved URL may be incomplete. Press `r` for the original call or `R` to edit it. The first send asks for confirmation. A replay can change data.

```bash
mcpsnoop open --replay-target http://127.0.0.1:3000/mcp session.jsonl
```

Use `--replay-header "Authorization: Bearer $MCP_TOKEN"` if the endpoint needs authentication. Avoid placing credentials in shell history. For [whole-session replay](../checks/REPLAY.md#http-requests) use `replay --target` and `--header`.

### What a single replay sends

- The POST advertises JSON and event streams. The protocol version, method and name follow the outgoing request.
- An unedited replay reuses captured `Mcp-Param-*` headers verbatim. A scrubbed parameter header prevents replay. Editing the request drops those headers.
- Captures cannot supply arbitrary request headers. Redirects are refused so the body and credentials stay at the selected endpoint.
- A 401 identifies the authentication scheme. A `-32020` reports the objection. A non-JSON-RPC 400 or 404 suggests the endpoint does not support this revision.

## Watching from another machine

Keep capture local to the machine where the traffic happens and use SSH for the
network hop, so mcpsnoop never needs a remote transport of its own.

### Live view

Run the TUI on your workstation and forward the remote machine's mcpsnoop socket
back to it. The live tunnel uses SSH Unix-socket forwarding, so both ends must
run Linux or macOS. On Windows, use the post-mortem log copy below.

```bash
# on your workstation, start the TUI
mcpsnoop

# in a second terminal, create the remote socket directory once
ssh remote-user@remote-host 'mkdir -p ~/.local/state/mcpsnoop'

# print the tunnel command, then run the printed ssh -R line
mcpsnoop remote remote-user@remote-host

# on the remote host, wrap your server as usual
mcpsnoop -- node build/index.js
```

The socket lives under the remote's state directory, resolved as `MCPSNOOP_HOME`,
else `XDG_STATE_HOME/mcpsnoop`, else `~/.local/state/mcpsnoop`. By default mcpsnoop
assumes the Linux home `/home/<user>` from your `user@host` and prints a reminder
to stderr whenever it falls back to that guess. If the remote resolves elsewhere,
name the one non-default piece.

```bash
# a non-Linux or custom home, macOS is /Users/<user> and root is /root
mcpsnoop remote --remote-home /Users/remote-user remote-user@remote-host

# an explicit MCPSNOOP_HOME on the remote
mcpsnoop remote --remote-mcpsnoop-home /srv/mcpsnoop remote-user@remote-host

# an explicit XDG_STATE_HOME on the remote
mcpsnoop remote --remote-xdg-state-home /var/lib/state remote-user@remote-host
```

### Post-mortem

Stream a remote session straight into the TUI over SSH, no local copy needed.

```bash
ssh remote-user@remote-host 'cat ~/.local/state/mcpsnoop/sessions/session.jsonl' | mcpsnoop open -
```

To keep a local copy instead, scp the logs into your sessions directory and run
the TUI as normal.

```bash
# copy the remote logs into your local sessions directory
mkdir -p ~/.local/state/mcpsnoop/sessions
scp remote-user@remote-host:'~/.local/state/mcpsnoop/sessions/*.jsonl' \
  ~/.local/state/mcpsnoop/sessions/

# open the TUI, it backfills the copied sessions
mcpsnoop
```
