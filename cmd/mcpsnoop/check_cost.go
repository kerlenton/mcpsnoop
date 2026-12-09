package main

import (
	"fmt"
	"math"
	"strings"

	"github.com/kerlenton/mcpsnoop/internal/store"
)

// heaviestToolsShown is how many tools a budget failure names. The question a
// reader has is which few tools the cost is in, and the whole list is in the
// tool summary.
const heaviestToolsShown = 3

// evalToolCost judges the advertised tool list against the context budgets. The
// figures were measured on the listing the client fetched, so a paginated list
// is judged on every page of it. A session that never listed its tools
// advertised nothing, and there is nothing to weigh.
func (a checkAssertions) evalToolCost(st *store.Store, sessionID string) []string {
	cost, ok := st.ToolCosts(sessionID)
	if !ok {
		return nil
	}
	var failures []string
	subject := "the tool list"
	if !cost.Complete {
		// Only the pages seen so far, so the total is a floor and must not read as
		// the whole.
		subject = "the tool list so far"
	}
	if a.maxToolDefBytes > 0 && cost.Bytes > a.maxToolDefBytes {
		failures = append(failures, fmt.Sprintf("%s weighs %s across %d %s, over the %s; heaviest: %s",
			subject, a.size(cost.Bytes), cost.Tools, toolWord(cost.Tools), a.budget(a.maxToolDefBytes), a.heaviest(cost.PerTool)))
	}
	if a.maxTools > 0 && cost.Tools > a.maxTools {
		failures = append(failures, fmt.Sprintf("%s advertises %d %s, over the %d tool budget",
			subject, cost.Tools, toolWord(cost.Tools), a.maxTools))
	}
	if a.maxToolDescBytes > 0 {
		var over []store.ToolCost
		for _, tool := range cost.PerTool {
			if tool.DescriptionBytes > a.maxToolDescBytes {
				over = append(over, tool)
			}
		}
		if len(over) > 0 {
			largest := over[0]
			for _, tool := range over[1:] {
				if tool.DescriptionBytes > largest.DescriptionBytes {
					largest = tool
				}
			}
			noun, verb := descriptionsExceeding(len(over))
			failures = append(failures, fmt.Sprintf("%d tool %s %s the description budget of %s; largest: tool %q at %s",
				len(over), noun, verb, a.size(a.maxToolDescBytes), largest.Name, a.size(largest.DescriptionBytes)))
		}
	}
	return failures
}

// size is a byte count for a message, with an estimated token count beside it
// when the run asked for one. Bytes stay the measured figure. A token count
// depends on the model, so it is only ever given as the estimate it is.
func (a checkAssertions) size(bytes int) string {
	if a.bytesPerToken > 0 {
		return fmt.Sprintf("%d bytes (about %d tokens)", bytes, a.estimateTokens(bytes))
	}
	return fmt.Sprintf("%d bytes", bytes)
}

func (a checkAssertions) budget(bytes int) string {
	if a.bytesPerToken > 0 {
		return fmt.Sprintf("%d byte budget (about %d tokens)", bytes, a.estimateTokens(bytes))
	}
	return fmt.Sprintf("%d byte budget", bytes)
}

func (a checkAssertions) estimateTokens(bytes int) int {
	return int(math.Round(float64(bytes) / a.bytesPerToken))
}

// heaviest names the tools that carry most of the cost, heaviest first.
func (a checkAssertions) heaviest(perTool []store.ToolCost) string {
	shown := min(len(perTool), heaviestToolsShown)
	parts := make([]string, 0, shown)
	for _, tool := range perTool[:shown] {
		parts = append(parts, fmt.Sprintf("%q at %s", tool.Name, a.size(tool.Bytes)))
	}
	return strings.Join(parts, ", ")
}

func toolWord(n int) string {
	if n == 1 {
		return "tool"
	}
	return "tools"
}

// descriptionsExceeding gives the noun and verb of the description budget's
// sentence, so it reads the same for one tool and for many.
func descriptionsExceeding(n int) (noun, verb string) {
	if n == 1 {
		return "description", "exceeds"
	}
	return "descriptions", "exceed"
}
