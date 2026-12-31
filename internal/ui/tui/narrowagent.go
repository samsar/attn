package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// An agent's page on a narrow screen (docs/ui.md, Narrow windows): the narrow board's
// one line at the top, with the agent's title, and one at the foot; its tabs by name on
// a strip as the board's columns are, the arrows going between them; and an Overview in
// one column, each part's name over its text, that scrolls as a whole with the runtime
// at its end. A conversation or piece of work opened from a tab has its line in place
// of the strip.

const (
	// narrowPartLines is how many lines a part of a narrow Overview shows but for the
	// answer, which has narrowAnswer.
	narrowPartLines, narrowAnswer = 6, 24
	// narrowTitleLines is how many lines the title takes at the top of the Overview
	// where the first line cuts it.
	narrowTitleLines = 3
	// narrowNews is the cells of the first line the chief's news has in its shortest
	// form, and the gap before it.
	narrowNews = 9
	// narrowBack is the cells of the last line kept for esc and what it does.
	narrowBack = 16
)

// narrowAgent reports whether the shown screen is an agent's page on a narrow one. The
// desk's page draws its parts of a view of its own (onDesk), as on a wide one.
func (m Model) narrowAgent() bool { return m.narrow() && m.open.id != "" && !m.open.desk }

// saidShown reports whether the screen shows a conversation no agent had, opened from
// Search.
func (m Model) saidShown() bool { return m.open.id == "" && m.said.open && m.said.reading() }

// agentTop is the rows over a tab's content: the tabs' line and a blank one; on a
// narrow screen the strip, with a rule under it where the screen is roomy. The line
// over a conversation opened from Search has as many.
func (m Model) agentTop() int {
	if m.narrow() && !m.roomy() {
		return 1
	}
	return tabRows
}

// tabNames are the tabs' names in w cells of a narrow screen: whole where they fit.
func tabNames(w int) []string {
	names := make([]string, len(tabs))
	for i, t := range tabs {
		names[i] = t.name
	}
	if lipgloss.Width(strings.Join(names, "  ")) > w {
		names[tabConversations], names[tabBackground] = "Chats", "Work"
	}
	return names
}

// narrowTabs are the strip's tabs, spread over w cells.
func narrowTabs(w int) []stripTab { return spreadTabs(tabNames(w), 1, w) }

// tabStrip is the lines over a narrow page's tab: the tabs, the shown one lit and
// underlined; or what the conversation or piece of work open is.
func (m Model) tabStrip(w int) []string {
	if m.open.drilled() {
		if m.open.drill.item != "" {
			return m.inPlaceOfTabs(m.workLine(), w)
		}
		return m.inPlaceOfTabs(m.conversationLine(), w)
	}
	return m.drawStrip(narrowTabs(w), int(m.open.tab), m.pal.accent, w)[:m.agentTop()]
}

// inPlaceOfTabs is line, which says what is read under it, in the rows the tabs have.
func (m Model) inPlaceOfTabs(line string, w int) []string {
	rows := m.agentTop()
	if rows == 1 {
		return []string{ansi.Truncate(line, w, m.pal.styles().subtle.Render("…"))}
	}
	return padded(cutLines(strings.Split(ansi.Wrap(line, w, ""), "\n"), w, rows, m.pal.styles().subtle.Render("…")), rows)
}

// arrowTab shows the tab beside the shown one of a narrow page, as the strip has them,
// and stays at either end; ok is false for any key but the two arrows, and where one
// has nothing to do.
func (m Model) arrowTab(k string) (_ Model, _ tea.Cmd, ok bool) {
	d := map[string]int{"left": -1, "right": 1}[k]
	if d == 0 || !m.narrowAgent() || m.open.drilled() {
		return m, nil, false
	}
	to := m.open.tab + agentTab(d)
	if to < 0 || int(to) >= len(tabs) {
		return m, nil, true
	}
	next, cmd := m.showTab(to)
	return next, cmd, true
}

// narrowAgentKeys are an agent's page's keys for the last line: the arrows after the
// first of the tab's own, or after the Transcript's search.
func (m Model) narrowAgentKeys(a model.Agent, ok bool) []string {
	pairs := shortMatches(m.agentKeys(a, ok))
	if !ok || m.open.drilled() || m.keys.in(m.agentKeyView(), "left") != "" || m.keys.in(m.agentKeyView(), "right") != "" {
		return pairs
	}
	at := 0
	if len(pairs) > 1 && pairs[0] != keys.Esc {
		at = 2
	}
	if i := slices.Index(pairs, m.keys.cap(keys.Search)); m.open.tab == tabTranscript && i >= 0 && i%2 == 0 {
		at = i + 2 // the strip shows the tabs, and nothing else names search
	}
	return slices.Insert(pairs, at, "←→", "tabs")
}

// shortMatches is pairs with what goes through a search's matches named in a word.
func shortMatches(pairs []string) []string {
	pairs = slices.Clone(pairs)
	if i := slices.Index(pairs, nextMatches); i > 0 {
		pairs[i] = "matches"
	}
	return pairs
}

// narrowPageState is what the last line says at its right of what a narrow page reads:
// that the library's file can't be read now; of a transcript, the words searched for and
// their matches, else that it is paused and what came since, or why it can't be followed.
func (m Model) narrowPageState() string {
	if m.open.id == "" && m.library.open && m.library.reading() && m.library.read.err != "" {
		return fg(m.pal.stuck).Render("⚠ can't read it now")
	}
	tv := m.shownTranscript()
	if tv == nil || !m.narrowAgent() && !m.saidShown() {
		return ""
	}
	st := m.pal.styles()
	if tv.find.search.on() && !tv.find.search.typing {
		// How many are in tool calls, then the end of the words, give way to the way back.
		most, count := m.w-2-narrowBack, " · "+tv.foundCount()
		kept := m.kept(tv.find.search)
		if short, _, ok := strings.CutLast(count, " · "); ok && short != "" && lipgloss.Width(kept+count) > most {
			count = short
		}
		return ansi.Truncate(kept, max(most-lipgloss.Width(count), 1), "…") + st.subtle.Render(count)
	}
	switch {
	case !tv.loaded || tv.missing || tv.indexed:
		return ""
	case tv.err != "":
		return fg(m.pal.stuck).Render("⚠ can't follow it")
	case tv.following:
		return fg(m.pal.running).Render("● following")
	case tv.unseen > 0:
		return st.subtle.Render(fmt.Sprintf("paused · %d new", tv.unseen))
	}
	return st.subtle.Render("paused")
}

// tabSays is text in place of a tab's content: a line, or on a narrow page as many as it
// takes.
func (m Model) tabSays(text string, w int) []string {
	if m.narrow() {
		return wrapped(m.pal.styles().faint, text, w)
	}
	return []string{ansi.Truncate(m.pal.styles().faint.Render(text), w, "…")}
}

// partWidth is the cells a part's text has on a page w wide, and partMost the lines it
// shows at most.
func (m Model) partWidth(w int) int {
	if m.narrow() {
		return max(w-partBar, 1)
	}
	return min(max(w-partSides(w), 1), partText)
}

func (m Model) partMost() int {
	if m.narrow() {
		return narrowPartLines
	}
	return partLines
}

// narrowOverview is a's Overview in one column, w wide, all of which scrolls: its
// title where the first line cuts it, its state, what it needs from you, what it is
// for, what was said, and what it runs on.
func (m Model) narrowOverview(a model.Agent, w int) []string {
	st := m.pal.styles()
	var lines []string
	if m.titleCut(a.Title) {
		lines = cutLines(wrapped(st.strongBold, a.Title, w), w, narrowTitleLines, "…")
	}
	since := st.subtle.Render(" · " + model.FormatSince(m.now.Sub(a.Since)))
	state := m.machineLead(a) + m.statusStyle(a.Display.Token).Render(a.Display.Glyph+" "+a.Display.Label) +
		fg(m.pal.token(a.Display.Token)).Render(reasonText(a))
	lines = append(lines, m.inFull(func(w int) string { return ansi.Truncate(state, max(w-lipgloss.Width(since), 1), "…") + since }, w)...)

	room := m.partWidth(w)
	parts := m.overviewParts(a, room)
	var is []part
	if label, text := m.goalOf(a); text != "" {
		is = append(is, part{label: label, color: m.pal.cyan, lines: cutLines(wrapped(st.strong, text, room), room, m.partMost(), st.strong.Render("…"))})
	}
	if r, ok := m.requestOf(a.Task); ok && r.Text != "" {
		is = append(is, part{label: "you asked", color: m.pal.cyan, lines: cutLines(wrapped(st.subtle, oneParagraph(r.Text), room), room, m.partMost(), st.subtle.Render("…"))})
	}
	// What it needs from you, the first of the parts where there is any, comes first.
	at := 0
	if label, _, _ := m.needsYou(a); len(parts) > 0 && (label != "" || parts[0].label == "asks you") {
		at = 1
	}
	parts = slices.Insert(parts, at, is...)
	return slices.Concat(lines, m.stackParts(parts, w), []string{""}, m.runtimeBox(a, w, loosePage))
}

// stackParts draws parts one under the other, each after a blank row: its name, when
// it was said at the right, then its text beside a bar.
func (m Model) stackParts(parts []part, w int) []string {
	var out []string
	for _, p := range parts {
		when := ""
		if !p.at.IsZero() {
			when = m.pal.styles().subtle.Render(model.FormatSince(m.now.Sub(p.at)) + " ago")
		}
		out = append(out, "", spread(fg(p.color).Bold(true).Render(p.label), when, w))
		lines := p.lines
		if p.answer {
			lines = m.cutAnswer(lines, narrowAnswer, p.more)
		}
		for _, l := range lines {
			out = append(out, ansi.Truncate(fg(p.color).Render("▌ ")+l, w, "…"))
		}
	}
	return out
}

// titleCut reports whether the first line may not have room for a page's title: with
// the chief's news in its shortest form beside it, or a notice in its place.
func (m Model) titleCut(title string) bool {
	return lipgloss.Width(title) > m.w-2-narrowNews || m.notice() != ""
}

func (m Model) narrowAgentTitle() string {
	a, _ := m.openAgentNow()
	levels := m.agentLevels()
	return m.narrowPageTitle(levels[max(slices.Index(levels, "agent")-1, 0)], cmp.Or(a.Title, "agent"))
}

// narrowPageTitle is the first line of a narrow page: its title, after the view it was
// opened from where both fit.
func (m Model) narrowPageTitle(from, title string) string {
	st := m.pal.styles()
	title = st.strongBold.Render(title)
	if line := st.subtle.Render(from) + st.faintSep + title; lipgloss.Width(line) <= m.w-2-narrowNews {
		return line
	}
	return title
}
