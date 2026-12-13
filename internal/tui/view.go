package tui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/kerlenton/mcpsnoop/internal/paths"
	"github.com/kerlenton/mcpsnoop/internal/proxy"
	"github.com/kerlenton/mcpsnoop/internal/store"
	"github.com/kerlenton/mcpsnoop/internal/wiretext"
)

// View is the frame bubbletea writes to the terminal. Everything in it went
// through lipgloss, which only ever emits SGR sequences for colour and
// attributes, so any other escape in the frame arrived in captured traffic.
// renderSafe removes those. It is the backstop under the per-value quoting
// below, so a panel added later cannot hand a server's cursor control or OSC 52
// clipboard write to the terminal just because its author did not know to quote
// the values it renders.
func (m Model) View() string { return renderSafe(m.renderFrame()) }

func (m Model) renderFrame() string {
	if !m.ready {
		return "starting mcpsnoop…"
	}
	if m.showHelp {
		return m.renderHelp()
	}
	if m.overlay != overlayNone {
		return m.renderOverlay()
	}

	bodyH := m.bodyHeight()
	body := m.renderTablePanel(bodyH)
	// A 1-line header, a spacer that carries the filter input when active, the
	// framed table, a toast line one row above the footer, then the 1-line footer.
	return strings.Join([]string{m.renderHeader(), m.renderInputLine(), body, m.toastLine(), m.renderStatus()}, "\n")
}

// renderTablePanel frames the active table in a rounded panel, the title and any
// stats embedded in the top border.
func (m Model) renderTablePanel(bodyH int) string {
	// First run, no sessions captured yet, show the standalone onboarding card
	// centered on its own, not wrapped in the sessions panel.
	if m.view == viewSessions && len(m.allSessions) == 0 {
		return lipgloss.Place(m.width, bodyH, lipgloss.Center, lipgloss.Center, m.onboardingCard())
	}
	innerW := max(m.width-2, 1)
	innerH := max(bodyH-2, 1)
	var table, title, rightTitle string
	if m.view == viewStream {
		table = m.renderStreamTable(innerW, innerH)
		title = "stream · " + m.streamLabel
		if m.streamCalls > 0 {
			noun := "calls"
			if m.streamCalls == 1 {
				noun = "call"
			}
			rightTitle = fmt.Sprintf("%d %s · p50 %s · p95 %s", m.streamCalls, noun, shortDur(m.streamP50), shortDur(m.streamP95))
		}
	} else {
		table = m.renderSessionsTable(innerW, innerH)
		title = fmt.Sprintf("sessions · %d", len(m.sessions))
		rightTitle = homeAbbrev(paths.SessionsDir())
	}
	return m.panelBox(title, rightTitle, m.styles.dim, m.theme.border, padLines(table, innerH), m.width, bodyH)
}

// homeAbbrev shortens a path under the home directory to a leading ~.
func homeAbbrev(p string) string {
	if h, err := os.UserHomeDir(); err == nil && h != "" && strings.HasPrefix(p, h) {
		return "~" + p[len(h):]
	}
	return p
}

// deleteTargetLabel names the session the confirmation is about.
func (m Model) deleteTargetLabel() string {
	if m.view == viewStream {
		return m.streamLabel
	}
	if len(m.sessions) > 0 {
		return m.sessions[m.selSession].Label
	}
	return ""
}

// flashStyle colors a transient flash by kind: green for a success (leading ✓),
// red for a failure, yellow for a nudge, so a hint reads as a warning rather
// than fading into the background.
func (m Model) flashStyle() lipgloss.Style {
	switch {
	case strings.Contains(m.flash, "failed"):
		return m.styles.respErr
	case strings.HasPrefix(m.flash, "✓"):
		return m.styles.live
	default:
		return m.styles.warn
	}
}

// replaySpinner is the in-flight replay indicator: an animated cyan spinner and
// the method, shown in the footer instead of opening a placeholder window.
func (m Model) replaySpinner() string {
	return m.styles.pending.Render(m.spinnerFrame() + " replaying " + m.replayReq.Method + "…")
}

// toastLine is a transient notification one row above the footer, flat colored
// text right-aligned to sit above the footer counters. It carries the replay
// spinner while a replay is in flight, then a flash, and is blank when idle.
// confirmStyle renders a pending question, which unlike a flash does not fade
// and is the only thing the next keystroke can answer.
func (m Model) confirmStyle() lipgloss.Style { return m.flashStyle() }

func (m Model) toastLine() string {
	var msg string
	switch {
	case m.confirm != "":
		msg = m.confirmStyle().Render(m.confirm)
	case m.replaying:
		msg = m.replaySpinner()
	case m.flashActive():
		msg = m.flashStyle().Render(m.flash)
	default:
		return ""
	}
	gap := max(m.width-lipgloss.Width(msg)-1, 0)
	return strings.Repeat(" ", gap) + msg
}

// padLines pads s with blank lines up to n lines total.
func padLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for len(lines) < n {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n")
}

// bar lays left and right onto a single width-wide line, one padding space each
// end and a flexible gap between. The right side (status, counts) is primary and
// kept whole. The left (hints, breadcrumb) is truncated first when the two would
// not fit, so the header and footer stay exactly one line at any width.
func bar(width int, left, right string) string {
	if width < 1 {
		return ""
	}
	if lipgloss.Width(right) > width-2 {
		right = ansi.Truncate(right, max(width-2, 0), "…")
	}
	if avail := width - lipgloss.Width(right) - 3; lipgloss.Width(left) > avail {
		left = ansi.Truncate(left, max(avail, 0), "…")
	}
	gap := width - lipgloss.Width(left) - lipgloss.Width(right) - 2
	if gap < 1 {
		gap = 1
	}
	return " " + left + strings.Repeat(" ", gap) + right + " "
}

func (m Model) bodyHeight() int {
	return max(m.height-4, 1) // header + input spacer + body + spacer + footer
}

// renderStatus is the bottom footer, contextual key hints on the left and the
// signal counters on the right. A transient flash takes over the right briefly.
func (m Model) renderStatus() string {
	return bar(m.width, m.footerHints(), m.footerCounters())
}

// footerHints lists the handful of keys that matter in the current view, key in
// blue and label dim. ? opens the full reference.
func (m Model) footerHints() string {
	// Nothing to act on until a session connects, the snippet copy hint lives on
	// the card, so the footer stays minimal.
	if m.view == viewSessions && len(m.allSessions) == 0 {
		return m.hintsRow([]hint{{":", "cmd"}, {"?", "help"}, {":q", "quit"}})
	}
	hs := []hint{
		{"enter", "open"}, {"y", "copy path"}, {"e", "export"},
		{"ctrl-d", "delete"}, {"/", "filter"}, {":", "cmd"}, {"?", "help"},
	}
	if m.view == viewStream {
		hs = []hint{{"enter", "inspect"}}
		if m.sessionReplayable() {
			hs = append(hs, hint{"r", "replay"}, hint{"R", "edit + replay"})
		}
		hs = append(hs, hint{"c", "caps"}, hint{"s", "summary"}, hint{"/", "filter"}, hint{"p", "pause"}, hint{"ctrl-l", "clear"}, hint{"?", "help"})
	}
	return m.hintsRow(hs)
}

// hintsRow renders key hints, key in blue and label dim, two spaces between.
func (m Model) hintsRow(hs []hint) string {
	var parts []string
	for _, h := range hs {
		parts = append(parts, m.styles.hintKey.Render(h.key)+" "+m.styles.hintDesc.Render(h.desc))
	}
	return strings.Join(parts, "  ")
}

// footerCounters is the signal tally on the right, the frame or session count
// then any nonzero err/bad/warn/pending counts, each in its verdict color.
func (m Model) footerCounters() string {
	sep := m.styles.sep.Render(" · ")
	if m.view != viewStream {
		parts := []string{m.styles.faint.Render(countLabel(len(m.sessions), len(m.allSessions), "session"))}
		if e := m.totalErrors(); e > 0 {
			parts = append(parts, m.styles.respErr.Render(fmt.Sprintf("%d err", e)))
		}
		return strings.Join(parts, sep)
	}
	parts := []string{m.styles.faint.Render(countLabel(len(m.timeline), m.total, "frame"))}
	// Dropped frames leave a Seq gap and mean the trace is incomplete, so flag them.
	if missing := m.currentMissingFrames(); missing > 0 {
		parts = append(parts, m.styles.respErr.Render(fmt.Sprintf("%d missing", missing)))
	}
	// Frames the memory budget dropped are a different thing from missing ones.
	// They were observed and are still in the log, so this is dim rather than red,
	// but the top of the stream is not the start of the session and saying nothing
	// would let a reader believe it was.
	if dropped := m.currentDroppedFrames(); dropped > 0 {
		parts = append(parts, m.styles.faint.Render(fmt.Sprintf("%d older on disk", dropped)))
	}
	// Frames the user hid with ctrl-l. Same shape as the line above, frames that
	// exist and are not on screen, and said with a number for the same reason: a
	// bare "since clear" beside counts that are over the whole session reads as
	// scoping them to the clear, which it does not.
	if hidden := m.total - len(m.full); hidden > 0 {
		parts = append(parts, m.styles.faint.Render(fmt.Sprintf("%d hidden by clear", hidden)))
	}
	// Multi round-trip operations the parking cap retired while they were still
	// open. Warn rather than faint, because unlike the line above this one makes
	// the numbers beside it wrong: a retry arriving for a retired operation reads
	// as its own call, so the session shows two calls and two durations where
	// there was one.
	if retired := m.currentRetiredExchanges(); retired > 0 {
		parts = append(parts, m.styles.warn.Render(fmt.Sprintf("%d unlinked", retired)))
	}
	c := m.streamSignals
	for _, sig := range []struct {
		n     int
		label string
		style lipgloss.Style
	}{
		{c.errors, "err", m.styles.respErr},
		{c.bad, "bad", m.styles.invalid},
		{c.warn, "warn", m.styles.warn},
		{c.pending, "pending", m.styles.pending},
	} {
		if sig.n > 0 {
			parts = append(parts, sig.style.Render(fmt.Sprintf("%d %s", sig.n, sig.label)))
		}
	}
	return strings.Join(parts, sep)
}

// currentDroppedFrames returns how many of this session's frames the live store
// released to stay inside its memory budget. They are still in the log.
func (m Model) currentDroppedFrames() int {
	for _, s := range m.allSessions {
		if s.ID == m.streamSessionID {
			return s.DroppedFromMemory
		}
	}
	return 0
}

// currentRetiredExchanges returns how many multi round-trip operations the store
// dropped at its parking cap while they were still waiting for a retry.
func (m Model) currentRetiredExchanges() int {
	for _, s := range m.allSessions {
		if s.ID == m.streamSessionID {
			return s.RetiredExchanges
		}
	}
	return 0
}

// currentMissingFrames returns the dropped-frame count for the session being
// streamed, inferred from Seq gaps by the store.
func (m Model) currentMissingFrames() uint64 {
	for _, s := range m.allSessions {
		if s.ID == m.streamSessionID {
			return s.MissingFrames
		}
	}
	return 0
}

// countLabel renders a plain total, or shown/total when a filter is hiding some
// of the rows. The breadcrumb already carries the session total, so the footer
// stays quiet until a filter actually narrows the view. noun is singular and is
// pluralized to match the total.
func countLabel(shown, total int, noun string) string {
	if total != 1 {
		noun += "s"
	}
	if shown != total {
		return fmt.Sprintf("%d/%d %s", shown, total, noun)
	}
	return fmt.Sprintf("%d %s", total, noun)
}

// ---- header ---------------------------------------------------------------

// renderHeader is the single top line, brand and breadcrumb on the left, follow
// and the live indicator on the right.
func (m Model) renderHeader() string {
	left := m.styles.brand.Render("▍mcpsnoop") + "  " + m.breadcrumb()
	return bar(m.width, left, m.headerStatus())
}

// breadcrumb is sessions at the root and sessions › demo inside a session, with
// the active filter appended when one is set.
func (m Model) breadcrumb() string {
	var seg string
	switch {
	case m.view != viewStream:
		seg = m.styles.crumbCur.Render("sessions")
	case m.width < 100:
		// Narrow, collapse to the label plus its position, cueing [ and ].
		pos, total := m.sessionPos()
		seg = m.styles.crumbCur.Render(m.streamLabel) + m.styles.faint.Render(fmt.Sprintf(" (%d/%d)", pos, total))
	default:
		seg = m.styles.crumbPrev.Render("sessions") + m.styles.faint.Render(" › ") + m.styles.crumbCur.Render(m.streamLabel)
	}
	if q := m.activeFilter(); q != "" {
		seg += m.styles.faint.Render("  /") + m.styles.dim.Render(q)
	}
	return seg
}

// sessionPos is the 1-based index of the streamed session among the visible
// sessions, and the total, for the compact breadcrumb.
func (m Model) sessionPos() (int, int) {
	for i, s := range m.sessions {
		if s.ID == m.streamSessionID {
			return i + 1, len(m.sessions)
		}
	}
	return 0, len(m.sessions)
}

// headerStatus is the right side of the header, follow when on, then the live,
// paused, or listening indicator.
func (m Model) headerStatus() string {
	var parts []string
	if m.view == viewStream && m.follow {
		parts = append(parts, m.styles.follow.Render("⇣ follow"))
	}
	switch {
	case m.paused:
		parts = append(parts, m.styles.paused.Render("● paused"))
	case len(m.allSessions) == 0:
		parts = append(parts, m.styles.follow.Render(m.spinnerFrame()+" listening"))
	default:
		parts = append(parts, m.styles.live.Render("● live"))
	}
	return strings.Join(parts, m.styles.sep.Render(" · "))
}

// spinnerFrames is the shared braille spinner, advanced by the tick clock and
// reused for the listening indicator and in-flight PENDING calls.
var spinnerFrames = []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")

func (m Model) spinnerFrame() string {
	return string(spinnerFrames[m.spin%len(spinnerFrames)])
}

func (m Model) totalErrors() int {
	n := 0
	for _, s := range m.allSessions {
		n += s.Errors
	}
	return n
}

type hint struct{ key, desc string }

// ---- input line -----------------------------------------------------------

// renderInputLine is the spacer under the header. It carries the filter or
// command input when active, with a live match count for filters, and is
// otherwise blank.
func (m Model) renderInputLine() string {
	if m.inputMode == inputNone {
		return ""
	}
	left := m.styles.prompt.Render(m.input.View())
	if m.inputMode != inputFilter {
		return bar(m.width, left, "")
	}
	shown, total := len(m.sessions), len(m.allSessions)
	if m.view == viewStream {
		shown, total = len(m.timeline), m.total
	}
	right := m.styles.dim.Render(fmt.Sprintf("%d/%d match", shown, total)) + m.styles.faint.Render("   esc clear")
	return bar(m.width, left, right)
}

func (m Model) activeFilter() string {
	if m.view == viewStream {
		return m.query
	}
	return m.sessionQuery
}

// ---- sessions table -------------------------------------------------------

func (m Model) renderSessionsTable(w, h int) string {
	// Empty state, no table header (it'd be an orphan), just a centered card.
	if len(m.sessions) == 0 {
		card := m.onboardingCard()
		if m.sessionQuery != "" {
			card = m.styles.dim.Render("no sessions match ") + m.styles.infoVal.Render("/"+m.sessionQuery)
		}
		return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, card)
	}

	const nameW, clientW, reqW, respW, errW, actW, lastW = 22, 20, 4, 4, 4, 8, 6
	// ACTIVITY drops first as the panel narrows, then CLIENT.
	showAct := w >= 88
	showClient := w >= 72

	st := m.sessionSort
	gap := seg("  ", m.styles.faint)
	var b strings.Builder
	head := cellL("NAME"+sortMark(st, "name"), nameW)
	if showClient {
		head += "  " + cellL("CLIENT", clientW)
	}
	head += "  " + cellR("REQ"+sortMark(st, "req"), reqW) + "  " + cellR("RESP"+sortMark(st, "resp"), respW) +
		"  " + cellR("ERR"+sortMark(st, "err"), errW)
	if showAct {
		head += "  " + cellL("ACTIVITY", actW)
	}
	head += "  " + cellR("LAST"+sortMark(st, "last"), lastW)
	b.WriteString(" " + m.styles.tableHead.Render(head) + "\n")

	rows := h - 1
	start, end := window(m.selSession, len(m.sessions), rows)
	for i := start; i < end; i++ {
		s := m.sessions[i]
		errStyle := m.styles.faint
		if s.Errors > 0 {
			errStyle = m.styles.respErr // red when the session carries errors
		}
		lastStyle := m.styles.dim
		if time.Since(s.Last) > 30*time.Minute {
			lastStyle = m.styles.faint // idle sessions recede
		}
		buckets := m.activity[s.ID]
		actStyle := m.styles.faint // idle
		for _, v := range buckets {
			if v > 0 {
				actStyle = m.styles.resp // recent traffic, green
				break
			}
		}
		name := safeCell(s.Label)
		nameStyle := m.styles.neutral
		// A one-character "!" marker flags a baseline error (red) or drift (yellow)
		// without stealing width from the label. The full wording lives in the tool
		// summary overlay where there is room.
		if s.HasToolBaselineError {
			name = "! " + name
			nameStyle = m.styles.respErr
		} else if s.HasToolDrift {
			name = "! " + name
			nameStyle = m.styles.warn
		}
		segs := []cell{seg(cellL(name, nameW), nameStyle)}
		if showClient {
			client := safeCell(valueOr(m.clients[s.ID], "-"))
			segs = append(segs, gap, seg(cellL(client, clientW), m.styles.dim))
		}
		segs = append(segs,
			gap, seg(cellR(fmt.Sprintf("%d", s.Requests), reqW), m.styles.dim),
			gap, seg(cellR(fmt.Sprintf("%d", s.Responses), respW), m.styles.dim),
			gap, seg(cellR(fmt.Sprintf("%d", s.Errors), errW), errStyle),
		)
		if showAct {
			segs = append(segs, gap, seg(cellL(spark(buckets), actW), actStyle))
		}
		segs = append(segs, gap, seg(cellR(humanAge(s.Last), lastW), lastStyle))
		b.WriteString(m.rowLine(segs, w, i == m.selSession) + "\n")
	}
	return b.String()
}

// ---- stream table ---------------------------------------------------------

// Stream column widths. DETAIL flexes to fill the rest of the row.
const (
	streamTimeW   = 12
	streamDirW    = 1
	streamMethodW = 34
	streamIDW     = 4
	streamDurW    = 9
	streamStatW   = 7
)

// streamLayout carries the width-dependent choices for the stream table, a
// shorter TIME on narrow terminals and DETAIL hidden on narrower ones.
type streamLayout struct {
	timeW      int
	timeFmt    string
	detailW    int
	showDetail bool
}

func (m Model) streamLayoutFor(w int) streamLayout {
	lay := streamLayout{timeW: streamTimeW, timeFmt: "15:04:05.000", showDetail: m.width >= 100}
	if m.width < 90 {
		lay.timeW, lay.timeFmt = 7, "05.0000" // ss.SSSS
	}
	fixed := lay.timeW + streamDirW + streamMethodW + streamIDW + streamDurW + streamStatW
	if lay.showDetail {
		lay.detailW = max((w-1)-fixed-11, 8) // 11 is the six column gaps
	}
	return lay
}

func (m Model) renderStreamTable(w, h int) string {
	lay := m.streamLayoutFor(w)
	st := m.streamSort
	var b strings.Builder
	head := cellL("TIME"+sortMark(st, "time"), lay.timeW) + "  " + cellL("", streamDirW) + " " +
		cellL("METHOD / TOOL"+sortMark(st, "method"), streamMethodW) + "  " + cellR("ID"+sortMark(st, "id"), streamIDW) +
		"  " + cellR("DUR"+sortMark(st, "dur"), streamDurW) + "  " + cellL("STATUS"+sortMark(st, "status"), streamStatW)
	if lay.showDetail {
		head += "  " + cellL("DETAIL", lay.detailW)
	}
	b.WriteString(" " + m.styles.tableHead.Render(head) + "\n")

	if len(m.timeline) == 0 {
		if m.query != "" {
			b.WriteString(m.styles.faint.Render(" no frames match /" + m.query))
		} else if _, cleared := m.streamClearedThrough[m.streamSessionID]; cleared {
			b.WriteString(m.styles.faint.Render(" stream cleared, waiting for new frames · esc brings the hidden ones back"))
		} else {
			b.WriteString(m.styles.faint.Render(" no frames yet"))
		}
		return b.String()
	}

	rows := h - 1
	start, end := window(m.selEvent, len(m.timeline), rows)
	for i := start; i < end; i++ {
		b.WriteString(m.rowLine(m.streamRow(m.timeline[i], lay), w, i == m.selEvent) + "\n")
	}
	return b.String()
}

// cell is one styled segment of a table row, its text already padded to width.
type cell struct {
	text  string
	style lipgloss.Style
}

func seg(text string, style lipgloss.Style) cell { return cell{text: text, style: style} }

// rowLine renders one row from its segments. A selected row gets a blue ▌ marker
// in the gutter and a subtle surface band across the full width, and every cell
// keeps its own hue so verdict and kind colors stay readable and stable when the
// selection moves. Unselected rows are the plain segments behind a one-space
// gutter. Either way the line is capped to the width so it never wraps.
func (m Model) rowLine(segs []cell, w int, selected bool) string {
	var b strings.Builder
	if selected {
		b.WriteString(m.styles.req.Background(m.theme.selection).Render("▌"))
	} else {
		b.WriteString(" ")
	}
	for _, s := range segs {
		st := s.style
		if selected {
			st = st.Background(m.theme.selection)
		}
		b.WriteString(st.Render(s.text))
	}
	line := b.String()
	if selected {
		if pad := w - lipgloss.Width(line); pad > 0 {
			line += lipgloss.NewStyle().Background(m.theme.selection).Render(strings.Repeat(" ", pad))
		}
	}
	if lipgloss.Width(line) > w {
		line = ansi.Truncate(line, w, "")
	}
	return line
}

// streamRow turns a frame into its row segments. The glyph and METHOD carry the
// kind color, the tool name is bright, DUR and STATUS carry the verdict, and
// DETAIL is uniformly faint (progress notifications aside).
func (m Model) streamRow(e store.EventView, lay streamLayout) []cell {
	// A stream row is one terminal row. Several values below come straight from
	// the wire (tool/method/id, stderr, tool-error text, progress tokens), so quote
	// control characters before any width calculation. Otherwise a newline can
	// turn one logical frame into several physical rows and panelBox will clip a
	// later selected frame as "… N more lines" even though window() kept it in
	// the logical viewport.
	c := m.streamCells(e)
	if e.Kind == store.EventResponse && e.Call != nil && e.Call.ToolErr {
		c.detail = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(c.detail)
	}
	c = c.safeForTable()
	kind := m.kindStyle(e)

	segs := []cell{
		seg(cellL(e.TS.Format(lay.timeFmt), lay.timeW), m.styles.dim),
		seg("  ", m.styles.faint),
		seg(cellL(c.dir, streamDirW), kind),
		seg(" ", m.styles.faint),
	}
	if c.tool != "" {
		prefix := c.method + " "
		segs = append(segs,
			seg(prefix, kind),
			seg(cellL(c.tool, streamMethodW-lipgloss.Width(prefix)), m.styles.bright),
		)
	} else {
		segs = append(segs, seg(cellL(c.method, streamMethodW), kind))
	}
	segs = append(segs,
		seg("  ", m.styles.faint),
		seg(cellR(c.id, streamIDW), m.styles.dim),
		seg("  ", m.styles.faint),
		seg(cellR(c.dur, streamDurW), m.durStyle(e)),
		seg("  ", m.styles.faint),
		seg(cellL(c.status, streamStatW), m.statusStyle(e)),
	)
	if lay.showDetail {
		segs = append(segs, seg("  ", m.styles.faint))
		segs = append(segs, m.detailSegs(c, lay.detailW)...)
	}
	return segs
}

// durStyle colors the DUR value. It only turns cyan for a live pending timer and
// is dim otherwise, so latency reads as a plain number, not a verdict.
func (m Model) durStyle(e store.EventView) lipgloss.Style {
	if e.Call != nil && (e.Call.State == store.Pending || e.Call.State == store.Streaming) {
		return m.styles.pending
	}
	return m.styles.dim
}

// detailSegs is the DETAIL column, a single faint line uniform across every row,
// or a small bar for a progress notification.
func (m Model) detailSegs(c streamCell, detailW int) []cell {
	if c.progress != nil {
		return m.progressSegs(*c.progress, detailW)
	}
	return []cell{seg(cellL(c.detail, detailW), m.styles.faint)}
}

// progressSegs draws a thin ━━──── bar and the done/total fraction, the filled
// part cyan and the rest faint, matching the panel line-art. The heavy and light
// rules also read without color.
func (m Model) progressSegs(p progressBar, detailW int) []cell {
	const barW = 8
	filled := 0
	if p.total > 0 {
		filled = clamp(p.done*barW/p.total, 0, barW)
	}
	done := strings.Repeat("━", filled)
	rest := strings.Repeat("─", barW-filled) + fmt.Sprintf("  %d/%d", p.done, p.total)
	if p.token != "" {
		rest += " · " + p.token
	}
	rest = cellL(rest, max(detailW-lipgloss.Width(done), 0))
	return []cell{
		seg(done, m.styles.pending),
		seg(rest, m.styles.faint),
	}
}

type streamCell struct {
	time, dir, method, id, dur, status, detail string
	tool                                       string       // tool name, rendered bright after the method
	progress                                   *progressBar // set for a progress notification carrying a total
}

// safeForTable preserves the invariant that one streamCell renders as one
// terminal row. safeCell quotes values containing control characters instead of
// dropping data, which also makes terminal escape sequences visible rather than
// executable. The inspector still uses the original frame and remains multiline.
func (c streamCell) safeForTable() streamCell {
	c.time = safeCell(c.time)
	c.dir = safeCell(c.dir)
	c.method = safeCell(c.method)
	c.id = safeCell(c.id)
	c.dur = safeCell(c.dur)
	c.status = safeCell(c.status)
	c.detail = safeCell(c.detail)
	c.tool = safeCell(c.tool)
	if c.progress != nil {
		p := *c.progress
		p.token = safeCell(p.token)
		c.progress = &p
	}
	return c
}

type progressBar struct {
	done, total int
	token       string
}

func (m Model) streamCells(e store.EventView) streamCell {
	c := streamCell{time: e.TS.Format("15:04:05.000"), id: e.ID}
	switch e.Kind {
	case store.EventStderr:
		c.dir, c.method = "┆", "stderr"
		c.detail = e.Text
	case store.EventRequest:
		c.dir = arrow(e.Dir)
		c.method = e.Method
		if e.Call != nil && e.Call.IsTool && e.Call.ToolName != "" {
			c.method, c.tool = "tools/call", e.Call.ToolName
		}
		if e.Call != nil {
			c.detail = compactJSON(e.Call.Params)
			// Surface in-flight (possibly hung) calls, a spinner plus live elapsed.
			if e.Call.State == store.Pending {
				c.status = "pending"
				c.dur = m.spinnerFrame() + " " + e.Call.Duration().Round(100*time.Millisecond).String()
			} else if e.Call.State == store.Streaming {
				// A long-lived subscriptions/listen stream is open, not hung, so it
				// gets no spinner and no pending label.
				c.status = "streaming"
				c.dur = e.Call.Duration().Round(100 * time.Millisecond).String()
			} else if e.Call.State == store.Superseded {
				// Its id was reused while in flight, so it will never be answered.
				c.status = "superseded"
			} else if e.Call.State == store.Cancelled {
				c.status = "cancel"
				if e.Call.LateResult {
					c.status = "late"
					c.dur = e.Call.Duration().Round(time.Millisecond).String()
				}
			}
		}
	case store.EventResponse:
		c.dir = arrow(e.Dir)
		c.method = "response"
		if e.Call != nil {
			c.dur = e.Call.Duration().Round(time.Millisecond).String()
			switch {
			case e.Call.State == store.Cancelled && e.Call.LateResult:
				c.status = "late"
				switch {
				case e.Call.Err != nil:
					c.detail = rpcErrorText(*e.Call.Err)
				case e.Call.ToolErr:
					c.detail = toolErrorText(e.Call.Result)
				default:
					c.detail = compactJSON(e.Call.Result)
				}
			case e.Call.TaskID != "" && e.Call.State == store.Pending:
				c.status = e.Call.TaskStatus
				c.detail = compactJSON(e.Call.Result)
			case e.Call.Err != nil:
				c.status = "err"
				c.detail = rpcErrorText(*e.Call.Err)
			case e.Call.ToolErr:
				c.status = "err"
				c.detail = toolErrorText(e.Call.Result)
			default:
				c.status = "ok"
				c.detail = compactJSON(e.Call.Result)
			}
		}
	case store.EventNotification:
		c.dir, c.method = "·", "notify "+e.Method
		c.detail = compactJSON(e.Raw)
		if e.Method == "notifications/progress" {
			if p, ok := parseProgress(e.Raw); ok {
				c.progress = &p
			}
		}
		if e.Method == "notifications/cancelled" && e.Call != nil {
			// Labelled by the call's outcome rather than by the frame, so the token
			// shown is the one status: selects. A cancellation whose result turned up
			// afterwards reads "late" on both.
			c.status = "cancel"
			if e.Call.LateResult {
				c.status = "late"
			}
		}
	case store.EventInvalid:
		c.dir, c.method, c.status = "!", "invalid rpc", "bad"
		if e.HTTP2Switch {
			// The client switched the connection to HTTP/2, which reads as that and
			// not as a line of the server's that was not JSON. The observation
			// below is the whole row.
			c.method = "http/2"
			break
		}
		if len(e.Raw) > 0 {
			c.detail = string(e.Raw)
		} else {
			c.detail = e.Text
		}
	case store.EventTransport:
		if e.Abandoned {
			// The client left before its answer, which nothing else on the wire
			// shows, and on 2026-07-28 it is how a client cancels. Labelled like a
			// notifications/cancelled row when it settled the call.
			c.dir, c.method, c.status = arrow(e.Dir), "closed", "ok"
			c.detail = "the client left before the answer came back"
			if e.Observation != "" {
				c.detail = e.Observation
			}
			if e.Call != nil {
				c.status = "cancel"
				if e.Call.LateResult {
					c.status = "late"
				}
			}
			break
		}
		// Reading the status out loud is the whole point of this row: it exists
		// because a 401 challenge and a 202 acknowledging a notification carry no
		// body, so before this they produced nothing at all.
		c.dir, c.method = arrow(e.Dir), fmt.Sprintf("http %d", e.HTTPStatus)
		c.detail = http.StatusText(e.HTTPStatus)
		if e.AuthChallenge != "" {
			c.detail += " · " + e.AuthChallenge
		}
		if body := transportBody(e); body != "" {
			c.detail += " · " + body
		}
		c.status = "ok"
		if e.HTTPStatus >= 400 {
			c.status = "err"
		}
	default:
		c.dir, c.method = "?", "frame"
		c.detail = string(e.Raw)
	}
	if e.Kind != store.EventInvalid && e.Warning != "" {
		c.status = "warn"
		if c.detail == "" {
			c.detail = e.Warning
		} else {
			c.detail = e.Warning + " · " + c.detail
		}
	}
	// A capped observed copy is a caution, not a protocol warning, so it carries a
	// structured flag (never failing check) but reads the same in the row.
	if e.Truncated {
		c.status = "warn"
		if c.detail == "" {
			c.detail = truncatedNote
		} else {
			c.detail = truncatedNote + " · " + c.detail
		}
	}
	if e.Deprecated != "" {
		c.status = "warn"
		if c.detail == "" {
			c.detail = e.Deprecated
		} else {
			c.detail = e.Deprecated + " · " + c.detail
		}
	}
	if e.CacheStaleRefetch != "" {
		c.status = "warn"
		if c.detail == "" {
			c.detail = e.CacheStaleRefetch
		} else {
			c.detail = e.CacheStaleRefetch + " · " + c.detail
		}
	}
	if e.Observation != "" {
		if c.detail == "" {
			c.detail = e.Observation
		} else {
			c.detail = e.Observation + " · " + c.detail
		}
	}
	if !e.CacheHint.Empty() {
		msg := formatCacheHint(e.CacheHint)
		if c.detail == "" {
			c.detail = msg
		} else {
			c.detail = msg + " · " + c.detail
		}
	}
	if e.TaskID != "" {
		link := "task " + e.TaskID
		if e.TaskCall != nil {
			link += " → tools/call id " + e.TaskCall.ID
			switch e.TaskCall.TaskStatus {
			case "input_required":
				c.status = "input_required"
			case "cancelled":
				// Terminal without a result, but stopped on purpose rather than broken,
				// so it should not read as a generic error in the row.
				c.status = "cancelled"
			case "failed":
				c.status = "err"
				if e.TaskCall.Err != nil {
					link += " · " + e.TaskCall.Err.Message
				}
			}
		}
		if c.detail == "" {
			c.detail = link
		} else {
			c.detail = link + " · " + c.detail
		}
	}
	if e.MRTRRoot != "" {
		// A multi round-trip retry carries a different id by design, so without
		// saying what it continues the row looks like an unrelated second call.
		link := "continues id " + e.MRTRRoot
		if c.detail == "" {
			c.detail = link
		} else {
			c.detail = link + " · " + c.detail
		}
	}
	if e.MRTRStateIssue != "" {
		c.status = "state!"
	}
	return c
}

// parseProgress reads a notifications/progress payload. It reports ok only when a
// total is present, so the caller can fall back to raw JSON otherwise.
func parseProgress(raw json.RawMessage) (progressBar, bool) {
	var msg struct {
		Params struct {
			Progress      float64         `json:"progress"`
			Total         float64         `json:"total"`
			ProgressToken json.RawMessage `json:"progressToken"`
		} `json:"params"`
	}
	if json.Unmarshal(raw, &msg) != nil || msg.Params.Total == 0 {
		return progressBar{}, false
	}
	token := strings.Trim(string(msg.Params.ProgressToken), `"`)
	return progressBar{done: int(msg.Params.Progress), total: int(msg.Params.Total), token: token}, true
}

// toolErrorText pulls the human message out of a tool-error result
// ({"content":[{"type":"text","text":"…"}],"isError":true}).
func toolErrorText(result json.RawMessage) string {
	var r struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(result, &r) == nil && len(r.Content) > 0 && r.Content[0].Text != "" {
		return r.Content[0].Text
	}
	return compactJSON(result)
}

// transportBody flattens the observed body of a transport frame into one line a
// row can hold. A JSON body arrives in Raw, while a non-JSON one arrives in Text
// (splitObserved routes it there), and non-JSON is the common case here since
// this is typically a gateway's HTML error page. That page spans many lines and
// is written by whatever is on the other end: truncate measures width, so a
// short but multi-line detail passes it untouched and breaks the row, and a raw
// escape sequence would drive the terminal rather than be shown in it.
func transportBody(e store.EventView) string {
	if len(e.Raw) > 0 {
		return compactJSON(e.Raw)
	}
	var b strings.Builder
	pending := false
	for _, r := range e.Text {
		switch {
		case unicode.IsSpace(r):
			pending = b.Len() > 0 // collapse a run, and never lead with one
		case unicode.IsControl(r):
			// Dropped rather than escaped. There is nothing here worth reading.
		default:
			if pending {
				b.WriteRune(' ')
				pending = false
			}
			b.WriteRune(r)
		}
	}
	return b.String()
}

// rpcErrorText renders a JSON-RPC error for a one-line preview. The code was
// missing from this row entirely, so a reader could not tell a spec-defined
// -32601 from whatever number a server picked for itself.
func rpcErrorText(err proxy.RPCError) string {
	head := store.ErrorCodeText(err.Code)
	if err.Message == "" {
		return head
	}
	return head + ": " + err.Message
}

// compactJSON renders raw JSON on a single line for the DETAIL preview column.
func compactJSON(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return strings.TrimSpace(string(raw))
	}
	return b.String()
}

func (m Model) statusStyle(e store.EventView) lipgloss.Style {
	if e.Kind == store.EventInvalid {
		return m.styles.invalid
	}
	if e.Warning != "" {
		return m.styles.warn
	}
	// A truncated observation reads "warn" in the row, so its cell must be warn
	// colored too. It no longer rides the Warning field, so check it explicitly.
	if e.Truncated {
		return m.styles.warn
	}
	if e.Deprecated != "" {
		return m.styles.warn
	}
	if e.CacheStaleRefetch != "" {
		return m.styles.warn
	}
	if e.Call != nil {
		switch {
		case e.Call.State == store.Pending:
			return m.styles.pending
		case e.Call.State == store.Streaming:
			return m.styles.follow
		case e.Call.State == store.Superseded:
			return m.styles.warn // never answered, not a success
		case e.Call.State == store.Cancelled:
			return m.styles.warn
		case e.Call.Failed():
			return m.styles.respErr
		default:
			return m.styles.resp
		}
	}
	return m.styles.dim
}

// kindStyle colors the direction glyph and METHOD by frame kind, requests blue,
// responses neutral fg, notifications and invalid frames comment, stderr comment
// italic. Verdict color never lands here, only in STATUS, DUR, and the counters.
func (m Model) kindStyle(e store.EventView) lipgloss.Style {
	switch e.Kind {
	case store.EventRequest:
		return m.styles.req
	case store.EventResponse:
		return m.styles.neutral
	default: // notification, stderr, invalid, all neutral comment, told apart by glyph
		return m.styles.notif
	}
}

// ---- help -----------------------------------------------------------------

type helpGroup struct {
	title string
	keys  [][2]string
}

// renderHelp is the keybindings reference, a centered bordered overlay (the
// inspector chrome) with a two-column grid of sections and a title line. The keys
// are the ones the model actually binds, descriptions avoid slashes except in key
// forms like x / y.
func (m Model) renderHelp() string {
	nav := helpGroup{"NAVIGATION", [][2]string{
		{"j / k · ↑ / ↓", "move up or down"},
		{"g / G", "go to top or bottom"},
		{"ctrl-f / ctrl-b", "page down or up"},
		{"[ / ]", "previous or next session"},
		{"enter", "open session or frame"},
		{"esc", "back up, or lift a filter or a cleared view"},
	}}
	frameActions := helpGroup{"FRAME ACTIONS", [][2]string{
		{"r", "replay the selected tool call"},
		{"R", "edit params and replay the selected call"},
		{"c", "show negotiated capabilities"},
		{"s", "show per-tool latency and error summary"},
		{"l", "show what servers asked the user for"},
		{"i", "show interactions with per-hop timing"},
		{"p", "pause or resume the stream"},
		{"f", "toggle follow"},
		{"ctrl-l", "clear the stream view, esc brings it back"},
	}}
	manage := helpGroup{"MANAGE", [][2]string{
		{"y", "copy frame JSON or log path"},
		{"e", "export session as HTML"},
		{"ctrl-d", "delete the selected session"},
	}}
	views := helpGroup{"VIEWS & SEARCH", [][2]string{
		{"/", "filter the current table"},
		{":", "command mode"},
		{"shift+N/R/S/E/L", "sort sessions by column"},
		{"shift+T/M/I/D/S", "sort stream by column"},
		{"?", "toggle this help"},
	}}
	inFrame := helpGroup{"IN A FRAME", [][2]string{
		{"/", "search within the frame"},
		{"n / N", "next or previous match"},
		{"x", "jump to the paired frame"},
		{"y", "copy the frame JSON"},
	}}
	general := helpGroup{"GENERAL", [][2]string{
		{":q", "quit"},
	}}
	filter := helpGroup{"STREAM FILTER QUERY", [][2]string{
		{"<text>", "substring over method, tool, id, payload"},
		{"tool:echo", "by tool name"},
		{"status:err|warn|ok|pending|cancel|late|bad|mismatch", "by outcome"},
		{"kind:req|resp|notify|stderr|invalid", "by message type"},
		{"dir:c2s|s2c", "by direction"},
		{"method:tools/call", "by method"},
		{"id:7", "by id"},
	}}

	// One shared key-column width across both halves, so every description starts
	// at the same column and the grid reads evenly.
	keyW := max(helpKeyWidth(nav, frameActions, manage), helpKeyWidth(views, inFrame, general))
	left := m.helpColumn(keyW, nav, frameActions, manage)
	right := m.helpColumn(keyW, views, inFrame, general)
	grid := lipgloss.JoinHorizontal(lipgloss.Top, left, "    ", right)
	filterBlock := m.helpSection(helpKeyWidth(filter), filter)

	contentW := max(lipgloss.Width(grid), lipgloss.Width(filterBlock))
	ver := Version
	if !strings.HasPrefix(ver, "v") {
		ver = "v" + ver
	}
	title := m.styles.infoVal.Render("KEYBINDINGS")
	verText := m.styles.faint.Render("mcpsnoop " + ver)
	titleGap := max(contentW-lipgloss.Width(title)-lipgloss.Width(verText), 1)
	titleLine := title + strings.Repeat(" ", titleGap) + verText

	body := lipgloss.JoinVertical(lipgloss.Left, titleLine, "", grid, "", filterBlock)
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).BorderForeground(m.theme.blue).Padding(0, 2).
		Render(body)
	footer := " " + m.styles.faint.Render("? or esc to close")
	panel := lipgloss.JoinVertical(lipgloss.Left, box, footer)
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, panel)
}

// helpKeyWidth is the widest key cell across the given groups.
func helpKeyWidth(gs ...helpGroup) int {
	w := 0
	for _, g := range gs {
		for _, k := range g.keys {
			w = max(w, lipgloss.Width(k[0]))
		}
	}
	return w
}

// helpSection renders one group, a blue title over key/description rows whose
// descriptions all start at keyW so the column stays even.
func (m Model) helpSection(keyW int, g helpGroup) string {
	rows := []string{m.styles.sectionHead.Render(g.title)}
	for _, k := range g.keys {
		gap := keyW - lipgloss.Width(k[0]) + 2
		rows = append(rows, "  "+m.styles.hintKey.Render(k[0])+strings.Repeat(" ", gap)+m.styles.hintDesc.Render(k[1]))
	}
	return strings.Join(rows, "\n")
}

// helpColumn stacks sections into one column with a blank line between them, all
// sharing keyW so descriptions line up across groups.
func (m Model) helpColumn(keyW int, gs ...helpGroup) string {
	parts := make([]string, len(gs))
	for i, g := range gs {
		parts[i] = m.helpSection(keyW, g)
	}
	return strings.Join(parts, "\n\n")
}

// ---- inspector / capabilities / replay content ----------------------------

// inspectorBody is the scrollable content of the frame inspector, the pretty
// JSON (or the raw stderr line) in plain form. It is numbered and highlighted for
// display and searched in plain form.
func (m Model) inspectorBody() string {
	if m.inspect < 0 || m.inspect >= len(m.full) {
		return ""
	}
	e := m.full[m.inspect]
	var b strings.Builder
	// Both of these are wire bytes. A stderr line is whatever the server chose to
	// log, which the spec allows to be any UTF-8, and prettyJSON hands back the
	// original bytes when they are not valid JSON, which is exactly the traffic
	// this tool exists to show. safeBody keeps them multiline and readable while
	// making any escape sequence in them visible rather than executable.
	if e.Text != "" {
		b.WriteString(safeBody(e.Text))
		if len(e.Raw) > 0 {
			b.WriteString("\n")
		}
	}
	if len(e.Raw) > 0 {
		b.WriteString(safeBody(prettyJSON(e.Raw)))
	}
	// A frame whose body the live store released still has a row, a verdict and a
	// place in the timeline, and saying nothing here would read as a server that
	// sent an empty frame. The log on disk is untouched.
	// The notes below are plain text. The body is numbered and highlighted as wire
	// text, which strips control characters, so a note styled here showed its
	// colour codes as text and broke the wrapping.
	if e.BodyReleased {
		b.WriteString("body released to stay inside the live memory budget; open the session log to read it")
	}
	// A frame with nothing to show, an HTTP status with no body or the client
	// leaving an exchange, says so, rather than showing an empty first line that
	// reads as a body that failed to load.
	if e.Text == "" && len(e.Raw) == 0 && !e.BodyReleased {
		note := "no body"
		if e.Abandoned {
			note = "no message of its own, mcpsnoop records the client leaving the exchange before its answer came back"
		}
		b.WriteString(note)
	}
	return b.String()
}

// inspectorHeader is the single fixed line above the inspector body, the frame
// meta joined by faint dots on the left and the pair widget plus timestamp on the
// right, sized to width w.
func (m Model) inspectorHeader(w int) string {
	if m.inspect < 0 || m.inspect >= len(m.full) {
		return ""
	}
	e := m.full[m.inspect]
	c := m.streamCells(e)
	sep := m.styles.faint.Render(" · ")
	parts := []string{m.styles.dim.Render(dirLabel(e.Dir))}
	if e.Call != nil {
		if e.Call.Method != "" {
			parts = append(parts, m.styles.req.Render(safeCell(e.Call.Method)))
		}
		parts = append(parts, m.styles.dim.Render("id "+safeCell(e.Call.ID)))
		if d, known := inspectorDuration(*e.Call); known {
			parts = append(parts, m.styles.dim.Render(d.Round(time.Millisecond).String()))
		}
	}
	if c.status != "" {
		parts = append(parts, m.statusStyle(e).Render(safeCell(c.status)))
	}
	left := m.styles.infoVal.Render(fmt.Sprintf("FRAME %d/%d", m.inspect+1, len(m.full))) + "  " + strings.Join(parts, sep)
	right := m.pairWidget() + sep + m.styles.faint.Render(e.TS.Format("15:04:05.000"))
	head := bar(w, left, right)
	// A second chrome line carries the Streamable HTTP request headers (SEP-2243
	// routing and parameter headers plus MCP-Protocol-Version) when the request had
	// them. Wire-supplied values are quoted when they contain controls so this fixed
	// chrome cannot grow extra terminal rows. overlayHeaderH tracks the extra line.
	if hasTransportMeta(e) {
		var rp []string
		if e.MCPMethod != "" {
			rp = append(rp, m.styles.dim.Render("Mcp-Method ")+m.styles.neutral.Render(safeCell(e.MCPMethod)))
		}
		if e.MCPName != "" {
			rp = append(rp, m.styles.dim.Render("Mcp-Name ")+m.styles.neutral.Render(safeCell(e.MCPName)))
		}
		if e.MCPProtocolVersion != "" {
			rp = append(rp, m.styles.dim.Render("MCP-Protocol-Version ")+m.styles.neutral.Render(safeCell(e.MCPProtocolVersion)))
		}
		for _, header := range e.MCPParamHeaders {
			rp = append(rp, m.styles.dim.Render(safeCell(header.Name)+" ")+m.styles.neutral.Render(safeCell(header.Value)))
		}
		if e.HTTPStatus != 0 {
			rp = append(rp, m.styles.dim.Render("HTTP ")+m.styles.neutral.Render(fmt.Sprintf("%d %s", e.HTTPStatus, http.StatusText(e.HTTPStatus))))
		}
		if e.AuthChallenge != "" {
			rp = append(rp, m.styles.dim.Render("WWW-Authenticate ")+m.styles.neutral.Render(safeCell(e.AuthChallenge)))
		}
		head += "\n" + bar(w, strings.Join(rp, sep), "")
	}
	if verdicts := m.inspectorVerdicts(e, w); len(verdicts) > 0 {
		head += "\n" + strings.Join(verdicts, "\n")
	}
	return head
}

// inspectorDuration is how long the call ran, as far as the capture says. A call
// cancelled with no answer ran until it was cancelled, and Duration reports zero
// for it, which the header printed as a call that took no time at all.
func inspectorDuration(c store.CallView) (time.Duration, bool) {
	if c.State == store.Cancelled && !c.LateResult {
		if c.CancelledAt.IsZero() || c.Start.IsZero() {
			return 0, false
		}
		return c.CancelledAt.Sub(c.Start), true
	}
	return c.Duration(), true
}

// truncatedNote is how a frame whose observed copy hit the frame cap is described,
// in the stream and in the inspector alike.
const truncatedNote = "observed copy truncated at the frame cap, forwarding unaffected"

// maxVerdictLines bounds the verdict lines above the inspector body, so a frame
// carrying a great many warnings still leaves room for the body it describes.
const maxVerdictLines = 8

// inspectorVerdicts are what mcpsnoop concluded about the inspected frame, its
// protocol warning, a truncated copy, a deprecation, a cache refetch and an
// observation, one labelled entry each and wrapped to w. The stream carries them
// in a column that cuts a long one short, and the body below is the frame's own
// bytes, so without these lines a warning longer than the column could not be
// read anywhere in the TUI.
func (m Model) inspectorVerdicts(e store.EventView, w int) []string {
	const labelW = 13 // "observation" and two spaces
	var out []string
	add := func(label, text string, style lipgloss.Style) {
		if text == "" {
			return
		}
		for i, line := range strings.Split(softWrap(safeCell(text), max(w-labelW, 1)), "\n") {
			head := strings.Repeat(" ", labelW)
			if i == 0 {
				head = m.styles.dim.Render(cellL(label, labelW))
			}
			out = append(out, head+style.Render(line))
		}
	}
	// Invalid frames are explained by what they are, as in the stream.
	if e.Kind != store.EventInvalid {
		add("warning", e.Warning, m.styles.warn)
	}
	if e.Truncated {
		add("truncated", truncatedNote, m.styles.warn)
	}
	add("deprecated", e.Deprecated, m.styles.warn)
	add("cache", e.CacheStaleRefetch, m.styles.warn)
	add("observation", e.Observation, m.styles.neutral)
	if len(out) > maxVerdictLines {
		out = append(out[:maxVerdictLines-1], strings.Repeat(" ", labelW)+
			m.styles.dim.Render("… the rest is in the export, which carries every frame's warning whole"))
	}
	return out
}

// inspectorHeaderH is the number of fixed chrome lines above the inspector body,
// the meta line, a routing-headers line when the inspected frame has them, and
// one line per wrapped verdict.
func (m Model) inspectorHeaderH() int {
	if m.inspect < 0 || m.inspect >= len(m.full) {
		return 1
	}
	e := m.full[m.inspect]
	h := 1
	if hasTransportMeta(e) {
		h++
	}
	// Sized at the width the header is drawn at, which overlayDims gives without
	// depending on this height.
	w, _ := m.overlayDims()
	return h + len(m.inspectorVerdicts(e, w))
}

// hasTransportMeta reports whether a frame carries a second chrome line. The
// renderer and the height calculation both ask, and they must never disagree:
// one saying yes while the other says no leaves the inspector body off by a row.
func hasTransportMeta(e store.EventView) bool {
	return e.MCPMethod != "" || e.MCPName != "" || e.MCPProtocolVersion != "" || len(e.MCPParamHeaders) != 0 || e.HTTPStatus != 0
}

// pairWidget is the right side of the inspector header, req N ⇄ resp N with the
// current frame bright bold and the partner (what x jumps to) blue, or req N ⇄
// pending in cyan while a request awaits its response, or a plain seq N for a
// frame with no pair.
func (m Model) pairWidget() string {
	if m.inspect < 0 || m.inspect >= len(m.full) {
		return ""
	}
	e := m.full[m.inspect]
	plain := m.styles.faint.Render(fmt.Sprintf("seq %d", e.Seq))
	if e.Call == nil {
		return plain
	}
	arrow := m.styles.faint.Render(" ⇄  ")
	switch e.Kind {
	case store.EventRequest:
		cur := m.styles.infoVal.Render(fmt.Sprintf("req %d", e.Seq))
		if e.Call.State == store.Pending {
			return cur + arrow + m.styles.pending.Render("pending")
		}
		if e.Call.State == store.Streaming {
			return cur + arrow + m.styles.follow.Render("streaming")
		}
		if e.Call.State == store.Cancelled && !e.Call.LateResult {
			return cur + arrow + m.styles.warn.Render("cancel")
		}
		if pi, ok := m.pairIndex(m.inspect); ok {
			return cur + arrow + m.styles.req.Render(fmt.Sprintf("resp %d", m.full[pi].Seq))
		}
	case store.EventResponse:
		cur := m.styles.infoVal.Render(fmt.Sprintf("resp %d", e.Seq))
		if pi, ok := m.pairIndex(m.inspect); ok {
			return m.styles.req.Render(fmt.Sprintf("req %d", m.full[pi].Seq)) + arrow + cur
		}
	}
	return plain
}

// pairIndex finds the request for a response (or vice versa) so x can jump
// between the two halves of one exchange. Each event carries its own CallView
// copy, so the match is on the call identity, its id and start time.
func (m Model) pairIndex(sel int) (int, bool) {
	if sel < 0 || sel >= len(m.full) || m.full[sel].Call == nil {
		return 0, false
	}
	c := m.full[sel].Call
	want := store.EventRequest
	if m.full[sel].Kind == store.EventRequest {
		want = store.EventResponse
	}
	for i, e := range m.full {
		if i != sel && e.Kind == want && e.Call != nil && e.Call.ID == c.ID && e.Call.Start.Equal(c.Start) {
			return i, true
		}
	}
	return 0, false
}

func dirLabel(d proxy.Direction) string {
	if d == proxy.ServerToClient {
		return "s2c"
	}
	return "c2s"
}

// overlayPadX insets every overlay's content from its border by a fixed number
// of columns, so the inspector, capabilities, summary, and replay panels share
// one comfortable left and right margin instead of each starting flush.
const overlayPadX = 2

// renderOverlay draws the active overlay, a centered rounded panel with fixed
// chrome above a scrollable body and a hint footer below.
func (m Model) renderOverlay() string {
	cw, _ := m.overlayDims()
	ch := m.overlayHeaderH + m.vp.Height + 1 // header lines, the content-sized viewport, the indicator
	inner := m.vp.View()
	if m.overlay == overlayInspector {
		inner = m.inspectorHeader(cw) + "\n" + inner
	}
	inner += "\n" + m.scrollLine(cw)
	boxW := cw + 2*overlayPadX
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).BorderForeground(m.theme.blue).
		Padding(0, overlayPadX).
		Width(boxW).Height(ch)
	panel := lipgloss.JoinVertical(lipgloss.Left, box.Render(inner), m.overlayFooter(boxW))
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, panel)
}

// panelBox renders body inside a rounded border with title embedded in the top
// edge and an optional faint rightTitle before the closing corner, sized to width
// w and height h. Body lines are clipped to the height with a faint count of what
// is hidden.
func (m Model) panelBox(title, rightTitle string, titleStyle lipgloss.Style, border lipgloss.TerminalColor, body string, w, h int) string {
	bs := lipgloss.NewStyle().Foreground(border)
	inner := max(w-2, 1)
	head := bs.Render("╭─") + " " + titleStyle.Render(ansi.Truncate(title, max(inner-3, 1), "…")) + " "
	tail := bs.Render("╮")
	if rightTitle != "" {
		rightTitle = ansi.Truncate(rightTitle, max(w-lipgloss.Width(head)-6, 0), "…")
		tail = " " + m.styles.faint.Render(rightTitle) + " " + bs.Render("─╮")
	}
	top := head + bs.Render(strings.Repeat("─", max(w-lipgloss.Width(head)-lipgloss.Width(tail), 0))) + tail

	lines := strings.Split(body, "\n")
	bodyH := max(h-2, 1)
	var rows []string
	for i := range bodyH {
		var content string
		switch {
		case i == bodyH-1 && len(lines) > bodyH:
			content = m.styles.faint.Render(fmt.Sprintf("… %d more lines", len(lines)-bodyH+1))
		case i < len(lines):
			content = lines[i]
		}
		rows = append(rows, bs.Render("│")+fitCell(content, inner)+bs.Render("│"))
	}
	bottom := bs.Render("╰" + strings.Repeat("─", inner) + "╯")
	return top + "\n" + strings.Join(rows, "\n") + "\n" + bottom
}

// fitCell pads or ansi-truncates s to exactly width w.
func fitCell(s string, w int) string {
	if lipgloss.Width(s) > w {
		return ansi.Truncate(s, w, "…")
	}
	return s + strings.Repeat(" ", max(w-lipgloss.Width(s), 0))
}

// overlayDims is the centered panel content width, capped near 110 columns, and
// the maximum viewport height. The returned width is the text area, the box
// interior less overlayPadX on each side. The whole modal (two borders, the
// padding, the header, the viewport, the indicator line, and the footer) is
// capped at rows-4, so a short payload sizes to its content instead of
// stretching to full screen.
func (m Model) overlayDims() (w, maxVpH int) {
	w = max(min(110, m.width-4)-2-2*overlayPadX, 1)
	maxVpH = max(m.height-8-m.overlayHeaderH, 1) // borders(2) + header + indicator(1) + footer(1)
	return w, maxVpH
}

// overlayFooter is the hint line under the panel, or the search prompt and live
// match count while searching.
func (m Model) overlayFooter(w int) string {
	if m.inputMode == inputSearch {
		right := ""
		if n := len(m.overlayMatches); n > 0 {
			right = m.styles.dim.Render(fmt.Sprintf("%d/%d match", m.overlayMatchIx+1, n))
		} else if m.overlaySearch != "" {
			right = m.styles.dim.Render("no match")
		}
		return bar(w, m.styles.prompt.Render(m.input.View()), right)
	}
	// The scroll hint appears only when the body actually overflows the viewport,
	// so every overlay reads the same way: a short digest that fits shows no scroll
	// hint, a long one does. Overlay-specific keys follow.
	var hs []hint
	if m.vp.TotalLineCount() > m.vp.Height {
		hs = append(hs, hint{"↑↓", "scroll"})
	}
	switch {
	case m.overlay == overlayInspector:
		hs = append(hs, hint{"/", "search"}, hint{"n/N", "match"}, hint{"y", "copy"})
		// r and x are only offered when they can act on the inspected frame.
		if m.canReplay() {
			hs = append(hs, hint{"r", "replay"}, hint{"R", "edit + replay"})
		}
		if _, ok := m.pairIndex(m.inspect); ok {
			hs = append(hs, hint{"x", "pair"})
		}
		hs = append(hs, hint{"esc", "close"})
	case m.overlay == overlayReplay && m.replayReq.Method != "":
		hs = append(hs, hint{"r", "replay again"}, hint{"R", "edit + replay"}, hint{"y", "copy"}, hint{"esc", "close"})
	default:
		hs = append(hs, hint{"y", "copy"}, hint{"esc", "close"})
	}
	right := ""
	switch {
	case m.confirm != "":
		right = m.confirmStyle().Render(m.confirm)
	case m.replaying:
		right = m.replaySpinner()
	case m.flashActive():
		right = m.flashStyle().Render(m.flash)
	}
	return bar(w, m.hintsRow(hs), right)
}

// scrollLine is the faint indicator of how much body is hidden below the fold,
// blank when everything fits.
func (m Model) scrollLine(w int) string {
	total, visible := m.vp.TotalLineCount(), m.vp.Height
	if total <= visible {
		return ""
	}
	pct := int(m.vp.ScrollPercent() * 100)
	hidden := max(total-visible-m.vp.YOffset, 0)
	txt := fmt.Sprintf("▲▼ %d%%", pct)
	if hidden > 0 {
		txt = fmt.Sprintf("▼ %d more lines · %d%%", hidden, pct)
	}
	return m.styles.faint.Render(txt)
}

func (m Model) capsContent() string {
	sid := m.currentSessionID()
	label := m.currentLabel()
	caps, ok := m.store.Capabilities(sid)
	if !ok {
		return m.styles.faint.Render("no capabilities observed yet for this session")
	}
	// This screen answers one question, which capabilities did each side declare,
	// with a marker per capability and nothing else. The raw declaration, with
	// listChanged and any other sub-flags, is one keystroke away in the inspector
	// on the frame that carried it (initialize, or a stateless _meta/server-discover).
	w, _ := m.overlayDims()
	title := m.capsTitle(label, valueOr(caps.ProtocolVersion, "unknown"), w)
	client := m.capSection("client", caps.ClientInfo, clientCapOrder, caps.Client)
	server := m.capSection("server", caps.ServerInfo, serverCapOrder, caps.Server)
	// A blank line under the title and one between the two groups.
	body := title + "\n\n" + client + "\n\n" + server
	// Extensions are negotiated per pair rather than declared per side, so they
	// get one block under both sections instead of a row inside each. The block
	// is omitted entirely when neither side advertised any, so an ordinary
	// session renders exactly as it did before.
	if section := m.extensionsSection(caps.Extensions); section != "" {
		body += "\n\n" + section
	}
	// The server may attach usage guidance for the model. Show it under the two
	// sections when present, dim so it never competes with the capability markers.
	if caps.Instructions != "" {
		body += "\n\n" + m.styles.dim.Render("instructions") + "\n" + m.styles.faint.Render(caps.Instructions)
	}
	return body
}

// capsTitle is the header line: the accent title and session label on the left,
// the negotiated protocol version dim on the right, filling the content width so
// the version sits flush against the panel's right margin.
func (m Model) capsTitle(label, version string, w int) string {
	left := m.styles.brand.Render("capabilities") + m.styles.faint.Render(" · ") + m.styles.bright.Render(label)
	right := m.styles.dim.Render("protocol ") + m.styles.neutral.Render(version)
	gap := max(w-lipgloss.Width(left)-lipgloss.Width(right), 1)
	return left + strings.Repeat(" ", gap) + right
}

// summary table column widths, all padded with lipgloss.Width so styled cells
// stay aligned.
const (
	sumToolW = 18
	// Wide enough for the longest schema label plus the "+" that means there is
	// more than one kind. At the label's own width the marker is truncated away
	// and a tool with one problem renders exactly like a tool with five.
	sumSchemaW = 8
	sumCallsW  = 7
	sumTripsW  = 6
	// The fixed columns without TRIPS come to seventy cells, which is exactly what
	// an eighty-column terminal gives an overlay. TRIPS is the one that drops when
	// there is no room, the way ACTIVITY and CLIENT drop from the sessions table,
	// so adding it did not start wrapping every row on a narrow screen.
	sumWidthWithoutTrips = 70
	sumErrW              = 6
	sumLatW              = 10
	sumDefW              = 9
	sumResW              = 10
	// covLabelW fits the longest gutter label plus a space. "definitions" is
	// eleven cells wide, so eleven would leave no gap at all and run the label
	// into its value.
	covLabelW   = 12
	driftLabelW = 20
)

func (m Model) summaryContent() string {
	sid := m.currentSessionID()
	label := m.currentLabel()
	summary, _ := m.store.ToolSummary(sid)
	_, unused, undeclared, hasTools := m.store.ToolUsage(sid)
	drift, hasDrift := m.store.ToolDrift(sid)
	findingsByName := map[string][]store.SchemaFinding{}

	if definitions, ok := m.store.ToolDefinitions(sid); ok {
		for _, d := range definitions {
			findingsByName[d.Name] = d.Findings
		}
	}
	// Costs come from ToolCosts rather than ToolDefinitions because that one is
	// gated on a complete tool list. A half-paginated list still has a real
	// per-tool weight, and blanking the column while showing the rows would read
	// as "this tool is free".
	costByName := map[string]store.ToolCost{}
	listCost, hasCost := m.store.ToolCosts(sid)
	for _, c := range listCost.PerTool {
		costByName[c.Name] = c
	}
	w, _ := m.overlayDims()

	calls := 0
	for _, t := range summary.Tools {
		calls += t.Calls
	}
	left := m.styles.brand.Render("tool summary") + m.styles.faint.Render(" · ") + m.styles.bright.Render(label)
	right := ""
	if calls > 0 {
		right = m.styles.dim.Render(fmt.Sprintf("%d calls", calls))
	}
	gap := max(w-lipgloss.Width(left)-lipgloss.Width(right), 1)
	header := left + strings.Repeat(" ", gap) + right

	// hasCost joins the guard because a seen tools/list is worth showing on its
	// own, even an empty one: a server that advertised no tools still answers the
	// fixed-cost question, with a 0 B definitions line, and that is a different
	// screen from a session that never listed at all.
	if len(summary.Tools) == 0 && !hasTools && !hasDrift && !hasCost {
		return header + "\n\n" + m.styles.dim.Render("no tool calls observed yet for this session")
	}

	var sections []string
	if hasDrift && drift.BaselineError != "" {
		sections = append(sections, m.styles.respErr.Render("tool baseline error")+"\n"+m.styles.warn.Render(drift.BaselineError))
	}
	if hasDrift && !drift.Empty() {
		if drift.Count() > 0 {
			sections = append(sections, m.definitionDriftSection(drift, w))
		}
	}
	// The fixed cost leads, because it is the one paid whether or not anything
	// below it was ever called.
	if hasCost {
		sections = append(sections, m.definitionCostLine(listCost))
	}

	// TABLE: every advertised tool plus any called one, so the full tool set is
	// visible from the start and its counts fill in as calls arrive. Uncalled
	// tools are faint 0-call rows; problems sort to the top (errors first, then by
	// the shown median latency descending), so idle tools sink to the bottom. The
	// ERR column carries the only verdict color, plus the cyan pending spinner,
	// and SCHEMA carries warn.
	tools := slices.Clone(summary.Tools)
	for _, name := range unused {
		tools = append(tools, store.ToolStats{Name: name})
	}
	slices.SortStableFunc(tools, func(a, b store.ToolStats) int {
		// Protocol errors outrank tool errors rather than sharing one bucket with
		// them. A tool that answers isError is reporting a domain outcome, so a
		// search that legitimately finds nothing used to sort above a server that
		// is actually broken.
		if ae, be := a.ProtocolErrors > 0, b.ProtocolErrors > 0; ae != be {
			if ae {
				return -1
			}
			return 1
		}
		if ae, be := a.ToolErrors > 0, b.ToolErrors > 0; ae != be {
			if ae {
				return -1
			}
			return 1
		}
		switch {
		case a.P50 > b.P50:
			return -1
		case a.P50 < b.P50:
			return 1
		default:
			return 0
		}
	})
	var t strings.Builder
	overlayW, _ := m.overlayDims()
	showTrips := overlayW >= sumWidthWithoutTrips+sumTripsW
	tripsHead := ""
	if showTrips {
		tripsHead = cellR("TRIPS", sumTripsW)
	}
	t.WriteString(m.styles.dim.Render(cellL("TOOL", sumToolW) +
		cellR("CALLS", sumCallsW) + tripsHead + cellR("ERR", sumErrW) + cellR("LATENCY", sumLatW) +
		cellR("DEF", sumDefW) + cellR("RESULT", sumResW) +
		"  " + cellL("SCHEMA", sumSchemaW)))
	for _, tool := range tools {
		base := m.styles.neutral
		if tool.Calls == 0 {
			base = m.styles.faint // an advertised-but-idle tool recedes until it is called
		}
		errCell := m.errCell(tool)
		// LATENCY is the median (p50), a plain number the reader judges for
		// themselves. A tool whose calls are all still in flight shows a live cyan
		// spinner rather than a dash.
		lat := base.Render(formatLatency(tool.P50))
		if tool.Pending > 0 && tool.Pending == tool.Calls {
			lat = m.styles.pending.Render(m.spinnerFrame())
		}
		// SCHEMA names the most notable thing about a tool's advertised schema,
		// plus a "+" when there is more than one kind. All but a missing root type
		// are observations about how a schema travels across clients rather than
		// verdicts on it, and even that one is a fact about a definition rather
		// than about a call, so the column carries the warn color throughout and
		// never the ERR column's red.
		// An empty cell is left blank rather than dotted. The ERR column already
		// uses · to mean zero, and repeating it here both adds noise on the common
		// case of a clean schema and makes a row match a search for either column.
		schemaCell := cellL("", sumSchemaW)
		if findings := findingsByName[tool.Name]; len(findings) > 0 {
			label := schemaKindLabel(headlineFinding(findings))
			if len(findings) > 1 {
				label += "+"
			}
			schemaCell = m.styles.warn.Render(cellL(label, sumSchemaW))
		}
		// DEF is what advertising the tool costs, once per conversation. RESULT
		// is what its answers have cost so far, and grows per call. Both carry
		// their unit so neither can be read as a token count. A tool the server
		// never advertised has no definition cost to show, which is a real state
		// (see the undeclared line below) rather than a zero.
		defCell := m.styles.faint.Render(cellR("·", sumDefW))
		if c, ok := costByName[tool.Name]; ok {
			defCell = cellR(base.Render(formatBytes(int64(c.Bytes))), sumDefW)
		}
		resCell := cellR(base.Render(formatBytes(tool.ResultBytes)), sumResW)
		// TRIPS is the most requests any one call of this tool took, so a tool that
		// elicits is visible without opening a panel. One round trip is what almost
		// every row says, so it is left blank rather than dotted. A column of dots is
		// noise, and the point of the column is the row that is not one.
		trips := ""
		if showTrips {
			trips = cellR("", sumTripsW)
			if tool.MaxRoundTrips > 1 {
				trips = cellR(m.styles.warn.Render(fmt.Sprintf("%d", tool.MaxRoundTrips)), sumTripsW)
			}
		}
		t.WriteString("\n" + base.Render(cellL(tool.Name, sumToolW)) +
			cellR(base.Render(fmt.Sprintf("%d", tool.Calls)), sumCallsW) +
			trips +
			cellR(errCell, sumErrW) +
			cellR(lat, sumLatW) +
			defCell + resCell +
			"  " + schemaCell)
	}
	sections = append(sections, t.String())

	// The worst single result is the per-call cost's tail, which a total hides:
	// one 4 MiB answer among a hundred small ones reads as an unremarkable
	// average until it is named.
	// The ERR column's two colors only teach themselves once, so the line naming
	// them appears exactly when there is a yellow number to explain. A session
	// whose only errors are protocol errors reads the red count without help.
	if proto, reported := errorSplit(summary.Tools); reported > 0 {
		sections = append(sections, m.styles.dim.Render(cellL("errors", covLabelW))+
			m.styles.respErr.Render(fmt.Sprintf("%d", proto))+m.styles.neutral.Render(" from the server, ")+
			m.styles.warn.Render(fmt.Sprintf("%d", reported))+m.styles.neutral.Render(" reported by the tool itself with isError"))
	}

	if name, worst := heaviestResult(summary.Tools); worst > 0 {
		sections = append(sections, m.styles.dim.Render(cellL("heaviest", covLabelW))+
			m.styles.neutral.Render(fmt.Sprintf("%s returned %s in one result", name, formatBytes(int64(worst)))))
	}

	// DRIFT: tools the client called that the server never advertised in
	// tools/list. They appear in the table too, but a red line flags them as a
	// contract mismatch worth noticing.
	if len(undeclared) > 0 {
		indent := strings.Repeat(" ", covLabelW)
		sections = append(sections, m.styles.dim.Render(cellL("undeclared", covLabelW))+m.styles.respErr.Render(wrapWords(undeclared, indent, w)))
	}

	return header + "\n\n" + strings.Join(sections, "\n\n")
}

// errCellPart is one styled piece of the ERR column. The column carries two
// different findings, so the colour is part of the answer rather than decoration
// and the pieces are decided separately from the string they render into.
type errCellPart struct {
	text  string
	style lipgloss.Style
}

// errCellParts decides what the ERR column says about one tool. Red is a
// protocol error, the server side being broken. Warn is result.isError, the tool
// reporting that the search found nothing or the input failed validation, which
// is the tool working. A tool with both shows them joined, red first, so the two
// counts stay legible without a second column in a table that is already 70
// cells wide before the panel border.
func (m Model) errCellParts(tool store.ToolStats) []errCellPart {
	var parts []errCellPart
	if tool.ProtocolErrors > 0 {
		parts = append(parts, errCellPart{fmt.Sprintf("%d", tool.ProtocolErrors), m.styles.respErr})
	}
	if tool.ProtocolErrors > 0 && tool.ToolErrors > 0 {
		parts = append(parts, errCellPart{"+", m.styles.faint})
	}
	if tool.ToolErrors > 0 {
		parts = append(parts, errCellPart{fmt.Sprintf("%d", tool.ToolErrors), m.styles.warn})
	}
	if len(parts) == 0 {
		parts = append(parts, errCellPart{"·", m.styles.faint})
	}
	return parts
}

func (m Model) errCell(tool store.ToolStats) string {
	var b strings.Builder
	for _, part := range m.errCellParts(tool) {
		b.WriteString(part.style.Render(part.text))
	}
	return b.String()
}

// schemaHeadlineOrder ranks findings for the single-label SCHEMA column. A
// non-object root leads because it is the only entry here that is a violation
// rather than an observation: the others say a schema may be read differently
// across clients, that one says a conforming client refuses the tool outright.
// A non-default dialect comes next because it changes how every keyword below it
// is read, so it frames the rest rather than sitting beside them.
// An external reference follows because it points outside the wire entirely,
// which is both the least portable case and the one the spec warns implementers
// about. The composition keywords come next, then an internal reference, then an
// untyped property, which is the weakest signal since a description often
// carries the meaning a type would.
var schemaHeadlineOrder = []store.SchemaFindingKind{
	store.FindingNonObjectRoot,
	store.FindingNonDefaultDialect,
	store.FindingExternalRef,
	store.FindingOneOf,
	store.FindingAnyOf,
	store.FindingAllOf,
	store.FindingNot,
	store.FindingRef,
	store.FindingUntypedProperty,
}

// headlineFinding picks which finding the column names. The store returns them
// in the order the walk met them, which is an artifact of schema layout rather
// than of how much each one matters, so the choice is made here.
func headlineFinding(findings []store.SchemaFinding) store.SchemaFindingKind {
	for _, want := range schemaHeadlineOrder {
		for _, f := range findings {
			if f.Kind == want {
				return want
			}
		}
	}
	return findings[0].Kind
}

// schemaKindLabel is the short display text for a schema finding kind in the
// narrow SCHEMA column. Display wording is a TUI concern, not the store's.
func schemaKindLabel(k store.SchemaFindingKind) string {
	switch k {
	case store.FindingNonObjectRoot:
		return "no root"
	case store.FindingNonDefaultDialect:
		return "dialect"
	case store.FindingExternalRef:
		return "ext ref"
	case store.FindingUntypedProperty:
		return "untyped"
	default:
		return string(k)
	}
}

func (m Model) definitionDriftSection(drift store.ToolDrift, width int) string {
	var lines []string
	// Driven by store.ToolDriftKinds, not a literal table: a kind missing here
	// while Count sees it lights the drift marker over a panel that says nothing
	// is wrong, which is worse than not detecting it.
	indent := strings.Repeat(" ", driftLabelW)
	for _, kind := range store.ToolDriftKinds {
		names := drift.Names(kind)
		if len(names) == 0 {
			continue
		}
		// A new slice, since Names hands back the drift's own, and every name went
		// through safeCell because the server chose it.
		shown := make([]string, len(names))
		for i, name := range names {
			shown[i] = safeCell(name)
		}
		lines = append(lines, m.styles.dim.Render(cellL(driftRowLabel(kind), driftLabelW))+m.styles.warn.Render(wrapWords(shown, indent, width)))
	}
	// Which way the annotations moved, loosening first. A tool that now claims less
	// than it was approved with is what can switch off a client's confirmation, so
	// it carries the warning colour and the other direction does not.
	shifted := make([]string, 0, len(drift.Shifts))
	for name := range drift.Shifts {
		shifted = append(shifted, name)
	}
	slices.Sort(shifted)
	for _, loosened := range []bool{true, false} {
		label, style := "tightened", m.styles.dim
		if loosened {
			label, style = "loosened", m.styles.warn
		}
		for _, name := range shifted {
			changes := drift.Shifts[name].Tightened
			if loosened {
				changes = drift.Shifts[name].Loosened
			}
			for _, c := range changes {
				words := []string{safeCell(name), c.Hint, safeCell(c.From), "→", safeCell(c.To)}
				lines = append(lines, m.styles.dim.Render(cellL(label, driftLabelW))+style.Render(wrapWords(words, indent, width)))
			}
		}
	}
	if len(drift.Unverified) > 0 {
		// Not drift and not an error. The baseline predates these fields, so we
		// have nothing to compare against and say so rather than implying either
		// that they are unchanged or that something is wrong.
		var kinds []string
		for _, kind := range drift.Unverified {
			kinds = append(kinds, driftRowLabel(kind))
		}
		lines = append(lines, m.styles.dim.Render(cellL("not covered", driftLabelW))+
			m.styles.dim.Render(wrapWords(kinds, indent, width)))
	}
	return m.styles.warn.Render("tool definition drift") + "\n" + strings.Join(lines, "\n")
}

// driftRowLabel is the short column label for a drift kind, sized for the
// fixed-width label column rather than for prose.
func driftRowLabel(kind store.ToolDriftKind) string {
	switch kind {
	case store.DriftToolAdded:
		return "added"
	case store.DriftToolRemoved:
		return "removed"
	case store.DriftDescription:
		return "description"
	case store.DriftInputSchema:
		return "input schema"
	case store.DriftTitle:
		return "title"
	case store.DriftOutputSchema:
		return "output schema"
	case store.DriftAnnotations:
		return "annotations"
	case store.DriftIcons:
		return "icons"
	}
	return string(kind)
}

// wrapWords lays space-separated words into lines no wider than width, each
// continuation line prefixed with indent, so a long name list wraps at word
// boundaries instead of splitting a name mid-way.
func wrapWords(words []string, indent string, width int) string {
	avail := max(width-lipgloss.Width(indent), 8)
	var b strings.Builder
	lineW := 0
	for i, word := range words {
		ww := lipgloss.Width(word)
		switch {
		case i == 0:
			b.WriteString(word)
			lineW = ww
		case lineW+1+ww > avail:
			b.WriteString("\n" + indent + word)
			lineW = ww
		default:
			b.WriteString(" " + word)
			lineW += 1 + ww
		}
	}
	return b.String()
}

// formatLatency renders a call latency compactly, with finer digits for smaller
// values, so every value fits the summary's fixed-width column instead of an
// over-precise string like 1.234567s. Zero means no completed calls, a dash.
func formatLatency(d time.Duration) string {
	switch {
	case d <= 0:
		return "-"
	case d < time.Millisecond:
		return d.Round(time.Microsecond).String()
	case d < time.Second:
		return d.Round(100 * time.Microsecond).String()
	default:
		return d.Round(10 * time.Millisecond).String()
	}
}

// definitionCostLine states what this server's tool list weighs before a
// single call is made: everything the server sent, and the part of it that the
// clients measured for this hand to the model. An unfinished tools/list reports
// a floor and says so, since presenting a partial sum as the total is the one
// way these numbers could mislead.
func (m Model) definitionCostLine(cost store.ToolListCost) string {
	tools := "tools"
	if cost.Tools == 1 {
		tools = "tool"
	}
	value := fmt.Sprintf("%d %s · %s", cost.Tools, tools, formatBytesProse(int64(cost.Bytes)))
	note := fmt.Sprintf(" of tool definitions, %s of it name, description and input schema", formatBytesProse(int64(cost.ModelBytes)))
	style := m.styles.neutral
	if !cost.Complete {
		value = fmt.Sprintf("%d %s · %s so far", cost.Tools, tools, formatBytesProse(int64(cost.Bytes)))
		note = ", tools/list never finished paginating"
		style = m.styles.warn
	}
	return m.styles.dim.Render(cellL("definitions", covLabelW)) + style.Render(value) + m.styles.faint.Render(note)
}

// heaviestResult names the tool with the largest single observed result.
// errorSplit totals the two kinds of failure across a session's tools, so the
// legend under the table can name them without recounting inside the renderer.
func errorSplit(tools []store.ToolStats) (protocol, reported int) {
	for _, t := range tools {
		protocol += t.ProtocolErrors
		reported += t.ToolErrors
	}
	return protocol, reported
}

func heaviestResult(tools []store.ToolStats) (string, int) {
	name, worst := "", 0
	for _, t := range tools {
		if t.MaxResultBytes > worst {
			name, worst = t.Name, t.MaxResultBytes
		}
	}
	return name, worst
}

// formatBytes renders a byte count for a narrow column. Bytes and never tokens:
// a token count is model specific, so mcpsnoop reports the exact bytes and lets
// the reader apply whatever ratio their model implies. The unit rides every
// value so no cell can be mistaken for a token count, and the binary units are
// spelled KiB and MiB rather than kB, because a number presented as exact
// should not quietly mean 1024.
func formatBytes(n int64) string {
	switch {
	case n <= 0:
		return "·"
	case n < 1<<10:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	}
}

// formatBytesProse is formatBytes without the table's zero dot. The dot means
// "nothing to show" in a narrow cell, but a sentence has to say zero out loud:
// a server advertising no tools costs 0 B, and that is worth reading as a fact
// rather than as a blank.
func formatBytesProse(n int64) string {
	if n <= 0 {
		return "0 B"
	}
	return formatBytes(n)
}

func infoLine(raw json.RawMessage) string {
	var info struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &info) != nil || info.Name == "" {
		return ""
	}
	if info.Version != "" {
		return info.Name + " v" + info.Version
	}
	return info.Name
}

// capLabelW is the label gutter, so the client and server implementation names
// start at the same column under the title.
const capLabelW = 8

// clientCapOrder and serverCapOrder are the standard MCP capabilities per side,
// in display order, so a capability a side did not declare still shows as a
// hollow ○ row instead of silently missing. Capabilities are an open set, so a
// side may also declare names outside these.
var (
	clientCapOrder = []string{"roots", "sampling", "elicitation"}
	serverCapOrder = []string{"tools", "resources", "prompts", "logging", "completions"}
)

// capLabelRow is one gutter row, a dim label padded to the gutter then its value.
// No trailing newline, the caller assembles the blocks.
func (m Model) capLabelRow(label, value string) string {
	return m.styles.dim.Render(cellL(label, capLabelW)) + value
}

// infoValue renders an implementation's name bright and its version faint, for
// the client and server rows.
func (m Model) infoValue(raw json.RawMessage) string {
	name, version := infoNameVersion(raw)
	switch {
	case name == "":
		return m.styles.faint.Render("unknown")
	case version != "":
		return m.styles.bright.Render(name) + " " + m.styles.faint.Render(version)
	default:
		return m.styles.bright.Render(name)
	}
}

func infoNameVersion(raw json.RawMessage) (name, version string) {
	var info struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &info) != nil {
		return "", ""
	}
	return info.Name, info.Version
}

// capSection renders one side of the handshake: the label and implementation
// row, then a filled ● row for every declared capability (the known ones in
// standard order, then any experimental extras) and a hollow ○ row for each
// known capability the side did not declare.
func (m Model) capSection(label string, info json.RawMessage, order []string, raw json.RawMessage) string {
	declared := capNames(raw)
	rows := []string{m.capLabelRow(label, m.infoValue(info))}

	known := make(map[string]bool, len(order))
	var absent []string
	for _, name := range order {
		known[name] = true
		if declared[name] {
			rows = append(rows, m.capRow(true, name))
		} else {
			absent = append(absent, name)
		}
	}
	// Never hide a declared capability: surface any outside the known set as a
	// present row too, so an experimental cap is visible rather than dropped.
	var extra []string
	for name := range declared {
		if !known[name] {
			extra = append(extra, name)
		}
	}
	slices.Sort(extra)
	for _, name := range extra {
		rows = append(rows, m.capRow(true, name))
	}
	for _, name := range absent {
		rows = append(rows, m.capRow(false, name))
	}
	return strings.Join(rows, "\n")
}

// capRow is one capability line: a two-space indent, a one-cell marker, then the
// name. Declared is a green ● with the name in text, absent a faint ○ with the
// name faint. Deprecated capabilities append a dim migration hint. ● and ○ share
// one cell width so the names align, and the filled/hollow glyph carries the
// state on its own so NO_COLOR stays legible.
func (m Model) capRow(present bool, name string) string {
	label := name
	if present {
		if note := store.DeprecatedCapabilityNote(name); note != "" {
			label = name + " (deprecated: " + note + ")"
			return "  " + m.styles.resp.Render("●") + " " + m.styles.warn.Render(label)
		}
		return "  " + m.styles.resp.Render("●") + " " + m.styles.neutral.Render(label)
	}
	return "  " + m.styles.faint.Render("○") + " " + m.styles.faint.Render(label)
}

// extensionsSection renders the negotiated extensions (SEP-2133) as one block
// under both capability sections, or "" when neither side advertised any, so
// the screen never grows an empty heading.
func (m Model) extensionsSection(extensions []store.ExtensionView) string {
	if len(extensions) == 0 {
		return ""
	}
	rows := make([]string, 0, len(extensions)+1)
	rows = append(rows, m.styles.dim.Render("extensions"))
	for _, e := range extensions {
		rows = append(rows, m.extensionRow(e))
	}
	return strings.Join(rows, "\n")
}

// extensionRow is one extension line, matching capRow's two-space indent and
// one-cell marker so the blocks align. The useful signal is agreement, not
// presence, so a filled ● means both sides advertised it and a hollow ○ names
// the side that advertised it alone. The glyph carries the state on its own so
// NO_COLOR stays legible, and the id is printed exactly as advertised, in
// reverse-DNS form, because that is what appears in the spec, in the traffic
// and in a bug report.
func (m Model) extensionRow(e store.ExtensionView) string {
	if e.Agreed() {
		return "  " + m.styles.resp.Render("●") + " " + m.styles.neutral.Render(e.ID)
	}
	side := "server only"
	if e.Client {
		side = "client only"
	}
	return "  " + m.styles.faint.Render("○") + " " + m.styles.faint.Render(e.ID+" ("+side+")")
}

// capNames returns the set of capability names a side declared. Values are
// ignored: this screen shows only whether a capability was declared, not its
// sub-flags. The extensions map is skipped: it is a container of extension ids
// rather than a capability, and it has its own section, so listing it here
// would render a phantom "extensions" capability alongside the real ones.
func capNames(raw json.RawMessage) map[string]bool {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return nil
	}
	set := make(map[string]bool, len(obj))
	for name := range obj {
		if name == store.ExtensionsCapability {
			continue
		}
		set[name] = true
	}
	return set
}

func valueOr(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

// ---- small helpers --------------------------------------------------------

func arrow(d proxy.Direction) string {
	if d == proxy.ServerToClient {
		return "←"
	}
	return "→"
}

// highlightMatches wraps every case-insensitive occurrence of q in line with
// style. Content is mostly plain JSON, so byte indexing is safe enough here.
func highlightMatches(line, q string, style lipgloss.Style) string {
	if q == "" {
		return line
	}
	low, lq := strings.ToLower(line), strings.ToLower(q)
	var b strings.Builder
	for i := 0; ; {
		j := strings.Index(low[i:], lq)
		if j < 0 {
			b.WriteString(line[i:])
			return b.String()
		}
		j += i
		b.WriteString(line[i:j])
		b.WriteString(style.Render(line[j : j+len(q)]))
		i = j + len(q)
	}
}

// numberBody wraps each logical line of body to width, prefixes a 3-wide faint
// line number (blank on wrapped continuations), and optionally syntax-highlights
// the JSON. The highlighted and plain forms wrap identically so search line
// indices line up.
func (m Model) numberBody(body string, width int, highlight bool) string {
	const gutterW = 5 // a 3-wide number plus two spaces
	textW := max(width-gutterW, 1)
	num := lipgloss.NewStyle().Foreground(m.theme.faint)
	var out []string
	for i, line := range strings.Split(body, "\n") {
		content := line
		if highlight {
			content = m.highlightJSON(line)
		}
		for j, disp := range strings.Split(ansi.Hardwrap(content, textW, false), "\n") {
			switch {
			case j > 0:
				out = append(out, strings.Repeat(" ", gutterW)+disp)
			case highlight:
				out = append(out, num.Render(fmt.Sprintf("%3d  ", i+1))+disp)
			default:
				out = append(out, fmt.Sprintf("%3d  ", i+1)+disp)
			}
		}
	}
	return strings.Join(out, "\n")
}

// highlightJSON colors one line of pretty-printed JSON, keys blue, string values
// green, numbers yellow, true/false/null red, and structural punctuation faint.
// It scans runes so a color never lands inside a multibyte sequence.
func (m Model) highlightJSON(line string) string {
	// Only keys carry color. Values (strings, numbers, true/false/null) stay
	// neutral so the verdict hues (red err, cyan pending) never leak into the body
	// and read as false signals, and punctuation recedes.
	key := lipgloss.NewStyle().Foreground(m.theme.blue)
	str := lipgloss.NewStyle().Foreground(m.theme.fg)
	num := str
	lit := str
	punc := lipgloss.NewStyle().Foreground(m.theme.faint)

	r := []rune(line)
	var b strings.Builder
	for i := 0; i < len(r); {
		c := r[i]
		switch {
		case c == '"':
			j := i + 1
			for j < len(r) {
				if r[j] == '\\' {
					j += 2
					continue
				}
				if r[j] == '"' {
					break
				}
				j++
			}
			end := min(j+1, len(r))
			text := string(r[i:end])
			k := end
			for k < len(r) && r[k] == ' ' {
				k++
			}
			if k < len(r) && r[k] == ':' {
				b.WriteString(key.Render(text)) // a key is a string followed by a colon
			} else {
				b.WriteString(str.Render(text))
			}
			i = end
		case c >= '0' && c <= '9' || (c == '-' && i+1 < len(r) && r[i+1] >= '0' && r[i+1] <= '9'):
			j := i + 1
			for j < len(r) && isNumberRune(r[j]) {
				j++
			}
			b.WriteString(num.Render(string(r[i:j])))
			i = j
		case c == 't' || c == 'f' || c == 'n':
			if w := literalAt(r, i); w != "" {
				b.WriteString(lit.Render(w))
				i += len([]rune(w))
				continue
			}
			b.WriteRune(c)
			i++
		case strings.ContainsRune("{}[],:", c):
			b.WriteString(punc.Render(string(c)))
			i++
		default:
			b.WriteRune(c)
			i++
		}
	}
	return b.String()
}

func isNumberRune(c rune) bool {
	return c >= '0' && c <= '9' || c == '.' || c == '-' || c == '+' || c == 'e' || c == 'E'
}

// literalAt reports the JSON literal (true, false, null) starting at i, if any.
func literalAt(r []rune, i int) string {
	for _, lit := range []string{"true", "false", "null"} {
		n := len([]rune(lit))
		if i+n <= len(r) && string(r[i:i+n]) == lit && (i+n == len(r) || !isLetterRune(r[i+n])) {
			return lit
		}
	}
	return ""
}

func isLetterRune(c rune) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

var sparkRamp = []rune("⣀⣄⣤⣶⣿")

// spark renders bucket counts as a sparkline, scaled to the busiest bucket.
func spark(buckets []int) string {
	hi := 0
	for _, v := range buckets {
		hi = max(hi, v)
	}
	var b strings.Builder
	for _, v := range buckets {
		i := 0
		if hi > 0 {
			i = v * (len(sparkRamp) - 1) / hi
		}
		b.WriteRune(sparkRamp[i])
	}
	return b.String()
}

// shortDur formats a latency compactly, ms below a second and one decimal second
// above.
func shortDur(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Round(time.Millisecond)/time.Millisecond)
	}
	return fmt.Sprintf("%.1fs", d.Seconds())
}

// sortMark returns the ▾/▴ arrow appended to the active column header.
func sortMark(st sortState, col string) string {
	if st.col != col {
		return ""
	}
	if st.desc {
		return " ▾"
	}
	return " ▴"
}

// onboardingSnippet is the config line shown in the empty state and copied by y.
const onboardingSnippet = `"command": "mcpsnoop", "args": ["--", "node", "build/index.js"]`

// onboardingCard is the first-run empty state, a self-bordered centered card
// telling the user how to attach mcpsnoop. Rendered via lipgloss.Place by the
// caller.
func (m Model) onboardingCard() string {
	num := m.styles.hintKey.Render
	dim := m.styles.dim.Render
	const cardW = 68

	brand := m.styles.brand.Render("▍mcpsnoop")
	waiting := dim("waiting for MCP traffic ") + m.styles.follow.Render(m.spinnerFrame())
	gap := max(cardW-lipgloss.Width(brand)-lipgloss.Width(waiting), 1)
	titleRow := brand + strings.Repeat(" ", gap) + waiting
	rule := m.styles.faint.Render(strings.Repeat("─", cardW))

	snippet := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).BorderForeground(m.theme.border).Padding(0, 1).
		Render(m.highlightJSON(onboardingSnippet))
	copyHint := "  " + num("y") + " " + dim("copy snippet")

	step1 := num("1.") + "  " + dim("wrap your server in your client's MCP config")
	step2 := num("2.") + "  " + dim("use your client, every tool call lands here live")

	label := func(s string) string { return dim(s + strings.Repeat(" ", max(18-len(s), 1))) }
	http := label("Streamable HTTP") + m.styles.hintKey.Render("mcpsnoop http --target <url>")
	demo := label("Just want a look") + m.styles.hintKey.Render("mcpsnoop demo")

	footer := m.styles.faint.Render("shim socket ready · " + homeAbbrev(paths.Base()))

	inner := lipgloss.JoinVertical(lipgloss.Left,
		titleRow, rule, "",
		step1, "", snippet, copyHint, "", step2, "",
		http, demo, "",
		footer,
	)
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).BorderForeground(m.theme.border).
		Padding(1, 3).Render(inner)
}

// frameText is the copy-to-clipboard payload for a frame, pretty JSON, or the
// stderr line. This one does not reach the terminal through View, so it carries
// its own escaping: pasting a captured escape sequence into a shell, an issue or
// another terminal would run it there instead.
func frameText(e store.EventView) string {
	if len(e.Raw) > 0 {
		return safeBody(prettyJSON(e.Raw))
	}
	return safeBody(e.Text)
}

func prettyJSON(raw json.RawMessage) string {
	var buf bytes.Buffer
	if err := json.Indent(&buf, raw, "", "  "); err != nil {
		return string(raw)
	}
	return buf.String()
}

func humanAge(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	default:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
}

// cellL / cellR pad (or truncate) s to width w, left/right aligned.
func cellL(s string, w int) string {
	s = truncate(s, w)
	if pad := w - lipgloss.Width(s); pad > 0 {
		return s + strings.Repeat(" ", pad)
	}
	return s
}

func cellR(s string, w int) string {
	s = truncate(s, w)
	if pad := w - lipgloss.Width(s); pad > 0 {
		return strings.Repeat(" ", pad) + s
	}
	return s
}

func window(sel, n, rows int) (int, int) {
	if rows <= 0 || n == 0 {
		return 0, 0
	}
	if n <= rows {
		return 0, n
	}
	start := sel - rows/2
	if start < 0 {
		start = 0
	}
	if start+rows > n {
		start = n - rows
	}
	return start, start + rows
}

// truncate shortens s to at most w terminal cells, appending an ellipsis when it
// cuts. It measures in cells throughout (the unit lipgloss.Width uses), never rune
// counts, so a wide rune (CJK, emoji) is two cells and cannot overrun the budget.
// With wide runes an exact fit is not always possible, so the result may be a cell
// narrower than w; callers (cellL, cellR) pad the remainder.
func truncate(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= w {
		return s
	}
	// One cell is reserved for the ellipsis. Take runes until the next one would
	// push the accumulated width past that budget. Advance by the rune's real byte
	// size from the source, not len(string(r)): an invalid byte decodes to U+FFFD
	// (three bytes re-encoded) after consuming one, so computing the offset from the
	// re-encoded form would overshoot and misalign the cell.
	budget := w - 1
	width, end := 0, 0
	for end < len(s) {
		r, size := utf8.DecodeRuneInString(s[end:])
		rw := lipgloss.Width(string(r))
		if width+rw > budget {
			break
		}
		width += rw
		end += size
	}
	if end == 0 {
		return "" // the budget cannot fit even one rune, so no bare ellipsis
	}
	return s[:end] + "…"
}

// softWrap hard-wraps any line wider than width so long values (e.g. a big JSON
// string) stay visible in the inspector instead of running off the edge. Lines
// already within width are left untouched. ANSI-aware.
func softWrap(s string, width int) string {
	if width <= 1 {
		return s
	}
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if lipgloss.Width(line) > width {
			lines[i] = ansi.Hardwrap(line, width, false)
		}
	}
	return strings.Join(lines, "\n")
}

// formatCacheHint renders what the server declared, including a ttlMs of 0,
// which the spec gives the meaning "immediately stale" rather than "unset".
func formatCacheHint(h store.CacheHint) string {
	switch {
	case h.TTLPresent && h.Scope != "":
		return fmt.Sprintf("cache ttlMs=%d cacheScope=%s", h.TTLMs, h.Scope)
	case h.TTLPresent:
		return fmt.Sprintf("cache ttlMs=%d", h.TTLMs)
	default:
		return fmt.Sprintf("cache cacheScope=%s", h.Scope)
	}
}

// elicitContent renders the elicitation ledger overlay: every question a server
// put to the user through the client, and what came back.
//
// It shows the shape of each question and never its content. What the user typed
// is in the capture for anyone who needs it, and leaving it out is what makes
// this panel safe to screenshot whatever the session was redacted with, which
// matters most in url mode, where the specification puts credentials on purpose.
func (m Model) elicitContent() string {
	rows := m.store.Elicitations(m.currentSessionID())
	if len(rows) == 0 {
		return m.styles.panelTitle.Render("elicitations") + "\n\n" +
			m.styles.dim.Render("no server asked the user for anything in this session")
	}

	var b strings.Builder
	b.WriteString(m.styles.panelTitle.Render("elicitations") + "  " +
		m.styles.faint.Render(countLabel(len(rows), len(rows), "question")) + "\n")
	b.WriteString(m.styles.faint.Render("what each server asked for, and what the user answered. "+
		"submitted values stay in the capture and are deliberately not shown here") + "\n")

	for _, row := range rows {
		who := row.Method
		if row.ToolName != "" {
			who = row.Method + " " + row.ToolName
		}
		b.WriteString("\n" + m.styles.bright.Render(who) +
			m.styles.faint.Render("  id "+row.CallID+"  ["+row.Mode+"]  "+row.Key) + "\n")
		if row.Message != "" {
			b.WriteString(m.styles.neutral.Render("  "+row.Message) + "\n")
		}
		switch {
		case row.URL != "":
			// The full address, because the specification makes a client show it whole
			// before consent, and the host called out, because it tells one to
			// highlight the domain against subdomain spoofing.
			b.WriteString(m.styles.dim.Render(cellL("  url", 10)) + m.styles.neutral.Render(row.URL) + "\n")
			if row.Host != "" {
				b.WriteString(m.styles.dim.Render(cellL("  host", 10)) + m.styles.warn.Render(row.Host) + "\n")
			}
		case len(row.Fields) > 0:
			parts := make([]string, 0, len(row.Fields))
			for _, f := range row.Fields {
				typ := f.Type
				if typ == "" {
					// Not a type the server declared. A redacted subschema arrives here, and
					// printing mcpsnoop's own placeholder would present it as one.
					typ = "unknown"
				}
				parts = append(parts, f.Name+" "+m.styles.faint.Render(typ))
			}
			b.WriteString(m.styles.dim.Render(cellL("  fields", 10)) + m.styles.neutral.Render(strings.Join(parts, ", ")) + "\n")
		}
		b.WriteString(m.styles.dim.Render(cellL("  answer", 10)) + m.elicitAnswer(row) + "\n")
	}
	return b.String()
}

// elicitAnswer renders what the user did. Accept, decline and cancel are the
// three the specification names, and anything else is a client mcpsnoop does not
// recognise, which is shown as it arrived rather than dropped.
func (m Model) elicitAnswer(row store.ElicitationView) string {
	if row.Pending() {
		return m.styles.pending.Render("pending") + m.styles.faint.Render("  no retry ever answered this")
	}
	style := m.styles.neutral
	switch row.Action {
	case "accept":
		style = m.styles.resp
	case "decline", "cancel":
		style = m.styles.warn
	}
	return style.Render(row.Action) +
		m.styles.faint.Render("  after "+formatLatency(row.Elapsed))
}

// interactContent renders the interactions overlay: one entry per logical
// operation, with the per-hop breakdown of a chain.
//
// Under multi round-trip requests one tool call is several requests, and the
// seconds a person spent answering sit inside the total, which is deliberate.
// This panel is where that total comes apart into the share the server held and
// the share it was waiting on the client.
func (m Model) interactContent() string {
	all := m.store.Interactions(m.currentSessionID())
	chained := make([]store.InteractionView, 0, len(all))
	for _, in := range all {
		if in.RoundTrips > 1 {
			chained = append(chained, in)
		}
	}
	if len(chained) == 0 {
		body := "no operation in this session took more than one request"
		if len(all) > 0 {
			body += fmt.Sprintf(", so all %s read as they look", countLabel(len(all), len(all), "call"))
		}
		return m.styles.panelTitle.Render("interactions") + "\n\n" + m.styles.dim.Render(body)
	}

	var b strings.Builder
	b.WriteString(m.styles.panelTitle.Render("interactions") + "  " +
		m.styles.faint.Render(countLabel(len(chained), len(all), "operation")) + "\n")
	b.WriteString(m.styles.faint.Render("operations that took more than one request. the total includes the time "+
		"a person spent answering, so the server's own share is separated out") + "\n")

	for _, in := range chained {
		who := in.Method
		if in.ToolName != "" {
			who = in.Method + " " + in.ToolName
		}
		b.WriteString("\n" + m.styles.bright.Render(safeCell(who)) +
			m.styles.faint.Render(fmt.Sprintf("  id %s  %d round trips", safeCell(in.CallID), in.RoundTrips)) + "\n")
		b.WriteString(m.styles.dim.Render(cellL("  total", 10)) + m.styles.neutral.Render(formatLatency(in.Duration)) +
			m.styles.faint.Render("  = ") + m.styles.resp.Render(formatLatency(in.ServerTime)) +
			m.styles.faint.Render(" server + ") + m.styles.warn.Render(formatLatency(in.ClientTurnaround)) +
			m.styles.faint.Render(" client") + "\n")
		for i, hop := range in.Hops {
			line := fmt.Sprintf("  hop %d", i+1)
			b.WriteString(m.styles.dim.Render(cellL(line, 10)) +
				m.styles.faint.Render("id "+safeCell(hop.RequestID)+"  ") +
				m.styles.resp.Render(formatLatency(hop.ServerTime)))
			if hop.ClientTurnaround > 0 {
				b.WriteString(m.styles.faint.Render(" + ") + m.styles.warn.Render(formatLatency(hop.ClientTurnaround)))
			}
			if len(hop.Asked) > 0 {
				b.WriteString(m.styles.faint.Render("  asked " + safeCell(strings.Join(hop.Asked, ", "))))
			}
			if hop.Pending {
				b.WriteString(m.styles.pending.Render("  no answer"))
			}
			b.WriteString("\n")
		}
		if !in.HopsComplete {
			// A live store releases old frames, so the breakdown can be a window while
			// the totals above it stay exact. Saying so keeps the two from reading as
			// a contradiction.
			b.WriteString(m.styles.dim.Render(cellL("", 10)) +
				m.styles.faint.Render(fmt.Sprintf("%d of %d hops still held, the rest were released to stay inside the memory budget",
					len(in.Hops), in.RoundTrips)) + "\n")
		}
	}
	return b.String()
}

// safeCell keeps a value the wire supplied from ending the line it is printed on
// or driving the terminal.
//
// A tool name, a method and a JSON-RPC id are all written by whoever wrote the
// server, and a newline in one closes the row it lands in while an escape
// sequence moves the cursor out of the panel. paths.CheckLabel refuses a control
// character for the same reason, and the inventory and stats tables quote rather
// than drop one so the value stays recoverable.
func safeCell(s string) string {
	// wiretext.OneLine quotes everything strconv.Quote escapes rather than control
	// characters alone, which is what keeps a bidi control or a zero-width
	// formatter from drawing one tool name as another. A wire debugger that shows
	// one thing while the bytes say another has failed at the only job it has.
	return wiretext.OneLine(s)
}

// safeBody is safeCell for text that is allowed to be more than one row. Quoting
// the whole value would collapse a payload into one unreadable line, so newlines
// survive and every other non-printable rune is escaped where it stands. Callers
// pass unstyled wire text, never a string lipgloss has already rendered.
func safeBody(s string) string {
	if !strings.ContainsFunc(s, unsafeInBody) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 16)
	for _, r := range s {
		if !unsafeInBody(r) {
			b.WriteRune(r)
			continue
		}
		q := strconv.QuoteRune(r)
		b.WriteString(q[1 : len(q)-1]) // the escape itself, without the quote marks
	}
	return b.String()
}

func unsafeInBody(r rune) bool { return r != '\n' && !strconv.IsPrint(r) }

// renderSafe keeps the SGR sequences lipgloss emits and drops every other escape
// sequence, along with the control characters that are not the newlines
// separating the frame's own rows. Captured traffic can carry cursor control and
// screen erase, which corrupt the display, and OSC 52, which writes the user's
// system clipboard. None of it may reach the terminal as bytes.
//
// It also drops the bidi controls, which reorder the glyphs that follow them and
// so let a server name a tool to render as a different tool. Dropping is the only
// option available this late, because the frame has already been padded and
// truncated to its columns, and escaping a rune into six visible characters here
// would shift every cell after it. Removing them costs no width, since they draw
// nothing. Nothing is hidden by this: safeCell quotes them in table cells and
// safeBody escapes them in the inspector, both of which run before the layout.
func renderSafe(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		switch c := s[i]; {
		case c == escByte:
			n, keep := scanEscape(s[i:])
			if keep {
				b.WriteString(s[i : i+n])
			}
			i += n
		case c == '\n':
			b.WriteByte(c)
			i++
		case c < 0x20 || c == 0x7f:
			i++ // C0 and DEL
		case c < utf8.RuneSelf:
			b.WriteByte(c)
			i++
		default:
			r, n := utf8.DecodeRuneInString(s[i:])
			if !unicode.IsControl(r) && !unicode.Is(unicode.Bidi_Control, r) {
				b.WriteString(s[i : i+n])
			}
			i += n
		}
	}
	return b.String()
}

const escByte = 0x1b

// scanEscape measures the escape sequence at the front of s, which starts with
// ESC, and reports whether it may be kept. Only SGR survives, because colour and
// attributes are the whole of what the styling layer emits. A malformed sequence
// is consumed up to the byte that broke it and the scan resumes there, so one
// bad byte from the wire cannot swallow the rest of the frame.
func scanEscape(s string) (n int, keep bool) {
	if len(s) < 2 {
		return len(s), false
	}
	switch s[1] {
	case '[': // CSI, parameter bytes then intermediate bytes then one final byte
		i := 2
		for i < len(s) && s[i] >= 0x30 && s[i] <= 0x3f {
			i++
		}
		for i < len(s) && s[i] >= 0x20 && s[i] <= 0x2f {
			i++
		}
		if i >= len(s) || s[i] < 0x40 || s[i] > 0x7e {
			return i, false // unterminated or malformed, resume at the offending byte
		}
		return i + 1, s[i] == 'm'
	case ']', 'P', 'X', '^', '_': // OSC, DCS, SOS, PM and APC run until BEL or ST
		for i := 2; i < len(s); i++ {
			if s[i] == 0x07 {
				return i + 1, false
			}
			if s[i] == escByte && i+1 < len(s) && s[i+1] == '\\' {
				return i + 2, false
			}
		}
		return len(s), false // unterminated, and a terminal would swallow the rest too
	default:
		return 2, false // a two-byte escape
	}
}
