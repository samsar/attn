package tui

import (
	"cmp"
	"fmt"
	"image/color"
	"slices"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// The narrow board (docs/ui.md, Narrow windows; narrowagent.go for an agent's page and
// narrowchief.go for the chief's view): under narrowWidth columns, as a phone has or a
// narrow split, the board shows one column at a time, as wide as the screen, under a
// strip that names all four. It has a line over the strip,
// one more while the usage shows, and one under the column. Its cards are the
// board's, each saying how long its agent has been in its state, in zen too; on a
// screen under roomyHeight rows they are two lines with no outline. The selection
// is the same at any width, so crossing narrowWidth keeps it.

// narrowWidth is the width from which the board's columns are side by side.
const narrowWidth = 60

// narrow reports whether the window is narrow, once its size is known.
func (m Model) narrow() bool { return m.w > 0 && m.w < narrowWidth }

// narrowBoard reports whether the shown screen is the narrow board.
func (m Model) narrowBoard() bool { return m.narrow() && m.onBoard() }

// slimBands reports whether the screen has the narrow board's one line at the top
// and one at the foot, in place of the app bar, the location bar and the rules: every
// narrow one.
func (m Model) slimBands() bool { return m.narrow() }

// stay keeps the narrow screen's board on the column it shows as the selected agent,
// there on the board before (was), moves to another: following it would put another
// list in place of the one you were reading. The selection goes to the next agent
// still in the column, or the one before. An agent that wasn't in the column is one
// you went to, and is followed.
func (m *Model) stay(was model.Board) {
	if !m.narrow() || m.col >= len(was.Columns) || m.col >= len(m.board.Columns) {
		return
	}
	rows := was.Columns[m.col].Rows
	at := slices.IndexFunc(rows, func(a model.Agent) bool { return a.ID == m.selID })
	if at < 0 {
		return
	}
	if to, _, ok := m.find(m.selID); !ok || to == m.col {
		return
	}
	m.selID = ""
	before := slices.Clone(rows[:at])
	slices.Reverse(before)
	for _, a := range slices.Concat(rows[at+1:], before) {
		if col, _, ok := m.find(a.ID); ok && col == m.col {
			m.selID = a.ID
			return
		}
	}
}

// narrowTop is the lines over a narrow screen: where you are, a kept search or how old the board is, and the chief's news; then the
// usage, while it shows.
func (m Model) narrowTop() []string {
	lines := []string{m.narrowTitle()}
	if usage := m.narrowUsage(); usage != "" {
		lines = append(lines, fit(" "+usage, m.w))
	}
	return lines
}

func (m Model) narrowUsage() string {
	if !m.showsUsage() {
		return ""
	}
	return m.usageLine(m.w - 2)
}

// narrowTitle is the first line of the narrow board, or of a narrow table. A notice of
// how old the board is takes the place of its name; the chief's news shortens to fit
// beside either. Off the board, how many agents are in each state follows it, or how
// many need you, where they fit.
func (m Model) narrowTitle() string {
	st := m.pal.styles()
	left := st.strongBold.Render(viewBoard)
	kept := m.searchKept()
	switch {
	case m.oldBuild && m.disconnectedAt.IsZero():
		left = fg(m.pal.stuck).Render("attn was upgraded · reopens by itself")
	case m.notice() != "" && kept != "":
		left = kept + fg(m.pal.stuck).Render(" · as of "+clock(m.dataAt))
	case m.notice() != "":
		left = m.notice()
	case m.narrowAgent():
		left = m.narrowAgentTitle()
	case !m.onBoard():
		levels, title := m.youAre()
		if title != "" {
			left = m.narrowPageTitle(levels[0], title)
			break
		}
		last := len(levels) - 1
		words := make([]string, 0, len(levels))
		for _, l := range levels[:last] {
			words = append(words, st.subtle.Render(l))
		}
		words = append(words, st.strongBold.Render(levels[last]))
		left = strings.Join(nonEmpty(strings.Join(words, st.faintSep), kept), "  ")
	case kept != "":
		left += "  " + kept
		if n := m.boardCount(); n != "" {
			left += m.pal.styles().subtle.Render(" · " + n)
		}
	}
	room := m.w - 2
	needs := fg(m.pal.needs)
	short := func(why string) string {
		if why == "" {
			return ""
		}
		return needs.Bold(true).Render("chief")
	}
	why := m.chiefWaits()
	badge := needs.Render(m.proposalsBadge(true))
	news, counts, waiting := "", "", ""
	if !m.onBoard() {
		counts, waiting = m.counts(), m.countsOf(model.Counts{NeedsYou: m.board.Counts.NeedsYou})
	}
	for _, form := range [][]string{
		{needs.Bold(true).Render(why), needs.Render(m.proposalsBadge(false)), counts},
		{needs.Bold(true).Render(why), badge, counts},
		{short(why), badge, counts},
		{short(why), badge, waiting},
		{short(why), badge},
		{cmp.Or(short(why), badge)}, // the least, which left gives way to
	} {
		news = strings.Join(nonEmpty(form...), "  ")
		if lipgloss.Width(left)+2+lipgloss.Width(news) <= room {
			break
		}
	}
	if news != "" {
		room -= lipgloss.Width(news) + 2
	}
	return margined(ansi.Truncate(left, room, "…"), news, m.w)
}

// searchKept is the words of the search kept on the screen shown, and, in Agents and
// Hosts, of the board's, which narrows the agents there; "" while you type one.
func (m Model) searchKept() string {
	s := &m.search
	switch {
	case m.onBoard():
	case m.open.id != "":
		return "" // the last line has the page's own
	case m.chiefOpen:
		s = &m.mem.search
	case m.saidShown():
		return ""
	case m.said.open:
		s = &m.said.search
	case m.library.open:
		s = &m.library.search
	case m.archived.open:
		s = &m.archived.search
	default:
		var out []string
		if _, own, ok := m.agentList(); ok && own.search.on() && !own.search.typing {
			out = append(out, m.kept(own.search))
		}
		if m.search.on() {
			out = append(out, m.pal.styles().subtle.Render("board ")+m.kept(m.search))
		}
		return strings.Join(out, "  ")
	}
	if !s.on() || s.typing {
		return ""
	}
	return m.kept(*s)
}

// margined is a line w cells wide with left and right at its margins, which either alone
// may fill.
func margined(left, right string, w int) string {
	return " " + left + spaces(w-2-lipgloss.Width(left)-lipgloss.Width(right)) + right + " "
}

// narrowSize is the rows of the narrow board's body, its strip among them, and
// those of the strip: the columns' names, and on a roomy screen a rule.
func (m Model) narrowSize() (bodyH, stripH int) {
	stripH = 1
	if m.roomy() {
		stripH = 2
	}
	return max(m.h-len(m.narrowTop())-1, 0), stripH
}

// stripTab is a column's name on the strip, and the cells it takes in the body.
type stripTab struct {
	text   string
	x0, x1 int
}

// How the strip names a column.
const (
	whole     = iota
	firstWord // Needs, for Needs you
	glyphOnly
)

// stripTabs are the columns' names and counts, matches of total during a search, in
// the fullest form w cells hold: each name whole, then its first word, then the
// shown column's alone, the others by their glyphs, then every one by its glyph.
func (m Model) stripTabs(w int) []stripTab {
	columns := m.board.Columns
	texts := make([]string, len(columns))
	gap, total := 0, 0
	for _, form := range []struct{ shown, others, gap int }{
		{whole, whole, 2}, {firstWord, firstWord, 2}, {firstWord, firstWord, 1}, {whole, glyphOnly, 2}, {firstWord, glyphOnly, 1}, {glyphOnly, glyphOnly, 1},
	} {
		gap, total = form.gap, 0
		for i, c := range columns {
			as := form.others
			if i == m.col {
				as = form.shown
			}
			name := c.Label
			switch as {
			case firstWord:
				name, _, _ = strings.Cut(name, " ")
			case glyphOnly:
				name = c.Glyph
			}
			n := strconv.Itoa(c.Count)
			if m.searched() {
				n = fmt.Sprintf("%d/%d", c.Matching, c.Count)
			}
			texts[i] = name + " " + n
			total += lipgloss.Width(texts[i])
		}
		if total+gap*(len(columns)-1) <= w {
			break
		}
	}
	return spreadTabs(texts, gap, w)
}

// spreadTabs places texts on a strip w cells wide, gap apart at least and spread over
// it as far as looks like one line.
func spreadTabs(texts []string, gap, w int) []stripTab {
	const mostGap = 5
	total := 0
	for _, t := range texts {
		total += lipgloss.Width(t)
	}
	if n := len(texts) - 1; n > 0 {
		gap = max(min((w-total)/n, mostGap), gap)
	}
	out := make([]stripTab, len(texts))
	x := 0
	for i, text := range texts {
		out[i] = stripTab{text: text, x0: x, x1: x + lipgloss.Width(text)}
		x = out[i].x1 + gap
	}
	return out
}

// strip is the narrow board's columns, the shown one in its color and bold, and on
// a roomy screen a rule under them, thick under that one.
func (m Model) strip(w, rows int) []string {
	return m.drawStrip(m.stripTabs(w), m.col, m.pal.token(m.board.Columns[m.col].Token), w)[:rows]
}

// drawStrip is tabs on a line w cells wide, the one at on in color c and bold, and a
// rule under them, thick under that one.
func (m Model) drawStrip(tabs []stripTab, on int, c color.Color, w int) []string {
	st := m.pal.styles()
	var names, rule strings.Builder
	x := 0
	for i, t := range tabs {
		names.WriteString(spaces(t.x0 - x))
		rule.WriteString(st.outline.Render(strings.Repeat("─", t.x0-x)))
		name, under := st.subtle.Render(t.text), st.outline.Render(strings.Repeat("─", t.x1-t.x0))
		if i == on {
			name, under = fg(c).Bold(true).Render(t.text), fg(c).Render(strings.Repeat("━", t.x1-t.x0))
		}
		names.WriteString(name)
		rule.WriteString(under)
		x = t.x1
	}
	rule.WriteString(st.outline.Render(strings.Repeat("─", max(w-x, 0))))
	return []string{fit(names.String(), w), fit(rule.String(), w)}
}

// stripAt is the column whose name is at body cell x of the strip.
func (m Model) stripAt(x int) int {
	w, _ := m.bodySize()
	return nearestTab(m.stripTabs(w), x)
}

// nearestTab is the tab at cell x of a strip: the nearest, as a finger isn't exact.
func nearestTab(tabs []stripTab, x int) int {
	at, least := 0, -1
	for i, t := range tabs {
		if d := max(t.x0-x, x-t.x1+1, 0); least < 0 || d < least {
			at, least = i, d
		}
	}
	return at
}

// narrowBody is the narrow board's strip and its column.
func (m Model) narrowBody(w, h int) string {
	_, stripH := m.narrowSize()
	d, columnH := m.density()
	c := m.board.Columns[m.col]
	lines := append(m.strip(w, stripH), m.columnRows(m.col, c, w, d, columnH, m.manyHarnesses())...)
	return block(strings.Join(lines, "\n"), w, h)
}

// barCard renders a on two lines, w cells, with no outline: a bar in its state's
// color and the selection gray mark the selected one.
func (m Model) barCard(a model.Agent, w int, selected, manyH bool) string {
	lines := m.cardBodyWith(a, w-1, zenCardLines, selected, manyH)
	for i, l := range lines {
		if selected {
			lines[i] = fg(m.pal.token(a.Display.Token)).Render("▌") + m.pal.withBg(l, w-1, m.pal.selected)
		} else {
			lines[i] = " " + l
		}
	}
	return strings.Join(lines, "\n")
}

// narrowCardBody is a's two lines on the narrow board, w cells wide: its glyph,
// title and time in state; then what is going on, and its host if it is on another.
func (m Model) narrowCardBody(a model.Agent, glyph string, title lipgloss.Style, since string, w int) []string {
	tail := since + cardMargin
	where := ""
	if a.Remote() {
		// What is going on keeps two thirds of the line.
		room := (w - cardIndent) / 3
		on := cut("on "+a.Host, room)
		if word := machineWord(a.Machine); word != "" {
			on = cut(a.Host, room-1-lipgloss.Width(word)) + " " + word
		}
		where = fg(m.machineColor(a)).Render(on) + cardMargin
	}
	indent := spaces(cardIndent)
	return []string{
		spread(glyph+m.titleText(a, title, w-lipgloss.Width(tail)-1-cardIndent), tail, w),
		spread(indent+m.detailText(a), cmp.Or(where, cardMargin), w),
	}
}

// narrowFoot is the last line of the narrow board, or of a narrow table: what
// keeps attn from trusting the screen or what setup has to say, at the right, and
// the keys that fit beside it, in zen too, as nothing else there says how to reach
// the other columns, or what a table's rows do.
func (m Model) narrowFoot() string {
	if left := m.leftLine(m.w - 2); left != "" {
		return margined(left, "", m.w)
	}
	right := m.trust()
	if !m.disconnectedAt.IsZero() {
		right = fg(m.pal.stuck).Render("⚠ disconnected · retrying") // since when is over the board
	}
	if note := m.setupNote(); lipgloss.Width(right)+lipgloss.Width(note)+5 <= m.w || right == "" {
		right = strings.Join(nonEmpty(note, right), "   ")
	}
	right = ansi.Truncate(cmp.Or(right, m.narrowPageState()), m.w-2, "…")
	room := m.w - 2
	if right != "" {
		room -= lipgloss.Width(right) + 2
	}
	pairs := m.narrowKeys()
	hints := m.renderFitHints(pairs, room)
	if lipgloss.Width(hints) > room {
		hints = ""
	}
	return margined(hints, right, m.w)
}

// narrowKeys are the keys the last line names, the first to stay first.
func (m Model) narrowKeys() []string {
	if !m.onBoard() {
		a, ok := m.current()
		pairs := m.viewKeys(a, ok)
		switch {
		case m.narrowAgent():
			pairs = m.narrowAgentKeys(a, ok)
		case m.saidShown():
			pairs = shortMatches(pairs)
		}
		for i := 1; ok && i < len(pairs); i += 2 {
			if pairs[i] == m.enterHint(a) || pairs[i] == m.tabHint(a) {
				pairs[i] = shortEnter(pairs[i])
			}
		}
		if i := slices.Index(pairs, m.keys.cap(keys.OpenTab)); ok && i >= 0 && i%2 == 0 && m.readsInstead(a) {
			// Going to it is o's there, and matters less than what stays on this screen.
			tab := slices.Clone(pairs[i : i+2])
			pairs = append(slices.Delete(slices.Clone(pairs), i, i+2), tab...)
		}
		return slices.Concat(pairs, m.keys.pair(keys.Help, "keys"), m.keys.pair(keys.Zen, strings.ToLower(m.zenLabel())))
	}
	var pairs []string
	_, left := m.keys.moveKeys(keys.MoveLeft)
	_, on := m.keys.moveKeys(keys.MoveRight)
	if left != "" && on != "" {
		pairs = append(pairs, left+on, "column")
	} else if moves := m.keys.moves(keys.MoveLeft, keys.MoveRight); len(moves) > 0 {
		pairs = append(pairs, strings.TrimSpace(strings.Join(moves, " ")), "column")
	}
	if a, ok := m.current(); ok {
		pairs = slices.Concat(pairs, m.keys.pair(keys.GoToTab, shortEnter(m.enterHint(a))), m.keys.pair(keys.Details, "details →"))
	} else {
		pairs = append(pairs, m.keys.pair(keys.New, "new agent")...)
	}
	return slices.Concat(pairs, m.searchHints(m.search), m.keys.pair(keys.Help, "keys"),
		m.keys.pair(keys.Archived, "archived →"), m.keys.pair(keys.Zen, strings.ToLower(m.zenLabel())))
}

// shortEnter is what Enter does, in enterHint's words, or that it opens the agent
// where those say in which app.
func shortEnter(hint string) string {
	if strings.HasSuffix(hint, "↗") {
		return "open ↗"
	}
	return hint
}
