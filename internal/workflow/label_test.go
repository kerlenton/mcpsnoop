package workflow

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The label workflow sets the label every merged PR is sorted by in the release
// notes, from a script that otherwise only ever runs inside Actions. The test
// below runs that script with the real node, read out of the workflow file so
// the two cannot drift, against a stand-in for the GitHub API.
//
// It runs twice, once for the run that follows a pull request event and once for
// the sweep, since both come to the same script with different events.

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
// API is a map of pull requests in memory, and writable false is a token that
// is refused every write, the way the read-only one of a fork's PR is. Every
// state the script asks the list for is kept, and so is every commit it asks
// about, since which PRs a run reads is part of what it does.
const labelHarness = `'use strict'

const fs = require('node:fs')

const AsyncFunction = Object.getPrototypeOf(async function () {}).constructor
const run = new AsyncFunction('github', 'context', 'core', fs.readFileSync(process.argv[2], 'utf8'))

function mock(pulls, { writable = true } = {}) {
  const calls = []
  const listed = []
  const commits = []
  const state = new Map(pulls.map((p) => [p.number, { title: p.title, labels: p.labels.map((l) => l.name) }]))
  const labels = new Set(['feature', 'documentation'])
  const permit = () =>
    writable
      ? Promise.resolve()
      : Promise.reject(Object.assign(new Error('Resource not accessible by integration'), { status: 403 }))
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
  const view = (p) => ({
    number: p.number,
    title: p.title,
    labels: state.get(p.number).labels.map((name) => ({ name })),
  })
  const rest = {
    issues,
    pulls: {
      list: async ({ state: wanted }) => {
        listed.push(wanted)
        return pulls.filter((p) => (p.state || 'open') === wanted).map(view)
      },
    },
    repos: {
      listPullRequestsAssociatedWithCommit: async ({ commit_sha }) => {
        commits.push(commit_sha)
        return pulls.filter((p) => p.headSha === commit_sha).map(view)
      },
    },
  }
  return {
    calls,
    labels,
    listed,
    commits,
    state,
    github: { rest, paginate: async (request, options) => request(options) },
    core: { notice: () => {} },
  }
}

function pull(number, title, labels) {
  return { number, title, labels: labels.map((name) => ({ name })) }
}

function context(eventName, payload) {
  return { eventName, repo: { owner: 'octo', repo: 'tools' }, payload }
}

// afterRun is the workflow_run event for a completed run of the workflow that
// carries the pull request events.
function afterRun(headSha) {
  return context('workflow_run', { workflow_run: { head_sha: headSha } })
}

async function main() {
  const cases = []
  const check = (name, ok) => cases.push([name, ok])
  const same = (a, b) => JSON.stringify(a) === JSON.stringify(b)
  const fork = (p) => Object.assign(p, { headSha: 'fork-head' })

  // The run that follows a fork's PR. The fork's own run could not write, and
  // this one finds the PR by the commit that run was on.
  let m = mock([
    fork(pull(2, 'fix: something', [])),
    fork(pull(3, 'chore(deps): bump', [])),
    fork(pull(4, 'feat: used to be a fix', ['fix'])),
    fork(pull(5, 'Update README', ['feature'])),
    fork(pull(6, 'docs: sync', ['documentation'])),
    fork(pull(8, 'FIX: shouted in capitals', [])),
    Object.assign(pull(7, 'perf: another commit', []), { headSha: 'other-head' }),
    Object.assign(fork(pull(9, 'fix: merged a minute after it opened', [])), { state: 'closed' }),
  ])
  await run(m.github, afterRun('fork-head'), m.core)
  const labelsOf = (number) => m.state.get(number).labels
  const touched = (number) => m.calls.some((call) => call[1] === number)
  check("the run after a fork's PR labels it", same(labelsOf(2), ['fix']))
  check('it finds the PRs by the commit of the run and lists none', same(m.commits, ['fork-head']) && m.listed.length === 0)
  check(
    'a label the repository lacks is created first',
    same(labelsOf(3), ['maintenance']) && m.labels.has('maintenance')
  )
  check('a label the title outgrew is replaced', same(labelsOf(4), ['feature']))
  check('a managed label is dropped from a PR with no prefix', same(labelsOf(5), []))
  check('a PR that is already right is left alone', !touched(6))
  check('the prefix is matched whatever its case', same(labelsOf(8), ['fix']))
  check('a PR of another commit is not touched', !touched(7))
  check('a PR merged before the run got to it is labelled as well', same(labelsOf(9), ['fix']))
  check(
    'a stale label goes only once the new one is on',
    m.calls.findIndex((call) => call[0] === 'add' && call[1] === 4) <
      m.calls.findIndex((call) => call[0] === 'remove' && call[1] === 4) &&
      m.calls.findIndex((call) => call[0] === 'add' && call[1] === 4) !== -1 &&
      m.calls.findIndex((call) => call[0] === 'remove' && call[1] === 4) !== -1
  )

  // The sweep: open PRs of every kind, and a merged one that is not its business.
  const open = () => [
    pull(2, 'fix: something', []),
    pull(3, 'chore(deps): bump', []),
    pull(4, 'feat: used to be a fix', ['fix']),
    pull(5, 'Update README', ['feature']),
    pull(6, 'docs: sync', ['documentation']),
    pull(8, 'FIX: shouted in capitals', []),
    Object.assign(pull(9, 'feat: merged last week', []), { state: 'closed' }),
  ]
  for (const [event, name] of [
    ['schedule', 'the sweep'],
    ['workflow_dispatch', 'a run started by hand'],
  ]) {
    m = mock(open())
    await run(m.github, context(event, {}), m.core)
    const of = (number) => m.state.get(number).labels
    const hit = (number) => m.calls.some((call) => call[1] === number)
    check(name + ' asks for open PRs and no others', same(m.listed, ['open']) && m.commits.length === 0)
    check(name + ' leaves a merged PR alone', !hit(9))
    check(name + " labels a fork's PR", same(of(2), ['fix']))
    check(name + ' labels a Dependabot PR, creating the label first', same(of(3), ['maintenance']) && m.labels.has('maintenance'))
    check(name + ' replaces a label the title outgrew', same(of(4), ['feature']))
    check(name + ' drops a managed label from a PR with no prefix', same(of(5), []))
    check(name + ' leaves a PR that is already right alone', !hit(6))
    check(name + ' matches the prefix whatever its case', same(of(8), ['fix']))
  }

  // Every run of the job has a token that can write, so a refused write is a
  // fault, and one that would otherwise leave a PR unlabelled with nobody told.
  for (const [name, ctx] of [
    ['the run after a fork', afterRun('fork-head')],
    ['the sweep', context('schedule', {})],
  ]) {
    m = mock([fork(pull(2, 'fix: something', []))], { writable: false })
    let threw = false
    try {
      await run(m.github, ctx, m.core)
    } catch {
      threw = true
    }
    check('a refused write fails ' + name, threw)
  }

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
	// Twenty-eight cases, one line each, so the output is the report whether it
	// passed or not. A case that went missing prints nothing, which counting
	// the lines that did print is the shortest way to notice.
	if cmd.ProcessState.ExitCode() != 0 || strings.Count(string(out), "  ok    ") != 28 || strings.Count(string(out), "\n") != 28 {
		t.Fatalf("label script cases:\n%s", out)
	}
}

// TestLabelStartsAfterThePullRequestEventWorkflow. The label workflow runs when
// the one that carries the pull request events has finished, and it names that
// one by name. A rename on one side only would leave every new PR unlabelled
// until the sweep, and nothing else would say so. The carrier must take the
// three events that can change a label, and neither file may go back to an
// event that runs with a read-only token or with the repository's secrets.
func TestLabelStartsAfterThePullRequestEventWorkflow(t *testing.T) {
	label := workflowText(t, "label.yml")
	event := workflowText(t, "label-event.yml")

	name := regexp.MustCompile(`(?m)^name: (.+)$`).FindStringSubmatch(event)
	follows := regexp.MustCompile(`(?m)^\s*workflows: \["(.+)"\]`).FindStringSubmatch(label)
	if name == nil || follows == nil {
		t.Fatal("label-event.yml has no name, or label.yml names no workflow to follow")
	}
	if name[1] != follows[1] {
		t.Fatalf("label.yml follows %q, and the carrier is called %q", follows[1], name[1])
	}
	if want := "types: [opened, edited, reopened]"; !strings.Contains(event, want) {
		t.Fatalf("label-event.yml does not take %s", want)
	}
	if !strings.Contains(event, "pull_request:") {
		t.Fatal("label-event.yml does not run on pull_request")
	}
	for _, file := range map[string]string{"label.yml": label, "label-event.yml": event} {
		if regexp.MustCompile(`(?m)^\s*pull_request_target:`).MatchString(file) {
			t.Fatal("a workflow runs on pull_request_target again")
		}
		if strings.Contains(file, "actions/checkout") {
			t.Fatal("a workflow of the two checks out a repository")
		}
	}
	if regexp.MustCompile(`(?m)^\s*pull_request:`).MatchString(label) {
		t.Fatal("label.yml runs on pull_request, where a fork's PR gives it a read-only token")
	}
}

func workflowText(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
