# CI reports

Run `mcpsnoop check` on the same recording with a different `--format` to change how CI presents results. The selected signals and exit codes stay the same.

[All guides](../README.md) · [Exit codes](../CI.md#exit-codes) · [JUnit](#junit) · [SARIF](#sarif) · [JSON](#json) · [Manual upload](#manual-sarif-upload)

## Text

```bash
mcpsnoop check artifacts/session.jsonl
```

The default output summarizes each session and lists up to 20 frames per failing signal. JSON retains the complete set of findings.

For example, this excerpt identifies the failed tool and frame.

```text
errors:
  frame 12, tools/call search (id 4) ended in an error: upstream timed out (code -32603)
check failed: error
```

Look for dropped frames in `missing_frames` in JSON, `log.comment` in HAR or `mcpsnoop.session.missing_frames` in OTLP. Any gaps make the reported counts lower bounds.

## JUnit

JUnit creates one `<testcase>` per signal and session. Upload the XML even after a finding, but skip the upload if the check could not produce a verdict.

```yaml
- name: Check captured MCP session
  id: check
  run: |
    mkdir -p test-results
    code=0
    mcpsnoop check --format junit artifacts/session.jsonl > test-results/mcpsnoop.xml || code=$?
    if [ "$code" -le 1 ]; then echo 'report=true' >> "$GITHUB_OUTPUT"; fi
    exit "$code"
- name: Upload JUnit report
  if: ${{ !cancelled() && steps.check.outputs.report == 'true' }}
  uses: actions/upload-artifact@v4
  with:
    name: mcpsnoop-junit
    path: test-results/mcpsnoop.xml
```

## SARIF

SARIF 2.1.0 reports individual findings with a session, frame sequence and message. Gated signals use `error`. Other signals use `note`. mcpsnoop limits SARIF to 5,000 results, prioritizes failing signals and reports omitted results as `mcpsnoop/report-truncated`.

| Input | Result location |
| --- | --- |
| File inside the working directory | Relative to the repository root |
| External file or saved session ID | Absolute `file://` URI |
| Standard input | No file location |

Code scanning can show surrounding source lines only for files in the analyzed commit. Review fixtures and reports for private values before uploading.

## JSON

```bash
mcpsnoop check --format json artifacts/session.jsonl > report.json
```

The report has no timestamp or result cap. This excerpt omits most of the counts for clarity.

```json
{
  "schema_version": 1,
  "outcome": "failed",
  "failed_signals": ["error"],
  "sessions": [
    {
      "id": "build-agent",
      "failed": ["error"],
      "counts": {"error": 1, "invalid": 0},
      "findings": [
        {
          "signal": "error",
          "seq": 12,
          "text": "tools/call search (id 4) ended in an error: upstream timed out (code -32603)"
        }
      ],
      "assertions": [],
      "baseline": {"created": false}
    }
  ]
}
```

Read `outcome` and `failed_signals` for the overall result. Each session includes every signal count, individual findings, assertions and baseline status. Tool findings can add `tool` and `kind`. Named inputs include `file`. Ignore unknown fields when reading the [report schema](../check-report.schema.json).

A new baseline can fail the `drift` or `loosened` gate with zero changes. Inspect `baseline.created` and `failed` to distinguish this case from verified definitions.

## Manual SARIF upload

The [GitHub Action](../../README.md#the-github-action) handles uploads by default. If you run the CLI yourself, use this job fragment after checkout and installation. Only exit codes `0` and `1` yield a report. Upload before failing on findings.

```yaml
permissions:
  security-events: write
  actions: read
  contents: read

steps:
- name: Check captured MCP session
  id: check
  run: |
    code=0
    mcpsnoop check --format sarif artifacts/session.jsonl > mcpsnoop.sarif || code=$?
    echo "exit-code=$code" >> "$GITHUB_OUTPUT"
    # 2 means the check never happened, so there is no report to publish and
    # nothing was verified. Stop here rather than uploading an empty file.
    [ "$code" -le 1 ] || exit 1
- name: Upload mcpsnoop SARIF report
  if: ${{ !cancelled() && (steps.check.outputs.exit-code == '0' || steps.check.outputs.exit-code == '1') }}
  uses: github/codeql-action/upload-sarif@v4
  with:
    sarif_file: mcpsnoop.sarif
    category: mcpsnoop
- name: Fail on findings
  # Separate, and after the upload, so the findings reach the Security tab on
  # exactly the runs that have some.
  if: ${{ !cancelled() && steps.check.outputs.exit-code == '1' }}
  run: exit 1
```
