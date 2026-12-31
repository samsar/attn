package tui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// The palette box: the words typed after a :; then the ranked rows, or while
// browsing every kind under its heading, each row showing what it is, and at
// the right the key that does the same, "in use", or why it doesn't apply; then
// a note, how many more match, say, or that Archived couldn't be searched. The
// agent the actions act on is named in its top edge. Its size depends only on
// the screen, so the words stay put as you type.

const (
	// maxPaletteRows is the list's height on a tall enough screen; more scroll.
	maxPaletteRows = 20
	// minPaletteRows is the list's height on the shortest screen: a row and the
	// above and below counts.
	minPaletteRows = 3
	// paletteAside is what two thirds of the screen leave besides the list; the
	// box's edges are in the rest.
	paletteAside = 6
)

// paletteRoom is the list's line count, independent of what it lists: with the
// words and the note, about two thirds of the screen height.
func (m Model) paletteRoom() int {
	_, room := m.popFit(m.palettePop(), max(min(m.h*2/3-paletteAside, maxPaletteRows), minPaletteRows))
	return room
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

// paletteBox is the palette, as tall as the screen makes it whatever it lists
// (paletteRoom), the note's row kept even when blank, so it neither shrinks nor
// moves as you type (compose).
func (m Model) paletteBox() string {
	k := m.kit(popMid, 0)
	out := m.palettePop()
	words := m.command.query.line(max(k.w-4, 1), m.pal.fieldStyle(m.pal.strong))
	if m.command.query.empty() {
		words = m.command.query.line(1, m.pal.fieldStyle(m.pal.strong)) + k.subtle(ansi.Truncate(" views, actions, agents, themes, settings", max(k.w-5, 0), "…"))
	}
	out.query = k.well(" " + k.accent(":") + " " + words)
	out.body = m.paletteRows(k)
	if a, on := m.paletteActsOn(); on {
		out.meta = "on “" + ansi.Truncate(a.Title, 40, "…") + "”"
	}
	if note := m.paletteNote(); note != "" {
		out.note = []string{k.subtle(ansi.Truncate(note, k.w, "…"))}
	}
	out.primary = popKey{cap: "enter", label: "run", off: len(rowLines(m.command.lines)) == 0}
	return m.popup(out)
}

// palettePop is the palette without what it lists, which its room is told by.
func (Model) palettePop() pop {
	return pop{width: popMid, title: "Commands", query: ":", noteRows: 1, keys: []string{"↑↓", "move"}, leave: "close"}
}

// paletteRows is exactly the list's room in lines: the rows that fit around
// the selected one, with one line each counting those above and below, or
// "nothing matches"; then blank lines.
func (m Model) paletteRows(k kit) []string {
	lines, room := m.command.lines, m.paletteRoom()
	out := make([]string, 0, room)
	if len(lines) == 0 {
		// Only words can match nothing; while browsing every section is listed.
		out = append(out, "  "+k.subtle(ansi.Truncate("Nothing matches “"+strings.TrimSpace(m.command.query.value())+"”.", k.w-2, "…")))
	}
	start, end := m.paletteWindow()
	if above := len(rowLines(lines[:start])); above > 0 {
		out = append(out, "  "+k.faint(fmt.Sprintf("▲ %d more", above)))
	}
	for i := start; i < end; i++ {
		switch l := lines[i]; {
		case l.heading != "":
			out = append(out, k.strong(l.heading))
		case l.hint != "":
			out = append(out, "  "+k.faint(ansi.Truncate(l.hint, k.w-2, "…")))
		default:
			out = append(out, m.paletteRow(k, l.item, i == m.command.row))
		}
	}
	if end < len(lines) {
		out = append(out, "  "+k.faint(fmt.Sprintf("▼ %d more", len(rowLines(lines[end:])))))
	}
	return padded(out, room)
}

// paletteRow is it: its label (an agent's glyph in its state color before its
// title) and detail; at the right, the key that does the same, its note, why it
// doesn't apply (dimming the row), or, under no heading, its kind.
func (m Model) paletteRow(k kit, it paletteItem, selected bool) string {
	r := popRow{label: it.label, detail: it.detail, dim: it.why != ""}
	if it.why == "" && (it.kind == kindAgent || it.kind == kindArchived) {
		r.mark = m.statusStyle(it.agent.Display.Token).Render(it.agent.Display.Glyph)
	}
	switch c := m.keyHere(it.key); {
	case it.why != "":
		r.right = k.subtle(ansi.Truncate(it.why, k.w/2, "…"))
	case c != "":
		r.right = m.pal.keyHint(c, "")
	case it.kind == kindArchived:
		r.right = k.subtle("archived · " + it.note)
	case it.note != "":
		r.right = k.subtle(it.note)
	case !m.command.query.empty() && it.kind != kindAction:
		r.right = k.subtle(it.kind.word())
	}
	return k.row(r, selected)
}

// paletteNote is the line under the rows: what the selected row does besides; why
// Archived couldn't be searched; how many more match than shown; that the daemon saves no
// settings (or not the status line) while such a row is selected (the
// browse list always has them); or that the selection has moved off the agent
// the actions act on, which the box's edge names.
func (m Model) paletteNote() string {
	it, ok := m.command.selected()
	switch c := m.command; {
	case ok && it.warns != "" && it.why == "":
		return it.warns
	case c.searchErr != "":
		return "can't search Archived: " + c.searchErr
	case c.more > 0:
		return fmt.Sprintf("%d match; the first %d are shown, and more words narrow them", len(c.lines)+c.more, len(c.lines))
	case m.savesNoSettings() && m.settingSelected():
		return olderDaemon
	case m.savesNoStatusLine() && m.selectedKind(kindStatusLine):
		return olderForStatusLine
	}
	if _, on := m.paletteActsOn(); on {
		if a, _, gone := m.paletteAgent(); gone {
			return "“" + a.Title + "” " + strings.TrimPrefix(m.leftWhy(), "it ")
		}
	}
	// What was said in the agent selected, whole, as its row may cut it.
	if it, ok := m.command.selected(); ok && it.said != "" {
		return "said: " + it.said
	}
	return ""
}

// paletteActsOn is the agent the actions listed act on, on: there is one, and
// actions are listed.
func (m Model) paletteActsOn() (a model.Agent, on bool) {
	a, ok, _ := m.paletteAgent()
	return a, ok && slices.ContainsFunc(m.command.lines, func(l paletteLine) bool { return l.isRow() && l.item.kind == kindAction })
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
// tab, a top-level view (an item of the library is the library's), a
// conversation opened from Search, Archived, or the board.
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
	case m.library.open:
		return model.KeyViewLibrary
	case m.archived.open:
		return model.KeyViewArchived
	}
	return model.KeyViewBoard
}
