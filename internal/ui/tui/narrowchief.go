package tui

import (
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// The pages one level into the chief's view, on a narrow screen (docs/ui.md, Narrow
// windows): a task's and the desk's are one column, as an agent's Overview is there
// (narrowagent.go). The view itself is the cards at any width (cards.go).

// inFull is what state says, over as many lines w wide as a narrow page's title may
// take.
func (m Model) inFull(state func(w int) string, w int) []string {
	return cutLines(strings.Split(ansi.Wrap(state(w*narrowTitleLines), w, ""), "\n"), w, narrowTitleLines, m.pal.styles().subtle.Render("…"))
}

// narrowTask is t's page in one column, w wide, all of which scrolls: its title where the
// first line cuts it, its state, what came of it or it needs from you, what you asked,
// then the rest and where it runs.
func (m Model) narrowTask(t model.Task, r model.TaskRequest, w int) []string {
	st := m.pal.styles()
	var lines []string
	if m.titleCut(t.Title) {
		lines = cutLines(wrapped(st.strongBold, t.Title, w), w, narrowTitleLines, "…")
	}
	lines = append(lines, m.inFull(func(w int) string { return m.taskState(t, w) }, w)...)
	room := m.partWidth(w)
	asked := part{label: "you asked", color: m.pal.cyan, at: r.At}
	if r.Text == "" {
		asked.lines = wrapped(st.subtle, unreadRequest, room)
	} else {
		asked.lines = wrapped(st.strong, "“"+r.Text+"”", room)
		if m.zen() {
			asked.lines = cutLines(asked.lines, room, m.partMost(), st.strong.Render("…”"))
		}
	}
	parts, news := m.taskParts(t, room)
	return slices.Concat(lines, m.stackParts(slices.Insert(parts, news, asked), w), []string{""}, m.taskBox(t, w))
}
