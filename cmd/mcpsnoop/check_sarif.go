package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/kerlenton/mcpsnoop/internal/exporter"
	"github.com/kerlenton/mcpsnoop/internal/store"
	"github.com/kerlenton/mcpsnoop/internal/wiretext"
)

const (
	// sarifSchema is the URI code scanning documents for a 2.1.0 log. The OASIS
	// repository's own copy has moved twice and the path most producers still
	// emit is a 404, which leaves a schema-aware reader with nothing to resolve.
	sarifSchema  = "https://json.schemastore.org/sarif-2.1.0.json"
	sarifVersion = "2.1.0"
	// sarifDriverName and sarifInformationURI name the tool a code-scanning alert
	// is attributed to, so both stay fixed regardless of how the binary was built.
	sarifDriverName     = "mcpsnoop"
	sarifInformationURI = "https://github.com/kerlenton/mcpsnoop"
	// sarifAssertionRuleID covers the --max-duration, --expect-tool and
	// --forbid-tool failures, which are not signals and so have no signal name.
	sarifAssertionRuleID = "mcpsnoop/assertion"
	// sarifTruncationRuleID reports the report's own limit having been reached.
	// It is not a signal either, and it describes this file rather than the
	// traffic, but a reader who is not told the list was cut reads it as the
	// whole story.
	sarifTruncationRuleID = "mcpsnoop/report-truncated"
	// sarifFingerprintKey is versioned, so a later change to how a finding is
	// identified starts a fresh alert rather than silently rewriting the history
	// of the alerts raised under the old scheme.
	sarifFingerprintKey = "mcpsnoopFinding/v1"

	sarifLevelError   = "error"
	sarifLevelWarning = "warning"
	sarifLevelNote    = "note"

	// sarifMaxResults caps the results one run emits. Code scanning rejects a
	// file outright above 25,000 results in a run and displays only the top 5,000
	// of what it does accept, so an unbounded report either never reaches the
	// Security tab or arrives silently cut. A capture can pass both thresholds
	// without being pathological: one systematically misconfigured gateway yields
	// two findings per request.
	sarifMaxResults = 5000
)

type sarifLog struct {
	Schema  string     `json:"$schema"`
	Version string     `json:"version"`
	Runs    []sarifRun `json:"runs"`
}

type sarifRun struct {
	Tool    sarifTool     `json:"tool"`
	Results []sarifResult `json:"results"`
}

type sarifTool struct {
	Driver sarifDriver `json:"driver"`
}

type sarifDriver struct {
	Name           string      `json:"name"`
	Version        string      `json:"version"`
	InformationURI string      `json:"informationUri"`
	Rules          []sarifRule `json:"rules"`
}

// sarifRule carries help as well as the two descriptions, because code scanning
// marks help.text required and renders it as the alert's "how to fix" panel. A
// rule without one leaves that panel empty on every alert mcpsnoop raises.
type sarifRule struct {
	ID               string       `json:"id"`
	Name             string       `json:"name"`
	ShortDescription sarifMessage `json:"shortDescription"`
	FullDescription  sarifMessage `json:"fullDescription"`
	Help             sarifMessage `json:"help"`
}

type sarifMessage struct {
	Text string `json:"text"`
}

type sarifResult struct {
	RuleID    string          `json:"ruleId"`
	RuleIndex int             `json:"ruleIndex"`
	Level     string          `json:"level"`
	Message   sarifMessage    `json:"message"`
	Locations []sarifLocation `json:"locations,omitempty"`
	// PartialFingerprints identifies the finding rather than where it landed, so
	// a consumer that reads the key can recognise the same finding in a later
	// report over the same capture. Code scanning is not that consumer: it
	// computes its own primaryLocationLineHash and ignores tool-defined keys, so
	// this is written for everything else that reads SARIF.
	PartialFingerprints map[string]string `json:"partialFingerprints"`
}

type sarifLocation struct {
	PhysicalLocation sarifPhysicalLocation `json:"physicalLocation"`
}

type sarifPhysicalLocation struct {
	ArtifactLocation sarifArtifactLocation `json:"artifactLocation"`
	Region           *sarifRegion          `json:"region,omitempty"`
}

type sarifArtifactLocation struct {
	URI string `json:"uri"`
}

type sarifRegion struct {
	StartLine int `json:"startLine"`
}

func writeCheckSARIF(w io.Writer, log checkLog, summaries []checkSummary, selected map[checkSignal]bool, assertionFailures [][]string) error {
	payload := buildCheckSARIF(log, summaries, selected, assertionFailures, appVersion())
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	if _, err := w.Write(data); err != nil {
		return err
	}
	_, err = io.WriteString(w, "\n")
	return err
}

// buildCheckSARIF renders every finding of the run as one result. It emits a
// single run for the whole file rather than one per session: code scanning caps
// a SARIF file at 20 runs and a concatenated capture can hold more sessions than
// that, so the session id rides on each result instead.
func buildCheckSARIF(log checkLog, summaries []checkSummary, selected map[checkSignal]bool, assertionFailures [][]string, version string) sarifLog {
	rules := checkSARIFRules()
	ruleIndex := make(map[string]int, len(rules))
	for i, rule := range rules {
		ruleIndex[rule.ID] = i
	}
	b := &sarifBuilder{
		uriOf:     func(sessionID string) string { return sarifArtifactURI(log.fileOf(sessionID)) },
		lines:     log.lines,
		selected:  selected,
		ruleIndex: ruleIndex,
		// Non-nil, so a clean run marshals "results": [] and not null. The empty
		// array is what tells code scanning that the alerts it still holds are fixed.
		results: []sarifResult{},
	}
	for i, summary := range summaries {
		b.session(log.store, summary)
		if i >= len(assertionFailures) {
			continue
		}
		for _, msg := range assertionFailures[i] {
			// An assertion runs only because the user asked for it and it fails the
			// run outright, so it is never a note. It also has no frame: it judges the
			// session as a whole.
			b.add(summary.sessionID, sarifAssertionRuleID, sarifLevelError,
				fmt.Sprintf("session %s: %s", summary.sessionID, msg), msg, 0)
		}
	}
	if found := len(b.results); found > sarifMaxResults {
		dropped := b.truncate()
		// A warning, not an error: the gate has already decided whether this run
		// passes, and a report that turned a green run red on its own would be the
		// reporter overruling it. A note would be ranked below every finding if code
		// scanning ever had to cut the list further, which is exactly when it must
		// survive.
		b.add("", sarifTruncationRuleID, sarifLevelWarning,
			fmt.Sprintf("the capture holds %d findings, more than a code-scanning upload accepts in one run, so %d of them were left out of this report; the text and junit formats report all of them",
				found, dropped),
			"report-truncated", 0)
	}
	return sarifLog{
		Schema:  sarifSchema,
		Version: sarifVersion,
		Runs: []sarifRun{{
			Tool: sarifTool{Driver: sarifDriver{
				Name:           sarifDriverName,
				Version:        version,
				InformationURI: sarifInformationURI,
				Rules:          rules,
			}},
			Results: b.results,
		}},
	}
}

// sarifBuilder accumulates the results of one run.
type sarifBuilder struct {
	uriOf     func(sessionID string) string
	lines     exporter.FrameLines
	selected  map[checkSignal]bool
	ruleIndex map[string]int
	results   []sarifResult
}

// session appends every finding of one session, in a fixed order so two runs
// over the same log produce byte-identical output.
func (b *sarifBuilder) session(st *store.Store, summary checkSummary) {
	sessionID := summary.sessionID
	if why := summary.driftUnverified(); why != "" && summary.drift.BaselineError == "" && b.selected[checkDrift] {
		// Only when the run asked to be gated on drift. A code-scanning alert is a
		// thing somebody has to dismiss by hand, and it outlives the run that filed
		// it; a first-seen baseline is the ordinary state of an ephemeral CI, so
		// filing one unconditionally opened an alert on every clean run for ever.
		// It is also a fact about the run rather than about the traffic, which is
		// what a text summary is for. Where the gate does care, the level follows
		// the gate, the way every other result here does.
		//
		// A baseline error is filed below instead, at the line of the tool list.
		b.add(sessionID, sarifRuleID(checkDrift), b.level(checkDrift),
			fmt.Sprintf("session %s: %s", sessionID, why),
			"baseline-unverified", 0)
	}
	if why := summary.loosenedUnverified(); why != "" && b.selected[checkLoosened] {
		// The same reasoning as drift. The gate counts an unverified baseline for a
		// run that asked about loosening, so the report has to carry a result for it.
		b.add(sessionID, sarifRuleID(checkLoosened), b.level(checkLoosened),
			fmt.Sprintf("session %s: %s", sessionID, why),
			"baseline-unverified", 0)
	}

	var toolListSeq uint64
	for _, event := range st.Timeline(sessionID) {
		if event.Kind == store.EventResponse && event.Call != nil && event.Call.Method == "tools/list" {
			// The last page, not the first: a paginated listing is only complete after
			// it, and drift compares the complete list.
			toolListSeq = event.Seq
		}
	}
	for _, f := range frameFindings(st, sessionID) {
		b.frame(sessionID, f.signal, fmt.Sprintf("session %s frame %d: %s", sessionID, f.seq, f.text), f.seq)
	}

	// One result per repeated call, the unit the gate counts, anchored at the
	// request that repeated it.
	for _, d := range summary.duplicates {
		b.frame(sessionID, checkDuplicate,
			fmt.Sprintf("session %s frame %d: %s", sessionID, d.Seq, duplicateFindingText(d)), d.Seq)
	}

	// Drift and a baseline error both concern the advertised tool list, so both
	// anchor at the response that carried it. A stdin run, or one whose log holds
	// no tools/list response, simply gets no region.
	driftLevel := b.level(checkDrift)
	if summary.drift.BaselineError != "" {
		// A baseline that could not be read is not a tool change. Saying otherwise
		// sends the reader after something that never happened.
		b.add(sessionID, sarifRuleID(checkDrift), driftLevel,
			fmt.Sprintf("session %s: tool baseline error: %s", sessionID, summary.drift.BaselineError),
			"baseline-error", toolListSeq)
	}
	// Looped over store.ToolDriftKinds so a kind the gate counts cannot go
	// unreported here, leaving a failing run with no result to act on.
	for _, kind := range store.ToolDriftKinds {
		for _, name := range summary.drift.Names(kind) {
			b.add(sessionID, sarifRuleID(checkDrift), driftLevel,
				fmt.Sprintf("session %s: %s", sessionID, driftFindingText(name, kind)),
				string(kind)+"/"+name, toolListSeq)
		}
	}

	// One result per loosened tool, the unit the gate counts, with every hint that
	// moved spelled out, so the alert says what changed rather than that something did.
	loosenedLevel := b.level(checkLoosened)
	for _, name := range summary.drift.LoosenedNames() {
		b.add(sessionID, sarifRuleID(checkLoosened), loosenedLevel,
			fmt.Sprintf("session %s: %s", sessionID, loosenedFindingText(name, summary.drift.Shifts[name])),
			"loosened/"+name, toolListSeq)
	}

	// Looped over store.ObservationalSchemaKinds for the reason the drift loop
	// above is looped over store.ToolDriftKinds: a kind the gate counts must not
	// go unreported here. Anchored at the tools/list response, since that is the
	// frame the schema was advertised on.
	schemaLevel := b.level(checkSchema)
	for _, kind := range store.ObservationalSchemaKinds {
		for _, name := range summary.schema.Names(kind) {
			b.add(sessionID, sarifRuleID(checkSchema), schemaLevel,
				fmt.Sprintf("session %s: %s", sessionID, schemaFindingText(name, kind)),
				string(kind)+"/"+name, toolListSeq)
		}
	}

	// Looped over store.ObservationalAnnotationKinds for the same reason, and
	// anchored at the tools/list response that advertised the annotations. The
	// violation is not among them, since it is already a warning on that frame.
	annotationsLevel := b.level(checkAnnotations)
	for _, kind := range store.ObservationalAnnotationKinds {
		for _, name := range summary.annotations.Names(kind) {
			b.add(sessionID, sarifRuleID(checkAnnotations), annotationsLevel,
				fmt.Sprintf("session %s: %s", sessionID, annotationFindingText(name, kind)),
				string(kind)+"/"+name, toolListSeq)
		}
	}

	// One result per description that instructs the model, anchored at the
	// tools/list response that advertised it.
	instructionLevel := b.level(checkInstruction)
	for _, f := range summary.instruction {
		b.add(sessionID, sarifRuleID(checkInstruction), instructionLevel,
			fmt.Sprintf("session %s: %s", sessionID, contentFindingText(f)),
			"instruction/"+f.Tool, toolListSeq)
	}

	if summary.missingFrames > 0 {
		// The dropped frames never reached the log, so there is no line to point at.
		b.add(sessionID, sarifRuleID(checkIncomplete), b.level(checkIncomplete),
			checkSignalFailureReason(sessionID, checkIncomplete, int(summary.missingFrames)),
			"missing-frames", 0)
	}
}

// frame appends a finding anchored at one captured frame.
func (b *sarifBuilder) frame(sessionID string, signal checkSignal, message string, seq uint64) {
	b.add(sessionID, sarifRuleID(signal), b.level(signal), message, strconv.FormatUint(seq, 10), seq)
}

// add appends one result. anchor identifies the finding for its fingerprint and
// is deliberately never the line number: a line moves whenever anything above it
// changes, and a fingerprint that moved with it would close the alert and reopen
// the same finding as a new one. A seq of zero means the finding has no frame,
// which both transports leave free by numbering from one.
func (b *sarifBuilder) add(sessionID, ruleID, level, message, anchor string, seq uint64) {
	result := sarifResult{
		RuleID:    ruleID,
		RuleIndex: b.ruleIndex[ruleID],
		Level:     level,
		Message:   sarifMessage{Text: message},
		PartialFingerprints: map[string]string{
			sarifFingerprintKey: sarifFingerprint(sessionID, ruleID, anchor),
		},
	}
	if uri := b.uriOf(sessionID); uri != "" {
		physical := sarifPhysicalLocation{ArtifactLocation: sarifArtifactLocation{URI: uri}}
		if seq != 0 {
			if line, ok := b.lines.Line(sessionID, seq); ok {
				physical.Region = &sarifRegion{StartLine: line}
			}
		}
		result.Locations = []sarifLocation{{PhysicalLocation: physical}}
	}
	b.results = append(b.results, result)
}

// truncate cuts the report down to what a code-scanning upload will carry and
// returns how many results were left out. The findings the gate failed on go
// first, since a note dropped in favour of an error costs a reader nothing they
// were going to act on, and one slot is held back for the result that says the
// list was cut.
func (b *sarifBuilder) truncate() int {
	kept := make([]sarifResult, 0, sarifMaxResults)
	// Two ordered passes rather than a sort, so results keep the order they were
	// found in within a level and two runs over one log stay byte-identical.
	for _, level := range []string{sarifLevelError, sarifLevelWarning, sarifLevelNote} {
		for _, result := range b.results {
			if len(kept) == sarifMaxResults-1 {
				break
			}
			if result.Level == level {
				kept = append(kept, result)
			}
		}
	}
	dropped := len(b.results) - len(kept)
	b.results = kept
	return dropped
}

// level ties the report to the gate: a signal named in --fail-on is an error,
// one outside it a note, which surfaces the observation without asserting that
// anyone must act on it.
func (b *sarifBuilder) level(signal checkSignal) string {
	if b.selected[signal] {
		return sarifLevelError
	}
	return sarifLevelNote
}

func sarifRuleID(signal checkSignal) string { return "mcpsnoop/" + string(signal) }

// checkSARIFRules is one rule per signal in checkSignalOrder plus one for the
// assertions, so a signal added to that list reaches the report. Every rule is
// declared on every run, clean or not: a consumer closes an alert only when it
// sees the rule again without its result, so a rule that vanished from a green
// run would leave its fixed finding open forever.
func checkSARIFRules() []sarifRule {
	rules := make([]sarifRule, 0, len(checkSignalOrder)+2)
	for _, signal := range checkSignalOrder {
		name, short, full, help := checkSARIFSignalRule(signal)
		rules = append(rules, sarifRule{
			ID:               sarifRuleID(signal),
			Name:             name,
			ShortDescription: sarifMessage{Text: short},
			FullDescription:  sarifMessage{Text: full},
			Help:             sarifMessage{Text: help},
		})
	}
	return append(rules, sarifRule{
		ID:               sarifAssertionRuleID,
		Name:             "AssertionFailure",
		ShortDescription: sarifMessage{Text: "The session violates an asserted contract"},
		FullDescription:  sarifMessage{Text: "A check assertion failed: a completed tool call exceeded a latency or round-trip budget, the advertised tool list exceeded a context budget, a tool that had to be called never was, or a forbidden tool was."},
		Help:             sarifMessage{Text: "The result names which assertion failed and what the run actually did. Either the run stopped meeting the contract, or the contract has moved on and the flag on the check step needs updating."},
	}, sarifRule{
		ID:               sarifTruncationRuleID,
		Name:             "ReportTruncated",
		ShortDescription: sarifMessage{Text: "The capture held more findings than this report carries"},
		FullDescription:  sarifMessage{Text: "Code scanning refuses a run holding more than 25,000 results and displays only the top 5,000 of what it accepts, so mcpsnoop caps the report and says how many findings it left out. The findings the gate failed on are kept first."},
		Help:             sarifMessage{Text: "Run mcpsnoop check over the same capture with the default text format, or with --format junit, to see every finding. A capture this large usually means one systematic fault repeating, so fixing the first few findings tends to clear most of the rest."},
	})
}

func checkSARIFSignalRule(signal checkSignal) (name, short, full, help string) {
	switch signal {
	case checkError:
		return "CallError", "A call ended in an error",
			"A request was answered with a JSON-RPC error, or with a result marked isError, or its task ended in a failure. It is the same axis the session error count and the CI gate read.",
			"Open the frame the result points at and read what the server actually said, which the message carries verbatim. A run that exercises failure paths on purpose can drop error from --fail-on, or capture only the traffic under test."
	case checkInvalid:
		return "InvalidFrame", "A frame is not valid JSON-RPC",
			"A frame on the protocol channel could not be parsed as JSON-RPC, which usually means something wrote to the transport that is not part of the protocol, or the stream is corrupted. A client switching a stdio connection to HTTP/2 counts here as well, since the capture ends at that frame.",
			"On stdio this is almost always a server logging to stdout, which the transport reserves for the protocol. Send that output to stderr instead. If the frame is JSON-RPC that mcpsnoop could not parse, the line the result points at is the whole evidence. Where the message says the client switched the connection to HTTP/2, the session itself is fine and the capture is what stopped."
	case checkWarn:
		return "ProtocolWarning", "A frame violates a protocol expectation",
			"A frame breaks an expectation the MCP or JSON-RPC specification sets, such as reusing an id already in flight, answering one id twice, or replying with neither result nor error.",
			"The message names the expectation and the frame that broke it. Fix the side that emitted the frame; mcpsnoop only observes, so nothing on the proxy changes this. A warning fails the gate by default, so a warning you accept has to leave --fail-on explicitly."
	case checkMismatch:
		return "RoutingMismatch", "A routing header disagrees with the body",
			"An Mcp-Method, Mcp-Name, Mcp-Param-* or MCP-Protocol-Version header disagrees with the request body, rides a batch, or is missing where the negotiated revision requires it. A server's own -32020 rejection counts as the same condition.",
			"A gateway routing on the headers and a server reading the body are now looking at two different requests, so this is worth treating as a routing fault rather than cosmetics. The message names which header disagrees and with what."
	case checkPending:
		return "PendingCall", "A call never got a response",
			"A request was captured with no response before the capture ended, so the caller was left waiting. Only a request that was still open at the end of the session counts.",
			"Either the server never answered, or the capture stopped first. Check the end of the log before treating it as a hang, since a capture cut short leaves every in-flight call pending."
	case checkLateResult:
		return "LateResult", "A response arrived after its request was cancelled",
			"The client cancelled a request and the server answered it anyway. The spec says a server receiving a cancellation SHOULD not send a response for it and that a client SHOULD ignore one that arrives, so this is wasted work on both sides rather than a protocol violation, which is why it is not in the default gate.",
			"The message carries how long after the cancellation the answer arrived. A short delay is the race the specification allows for, since a cancellation can reach a server that has already replied. A long one means the server carried on working after being told to stop."
	case checkDuplicate:
		return "DuplicateCall", "A tool call was repeated before the first attempt's outcome was known",
			"The client sent a tool call again, with the same arguments, after cancelling an identical call or while one was still unanswered. A server may finish work it was asked to cancel, and an answer can be lost on the way back, so a tool that does not declare idempotentHint may have done its work twice. MCP says nothing about retrying a tool call. Tools declared read-only or idempotent are not reported, and neither is a retry the wire shows did no extra work.",
			"The result names the tool, the frame that repeated the call and the attempt it repeated, and says it ran twice when the server answered both. Make the tool safe to repeat and declare idempotentHint, have the server recognise a repeat by a key carried in the arguments, or have the client learn the first attempt's outcome before sending it again."
	case checkDrift:
		return "ToolDefinitionDrift", "An advertised tool definition changed after approval",
			"An advertised tool differs from the trusted first-seen baseline for its server label in its description, title, input or output schema, annotations or icons, or a tool was added or removed. A baseline that could not be read is reported here too, since drift could not be verified.",
			"Read the change before accepting it: a description is a prompt an agent obeys, so rewriting one silently is how a trusted tool is repurposed. If the change is intended, re-record the baseline with mcpsnoop baseline. If the baseline could not be read at all, nothing was verified this run."
	case checkDeprecated:
		return "DeprecatedFeature", "A frame uses a deprecated protocol feature",
			"A frame uses a feature the MCP specification has deprecated. Nothing is broken today, but the feature is on its way out and the traffic will need changing.",
			"The message names the feature and what replaced it. Nothing fails until the feature is removed, so this is a note unless deprecated is named in --fail-on."
	case checkSchema:
		return "SchemaFinding", "An advertised tool schema uses something that travels badly",
			"A tool's inputSchema or outputSchema declares a dialect other than the 2020-12 the revision defaults to, or uses a composition keyword, a reference, or a property with no way of saying what it accepts. None of it is a violation, which is why it is not in the default gate; each one is a place two clients can read the same schema differently.",
			"The result names the tool and what it uses. Nothing here is wrong on the wire, so treat it as portability rather than a bug: a schema that only your own client has to read can keep all of it. An inputSchema with no object root is the one real violation and is reported as a warning on the tools/list frame instead."
	case checkLoosened:
		return "AnnotationsLoosened", "A tool's annotations now claim less risk than the baseline trusted",
			"Since the baseline was approved, a tool turned read-only, stopped calling itself destructive, became safe to retry, narrowed itself to a closed world, or sent a hint that is no longer a boolean. Clients act on these hints. VS Code skips its confirmation for a read-only tool, Codex in its default approval mode runs one without asking, and Claude Code runs it beside other calls, so a loosened hint can switch off a check nobody agreed to switch off.",
			"The result names the tool and each hint with its old and new value. If the server really changed what the tool does, review it and run mcpsnoop baseline --accept. If the tool still does what it did, the server is now understating it, and the hint is what to fix. A change that only adds risk is reported by drift and never here."
	case checkAnnotations:
		return "AnnotationFinding", "A tool declares its behaviour badly or not at all",
			"A tool carries no behaviour hint, leaves out one of readOnlyHint, destructiveHint and openWorldHint, or claims to be read-only and destructive at once. None of it is a protocol violation, which is why it is not in the default gate. Each one changes what clients do, since a tool without hints is taken to write, to destroy and to reach the open world. A hint of the wrong type is a violation, and is reported as a warning instead.",
			"The result names the tool and what it is missing or gets wrong. Declaring every hint as a boolean, true or false, is what lets clients skip confirmations for tools that only read and run them side by side, and ChatGPT's app review requires readOnlyHint, destructiveHint and openWorldHint explicitly."
	case checkIncomplete:
		return "IncompleteCapture", "Frames were dropped, so the capture understates the session",
			"Envelopes were dropped upstream, inferred from gaps in the per-session sequence numbers. Every other signal is then a floor rather than a total, because the dropped frames were never judged.",
			"Every other count in this report is a floor, not a total, so a green run over an incomplete capture proves less than it looks. Frames are dropped when a sink cannot keep up, so a slow or blocked sink is the first place to look."
	case checkInstruction:
		return "DescriptionInstructs", "A tool description tells the model how to behave",
			"An advertised tool's description says what the model should do rather than what the tool does, such as always calling the tool, never refusing, or disregarding its own guidelines. Guidance about calling a tool is legitimate and only a narrow set of phrases is recognised, which is why it is not in the default gate.",
			"The result names the tool and the phrase. A description is a prompt the agent obeys, so one that steers the model changes how every tool on that server gets used. If the wording is guidance about calling the tool, describe what the tool does instead. If it is not, the server is steering the model and the description is what to change."
	case checkRevision:
		return "NoCurrentRevision", "The server did not list the current protocol revision",
			"The client asked the server to discover itself, which the 2026-07-28 revision makes mandatory, and the answer did not list that revision: the method was not found, the request was refused, or the server named only older ones. The server still works with clients that keep the older handshake, and a capture that never asked gets no verdict.",
			"The result says which of the three happened, and the frame that says it. A server on an SDK release older than 2026-07-28 needs the SDK update, and one that answers Method not found on purpose serves only the older revisions. Either way a client that probes first falls back on every session."
	case checkDeadline:
		return "CallPastClientLimit", "A call ran past a wait its client applies",
			"An answered call took longer than its client waits by default: a server that took more than 30 seconds to start for Claude Code, or any request to an HTTP server that took more than 60 seconds. Every wait is a default the user can change, and only a client whose documented limits are known gets a verdict.",
			"The result names the call, how long it took and how long the client gives it. Start a stdio server from the installed program rather than a package runner, or make the server answer sooner. A user can raise the wait, but one who has to is a user the server lost first."
	case checkInjection:
		return "ContentAddressesModel", "A tool result or a server log carries text addressed to the model",
			"A tool result, a log notification or a line of stderr opens a system or instruction block, holds two or more phrases addressed to the model, or holds invisible characters such as bidi controls or tag characters. A server may return whatever a document holds, so the finding says the text is there and not that the server wrote it, which is why it is not in the default gate.",
			"Open the frame the result points at. Text that reaches the model from a tool result is as readable by the model as its own instructions, and a read-only tool is no protection against it. If the server wrote it, that is a tool to stop using. If a document did, the tool's output is input the model should not trust blindly."
	}
	// Deliberately generic, and deliberately covered by a test that walks
	// checkSignalOrder, because a signal reaching a code-scanning alert under a
	// placeholder description is worse than one that never reaches it at all.
	return string(signal), "An mcpsnoop check signal", "A signal reported by mcpsnoop check.", "See the mcpsnoop documentation."
}

// sarifErrorDetail says why a call is counted as failed, preferring the server's
// own words to a restatement of the flag.
func sarifErrorDetail(call store.CallView) string {
	switch {
	case call.Err != nil:
		return fmt.Sprintf("%s (code %d)", call.Err.Message, call.Err.Code)
	case call.ToolErr:
		return "the result is marked isError"
	}
	return "the call failed"
}

// sarifCallSubject names a call the way the reader saw it on the wire, tool name
// included when there is one, since "tools/call" alone identifies nothing.
func sarifCallSubject(call store.CallView) string {
	method := call.Method
	if method == "" {
		method = "call"
	}
	if call.IsTool && call.ToolName != "" {
		method = fmt.Sprintf("%s %s", method, call.ToolName)
	}
	if call.ID == "" {
		return method
	}
	return fmt.Sprintf("%s (id %s)", method, call.ID)
}

// sarifCallKey identifies one correlated call. The id alone would not: a client
// may reuse an id once the earlier call is settled, and the two are separate
// findings.
func sarifCallKey(call store.CallView) string {
	return string(call.ReqDir) + "\x00" + call.ID + "\x00" + strconv.FormatInt(call.Start.UnixNano(), 10)
}

// sarifFingerprint identifies a finding by what it is, never by where it landed
// in the file, so re-running check over a capture whose lines have moved
// produces the same value.
func sarifFingerprint(sessionID, ruleID, anchor string) string {
	sum := sha256.Sum256([]byte(sessionID + "\x00" + ruleID + "\x00" + anchor))
	return hex.EncodeToString(sum[:8])
}

// sarifArtifactURI turns the session log path into the URI a result points at.
// Code scanning resolves a relative URI against the root of the repository it
// analysed, so a log under the working directory is reported relative to it,
// which is right whenever check runs at the root of the checkout as a workflow
// step does by default. A log outside cannot honestly be given a relative path,
// so it gets an absolute file: URI; code scanning converts that back against the
// checkout when it can and otherwise leaves the alert without source context
// rather than dropping it.
func sarifArtifactURI(path string) string {
	if path == "" {
		return ""
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	if wd, err := os.Getwd(); err == nil {
		if rel, err := filepath.Rel(wd, abs); err == nil && !sarifEscapes(rel) {
			// Through net/url so a space or a '#' in a directory name is escaped
			// rather than silently truncating the URI.
			return (&url.URL{Path: filepath.ToSlash(rel)}).String()
		}
	}
	slash := filepath.ToSlash(abs)
	if !strings.HasPrefix(slash, "/") {
		// A Windows path (C:/logs/session.jsonl) needs the leading slash that makes
		// it file:///C:/logs/session.jsonl.
		slash = "/" + slash
	}
	return (&url.URL{Scheme: "file", Path: slash}).String()
}

// sarifEscapes reports whether a relative path climbs out of the directory it
// was computed against. Matching on a ".." prefix alone would also catch a
// legitimate "..data" directory.
func sarifEscapes(rel string) bool {
	return rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// duplicateFindingText says what one repeated call amounts to, written so the
// JSON report and a SARIF result word it the same way.
func duplicateFindingText(d store.DuplicateCall) string {
	return fmt.Sprintf("tool %q %s", d.Tool, d.Phrase())
}

func driftFindingText(tool string, kind store.ToolDriftKind) string {
	return fmt.Sprintf("tool %q %s", tool, driftLabel(kind))
}

// loosenedFindingText spells out every hint that moved, so a reader is told what
// changed rather than that something did.
func loosenedFindingText(tool string, shift store.AnnotationShift) string {
	var moved []string
	for _, c := range shift.Loosened {
		// A malformed value is quoted from the wire, so it is escaped here the way
		// every text report escapes it.
		moved = append(moved, fmt.Sprintf("%s %s → %s", c.Hint, wiretext.OneLine(c.From), wiretext.OneLine(c.To)))
	}
	return fmt.Sprintf("tool %q annotations loosened since the baseline, %s", tool, strings.Join(moved, ", "))
}

func schemaFindingText(tool string, kind store.SchemaFindingKind) string {
	return fmt.Sprintf("tool %q schema uses %s", tool, kind)
}

func annotationFindingText(tool string, kind store.AnnotationFindingKind) string {
	return fmt.Sprintf("tool %q %s", tool, annotationFindingPhrase(kind))
}

// annotationFindingPhrase is how a result describes one annotation finding,
// written to follow the tool's name.
func annotationFindingPhrase(kind store.AnnotationFindingKind) string {
	switch kind {
	case store.AnnotationsMissing:
		return "declares no behaviour hint, so clients take it to write, to destroy and to reach the open world"
	case store.AnnotationsImplicit:
		return "leaves one of readOnlyHint, destructiveHint and openWorldHint to its default"
	case store.AnnotationsContradictory:
		return "claims readOnlyHint and destructiveHint at once, which clients resolve differently"
	}
	return string(kind)
}
