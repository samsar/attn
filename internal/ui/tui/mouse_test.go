package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// cellOf is the screen cell where text first shows in m's frame, its column
// counted in cells.
func cellOf(t *testing.T, m Model, text string) (x, y int) {
	t.Helper()
	for y, line := range strings.Split(stripped(m), "\n") {
		if before, _, ok := strings.Cut(line, text); ok {
			return ansi.StringWidth(before), y
		}
	}
	t.Fatalf("%q isn't on screen:\n%s", text, stripped(m))
	return 0, 0
}

// click left-clicks the cell where text shows, answering every read it
// starts.
func click(t *testing.T, m Model, text string) Model {
	t.Helper()
	x, y := cellOf(t, m, text)
	next, cmd := m.Update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
	return settle(t, next.(Model), cmd)
}

// withMouse is m with the mouse setting mouse, as config.yaml's mouse: gives
// once the daemon serves it.
func withMouse(m Model, mouse model.Mouse) Model {
	m.takeMouse(mouse)
	return m
}

func wheel(t *testing.T, m Model, x, y int, b tea.MouseButton) Model {
	t.Helper()
	next, cmd := m.Update(tea.MouseWheelMsg{X: x, Y: y, Button: b})
	return settle(t, next.(Model), cmd)
}

// With the mouse on, a click on a card selects it and a click on the selected
// card opens it, so a double click opens it. A click on a column's header
// goes to the column; the wheel moves through the column under it.
func TestClickTheBoard(t *testing.T) {
	m, _ := tabsModel(t, 120, 32)
	m = withMouse(m, model.MouseOn)
	m = click(t, m, "ingest pipeline")
	if m.col != 1 || selectedTitle(m) != "ingest pipeline perf" || m.open.id != "" {
		t.Fatalf("a click on a card: column %d, %q, open %q", m.col, selectedTitle(m), m.open.id)
	}
	if m = click(t, m, "ingest pipeline"); m.open.id != m.board.Columns[1].Rows[0].ID || m.open.tab != tabOverview {
		t.Fatalf("a second click: open %q on tab %d", m.open.id, m.open.tab)
	}
	m = pressAll(t, m, "esc")
	if m = click(t, m, "WAITING"); m.col != 2 {
		t.Errorf("a click on Waiting's header: column %d", m.col)
	}
	x, y := cellOf(t, m, "NEEDS YOU")
	if m = wheel(t, m, x, y+5, tea.MouseWheelDown); m.col != 0 || m.rows[0] != 2 {
		t.Errorf("the wheel over Needs you: column %d, row %d", m.col, m.rows[0])
	}
	if m = wheel(t, m, x, y+5, tea.MouseWheelUp); m.rows[0] != 1 {
		t.Errorf("the wheel up: row %d", m.rows[0])
	}
	// A click outside the body, or with another button, does nothing.
	next, _ := m.Update(tea.MouseClickMsg{X: 5, Y: 0, Button: tea.MouseLeft})
	if n := next.(Model); n.col != m.col || n.rows[0] != m.rows[0] || n.open.id != "" {
		t.Error("a click on the top acted")
	}
	x, y = cellOf(t, m, "ingest pipeline")
	if next, _ := m.Update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseRight}); next.(Model).col != m.col {
		t.Error("a right click selected")
	}
}

// In the agent view, a click on a tab shows it; on a conversation it selects
// it, and on the selected one opens it; on a transcript record it selects it,
// and on the selected one shows its whole output; the wheel scrolls a
// transcript and stops following.
func TestClickTheTabs(t *testing.T) {
	m, _ := tabsModel(t, 120, 40, "d")
	m = withMouse(m, model.MouseOn)
	if m = click(t, m, "Conversations"); m.open.tab != tabConversations {
		t.Fatalf("a click on Conversations: tab %d", m.open.tab)
	}
	m = click(t, m, "yesterday 10:00")
	if m.open.conversations.row != 1 || m.open.drilled() {
		t.Fatalf("a click on the second conversation: row %d, drilled %v", m.open.conversations.row, m.open.drilled())
	}
	if m = click(t, m, "yesterday 10:00"); !m.open.drilled() || m.open.drill.session != sessionB {
		t.Fatalf("a second click: drilled %v into %q", m.open.drilled(), m.open.drill.session)
	}
	m = pressAll(t, m, "esc")
	if m = click(t, m, "Transcript"); m.open.tab != tabTranscript || !m.open.transcript.following {
		t.Fatalf("a click on Transcript: tab %d", m.open.tab)
	}
	m = click(t, m, "Read(internal/widget/parser.go)")
	if r, _ := m.open.transcript.selected(); r.ID != "600.0" || m.open.transcript.following {
		t.Fatalf("a click on Read: %s selected, following %v", r.ID, m.open.transcript.following)
	}
	if m = click(t, m, "Read(internal/widget/parser.go)"); !m.open.transcript.expanded["600.0"] {
		t.Error("a second click on Read didn't show it whole")
	}
	m = pressAll(t, m, "F")
	_, y := cellOf(t, m, "● following")
	if m = wheel(t, m, 10, y+10, tea.MouseWheelUp); m.open.transcript.following {
		t.Error("the wheel up still follows")
	}
	if m = click(t, m, "Events"); m.open.tab != tabEvents {
		t.Errorf("a click on Events: tab %d", m.open.tab)
	}
	if m = click(t, m, "you edited its card"); m.open.events.row != 3 {
		t.Errorf("a click on an event: row %d", m.open.events.row)
	}
}

// Under the keys (?), a click does nothing and the wheel scrolls them; in
// Archived, a click selects a row, and on the selected one opens its agent.
func TestClickUnderTheKeysAndInArchived(t *testing.T) {
	m, _ := tabsModel(t, 120, 32, "?")
	m = withMouse(m, model.MouseOn)
	row := m.help.row
	if m = click(t, m, "column right"); !m.help.open || m.help.row != row {
		t.Errorf("a click under the keys: open %v, row %d", m.help.open, m.help.row)
	}
	if m = wheel(t, m, 60, 10, tea.MouseWheelDown); m.help.row != row+1 {
		t.Errorf("the wheel in the keys: row %d", m.help.row)
	}

	a, _ := archivedModel(t, 120, 32)
	a = withMouse(a, model.MouseOn)
	second := a.archived.list.Agents[1]
	a = click(t, a, second.Title)
	if a.archived.table.row != 1 || a.open.id != "" {
		t.Fatalf("a click on a row: row %d, open %q", a.archived.table.row, a.open.id)
	}
	if a = click(t, a, second.Title); a.open.id != second.ID {
		t.Errorf("a second click: open %q", a.open.id)
	}
}

// A click above a tab's content, on the blank row under the tabs' line or on
// a conversation's line, selects nothing and leaves following alone: a record
// drawn above the screen isn't there to click.
func TestClickAboveTheContent(t *testing.T) {
	m, api := tabsModel(t, 120, 32, "t")
	m = withMouse(m, model.MouseOn)
	api.mu.Lock()
	api.transcripts[transcriptKey(m.open.id, sessionB)] = transcriptRecords()
	api.mu.Unlock()
	clickAt := func(m Model, x, y int) Model {
		t.Helper()
		next, cmd := m.Update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
		return settle(t, next.(Model), cmd)
	}
	unmoved := func(name string, before, after transcriptView) {
		t.Helper()
		if !after.following || after.sel != before.sel || after.off != before.off {
			t.Errorf("a click on %s: following %v, record %d at row %d, was %d at row %d", name, after.following, after.sel, after.off, before.sel, before.off)
		}
	}

	x, y := cellOf(t, m, "● following")
	before := m.open.transcript
	m = clickAt(m, x, y+1)
	unmoved("the row under the tabs' line", before, m.open.transcript)

	m = pressAll(t, m, "3", "j", "enter")
	if !m.open.drilled() || len(m.open.drill.records) != len(transcriptRecords()) {
		t.Fatalf("drilled %v, %d records", m.open.drilled(), len(m.open.drill.records))
	}
	x, y = cellOf(t, m, "conversation 2 of 3")
	before = m.open.drill
	for _, row := range []int{y, y + 1} {
		m = clickAt(m, x, row)
		unmoved("the conversation's line", before, m.open.drill)
	}
}
