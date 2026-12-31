package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

const (
	minWidth, minHeight = 40, 8
	// roomyHeight is the height from which rows separate the chrome from the
	// body.
	roomyHeight = 24
	// chromeRows are the rows outside the body: the app bar, the location bar
	// and the status bar; roomyRows are what a roomy screen adds: a rule under the
	// app bar, a blank row over the body, and a rule under it.
	chromeRows = appBarRows + 2
	roomyRows  = 3
	columnGap  = 2
	headerRows = 2 // label and count, rule
)

// View is the full-screen frame in the board's theme, or the one the palette
// previews or is saving. With the mouse on, mouse events are reported
// (mouse.go), except under the pick-up panel, so a drag can copy its
// commands; otherwise the terminal keeps the mouse (wheel.go). Dark and
// light set the terminal's background and default text while the board runs;
// Bubble Tea restores both on quit. The tab status shows what needs you on
// any view (tabstatus.go), and the terminal learns how to bring the board
// back after it restarts (relaunch.go).
func (m Model) View() tea.View {
	shown := m
	if t, ok := m.drawnTheme(); ok {
		shown.pal = paletteFor(t, m.termBg)
	}
	v := tea.NewView(shown.render())
	v.AltScreen = true
	v.ProgramStatus = m.tabStatus()
	v.ProgramResume = m.programResume()
	if c := shown.pal.canvas; c != nil {
		v.BackgroundColor, v.ForegroundColor = c, shown.pal.text
	}
	if m.takesMouse() && m.pickUp == nil {
		v.MouseMode = tea.MouseModeCellMotion
	}
	return v
}

func (m Model) roomy() bool { return m.h >= roomyHeight }

// bodySize is the screen less the chrome and a 1-cell margin on each side.
// The narrow board and narrow tables have chrome of their own (narrow.go).
// A table in a box (boxed) takes the blank row over it and the rule under
// it, its edges standing in for them.
func (m Model) bodySize() (w, h int) {
	if m.slimBands() {
		h, _ = m.narrowSize()
		return m.w - 2, h
	}
	h = m.h - chromeRows
	if m.roomy() {
		h -= roomyRows
		if m.boxed() {
			h += 2
		}
	}
	return m.w - 2, h
}

// boxed reports whether the body is a table in a box: Agents, Hosts (at
// any level), Archived, what you asked the chief for, its desk and its memory,
// what a search found or the library, with no agent's view, task's page,
// conversation or item over it.
func (m Model) boxed() bool {
	return m.open.id == "" && (m.agentsView.open || m.hostView.open || m.archived.open || m.chiefOpen && (m.mem.open || m.chiefIn != chiefTask) || m.said.open && !m.said.reading() ||
		m.library.open && !m.library.reading())
}

// onBoard reports whether the board itself shows, no other view.
func (m Model) onBoard() bool {
	return m.open.id == "" && !m.archived.open && m.topView() == viewBoard
}

// density is how agents are drawn, and columnH the rows under a column's
// header: cards (three lines, two in zen) where every column has room for one
// plus the above/below rows, else a line each. All columns share a density so
// cards line up across the board. The narrow board's are cards on a roomy screen,
// else two lines each, whichever view shows over it, so that it is as you left it.
func (m Model) density() (d density, columnH int) {
	if m.narrow() {
		bodyH, stripH := m.narrowSize()
		switch {
		case !m.roomy():
			d = barCards
		case m.zen():
			d = zenCards
		default:
			d = framedCards
		}
		return d, bodyH - stripH
	}
	_, bodyH := m.bodySize()
	columnH = bodyH - headerRows
	d = framedCards
	if m.zen() {
		d = zenCards
	}
	if columnH < d.stack().size+2 {
		return lineCards, columnH
	}
	return d, columnH
}

// tooSmall reports whether the window is too small to show anything in.
func (m Model) tooSmall() bool { return m.w < minWidth || m.h < minHeight }

func (m Model) render() string {
	if m.tooSmall() {
		return "attn: window too small"
	}
	screen := m.screen()
	if !m.overlaid() && len(m.toasts) == 0 {
		return screen
	}
	return m.compose(screen)
}

// screen is the four bands without overlays, for the board, Archived,
// Agents, the chief's view, memory, Hosts, Search, the library, or the agent
// view. Fixed chrome has no background of its own, so it sits on the page in every theme; a
// roomy screen rules off the top (pathRule, which says where you are) and
// the status bar, with the body scrolling between, or a table's box down to
// the status bar.
func (m Model) screen() string {
	bodyW, bodyH := m.bodySize()
	var content string
	switch {
	case m.open.id != "":
		content = m.agentBody(bodyW, bodyH)
	case m.agentsView.open:
		content = m.agentsBody(bodyW, bodyH)
	case m.chiefOpen && m.mem.open:
		content = m.memoryBody(bodyW, bodyH)
	case m.chiefOpen:
		content = m.chiefBody(bodyW, bodyH)
	case m.hostView.open:
		content = m.hostsBody(bodyW, bodyH)
	case m.said.open:
		content = m.saidBody(bodyW, bodyH)
	case m.library.open:
		content = m.libraryBody(bodyW, bodyH)
	case m.archived.open:
		content = m.archivedBody(bodyW, bodyH)
	default:
		content = m.body(bodyW, bodyH)
	}
	body := block(content, bodyW, bodyH)
	if !m.disconnectedAt.IsZero() {
		body = m.dim(body)
	}

	if m.slimBands() {
		lines := m.narrowTop()
		for l := range strings.SplitSeq(body, "\n") {
			lines = append(lines, " "+l+" ")
		}
		return strings.Join(append(lines, m.statusBar()), "\n")
	}

	lines := m.appBar()
	if m.roomy() {
		lines = append(lines, m.pathRule())
	}
	lines = append(lines, m.locationBar())
	if m.roomy() && !m.boxed() {
		lines = append(lines, "")
	}
	for l := range strings.SplitSeq(body, "\n") {
		lines = append(lines, " "+l+" ")
	}
	if m.roomy() && !m.boxed() {
		lines = append(lines, m.rule())
	}
	lines = append(lines, m.statusBar())
	return strings.Join(lines, "\n")
}

// rule is a faint line across the screen inside its margin, in the card
// outline color.
func (m Model) rule() string {
	return " " + m.pal.styles().outline.Render(strings.Repeat("─", m.w-2)) + " "
}

// ruleLead and ruleTail are the rule's dashes before the path, and the
// fewest after it.
const ruleLead, ruleTail = 2, 2

// pathRule is the rule under the app bar, saying where you are: two dashes,
// the path in words (palette.path), then, if the view has one, its title in
// bright text, cut so at least two dashes follow; then dashes to the margin.
// When the path alone doesn't fit, its earlier levels go. At a top-level
// view, in full, the path is every top-level view's name after its key, the
// one shown lit (palette.views), where they fit, else their names alone,
// else the one shown alone; in zen, the one shown alone.
func (m Model) pathRule() string {
	levels, title := m.youAre()
	st := m.pal.styles()
	line := st.outline
	room := m.w - 2 - ruleLead - 2 - ruleTail // the margins, the dashes each side, and a cell between them and where you are
	path := m.pal.path(room, levels...)
	if len(levels) == 1 && !m.zen() {
		names, caps := m.viewNames()
		for _, views := range []string{m.pal.views(levels[0], names, caps), m.pal.views(levels[0], names, make([]string, len(names)))} {
			if lipgloss.Width(views) <= room {
				path = views
				break
			}
		}
	}
	pw := lipgloss.Width(path)
	if r := room - pw - 2; title != "" && r > 0 {
		if t := ansi.Truncate(title, r, "…"); t != "…" {
			rendered := st.strong.Render(t)
			path += "  " + rendered
			pw += 2 + lipgloss.Width(rendered)
		}
	}
	tail := m.w - 2 - ruleLead - 2 - pw
	return " " + line.Render(strings.Repeat("─", ruleLead)) + " " + path + " " + line.Render(strings.Repeat("─", tail)) + " "
}

// youAre is the path to the shown view from the top-level view it was
// opened from, a top-level view's its name alone, and the view's title if it
// has one (an agent's, a conversation's, an item's).
func (m Model) youAre() (levels []string, title string) {
	switch {
	case m.open.id != "":
		a, _ := m.openAgentNow()
		return m.agentLevels(), a.Title
	case m.archived.open:
		return []string{viewBoard, viewArchived}, ""
	case m.hostView.open:
		return m.hostsLevels(), ""
	case m.chiefOpen && !m.mem.open:
		return m.chiefLevels()
	case m.said.open && m.said.reading():
		return []string{viewSearch, "conversation"}, m.said.of.Name()
	case m.library.open && m.library.reading():
		return []string{viewLibrary, m.library.read.item.Kind}, m.library.read.item.Title
	}
	return []string{m.topView()}, ""
}

// dim draws a block in the faint color, as the board looks while the daemon
// is unreachable.
func (m Model) dim(s string) string {
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = faint.Render(ansi.Strip(l))
	}
	return strings.Join(lines, "\n")
}

// ── App bar: the logo and state counts; the usage limits under them ──────

// appBarRows: the logo's top row with the chief's news and the counts, then
// its foot with the usage.
const appBarRows = 2

// appBar is the top of every screen, two lines, with the logo on the left.
// The first line's right shows what the chief's desk waits on you for
// (chiefWaits), bold in the needs-you color, then how many of its proposals
// wait on you (proposalsBadge), in that color, then, off the board, per-state
// agent counts in their colors. The second line's right shows each account's usage limits (in zen only near a limit,
// showsUsage). When the chief's words don't fit, the proposals' count
// shortens to "◇ 3", then the word to "chief". Both rows stay even when
// empty, so the screen doesn't shift as they fill.
func (m Model) appBar() []string {
	logo := m.logo()
	var counts string
	if !m.onBoard() {
		counts = m.counts()
	}
	why, proposals := m.chiefWaits(), m.proposalsBadge(false)
	fits := func(news ...string) bool {
		w := 1 + lipgloss.Width(logo[0]) + lipgloss.Width(counts) + 1
		if counts != "" {
			w += 2
		}
		for _, n := range news {
			if n != "" {
				w += 2 + lipgloss.Width(n)
			}
		}
		return w <= m.w
	}
	if proposals != "" && !fits(why, proposals) {
		proposals = m.proposalsBadge(true)
	}
	if why != "" && !fits(why, proposals) {
		why = "chief"
	}
	var top []string
	if why != "" {
		top = append(top, lipgloss.NewStyle().Foreground(m.pal.needs).Bold(true).Render(why))
	}
	if proposals != "" {
		top = append(top, lipgloss.NewStyle().Foreground(m.pal.needs).Render(proposals))
	}
	if counts != "" {
		top = append(top, counts)
	}
	var usage string
	if m.showsUsage() {
		usage = m.usageLine(m.w - 3 - lipgloss.Width(logo[1]))
	}
	right := func(left, s string) string {
		gap := max(m.w-1-lipgloss.Width(left)-lipgloss.Width(s), 1)
		return fit(left+strings.Repeat(" ", gap)+s, m.w)
	}
	return []string{right(" "+logo[0], strings.Join(top, "  ")), right(" "+logo[1], usage)}
}

// logoRows is attn's logo in light box-drawing lines, one app bar row each.
var logoRows = [appBarRows]string{"┌┐┼┼┌┐", "└┴└└┘└"}

// logo is logoRows colored per column, the same in both rows
// (palette.logoStop): the accent-to-cyan gradient in full, muted in zen;
// never bold, and not dimmed while the daemon is unreachable.
func (m Model) logo() [appBarRows]string {
	var rows [appBarRows]string
	for y, row := range logoRows {
		cells := strings.Split(row, "")
		var b strings.Builder
		for x, c := range cells {
			b.WriteString(lipgloss.NewStyle().Foreground(m.pal.logoStop(x, len(cells), m.zen())).Render(c))
		}
		rows[y] = b.String()
	}
	return rows
}

// counts is how many agents are in each state (countsOf).
func (m Model) counts() string { return m.countsOf(m.board.Counts) }

// countsOf is how many agents c counts in each state, as glyph and number
// in the state's color, omitting states with none.
func (m Model) countsOf(c model.Counts) string {
	var counts []string
	for _, x := range []struct {
		glyph string
		token model.Token
		n     int
	}{
		{model.GlyphNeedsYou, model.TokenNeedsBlocking, c.NeedsYou},
		{model.GlyphRunning, model.TokenRunning, c.Running},
		{model.GlyphWaiting, model.TokenWaiting, c.Waiting},
		{model.GlyphPaused, model.TokenPaused, c.Paused},
		{model.GlyphUnknown, model.TokenUnknown, c.Unknown},
	} {
		if x.n > 0 {
			counts = append(counts, m.statusStyle(x.token).Render(x.glyph+" "+strconv.Itoa(x.n)))
		}
	}
	return strings.Join(counts, "  ")
}

// ── Location bar: where you are, and how old the board is ───────────────────
//
// On a roomy screen the rule says where you are (pathRule); under
// roomyHeight rows the location bar does, as chips (barLeft). The board shows
// a kept search's /words and match count. It also says how old the board is
// while the daemon is unreachable, and that the board is an old build once a
// newer attn serves it.

func (m Model) locationBar() string {
	switch {
	case m.open.id != "":
		return m.agentLocation()
	case m.agentsView.open:
		return m.agentsLocation()
	case m.chiefOpen && m.mem.open:
		return m.memoryLocation()
	case m.chiefOpen:
		return m.chiefLocation()
	case m.hostView.open:
		return m.hostsLocation()
	case m.said.open:
		return m.saidLocation()
	case m.library.open:
		return m.libraryLocation()
	case m.archived.open:
		return m.archivedLocation()
	}
	var rest string
	if m.search.on() && !m.search.typing {
		rest = m.kept(m.search)
		if n := m.boardCount(); n != "" {
			rest += lipgloss.NewStyle().Foreground(m.pal.subtle).Render(" · " + n)
		}
	}
	fixed := m.barLeft(rest, viewBoard)
	right := m.locationEnd(m.search, fixed, m.chiefHint(), m.keys.pair(keys.Archived, "archived →"))
	return spread(" "+fixed, right+" ", m.w)
}

// barLeft is the location bar's left side for the view whose path is levels:
// under roomyHeight rows, the path as chips (crumbs) then rest; on a roomy
// screen, where the rule shows the path, rest alone.
func (m Model) barLeft(rest string, levels ...string) string {
	switch {
	case m.roomy() && rest == "":
		return ""
	case m.roomy():
		return " " + rest
	case rest == "":
		return m.pal.crumbs(levels...)
	}
	return m.pal.crumbs(levels...) + "  " + rest
}

// navHints is hints, then ? keys, at the location bar's right: the keys that
// take you somewhere from this screen; none in zen.
func (m Model) navHints(hints ...[]string) string {
	if m.zen() {
		return ""
	}
	var parts []string
	for _, h := range append(hints, m.keys.pair(keys.Help, "keys")) {
		if len(h) > 0 {
			parts = append(parts, m.pal.keyHints(h...))
		}
	}
	return strings.Join(parts, "   ")
}

// minNote is the fewest cells of a view's description the location bar's
// hints leave it: its count and a word ("12 agents…").
const minNote = 10

// navRoom is the cells the location bar's hints have beside fixed (barLeft),
// minNote, the margins and the gap.
func (m Model) navRoom(fixed string) int { return m.w - lipgloss.Width(fixed) - minNote - 5 }

// navFit is navHints with the chief's hint first, as many as fit in room
// cells: hints drop from the last, then ? keys, then the chief's; none in
// zen.
func (m Model) navFit(room int, chief string, hints ...[]string) string {
	if m.zen() {
		return ""
	}
	var parts []string
	for _, h := range hints {
		if len(h) > 0 {
			parts = append(parts, m.pal.keyHints(h...))
		}
	}
	help := m.pal.keyHints(m.keys.pair(keys.Help, "keys")...)
	forms := []string{joinHints(slices.Concat([]string{chief}, parts, []string{help})...)}
	for n := len(parts); n >= 0; n-- {
		forms = append(forms, joinHints(slices.Concat(parts[:n], []string{help})...))
	}
	for _, form := range forms {
		if lipgloss.Width(form) <= room {
			return form
		}
	}
	return ""
}

// joinHints joins the non-empty hints three cells apart.
func joinHints(hints ...string) string { return strings.Join(nonEmpty(hints...), "   ") }

// notice says how old the screen's content is, when that matters.
func (m Model) notice() string {
	warn := lipgloss.NewStyle().Foreground(m.pal.stuck)
	switch {
	case !m.disconnectedAt.IsZero() && m.haveData:
		return warn.Render("showing the board as of " + clock(m.dataAt))
	case m.oldBuild:
		return warn.Render("attn was upgraded · the board opens again by itself")
	}
	return ""
}

// ── Status bar: the keys, and whether attn can trust what it shows ──────────

// statusBar shows on the right the zen key's hint (zenHint) and, if any, what
// keeps attn from trusting the screen (trust), and over a table in a box, in
// full, ? keys before them, its location bar naming no keys; in full, on the
// left, as many of the most relevant keys as fit (renderFitHints), since ? shows
// them all. On the board those are, in order: Enter (saying where it
// goes), opening beside or in a tab, the agent view, the registry's actions,
// search, new agent, moving, and quitting. In zen the zen key is the only
// one. While you type a search the bar is the search (typingBar); while
// the board asks for a star, the ask (starBar).
func (m Model) statusBar() string {
	if s, count, keeps, ok := m.typing(); ok {
		return m.typingBar(s, count, keeps)
	}
	if m.asksStar() {
		return m.starBar()
	}
	if m.slimBands() {
		return m.narrowFoot()
	}
	var help string
	if m.boxed() && !m.zen() {
		help = m.pal.keyHints(m.keys.pair(keys.Help, "keys")...)
	}
	right := strings.Join(nonEmpty(help, m.setupNote(), m.zenHint(), m.trust()), "   ") + " "
	if m.zen() {
		return fit(spread("", right, m.w), m.w)
	}
	a, ok := m.current()
	pairs := m.viewKeys(a, ok)
	if m.onBoard() && ok {
		pairs = append(pairs, m.keys.pair(keys.GoToTab, m.enterHint(a))...)
		pairs = append(pairs, m.tabPair(a)...)
		pairs = append(pairs, m.besideHint(a)...)
		pairs = append(pairs, m.keys.pair(keys.Details, "details →")...)
		pairs = append(pairs, m.actionHints(a)...)
	}
	if m.onBoard() {
		pairs = append(pairs, m.searchHints(m.search)...)
		pairs = append(pairs, m.keys.pair(keys.New, "new agent")...)
		pairs = append(pairs, m.keys.moves(keys.MoveLeft, keys.MoveRight)...)
		pairs = append(pairs, m.keys.moves(keys.MoveDown, keys.MoveUp)...)
		pairs = append(pairs, m.keys.pair(keys.NextNeedsYou, "next ◆")...)
		pairs = append(pairs, m.keys.pair(keys.Quit, "quit")...)
	}
	room := m.w - lipgloss.Width(right) - 3 // the margin, and two cells before the right end
	return fit(spread(" "+m.renderFitHints(pairs, room), right, m.w), m.w)
}

// viewKeys are the status-bar keys of the view shown, a the agent its keys act on, if
// ok; the board's are statusBar's.
func (m Model) viewKeys(a model.Agent, ok bool) []string {
	switch {
	case m.open.id != "":
		return m.agentKeys(a, ok)
	case m.agentsView.open:
		return m.agentListKeys(a, ok, m.agentsView.table, m.keys.pair(keys.New, "new agent"), viewBoard)
	case m.chiefOpen && m.mem.open:
		return m.memoryKeys()
	case m.chiefOpen:
		return m.chiefKeys()
	case m.hostView.open:
		return m.hostsKeys(a, ok)
	case m.said.open:
		return m.saidKeys()
	case m.library.open:
		return m.libraryKeys()
	case m.archived.open:
		return m.archivedKeys(a, ok)
	}
	return nil
}

// renderFitHints renders as many of pairs as fit in room cells in O(K) by
// measuring each rendered pair once, dropping from the last while keeping Esc.
func (m Model) renderFitHints(pairs []string, room int) string {
	n := len(pairs) / 2
	if n == 0 {
		return ""
	}
	parts := make([]string, n)
	widths := make([]int, n)
	keysAt := make([]string, n)
	total := 0
	for i := range n {
		k, l := pairs[2*i], pairs[2*i+1]
		keysAt[i] = k
		parts[i] = m.pal.keyHint(k, l)
		widths[i] = lipgloss.Width(parts[i])
		if i > 0 {
			total += 2
		}
		total += widths[i]
	}
	for len(parts) > 1 && total > room {
		drop := len(parts) - 1
		if keysAt[drop] == keys.Esc {
			drop--
		}
		total -= widths[drop] + 2
		parts = slices.Delete(parts, drop, drop+1)
		widths = slices.Delete(widths, drop, drop+1)
		keysAt = slices.Delete(keysAt, drop, drop+1)
	}
	return strings.Join(parts, "  ")
}

// besideHint is the split key's hint for an agent it opens beside the board:
// attn-hosted, in a terminal that splits.
func (m Model) besideHint(a model.Agent) []string {
	if !m.splits(a) {
		return nil
	}
	return m.keys.pair(keys.Split, "open beside ↗")
}

// actionHints are key and label pairs for the keyed actions that apply to a
// and the board can take; first, for an agent the daemon can't bring back,
// resume's key as "pick up". Resume says when it opens the agent beside the
// board.
func (m Model) actionHints(a model.Agent) []string {
	var pairs []string
	if canPickUp(a) {
		pairs = append(pairs, m.keys.pair(model.ActionResume, "how to pick it up")...)
	}
	for _, act := range m.actions {
		if !usable(act) || !slices.Contains(a.Actions, act.Name) {
			continue
		}
		label := strings.ToLower(act.Label)
		if act.Name == model.ActionResume && m.resumesBeside(a) {
			label += " beside ↗"
		}
		pairs = append(pairs, m.keys.pair(act.Name, label)...)
	}
	return pairs
}

// trust says what keeps attn from trusting the board, or that it is still
// connecting; "" while all is well.
func (m Model) trust() string {
	warn := lipgloss.NewStyle().Foreground(m.pal.stuck)
	switch {
	case !m.disconnectedAt.IsZero():
		return warn.Render("⚠ disconnected from the daemon since " + clock(m.disconnectedAt) + " · retrying")
	case m.fetchErr != "":
		return warn.Render("⚠ " + m.fetchErr)
	case !m.haveData:
		return lipgloss.NewStyle().Foreground(m.pal.faint).Render("connecting…")
	case m.status.Trust.Level == model.TrustOK:
		return ""
	}
	return warn.Render("⚠ " + m.status.Trust.Summary)
}

func clock(t time.Time) string { return t.Local().Format(time.TimeOnly) }

// ── Body: the columns ───────────────────────────────────────────────────────

func (m Model) body(w, h int) string {
	if !m.haveData {
		faint := lipgloss.NewStyle().Foreground(m.pal.faint)
		return "\n" + lipgloss.PlaceHorizontal(w, lipgloss.Center, faint.Render("loading the board…"))
	}
	if len(m.board.Columns) == 0 {
		return ""
	}
	var drawn string
	if m.narrow() {
		drawn = m.narrowBody(w, h)
	} else {
		drawn = m.columnsBody(w, h)
	}
	if slices.ContainsFunc(m.board.Columns, func(c model.Column) bool { return c.Count > 0 }) {
		return drawn
	}
	var here, all []string
	for _, hs := range m.status.Harnesses {
		all = append(all, hs.ID)
		if !hs.Missing {
			here = append(here, hs.ID)
		}
	}
	if m.status.NoneInstalled() {
		return under(drawn, noneFoundRow, noneFound(all, w))
	}
	if words := m.howToBegin(here); len(words) > 0 {
		faint := lipgloss.NewStyle().Foreground(m.pal.subtle)
		if m.narrow() {
			words = strings.Split(ansi.Wordwrap(strings.Join(words, "\n"), w-2, ""), "\n")
		}
		for i, l := range words {
			words[i] = lipgloss.PlaceHorizontal(w, lipgloss.Center, faint.Render(ansi.Truncate(l, w, "…")))
		}
		return under(drawn, noneFoundRow, words)
	}
	return drawn
}

// columnsBody is the board's columns side by side.
func (m Model) columnsBody(w, h int) string {
	n := len(m.board.Columns)
	cw := (w - columnGap*(n-1)) / n
	d, columnH := m.density()
	manyH := m.manyHarnesses()
	blocks := make([]string, 0, 2*n-1)
	for i, c := range m.board.Columns {
		width := cw
		if i == n-1 {
			width = w - (cw+columnGap)*(n-1)
		}
		if i > 0 {
			blocks = append(blocks, spaces(columnGap))
		}
		blocks = append(blocks, block(m.columnWith(i, c, width, d, columnH, manyH), width, h))
	}
	return lipgloss.JoinHorizontal(lipgloss.Top, blocks...)
}

// howToBegin says on an empty board how an agent comes to be on it: harnesses
// ids are installed.
func (m Model) howToBegin(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	commands := make([]string, len(ids))
	for i, id := range ids {
		commands[i] = cmp.Or(model.HarnessWordsOf(id).Command, id)
	}
	last := len(commands) - 1
	typed := commands[last]
	if last > 0 {
		typed = strings.Join(commands[:last], ", ") + " or " + typed
	}
	lines := []string{"Start " + clean(typed) + " in any terminal, and it shows up here."}
	if key := m.keys.cap(keys.New); key != "" {
		lines = append(lines, key+" starts one here, which goes on when you close the terminal.")
	}
	if m.leadsNew {
		slices.Reverse(lines)
	}
	return lines
}

// noneFoundRow is the board's row where noneFound's lines go: under what its empty
// columns say.
const noneFoundRow = 5

// noneFound says in w cells that none of the harnesses ids is installed.
func noneFound(ids []string, w int) []string {
	words := ansi.Wordwrap(model.NoneInstalledWords(ids), max(w-4, 1), "")
	lines := strings.Split(words, "\n")
	for i, l := range lines {
		lines[i] = lipgloss.PlaceHorizontal(w, lipgloss.Center, l)
	}
	return lines
}

// under is drawn with lines in place of its own from row on, as many as it has.
func under(drawn string, row int, lines []string) string {
	rows := strings.Split(drawn, "\n")
	if row < len(rows) {
		copy(rows[row:], lines)
	}
	return strings.Join(rows, "\n")
}

// noMatch is what a column says when a search matches none of its agents.
const noMatch = "no matches"

var emptyColumn = map[model.ColumnID]string{
	model.ColumnNeedsYou: "nothing needs you",
	model.ColumnRunning:  "no agents running",
	model.ColumnWaiting:  "nothing waiting",
	model.ColumnPaused:   "nothing parked",
}

// column renders a column's header and agents: a label and count pill
// (filled when active), a rule in its color (dimmed when inactive), then its
// agents in served order and density d, as many as columnH rows hold around
// the selection. During a search the count shows matches of total, and a
// column with no matches says so.
func (m Model) column(i int, c model.Column, w int, d density, columnH int) string {
	return m.columnWith(i, c, w, d, columnH, m.manyHarnesses())
}

func (m Model) columnWith(i int, c model.Column, w int, d density, columnH int, manyH bool) string {
	active := i == m.col
	col := m.pal.token(c.Token)
	label := lipgloss.NewStyle().Foreground(col).Bold(true).Render(c.Glyph + " " + strings.ToUpper(c.Label))
	n := strconv.Itoa(c.Count)
	if m.searched() {
		n = fmt.Sprintf("%d of %d", c.Matching, c.Count)
	}
	count := m.pal.pill(n, col)
	rule := lipgloss.Darken(col, 0.55)
	if !active {
		count = m.pal.outlinePill(n, col)
	} else {
		rule = col
	}
	head := spread(" "+label, count+" ", w) + "\n" + lipgloss.NewStyle().Foreground(rule).Render(strings.Repeat("━", w))
	return strings.Join(append([]string{head}, m.columnRows(i, c, w, d, columnH, manyH)...), "\n")
}

// columnRows is what is under a column's header: its agents, or that it has none.
func (m Model) columnRows(i int, c model.Column, w int, d density, columnH int, manyH bool) []string {
	active := i == m.col
	faint := m.pal.styles().faint
	var out []string
	center := func(s string) string { return lipgloss.PlaceHorizontal(w, lipgloss.Center, faint.Render(s)) }
	rows := len(c.Rows)
	if rows == 0 {
		empty := emptyColumn[c.ID]
		if m.searched() && c.Count > 0 {
			empty = noMatch
		}
		return []string{"", center(empty)}
	}
	s := d.stack()
	start, end := s.window(rows, columnH, m.rows[i], m.starts[i])
	if start > 0 {
		out = append(out, center(fmt.Sprintf("▲ %d more", start)))
	}
	for r := start; r < end; r++ {
		if r > start {
			out = append(out, make([]string, s.gap)...)
		}
		selected := active && r == m.rows[i]
		switch d {
		case lineCards:
			out = append(out, m.lineCard(c.Rows[r], w, selected))
		case barCards:
			out = append(out, m.barCard(c.Rows[r], w, selected, manyH))
		case framedCards, zenCards:
			out = append(out, m.cardWith(c.Rows[r], w, d, selected, manyH))
		}
	}
	if end < rows {
		out = append(out, center(fmt.Sprintf("▼ %d more", rows-end)))
	}
	return out
}

func (m Model) statusStyle(t model.Token) lipgloss.Style {
	if s, ok := m.pal.styles().status[t]; ok {
		return s
	}
	return lipgloss.NewStyle().Foreground(m.pal.token(t)).Bold(boldToken(t))
}
