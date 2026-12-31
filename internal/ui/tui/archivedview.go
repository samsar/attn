package tui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// The Archived table, in a box titled archived with its count, as Agents'
// table is: each agent's title, how it left (its glyph in its state's
// color, and whether its session is still open), its folder, then the
// card's goal and done-when, each only while some row has one, and how long
// ago it left. While a search finds some row only by what was said in its
// conversations, the line found, its words marked, takes the place of the goal
// and done-when. The columns are sized by every agent the view holds without
// a search, so they stay put as you type one. How it left stays whole while
// any other column can go: on a narrow screen the done-when goes first,
// then the goal, how long ago and the folder; the title is cut to fit.

const (
	// maxTitleWidth caps the title column so one long title doesn't push every
	// folder away; the full title is in the agent view.
	maxTitleWidth = 48
	// maxFolderWidth caps the folder column; the full folder is in the agent
	// view, and search reads it whole.
	maxFolderWidth = 18
	// maxCardTextWidth caps the goal and done-when columns; the full text is in
	// the agent view, and search reads it whole.
	maxCardTextWidth = 40
	// minArchivedTitle is the narrowest a title is cut to, but for beside the
	// command that ends a process, minTitleByCommand.
	minArchivedTitle  = 20
	minTitleByCommand = 8
	// minArchivedSaid is the narrowest a line said is cut to: what the other
	// columns at their widest leave of 120, enough for the words found.
	minArchivedSaid = 14
)

// Labels of Archived's columns; no column is narrower than its label.
const (
	titleLabel  = "TITLE"
	howLabel    = "HOW IT LEFT"
	folderLabel = "FOLDER"
	saidLabel   = "SAID"
	goalLabel   = "GOAL"
	doneLabel   = "DONE WHEN"
	leftLabel   = "LEFT"
)

// archivedBody is the Archived view, w×h: its table in a box, or, before
// the first fetch, that it loads or why it can't.
func (m Model) archivedBody(w, h int) string {
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	center := func(s string) string { return "\n" + lipgloss.PlaceHorizontal(w, lipgloss.Center, faint.Render(s)) }
	switch {
	case !m.archived.have && m.archived.err != "":
		return center("can't show the archived agents: " + m.archived.err)
	case !m.archived.have:
		return center("loading the archived agents…")
	}
	return m.archivedTable().draw(m.archived.table, w, h)
}

// archivedTable is the agents the last fetch for the search shown holds,
// as a table: TITLE, HOW IT LEFT, FOLDER, GOAL and DONE WHEN (each while
// some agent the view holds has one), or SAID in their place while the search
// found some agent by that alone, and LEFT, in every view; its count
// the daemon's (how many off the board, or match its search); under the
// rows, the most recent shown where the daemon serves fewer than match, what
// the search couldn't read, and why a refresh failed.
func (m Model) archivedTable() table[model.Agent] {
	v := m.archived.list
	st := m.pal.styles()
	text := st.text
	subtle := st.subtle
	var (
		held     []model.Agent
		measured []model.Agent
	)
	if m.archived.search.on() && len(m.archived.all) > 0 {
		held = slices.Concat(m.archived.all, v.Agents)
		measured = m.archived.all
	} else {
		held = v.Agents
	}
	w, _ := m.bodySize()
	w -= 5 // the box's edges, the selection's bar and a cell each side
	// beside is the cells the title and how it left have where nothing else shows.
	beside := w - tableGap
	how := func(a model.Agent) string { return howLeftIn(a, beside-minArchivedTitle, beside-minTitleByCommand) }
	if m.narrow() {
		how = wholeCommand(howLeft) // it has lines of its own
	}
	most := m.titleMost()
	unexitedW, allHowW := len(howLabel), len(howLabel)
	for _, a := range held {
		hw := lipgloss.Width(a.Display.Glyph) + 1 + lipgloss.Width(how(a))
		if hw > allHowW {
			allHowW = hw
		}
		if a.Left != nil && a.Left.NotExited != nil && hw > unexitedW {
			unexitedW = hw
		}
	}
	title := min(minArchivedTitle, max(minTitleByCommand, beside-unexitedW))
	cols := []column[model.Agent]{
		{header: titleLabel, width: flexFrom(title), zen: true, name: true, slim: slimText, cell: func(a model.Agent) string {
			a.Title = ansi.Truncate(a.Title, most, "…")
			return m.titleText(a, text, most+2)
		}, within: func(a model.Agent, w int) string { return m.titleText(a, text, w) }},
		{header: howLabel, width: flexFrom(allHowW), zen: true, slim: slimLead, brief: m.stateGlyph, most: 4, cell: func(a model.Agent) string {
			return m.stateGlyph(a) + " " + subtle.Render(how(a))
		}, within: func(a model.Agent, w int) string {
			if !m.narrow() {
				return m.stateGlyph(a) + " " + subtle.Render(how(a))
			}
			in := wholeCommand(func(a model.Agent) string { return howLeftIn(a, w, w) })
			return m.stateGlyph(a) + " " + subtle.Render(in(a))
		}},
		{header: folderLabel, width: fitUpTo(maxFolderWidth), zen: true, drop: 4, cell: func(a model.Agent) string { return subtle.Render(a.Folder) }},
	}
	card := func(header string, drop int, of func(model.Agent) string) {
		if slices.ContainsFunc(held, func(a model.Agent) bool { return strings.TrimSpace(of(a)) != "" }) {
			cols = append(cols, column[model.Agent]{header: header, width: fitUpTo(maxCardTextWidth), zen: true, drop: drop, most: 2, cell: func(a model.Agent) string {
				return subtle.Render(collapseSpaces(of(a)))
			}})
		}
	}
	if len(v.Said) > 0 {
		cols = append(cols, column[model.Agent]{header: saidLabel, width: flexFrom(minArchivedSaid), zen: true, drop: 2, most: 2,
			cell:   func(a model.Agent) string { return m.saidText(v.Said[a.ID]) },
			within: func(a model.Agent, w int) string { return m.saidText(saidWithin(v.Said[a.ID], w)) },
		})
	} else {
		card(goalLabel, 2, func(a model.Agent) string { return a.Goal })
		card(doneLabel, 1, func(a model.Agent) string { return a.DoneWhen })
	}
	cols = append(cols, column[model.Agent]{header: leftLabel, width: fitUpTo(0), right: true, zen: true, drop: 3, slim: slimEnd, cell: func(a model.Agent) string {
		return subtle.Render(leftAgo(a, m.now))
	}})
	t := table[model.Agent]{
		title: viewArchived, cols: cols, rows: v.Agents, measured: measured, slim: m.narrow(), zen: m.zen(), pal: m.pal,
		key:     func(a model.Agent) string { return a.ID },
		counted: fmt.Sprintf("(%d)", v.Total),
		empty:   m.nothingArchived(),
	}
	if m.archived.search.on() {
		t.counted = fmt.Sprintf("(%d of %d)", v.Matching, v.Total)
		t.empty = "nothing archived matches “" + m.archived.search.words() + "”"
	}
	faint := st.faint
	if len(v.Agents) < v.Matching {
		t.foot = append(t.foot, wrapped(faint, fmt.Sprintf("the %d most recent shown: / searches them all", len(v.Agents)), w)...)
	}
	if v.Note != "" {
		t.foot = append(t.foot, wrapped(faint, v.Note, w)...)
	}
	if m.archived.err != "" {
		t.foot = append(t.foot, wrapped(st.stuck, "attn couldn't refresh the archived agents: "+m.archived.err+"; they show as last read", w)...)
	}
	return t
}

// titleMost is the widest a title gets in a table of anything but the board's agents:
// maxTitleWidth, or on a narrow screen, where it has lines of its own, whole.
func (m Model) titleMost() int {
	if m.narrow() {
		return slimHeadLines * narrowWidth
	}
	return maxTitleWidth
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

// howLeftIn is howLeft in w cells, its glyph's included. One whose process attn
// ended and that hasn't exited says that alone where both don't fit, in most
// cells, and leaves out the command that ends it where even that would be cut:
// part of a pid is another process's.
func howLeftIn(a model.Agent, w, most int) string {
	words, glyph := howLeft(a), lipgloss.Width(a.Display.Glyph)+1
	if a.Left == nil || a.Left.NotExited == nil || glyph+lipgloss.Width(words) <= w {
		return words
	}
	n := *a.Left.NotExited
	if alone := a.NotExitedLeft(n); glyph+lipgloss.Width(alone) <= most {
		return alone
	}
	n.PID = 0
	return a.NotExitedLeft(n)
}

// wholeCommand is how, the command in it that ends a process never broken over two
// lines.
func wholeCommand(how func(model.Agent) string) func(model.Agent) string {
	return func(a model.Agent) string {
		words := how(a)
		if a.Left != nil && a.Left.NotExited != nil && a.Left.NotExited.PID != 0 {
			command := model.EndIt(a.Left.NotExited.PID)
			words = strings.ReplaceAll(words, command, unbroken.Replace(command))
		}
		return words
	}
}

// ── The Archived view's bands ───────────────────────────────────────────

// archivedLocation is the Archived location bar, over its box: under
// roomyHeight rows the path from the board (barLeft), then a kept search's
// /words; on the right, how old the board is, when that matters. The box's
// top edge has the count, and the status bar names ? here.
func (m Model) archivedLocation() string {
	var kept string
	if s := m.archived.search; s.on() && !s.typing {
		kept = m.kept(s)
	}
	fixed := m.barLeft(kept, "board", "archived")
	return spread(" "+fixed, m.noticeAfter(fixed)+" ", m.w)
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
