# From a failing call to a regression test

Somebody reports that a tool call fails in one client. What follows is the path
from that report to a test that fails whenever the fault comes back, with the
commands that do each step. They were run against a small server whose
`create_issue` tool answers `labels must be a list, got a string`, because the
client sends `"labels": "bug"` where the tool's schema asks for an array. The
frames are quoted as those commands printed them.

## 1. Capture it

mcpsnoop only sees traffic that passes through it, so the server has to be
started through it for one session that shows the failure. In a client's MCP
configuration that is the [wrap from the README](../README.md#quick-start-with-your-own-server).
For a session you drive yourself, name the capture as you start:

```bash
mcpsnoop --label tracker --trace-file tracker.jsonl -- python3 server.py
```

Ask whoever has the failing client to do this once and send you the capture. A
capture holds every argument and every result of that session, so treat it the
way you would treat their terminal scrollback, and read it before it goes any
further.

## 2. Find the call

`check` names every call that ended in an error, by frame:

```bash
mcpsnoop check tracker.jsonl
```

```
errors:
  frame 8, tools/call create_issue (id 2) ended in an error: the result is marked isError
check failed: error
```

To see it in place instead, open the capture and keep only what failed:

```bash
mcpsnoop open tracker.jsonl
```

Then type `/` and `status:error`. The filter syntax is in
[Using mcpsnoop](USING.md#filtering-the-stream).

## 3. Read the request and the response

The text export prints each frame with its number, the same number `check`
reports, followed by the bytes as they were sent:

```bash
mcpsnoop export -T text tracker.jsonl
```

```
#5 2026-12-27T00:33:09.399477+03:00 c2s request tools/call id=2 status=error duration_ms=48.141 tool=create_issue
{
  "id": 2,
  "jsonrpc": "2.0",
  "method": "tools/call",
  "params": {
    "arguments": {
      "labels": "bug",
      "title": "Login fails on Safari"
    },
    "name": "create_issue"
  }
}
```

The answer is a few frames further down, under `#8`, with `isError: true` and
the server's message. Pressing `enter` on a frame in the view shows the same
bytes with everything mcpsnoop concluded about them. Here the listing from
`tools/list` says `"labels": {"type": "array"}`, and the request sends a
string. That is the finding: the client is not sending what the tool asks for,
and which side has to change is a decision the capture leaves to you.

`mcpsnoop clients tracker.jsonl` names the client that sent it, by the name and
version it announced in its handshake.

## 4. Cut it down to a reproducible example

A capture is one frame per line, numbered from 1, so the first lines of a
capture are a capture. `check` said frame 8:

```bash
head -n 8 tracker.jsonl > repro.jsonl
mcpsnoop check repro.jsonl
```

The second command prints the same error over eight lines instead of eight
hundred. When the failure does not need the session before it, write the one
request yourself and record the server answering it:

```bash
printf '%s\n' '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"create_issue","arguments":{"title":"Login fails on Safari","labels":"bug"}}}' \
  | mcpsnoop --trace-file repro.jsonl -- python3 server.py
```

That capture holds the session's description and the one exchange.

## 5. Take out what is not yours to share

The export commands scrub a capture you already have, with the same rules the
shim applies while recording. This one runs without the server and is what goes
into the report:

```bash
mcpsnoop export -T text --redact-key assignee repro.jsonl > repro.txt
grep -c alice@example.com repro.txt    # 0
```

```
      "assignee": "[REDACTED]",
```

[Redaction](REDACTION.md) has the four rules, for secret keys, for keys you
name, for patterns inside strings and for JSONPath, and says what they do not
reach. Check the result with `grep` for what you know is in it, as above.

Keep two files in mind. `repro.txt` is for a person. The recording the test in
step 7 replays is for the server, and a redacted frame does not replay: the
server would be sent the placeholder, so `replay` refuses a recording with one
until you pass `--allow-redacted`. For the test, record the repro again with
values that were never secret, a test account in place of a customer's. If the
fault does not depend on the value, the redacted recording replays with
`--allow-redacted`.

## 6. Hand it over

Send `repro.txt`, the server's version, and the client's name and version from
step 3. The other developer does not need the capture, the client or the
credentials: the exchange is the whole report. If they are on your team and
need to look around it themselves, `mcpsnoop open repro.jsonl` reads a capture
from anywhere, and `mcpsnoop export` reads one from stdin.

One caution. `diff` and `replay --exit-code` print a changed call with its
arguments as they were recorded. Their output is not redacted, so paste the
export into a ticket and not the output of those.

## 7. Make it a test

A replay sends the client's side of the recording to the server and records
what comes back, so it turns one recording into a test of any build of the
server. Which recording, and what fails, depends on the question the test asks.

**The call must not fail.** Replay the recording of the fault and check what
the replay wrote. While the fault is there the check fails:

```bash
mcpsnoop replay repro.jsonl --out replayed.jsonl -- python3 server.py
mcpsnoop check --fail-on error replayed.jsonl        # exits 1
```

**The call must keep working.** Once the server is fixed, record the correct
session once and keep that as the baseline:

```bash
mcpsnoop replay repro.jsonl --out baseline.jsonl -- python3 server.py
mcpsnoop replay baseline.jsonl --exit-code -- python3 server.py   # exits 0
```

From then on `--exit-code` fails the run when the call gets worse than in the
baseline, and says which call and how:

```
calls:
  status changed: create_issue {"assignee":"alice@example.com","labels":"bug","title":"Login fails on Safari"} ok -> error
```

That run exits 1. The line is printed with the arguments as they were recorded,
address included, which is the reason for the caution in step 6.

One trap worth knowing. `replay --exit-code` on the recording of the fault
exits `0` while the fault is there, because a call that failed in the recording
and fails again has not changed. The recording of a fault answers the first
question, and the recording of the fix answers the second.

## 8. Run it in CI

Commit the recording, never a raw capture from a customer's session. The
[action](../README.md#the-github-action) installs mcpsnoop, replays the
recording against the server the job has just built, checks the capture that
produces, and fails on a regression against the recording as well.

```yaml
steps:
  # after the steps that check out and build the server
  - uses: kerlenton/mcpsnoop@<the release the README pins>
    with:
      replay: tests/mcp/create-issue-labels.jsonl
      server: python3 server.py
```

A recording that carries a redacted frame replays with `replay-args:
--allow-redacted`. Without the action it is the two commands of step 7 in a
script, and [Checking sessions in CI](CI.md#replay-a-recording-against-every-build)
has the exit codes and every signal the check can gate on.
