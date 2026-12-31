package tui

import (
	"regexp"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// Taps on a popup, on a narrow screen (docs/ui.md, "The mouse"). A tap is found by what
// the popup shows, squeezed or scrolled as it is, and does what its keys do:
//
//   - on a row or a field it goes there, by the steps the arrows and tab take;
//   - on the row in use of a list it chooses it, as Enter does;
//   - on a box it ticks it, and on one of a field's options it chooses that;
//   - on the last line's first key, or on its esc, it is that key.
//
// What attn can't put back needs its key (popKeyAt), and a tap beside a popup does
// nothing.

// tapsPopup reports whether the popup open takes taps: not the pick-up panel, whose
// commands the terminal selects to copy.
func (m Model) tapsPopup() bool { return m.narrow() && m.overlaid() && m.pickUp == nil }

// popLines are the lines of a popup drawn, unstyled, without its edges.
func popLines(box string) []string {
	lines := strings.Split(ansi.Strip(box), "\n")
	for i, l := range lines {
		lines[i] = ansi.Cut(l, popEdges/2, lipgloss.Width(l)-popEdges/2)
	}
	return lines
}

// inUse reports whether a popup's line has the gutter's ›.
func inUse(line string) bool { return strings.HasPrefix(line, "› ") }

// lineText is a popup's line without its gutter.
func lineText(line string) string { return strings.TrimSpace(ansi.Cut(line, 2, lipgloss.Width(line))) }

// lineName is what a popup's line begins with, the same whether it is in use or not.
func lineName(line string) string {
	const cells = 12
	name, _, _ := strings.Cut(strings.TrimSpace(ansi.Cut(line, 2, cells)), "  ")
	return strings.NewReplacer("[x]", "", "[ ]", "").Replace(name)
}

// tapPopup acts on a tap at the screen's cell (x, y).
func (m Model) tapPopup(x, y int) (tea.Model, tea.Cmd) {
	box := m.popupOpen()
	left, top := m.popupCell(box)
	x, y = x-left-popEdges/2, y-top
	lines := popLines(box)
	last := len(lines) - 2
	switch {
	case x < 0 || x >= lipgloss.Width(box)-popEdges || y < 1 || y > last:
		return m, nil
	case y == last:
		if k := m.popKeyAt(lines[last], x); k != "" {
			return m.onKey(pressOf(k))
		}
		return m, nil
	case m.editor != nil:
		return m.tapEditor(lines[y])
	}
	// What is said under a row is the row's.
	for y > 1 && strings.HasPrefix(lines[y], spaces(4)) && lineText(lines[y]) != "" {
		y--
	}
	if m.form != nil && m.form.param == nil {
		if k, _, _ := strings.Cut(lineText(lines[y]), " "); m.form.busy != "" && (k == keyEndIt || k == keyLeaveRunning) {
			return m.onKey(pressOf(k))
		}
		return m, nil
	}
	if names, chosen := m.optionsOf(lineName(lines[y])); len(names) > 0 {
		return m.tapOption(lines, y, chosen, optionAt(lines[y], names, x)), nil
	}
	onBox := false
	if i := max(strings.Index(lines[y], "[ ]"), strings.Index(lines[y], "[x]")); i >= 0 {
		at := lipgloss.Width(lines[y][:i])
		onBox = inUse(lines[y]) || x >= at-1 && x <= at+3
	}
	switch {
	case onBox:
		next, ok := m.goToRow(lines, y)
		if !ok {
			return m, nil
		}
		return next.onKey(pressOf("space"))
	case inUse(lines[y]) && m.listed(lines, y):
		return m.onKey(pressOf("enter"))
	}
	next, _ := m.goToRow(lines, y)
	return next, nil
}

// popKeyAt is the key at cell x of a popup's last line: its first one or esc, each with
// what it does; "" elsewhere. A machine and a host's key are only given up by a key.
func (m Model) popKeyAt(line string, x int) string {
	if before, _, found := strings.CutLast(line, " "+keys.Esc+" "); found && x >= lipgloss.Width(before) {
		return keys.Esc
	}
	first, _, _ := strings.Cut(strings.TrimLeft(line, " "), "   ")
	k, does, _ := strings.Cut(first, " ")
	if m.destroying != nil || m.keyForm != nil || strings.TrimSpace(does) == "" || x > lipgloss.Width(first)+1 ||
		k != "enter" && lipgloss.Width(k) != 1 {
		return ""
	}
	return k
}

// pressOf is the press of a key as a popup names it.
func pressOf(k string) tea.KeyPressMsg {
	named := map[string]tea.KeyPressMsg{
		"enter": {Code: tea.KeyEnter}, keys.Esc: {Code: tea.KeyEscape}, "tab": {Code: tea.KeyTab},
		"up": {Code: tea.KeyUp}, "down": {Code: tea.KeyDown}, "left": {Code: tea.KeyLeft}, "right": {Code: tea.KeyRight},
		"space": {Code: tea.KeySpace, Text: " "},
	}
	if msg, ok := named[k]; ok {
		return msg
	}
	return tea.KeyPressMsg{Code: []rune(k)[0], Text: k}
}

// listed reports whether line y, in use, is a list's row, which Enter chooses: not a
// field, nor a row of the keys or of setup.
func (m Model) listed(lines []string, y int) bool {
	if m.picker != nil {
		// Its folders are under its text.
		return slices.ContainsFunc(lines[:y], func(l string) bool { return lineName(l) == "folder" })
	}
	return m.command.open || m.form != nil
}

// tapEditor goes to the field of the card that line shows. Only the one in use takes
// more lines than one.
func (m Model) tapEditor(line string) (tea.Model, tea.Cmd) {
	e := *m.editor
	k := m.kit(popMid, cardLabelWidth+1)
	for i := range e.slots {
		if i != e.focus && strings.TrimSpace(ansi.Strip(k.slot(e, i)[0])) == strings.TrimSpace(line) {
			e.focus = i
			m.editor = &e
			break
		}
	}
	return m, nil
}

// goToRow goes to the row at line y by the steps the keys take; ok is false, and the
// popup as it was, where none lead there.
func (m Model) goToRow(lines []string, y int) (_ Model, ok bool) {
	if inUse(lines[y]) {
		return m, true
	}
	at := 0
	for i, l := range lines {
		if inUse(l) {
			at = i
		}
	}
	if at == 0 || lineText(lines[y]) == "" {
		return m, false
	}
	arrow := "down"
	if y < at {
		arrow = "up"
	}
	// By its place; by its words where a short screen shows other rows on the way.
	there := []func(now []string) bool{
		func(now []string) bool {
			return y < len(now) && inUse(now[y]) && lineName(now[y]) == lineName(lines[y])
		},
		func(now []string) bool {
			return slices.ContainsFunc(now, func(l string) bool { return inUse(l) && lineName(l) == lineName(lines[y]) })
		},
	}
	for _, found := range there {
		for _, key := range []string{arrow, "tab"} {
			next := m
			for range lines {
				next = next.stepPopup(key)
				if found(popLines(next.popupOpen())) {
					return next, true
				}
			}
		}
	}
	return m, false
}

// stepPopup is one step in the popup, by an arrow or tab, none of which asks for anything. The palette and the keys,
// whose keys may be yours, step without one.
func (m Model) stepPopup(key string) Model {
	d := map[string]int{"up": -1, "down": 1}[key]
	switch {
	case m.command.open:
		m.stepPalette(d)
		return m
	case m.help.open:
		if m.help.stage == browsing {
			m.stepHelp(d)
		}
		return m
	}
	next, _ := m.onKey(pressOf(key))
	return next.(Model)
}

// wheelPopup steps in the popup as the wheel turns, no further than its ends.
func (m Model) wheelPopup(d int) Model {
	next := m.stepPopup(map[int]string{-1: "up", 1: "down"}[d])
	if (next.popupRow()-m.popupRow())*d <= 0 {
		return m
	}
	return next
}

// popupRow is the row in use of the popup's rows that the arrows step through.
func (m Model) popupRow() int {
	switch {
	case m.setup.panel != nil:
		return m.setup.panel.row
	case m.editor != nil:
		return m.editor.focus
	case m.picker != nil:
		return m.picker.row
	case m.hostForm != nil:
		return slices.Index(m.hostFields(*m.hostForm), m.hostForm.at)
	case m.newItem != nil && m.newItem.onName:
		return 1
	case m.form != nil:
		return m.form.cursor
	}
	return 0
}

// optionsOf are the options of the open popup's field called name, and the chosen one;
// none where it has no such field.
func (m Model) optionsOf(name string) (names []string, chosen int) {
	switch {
	case m.picker != nil && name == "where":
		return m.whereOptions(*m.picker)
	case m.picker != nil && name == "agent":
		return agentOptions(*m.picker)
	case m.hostForm != nil && name == "machine":
		return m.machineOptions(*m.hostForm)
	case m.newItem != nil && name == "kind":
		return model.LibraryKinds, m.newItem.kind
	}
	return nil, 0
}

// optionWords are a choice's label, its options and its marks: two spaces or more are
// between them (kit.choice).
var optionWords = regexp.MustCompile(`\S+(?: \S+)*`)

// optionAt is which of names a tap at cell x of a choice's line is for: the one before
// or after those shown for its ‹ or ›, and -1 for none.
func optionAt(line string, names []string, x int) int {
	first, last, tapped := -1, -1, ""
	for i, at := range optionWords.FindAllStringIndex(line, -1) {
		if i == 0 {
			continue // its label
		}
		word := line[at[0]:at[1]]
		from := lipgloss.Width(line[:at[0]])
		if x >= from-1 && x <= from+lipgloss.Width(word) {
			tapped = word
		}
		if n := slices.Index(names, word); n >= 0 {
			last = n
			if first < 0 {
				first = n
			}
		}
	}
	switch tapped {
	case "‹":
		return first - 1
	case "›":
		return last + 1
	}
	return slices.Index(names, tapped)
}

// tapOption goes to the choice at line y, and in it from the chosen option to the one
// tapped, if one was.
func (m Model) tapOption(lines []string, y, chosen, tapped int) Model {
	next, ok := m.goToRow(lines, y)
	if !ok || tapped < 0 {
		return next
	}
	for ; chosen < tapped; chosen++ {
		next = next.stepPopup("right")
	}
	for ; chosen > tapped; chosen-- {
		next = next.stepPopup("left")
	}
	return next
}
