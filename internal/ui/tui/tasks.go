package tui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// What you asked the chief of staff for (docs/ui.md, Chief): your requests in your
// words, each with the tasks it became, which the chief's view shows as cards
// (cards.go). One level in are a task's page (taskview.go) and the desk itself
// (chief.go).
//
// The board's refresh reads the tasks while the view shows, or an agent the chief
// started is open.

// tasksView is what you asked for, kept for the board's run: the requests as last
// read, the newest first, the chief's limits, whether they were read, why the
// last read failed, and whether this daemon has none to serve.
type tasksView struct {
	list   []model.TaskRequest
	limits model.TaskLimits
	have   bool
	err    string
	older  bool
}

type tasksMsg struct {
	tasks model.Tasks
	err   error
}

// readsTasks reports whether a fetch reads the tasks: the chief's view shows them,
// and the Overview of an agent the chief started names its request.
func (m Model) readsTasks() bool {
	a, ok := m.openAgentNow()
	return m.chiefOpen && !m.mem.open || ok && a.Task != ""
}

func fetchTasks(ctx context.Context, api API) *tasksMsg {
	t, err := api.Tasks(ctx)
	return &tasksMsg{tasks: t, err: err}
}

// takeTasks takes in a read of the tasks; one that failed leaves what was read
// before, and a daemon that serves none has none.
func (m *Model) takeTasks(msg *tasksMsg) {
	if msg == nil {
		return
	}
	switch {
	case msg.err == nil:
		m.tasks.list, m.tasks.limits = cleanRequests(msg.tasks.Requests), msg.tasks.Limits
		m.tasks.have, m.tasks.err, m.tasks.older = true, "", false
	case notServed(msg.err):
		m.tasks.list, m.tasks.have, m.tasks.err, m.tasks.older = nil, false, "", true
	default:
		m.tasks.err = cleanErr(msg.err)
	}
	if t := m.callingOff; t != nil {
		if now, ok := m.taskNamed(t.ID); ok && now.Phase != model.TaskQueued {
			m.callingOff = nil
			m.addToast(toastInfo, quote(now.Title)+" is no longer queued: it is "+taskDisplay(now).Label)
		}
	}
}

// notServed reports whether err is the daemon's that it has no such thing.
func notServed(err error) bool {
	apiErr, ok := errors.AsType[*client.APIError](err)
	return ok && apiErr.Status == http.StatusNotFound
}

// taskNeedsYou reports whether t's agent needs you.
func taskNeedsYou(t model.Task) bool {
	return t.Phase == model.TaskStarted && t.Agent != nil && t.Agent.State == model.StateNeedsYou
}

// cleanRequests cleans every string in rs.
func cleanRequests(rs []model.TaskRequest) []model.TaskRequest {
	out := make([]model.TaskRequest, len(rs))
	for i, r := range rs {
		out[i] = cleanRequest(r)
	}
	return out
}

func cleanRequest(r model.TaskRequest) model.TaskRequest {
	r.ID, r.Text = clean(r.ID), oneParagraph(clean(r.Text))
	tasks := make([]model.Task, len(r.Tasks))
	for i, t := range r.Tasks {
		tasks[i] = cleanTask(t)
	}
	r.Tasks = tasks
	return r
}

func cleanTask(t model.Task) model.Task {
	t.ID, t.Title, t.DoneWhen, t.Folder, t.Harness, t.Model = clean(t.ID), clean(t.Title), clean(t.DoneWhen), clean(t.Folder), clean(t.Harness), clean(t.Model)
	t.After, t.Waits, t.Why, t.Outcome = clean(t.After), clean(t.Waits), clean(t.Why), clean(t.Outcome)
	t.Phase, t.Ended = model.TaskPhase(clean(string(t.Phase))), model.TaskEnd(clean(string(t.Ended)))
	t.Checked, t.Unchecked = clean(t.Checked), clean(t.Unchecked)
	steps := make([]model.TaskStep, len(t.Steps))
	for i, s := range t.Steps {
		steps[i] = model.TaskStep{Text: clean(s.Text), State: s.State}
	}
	t.Steps = steps
	t.Stands, t.NextStep, t.Needs, t.RunID = clean(t.Stands), clean(t.NextStep), clean(t.Needs), clean(t.RunID)
	if t.Agent != nil {
		a := cleanAgent(*t.Agent)
		t.Agent = &a
	}
	return t
}

// ── What is selected ────────────────────────────────────────────────────

// taskHere is the task the keys act on: the one whose page is open, or the one
// on the card shown.
func (m Model) taskHere() (model.Task, bool) {
	switch {
	case !m.chiefOpen || m.mem.open:
	case m.chiefIn == chiefTask:
		t, _, ok := m.taskShown()
		return t, ok
	case m.chiefIn == chiefCards:
		if c, ok := m.cardSelected(); ok && c.task != nil {
			return *c.task, true
		}
	}
	return model.Task{}, false
}

// taskAgent is the agent that has the task the keys act on.
func (m Model) taskAgent() (model.Agent, bool) {
	t, _ := m.taskHere()
	if t.Agent == nil {
		return model.Agent{}, false
	}
	return *t.Agent, true
}

// taskAgents are the agents that have the tasks, in the cards' order.
func (m Model) taskAgents() []model.Agent {
	var out []model.Agent
	for _, c := range m.cards() {
		if c.task != nil && c.task.Agent != nil {
			out = append(out, *c.task.Agent)
		}
	}
	return out
}

// taskNamed is task id as last read with the others.
func (m Model) taskNamed(id string) (model.Task, bool) {
	r, ok := m.requestOf(id)
	if !ok {
		return model.Task{}, false
	}
	i := slices.IndexFunc(r.Tasks, func(t model.Task) bool { return t.ID == id })
	return r.Tasks[i], true
}

// requestOf is the request that task id belongs to, as last read.
func (m Model) requestOf(id string) (model.TaskRequest, bool) {
	i := slices.IndexFunc(m.tasks.list, func(r model.TaskRequest) bool {
		return slices.ContainsFunc(r.Tasks, func(t model.Task) bool { return t.ID == id })
	})
	if id == "" || i < 0 {
		return model.TaskRequest{}, false
	}
	return m.tasks.list[i], true
}

// ── Its keys ────────────────────────────────────────────────────────────

// hasAgent reports whether t has an agent to go to: one on the board or archived, or
// one that starts and has a run already.
func hasAgent(t model.Task) bool { return t.Agent != nil || t.RunID != "" }

// goToTask goes to the agent of the task here, as Enter does on the board; one that
// has ended opens in its own view.
func (m Model) goToTask() (tea.Model, tea.Cmd) {
	t, ok := m.taskHere()
	a, has := m.taskAgent()
	switch {
	case !ok:
		return m, nil
	case !has && t.RunID != "":
		return m.enter(taskRun(t))
	case !has:
		m.addToast(toastInfo, quote(t.Title)+" "+noAgentWords(t))
		return m, nil
	case !live(a):
		return m.openAgent(a, tabOverview)
	case m.readsInstead(a):
		return m.showTranscript(a)
	}
	return m.enter(a)
}

// taskRun stands for the agent of t, which is starting: its run, which opens before
// the harness has listed it, as the desk's does (deskOf).
func taskRun(t model.Task) model.Agent {
	return model.Agent{ID: t.RunID, Title: t.Title, Runtime: model.RuntimeTmux, RunID: t.RunID, Cwd: t.Folder, Harness: t.Harness, Activity: model.ActivityUnknown}
}

// startingWords is what t, which is starting, waits for.
func (m Model) startingWords(t model.Task) string { return cmp.Or(t.Unseen(m.now), notOnBoard) }

// noAgentWords says why t has no agent to go to, in words that follow its title.
func noAgentWords(t model.Task) string {
	switch t.Phase {
	case model.TaskQueued, model.TaskStarting:
		return "has no agent yet"
	case model.TaskEnded:
		return "never had an agent"
	case model.TaskStarted:
	}
	return "has an agent attn no longer knows"
}

// goHint is the status bar's word for Enter on a, a task's agent (goToTask).
func (m Model) goHint(a model.Agent) string {
	if !live(a) {
		return "its agent →"
	}
	return m.enterHint(a)
}

// taskOffedMsg is the daemon's answer to calling t off.
type taskOffedMsg struct {
	task model.Task
	err  error
}

// callOffTask is X on the task here: a queued one asks whether to call it off, and
// the agent of one that has it is dropped, as X does on the board.
func (m Model) callOffTask() (tea.Model, tea.Cmd) {
	t, ok := m.taskHere()
	switch {
	case !ok:
		return m, nil
	case t.Phase == model.TaskQueued:
		m.callingOff = &t
		return m, nil
	case t.Phase == model.TaskStarting:
		words := " is starting: it can be dropped once its agent is on the board"
		if opens := m.keys.says(keys.OpenChiefItem, "opens it, to end it there"); t.Unseen(m.now) != "" && opens != "" {
			words = " hasn't opened yet: " + opens
		}
		m.addToast(toastInfo, quote(t.Title)+words)
		return m, nil
	}
	return m.onActionKey(model.ActionDrop)
}

// offHint is the status bar's word for X on t, "" where it does nothing.
func (m Model) offHint(t model.Task) string {
	if t.Phase == model.TaskQueued {
		return "call off"
	}
	if t.Agent == nil {
		return ""
	}
	for _, act := range m.actions {
		if act.Name == model.ActionDrop && usable(act) && slices.Contains(t.Agent.Actions, act.Name) {
			return strings.ToLower(act.Label)
		}
	}
	return ""
}

func (m Model) onCallingOffKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "y", "enter":
		if m.tooSmall() {
			return m, nil
		}
		t := *m.callingOff
		m.callingOff = nil
		return m, m.callOff(t)
	case "n", "q", keys.Esc:
		m.callingOff = nil
	}
	return m, nil
}

func (m Model) callOff(t model.Task) tea.Cmd {
	ctx, api := m.ctx, m.api
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		_, err := api.CancelTask(ctx, t.ID)
		return taskOffedMsg{task: t, err: err}
	}
}

// onTaskOffed says what became of calling a task off; the fetch brings the view up
// to date.
func (m Model) onTaskOffed(msg taskOffedMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		m.addToast(toastErr, "Couldn't call off "+quote(msg.task.Title)+": "+cleanErr(msg.err))
	} else {
		m.addToast(toastOK, quote(msg.task.Title)+" → called off")
	}
	return m, m.requestFetch()
}

// callOffBox asks whether to call off t, and says what that holds up.
func (m Model) callOffBox(t model.Task) string {
	k := m.kit(popSmall, 0)
	out := pop{width: popSmall, title: "Call off " + quote(t.Title) + "?", leave: "keep it", primary: popKey{cap: "enter", label: "call it off"},
		body: k.para("No agent has started on it, and none will.")}
	for _, r := range m.tasks.list {
		for _, after := range r.Tasks {
			if after.After == t.ID && after.Phase == model.TaskQueued {
				out.body = append(out.body, k.para(quote(after.Title)+" comes after it, and won't start by itself then.")...)
			}
		}
	}
	return m.popup(out)
}

// chiefItems is the palette's rows for what only the chief's view does, while it
// shows.
func (m Model) chiefItems() []paletteItem {
	if !m.chiefOpen || m.mem.open || m.open.id != "" {
		return nil
	}
	var items []paletteItem
	if t, ok := m.taskHere(); ok && m.chiefIn == chiefCards {
		it := newItem(kindAction, keys.OpenTask, "The task's page", keys.OpenTask, actionSynonyms[keys.OpenTask])
		it.detail = quote(t.Title)
		items = append(items, it)
	}
	if t, ok := m.taskHere(); ok && t.Phase == model.TaskQueued {
		items = append(items, newItem(kindAction, keys.CallOffTask, "Call off "+quote(t.Title), keys.CallOffTask, actionSynonyms[keys.CallOffTask]))
	}
	if m.chiefIn == chiefCards {
		it := newItem(kindAction, deskRow, "The chief's desk itself", keys.Details, actionSynonyms[keys.Chief], "earlier", "details", "memory", "build")
		it.detail = "how it is, and its earlier desks"
		items = append(items, it)
	}
	return items
}

// ── What a task's line says ─────────────────────────────────────────────

const (
	glyphNotYet = "○"
	labelHeld   = "on hold"
	// notOnBoard and agentGone are of a task whose agent attn can't show: yet, and
	// any more.
	notOnBoard = "its agent isn't on the board yet"
	agentGone  = "attn no longer knows its agent"
)

// taskDisplay is how t's state shows: its agent's, as the board has it, once it has
// one; before and after, its own.
func taskDisplay(t model.Task) model.Display {
	switch t.Phase {
	case model.TaskQueued:
		if t.Held {
			return model.Display{Glyph: glyphNotYet, Label: labelHeld, Token: model.TokenWaiting}
		}
		return model.Display{Glyph: glyphNotYet, Label: "queued", Token: model.TokenWaiting}
	case model.TaskStarting:
		return model.Display{Glyph: glyphNotYet, Label: "starting", Token: model.TokenRunning}
	case model.TaskEnded:
		switch t.Ended {
		case model.TaskDone:
			return model.DisplayFor(model.StateDone, "")
		case model.TaskDropped:
			return model.DisplayFor(model.StateDropped, "")
		case model.TaskCanceled:
			return model.Display{Glyph: model.GlyphDropped, Label: "called off", Token: model.TokenDropped}
		case model.TaskFailed:
			return model.Display{Glyph: model.GlyphError, Label: "failed", Token: model.TokenNeedsError}
		}
		return model.DisplayFor(model.StateEnded, "")
	case model.TaskStarted:
		if t.Agent != nil {
			return t.Agent.Display
		}
	}
	return model.DisplayFor(model.StateUnknown, "")
}

// taskNow is what t's line says after its state: what it waits for, what it needs
// from you, where it stands, or what came of it.
func (m Model) taskNow(t model.Task) string {
	subtle := m.pal.styles().subtle
	a := t.Agent
	switch {
	case t.Phase == model.TaskQueued:
		return subtle.Render(waitsWords(t))
	case t.Phase == model.TaskStarting:
		return subtle.Render(m.startingWords(t))
	case t.Phase == model.TaskEnded:
		return subtle.Render(endWords(t))
	case a == nil:
		return subtle.Render(agentGone)
	}
	_, detail := subagentsOf(*a)
	switch {
	case taskNeedsYou(t) && a.Because == model.BecauseTurnDone:
		return fg(m.pal.token(a.Display.Token)).Render(cmp.Or(t.Needs, t.Stands, detail))
	case taskNeedsYou(t):
		return fg(m.pal.token(a.Display.Token)).Render(detail)
	case a.State == model.StateRunning:
		return m.pal.styles().text.Render(cmp.Or(t.Stands, detail))
	}
	return subtle.Render(detail)
}

// endWords is what came of t, which has ended, or why it failed.
func endWords(t model.Task) string {
	if t.Ended == model.TaskFailed {
		return cmp.Or(t.Why, t.Outcome)
	}
	return cmp.Or(t.Outcome, t.Why)
}

// forAPlace is what begins the daemon's words for a task that waits for a place;
// the box's foot has the rest of them.
const forAPlace = "a place"

// waitsForPlace reports whether t waits for one of the chief's agents to end.
func waitsForPlace(t model.Task) bool {
	what, _, _ := strings.Cut(t.Waits, ":")
	return t.Phase == model.TaskQueued && !t.Held && what == forAPlace
}

// waitsWords is what t, queued, waits for, in words that follow its state.
func waitsWords(t model.Task) string {
	switch {
	case waitsForPlace(t):
		return "for " + forAPlace
	case t.Held && t.Waits == "":
		return "the task before it ended without being done"
	}
	return t.Waits
}

// taskSince is since when t is in its state.
func taskSince(t model.Task) time.Time {
	switch {
	case t.Phase == model.TaskEnded:
		return t.EndedAt
	case t.Phase == model.TaskStarted && t.Agent != nil:
		return t.Agent.Since
	case t.Phase == model.TaskStarted, t.Phase == model.TaskStarting && !t.StartedAt.IsZero():
		return t.StartedAt
	}
	return t.CreatedAt
}

var subagentCount = regexp.MustCompile(`^(\d+) subagents?( running)?$`)

// subagentsOf is how many sub-agents a's card says it has running, and what its card
// says besides. A card says so once a's turn is over and they go on.
func subagentsOf(a model.Agent) (n int, detail string) {
	if !live(a) {
		return 0, a.Detail
	}
	var rest []string
	for p := range strings.SplitSeq(a.Detail, " · ") {
		if of := subagentCount.FindStringSubmatch(p); of != nil {
			n, _ = strconv.Atoi(of[1])
			continue
		}
		rest = append(rest, p)
	}
	if n == 0 {
		for p := range strings.SplitSeq(strings.TrimPrefix(a.Busy, "has "), " · ") {
			if of := subagentCount.FindStringSubmatch(p); of != nil {
				n, _ = strconv.Atoi(of[1])
			}
		}
	}
	return n, strings.Join(rest, " · ")
}

// ── Drawing it ──────────────────────────────────────────────────────────

// unreadRequest is in place of your words where attn has none.
const unreadRequest = "attn couldn't read what you asked"

// quoted is s in quotes, both kept where it is cut to w cells.
func quoted(s string, w int) string { return "“" + ansi.Truncate(s, max(w-2, 0), "…") + "”" }

// footLines is what goes under the list, w wide: that it couldn't be read just now;
// that its proposals couldn't be, or one was refused past a cap today; why the chief
// starts no more, while that holds a task up; what news of the tasks
// waits for, which the chief wasn't told yet; and why there is no desk, where attn
// can't start one.
func (m Model) footLines(w int) []string {
	if len(m.cards()) == 0 {
		return nil
	}
	st, l := m.pal.styles(), m.tasks.limits
	var out []string
	if m.tasks.err != "" {
		out = append(out, wrapped(st.stuck, "attn couldn't read the tasks just now: "+m.tasks.err+"; they show as last read", w)...)
	}
	if m.proposals.err != "" {
		out = append(out, wrapped(st.stuck, "the chief's proposals can't be read: "+m.proposals.err, w)...)
	}
	if p := m.chief.Proposals; p != nil && p.Capped != nil {
		out = append(out, wrapped(st.stuck, "The chief was refused past a cap at "+p.Capped.At.Local().Format("15:04")+": "+clean(p.Capped.Why), w)...)
	}
	if m.awaitsPlace() {
		out = append(out, wrapped(st.subtle, fmt.Sprintf("%d of %d agents at work: the next task starts as one ends", l.Agents, l.MaxAgents), w)...)
	}
	if l.MaxADay > 0 && l.Today >= l.MaxADay {
		out = append(out, wrapped(st.subtle, fmt.Sprintf("%d of %d tasks started today: the chief starts no more until tomorrow", l.Today, l.MaxADay), w)...)
	}
	if n := m.chief.News; n != nil && n.Waits != "" {
		var what []string
		if n.Answers > 0 {
			what = append(what, "your "+plural(n.Answers, "answer", "answers"))
		}
		if n.Tasks > 0 {
			what = append(what, "the news of "+countOf(n.Tasks, "task"))
		}
		out = append(out, wrapped(st.subtle, "The chief hasn't heard "+strings.Join(what, " or ")+" yet: it waits for "+n.Waits, w)...)
	}
	if why := m.noDesk(); why != "" {
		out = append(out, wrapped(st.stuck, why, w)...)
	}
	return out
}

func (m Model) awaitsPlace() bool {
	return slices.ContainsFunc(m.tasks.list, func(r model.TaskRequest) bool { return slices.ContainsFunc(r.Tasks, waitsForPlace) })
}

// noDesk says why no desk runs and attn starts none; "" where one does, or could.
func (m Model) noDesk() string {
	switch {
	case m.chief.Running:
	case m.chief.Off:
		return "The chief is off: config.yaml says chief: off."
	case m.chief.CantStart != "":
		return "attn can't start the chief's desk now: " + m.chief.CantStart
	}
	return ""
}

// nothingAsked is in place of the cards where there are none, w wide: that it is being
// read, or why it can't be, or how to begin.
func (m Model) nothingAsked(w int) []string {
	st := m.pal.styles()
	switch {
	case m.tasks.older:
		return wrapped(st.stuck, "This daemon runs an attn from before the chief's tasks: attn daemon restart runs this one.", w)
	case m.tasks.err != "":
		return wrapped(st.stuck, "attn couldn't read what you asked for: "+m.tasks.err, w)
	case !m.tasks.have:
		return wrapped(st.faint, "reading what you asked for…", w)
	}
	if why := m.noDesk(); why != "" {
		return append(wrapped(st.text, "Nothing asked yet.", w), wrapped(st.stuck, why, w)...)
	}
	opens := m.keys.cap(keys.Chief)
	switch {
	case opens == "":
		opens = "attn chief, in any terminal, opens the chief of staff's desk"
	case m.chief.Running:
		opens += " opens the chief of staff's desk"
	default:
		opens += " starts the chief of staff's desk"
	}
	return slices.Concat(wrapped(st.text, "Nothing asked yet. "+opens+": ask it for something.", w),
		wrapped(st.subtle, "“Fix the flaky import test, and look into the memory leak” becomes two tasks here, each with an agent of its own.", w))
}

// taskKeys are the keys that act on t, its page's among them but there.
func (m Model) taskKeys(t model.Task) []string {
	const page = "its page →"
	var pairs []string
	in := m.chiefIn == chiefCards
	switch {
	case t.Agent != nil:
		pairs = m.keys.pair(keys.OpenChiefItem, m.goHint(*t.Agent))
	case hasAgent(t):
		pairs = m.keys.pair(keys.OpenChiefItem, m.enterHint(taskRun(t)))
	case in:
		pairs = m.keys.pair(keys.OpenChiefItem, page)
	}
	if in && hasAgent(t) {
		pairs = append(pairs, m.keys.pair(keys.OpenTask, page)...)
	}
	if hint := m.offHint(t); hint != "" {
		pairs = append(pairs, m.keys.pair(keys.CallOffTask, hint)...)
	}
	return pairs
}

// ── The mouse ───────────────────────────────────────────────────────────
