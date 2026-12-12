package main

import (
	"encoding/json"
	"io"

	"github.com/kerlenton/mcpsnoop/internal/store"
)

// checkJSONVersion is the version of the report's shape. It moves when a field
// changes meaning or goes away, and never when one is added.
const checkJSONVersion = 1

type checkJSONReport struct {
	SchemaVersion int                `json:"schema_version"`
	Outcome       string             `json:"outcome"`
	FailedSignals []string           `json:"failed_signals"`
	Sessions      []checkJSONSession `json:"sessions"`
}

// checkJSONSession is one session's verdict. It names what failed and every
// finding behind the counts, so a consumer needs no second run to act on either.
type checkJSONSession struct {
	ID         string             `json:"id"`
	Label      string             `json:"label,omitempty"`
	File       string             `json:"file,omitempty"`
	Failed     []string           `json:"failed"`
	Counts     map[string]int     `json:"counts"`
	Findings   []checkJSONFinding `json:"findings"`
	Assertions []string           `json:"assertions"`
	Baseline   checkJSONBaseline  `json:"baseline"`
}

// checkJSONFinding is one finding in the words the other formats use. Seq is the
// frame it is anchored at, left out when it has none, and Tool and Kind are set
// for a finding about an advertised tool.
type checkJSONFinding struct {
	Signal string `json:"signal"`
	Seq    uint64 `json:"seq,omitempty"`
	Tool   string `json:"tool,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Text   string `json:"text"`
}

// checkJSONBaseline says what the tool baseline was worth to this run. Created
// is true when the run recorded a first-seen baseline and so verified nothing.
type checkJSONBaseline struct {
	Created    bool     `json:"created"`
	Unverified []string `json:"unverified,omitempty"`
	Error      string   `json:"error,omitempty"`
}

func writeCheckJSON(w io.Writer, log checkLog, summaries []checkSummary, selected map[checkSignal]bool, assertionFailures [][]string) error {
	payload := buildCheckJSON(log, summaries, selected, assertionFailures)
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

// buildCheckJSON renders the run as one document. It carries no timestamp and
// no tool version, so two runs over one log produce the same bytes.
func buildCheckJSON(log checkLog, summaries []checkSummary, selected map[checkSignal]bool, assertionFailures [][]string) checkJSONReport {
	labels := make(map[string]string)
	for _, header := range log.store.Sessions() {
		labels[header.ID] = header.Label
	}
	report := checkJSONReport{
		SchemaVersion: checkJSONVersion,
		Outcome:       "passed",
		FailedSignals: []string{},
		Sessions:      make([]checkJSONSession, 0, len(summaries)),
	}
	failed := make(map[checkSignal]bool)
	for i, summary := range summaries {
		session := checkJSONSession{
			ID:         summary.sessionID,
			Label:      labels[summary.sessionID],
			File:       log.fileOf(summary.sessionID),
			Failed:     []string{},
			Counts:     make(map[string]int, len(checkSignalOrder)),
			Findings:   []checkJSONFinding{},
			Assertions: []string{},
			Baseline: checkJSONBaseline{
				Created: summary.baselineCreated,
				Error:   summary.drift.BaselineError,
			},
		}
		for _, kind := range summary.drift.Unverified {
			session.Baseline.Unverified = append(session.Baseline.Unverified, string(kind))
		}
		for _, signal := range checkSignalOrder {
			session.Counts[string(signal)] = observed(summary, signal)
		}
		for _, name := range summary.failed(selected) {
			session.Failed = append(session.Failed, name)
			failed[checkSignal(name)] = true
		}
		if i < len(assertionFailures) {
			session.Assertions = append(session.Assertions, assertionFailures[i]...)
		}
		session.Findings = append(session.Findings, checkJSONFindings(log.store, summary)...)
		report.Sessions = append(report.Sessions, session)
	}
	for _, signal := range checkSignalOrder {
		if failed[signal] {
			report.FailedSignals = append(report.FailedSignals, string(signal))
		}
	}
	if len(report.FailedSignals) > 0 || assertionsFailed(assertionFailures) {
		report.Outcome = "failed"
	}
	return report
}

// checkJSONFindings lists every finding of one session in the order the SARIF
// report uses, so the two name the same things the same way.
func checkJSONFindings(st *store.Store, summary checkSummary) []checkJSONFinding {
	findings := []checkJSONFinding{}
	add := func(finding checkJSONFinding) {
		findings = append(findings, finding)
	}
	for _, f := range frameFindings(st, summary.sessionID) {
		add(checkJSONFinding{Signal: string(f.signal), Seq: f.seq, Text: f.text})
	}
	for _, d := range summary.duplicates {
		add(checkJSONFinding{Signal: string(checkDuplicate), Seq: d.Seq, Tool: d.Tool, Text: duplicateFindingText(d)})
	}
	for _, kind := range store.ToolDriftKinds {
		for _, name := range summary.drift.Names(kind) {
			add(checkJSONFinding{Signal: string(checkDrift), Tool: name, Kind: string(kind), Text: driftFindingText(name, kind)})
		}
	}
	for _, name := range summary.drift.LoosenedNames() {
		add(checkJSONFinding{Signal: string(checkLoosened), Tool: name, Text: loosenedFindingText(name, summary.drift.Shifts[name])})
	}
	for _, kind := range store.ObservationalSchemaKinds {
		for _, name := range summary.schema.Names(kind) {
			add(checkJSONFinding{Signal: string(checkSchema), Tool: name, Kind: string(kind), Text: schemaFindingText(name, kind)})
		}
	}
	for _, kind := range store.ObservationalAnnotationKinds {
		for _, name := range summary.annotations.Names(kind) {
			add(checkJSONFinding{Signal: string(checkAnnotations), Tool: name, Kind: string(kind), Text: annotationFindingText(name, kind)})
		}
	}
	for _, f := range summary.instruction {
		add(checkJSONFinding{Signal: string(checkInstruction), Tool: f.Tool, Kind: string(f.Kind), Text: contentFindingText(f)})
	}
	if summary.missingFrames > 0 {
		add(checkJSONFinding{
			Signal: string(checkIncomplete),
			Text:   checkSignalFailureReason(summary.sessionID, checkIncomplete, int(summary.missingFrames)),
		})
	}
	return findings
}

// observed counts what a signal found. For two signals that is not what the
// gate counts: drift and loosened count a baseline that could not be compared
// as a failure, so that a run which verified nothing cannot pass. A report
// says that under baseline, and counts one only for a tool definition that
// moved, since a reader of the count has no gate to consult.
func observed(summary checkSummary, signal checkSignal) int {
	switch signal {
	case checkDrift:
		return summary.drift.Count()
	case checkLoosened:
		return len(summary.drift.LoosenedNames())
	}
	return summary.count(signal)
}

// assertionsFailed reports whether any session broke an assertion.
func assertionsFailed(assertionFailures [][]string) bool {
	for _, failures := range assertionFailures {
		if len(failures) > 0 {
			return true
		}
	}
	return false
}
