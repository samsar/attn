package tui

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// The chief of staff: a Claude session attn hosts beside the board. ~ (and
// ` by default) shows it in the board's place, starting it if needed, as
// Enter does for an attn-hosted agent; ctrl+\ returns. While it waits on
// you unseen, its location-bar hint and the tab title say why (title.go).
// Its view, a top-level view beside the board, opened by its key (4 by
// default) or the palette's Chief, is what you asked it for (tasks.go), its
// proposals over that while any wait on you (proposals.go); Enter there goes to a
// task's agent, g opens its page (taskview.go), and d the desk's (deskview.go).

// chiefLevel is how far into the chief's view you are.
type chiefLevel int

const (
	chiefCards chiefLevel = iota // the cards (cards.go)
	chiefTask                    // a task's page
	chiefDesk                    // the desk's page
)

// chiefStartTimeout bounds asking the daemon for the desk: a resume reads
// your login shell (up to 5 s) and waits for Claude to list it (8 s). It
// must stay above the client's own bound.
const chiefStartTimeout = 25 * time.Second

// chiefNewRow is the palette's row that begins a new desk, and deskRow the one
// that opens the desk's page.
const chiefNewRow, deskRow = "chief_new", "chief_desk"

// chiefStartedMsg is the daemon's answer for the desk: running, or why not.
type chiefStartedMsg struct {
	chief model.Chief
	err   error
}

// onChief asks the daemon for the desk, which starts it if none runs, then
// shows it in the board's place as Enter does for an attn-hosted agent. One
// at a time with Enter, o, b, s and N.
func (m Model) onChief() (tea.Model, tea.Cmd) { return m.askChief(false) }

// askChief is onChief; fresh asks the daemon for a new desk instead of
// resuming the last.
func (m Model) askChief(fresh bool) (tea.Model, tea.Cmd) {
	if m.opening != nil {
		return m.stillOpening()
	}
	what := "Starting the chief"
	switch {
	case fresh:
		what = "Starting a new chief desk"
	case m.chief.Running:
		what = "Going to the chief"
	}
	ctx, api, env := m.ctx, m.api, m.environ()
	return m.begin(what, func() tea.Msg {
		asking, cancel := context.WithTimeout(ctx, chiefStartTimeout)
		defer cancel()
		ch, err := api.StartChief(asking, model.ChiefRequest{Env: env, New: fresh}, client.NewIdempotencyKey())
		return chiefStartedMsg{chief: ch, err: err}
	})
}

// newChiefItem is the palette row that starts a new desk, as attn chief
// --new does: the running one ends after its turn, then the new one starts.
func (m Model) newChiefItem() paletteItem {
	it := newItem(kindAction, chiefNewRow, "New chief desk", "", actionSynonyms[keys.Chief], "afresh", "again")
	it.detail = "a new conversation, as attn chief --new"
	if m.chief.Running {
		it.detail = "a new conversation once the one running ends its turn, as attn chief --new"
	}
	return it
}

// newDeskWaits is the toast for a new desk requested while one runs.
const newDeskWaits = "The chief's desk ends once its turn does; a new one begins then"

// onChiefStarted goes to the desk the daemon answered with, as Enter does
// for an attn-hosted agent, or says why it couldn't.
func (m Model) onChiefStarted(msg chiefStartedMsg) (tea.Model, tea.Cmd) {
	m.endOpening()
	if msg.err != nil {
		why := chiefRefused(msg.err)
		m.push(toast{text: why, kind: toastErr, at: m.now, elsewhere: elsewhere("Couldn't open the chief: its process", why, "attn chief, in a terminal,")})
		return m, nil
	}
	m.takeChief(msg.chief)
	if m.chief.NewDeskWaits() {
		m.addToast(toastInfo, newDeskWaits)
		return m, nil
	}
	desk, ok := deskOf(m.chief)
	if !ok {
		m.addToast(toastErr, "The chief didn't start: attn chief, in a terminal, says why")
		return m, nil
	}
	return m.enter(desk)
}

// chiefRefused says why the daemon didn't start the desk: its own words, or
// that the daemon predates the chief.
func chiefRefused(err error) string {
	if apiErr, ok := errors.AsType[*client.APIError](err); ok && apiErr.Status == http.StatusNotFound {
		return "This daemon is an attn from before the chief: attn daemon restart runs this one"
	}
	return "Couldn't open the chief: " + cleanErr(err)
}

// deskOf is the desk to open for c: its agent once the harness has listed
// its run; while it starts (including a resume, whose agent shows ended
// until Claude lists it), its run, which attn attach takes by id too.
func deskOf(c model.Chief) (model.Agent, bool) {
	switch {
	case !c.Running || c.Run == nil:
		return model.Agent{}, false
	case c.Desk != nil && c.Desk.RunID == c.Run.ID:
		return *c.Desk, true
	}
	return model.Agent{
		ID: c.Run.ID, Title: "the chief", Runtime: model.RuntimeTmux, RunID: c.Run.ID, Cwd: c.Run.Dir,
		Activity: model.ActivityUnknown,
	}, true
}

// takeChief takes in the chief as fetched, its earlier desks being those you can go
// back to; the desk's page stays on the one it was on.
func (m *Model) takeChief(c model.Chief) {
	was, _ := m.deskSelected()
	m.chief = cleanChief(c)
	m.chief.Desks = slices.DeleteFunc(m.chief.Desks, func(d model.ChiefDeskPast) bool { return !d.Resumable })
	if i := slices.IndexFunc(m.chief.Desks, func(d model.ChiefDeskPast) bool { return d.Agent == was.Agent }); i >= 0 {
		m.desk.row = i
	}
	m.desk.row = max(min(m.desk.row, len(m.chief.Desks)-1), 0)
}

// cleanChief cleans every string in c.
func cleanChief(c model.Chief) model.Chief {
	c.Harness, c.Home, c.Config, c.CantStart = clean(c.Harness), clean(c.Home), clean(c.Config), clean(c.CantStart)
	if c.Lifecycle != nil {
		l := cleanLifecycle(*c.Lifecycle)
		c.Lifecycle = &l
	}
	if c.Run != nil {
		r := *c.Run
		r.ID, r.Dir = clean(r.ID), clean(r.Dir)
		c.Run = &r
	}
	if c.Desk != nil {
		d := cleanAgent(*c.Desk)
		c.Desk = &d
	}
	desks := make([]model.ChiefDeskPast, len(c.Desks))
	for i, d := range c.Desks {
		d.Agent, d.Asked = clean(d.Agent), clean(d.Asked)
		desks[i] = d
	}
	c.Desks = desks
	says := make([]model.ChiefSays, len(c.Says))
	for i, l := range c.Says {
		l.Text, l.Why, l.Task, l.Choices = oneParagraph(clean(l.Text)), oneParagraph(clean(l.Why)), clean(l.Task), cleanAll(l.Choices)
		says[i] = l
	}
	c.Says = says
	if c.News != nil {
		c.News = &model.ChiefNews{Tasks: c.News.Tasks, Answers: c.News.Answers, Waits: clean(c.News.Waits), TypedSince: c.News.TypedSince}
	}
	return c
}

// chiefWhy says what the desk waits on you for: its reply, a question,
// your OK, that it stopped, or, for unknown reasons, just that it waits.
func chiefWhy(b model.Because) string {
	switch b {
	case model.BecauseTurnDone:
		return "chief replied"
	case model.BecauseQuestion:
		return "chief has a question"
	case model.BecauseApproval, model.BecauseDialog:
		return "chief needs your OK"
	case model.BecauseError, model.BecauseExited:
		return "chief stopped"
	}
	return "chief is waiting"
}

// chiefHasNews says that the chief has a line for you, which its view shows.
const chiefHasNews = "chief has news"

// chiefPrompt says that the chief hasn't heard of its agents for chiefPromptAfter,
// as something may be typed at its desk's prompt that you didn't send.
const (
	chiefPrompt      = "chief's prompt needs you"
	chiefPromptAfter = 5 * time.Minute
)

// chiefWord is what the chief has for you, "" for nothing: what its desk waits on
// you for, else that it has a line for you, else that its prompt holds up what
// attn has to tell it.
func (m Model) chiefWord() string {
	switch {
	case m.chief.WaitsOnYou():
		_, because := m.chief.Desk.Counted()
		return chiefWhy(because)
	case len(m.chief.Says) > 0:
		return chiefHasNews
	case m.chief.News != nil && m.chief.News.TypedSince != nil && m.now.Sub(*m.chief.News.TypedSince) >= chiefPromptAfter:
		return chiefPrompt
	}
	return ""
}

// chiefUnseen says that attn can't tell what the desk does.
const chiefUnseen = "can't see the chief"

// chiefHint is the chief's hint, first among the location bar's keys: its
// key and "chief", unless config.yaml says chief: off. The hint never
// lights up; what the desk waits for is the app bar's job (chiefWaits).
func (m Model) chiefHint() string {
	b, ok := m.keys.binding(keys.Chief)
	if !ok || !slices.Contains(b.Views, m.keyView()) || m.chief.Off {
		return ""
	}
	return m.pal.keyHints(m.keys.cap(keys.Chief), "chief")
}

// chiefWaits is the app bar's top-right text: what the chief has for you
// (chiefWord), until you go to its desk, while the board's data is trustworthy,
// or that attn can't tell; else "".
func (m Model) chiefWaits() string {
	switch {
	case !m.haveData || m.stale:
		return ""
	case m.chief.Unseen():
		return chiefUnseen
	}
	return m.chiefWord()
}

// openChief switches to the chief's view, its selection as you left it (y
// and x answering it as it shows), reading its tasks; from one level into it,
// back to it; there already, it does nothing.
func (m Model) openChief() (Model, tea.Cmd) {
	if m.topViewShown() == viewChief {
		return m, nil
	}
	var closed tea.Cmd
	if m.open.id != "" {
		closed = m.closeAgent()
	}
	m.archived = archivedView{}
	m.leaveViews()
	m.chiefOpen, m.deck.opened, m.deck.fresh = true, true, true
	m.openedCards()
	return m, tea.Batch(closed, m.requestFetch(), m.later(freshFor, cardsReadMsg{}))
}

// chiefUp goes back from one level into the chief's view, to what you left
// selected there.
func (m *Model) chiefUp() { m.chiefIn, m.task, m.deck.reply = chiefCards, taskPage{}, nil }

// onChiefKey handles a key in the chief's view, at its level, or in its
// memory.
func (m Model) onChiefKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch {
	case m.mem.open:
		return m.onMemoryKey(msg)
	case m.chiefIn == chiefTask:
		return m.onTaskKey(msg)
	case m.chiefIn == chiefDesk:
		return m.onDeskKey(msg)
	}
	return m.onCardsKey(msg)
}

// onChiefSharedKey handles what every level of the chief's view takes: its
// task's keys, then the shared keys (the chief's and the view keys among them).
func (m Model) onChiefSharedKey(name string) (tea.Model, tea.Cmd) {
	if name == keys.CallOffTask {
		return m.callOffTask()
	}
	return m.onSharedKey(name)
}

// chiefBody is the chief's view, w×h, at its level.
func (m Model) chiefBody(w, h int) string {
	switch m.chiefIn {
	case chiefTask:
		return m.taskBody(w, h)
	case chiefDesk:
		return m.deskBody(w, h)
	case chiefCards:
	}
	return m.cardsBody(w, h)
}

// cleanLifecycle cleans every string in l.
func cleanLifecycle(l model.ChiefLifecycle) model.ChiefLifecycle {
	l.Build, l.Claude, l.Installed = clean(l.Build), clean(l.Claude), clean(l.Installed)
	if w := l.Reload.Waiting; w != nil {
		c := *w
		c.Waits, c.Build, c.Claude = clean(c.Waits), clean(c.Build), clean(c.Claude)
		l.Reload.Waiting = &c
	}
	if last := l.Reload.Last; last != nil {
		c := *last
		c.Why = clean(c.Why)
		l.Reload.Last = &c
	}
	if nd := l.NewDesk; nd != nil {
		c := *nd
		c.Waits, c.Failed = clean(c.Waits), clean(c.Failed)
		l.NewDesk = &c
	}
	return l
}

func nonEmpty(ss ...string) []string {
	out := make([]string, 0, len(ss))
	for _, s := range ss {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// chiefLevels is where you are in the chief's view, and the title of the task
// whose page is open.
func (m Model) chiefLevels() (levels []string, title string) {
	switch m.chiefIn {
	case chiefTask:
		t, _, _ := m.taskShown()
		return []string{viewChief, "task"}, t.Title
	case chiefDesk:
		return []string{viewChief, "desk"}, ""
	case chiefCards:
	}
	return []string{viewChief}, ""
}

// chiefLocation is the chief view's location bar: below roomyHeight rows the
// path, and a task's title after it; on the right, how old the board is, when
// that matters, else, on a task's page, ? keys, which a box leaves to the
// status bar.
func (m Model) chiefLocation() string {
	levels, title := m.chiefLevels()
	fixed := m.barLeft("", levels...)
	if title != "" && !m.roomy() {
		fixed += "  " + fg(m.pal.strong).Render(ansi.Truncate(title, minLocationTitle, "…"))
	}
	right := m.noticeAfter(fixed)
	if right == "" && !m.boxed() {
		right = m.navHints()
	}
	return spread(" "+fixed, right+" ", m.w)
}

// chiefKeys are the chief view's status-bar keys at its level.
func (m Model) chiefKeys() []string {
	switch m.chiefIn {
	case chiefTask:
		return m.taskPageKeys()
	case chiefDesk:
		var pairs []string
		if _, ok := m.deskSelected(); ok {
			pairs = m.keys.pair(keys.OpenChiefItem, "resume it")
		}
		desk := m.deskKeys(false)
		if m.narrow() && len(desk) > 2 {
			// What opens it first: the page itself names the key for a new one.
			desk = slices.Concat(desk[2:], pairs, desk[:2])
			pairs = nil
		}
		pairs = slices.Concat(pairs, desk, []string{keys.Esc, viewChief + " ←"})
		if _, h := m.bodySize(); len(m.chief.Desks) > 1 || m.deskLines().over(h) > 0 {
			pairs = append(pairs, m.keys.moves(keys.MoveDown, keys.MoveUp)...)
		}
		return pairs
	case chiefCards:
	}
	return m.cardsKeys()
}

func (m Model) onResumingKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "y", "enter":
		if m.tooSmall() {
			return m, nil
		}
		d := *m.resuming
		m.resuming = nil
		return m.resumeDesk(d)
	case "n", "q", keys.Esc:
		m.resuming = nil
	}
	return m, nil
}

// resumeBox asks whether to resume earlier desk d.
func (m Model) resumeBox(d model.ChiefDeskPast) string {
	k := m.kit(popSmall, 0)
	out := pop{width: popSmall, title: "Resume the desk begun " + d.BeganAt.Local().Format("Jan 2 15:04") + "?", leave: "cancel",
		body: k.para("Its conversation goes on where it stopped."), primary: popKey{cap: "enter", label: "resume it"}}
	if m.chief.Running {
		out.body = append(out.body, k.para("The desk running now ends once its turn does, and joins the earlier ones.")...)
	}
	return m.popup(out)
}

// resumeDesk asks the daemon to resume earlier desk d, the one running
// ending first, as attn chief --new begins another.
func (m Model) resumeDesk(d model.ChiefDeskPast) (tea.Model, tea.Cmd) {
	if m.opening != nil {
		return m.stillOpening()
	}
	ctx, api, env := m.ctx, m.api, m.environ()
	return m.begin("Resuming an earlier desk", func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, chiefStartTimeout)
		defer cancel()
		ch, err := api.StartChief(ctx, model.ChiefRequest{Env: env, Desk: d.Agent}, client.NewIdempotencyKey())
		return chiefStartedMsg{chief: ch, err: err}
	})
}
