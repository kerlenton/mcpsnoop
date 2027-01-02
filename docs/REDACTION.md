# Redaction

A capture can contain prompts, results, identifiers and credentials. Use synthetic inputs for test fixtures. Redaction changes observed copies and leaves the traffic between client and server intact.

[All guides](README.md) · [Record](#redacting-what-you-capture) · [Review a copy](#scrub-a-capture-you-already-have) · [Limits](#what-can-remain)

## Redacting what you capture

```bash
mcpsnoop --redact-secrets --redact-key tenant_api_key -- node dist/index.js
```

- `--redact-secrets` matches a preset list of common JSON secret keys.
- `--redact-key token,api_key` replaces whole values under either key.
- `--redact-path '$.params.arguments.password'` selects one field by JSONPath.
- `--redact-value 'sk-[A-Za-z0-9]+'` matches a regular expression inside observed strings, stderr and non-JSON text.

Repeat paths to target multiple fields. Use a wildcard to cover array elements. Combine flags for HTTP captures as well.

```bash
mcpsnoop --redact-path '$.params.arguments.accounts[*].password' -- node dist/index.js
mcpsnoop http --target http://localhost:3000/mcp --listen 127.0.0.1:7000 \
  --redact-secrets --redact-value 'Bearer\s+\S+'
```

Key rules also try to scrub recognized flags in the recorded server command, such as `--token value` or `--api-key=value`. Positional secrets may remain.

## Scrub a capture you already have

```bash
mcpsnoop open session.jsonl --redact-path '$.params.arguments.password'
mcpsnoop export -T json session.jsonl --redact-secrets --redact-key project_token -o shared.json
```

`open` filters the in-memory view. `export` creates a separate document and refuses to overwrite the input. It replaces the destination only after a successful write. The original JSONL still contains the recorded values.

**Read the entire export before sharing it.** Look for private identifiers, URLs, headers, unexpected tool output and values in stderr. Encoded secrets can evade regular expressions. A JSON export is a report. Replay requires a JSONL capture.

## What can remain

- **Endpoints.** The proxy always removes userinfo, query values and fragments from `--target`. Paths and query keys remain.
- **Headers.** `Mcp-Param-*` and `Mcp-Name` follow the fields they mirror. Review labels, `Mcp-Method`, `MCP-Protocol-Version`, trace context and HTTP status separately.
- **Schemas.** Key rules preserve the structures of `inputSchema` and `outputSchema` in `tools/list`. The exemption stops at `default`, `const`, `examples` and `enum`. Use a path to target schema data. Value matching skips `type` and `x-mcp-header`. An argument named `inputSchema` has no special treatment.
- **Free text.** Only `--redact-value` matches inside strings, stderr and non-JSON frames. Regexes may also remove harmless text.
- **Multi-round-trip requests.** Whole-field redaction of `inputResponses` hides the answered keys and values. An intact `requestState` can still link the retry. A redacted state is not compared as an opaque identifier: only surviving, unambiguous answered keys can support the fallback link. If both are hidden, some hops cannot be correlated from the recording.

## Checks and replay

mcpsnoop skips comparisons that would flag its own redaction of a mirrored header, argument or schema field. [Tool drift](checks/BASELINES.md) compares the stored definitions, so changing redaction rules can change the result.

Replay refuses redacted recordings by default. `--allow-redacted` can send placeholders to the test server. Prefer a fresh recording with synthetic values. Inspect `diff` and replay output separately because changed calls may include their original arguments.
