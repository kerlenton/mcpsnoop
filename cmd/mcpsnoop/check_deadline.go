package main

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/kerlenton/mcpsnoop/internal/proxy"
	"github.com/kerlenton/mcpsnoop/internal/store"
)

// limitScope says which requests a limit covers.
type limitScope string

const (
	// limitStartup covers the requests that start a server, initialize on every
	// revision before 2026-07-28 and server/discover, which replaced it.
	limitStartup limitScope = "startup"
	// limitRequest covers every other request to a server reached over HTTP.
	limitRequest limitScope = "request"
)

// clientLimit is one wait a client gives a request before giving up on it.
type clientLimit struct {
	scope limitScope
	limit time.Duration
	// says states the limit for a finding, written to follow the client's name.
	says string
}

// clientDeadline is every limit one client applies.
type clientDeadline struct {
	display string
	limits  []clientLimit
}

// clientLimits are the waits each client applies out of the box, keyed by the
// clientInfo name it sends. Each is a default the user can change, so a finding
// says what the client does by default and no more. docs/CI.md lists where each
// one is documented and when it was last checked, since a limit that moved is
// worse than none: it would send a reader after a timeout their client no
// longer applies.
//
// A client missing here gets no verdict. The wire shows how long a call took,
// and not how long anybody would have waited for it.
var clientLimits = map[string]clientDeadline{
	"claude-code": {
		display: "Claude Code",
		limits: []clientLimit{
			{limitStartup, 30 * time.Second, "a server 30s to start by default"},
			{limitRequest, 60 * time.Second, "each request to an HTTP server 60s by default"},
		},
	},
}

// deadlineFinding is one call that ran past a limit its own client applies.
type deadlineFinding struct {
	// seq is the frame that answered the call.
	seq    uint64
	call   store.CallView
	client string
	limit  clientLimit
}

// isStartup reports whether a method is one a client waits for while starting a
// server.
func isStartup(method string) bool {
	return method == "initialize" || method == "server/discover"
}

// limitApplies reports whether a limit covers a call. A request that starts a
// server is judged by the startup limit alone, and any other request only when
// it went over HTTP, since a stdio server has no per-request timer to exceed.
func (l clientLimit) applies(method, transport string) bool {
	switch l.scope {
	case limitStartup:
		return isStartup(method)
	case limitRequest:
		return transport == proxy.TransportHTTP && !isStartup(method)
	}
	return false
}

// deadlineFindings lists the calls that ran past a limit the session's client
// applies, in timeline order. Only a call that was answered is judged: one the
// client cancelled says how long it waited and not how long the server needed.
// The client is the one the session last named, which for a capture with more
// than one client is the best the capture can say.
func deadlineFindings(st *store.Store, sessionID string) []deadlineFinding {
	var out []deadlineFinding
	for _, header := range st.Sessions() {
		if header.ID != sessionID {
			continue
		}
		caps, ok := st.Capabilities(sessionID)
		if !ok {
			return nil
		}
		deadline, known := clientLimits[clientInfoName(caps.ClientInfo)]
		if !known {
			return nil
		}
		for _, event := range st.Timeline(sessionID) {
			if event.Kind != store.EventResponse || event.Call == nil {
				continue
			}
			call := *event.Call
			if call.State != store.Completed && call.State != store.Failed {
				continue
			}
			for _, limit := range deadline.limits {
				if limit.applies(call.Method, header.Transport) && call.End.Sub(call.Start) > limit.limit {
					out = append(out, deadlineFinding{seq: event.Seq, call: call, client: deadline.display, limit: limit})
				}
			}
		}
	}
	return out
}

// deadlineFindingText says how long a call took and how long its client waits,
// in the words every format use.
func deadlineFindingText(f deadlineFinding) string {
	took := f.call.End.Sub(f.call.Start).Round(100 * time.Millisecond)
	return fmt.Sprintf("%s took %s; %s gives %s", sarifCallSubject(f.call), took, f.client, f.limit.says)
}

// clientInfoName reads the name out of a clientInfo block, empty when the
// client sent none.
func clientInfoName(raw json.RawMessage) string {
	var info struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(raw, &info) != nil {
		return ""
	}
	return info.Name
}
