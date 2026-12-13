package proxy

import (
	"encoding/json"
	"time"
)

// Direction describes which way an observed event was travelling.
type Direction string

const (
	// ClientToServer is a frame read from our stdin (the client) on its way to
	// the wrapped server's stdin.
	ClientToServer Direction = "c2s"
	// ServerToClient is a frame read from the wrapped server's stdout on its way
	// to our stdout (the client).
	ServerToClient Direction = "s2c"
	// ServerStderr is a line the wrapped server wrote to stderr.
	ServerStderr Direction = "stderr"
	// DirectionMeta is a control frame the shim emits once at startup describing
	// the session (the server command), so the hub can replay against an
	// isolated copy of the server. Raw holds a marshalled SessionMeta.
	DirectionMeta Direction = "meta"
)

// Transport names the channel an envelope was observed on. The store gates its
// header checks on this, since only Streamable HTTP has headers to check.
const (
	TransportStdio = "stdio"
	TransportHTTP  = "http"
)

// SessionMeta describes a proxied session so it can be replayed later (even from
// a backfilled log). It travels as the first envelope of a session.
//
// It grows by adding optional fields and never by changing what an existing one
// means, because a reader of an old log has to keep working and a reader of a
// new log has to survive an mcpsnoop that predates the field. Which fields a
// session has is therefore what says how it was captured, not a version number.
type SessionMeta struct {
	// Command and CWD describe a stdio session, and are what a replay runs. Both
	// are empty on HTTP, where mcpsnoop launched nothing.
	Command []string `json:"command"`
	CWD     string   `json:"cwd,omitempty"`
	// Target is the MCP endpoint of an HTTP session, with userinfo, query values
	// and the fragment removed by EndpointForLog. Empty on stdio, and empty on an
	// HTTP log captured before mcpsnoop recorded it, which is the same absence a
	// reader has to handle either way. It is not dialable and is not meant to be:
	// it identifies the endpoint for a reader, and a replay that wants to reach it
	// takes the address from the person running the replay.
	Target string `json:"target,omitempty"`
}

// MCPParamHeader is one custom tool-parameter header observed on an HTTP
// request. Name is net/http's canonical spelling of the field, not the client's
// own: Go runs every field name through textproto.CanonicalMIMEHeaderKey before
// mcpsnoop sees it, so `MCP-PARAM-REGION` and `mcp-param-region` both arrive as
// `Mcp-Param-Region`. It is kept so the inspector has a name to show, and every
// comparison against it lowercases first, which is what the spec requires.
type MCPParamHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	// Redacted marks a value mcpsnoop's own redaction replaced. The store needs
	// it to tell its placeholder from a client that sent those bytes, and reading
	// the value back to guess cannot do that, because "[REDACTED]" is a legal
	// header value that a peer controls.
	Redacted bool `json:"redacted,omitempty"`
}

// Envelope wraps a single observed event for transport to the hub and for the
// on-disk session log. The shim stays dumb, it never correlates or interprets,
// it just timestamps and labels. All correlation/timing lives in the hub.
type Envelope struct {
	SessionID   string    `json:"session_id"`
	ServerLabel string    `json:"server_label"`
	Seq         uint64    `json:"seq"`
	TS          time.Time `json:"ts"`
	Direction   Direction `json:"direction"`
	Transport   string    `json:"transport"`
	// Raw holds the original JSON-RPC message bytes, untouched. Empty for stderr.
	Raw json.RawMessage `json:"raw,omitempty"`
	// Text holds a plain line (used for stderr). Empty for JSON-RPC frames.
	Text string `json:"text,omitempty"`
	// MCPMethod and MCPName are the Streamable HTTP routing headers (Mcp-Method,
	// Mcp-Name; SEP-2243), set on client requests so a gateway can route without
	// reading the body. Empty for stdio and pre-2026 HTTP servers.
	MCPMethod string `json:"mcp_method,omitempty"`
	MCPName   string `json:"mcp_name,omitempty"`
	// MCPProtocolVersion is the MCP-Protocol-Version request header, empty for
	// stdio and pre-2026 HTTP servers.
	MCPProtocolVersion string `json:"mcp_protocol_version,omitempty"`
	// MCPParamHeaders are the Mcp-Param-* request headers generated from
	// x-mcp-header annotations in a tool's input schema.
	MCPParamHeaders []MCPParamHeader `json:"mcp_param_headers,omitempty"`
	// Batch marks a frame that was one element of a JSON-RPC batch array. Routing
	// headers address a single operation, so they cannot describe a batch.
	Batch bool `json:"batch,omitempty"`
	// ConnID identifies the client connection an HTTP frame was observed on, empty
	// on stdio where there is only ever one peer. The store folds it into the key
	// it correlates a request with its response by, because one proxy process
	// carries every client that connects to it while JSON-RPC scopes id
	// uniqueness to the sender, so two conforming clients both starting at id 1
	// were reported for reusing an id in flight.
	ConnID string `json:"conn_id,omitempty"`
	// Exchange numbers the HTTP request this frame belongs to, the same on the
	// request and on every frame of its response, so a response with no JSON-RPC
	// message of its own, a 401 or a gateway's 502, can still be tied to the call
	// it answered. ConnID cannot do that, since one connection carries one request
	// after another. Zero on stdio and in a log written before mcpsnoop recorded it.
	Exchange uint64 `json:"exchange,omitempty"`
	// Undelivered marks mcpsnoop's own 502 for a request it could not deliver at
	// all, the target refusing the connection say, so the call it answers is known
	// never to have run. A timeout is not undelivered, since the target may have
	// received the request before it stopped answering.
	Undelivered bool `json:"undelivered,omitempty"`
	// Abandoned marks a client frame with no message, written when the client
	// left an HTTP exchange before the answer to the request it carried came
	// back, by closing its connection or the stream the answer was coming on. On
	// 2026-07-28 that is how a client cancels a request over HTTP, and on earlier
	// revisions it is a disconnect, which is not a cancellation.
	Abandoned bool `json:"abandoned,omitempty"`
	// Truncated marks a frame whose observed copy was cut at the frame-size cap.
	// The bytes still forwarded to the other side in full; only this copy is short.
	Truncated bool `json:"truncated,omitempty"`
	// Redacted marks a frame mcpsnoop's own redaction rewrote. The store needs it
	// to tell its placeholder apart from a client that simply sent that string,
	// since "[REDACTED]" is a legal header value and a legal argument, and a check
	// that skips whenever it sees those bytes is a check a client can switch off.
	Redacted bool `json:"redacted,omitempty"`

	// Status is the HTTP status of the response this frame arrived on. Zero on
	// stdio and on client frames, since only a response has one.
	Status int `json:"status,omitempty"`
	// AuthChallenge is that response's WWW-Authenticate header. It is the one
	// response header worth keeping verbatim: a 401 without it is a dead end,
	// and with it names the scheme and the resource metadata to go to next.
	AuthChallenge string `json:"auth_challenge,omitempty"`
	// TransportHeaders carries the Streamable HTTP headers the transport
	// specification makes normative, which are the ones a conformance check can
	// be written against. Nil on stdio, and nil on a log captured before mcpsnoop
	// recorded them, which is what keeps reading an old log from reporting every
	// frame in it for a header nobody ever wrote down.
	TransportHeaders *TransportHeaders `json:"transport_headers,omitempty"`
	// TraceContext carries the W3C trace context headers of an HTTP request.
	// OpenTelemetry's HTTP instrumentation propagates a trace in these headers
	// and never in the JSON-RPC body, so without them a call from an
	// instrumented client could not join the client's trace. Nil on stdio, on
	// server frames, and on a request that carried neither header.
	TraceContext *TraceContext `json:"trace_context,omitempty"`
	// HTTP2Switch marks the client frame on which a stdio connection became an
	// HTTP/2 connection: the client sent the 24-byte preface of RFC 9113 section
	// 3.4 where a JSON-RPC line was due, which is how the 2027-03-30 revision of
	// MCP starts its framing. Text holds the preface as it was sent. It is the
	// last envelope of either direction on the protocol channel. The bytes still
	// pass, as frames mcpsnoop does not decode.
	HTTP2Switch bool `json:"http2_switch,omitempty"`
}

// TraceContext is the W3C trace context of one HTTP request, as sent. baggage
// is left out on purpose: it is application data a client chose to forward,
// often about its user, and a span needs none of it.
type TraceContext struct {
	Traceparent string `json:"traceparent,omitempty"`
	Tracestate  string `json:"tracestate,omitempty"`
}

// TransportHeaders are the spec-mandated Streamable HTTP headers of one frame.
// A closed list drawn from normative clauses, not a general header dump: someone
// who wants every header wants mitmproxy, and this exists so `check` can gate on
// rules the transport actually states.
//
// Authorization is deliberately absent. Decoding a challenge into token facts is
// its own problem and putting a bearer token on disk is not the answer to it.
// Mcp-Session-Id and Last-Event-ID are absent too: 2026-07-28 removed both, and
// tells a server to ignore them, so there is no rule left to check.
type TransportHeaders struct {
	// Accept is the client's Accept header. The client MUST list both
	// application/json and text/event-stream on a POST.
	Accept string `json:"accept,omitempty"`
	// ContentType is the frame's own Content-Type, the request's on a client
	// frame and the response's on a server one. A server answering a JSON-RPC
	// request MUST return one of the same two types.
	ContentType string `json:"content_type,omitempty"`
	// Origin is the request's Origin. Servers MUST validate it and MUST answer
	// 403 when it is invalid, which mcpsnoop cannot judge without knowing the
	// allowed set, so this is recorded for the reader rather than checked.
	Origin string `json:"origin,omitempty"`
}

// RPCError is the JSON-RPC error object.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// RPCMessage is a best-effort peek at a JSON-RPC frame. We never re-marshal it
// onto the wire (the raw bytes are forwarded verbatim). This is only used by
// the hub to classify and correlate.
type RPCMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// IsRequest reports whether the message is a request or notification (has a
// method). A request has an id, a notification does not.
func (m *RPCMessage) IsRequest() bool { return m.Method != "" }

// IsNotification reports whether the message is a notification (method, no id).
func (m *RPCMessage) IsNotification() bool { return m.Method != "" && len(m.ID) == 0 }

// IsResponse reports whether the message is a response (result or error, no method).
func (m *RPCMessage) IsResponse() bool {
	return m.Method == "" && (len(m.Result) > 0 || m.Error != nil)
}

// ParseRPC attempts to decode raw bytes as a JSON-RPC message. ok is false when
// the bytes are not a JSON object we recognise. Callers must still forward the
// raw bytes regardless.
func ParseRPC(raw []byte) (msg RPCMessage, ok bool) {
	if err := json.Unmarshal(raw, &msg); err != nil {
		return RPCMessage{}, false
	}
	return msg, msg.JSONRPC != "" || msg.Method != "" || len(msg.Result) > 0 || msg.Error != nil
}

// splitObserved routes an observed protocol line into an envelope's Raw or Text
// field. Valid JSON goes to Raw, so it can be parsed, redacted, and replayed.
// Anything else goes to Text, since json.RawMessage cannot round-trip non-JSON bytes
// through the envelope encoder (the encoder validates it and the frame would be
// silently dropped), and a non-JSON line on the protocol channel is exactly the
// stdout-corruption case the store flags as invalid.
func splitObserved(line []byte) (raw json.RawMessage, text string) {
	if json.Valid(line) {
		return line, ""
	}
	return nil, string(line)
}
