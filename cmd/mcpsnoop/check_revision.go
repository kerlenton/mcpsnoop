package main

import (
	"encoding/json"
	"slices"
	"strconv"

	"github.com/kerlenton/mcpsnoop/internal/store"
)

// statelessRevision is the revision that made the protocol stateless and made
// server/discover mandatory, so a server that does not list it is a server that
// has not reached the current protocol.
const statelessRevision = "2026-07-28"

const methodNotFound = -32601

// revisionFinding is one server/discover that did not list the stateless
// revision.
type revisionFinding struct {
	// seq is the frame that answered the request.
	seq  uint64
	text string
}

// revisionFindings lists the discovery requests of one session that came back
// without the stateless revision, in timeline order. A capture with no
// server/discover in it gets no verdict: the negotiated revision of a legacy
// handshake says nothing, because a server that speaks both eras answers the
// handshake with the older one by design. A request still waiting is the pending
// signal's to report.
func revisionFindings(st *store.Store, sessionID string) []revisionFinding {
	var out []revisionFinding
	for _, event := range st.Timeline(sessionID) {
		if event.Kind != store.EventResponse || event.Call == nil || event.Call.Method != "server/discover" {
			continue
		}
		call := *event.Call
		if call.State != store.Completed && call.State != store.Failed {
			continue
		}
		text := revisionFindingText(call)
		if text != "" {
			out = append(out, revisionFinding{seq: event.Seq, text: text})
		}
	}
	return out
}

// revisionFindingText says how the answer fell short, or "" when it lists the
// stateless revision and so falls short of nothing.
func revisionFindingText(call store.CallView) string {
	if call.Err != nil {
		if call.Err.Code == methodNotFound {
			return "server/discover answered Method not found, so the server predates " + statelessRevision +
				", which made the method mandatory"
		}
		return "server/discover was refused with code " + strconv.Itoa(call.Err.Code) + " (" + call.Err.Message + ")"
	}
	var result struct {
		SupportedVersions []string `json:"supportedVersions"`
	}
	if json.Unmarshal(call.Result, &result) != nil || len(result.SupportedVersions) == 0 {
		return "server/discover listed no revisions, and " + statelessRevision + " makes it name them"
	}
	if slices.ContainsFunc(result.SupportedVersions, func(v string) bool { return v >= statelessRevision }) {
		return ""
	}
	newest := result.SupportedVersions[0]
	for _, v := range result.SupportedVersions {
		if v > newest {
			newest = v
		}
	}
	return "server/discover lists " + newest + " as its newest revision, and not " + statelessRevision
}
