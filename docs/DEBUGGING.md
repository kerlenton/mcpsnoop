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
For a session you drive yourself, name the capture as you start, with the
client's frames on the command's stdin:

```bash
mcpsnoop --label tracker --trace-file tracker.jsonl -- python3 server.py
```

The capture stays on the machine it was made on. It holds every argument and
every result of that session, so it is treated the way the terminal scrollback
of whoever had the failing client would be: not sent anywhere, and read before
anything from it is. What travels is the scrubbed export of step 5, after the
person who made the capture has looked it over. Whoever holds the file runs the
steps in between.

One name per capture. A trace file is appended to, not replaced, so a second
run with the same `--trace-file` adds its session to the first one's file, and
`export` then shows the first session of the two. Every capture below has its
own name for that reason.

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
reports, followed by its bytes as the client sent them, only indented:

```bash
mcpsnoop export -T text tracker.jsonl
```

```
#5 2026-12-27T09:27:58.113781+03:00 c2s request tools/call id=2 status=error duration_ms=53.852 tool=create_issue
{
  "jsonrpc": "2.0",
  "id": 2,
  "method": "tools/call",
  "params": {
    "name": "create_issue",
    "arguments": {
      "title": "Login fails on Safari",
      "labels": "bug",
      "assignee": "alice@example.com"
    }
  }
}
```

The address is in the request because the client put it there, and it is the
one thing in this exchange that is not for sharing. Step 5 comes back to it.

The answer is a few frames further down, under `#8`, with `isError: true` and
the server's message. Pressing `enter` on a frame in the view shows the same
bytes with everything mcpsnoop concluded about them. Here the listing from
`tools/list` says `"labels": {"type": "array"}`, and the request sends a
string. That is the finding: the client is not sending what the tool asks for,
and which side has to change is a decision the capture leaves to you.

`mcpsnoop clients tracker.jsonl` names the client that sent it, by the name and
version it announced in its handshake.

## 4. Cut it down to a reproducible example

A capture is one frame per line, and a file holds a session's lines in the
order the session went. `check` said frame 8, so the first eight lines are the
session up to the failed call's answer:

```bash
head -n 8 tracker.jsonl > repro.jsonl
mcpsnoop check repro.jsonl
```

The second command prints the same error over eight lines instead of eight
hundred.

`head` cuts at a line, which is the right place only while three things hold of
the file. It holds one session, its numbering starts at 1, and no number is
missing. A single run writes exactly that. A file a second run appended to does
not, and neither does one with a gap in it, and `check` says which it has found:
it names every session in the file and counts the gaps as `missing_frames`. Cut
such a file by hand, or record the example again under a new name.

When the failure does not need the session before it, write the one request
yourself and record the server answering it. Under its own name, since
`--trace-file` appends:

```bash
printf '%s\n' '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"create_issue","arguments":{"title":"Login fails on Safari","labels":"bug"}}}' \
  | mcpsnoop --trace-file request.jsonl -- python3 server.py
```

That capture holds the session's description and the one exchange, and the
steps below take it in place of `repro.jsonl`.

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

A frame that redaction rewrote is written out again, so its keys come in
another order than on the wire. What a frame says is unchanged, and `grep` is
the test of what is left.

[Redaction](REDACTION.md) has the four rules, for secret keys, for keys you
name, for patterns inside strings and for JSONPath, and says what they do not
reach. Check the result with `grep` for what you know is in it, as above.

Keep two files in mind. `repro.txt` is for a person. The recording the test in
step 7 replays is for the server, and a redacted frame does not replay: the
server would be sent the placeholder, so `replay` refuses a recording with one
until you pass `--allow-redacted`. So the recording for the job is a third
thing, made with values that were never anyone's: the request of step 4 with a
test account in place of a customer's, or the synthetic server and frames this
page was checked with. Nothing from a real session goes into the repository. If
the fault does not depend on the value, the redacted recording replays with
`--allow-redacted`.

## 6. Hand it over

Send `repro.txt`, the server's version, and the client's name and version from
step 3. The other developer does not need the capture, the client or the
credentials: the exchange is the whole report. If they are on your team and
want to look around it themselves, send the recording made with values that
were never anyone's, from step 5. `mcpsnoop open` reads a capture from anywhere
and `mcpsnoop export` reads one from stdin. Neither is for the capture a person
made of their own session.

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
baseline. With the fault back in the server, the same command exits 1 and says
which call and how:

```
calls:
  status changed: create_issue {"assignee":"alice@example.com","labels":"bug","title":"Login fails on Safari"} ok -> error
```

The line is printed with the arguments as they were recorded, address included,
which is the reason for the caution in step 6.

One trap worth knowing. `replay --exit-code` on the recording of the fault
exits `0` while the fault is there, because a call that failed in the recording
and fails again has not changed. The recording of a fault answers the first
question, and the recording of the fix answers the second.

## 8. Run it in CI

Commit the recording made with synthetic values, never a raw capture from a
real session. The [action](../README.md#the-github-action) installs mcpsnoop,
replays the recording against the server the job has just built, checks the
capture that produces, and fails on a regression against the recording as well.

Copy the `uses:` line from the README's own example, in
[The GitHub Action](../README.md#the-github-action). That one is pinned to a
release that exists, the pin is bumped with every release, and a test fails
when it falls behind, so it is the line to copy rather than one typed from
here. With it in place:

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
