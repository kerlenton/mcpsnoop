package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/kerlenton/mcpsnoop/internal/exporter"
	"github.com/kerlenton/mcpsnoop/internal/store"
	"github.com/kerlenton/mcpsnoop/internal/toolbaseline"
)

type checkSignal string

const (
	checkError      checkSignal = "error"
	checkInvalid    checkSignal = "invalid"
	checkWarn       checkSignal = "warn"
	checkMismatch   checkSignal = "mismatch"
	checkPending    checkSignal = "pending"
	checkLateResult checkSignal = "late-result"
	// checkDuplicate reports a tool call sent again with the same arguments before
	// the client could know what became of the first attempt, so a tool that is
	// not idempotent may have done its work twice. Opt-in, since the wire can only
	// show that it may have, and only sometimes that it did.
	checkDuplicate checkSignal = "duplicate"
	checkDrift     checkSignal = "drift"
	// checkLoosened is the part of drift that matters most, a tool whose
	// annotations now claim less risk than the baseline trusted, which is what
	// lets a client skip a confirmation nobody approved skipping.
	checkLoosened   checkSignal = "loosened"
	checkDeprecated checkSignal = "deprecated"
	checkIncomplete checkSignal = "incomplete"
	checkSchema     checkSignal = "schema"
	// checkAnnotations reports tools that declare their behaviour badly or not at
	// all. Opt-in like schema, since every hint is optional.
	checkAnnotations checkSignal = "annotations"
	// checkInstruction reports a tool description that tells the model how to
	// behave. Opt-in, since guidance about calling a tool is legitimate and only
	// a narrow set of phrases is recognised.
	checkInstruction checkSignal = "instruction"
	// checkInjection reports a tool result or a server log line carrying text
	// addressed to the model. Opt-in, since a server may return whatever a
	// document holds, and the wire cannot say who wrote it.
	checkInjection checkSignal = "injection"
	// checkDeadline reports a call that ran past a wait its own client applies,
	// a server that took longer to start than the client allows. Opt-in, since
	// every wait is a default the user can change, and only a client whose
	// documented limits are known gets a verdict.
	checkDeadline checkSignal = "deadline"
	// checkRevision reports a server that answered server/discover without the
	// revision that made the protocol stateless. Opt-in, since a server behind
	// the current protocol still works with every client, and only a capture
	// that asked the question can answer it.
	checkRevision checkSignal = "revision"
)

var checkSignalOrder = []checkSignal{checkError, checkInvalid, checkWarn, checkMismatch, checkPending, checkLateResult, checkDuplicate, checkDrift, checkLoosened, checkDeprecated, checkIncomplete, checkSchema, checkAnnotations, checkInstruction, checkInjection, checkDeadline, checkRevision}

type checkOutputFormat string

const (
	checkFormatText  checkOutputFormat = "text"
	checkFormatJUnit checkOutputFormat = "junit"
	checkFormatSARIF checkOutputFormat = "sarif"
	checkFormatJSON  checkOutputFormat = "json"
)

type checkSummary struct {
	sessionID       string
	errors          int
	invalid         int
	warnings        int
	mismatches      int
	pending         int
	lateResults     int
	deprecated      int
	missingFrames   uint64
	drift           store.ToolDrift
	schema          store.SchemaReport
	annotations     store.AnnotationReport
	instruction     []store.ContentFinding
	injection       []store.ContentFinding
	deadline        []deadlineFinding
	revision        []revisionFinding
	duplicates      []store.DuplicateCall
	baselineCreated bool
}

func newCheckCmd() *cobra.Command { return newCheckCmdFor("") }

// newCheckCmdFor is newCheckCmd that judges one session of whatever it loads
// and refuses when the log does not hold it. The shim's --check names the
// session it just recorded that way. An empty name judges every session.
func newCheckCmdFor(onlySession string) *cobra.Command {
	var failOn, formatFlag string
	var baselineDir string
	var assertions checkAssertions
	cmd := &cobra.Command{
		Use:   "check [session-id|log.jsonl|directory|-]...",
		Short: "Fail when a captured session violates a signal or an assertion",
		Long:  "Check a captured session against signals (errors, invalid frames, warnings, routing-header mismatches, calls that never got a response, results that arrived after cancellation, tool calls repeated before the first attempt's outcome was known, tool-definition drift, tool annotations loosened since the baseline, deprecated protocol features, dropped frames that leave the capture incomplete, schemas that travel badly across clients, tools that declare their behaviour badly or not at all, tool descriptions that instruct the model, text in a tool result or a server log that addresses the model, a call that ran past a wait its client applies, or a server that does not list the current protocol revision) and assertions (a tool-call latency budget, a round-trip budget, a context budget for the advertised tool list, and tools that must or must not have been called). With no session, the newest session log is checked. Several logs, or a directory of them, are checked together, each session on its own. Use - to read one from stdin.",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			signals, err := parseCheckSignals(failOn)
			if err != nil {
				fmt.Fprintln(cmd.ErrOrStderr(), "mcpsnoop check:", err)
				return exitCode(2)
			}
			format, err := parseCheckOutputFormat(formatFlag)
			if err != nil {
				fmt.Fprintln(cmd.ErrOrStderr(), "mcpsnoop check:", err)
				return exitCode(2)
			}
			if err := assertions.validate(); err != nil {
				fmt.Fprintln(cmd.ErrOrStderr(), "mcpsnoop check:", err)
				return exitCode(2)
			}

			sessionLog, err := loadCheckSessions(cmd, args, format.needsLineIndex())
			if err != nil {
				fmt.Fprintln(cmd.ErrOrStderr(), "mcpsnoop check:", err)
				// 2, not 1, and the difference is the whole contract a CI wrapper
				// rests on. 1 means the check ran and something failed the gate, so
				// a wrapper reports the findings and carries on. This is the other
				// thing: a path that is not there, a file that is not a session log.
				// Sharing an exit code with a real finding lets a typo in a workflow
				// read as a checked run, which is the one outcome a gate must never
				// produce.
				return exitCode(2)
			}
			if onlySession != "" && !keepCheckSession(sessionLog.store, onlySession) {
				// 2 and not 0: a run whose session never reached the log has not been
				// checked, and must not pass for having nothing to report.
				fmt.Fprintf(cmd.ErrOrStderr(), "mcpsnoop check: the log holds no session %s\n", onlySession)
				return exitCode(2)
			}
			st := sessionLog.store

			summaries := summarizeCheck(st, toolbaseline.New(resolveBaselineDir(baselineDir)))
			anyFailed := false

			// Assertions are format independent, so evaluate them once and let each format
			// render them. Evaluating them inside the text branch only would leave the junit
			// path neither reporting an assertion failure nor failing the run on one.
			assertionFailures := make([][]string, len(summaries))
			for i, summary := range summaries {
				assertionFailures[i] = assertions.eval(st, summary.sessionID)
				if len(assertionFailures[i]) > 0 {
					anyFailed = true
				}
			}

			switch format {
			case checkFormatJUnit:
				if err := writeCheckJUnit(cmd.OutOrStdout(), summaries, signals, assertionFailures); err != nil {
					fmt.Fprintln(cmd.ErrOrStderr(), "mcpsnoop check:", err)
					// The report never reached the reader, so no verdict was delivered
					// whatever the traffic held. Same bucket as a log that would not load.
					return exitCode(2)
				}
				if checkFailed(summaries, signals) {
					anyFailed = true
				}
			case checkFormatSARIF:
				if err := writeCheckSARIF(cmd.OutOrStdout(), sessionLog, summaries, signals, assertionFailures); err != nil {
					fmt.Fprintln(cmd.ErrOrStderr(), "mcpsnoop check:", err)
					return exitCode(2)
				}
				if checkFailed(summaries, signals) {
					anyFailed = true
				}
			case checkFormatJSON:
				if err := writeCheckJSON(cmd.OutOrStdout(), sessionLog, summaries, signals, assertionFailures); err != nil {
					fmt.Fprintln(cmd.ErrOrStderr(), "mcpsnoop check:", err)
					return exitCode(2)
				}
				if checkFailed(summaries, signals) {
					anyFailed = true
				}
			default:
				for i, summary := range summaries {
					fmt.Fprintf(cmd.OutOrStdout(), "session %s: errors=%d invalid=%d warnings=%d mismatches=%d pending=%d late_results=%d deprecated=%d missing_frames=%d schema_findings=%d annotation_findings=%d duplicates=%d instruction_findings=%d injection_findings=%d deadline_findings=%d revision_findings=%d\n",
						summary.sessionID, summary.errors, summary.invalid, summary.warnings, summary.mismatches, summary.pending, summary.lateResults, summary.deprecated, summary.missingFrames, summary.schema.Count(), summary.annotations.Count(), len(summary.duplicates), len(summary.instruction), len(summary.injection), len(summary.deadline), len(summary.revision))
					if summary.baselineCreated {
						// No baseline existed, so this run trusted the current definitions
						// rather than verifying them. Say so, or an ephemeral CI reads green
						// while having checked nothing.
						fmt.Fprintln(cmd.OutOrStdout(), "recorded first-seen tool baseline (trusted, not verified)")
					}
					writeUnverifiedCoverage(cmd.OutOrStdout(), summary.drift)
					if summary.drift.BaselineError != "" {
						// A baseline problem is not itself drift, so report it plainly and let
						// it fail the run only when drift is the selected signal (see count).
						fmt.Fprintln(cmd.OutOrStdout(), "tool baseline error:", summary.drift.BaselineError)
					} else if !summary.drift.Empty() {
						writeToolDrift(cmd.OutOrStdout(), summary.drift)
					}
					if !summary.schema.Empty() {
						writeSchemaFindings(cmd.OutOrStdout(), summary.schema)
					}
					if !summary.annotations.Empty() {
						writeAnnotationFindings(cmd.OutOrStdout(), summary.annotations)
					}
					if len(summary.instruction) > 0 {
						writeInstructionFindings(cmd.OutOrStdout(), summary.instruction)
					}
					if len(summary.duplicates) > 0 {
						writeDuplicateCalls(cmd.OutOrStdout(), summary.duplicates)
					}
					if failed := summary.failed(signals); len(failed) > 0 {
						// The frames behind each failing signal, so a CI log says what
						// failed and where to look, not only how much.
						writeFrameFindings(cmd.OutOrStdout(), frameFindings(st, summary.sessionID), failed)
						fmt.Fprintf(cmd.OutOrStdout(), "check failed: %s\n", strings.Join(failed, ","))
						anyFailed = true
					}
					// Assertions carry their own message, so report each one.
					for _, msg := range assertionFailures[i] {
						fmt.Fprintln(cmd.OutOrStdout(), "assertion failed:", msg)
					}
				}
			}
			if anyFailed {
				return exitCode(1)
			}
			if format == checkFormatText {
				fmt.Fprintln(cmd.OutOrStdout(), "check passed")
			}
			return nil
		},
	}
	cmd.Flags().SortFlags = false
	cmd.Flags().StringVar(&failOn, "fail-on", "error,invalid,warn", "comma-separated signals to fail on, any of error, invalid, warn, mismatch, pending, late-result, duplicate, drift, loosened, deprecated, incomplete, schema, annotations, instruction, injection, deadline, revision")
	cmd.Flags().StringVar(&formatFlag, "format", string(checkFormatText), "output format, one of text, junit, sarif, or json")
	cmd.Flags().StringVar(&baselineDir, "baseline", "", "tool-baseline directory to compare against (default: the mcpsnoop state dir); point CI at a persisted or checked-in directory")
	cmd.Flags().DurationVar(&assertions.maxDuration, "max-duration", 0, "fail if any completed tool call exceeds this wall-clock duration, including time a user spent answering an elicitation (e.g. 500ms), disabled when zero")
	cmd.Flags().DurationVar(&assertions.maxServerDuration, "max-server-duration", 0, "fail if the server's own share of any completed tool call exceeds this duration, excluding time the client took to answer, disabled when zero")
	cmd.Flags().IntVar(&assertions.maxRoundTrips, "max-round-trips", 0, "fail if any tool call took more than this many requests, which multi round-trip requests make possible, disabled when zero")
	cmd.Flags().StringArrayVar(&assertions.expectTools, "expect-tool", nil, "fail if this tool was never called, repeatable")
	cmd.Flags().StringArrayVar(&assertions.forbidTools, "forbid-tool", nil, "fail if this tool was called, repeatable")
	cmd.Flags().IntVar(&assertions.maxToolDefBytes, "max-tool-def-bytes", 0, "fail if the advertised tool definitions weigh more than this many bytes in total, measured with insignificant whitespace removed, disabled when zero")
	cmd.Flags().IntVar(&assertions.maxTools, "max-tools", 0, "fail if the server advertises more tools than this, disabled when zero")
	cmd.Flags().IntVar(&assertions.maxToolDescBytes, "max-tool-desc-bytes", 0, "fail if any advertised tool's description is longer than this many bytes, disabled when zero")
	cmd.Flags().Float64Var(&assertions.bytesPerToken, "bytes-per-token", 0, "add an estimated token count beside every byte count in a context budget message, assuming this many bytes per token, off when zero")
	return cmd
}

// checkAssertions holds the first-class check assertions, evaluated per session
// on top of the signal counts.
type checkAssertions struct {
	// maxDuration is wall clock for the whole interaction and deliberately stays
	// that way. Under multi round-trip requests one tool call is several requests
	// and the seconds a person spent answering are inside the span, which is the
	// point: that interval is the one you most want to see. Redefining this flag
	// to measure only the server would quietly loosen every pipeline that already
	// sets it, so the two figures underneath get flags of their own that say what
	// they measure.
	maxDuration       time.Duration
	maxServerDuration time.Duration
	maxRoundTrips     int
	expectTools       []string
	forbidTools       []string
	// The context budgets judge the advertised tool list rather than the calls,
	// each off by default. maxToolDefBytes is for the whole list and
	// maxToolDescBytes for any one description. bytesPerToken adds an estimated
	// token count to a message when set, and changes nothing that is measured.
	maxToolDefBytes  int
	maxTools         int
	maxToolDescBytes int
	bytesPerToken    float64
}

// validate rejects a budget that could not be applied as written.
func (a checkAssertions) validate() error {
	if a.bytesPerToken < 0 {
		return errors.New("--bytes-per-token must be a positive number of bytes")
	}
	return nil
}

// eval returns one message per assertion the session violates, empty when all
// pass. A tool counts as called on any tools/call for it, whatever the outcome.
// The latency budget only judges calls that got a response, since a call that
// never did has no real latency and is the pending signal's job.
func (a checkAssertions) eval(st *store.Store, sessionID string) []string {
	if a.maxDuration <= 0 && a.maxServerDuration <= 0 && a.maxRoundTrips <= 0 && a.maxToolDefBytes <= 0 &&
		a.maxTools <= 0 && a.maxToolDescBytes <= 0 &&
		len(a.expectTools) == 0 && len(a.forbidTools) == 0 {
		return nil
	}
	calls := st.Calls(sessionID)
	called := make(map[string]bool)
	for _, c := range calls {
		if c.IsTool && c.ToolName != "" {
			called[c.ToolName] = true
		}
	}

	var failures []string
	if a.maxDuration > 0 {
		exceeded := 0
		var worstDuration time.Duration
		var worstTool string
		for _, c := range calls {
			if !c.IsTool || !c.Done() || c.State == store.Superseded || (c.State == store.Cancelled && !c.LateResult) {
				continue
			}
			duration := c.Duration()
			if duration <= a.maxDuration {
				continue
			}
			exceeded++
			if duration > worstDuration {
				worstDuration = duration
				worstTool = c.ToolName
			}
		}
		if exceeded > 0 {
			failures = append(failures, fmt.Sprintf("%d tool %s exceeded the %s budget (worst: tool %q took %s)",
				exceeded, callWord(exceeded), a.maxDuration, worstTool, worstDuration.Round(time.Millisecond)))
		}
	}
	if a.maxServerDuration > 0 || a.maxRoundTrips > 0 {
		failures = append(failures, a.evalInteractions(st, sessionID)...)
	}
	if a.maxToolDefBytes > 0 || a.maxTools > 0 || a.maxToolDescBytes > 0 {
		failures = append(failures, a.evalToolCost(st, sessionID)...)
	}
	for _, name := range a.expectTools {
		if !called[name] {
			failures = append(failures, fmt.Sprintf("expected tool %q was never called", name))
		}
	}
	for _, name := range a.forbidTools {
		if called[name] {
			failures = append(failures, fmt.Sprintf("forbidden tool %q was called", name))
		}
	}
	return failures
}

// evalInteractions judges the two figures underneath a wall-clock duration, the
// share the server held the operation for and how many requests it took.
//
// Both are read off frame timestamps and a link mcpsnoop already inferred, so
// neither guesses at intent, which is what a check has to be able to say. A tool
// call that never completed is skipped for the same reason --max-duration skips
// it: an operation still open has no latency to judge, and the pending signal is
// what reports it.
func (a checkAssertions) evalInteractions(st *store.Store, sessionID string) []string {
	var failures []string
	slowest, slowestTool, slowCount := time.Duration(0), "", 0
	mostTrips, tripsTool, tripsCount := 0, "", 0
	for _, in := range st.Interactions(sessionID) {
		if in.ToolName == "" {
			continue
		}
		// A round trip count needs no ending. Every request of the chain has already
		// happened, so a runaway one is countable while it is still running, and
		// that is the case the budget exists for: a server asking again and again is
		// exactly the operation nobody ever finishes. Skipping it made the assertion
		// silent on its own headline case.
		if a.maxRoundTrips > 0 && in.RoundTrips > a.maxRoundTrips {
			tripsCount++
			if in.RoundTrips > mostTrips {
				mostTrips, tripsTool = in.RoundTrips, in.ToolName
			}
		}
		// A latency does need one, which is the rule --max-duration already applies.
		// An operation still open has no round trip to judge, a superseded one was
		// never answered, and a cancelled one without a late result delivered
		// nothing. The pending signal is what reports those.
		if !in.Measurable() {
			continue
		}
		if a.maxServerDuration > 0 && in.ServerTime > a.maxServerDuration {
			slowCount++
			if in.ServerTime > slowest {
				slowest, slowestTool = in.ServerTime, in.ToolName
			}
		}
	}
	if slowCount > 0 {
		failures = append(failures, fmt.Sprintf("%d tool %s exceeded the %s server budget (worst: tool %q held for %s)",
			slowCount, callWord(slowCount), a.maxServerDuration, slowestTool, slowest.Round(time.Millisecond)))
	}
	if tripsCount > 0 {
		failures = append(failures, fmt.Sprintf("%d tool %s exceeded the %d round trip budget (worst: tool %q took %d)",
			tripsCount, callWord(tripsCount), a.maxRoundTrips, tripsTool, mostTrips))
	}
	return failures
}

// callWord picks the noun for a count, so a failure line reads as a sentence.
func callWord(n int) string {
	if n == 1 {
		return "call"
	}
	return "calls"
}

func parseCheckSignals(value string) (map[checkSignal]bool, error) {
	signals := make(map[checkSignal]bool)
	for _, part := range strings.Split(value, ",") {
		signal := checkSignal(strings.TrimSpace(part))
		switch signal {
		case checkError, checkInvalid, checkWarn, checkMismatch, checkPending, checkLateResult, checkDuplicate, checkDrift, checkLoosened, checkDeprecated, checkIncomplete, checkSchema, checkAnnotations, checkInstruction, checkInjection, checkDeadline, checkRevision:
			signals[signal] = true
		default:
			return nil, fmt.Errorf("--fail-on must contain error, invalid, warn, mismatch, pending, late-result, duplicate, drift, loosened, deprecated, incomplete, schema, annotations, instruction, injection, deadline, or revision, got %q", part)
		}
	}
	return signals, nil
}

func parseCheckOutputFormat(value string) (checkOutputFormat, error) {
	switch checkOutputFormat(strings.ToLower(strings.TrimSpace(value))) {
	case checkFormatText:
		return checkFormatText, nil
	case checkFormatJUnit:
		return checkFormatJUnit, nil
	case checkFormatSARIF:
		return checkFormatSARIF, nil
	case checkFormatJSON:
		return checkFormatJSON, nil
	default:
		return "", fmt.Errorf("--format must be text, junit, sarif, or json, got %q", value)
	}
}

// needsLineIndex reports whether a format points a reader at one line of the
// log, which is the only thing the per-frame index is for. It costs a map entry
// per captured frame held for the whole run, so a format that reports per
// session rather than per frame must not pay for it.
func (f checkOutputFormat) needsLineIndex() bool { return f == checkFormatSARIF }

// checkLog is a loaded session log plus where it came from. A SARIF result has
// to point at a file and a line, which neither the text nor the junit format
// ever needed, so the path and the per-frame line index travel beside the store.
// Both are empty for a stdin run, which has no artifact to point at.
type checkLog struct {
	store     *store.Store
	sessionID string
	// path is the one file read, and files says which file each session came
	// from when several were. Both are empty for stdin.
	path  string
	files map[string]string
	lines exporter.FrameLines
}

// fileOf names the file a session was read from, empty when it was stdin or the
// finding belongs to no one session of several files.
func (l checkLog) fileOf(sessionID string) string {
	if path, ok := l.files[sessionID]; ok {
		return path
	}
	return l.path
}

// keepCheckSession drops every session but one from a loaded log, and says
// whether the log held that one. A log that does not is left as it is, since
// the caller refuses rather than judge something else.
func keepCheckSession(st *store.Store, sessionID string) bool {
	present := false
	for _, h := range st.Sessions() {
		present = present || h.ID == sessionID
	}
	if !present {
		return false
	}
	for _, h := range st.Sessions() {
		if h.ID != sessionID {
			st.Delete(h.ID)
		}
	}
	return true
}

// loadCheckSessions reads what a check run judges. One argument or none is the
// single-log path every earlier release took. Several, or a directory, are read
// into one store as though they were one concatenated capture, which check
// already gates session by session, with every session remembering its file so
// a report can point at it.
func loadCheckSessions(cmd *cobra.Command, args []string, withLines bool) (checkLog, error) {
	if len(args) <= 1 {
		var arg string
		if len(args) == 1 {
			arg = args[0]
		}
		if info, err := os.Stat(arg); arg == "" || arg == "-" || err != nil || !info.IsDir() {
			return loadCheckSession(cmd, arg, withLines)
		}
	}
	var paths []string
	for _, arg := range args {
		if arg == "-" {
			return checkLog{}, errors.New("- reads one capture from stdin and cannot be combined with others")
		}
		found, err := capturePaths(arg)
		if err != nil {
			return checkLog{}, err
		}
		paths = append(paths, found...)
	}
	st, files, lines, err := exporter.LoadFilesLines(paths)
	if err != nil {
		return checkLog{}, err
	}
	log := checkLog{store: st, files: files}
	if withLines {
		log.lines = lines
	}
	if sessions := st.Sessions(); len(sessions) > 0 {
		log.sessionID = sessions[0].ID
	}
	if len(paths) == 1 {
		log.path = paths[0]
	}
	return log, nil
}

// capturePaths resolves one argument to the logs it names. A directory names
// every non-empty .jsonl directly inside it, in name order. An empty one is a
// trace file whose session never got traffic, the way --trace-file leaves one
// behind when nothing ever connected, so it is skipped rather than reported as
// a broken capture. A directory with no capture in it at all is an error, since
// a gate that passes having read nothing has approved nothing.
func capturePaths(arg string) ([]string, error) {
	info, err := os.Stat(arg)
	if err != nil || !info.IsDir() {
		path, err := exporter.ResolveSessionPath(arg)
		if err != nil {
			return nil, err
		}
		return []string{path}, nil
	}
	entries, err := os.ReadDir(arg)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, entry := range entries {
		if !entry.Type().IsRegular() || filepath.Ext(entry.Name()) != ".jsonl" {
			continue
		}
		if info, err := entry.Info(); err != nil || info.Size() == 0 {
			continue
		}
		paths = append(paths, filepath.Join(arg, entry.Name()))
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("%s: no capture in the directory", arg)
	}
	return paths, nil
}

// loadCheckSession reads the log a check or baseline run judges. withLines asks
// for the per-frame line index, which only a caller that has to name a line
// needs and which retains one map entry per captured frame until the run ends.
func loadCheckSession(cmd *cobra.Command, arg string, withLines bool) (checkLog, error) {
	if arg == "-" {
		st, sessionID, err := exporter.Load(cmd.InOrStdin(), "stdin")
		if err != nil {
			return checkLog{}, err
		}
		return checkLog{store: st, sessionID: sessionID}, nil
	}
	path, err := exporter.ResolveSessionPath(arg)
	if err != nil {
		return checkLog{}, err
	}
	if !withLines {
		st, sessionID, err := exporter.LoadFile(path)
		if err != nil {
			return checkLog{}, err
		}
		return checkLog{store: st, sessionID: sessionID, path: path}, nil
	}
	st, sessionID, lines, err := exporter.LoadFileLines(path)
	if err != nil {
		return checkLog{}, err
	}
	return checkLog{store: st, sessionID: sessionID, path: path, lines: lines}, nil
}

// summarizeCheck counts each signal for every session in the store, so a
// concatenated multi-session capture is gated as a whole rather than only its
// first session.
func summarizeCheck(st *store.Store, baselines *toolbaseline.Manager) []checkSummary {
	var summaries []checkSummary
	for _, header := range st.Sessions() {
		summary := checkSummary{
			sessionID:     header.ID,
			errors:        header.Errors,
			pending:       header.Pending,
			lateResults:   header.LateResults,
			missingFrames: header.MissingFrames,
		}
		if _, ok := st.ToolDefinitions(header.ID); ok {
			report, created, err := toolbaseline.ObserveSession(baselines, st, header.ID)
			if err != nil {
				// Drift is opt-in, so a corrupt baseline or a missing server label is
				// recorded per session rather than failing the whole command. It gates
				// the run only when drift is the selected signal.
				summary.drift = store.ToolDrift{BaselineError: err.Error()}
			} else {
				summary.drift = report
				summary.baselineCreated = created
			}
		}
		if report, ok := st.SchemaFindings(header.ID); ok {
			summary.schema = report
		}
		if report, ok := st.AnnotationFindings(header.ID); ok {
			summary.annotations = report
		}
		if findings, ok := st.InstructionFindings(header.ID); ok {
			summary.instruction = findings
		}
		summary.injection = st.InjectionFindings(header.ID)
		summary.deadline = deadlineFindings(st, header.ID)
		summary.revision = revisionFindings(st, header.ID)
		summary.duplicates = st.Duplicates(header.ID)
		for _, event := range st.Timeline(header.ID) {
			if event.Kind == store.EventInvalid {
				summary.invalid++
			}
			if event.Warning != "" {
				summary.warnings++
			}
			if event.RoutingMismatch {
				summary.mismatches++
			}
			if event.Deprecated != "" {
				summary.deprecated++
			}
		}
		summaries = append(summaries, summary)
	}
	return summaries
}

func checkFailed(summaries []checkSummary, selected map[checkSignal]bool) bool {
	for _, summary := range summaries {
		if len(summary.failed(selected)) > 0 {
			return true
		}
	}
	return false
}

// driftUnverified says why this run compared nothing against the tool baseline,
// and is empty when it did compare. Two causes, one consequence. A baseline that
// would not load is one. A baseline recorded for the first time is the other, and
// it is the ordinary state of an ephemeral CI, where the state directory starts
// empty on every run and every run is therefore a first run.
//
// The text and junit formats have always said so out loud. Saying so was not
// enough: a run that asked to fail on drift and then verified nothing still
// passed, which is exactly the reading the baseline mechanism exists to prevent.
// So a selected drift signal fails on either cause. Nothing changes for a run
// that did not select it.
func (s checkSummary) driftUnverified() string {
	if s.drift.BaselineError != "" {
		return "tool baseline error: " + s.drift.BaselineError
	}
	if s.baselineCreated {
		return "recorded first-seen tool baseline, so no tool definition was verified; " +
			"point --baseline at a directory that survives between runs"
	}
	return ""
}

// loosenedUnverified is driftUnverified for the loosened signal, which has one
// more way to have compared nothing. A baseline recorded before mcpsnoop kept
// annotations has no record of them, so it cannot say whether any loosened, and
// a run gated on exactly that question has to hear so rather than pass.
func (s checkSummary) loosenedUnverified() string {
	if why := s.driftUnverified(); why != "" {
		return why
	}
	if slices.Contains(s.drift.Unverified, store.DriftAnnotations) {
		return "the tool baseline predates annotation tracking, so no annotation was verified; " +
			"re-record it with mcpsnoop baseline --accept once you trust the current definitions"
	}
	return ""
}

func (s checkSummary) count(signal checkSignal) int {
	switch signal {
	case checkError:
		return s.errors
	case checkInvalid:
		return s.invalid
	case checkWarn:
		return s.warnings
	case checkMismatch:
		return s.mismatches
	case checkPending:
		return s.pending
	case checkLateResult:
		return s.lateResults
	case checkDuplicate:
		return len(s.duplicates)
	case checkDrift:
		// Not being able to verify is not the same as having verified and found
		// nothing, so it counts for a run that selected the drift signal.
		n := s.drift.Count()
		if s.driftUnverified() != "" {
			n++
		}
		return n
	case checkLoosened:
		// The drift rule for the same reason. A run that asked to fail on loosening
		// and then compared against nothing has not shown that nothing loosened.
		n := len(s.drift.LoosenedNames())
		if s.loosenedUnverified() != "" {
			n++
		}
		return n
	case checkDeprecated:
		return s.deprecated
	case checkIncomplete:
		return int(s.missingFrames)
	case checkSchema:
		return s.schema.Count()
	case checkAnnotations:
		return s.annotations.Count()
	case checkInstruction:
		return len(s.instruction)
	case checkInjection:
		return len(s.injection)
	case checkDeadline:
		return len(s.deadline)
	case checkRevision:
		return len(s.revision)
	default:
		return 0
	}
}

func (s checkSummary) failed(selected map[checkSignal]bool) []string {
	var failed []string
	for _, signal := range checkSignalOrder {
		if selected[signal] && s.count(signal) > 0 {
			failed = append(failed, string(signal))
		}
	}
	return failed
}
