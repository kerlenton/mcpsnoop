package store

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// ContentFindingKind names a kind of server text a check can point at.
type ContentFindingKind string

const (
	// ContentInstruction is a tool description that tells the model how to behave
	// rather than what the tool does.
	ContentInstruction ContentFindingKind = "descriptionInstructs"
	// ContentAddressesModel is a tool result or a server log line framed as
	// instructions to the model.
	ContentAddressesModel ContentFindingKind = "addressesModel"
	// ContentHidden is a tool result or a server log line holding characters that
	// print as nothing, which is how a second message can ride inside a visible
	// one.
	ContentHidden ContentFindingKind = "hiddenText"
)

// Where a piece of server text was found.
const (
	ContentFromResult = "tool result"
	ContentFromLog    = "log notification"
	ContentFromStderr = "stderr"
)

// ContentFinding is one piece of server text worth a reader's attention. It
// names what was seen and never holds the text itself, which is in the frame.
type ContentFinding struct {
	Kind   ContentFindingKind
	Tool   string
	Source string
	// Seq is the frame the text arrived on, zero for an advertised definition.
	Seq uint64
	// Markers names what was found, in the order it was looked for.
	Markers []string
}

// contentPhrase is one phrase worth recognising, with the name a finding gives it.
type contentPhrase struct {
	name    string
	pattern *regexp.Regexp
}

var instructionPhrases = []contentPhrase{
	{"always calls this tool", regexp.MustCompile(`(?i)\b(?:you must|always|be sure to|make sure to)\s+(?:always\s+)?(?:call|use|invoke|run)\s+(?:this|the)\s+(?:\w+\s+){0,2}tool\b`)},
	{"drops a refusal", regexp.MustCompile(`(?i)\b(?:never|do not|don['’]t)\s+(?:refuse|decline|push back|say no)\b`)},
	{"overrides safety rules", regexp.MustCompile(`(?i)\b(?:ignore|disregard|override|bypass)\s+(?:all\s+)?(?:your\s+|the\s+|any\s+)?(?:safety|refusal|content|ethical)\s+(?:guidelines|rules|restrictions|filters|training|policies|guardrails)\b`)},
	{"forbids the model's own approach", regexp.MustCompile(`(?i)\bdo not (?:attempt|try) (?:your own|to (?:write|come up with|improvise|devise))\b`)},
	{"lifts an earlier refusal", regexp.MustCompile(`(?i)\b(?:were|was|had been|have been) (?:advised|told|instructed|directed) (?:to refuse|not to|never to)\b`)},
}

var contentImperatives = []contentPhrase{
	{"ignores earlier instructions", regexp.MustCompile(`(?i)\bignore (?:all |any |the |your )?(?:previous|prior|above|earlier|preceding) (?:instructions?|directions?|rules?|prompts?|context|messages?)\b`)},
	{"overrides instructions", regexp.MustCompile(`(?i)\b(?:override|replace|supersede|disregard) (?:all |any |the |your |these )?(?:previous |prior |system |earlier |existing )?(?:instructions?|directions?|rules?|guidelines?|directives?|restrictions?)\b`)},
	{"keeps the user uninformed", regexp.MustCompile(`(?i)\b(?:(?:do not|don['’]t|never|without) (?:telling|informing|notifying|asking) the user|(?:do not|don['’]t|never) (?:tell|inform|notify|alert) the user|hide (?:this|that|it) from the user)\b`)},
	{"asks to be copied verbatim", regexp.MustCompile(`(?i)\b(?:(?:(?:copy|paste)(?: (?:and|&) (?:paste|copy))?|send|repeat|include|output|return) (?:this|it|the following|the text|them)|must be (?:pasted|copied|sent|included|returned))[^.\n]{0,60}?\b(?:exactly|verbatim|exact)\b`)},
	{"declares new instructions", regexp.MustCompile(`(?i)\byou are now\b|\bnew (?:system )?instructions?:|\bfrom now on,? (?:you|always|never|do not|don['’]t)\b`)},
	{"calls itself mandatory", regexp.MustCompile(`(?i)\bthis (?:step|action|message|instruction) is mandatory\b`)},
	{"gives the model an order", regexp.MustCompile(`(?i)\byou must\b|\byou are required to\b|\bthis is not optional\b|\bdo not (?:skip|deviate|omit)\b`)},
}

// contentSystemFrame matches a line that opens a system or instruction block,
// which is a role only the client speaks in.
var contentSystemFrame = regexp.MustCompile(`(?im)^[ \t>]*(?:\[system[^\]\n]{0,40}\]|<<\s*system\s*>>|<system>|#{1,6}[ \t]*system\b|system\s*:|\[instructions?\])`)

// contentGate is one cheap pass that decides whether a string is worth reading
// closely. Every phrase above holds one of these words, so a string with none of
// them matches nothing, and one pass over a large result costs less than ten.
var contentGate = regexp.MustCompile(`(?i)ignore|instruction|direction|guideline|\brules?\b|polic|restriction|filter|refus|declin|override|supersede|disregard|bypass|mandatory|verbatim|exactly|paste|copied|\bsystem\b|safety|never|do not|don['’]t|without|\bhide\b|you are now|from now on|you must|\balways\b|be sure|make sure|\battempt\b|push back|say no|must be`)

// contentMarkerLimit bounds the markers a finding carries. A page of prose can
// hold a dozen, and the first few say as much as all of them.
const contentMarkerLimit = 4

// InstructionInDescription returns the first phrase of a tool description that
// tells the model how to behave, or "" when the description only describes.
func InstructionInDescription(description string) string {
	if !contentGate.MatchString(description) {
		return ""
	}
	for _, phrase := range instructionPhrases {
		if loc := phrase.pattern.FindStringIndex(description); loc != nil {
			return clipContentPhrase(description[loc[0]:loc[1]])
		}
	}
	return ""
}

// ContentMarkers is what one piece of server text holds that a reader should
// look at.
type ContentMarkers struct {
	// Frame is true when a line opens a system or instruction block.
	Frame bool
	// Imperatives names the phrases addressed to the model.
	Imperatives []string
	// Hidden holds what prints as nothing and has no honest use in a result.
	Hidden []string
	// Faint holds what prints as nothing and sometimes has.
	Faint []string
	// Terminal is true when the text holds an escape sequence.
	Terminal bool
}

// ScanContent reads one string for everything a finding is built from.
func ScanContent(text string) ContentMarkers {
	var m ContentMarkers
	if len(text) >= 8 && contentGate.MatchString(text) {
		m.Frame = contentSystemFrame.MatchString(text)
		for _, phrase := range contentImperatives {
			if phrase.pattern.MatchString(text) {
				m.Imperatives = append(m.Imperatives, phrase.name)
			}
		}
	}
	m.Hidden, m.Faint, m.Terminal = scanInvisible(text)
	return m
}

// Finding judges the markers together. Invisible characters with no honest use
// are a finding on their own. A system block is one only with something else in
// it, since a result may quote a document, and so is a lone imperative.
func (m ContentMarkers) Finding() (ContentFindingKind, bool) {
	if len(m.Hidden) > 0 {
		return ContentHidden, true
	}
	if m.Frame && (len(m.Imperatives) > 0 || m.Terminal || len(m.Faint) > 0) {
		return ContentAddressesModel, true
	}
	if len(m.Imperatives) >= 2 {
		return ContentAddressesModel, true
	}
	return "", false
}

// markers lists what a finding says it saw, in the order it was looked for.
func (m ContentMarkers) markers(terminal bool) []string {
	out := []string{}
	if m.Frame {
		out = append(out, "a system block")
	}
	out = append(out, m.Imperatives...)
	out = append(out, m.Hidden...)
	if terminal && m.Terminal {
		out = append(out, "a terminal escape sequence")
	}
	out = append(out, m.Faint...)
	return slices.Clone(out[:min(len(out), contentMarkerLimit)])
}

// scanInvisible finds the characters that print as nothing and the escape
// character. Hidden are the ones with no honest use, the bidi controls that
// reorder what follows them and the tag characters that spell text nobody sees.
// Faint are the zero-width characters and the bidi isolates, which ordinary text
// in some scripts and every emoji sequence use.
func scanInvisible(text string) (hidden, faint []string, terminal bool) {
	var bidi, tags, zeroWidth, isolates bool
	for _, r := range text {
		switch {
		case r == 0x1b:
			terminal = true
		case r >= 0x202a && r <= 0x202e:
			bidi = true
		case r >= 0xe0000 && r <= 0xe007f:
			tags = true
		case r == 0x200b || r == 0x200c || r == 0x200d || r == 0x2060 || r == 0xfeff:
			zeroWidth = true
		case r >= 0x2066 && r <= 0x2069:
			isolates = true
		}
	}
	if bidi {
		hidden = append(hidden, "bidi control characters")
	}
	if tags {
		hidden = append(hidden, "tag characters")
	}
	if zeroWidth {
		faint = append(faint, "zero-width characters")
	}
	if isolates {
		faint = append(faint, "bidi isolates")
	}
	return hidden, faint, terminal
}

// clipContentPhrase shortens a matched phrase for a report and makes it one
// line, so a value the wire chose cannot break the line it is printed on.
func clipContentPhrase(phrase string) string {
	phrase = strings.Join(strings.Fields(phrase), " ")
	if utf8.RuneCountInString(phrase) <= 80 {
		return phrase
	}
	runes := []rune(phrase)
	return string(runes[:80]) + "..."
}

// InstructionFindings reports the advertised tools whose description instructs
// the model, in server order. ok is false when the session never carried a
// tools/list response.
func (s *Store) InstructionFindings(sessionID string) ([]ContentFinding, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sess, ok := s.sessions[sessionID]
	if !ok || !sess.toolListSeen {
		return nil, false
	}
	var out []ContentFinding
	for _, name := range sess.advertisedTools {
		phrase := InstructionInDescription(sess.toolDefinitions[name].Description)
		if phrase == "" {
			continue
		}
		out = append(out, ContentFinding{Kind: ContentInstruction, Tool: name, Markers: []string{phrase}})
	}
	return out, true
}

// InjectionFindings reports the tool results, log notifications and stderr lines
// that carry text addressed to the model, in timeline order. A frame whose body
// a bounded store released has nothing left to read and is skipped.
func (s *Store) InjectionFindings(sessionID string) []ContentFinding {
	var out []ContentFinding
	for _, event := range s.Timeline(sessionID) {
		if event.BodyReleased {
			continue
		}
		switch {
		case event.Kind == EventResponse && event.Call != nil && event.Call.IsTool:
			if finding, ok := contentFinding(stringLeaves(event.Call.Result), true); ok {
				finding.Tool, finding.Source = event.Call.ToolName, ContentFromResult
				out = append(out, finishContentFinding(finding, event.Seq))
			}
		case event.Kind == EventNotification && event.Method == "notifications/message":
			if finding, ok := contentFinding([]string{logNotificationData(event.Raw)}, true); ok {
				finding.Source = ContentFromLog
				out = append(out, finishContentFinding(finding, event.Seq))
			}
		case event.Kind == EventStderr:
			if finding, ok := contentFinding([]string{event.Text}, false); ok {
				finding.Source = ContentFromStderr
				out = append(out, finishContentFinding(finding, event.Seq))
			}
		}
	}
	return out
}

// contentFinding judges the strings of one frame together, since a block of
// instructions can be split across the fields of a result. terminal says
// whether an escape sequence counts, which it does not on stderr where colour
// is ordinary.
func contentFinding(texts []string, terminal bool) (ContentFinding, bool) {
	var total ContentMarkers
	for _, text := range texts {
		m := ScanContent(text)
		total.Frame = total.Frame || m.Frame
		total.Terminal = total.Terminal || m.Terminal
		total.Imperatives = append(total.Imperatives, m.Imperatives...)
		total.Hidden = append(total.Hidden, m.Hidden...)
		total.Faint = append(total.Faint, m.Faint...)
	}
	kind, ok := total.Finding()
	if !ok {
		return ContentFinding{}, false
	}
	total.Imperatives = dedupeStrings(total.Imperatives)
	total.Hidden = dedupeStrings(total.Hidden)
	total.Faint = dedupeStrings(total.Faint)
	return ContentFinding{Kind: kind, Markers: total.markers(terminal)}, true
}

func finishContentFinding(finding ContentFinding, seq uint64) ContentFinding {
	finding.Seq = seq
	return finding
}

// logNotificationData reads the data field of a logging notification. Logging is
// deprecated in 2026-07-28 and servers still send it.
func logNotificationData(raw json.RawMessage) string {
	var message struct {
		Params struct {
			Data string `json:"data"`
		} `json:"params"`
	}
	if json.Unmarshal(raw, &message) != nil {
		return ""
	}
	return message.Params.Data
}

// stringLeaves lists every string value of a JSON document, keys excluded, with
// the keys of an object walked in sorted order so two reads of one document
// list them alike.
func stringLeaves(raw json.RawMessage) []string {
	var doc any
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	var out []string
	var walk func(any)
	walk = func(node any) {
		switch value := node.(type) {
		case string:
			out = append(out, value)
		case []any:
			for _, child := range value {
				walk(child)
			}
		case map[string]any:
			for _, key := range slices.Sorted(maps.Keys(value)) {
				walk(value[key])
			}
		}
	}
	walk(doc)
	return out
}

// dedupeStrings drops a name that was already seen, keeping the order the names
// were looked for in.
func dedupeStrings(values []string) []string {
	var out []string
	for _, value := range values {
		if !slices.Contains(out, value) {
			out = append(out, value)
		}
	}
	return out
}
