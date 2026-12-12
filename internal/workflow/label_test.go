package workflow

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The label workflow sets the label every merged PR is sorted by in the release
// notes, from a script that otherwise only ever runs inside Actions. The test
// below runs that script with the real node, read out of the workflow file so
// the two cannot drift, against a stand-in for the GitHub API.

// labelScript reads the github-script step out of the workflow, with its
// indentation stripped the way the runner strips it.
func labelScript(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "label.yml"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(raw), "\n")
	start := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == "script: |" {
			start = i
			break
		}
	}
	if start < 0 {
		t.Fatal("label.yml has no github-script step to read")
	}
	var block []string
	for _, line := range lines[start+1:] {
		if strings.TrimSpace(line) == "" {
			block = append(block, "")
			continue
		}
		const indent = "            "
		if !strings.HasPrefix(line, indent) {
			break
		}
		block = append(block, strings.TrimPrefix(line, indent))
	}
	return strings.Join(block, "\n") + "\n"
}

// labelHarness stands in for the three objects Actions hands the script. The
// API is a map of pull requests in memory, and writable false is the read-only
// token a fork's PR or a Dependabot PR gets, which answers every write with
// the 403 the real one does. Every state the script asks the list for is kept,
// since which PRs a sweep reads is part of what it does.
const labelHarness = `'use strict'

const fs = require('node:fs')

const AsyncFunction = Object.getPrototypeOf(async function () {}).constructor
const run = new AsyncFunction('github', 'context', 'core', fs.readFileSync(process.argv[2], 'utf8'))

function mock(pulls, { writable = true } = {}) {
  const calls = []
  const listed = []
  const state = new Map(pulls.map((p) => [p.number, { title: p.title, labels: p.labels.map((l) => l.name) }]))
  const labels = new Set(['feature', 'documentation'])
  const refuse = () => {
    const error = new Error('Resource not accessible by integration')
    error.status = 403
    return Promise.reject(error)
  }
  const permit = () => (writable ? Promise.resolve() : refuse())
  const issues = {
    getLabel: ({ name }) =>
      labels.has(name)
        ? Promise.resolve({ name })
        : Promise.reject(Object.assign(new Error('Label does not exist'), { status: 404 })),
    createLabel: async ({ name }) => {
      await permit()
      labels.add(name)
      calls.push(['create', name])
    },
    addLabels: async ({ issue_number, labels: [name] }) => {
      await permit()
      state.get(issue_number).labels.push(name)
      calls.push(['add', issue_number, name])
    },
    removeLabel: async ({ issue_number, name }) => {
      await permit()
      const pull = state.get(issue_number)
      pull.labels = pull.labels.filter((other) => other !== name)
      calls.push(['remove', issue_number, name])
    },
  }
  const rest = {
    issues,
    pulls: {
      list: async ({ state: wanted }) => {
        listed.push(wanted)
        return pulls
          .filter((p) => (p.state || 'open') === wanted)
          .map((p) => ({
            number: p.number,
            title: p.title,
            labels: state.get(p.number).labels.map((name) => ({ name })),
          }))
      },
    },
  }
  const notices = []
  return {
    calls,
    labels,
    listed,
    notices,
    state,
    github: { rest, paginate: async (request, options) => request(options) },
    core: { notice: (message) => notices.push(message) },
  }
}

function pull(number, title, labels) {
  return { number, title, labels: labels.map((name) => ({ name })) }
}

function context(eventName, payload) {
  return { eventName, repo: { owner: 'octo', repo: 'tools' }, payload }
}

async function main() {
  const cases = []
  const check = (name, ok) => cases.push([name, ok])
  const same = (a, b) => JSON.stringify(a) === JSON.stringify(b)

  // A PR from a branch of the repository is labelled as soon as it opens.
  let m = mock([pull(1, 'feat(check): JSON report', [])])
  await run(m.github, context('pull_request', { pull_request: pull(1, 'feat(check): JSON report', []) }), m.core)
  check('a PR from the repository is labelled at once', same(m.state.get(1).labels, ['feature']))
  check('the pull_request event lists nothing', m.listed.length === 0)

  // A fork's PR gets the read-only token. That is reported and left to the
  // sweep, and is not a failure.
  m = mock([pull(2, 'fix: something', [])], { writable: false })
  await run(m.github, context('pull_request', { pull_request: pull(2, 'fix: something', []) }), m.core)
  check(
    "a fork's PR is left to the sweep, with a notice and no failure",
    m.state.get(2).labels.length === 0 && m.notices.length === 1 && m.notices[0].includes('#2')
  )

  // The sweep: a fork's PR, a Dependabot PR, one whose title was edited since,
  // one with no prefix, and one that is already right.
  m = mock([
    pull(2, 'fix: something', []),
    pull(3, 'chore(deps): bump', []),
    pull(4, 'feat: used to be a fix', ['fix']),
    pull(5, 'Update README', ['feature']),
    pull(6, 'docs: sync', ['documentation']),
    pull(8, 'FIX: shouted in capitals', []),
    Object.assign(pull(9, 'feat: merged last week', []), { state: 'closed' }),
  ])
  await run(m.github, context('schedule', {}), m.core)
  check('the sweep asks for open PRs and no others', same(m.listed, ['open']))
  check('a merged PR is outside the sweep', !m.calls.some((call) => call[1] === 9))
  const labelsOf = (number) => m.state.get(number).labels
  check("the sweep labels a fork's PR", same(labelsOf(2), ['fix']))
  check(
    'the sweep labels a Dependabot PR, creating the label first',
    same(labelsOf(3), ['maintenance']) && m.labels.has('maintenance')
  )
  check('the sweep replaces a label the title outgrew', same(labelsOf(4), ['feature']))
  check('the sweep drops a managed label from a PR with no prefix', same(labelsOf(5), []))
  check('the sweep leaves a PR that is already right alone', !m.calls.some((call) => call[1] === 6))
  check('the prefix is matched whatever its case', same(labelsOf(8), ['fix']))
  const verbs = m.calls.map((call) => call[0]).join(' ')
  check(
    'a stale label goes only once the new one is on',
    verbs.indexOf('add') !== -1 && verbs.indexOf('add') < verbs.indexOf('remove') &&
      m.calls.filter((call) => call[0] === 'remove').length === 2
  )

  // Any other failure is a real one and must still fail the job.
  m = mock([pull(7, 'feat: x', [])])
  m.github.rest.issues.addLabels = () => Promise.reject(Object.assign(new Error('boom'), { status: 500 }))
  let threw = false
  try {
    await run(m.github, context('pull_request', { pull_request: pull(7, 'feat: x', []) }), m.core)
  } catch {
    threw = true
  }
  check('an error that is not the read-only token still fails the job', threw)

  let failed = 0
  for (const [name, ok] of cases) {
    console.log((ok ? '  ok    ' : '  FAIL  ') + name)
    if (!ok) failed++
  }
  process.exit(failed ? 1 : 0)
}

main()
`

func TestLabelScript(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		// A Go contributor has no reason to have node installed, so locally this
		// steps aside. In CI it must not, or the script would have no gate.
		if os.Getenv("CI") != "" {
			t.Fatal("node is missing, so the label script would go untested; install it in the workflow")
		}
		t.Skip("node is not installed, so the label script cannot be run")
	}

	root := t.TempDir()
	script := filepath.Join(root, "script.js")
	if err := os.WriteFile(script, []byte(labelScript(t)), 0o600); err != nil {
		t.Fatal(err)
	}
	harness := filepath.Join(root, "harness.cjs")
	if err := os.WriteFile(harness, []byte(labelHarness), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", harness, script)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatal("the harness never exited")
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	// Thirteen cases, one line each, so the output is the report whether it
	// passed or not. A case that went missing prints nothing, which counting
	// the lines that did print is the shortest way to notice.
	if cmd.ProcessState.ExitCode() != 0 || strings.Count(string(out), "  ok    ") != 13 || strings.Count(string(out), "\n") != 13 {
		t.Fatalf("label script cases:\n%s", out)
	}
}
