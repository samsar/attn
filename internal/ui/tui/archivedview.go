package tui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// The Archived table: when each agent left, its glyph and title, its folder,
// and how it left (and whether its session is still open); then the card's
// goal and done-when, each only while some row has one. Columns are labeled
// and as wide as their content, so folder and how-it-left stay by the title
// at any width. Goal and done-when come last in the leftover room, so rows
// without them leave no gap.

const (
	archivedHeaderRows = 1
	// leftWidth fits the widest "how long ago": 120d ago.
	leftWidth = 8
	// maxTitleWidth caps the title column so one long title doesn't push every
	// folder away; the full title is in the agent view.
	maxTitleWidth = 48
	// maxFolderWidth caps the folder column; the full folder is in the agent
	// view, and search reads it whole.
	maxFolderWidth = 18
	// minHowWidth is the shortest how-it-left is cut to: the longest way to
	// leave still reads.
	minHowWidth = 21
	// maxCardTextWidth caps the goal and done-when columns; the full text is in
	// the agent view, and search reads it whole.
	maxCardTextWidth = 40
	// minCardTextWidth is the narrowest a goal or done-when is cut before its
	// column is hidden: fewer cells don't read.
	minCardTextWidth = 12
	archivedGap      = 2
)

// Labels of the content-sized columns; no column is narrower than its
// label. The goal and done-when labels are also used in the agent view.
const (
	titleLabel  = "AGENT"
	folderLabel = "FOLDER"
	howLabel    = "HOW IT LEFT"
	goalLabel   = "GOAL"
	doneLabel   = "DONE WHEN"
)

// archivedBody is the Archived table, w×h.
func (m Model) archivedBody(w, h int) string {
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	center := func(s string) string { return "\n" + lipgloss.PlaceHorizontal(w, lipgloss.Center, faint.Render(s)) }
	switch {
	case !m.archived.have && m.archived.err != "":
		return center("can't show the archived agents: " + m.archived.err)
	case !m.archived.have:
		return center("loading the archived agents…")
	case len(m.archived.list.Agents) == 0 && m.archived.search.on():
		return center("nothing archived matches “" + m.archived.search.words() + "”")
	case len(m.archived.list.Agents) == 0:
		return center(m.nothingArchived())
	}
	rows := m.archived.list.Agents
	cols := m.archived.cols.fitTo(w)
	labels := archivedCells{left: "LEFT", title: titleLabel, folder: folderLabel, how: howLabel, goal: goalLabel, done: doneLabel}
	out := []string{faint.Render(cols.line(labels))}
	start, end := rowStack.window(len(rows), h-archivedHeaderRows, m.archived.row, m.archived.start)
	if start > 0 {
		out = append(out, center(fmt.Sprintf("▲ %d more", start))[1:])
	}
	for i := start; i < end; i++ {
		out = append(out, m.archivedRow(rows[i], cols, w, i == m.archived.row))
	}
	if end < len(rows) {
		out = append(out, center(fmt.Sprintf("▼ %d more", len(rows)-end))[1:])
	}
	return strings.Join(out, "\n")
}

// nothingArchived says the view is empty and how agents get here: D marks
// one done, X drops it.
func (m Model) nothingArchived() string {
	var how []string
	for _, h := range []string{m.keys.says(model.ActionDone, "marks an agent done"), m.keys.says(model.ActionDrop, "drops it")} {
		if h != "" {
			how = append(how, h)
		}
	}
	if len(how) == 0 {
		return "nothing archived"
	}
	return "nothing archived: " + strings.Join(how, ", ")
}

// archivedColumns are the content-sized column widths: title (past its
// glyph), folder, how-it-left, goal and done-when. Goal and done-when are 0,
// and hidden, while no row has one.
type archivedColumns struct {
	title, folder, how, goal, done int
}

// archivedColumnsOf sizes the columns to all rows, not only those in view:
// each as wide as its widest cell, at least its label, within its cap.
func archivedColumnsOf(rows []model.Agent) archivedColumns {
	c := archivedColumns{title: len(titleLabel), folder: len(folderLabel), how: len(howLabel)}
	for _, a := range rows {
		c.title = max(c.title, lipgloss.Width(a.Title))
		c.folder = max(c.folder, lipgloss.Width(a.Folder))
		c.how = max(c.how, lipgloss.Width(howLeft(a)))
		c.goal = max(c.goal, cardTextWidth(a.Goal, goalLabel))
		c.done = max(c.done, cardTextWidth(a.DoneWhen, doneLabel))
	}
	c.title, c.folder = min(c.title, maxTitleWidth), min(c.folder, maxFolderWidth)
	return c
}

// cardTextWidth is the goal or done-when column width for text: 0 for
// none, else its one-line width, between label's width and maxCardTextWidth.
func cardTextWidth(text, label string) int {
	if text = collapseSpaces(text); text == "" {
		return 0
	}
	return min(max(lipgloss.Width(text), len(label)), maxCardTextWidth)
}

// widest is each column at the wider of c and d.
func (c archivedColumns) widest(d archivedColumns) archivedColumns {
	return archivedColumns{
		title: max(c.title, d.title), folder: max(c.folder, d.folder), how: max(c.how, d.how),
		goal: max(c.goal, d.goal), done: max(c.done, d.done),
	}
}

// fitTo fits the columns into w cells, spare room after the last. When they
// don't fit, the title is cut first, down to a third of the width since it's
// what you scan for; then how-it-left, then folder, each as far as it still
// reads; then the title takes what's left. Goal and done-when get only what
// remains, so they go before any other column is cut. The done-when shows
// only beside a whole goal, or when no row has a goal: columns narrower than
// minCardTextWidth are never cut, so a short done-when could otherwise show
// alone and swap places with the goal as the window grows.
func (c archivedColumns) fitTo(w int) archivedColumns {
	goal, done := c.goal, c.done
	c.goal, c.done = 0, 0
	fixed := func() int { return c.width() - c.title }
	want := min(c.title, max(minTitle, w/3))
	if short := want - (w - fixed()); short > 0 {
		c.how = max(c.how-short, min(c.how, minHowWidth))
	}
	if short := want - (w - fixed()); short > 0 {
		c.folder = max(c.folder-short, min(c.folder, minFolder))
	}
	c.title = max(min(c.title, w-fixed()), 1)
	c.goal = fitCardText(goal, w-c.width())
	if c.goal == goal {
		c.done = fitCardText(done, w-c.width())
	}
	return c
}

// fitCardText is the width of a goal or done-when column wanting want cells
// in room cells (its gap included): want, or cut down to minCardTextWidth;
// 0 when even that doesn't fit, or for an empty column.
func fitCardText(want, room int) int {
	got := min(want, room-archivedGap)
	if got <= 0 || got < min(want, minCardTextWidth) {
		return 0
	}
	return got
}

// width is a row's width: bar, time left, glyph and shown columns, with gaps.
func (c archivedColumns) width() int {
	w := 1 + leftWidth + archivedGap + 2 + c.title + archivedGap + c.folder + archivedGap + c.how
	if c.goal > 0 {
		w += archivedGap + c.goal
	}
	if c.done > 0 {
		w += archivedGap + c.done
	}
	return w
}

// archivedCells are one row's styled cells.
type archivedCells struct {
	left, glyph, title, folder, how, goal, done string
}

// line lays out a row's cells after its bar, each fit to its column; goal
// and done-when only while shown.
func (c archivedColumns) line(r archivedCells) string {
	gap := strings.Repeat(" ", archivedGap)
	out := " " + fit(r.left, leftWidth) + gap + fit(r.glyph, 2) + fit(r.title, c.title) + gap + fit(r.folder, c.folder) + gap + fit(r.how, c.how)
	if c.goal > 0 {
		out += gap + fit(r.goal, c.goal)
	}
	if c.done > 0 {
		out += gap + fit(r.done, c.done)
	}
	return out
}

// archivedRow is one agent's row: when selected, bright behind a bar in its
// state's color with a bold title. Unread changes nothing, as on the board.
func (m Model) archivedRow(a model.Agent, c archivedColumns, w int, selected bool) string {
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	title := lipgloss.NewStyle().Foreground(m.pal.text)
	if selected {
		title = lipgloss.NewStyle().Foreground(m.pal.strong).Bold(true)
	}
	line := c.line(archivedCells{
		left:   subtle.Render(leftAgo(a, m.now)),
		glyph:  m.statusStyle(a.Display.Token).Render(a.Display.Glyph),
		title:  title.Render(a.Title),
		folder: subtle.Render(a.Folder),
		how:    subtle.Render(howLeft(a)),
		goal:   subtle.Render(collapseSpaces(a.Goal)),
		done:   subtle.Render(collapseSpaces(a.DoneWhen)),
	})
	if !selected {
		return line
	}
	bar := lipgloss.NewStyle().Foreground(m.pal.token(a.Display.Token)).Render("▌")
	return bar + withBg(strings.TrimPrefix(line, " "), w-1, m.pal.selected)
}

// collapseSpaces puts text on one line: each whitespace run (including the
// daemon's line-break spaces) becomes one space, trimmed. textutil.OneLine,
// which the daemon uses, keeps every space.
func collapseSpaces(text string) string { return strings.Join(strings.Fields(text), " ") }

// leftAgo is how long ago a left the board, like "3d ago".
func leftAgo(a model.Agent, now time.Time) string {
	if a.Left == nil {
		return "–"
	}
	return model.FormatSince(now.Sub(a.Left.At)) + " ago"
}

// howLeft says how a left the board, and that its session is still open
// while its process lives; from a daemon that doesn't say, its state.
func howLeft(a model.Agent) string {
	if words := a.LeftWords(); words != "" {
		return words
	}
	return a.Display.Label
}

// ── The Archived view's bands ───────────────────────────────────────────

// archivedLocation is the Archived location bar: below roomyHeight rows the
// path from the board (barLeft), then a kept search's /words, then how many
// agents it shows of how many. While typing a search, nothing more; the
// status bar gives the match count.
func (m Model) archivedLocation() string {
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	s := m.archived.search
	var kept string
	if s.on() && !s.typing {
		kept = m.kept(s)
	}
	fixed := m.barLeft(kept, "board", "archived")
	left := fixed
	switch {
	case s.typing:
	case s.on():
		left += subtle.Render(" · " + m.archivedCount())
	default:
		left = m.barLeft(subtle.Render(m.archivedCount()), "board", "archived")
	}
	return spread(" "+left, m.locationEnd(s, fixed, m.chiefHint())+" ", m.w)
}

// archivedCount says how many agents show of how many archived, or why the
// view can't be refreshed.
func (m Model) archivedCount() string {
	v := m.archived.list
	switch {
	case m.archived.have && m.archived.err != "":
		return "can't refresh: " + m.archived.err
	case !m.archived.have:
		return "loading…"
	}
	out := fmt.Sprintf("%d off the board · the most recent first", v.Total)
	if v.Search != "" {
		out = fmt.Sprintf("%d of %d off the board match", v.Matching, v.Total)
	}
	if len(v.Agents) < v.Matching {
		out += fmt.Sprintf(" · the %d most recent shown", len(v.Agents))
	}
	return out
}

// archivedKeys are the Archived view's key hints, most important first:
// restore (the view's purpose), Enter, search (or edit and clear a kept
// one), back, open, other actions, then movement.
func (m Model) archivedKeys(a model.Agent, ok bool) []string {
	var pairs []string
	switch {
	case !ok:
	case m.resumesBeside(a):
		pairs = append(pairs, m.keys.pair(model.ActionResume, "back beside the board ↗")...)
	case slices.Contains(a.Actions, model.ActionResume):
		pairs = append(pairs, m.keys.pair(model.ActionResume, "back to the board")...)
	case canPickUp(a):
		pairs = append(pairs, m.keys.pair(model.ActionResume, "how to pick it up")...)
	}
	if ok {
		pairs = append(pairs, m.keys.pair(keys.GoToTab, m.enterHint(a))...)
		pairs = append(pairs, m.tabPair(a)...)
		pairs = append(pairs, m.besideHint(a)...)
	}
	pairs = append(pairs, m.searchHints(m.archived.search)...)
	if !m.archived.search.on() {
		pairs = append(pairs, keys.Esc, "board ←")
	}
	if !ok {
		return pairs
	}
	pairs = append(pairs, m.keys.pair(keys.Details, "details →")...)
	resume := m.keys.cap(model.ActionResume)
	for i, hints := 0, m.actionHints(a); i+1 < len(hints); i += 2 {
		if hints[i] != resume {
			pairs = append(pairs, hints[i], hints[i+1])
		}
	}
	return append(pairs, m.keys.moves(keys.MoveDown, keys.MoveUp)...)
}
