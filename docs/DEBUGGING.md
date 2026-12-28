# From a failing call to a regression test

A client sends `"labels": "bug"` to `create_issue`. The tool expects an array and returns `labels must be a list, got a string`. This walkthrough follows the recorded failure to a repeatable test. Substitute your server and tool names.

[All guides](README.md) · [Capture](#1-capture-it) · [Inspect](#3-read-the-request-and-the-response) · [Share](#6-hand-it-over) · [Test](#7-make-it-a-test)

## 1. Capture it

[Wrap the server in your client](../README.md#record-a-session) and reproduce the failure. For a scripted client, start the wrapper below and send JSON-RPC frames on stdin.

```bash
mcpsnoop --label tracker --trace-file tracker.jsonl -- python3 server.py
```

Choose a fresh path. `--trace-file` appends and `export` reads the first session. Keep raw captures local. They may contain private arguments and results.

## 2. Find the call

Run the default check and note the frame number of the failed call.

```bash
mcpsnoop check tracker.jsonl
```

```
errors:
  frame 8, tools/call create_issue (id 2) ended in an error: the result is marked isError
check failed: error
```

To see the failure in context, open the recording.

```bash
mcpsnoop open tracker.jsonl
```

Then type `/` and `status:error`. The filter syntax is in
[Using mcpsnoop](USING.md#filtering-the-stream).

## 3. Read the request and the response

Match the failing response to its request ID. The text export uses the same frame numbers as `check`.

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

Frame 5 sends a string. Frame 8 returns `isError: true` for request ID 2. Compare the argument with `"labels": {"type": "array"}` in `tools/list`. Check `mcpsnoop clients tracker.jsonl` for the client name and version.

The request also includes an email address. Remove it before sharing the example.

## 4. Cut it down to a reproducible example

Check that the file contains one session, starts at sequence 1 and has no gaps. Only then does line 8 correspond to frame 8. For a file with multiple sessions or missing frames, record the failure again under a fresh name.

```bash
head -n 8 tracker.jsonl > repro.jsonl
mcpsnoop check repro.jsonl
```

Confirm the shorter capture still shows the same failure. Include the handshake and any setup requests the server needs.

## 5. Take out what is not yours to share

Create a [redacted export](REDACTION.md) for the issue. The original JSONL stays on disk.

```bash
mcpsnoop export -T text --redact-key assignee repro.jsonl > repro.txt
grep -Fc 'alice@example.com' repro.txt
```

Expect zero matches (`grep` exits 1). Inspect the complete file as well. In this example the exported field reads `"assignee": "[REDACTED]"`.

## 6. Hand it over

Send the reviewed excerpt from `repro.txt` with the expected schema and actual argument. A teammate who needs a runnable example should receive a fresh JSONL recording made with synthetic values. `diff` and replay output may include recorded arguments.

## 7. Make it a test

Use a disposable test server. A replay of `create_issue` can create a real issue. For this example, reproduce the failing request with synthetic data and save it as `failing.jsonl`.

### Does the call still fail?

```bash
mcpsnoop replay failing.jsonl --out replayed.jsonl -- python3 server.py
mcpsnoop check --fail-on error replayed.jsonl
```

An unchanged failure can pass `replay --exit-code` because the outcome stayed the same. The separate `check` catches the error in the new recording.

### Will the fix survive the next release?

After fixing the client, record a **new passing session** with `"labels": ["bug"]`. Replaying the old request cannot apply a client-side fix. Save the reviewed fixture as `tests/mcp/create-issue-labels.jsonl`.

```bash
mcpsnoop check tests/mcp/create-issue-labels.jsonl
mcpsnoop replay tests/mcp/create-issue-labels.jsonl --exit-code -- python3 server.py
```

Expect both commands to exit `0` on the working build. A later change from success to failure will make the replay exit `1`.

## 8. Run it in CI

Commit only the reviewed, synthetic fixture. Run this step after building the test server.

```yaml
steps:
  # after the steps that check out and build the server
  - uses: kerlenton/mcpsnoop@v0.32.1
    with:
      replay: tests/mcp/create-issue-labels.jsonl
      upload-sarif: false
      server: python3 server.py
```

[CI guide](CI.md) · [How replay works](checks/REPLAY.md) · [Check exit codes](CI.md#exit-codes)
