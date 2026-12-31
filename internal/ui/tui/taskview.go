package tui

import (
	"cmp"
	"context"
	"fmt"
	"image/color"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// A task's page (docs/ui.md, Chief), one level into the chief's view: one column, as
// an agent's Overview is, drawn with its parts (overview.go). What you asked, the
// task's state, what it needs from you, where it stands, what runs under it and what
// the chief told its agent, over a box with where and on what it runs. Its state and
// its agent's words come with the tasks; the rest is read as the page opens, then by
// each refresh of the board while it shows.

// taskPage is the task's page open, none for "".
type taskPage struct {
	id     string
	have   bool
	detail model.TaskDetail
	err    string // why the last read failed
	work   []model.WorkItem
	scroll int
}

type taskMsg struct {
	id     string
	detail model.TaskDetail
	// work is what its agent runs in the background, nil where that can't be read or
	// the agent has ended.
	work *model.Work
	err  error
}

// readsTask is the task whose page a fetch reads, "" for none.
func (m Model) readsTask() string {
	if !m.chiefOpen || m.mem.open || m.chiefIn != chiefTask {
		return ""
	}
	return m.task.id
}

func fetchTask(ctx context.Context, api API, id string) *taskMsg {
	msg := &taskMsg{id: id}
	if msg.detail, msg.err = api.Task(ctx, id); msg.err != nil {
		return msg
	}
	if a := msg.detail.Task.Agent; a != nil && live(*a) {
		if w, err := api.Work(ctx, a.ID); err == nil {
			msg.work = &w
		}
	}
	return msg
}

// openTask opens t's page.
func (m Model) openTask(t model.Task) (tea.Model, tea.Cmd) {
	m.chiefIn, m.task = chiefTask, taskPage{id: t.ID}
	return m, m.requestFetch()
}

// takeTask takes in a read of the task whose page is open; one that failed leaves
// what was read before.
func (m *Model) takeTask(msg *taskMsg) {
	if msg == nil || msg.id != m.task.id {
		return
	}
	if msg.err != nil {
		m.task.err = cleanErr(msg.err)
		return
	}
	m.task.detail, m.task.have, m.task.err, m.task.work = cleanTaskDetail(msg.detail), true, "", nil
	if msg.work != nil {
		m.task.work = cleanWork(*msg.work).Items
	}
	m.task.scroll = min(m.task.scroll, m.maxTaskScroll())
}

// cleanTaskDetail cleans every string in d, keeping the lines of what the chief said.
func cleanTaskDetail(d model.TaskDetail) model.TaskDetail {
	d.Task, d.Request = cleanTask(d.Task), cleanRequest(d.Request)
	d.Brief, _ = textutil.Text(d.Brief, 0)
	d.Prompt = "" // not shown: the brief, in attn's own words
	messages := make([]model.TaskMessage, len(d.Messages))
	for i, msg := range d.Messages {
		text, _ := textutil.Text(msg.Text, 0)
		messages[i] = model.TaskMessage{At: msg.At, Text: text, Failed: clean(msg.Failed)}
	}
	d.Messages = messages
	return d
}

// taskShown is the task whose page is open and its request: as last read with the
// others, or as the page read them once they are there no more.
func (m Model) taskShown() (model.Task, model.TaskRequest, bool) {
	if r, ok := m.requestOf(m.task.id); ok {
		t, _ := m.taskNamed(m.task.id)
		return t, r, true
	}
	return m.task.detail.Task, m.task.detail.Request, m.task.have
}

// onTaskKey handles a key on a task's page: Esc and back go to the cards, Enter to its
// agent, the moving keys scroll it; the rest are the chief's (its task's among them)
// and shared keys.
func (m Model) onTaskKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	if k == keys.Esc {
		m.chiefUp()
		return m, nil
	}
	switch name := m.keys.in(model.KeyViewChief, k); name {
	case keys.Back:
		m.chiefUp()
	case keys.MoveDown, keys.MoveUp, keys.PageDown, keys.PageUp, keys.FirstInChief, keys.Last:
		if name == keys.FirstInChief {
			name = keys.First
		}
		m.task.scroll = movedRow(name, m.task.scroll, m.maxTaskScroll()+1, max(m.taskRoom()-2, 1))
	case keys.OpenChiefItem:
		return m.goToTask()
	case keys.OpenTask, keys.AnswerChief, keys.Details, keys.AcceptProposal, keys.DeclineProposal:
	default:
		return m.onChiefSharedKey(name)
	}
	return m, nil
}

// taskBody is the task's page, w×h.
func (m Model) taskBody(w, h int) string {
	t, r, ok := m.taskShown()
	if !ok {
		why := "loading the task…"
		if m.task.err != "" {
			why = "can't show the task: " + m.task.err
		}
		return "\n" + lipgloss.PlaceHorizontal(w, lipgloss.Center, m.pal.styles().faint.Render(ansi.Truncate(why, w, "…")))
	}
	page, pinned := m.taskLines(t, r, w, h)
	return strings.Join(m.overPinned(page, pinned, h, m.task.scroll), "\n")
}

// taskLines is t's page, w×h: the lines that scroll, and those kept in view under
// them.
func (m Model) taskLines(t model.Task, r model.TaskRequest, w, h int) (page, pinned []string) {
	if m.narrow() {
		return m.narrowTask(t, r, w), nil
	}
	parts, _ := m.taskParts(t, min(max(w-partSides(w)-1, 1), partText))
	for i := range parts {
		parts[i].wide = true
	}
	return m.pageLines(m.taskHead(t, r, w), parts, m.taskBox(t, w), w, h)
}

// taskRoom is how many of the page's rows scroll.
func (m Model) taskRoom() int {
	w, h := m.bodySize()
	if t, r, ok := m.taskShown(); ok {
		_, pinned := m.taskLines(t, r, w, h)
		h -= len(pinned)
	}
	return h
}

// maxTaskScroll is the furthest the page scrolls: until its end shows.
func (m Model) maxTaskScroll() int {
	t, r, ok := m.taskShown()
	if !ok {
		return 0
	}
	w, h := m.bodySize()
	page, pinned := m.taskLines(t, r, w, h)
	return max(len(page)-(h-len(pinned)), 0)
}

// taskHead is what you asked, in your words, then t's state, why and for how long, and
// a blank line.
func (m Model) taskHead(t model.Task, r model.TaskRequest, w int) []string {
	st := m.pal.styles()
	style, words, room := st.strongBold, "“"+r.Text+"”", min(max(w-partSides(w)-1, 1), partText)
	header := func(c color.Color, label string) string { return partHeader(c, label) + spaces(partBar+1) }
	if r.Text == "" {
		style, words = st.subtle, unreadRequest
	}
	asked := wrapped(style, words, room)
	if m.zen() {
		asked = cutLines(asked, room, 2, style.Render("…”"))
	}
	var lines []string
	for i, l := range asked {
		label := ""
		if i == 0 {
			label = "you asked"
		}
		l = header(m.pal.cyan, label) + l
		if i == 0 && w >= whenWidth && !r.At.IsZero() {
			l = spread(l, st.subtle.Render(model.FormatSince(m.now.Sub(r.At))+" ago")+" ", w)
		}
		lines = append(lines, l)
	}
	return append(lines, header(m.pal.token(taskDisplay(t).Token), "state")+m.taskState(t, max(w-partMargin-partBar-1, 1)), "")
}

// taskState is t's state, why and for how long, in w cells.
func (m Model) taskState(t model.Task, w int) string {
	d, since := taskDisplay(t), ""
	if at := taskSince(t); !at.IsZero() {
		since = m.pal.styles().subtle.Render(" · " + model.FormatSince(m.now.Sub(at)))
	}
	state := m.statusStyle(d.Token).Render(d.Glyph+" "+d.Label) + m.stateWhy(t)
	return ansi.Truncate(state, max(w-lipgloss.Width(since), 1), "…") + since
}

// stateWhy follows t's state on its page: what it waits for, or its agent's reason.
func (m Model) stateWhy(t model.Task) string {
	st, why := m.pal.styles(), ""
	switch t.Phase {
	case model.TaskQueued:
		if why = waitsWords(t); waitsForPlace(t) {
			why = "for " + t.Waits
		}
	case model.TaskStarting:
		why = m.startingWords(t)
	case model.TaskStarted:
		if t.Agent != nil {
			return fg(m.pal.token(t.Agent.Display.Token)).Render(reasonText(*t.Agent))
		}
		why = agentGone
	case model.TaskEnded:
	}
	if why == "" {
		return ""
	}
	return st.subtle.Render(" · " + why)
}

// taskParts are the page's parts, their text w cells wide: what came of the task, what
// its agent needs from you, where it stands and its steps, what is next, when it is done,
// what runs under it, and what the chief told it. news is how many of the first are what
// came of it or what it needs.
func (m Model) taskParts(t model.Task, w int) (parts []part, news int) {
	st := m.pal.styles()
	add := func(label string, c color.Color, style lipgloss.Style, s string) {
		if s != "" {
			lines := wrapped(style, oneParagraph(s), w)
			if m.zen() {
				lines = cutLines(lines, w, m.partMost(), style.Render("…"))
			}
			parts = append(parts, part{label: label, color: c, lines: lines})
		}
	}
	add("why", m.pal.errored, st.text, t.Why)
	add("outcome", m.pal.strong, st.strong, t.Outcome)
	add("checked", m.pal.strong, st.text, t.Checked)
	add("unchecked", m.pal.stuck, st.text, t.Unchecked)
	if taskNeedsYou(t) {
		a := *t.Agent
		col := m.pal.token(a.Display.Token)
		label, what := needsText(a)
		if label == "" {
			label, what = "needs you", t.Needs
		}
		add(label, col, fg(col).Bold(true), what)
		does := "goes to it, to answer there"
		switch {
		case !live(a):
			does = "opens its agent's page"
		case m.readsInstead(a):
			does = "opens its transcript"
		}
		if where := m.keys.says(keys.OpenChiefItem, does); what != "" && where != "" {
			last := &parts[len(parts)-1]
			last.lines = append(last.lines, wrapped(st.subtle, where, w)...)
		}
	}
	news = len(parts)
	add("stands", m.pal.strong, st.strong, t.Stands)
	if len(t.Steps) > 0 {
		steps := m.stepsPart(t, w)
		parts = append(parts, part{label: "steps", color: m.pal.strong, lines: append([]string{m.progress(t, min(w, 40))}, steps.lines...)})
	}
	add("next", m.pal.strong, st.text, t.NextStep)
	add("done when", m.pal.strong, st.text, t.DoneWhen)
	if lines := m.underTask(t, w); len(lines) > 0 {
		parts = append(parts, part{label: "under it", color: m.pal.running, lines: lines})
	}
	return append(parts, m.toldParts(w)...), news
}

// underTask are the pieces of background work t's agent has going, a line each.
func (m Model) underTask(t model.Task, w int) []string {
	if t.Phase != model.TaskStarted || t.Agent == nil {
		return nil
	}
	lines := m.workLines(m.task.work, w)
	if n, _ := subagentsOf(*t.Agent); n > 0 && len(lines) == 0 {
		d := model.DisplayFor(model.StateRunning, "")
		return []string{m.statusStyle(d.Token).Render(d.Glyph) + " " + m.pal.styles().text.Render(countOf(n, "sub-agent"))}
	}
	if n, most := len(lines), m.partMost(); m.zen() && n > most+1 {
		return append(lines[:most], m.showsMore(n-most, "more"))
	}
	return lines
}

// toldParts are what the chief told the task's agent: its brief, then each message
// since, which says where the agent didn't take it.
func (m Model) toldParts(w int) []part {
	const chief = "the chief"
	st, d := m.pal.styles(), m.task.detail
	switch {
	case !m.task.have && m.task.err != "":
		return []part{{label: chief, color: m.pal.accent, lines: wrapped(st.subtle, "attn can't read what it said: "+m.task.err, w)}}
	case !m.task.have:
		return []part{{label: chief, color: m.pal.accent, lines: []string{st.faint.Render("reading what it said…")}}}
	}
	said := func(s string) []string {
		lines := m.prose(joined(s), w)
		if n, most := len(lines), m.partMost(); m.zen() && n > most+1 {
			kept := lines[:most]
			for len(kept) > 1 && kept[len(kept)-1] == "" {
				kept = kept[:len(kept)-1]
			}
			left := n - len(kept)
			return append(slices.Clone(kept), m.showsMore(left, "more "+plural(left, "line", "lines")))
		}
		return lines
	}
	var parts []part
	if d.Brief != "" {
		parts = append(parts, part{label: chief, color: m.pal.accent, lines: said(d.Brief), at: d.Task.StartedAt})
	}
	for _, msg := range d.Messages {
		lines := said(msg.Text)
		if msg.Failed != "" {
			lines = append(lines, wrapped(st.stuck, "it didn't get this: "+msg.Failed, w)...)
		}
		parts = append(parts, part{label: chief, color: m.pal.accent, lines: lines, at: msg.At})
	}
	return parts
}

// showsMore says that n things more are left out, and the key that shows them.
func (m Model) showsMore(n int, what string) string {
	text := fmt.Sprintf("… %d %s", n, what)
	if says := m.keys.says(keys.Zen, "shows more"); says != "" {
		text += " · " + says
	}
	return m.pal.styles().faint.Render(text)
}

// taskBox is where t runs and on what, in the Overview's frame, w wide: in two
// columns, or one.
func (m Model) taskBox(t model.Task, w int) []string {
	st, a := m.pal.styles(), t.Agent
	folder, harness, mdl, started := m.pathText(t.Folder, m.homeDir), t.Harness, t.Model, st.subtle.Render("not yet")
	if a != nil {
		folder, harness, mdl = m.folderText(*a), cmp.Or(a.Harness, harness), cmp.Or(a.Model, mdl)
	}
	on := m.harnessName(cmp.Or(harness, model.HarnessClaude))
	if a != nil && a.Version != "" {
		on += " " + a.Version
	}
	runs := st.subtle.Render("its default")
	if mdl != "" {
		runs = st.strongBold.Render(strings.TrimPrefix(mdl, "claude-"))
	}
	if !t.StartedAt.IsZero() {
		started = st.text.Render(model.FormatSince(m.now.Sub(t.StartedAt)) + " ago")
	} else if t.Phase == model.TaskEnded {
		started = st.subtle.Render("never")
	}
	cells := []cell{{label: "folder", value: folder, tail: true}, {label: "harness", value: st.text.Render(on)},
		{label: "started", value: started}, {label: "model", value: runs}}
	inner := max(w-4, 1)
	if w < twoColumns {
		lines := make([]string, 0, len(cells))
		for _, c := range cells {
			lines = append(lines, m.runtimeCell(c, inner))
		}
		return m.runtimeFrame(lines, w)
	}
	left := inner / 2
	return m.runtimeFrame([]string{
		fit(m.runtimeCell(cells[0], left), left) + m.runtimeCell(cells[1], inner-left),
		fit(m.runtimeCell(cells[2], left), left) + m.runtimeCell(cells[3], inner-left),
	}, w)
}

// taskPageKeys are the status bar's keys on a task's page.
func (m Model) taskPageKeys() []string {
	t, _, ok := m.taskShown()
	var pairs []string
	if ok {
		pairs = m.taskKeys(t)
	}
	pairs = append(pairs, keys.Esc, viewChief+" ←")
	if m.maxTaskScroll() > 0 {
		pairs = append(pairs, m.keys.moves(keys.MoveDown, keys.MoveUp)...)
	}
	return pairs
}
