package tui

import (
	"fmt"
	"slices"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// The palette box: the words on its first line after a :, with the move,
// run and close keys on the right; then the ranked rows, or while browsing
// every kind under its heading, each row showing its kind, what it is, and
// at the right the key that does the same, "in use", or why it doesn't
// apply; then a line naming the agent the actions act on, how many more
// match, or that Archived couldn't be searched. Its size depends only on the
// screen, so the words stay put as you type.

const (
	// maxPaletteWidth is the palette's widest, bar and margins included.
	maxPaletteWidth = 84
	// maxPaletteRows is the list's height on a tall enough screen; more scroll.
	maxPaletteRows = 20
	// minPaletteRows is the list's height on the shortest screen: a row and the
	// above and below counts.
	minPaletteRows = 3
	// paletteChrome is the box's lines besides the list: padding above and
	// below, the words, and the line under the list, the last two each with a
	// blank line between them and the list.
	paletteChrome = 6
	// kindWidth fits the widest kind, "archived".
	kindWidth = 8
)

// paletteRoom is the list's line count, independent of what it lists: the
// box takes about two thirds of the screen height, other lines included.
func (m Model) paletteRoom() int {
	return max(min(m.h*2/3-paletteChrome, maxPaletteRows), minPaletteRows)
}

// palettePage is how far pgup and pgdown move: a page of its room
// (stack.page), so a page never skips a row it hasn't shown, counting the
// heading that comes into view with a section's first row.
func (m Model) palettePage() int { return rowStack.page(m.paletteRoom()) }

// trackPalette scrolls the selected row into view, with its heading when
// it is its section's first.
func (m *Model) trackPalette() {
	lines, row, start := m.command.lines, m.command.row, m.command.start
	if row > 0 && row < len(lines) && lines[row-1].heading != "" {
		start, _ = rowStack.window(len(lines), m.paletteRoom(), row-1, start)
	}
	m.command.start, _ = rowStack.window(len(lines), m.paletteRoom(), row, start)
}

// paletteWindow is the lines [start, end) shown around the selected row.
// When only a heading is above them, it replaces the above count, which
// would say none.
func (m Model) paletteWindow() (start, end int) {
	lines := m.command.lines
	start, end = rowStack.window(len(lines), m.paletteRoom(), m.command.row, m.command.start)
	if start > 0 && len(rowLines(lines[:start])) == 0 {
		start--
	}
	return start, end
}

// paletteBox is the palette on an accent panel, as tall as the screen
// makes it whatever it lists (paletteRoom), the line under the list present
// even when blank, so it neither shrinks nor moves as you type (compose).
func (m Model) paletteBox() string {
	w := min(maxPaletteWidth, m.w-4)
	inner := w - 3
	note := lipgloss.NewStyle().Foreground(m.pal.subtle).Render(ansi.Truncate(m.paletteNote(), inner, "…"))
	lines := append([]string{m.paletteQuery(inner), ""}, m.paletteRows(inner)...)
	return m.panel(append(lines, "", note), w, m.pal.accent)
}

// paletteQuery is the typed words after a :, or before typing what they
// search; at the right, as many palette keys as fit in half of w.
func (m Model) paletteQuery(w int) string {
	var hints string
	for _, form := range [][]string{{"↑ ↓", "move", "⏎", "run", keys.Esc, "close"}, {"⏎", "run", keys.Esc, "close"}, {keys.Esc, "close"}} {
		if hints = m.pal.keyHints(form...); lipgloss.Width(hints) <= w/2 {
			break
		}
	}
	room := max(w-lipgloss.Width(hints)-4, minNotice) // the : and the gaps
	line := lipgloss.NewStyle().Foreground(m.pal.accent).Bold(true).Render(":") + " " + m.command.query.line(room, m.pal.fieldStyle(m.pal.strong))
	if m.command.query.empty() {
		line += lipgloss.NewStyle().Foreground(m.pal.faint).Render(ansi.Truncate(" views, actions, agents, themes, settings", room-1, "…"))
	}
	return spread(line, hints, w)
}

// paletteRows is exactly the list's room in lines: the rows that fit around
// the selected one, with one line each counting those above and below, or
// "nothing matches"; then blank lines.
func (m Model) paletteRows(w int) []string {
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	lines, room := m.command.lines, m.paletteRoom()
	out := make([]string, 0, room)
	if len(lines) == 0 {
		// Only words can match nothing; while browsing every section is listed.
		out = append(out, faint.Render(ansi.Truncate("nothing matches “"+strings.TrimSpace(m.command.query.value())+"”", w, "…")))
	}
	start, end := m.paletteWindow()
	if above := len(rowLines(lines[:start])); above > 0 {
		out = append(out, faint.Render(fmt.Sprintf("▲ %d more", above)))
	}
	for i := start; i < end; i++ {
		switch l := lines[i]; {
		case l.heading != "":
			out = append(out, "  "+m.sectionTitle(l.heading))
		case l.hint != "":
			// Indented under the labels, where the row it stands in for would be.
			out = append(out, strings.Repeat(" ", 2+kindWidth+2)+faint.Render(ansi.Truncate(l.hint, w-kindWidth-4, "…")))
		default:
			out = append(out, m.paletteRow(l.item, w, i == m.command.row))
		}
	}
	if end < len(lines) {
		out = append(out, faint.Render(fmt.Sprintf("▼ %d more", len(rowLines(lines[end:])))))
	}
	for len(out) < room {
		out = append(out, "")
	}
	return out
}

// paletteRow is it, w cells wide: kind, label (an agent's glyph in its state
// color before its title), and detail, faint; at the right, the key that
// does the same, its note, or why it doesn't apply (dimming the row). The
// selected row is marked on the selection surface.
func (m Model) paletteRow(it paletteItem, w int, selected bool) string {
	text := lipgloss.NewStyle().Foreground(m.pal.text)
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	label := text.Render(it.label)
	switch {
	case it.why != "":
		label = faint.Render(it.label)
	case it.kind == kindAgent || it.kind == kindArchived:
		label = m.statusStyle(it.agent.Display.Token).Render(it.agent.Display.Glyph) + " " + label
	}
	left := faint.Render(fit(it.kind.word(), kindWidth)) + "  " + label
	if it.detail != "" {
		left += "  " + faint.Render(it.detail)
	}
	var right string
	switch c := m.keyHere(it.key); {
	case it.why != "":
		right = lipgloss.NewStyle().Foreground(m.pal.subtle).Render(ansi.Truncate(it.why, w/2, "…"))
	case c != "":
		right = m.pal.keyHints(c, "")
	case it.note != "":
		right = faint.Render(it.note)
	}
	line := spread(left, right, w-2)
	if !selected {
		return "  " + line
	}
	mark := lipgloss.NewStyle().Foreground(m.pal.accent).Bold(true).Render("›")
	return withBg(mark+" "+line, w, m.pal.selected)
}

// paletteNote is the line under the rows: why Archived couldn't be
// searched; how many more match than shown; that the daemon saves no
// settings (or not the status line) while such a row is selected (the
// browse list always has them); or the agent the actions act on while one is
// listed, and that the selection has moved off it.
func (m Model) paletteNote() string {
	switch c := m.command; {
	case c.searchErr != "":
		return "can't search Archived: " + c.searchErr
	case c.more > 0:
		return fmt.Sprintf("%d match; the first %d are shown, and more words narrow them", len(c.lines)+c.more, len(c.lines))
	case m.savesNoSettings() && m.settingSelected():
		return olderDaemon
	case m.savesNoStatusLine() && m.selectedKind(kindStatusLine):
		return olderForStatusLine
	}
	a, ok, gone := m.paletteAgent()
	switch {
	case !ok || !slices.ContainsFunc(m.command.lines, func(l paletteLine) bool { return l.isRow() && l.item.kind == kindAction }):
		return ""
	case gone:
		return "actions act on “" + a.Title + "”, which " + strings.TrimPrefix(m.leftWhy(), "it ")
	}
	return "actions act on “" + a.Title + "”"
}

// settingSelected reports whether the selected row is a theme or setting.
func (m Model) settingSelected() bool {
	return m.selectedKind(kindTheme) || m.selectedKind(kindSetting) || m.selectedKind(kindStatusLine)
}

// selectedKind reports whether the selected row is of kind.
func (m Model) selectedKind(kind itemKind) bool {
	it, ok := m.command.selected()
	return ok && it.kind == kind
}

// keyHere is binding name's first key as a key cap, if it acts in the view
// under the palette; "" if it doesn't act there or has no key.
func (m Model) keyHere(name string) string {
	b, ok := m.keys.binding(name)
	if !ok || len(b.Keys) == 0 || !slices.Contains(b.Views, m.keyView()) {
		return ""
	}
	return keys.Cap(b.Keys[0])
}

// keyView is the view the keys act in, ignoring overlays: the open agent's
// tab, a top-level view, a conversation opened from Search, Archived, or the
// board.
func (m Model) keyView() model.KeyView {
	switch {
	case m.open.id != "":
		return m.agentKeyView()
	case m.agentsView.open, m.hostView.open && m.hostView.level == hostAgentsLevel:
		return model.KeyViewAgents
	case m.chiefOpen && m.mem.open:
		return model.KeyViewMemory
	case m.chiefOpen:
		return model.KeyViewChief
	case m.hostView.open:
		return model.KeyViewHosts
	case m.said.reading():
		return model.KeyViewTranscript
	case m.said.open:
		return model.KeyViewSearch
	case m.archived.open:
		return model.KeyViewArchived
	}
	return model.KeyViewBoard
}
