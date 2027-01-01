package tui

import (
	"cmp"
	"context"
	"errors"
	"image/color"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// The desk's page (docs/ui.md, Chief), one level into the chief's view: what the desk
// is, then how it is and what was last said there, as an agent's Overview says it and
// drawn with its parts (overview.go), what a new one keeps, and the earlier ones you
// can go back to, over the box with what it runs on. n there starts a new desk, as
// attn chief --new does, after the running one's turn ends.

// deskPage is where you are on the desk's page: the earlier desk selected, and
// the first line shown.
type deskPage struct{ row, start int }

// deskRead is what the desk's page read of the desk, as an agent's view keeps it. It is
// read as the page opens, as the desk's state changes, and, while it runs, every
// factsEvery.
type deskRead struct {
	view agentView
	// gen identifies this opening of the page, so that reads don't pile up.
	gen int
	// of is the desk as it was when last read; reading: a read is in flight, due: the
	// next is scheduled.
	of           deskStamp
	reading, due bool
}

// deskStamp is what of a desk calls for reading it again once it changes.
type deskStamp struct {
	id, session string
	state       model.State
	because     model.Because
	since       time.Time
	live        bool
}

func stampOf(a model.Agent) deskStamp {
	return deskStamp{id: a.ID, session: a.SessionID, state: a.State, because: a.Because, since: a.Since, live: live(a)}
}

type (
	// deskReadMsg is a read of the desk of, for opening gen of its page; process and
	// work only while it runs.
	deskReadMsg struct {
		gen        int
		of         deskStamp
		detail     model.AgentDetail
		detailErr  error
		facts      model.Facts
		factsErr   error
		process    model.Process
		processErr error
		work       *model.Work
	}
	deskDueMsg struct{ gen int }
)

// openDesk opens the desk's page, from its top.
func (m *Model) openDesk() tea.Cmd {
	m.chiefIn, m.desk = chiefDesk, deskPage{}
	m.deskRead.gen, m.deskRead.reading, m.deskRead.due = m.deskRead.gen+1, false, false
	return m.readDesk()
}

// deskShown reports whether the desk's page shows.
func (m Model) deskShown() bool {
	return m.chiefOpen && !m.mem.open && m.open.id == "" && m.chiefIn == chiefDesk
}

// deskMoved reports whether the desk's page is to read the desk now: another desk took
// its place, its state changed, or nothing is to read it again.
func (m Model) deskMoved() bool {
	d := m.chief.Desk
	return m.deskShown() && d != nil && (stampOf(*d) != m.deskRead.of || live(*d) && !m.deskRead.due)
}

// readDesk reads the desk for its page, one read at a time; nil where the page doesn't
// show or there is no desk.
func (m *Model) readDesk() tea.Cmd {
	d := m.chief.Desk
	if !m.deskShown() || d == nil || m.deskRead.reading {
		return nil
	}
	if v := &m.deskRead.view; v.id != d.ID || v.detail.Agent.SessionID != d.SessionID {
		*v = agentView{id: d.ID, desk: true, seenAt: m.now}
	}
	m.deskRead.reading, m.deskRead.of = true, stampOf(*d)
	ctx, api, id, since := m.ctx, m.api, d.ID, m.deskRead.view.seenAt
	msg := deskReadMsg{gen: m.deskRead.gen, of: m.deskRead.of}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		msg.detail, msg.detailErr = api.Agent(ctx, id)
		msg.facts, msg.factsErr = api.Facts(ctx, id, since)
		if !msg.of.live {
			return msg
		}
		msg.process, msg.processErr = api.Process(ctx, id)
		if w, err := api.Work(ctx, id); err == nil {
			msg.work = &w
		}
		return msg
	}
}

// onDeskRead takes in a read of the desk; what failed leaves what was read before. The
// next is at once where the desk changed meanwhile, else later, while it runs.
func (m *Model) onDeskRead(msg deskReadMsg) tea.Cmd {
	if msg.gen != m.deskRead.gen {
		return nil
	}
	m.deskRead.reading = false
	if d := m.chief.Desk; d == nil || d.ID != msg.of.id || d.SessionID != msg.of.session {
		return m.readDesk()
	}
	v := &m.deskRead.view
	if msg.detailErr == nil {
		d := msg.detail
		d.Agent, d.HostName = cleanAgent(d.Agent), clean(d.HostName)
		v.detail, v.have = d, true
	}
	v.detail.Agent.SessionID = msg.of.session
	if msg.factsErr != nil {
		v.factsErr = cleanErr(msg.factsErr)
	} else {
		f := cleanFacts(msg.facts)
		v.facts, v.factsErr = &f, ""
	}
	v.work.work = model.Work{}
	if msg.work != nil {
		v.work.work = cleanWork(*msg.work)
	}
	apiErr, refused := errors.AsType[*client.APIError](msg.processErr)
	switch {
	case !msg.of.live || refused && apiErr.Status == http.StatusNotFound:
		v.process, v.processErr, v.gone = nil, "", true
	case msg.processErr != nil:
		v.processErr = cleanErr(msg.processErr)
	default:
		p := cleanProcess(msg.process)
		v.process, v.processErr, v.gone = &p, "", false
	}
	switch d := *m.chief.Desk; {
	case stampOf(d) != msg.of:
		return m.readDesk()
	case !live(d) || m.deskRead.due || !m.deskShown():
		return nil
	}
	m.deskRead.due = true
	return m.later(factsEvery, deskDueMsg{gen: m.deskRead.gen})
}

// onDeskDue reads the desk again, if the same opening of its page shows.
func (m *Model) onDeskDue(msg deskDueMsg) tea.Cmd {
	if msg.gen != m.deskRead.gen {
		return nil
	}
	m.deskRead.due = false
	return m.readDesk()
}

// ── Its keys ────────────────────────────────────────────────────────────

// onDeskKey handles a key on the desk's page: Esc and back go to the chief's
// view, Enter asks whether to resume the earlier desk selected, n starts a new
// one, the moving keys move; the rest are the chief's and shared keys.
func (m Model) onDeskKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	if k == keys.Esc {
		m.chiefUp()
		return m, nil
	}
	switch name := m.keys.in(model.KeyViewChief, k); name {
	case keys.Back:
		m.chiefUp()
	case keys.MoveDown, keys.MoveUp, keys.PageDown, keys.PageUp, keys.FirstInChief, keys.Last:
		m.moveDesk(name)
	case keys.OpenChiefItem:
		m.askResume()
	case keys.NewChief:
		return m.askChief(true)
	case keys.TakeBackInstructions:
		return m, m.takeBackInstructions()
	case keys.AnswerChief, keys.OpenTask, keys.Details, keys.AcceptProposal, keys.DeclineProposal:
	default:
		return m.onChiefSharedKey(name)
	}
	return m, nil
}

// moveDesk moves on the desk's page as binding name does: the selection through
// the earlier desks once it shows, and the page where there is no more to
// select.
func (m *Model) moveDesk(name string) {
	_, h := m.bodySize()
	p, at := m.deskLines(), &m.desk
	lines, rows, room, most := p.lines, p.rows, h-len(p.pinned), p.over(h)
	at.start = min(at.start, most)
	shows := func(row, start int) bool { return row >= len(rows) || lineShows(rows[row], start, len(lines), room) }
	down := func() {
		if at.row >= len(rows)-1 || !shows(at.row, at.start) {
			at.start = min(at.start+1, most)
			return
		}
		at.row++
		for at.start < most && !shows(at.row, at.start) {
			at.start++
		}
	}
	up := func() {
		if at.start > 0 && (at.row == 0 || !shows(at.row, at.start) || shows(at.row, at.start-1)) {
			at.start--
			return
		}
		at.row = max(at.row-1, 0)
		for at.start > 0 && shows(at.row, at.start-1) {
			at.start--
		}
	}
	switch name {
	case keys.MoveDown:
		down()
	case keys.MoveUp:
		up()
	case keys.PageDown, keys.PageUp:
		for range max(room-2, 1) {
			if name == keys.PageDown {
				down()
			} else {
				up()
			}
		}
	case keys.FirstInChief:
		*at = deskPage{}
	case keys.Last:
		*at = deskPage{row: max(len(rows)-1, 0), start: most}
		for at.start > 0 && !shows(at.row, at.start) {
			at.start-- // the box is under it, on a short screen
		}
	}
}

// lineShows reports whether line l of n shows in room rows scrolled to start,
// the counts of those above and below taking the first and last (scrolled).
func lineShows(l, start, n, room int) bool {
	first, last := start, start+room-1
	if start > 0 {
		first++
	}
	if start+room < n {
		last--
	}
	return l >= first && l <= last
}

// clickDesk selects the earlier desk at the body's row y, or, on the one
// selected, asks to resume it as Enter does.
func (m Model) clickDesk(y int) (tea.Model, tea.Cmd) {
	_, h := m.bodySize()
	p := m.deskLines()
	start, room := min(m.desk.start, p.over(h)), h-len(p.pinned)
	i := slices.Index(p.rows, start+y)
	switch {
	case i < 0 || y >= room || !lineShows(start+y, start, len(p.lines), room):
	case i == m.desk.row:
		m.askResume()
	default:
		m.desk.row = i
	}
	return m, nil
}

// deskKeys are the desk's keys, those that start one only where attn can: with
// page, in the chief's view, the one that opens its page; on that page, the one
// that begins a new desk first, as nothing else on a narrow screen names it.
func (m Model) deskKeys(page bool) []string {
	var opens, newOne []string
	if m.noDesk() == "" {
		label := "start the desk"
		if m.chief.Running {
			label = "open the desk"
		}
		opens, newOne = m.keys.pair(keys.Chief, label), m.keys.pair(keys.NewChief, "new desk")
	}
	if page {
		return append(opens, m.keys.pair(keys.Details, "desk details →")...)
	}
	return append(newOne, opens...)
}

// deskSelected is the earlier desk selected on the desk's page.
func (m Model) deskSelected() (model.ChiefDeskPast, bool) {
	if m.desk.row >= len(m.chief.Desks) {
		return model.ChiefDeskPast{}, false
	}
	return m.chief.Desks[m.desk.row], true
}

// askResume asks whether to resume the earlier desk selected.
func (m *Model) askResume() {
	if d, ok := m.deskSelected(); ok {
		m.resuming = &d
	}
}

// ── Drawing it ──────────────────────────────────────────────────────────

// deskPurpose says what the desk is.
const deskPurpose = "Your conversation with the chief. It goes on until you begin a new one."

// deskLaid is the desk's page laid out: the lines that scroll, those kept in view under
// them, and which of the first the earlier desks are on.
type deskLaid struct {
	lines, pinned []string
	rows          []int
}

// over is how many of the page's lines don't fit in h rows.
func (p deskLaid) over(h int) int { return max(len(p.lines)-(h-len(p.pinned)), 0) }

// deskBody is the desk's page, w×h.
func (m Model) deskBody(w, h int) string {
	if !m.haveData {
		return "\n" + lipgloss.PlaceHorizontal(w, lipgloss.Center, m.pal.styles().faint.Render(ansi.Truncate("loading the chief's desk…", w, "…")))
	}
	p := m.deskLines()
	return strings.Join(m.overPinned(p.lines, p.pinned, h, m.desk.start), "\n")
}

// onDesk is the board with the desk's page as the view the Overview's parts are drawn
// of: what was read of the desk, nothing yet for one that took another's place.
func (m Model) onDesk() *Model {
	id := ""
	if d := m.chief.Desk; d != nil {
		id = d.ID
	}
	view := m.deskRead.view
	if view.id != id {
		view = agentView{id: id}
	}
	view.desk = true
	on := m
	on.open = view
	return &on
}

// deskLines lays out the desk's page: what the desk is and its state, then why attn
// can't start it, what it asks you and what was last said there, what a new one keeps,
// and the earlier desks, last.
func (m Model) deskLines() deskLaid {
	w, h := m.bodySize()
	st, text := m.pal.styles(), min(max(w-partSides(w)-1, 1), partText)
	if m.narrow() {
		text, h = m.partWidth(w), max(h, loosePage)
	}
	var parts []part
	if why := m.deskProblem(); why != "" {
		parts = append(parts, part{label: "problem", color: m.pal.stuck, lines: wrapped(st.stuck, why, text)})
	}
	on, box := m.onDesk(), m.noDeskBox(w)
	if d := m.chief.Desk; d != nil {
		a := *d
		if l := m.chief.Lifecycle; a.Context == nil && l != nil {
			a.Context = l.Context
		}
		parts = append(parts, on.overviewParts(a, text)...)
		box = on.runtimeBox(a, w, h)
	}
	if m.narrow() {
		// Over what a new one keeps: what matters now comes first.
		parts = append(parts, part{label: "the desk", color: m.pal.cyan, lines: wrapped(st.text, deskPurpose, text)})
	}
	if lines := m.newDeskLines(text); len(lines) > 0 {
		parts = append(parts, part{label: "new desk", color: m.pal.accent, lines: lines})
	}
	if lines := m.instructionsLines(text); len(lines) > 0 {
		parts = append(parts, part{label: "works by", color: m.pal.waiting, lines: lines})
	}
	n := len(m.chief.Desks)
	if n > 0 {
		lines := make([]string, n)
		for i, past := range m.chief.Desks {
			lines[i] = m.pastDeskRow(past, text, i == m.desk.row)
		}
		parts = append(parts, part{label: "earlier", color: m.pal.strong, lines: lines})
	}
	for i := range parts {
		parts[i].wide = true
	}
	var p deskLaid
	if m.narrow() {
		state := func(w int) string { _, line := m.deskStateLine(w); return line }
		p.lines = slices.Concat(m.inFull(state, w), m.stackParts(parts, w), []string{""}, box)
	} else {
		p.lines, p.pinned = on.pageLines(m.deskHead(w, text), parts, box, w, h)
	}
	// The earlier desks end the parts, over the box where that scrolls with them.
	end := len(p.lines)
	if len(p.pinned) == 0 {
		end -= len(box) + 1
	}
	for i := range n {
		p.rows = append(p.rows, end-n+i)
	}
	return p
}

// deskHead is what the desk is, then its state and since when, and a blank line; w is
// the page's width, text its words'.
func (m Model) deskHead(w, text int) []string {
	st := m.pal.styles()
	var lines []string
	for i, l := range wrapped(st.strongBold, deskPurpose, text) {
		label := ""
		if i == 0 {
			label = "the desk"
		}
		lines = append(lines, partHeader(m.pal.cyan, label)+spaces(partBar+1)+l)
	}
	col, state := m.deskStateLine(max(w-partMargin-partBar-1, 1))
	return append(lines, partHeader(col, "state")+spaces(partBar+1)+state, "")
}

// deskStateLine is the desk's state and since when, in w cells, and its color.
func (m Model) deskStateLine(w int) (c color.Color, line string) {
	c, since := m.pal.subtle, ""
	if d := m.chief.Desk; d != nil && (m.chief.Running || d.State == model.StateNeedsYou) {
		c, since = m.pal.token(d.Display.Token), m.pal.styles().subtle.Render(" · "+model.FormatSince(m.now.Sub(d.Since)))
	}
	return c, ansi.Truncate(m.deskState(m.chief), max(w-lipgloss.Width(since), 1), "…") + since
}

// deskProblem is why attn can't start the desk, "" where it can.
func (m Model) deskProblem() string {
	switch c := m.chief; {
	case c.Off && c.Running:
		return "config.yaml says chief: off. attn starts no desk; this one runs on until you end it."
	case c.Off:
		return "config.yaml says chief: off, so attn starts no desk."
	case c.CantStart != "":
		return "attn can't start it now: " + c.CantStart
	}
	return ""
}

// deskAnswers says, under what the desk needs from you, where you answer it.
func (m Model) deskAnswers(a model.Agent) string {
	switch {
	case a.Because != model.BecauseExited:
		return m.keys.says(keys.Chief, "opens the desk, to answer it there")
	case m.deskProblem() != "":
		return ""
	}
	return m.keys.says(keys.Chief, "tries again")
}

// newDeskLines is how a new desk begins and what it keeps of this one, w wide, or what
// the one asked for waits for; before the first, how that begins; none where attn can't
// start one.
func (m Model) newDeskLines(w int) []string {
	st := m.pal.styles()
	var lines []string
	if l := m.chief.Lifecycle; l != nil && l.NewDesk != nil {
		lines = wrapped(st.strong, newDeskWords(*l.NewDesk), w)
		if l.NewDesk.Failed == "" {
			return lines
		}
	}
	if m.deskProblem() != "" {
		return lines
	}
	if m.chief.Desk == nil && !m.chief.Running {
		return wrapped(st.strong, m.keys.says(keys.Chief, "starts the first: ask it for something, and it has agents do it"), w)
	}
	begins := m.keys.says(keys.NewChief, "begins one with an empty context.")
	if begins == "" {
		begins = "attn chief --new begins one with an empty context."
	}
	if kept := m.deskKeeps(); kept != "" {
		begins += " It keeps your " + kept + "."
	}
	lines = append(lines, wrapped(st.strong, begins, w)...)
	return append(lines, wrapped(st.subtle, "Talk that became no task and no note stays in this one.", w)...)
}

// deskKeeps is what a new desk has of the ones before it, in words that follow "your";
// "" for nothing attn knows of.
func (m Model) deskKeeps() string {
	open := 0
	for _, r := range m.tasks.list {
		for _, t := range r.Tasks {
			if t.Phase != model.TaskEnded {
				open++
			}
		}
	}
	var kept []string
	if open > 0 {
		kept = append(kept, countOf(open, "open task"))
	}
	if mem := m.chief.Memory; mem != nil && mem.Notes > 0 {
		kept = append(kept, countOf(mem.Notes, "note"))
	}
	return strings.Join(kept, " and ")
}

const (
	// deskSpan is the column of an earlier desk's days, and deskDay that of the one
	// it began, on a page whose words have less than narrowDesk.
	deskSpan, deskDay, narrowDesk = 17, 8, 40
)

// pastDeskRow is an earlier desk, w wide: the days it ran, or the minute it began where
// that was one, and the last thing you asked there.
func (m Model) pastDeskRow(d model.ChiefDeskPast, w int, selected bool) string {
	st := m.pal.styles()
	const day = "Jan 2"
	began, ended, column := d.BeganAt.Local(), d.EndedAt.Local(), deskSpan
	ran := began.Format(day + " 15:04")
	if !d.EndedAt.IsZero() && began.Format(day) != ended.Format(day) {
		ran = began.Format(day) + " – " + ended.Format(day)
	}
	if w < narrowDesk {
		ran, column = began.Format(day), deskDay
	}
	words, style := quoted(d.Asked, max(w-column, 1)), st.text
	if d.Asked == "" {
		words, style = "you asked nothing there", st.subtle
	}
	if selected {
		style = st.strongBold
	}
	line := ansi.Truncate(st.subtle.Render(fit(ran, column))+style.Render(words), w, "…")
	if selected {
		return withBg(fit(line, w), w, m.pal.selected)
	}
	return line
}

// deskRows are the Runtime box's whole rows for the desk: the command that opens it, on
// a roomy page; the build that started it, where it isn't attn's own any more; a reload
// that waits; and the last one, where it didn't go well.
func (m Model) deskRows(roomy bool) []cell {
	st := m.pal.styles()
	var rows []cell
	add := func(label, value string) { rows = append(rows, cell{label: label, value: st.text.Render(value)}) }
	switch {
	case !roomy:
	case m.chief.Running:
		add("attach", "attn attach chief")
	case m.deskProblem() == "":
		add("open", "attn chief")
	}
	l := m.chief.Lifecycle
	if l == nil {
		return rows
	}
	if roomy && !l.BuildCurrent {
		add("build", m.buildWords(*l))
	}
	if r := l.Reload.Waiting; r != nil {
		add("reload", reloadWaitWords(*r))
	}
	if r := l.Reload.Last; r != nil && (r.State == model.OperationFailed || r.State == model.OperationSkipped) {
		add("reloaded", m.lastReloadWords(*r))
	}
	return rows
}

// noDeskBox is the Runtime box while there is no desk to say more of.
func (m Model) noDeskBox(w int) []string {
	inner := max(w-4, 1)
	return m.runtimeFrame([]string{
		m.runtimeCell(cell{label: "harness", value: m.pal.styles().text.Render(m.harnessName(cmp.Or(m.chief.Harness, model.HarnessClaude)))}, inner),
		m.runtimeCell(cell{label: "folder", value: m.pathText(m.chief.Home, m.homeDir), tail: true}, inner),
	}, w)
}

// newsID is a task's or an agent's id in what attn tells the chief, which its title
// beside it says better.
var newsID = regexp.MustCompile(`\bt-[0-9a-f]{12} | \(agent a-[0-9a-f]{12}\)`)

// deskNews is what attn told the chief at its prompt, without the ids; false where the
// prompt was yours.
func deskNews(prompt string) (string, bool) {
	news, ok := strings.CutPrefix(prompt, model.WakePrefix)
	if !ok {
		return "", false
	}
	return newsID.ReplaceAllString(news, ""), true
}

// deskState is the desk's state in words: its state and reason as an agent's
// view says them, while it runs or it needs you (its last resume failed, Claude
// crashed); else that it's stopped or never ran.
func (m Model) deskState(c model.Chief) string {
	d := c.Desk
	switch {
	case d != nil && (c.Running || d.State == model.StateNeedsYou):
		return m.statusStyle(d.Display.Token).Render(d.Display.Glyph+" "+d.Display.Label) +
			lipgloss.NewStyle().Foreground(m.pal.token(d.Display.Token)).Render(reasonText(*d))
	case c.Running:
		return "starting: Claude hasn't listed it yet"
	case d != nil:
		return "not running: its conversation is kept, and the desk resumes it"
	}
	return "never started"
}

// buildWords is the build that started the desk and whether it is attn's:
// "v0.9.0 · attn's", "v0.8.0 · tools current" where its attn mcp relays
// attn's tools, "v0.8.0 · attn is v0.9.0 now", or that attn can't tell (it
// reloads once it can).
func (m Model) buildWords(l model.ChiefLifecycle) string {
	switch {
	case l.Build == "":
		return "unknown: attn reloads the desk once it can"
	case l.BuildCurrent:
		return l.Build + " · attn's"
	case l.ToolsCurrent:
		return l.Build + " · tools current"
	case m.status.Daemon.Version != "":
		return l.Build + " · attn is " + m.status.Daemon.Version + " now"
	}
	return l.Build + " · not attn's"
}

// reloadWaitWords describes a pending reload: what it reloads onto, its
// other causes, then what it waits for, or that attn restarts the desk now.
func reloadWaitWords(r model.ReloadWaiting) string {
	var parts []string
	if onto := model.ReloadOnto(r.Causes, r.Build, r.Claude); onto != "" {
		parts = append(parts, "onto "+onto)
	}
	for _, c := range r.Causes {
		if c == model.ReloadPrompt || c == model.ReloadRecipe {
			parts = append(parts, c.Reason())
		}
	}
	if r.State == model.OperationStarting {
		return strings.Join(append(parts, "restarting the desk now"), " · ")
	}
	return strings.Join(append(parts, "waits for "+orDash(r.Waits)), " · ")
}

// lastReloadWords describes the last reload: how long ago, why, and how it
// went.
func (m Model) lastReloadWords(r model.ReloadLast) string {
	went := "done"
	switch r.State {
	case model.OperationFailed:
		went = "failed: " + r.Why
	case model.OperationSkipped:
		went = "called off: " + r.Why
	case model.OperationTyping, model.OperationSent, model.OperationDelivered, model.OperationUnconfirmed, model.OperationStarting,
		model.OperationStarted, model.OperationWaiting, model.OperationSaving, model.OperationEnding:
	}
	return model.FormatSince(m.now.Sub(r.At)) + " ago · " + model.ReloadReasons(r.Causes) + " · " + went
}

// newDeskWords describes a requested new desk: what it waits for, or why it
// didn't start.
func newDeskWords(nd model.ChiefNewDesk) string {
	if nd.Failed != "" {
		return "didn't begin: " + nd.Failed
	}
	return "begins once this one ends its turn: waits for " + orDash(nd.Waits)
}
