package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/kerlenton/mcpsnoop/internal/store"
	"github.com/kerlenton/mcpsnoop/internal/wiretext"
)

// contentFindingText says what one piece of server text holds, in the words the
// text report, the SARIF result and the JSON finding all use. It names the
// markers and never quotes the text, which is in the frame.
func contentFindingText(f store.ContentFinding) string {
	switch f.Kind {
	case store.ContentInstruction:
		return fmt.Sprintf("tool %q, its description says %q", f.Tool, wiretext.OneLine(strings.Join(f.Markers, ", ")))
	case store.ContentHidden:
		return contentSubject(f) + " holds hidden text: " + contentMarkers(f.Markers)
	}
	return contentSubject(f) + " addresses the model: " + contentMarkers(f.Markers)
}

// contentSubject names where the text was, a tool result when the frame carries
// one and a line of the server's output otherwise.
func contentSubject(f store.ContentFinding) string {
	switch f.Source {
	case store.ContentFromResult:
		if f.Tool == "" {
			return "a tool result"
		}
		return fmt.Sprintf("tool result from %q", f.Tool)
	case store.ContentFromLog:
		return "a server log notification"
	}
	return "a line of stderr"
}

func contentMarkers(markers []string) string {
	quoted := make([]string, 0, len(markers))
	for _, marker := range markers {
		quoted = append(quoted, wiretext.OneLine(marker))
	}
	return strings.Join(quoted, ", ")
}

// writeInstructionFindings lists the advertised tools whose description
// instructs the model, one per tool, the way the annotation findings are listed.
func writeInstructionFindings(w io.Writer, findings []store.ContentFinding) {
	fmt.Fprintln(w, "instruction findings:")
	for _, f := range findings {
		fmt.Fprintf(w, "  %s\n", contentFindingText(f))
	}
}
