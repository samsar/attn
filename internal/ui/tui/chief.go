package tui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// The chief of staff: a Claude session attn hosts beside the board. ~ (and
// ` by default) shows it in the board's place, starting it if needed, as
// Enter does for an attn-hosted agent; ctrl+\ returns. While it waits on
// you unseen, its location-bar hint and the tab title say why (title.go).
// Its view, a top-level view beside the board, opened by its key (4 by
// default) or the palette's Chief, shows its proposals first while any wait
// on you (proposals.go), then the desk and its life, its errands
// (errands.go), and how to start it; n there starts a new desk, as attn
// chief --new does, after the running one's turn ends.

// chiefStartTimeout bounds asking the daemon for the desk: a resume reads
// your login shell (up to 5 s) and waits for Claude to list it (8 s). It
// must stay above the client's own bound.
const chiefStartTimeout = 25 * time.Second

// chiefNewRow is the palette's row that begins a new desk.
const chiefNewRow = "chief_new"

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
	case m.shiftComing():
		what = "Changing the chief's shift"
	case m.chief.Running:
		what = "Going to the chief"
	}
	ctx, api, env := m.ctx, m.api, m.environ()
	return m.begin(what, func() tea.Msg {
		asking, cancel := context.WithTimeout(ctx, chiefStartTimeout)
		defer cancel()
		ch, err := api.StartChief(asking, model.ChiefRequest{Env: env, New: fresh}, client.NewIdempotencyKey())
		if since, ok := ch.ShiftHandingOff(); ok && err == nil {
			ch, err = awaitShift(ctx, api, since)
		}
		return chiefStartedMsg{chief: ch, err: err}
	})
}

// shiftComing reports whether the desk is changing shift, or due to as you
// look, so ~ says so while it waits for the new desk.
func (m Model) shiftComing() bool {
	l := m.chief.Lifecycle
	return m.chief.Running && l != nil && (l.Shift.Due != "" || !l.Shift.HandingOff.IsZero())
}

// shiftWait is how long ~ waits for a shift change's handoff to begin the
// new desk, the handoff's own time, and shiftPoll how often it asks.
const (
	shiftWait = 120 * time.Second
	shiftPoll = time.Second
)

// awaitShift asks for the desk until the shift change under way since since
// has begun the new one, or shiftWait has passed, and answers the desk then:
// the new one, or the old one, the shift change going at its next safe
// point.
func awaitShift(ctx context.Context, api API, since time.Time) (model.Chief, error) {
	ctx, cancel := context.WithTimeout(ctx, max(time.Until(since.Add(shiftWait)), shiftPoll))
	defer cancel()
	for {
		select {
		case <-ctx.Done():
		case <-time.After(shiftPoll):
		}
		asking, stop := context.WithTimeout(context.WithoutCancel(ctx), fetchTimeout)
		ch, err := api.Chief(asking)
		stop()
		if _, still := ch.ShiftHandingOff(); err != nil || !still || ctx.Err() != nil {
			return ch, err
		}
	}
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
	m.chief = cleanChief(msg.chief)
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

// cleanChief cleans every string in c.
func cleanChief(c model.Chief) model.Chief {
	c.Harness, c.Home, c.Config, c.CantStart = clean(c.Harness), clean(c.Home), clean(c.Config), clean(c.CantStart)
	if c.Lifecycle != nil {
		l := cleanLifecycle(*c.Lifecycle)
		c.Lifecycle = &l
	}
	if c.Memory != nil {
		mem := *c.Memory
		mem.Waits = clean(mem.Waits)
		c.Memory = &mem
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
		d.Agent = clean(d.Agent)
		desks[i] = d
	}
	c.Desks = desks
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

// chiefWaits is the app bar's top-right text: what the desk waits on you
// for (chiefWhy), while it waits, you haven't looked since, and the board's
// data is trustworthy, or that attn can't tell; else "".
func (m Model) chiefWaits() string {
	switch {
	case !m.haveData || m.stale:
		return ""
	case m.chief.Unseen():
		return chiefUnseen
	case !m.chief.WaitsOnYou():
		return ""
	}
	_, because := m.chief.Desk.Counted()
	return chiefWhy(because)
}

// openChief switches to the chief's view, its selection as you left it (y
// and x answering it as it shows), and fetches, since its errands are read
// only while it shows; there already, it does nothing.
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
	m.chiefOpen, m.proposals.moved = true, ""
	fetch := m.requestFetch()
	return m, tea.Batch(closed, fetch)
}

// onChiefKey handles a key in the chief's view: Esc and back go to the
// board, the chief's key opens the desk, the rest are shared keys (the view
// keys among them).
func (m Model) onChiefKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.mem.open {
		return m.onMemoryKey(msg)
	}
	k := msg.String()
	if m.resuming != nil {
		d := *m.resuming
		m.resuming = nil
		if k != "y" {
			return m, nil
		}
		return m.resumeDesk(d)
	}
	if k == keys.Esc {
		m.leaveViews()
		return m, nil
	}
	n := m.chiefRows()
	switch name := m.keys.in(model.KeyViewChief, k); name {
	case keys.Back:
		m.leaveViews()
		return m, nil
	case keys.MoveDown, keys.MoveUp, keys.PageDown, keys.PageUp, keys.First, keys.Last:
		m.errand.row, m.errand.start = moved(name, m.errand.row, m.errand.start, n, m.errandsRoom())
		m.proposals.moved = ""
	case keys.AcceptProposal, keys.DeclineProposal:
		return m.answer(name == keys.AcceptProposal)
	case keys.OpenErrandAgent:
		if p, ok := m.proposalSelected(); ok {
			return m.openAgent(model.Agent{ID: p.Agent, Title: p.Title}, tabOverview)
		}
		if d, ok := m.deskSelected(); ok && d.Resumable {
			m.resuming = &d
			return m, nil
		}
		if e, ok := m.errandSelected(); ok {
			return m.openAgent(model.Agent{ID: e.Agent, Title: e.Title}, tabOverview)
		}
	case keys.NewChief:
		return m.askChief(true)
	default:
		return m.onSharedKey(name)
	}
	return m, nil
}

// chiefBody is the chief's view, w×h: the desk (running or not, state and
// reason, since when, harness, Claude version and model, home and config
// folder), then its errands (errandsLines) in the remaining room, then how
// to start it, and why attn can't if it can't, where that fits.
func (m Model) chiefBody(w, h int) string {
	if !m.haveData {
		faint := lipgloss.NewStyle().Foreground(m.pal.faint)
		return "\n" + lipgloss.PlaceHorizontal(w, lipgloss.Center, faint.Render("loading the chief's desk…"))
	}
	lines := slices.Concat(m.proposalsSection(w), m.deskSection(w), m.desksSection(w))
	lines = append(lines, m.errandsLines(w, max(h-len(lines), 1))...)
	if start := append([]string{"", m.sectionTitle("HOW TO START IT")}, m.startLines(m.chief, w)...); len(lines)+len(start) <= h {
		lines = append(lines, start...)
	}
	return strings.Join(lines, "\n")
}

// deskSection is the chief view's first section, w cells wide: title, desk
// (deskLines), then a blank line.
func (m Model) deskSection(w int) []string {
	return append(append([]string{m.sectionTitle("THE DESK")}, m.deskLines(m.chief, w)...), "")
}

// deskLines is where the desk is, as rows, with its life while it runs
// (lifeLines), then what memory holds, running or not.
func (m Model) deskLines(c model.Chief, w int) []string {
	state, since := m.deskState(c), "–"
	if d := c.Desk; d != nil {
		since = model.FormatSince(m.now.Sub(d.Since)) + " ago"
	}
	claude := "–"
	if d := c.Desk; d != nil && (d.Version != "" || d.Model != "") {
		version := d.Version
		if l := c.Lifecycle; l != nil && l.Claude != "" && l.Installed != "" && l.Installed != l.Claude {
			version = l.Claude + " · " + l.Installed + " installed"
		}
		claude = strings.Join(nonEmpty(version, d.Model), " · ")
	}
	lines := []string{
		m.row("state", state, w),
		m.row("since", since, w),
		m.row("harness", orDash(c.Harness), w),
		m.row("claude", claude, w),
		m.row("home", orDash(c.Home), w),
		m.row("config", orDash(c.Config), w),
	}
	if c.Running {
		lines = append(lines, m.row("attach", "attn attach chief", w))
	}
	if l := c.Lifecycle; l != nil {
		lines = append(lines, m.lifeLines(*l, w)...)
	}
	if mem := c.Memory; mem != nil {
		lines = append(lines, m.row("memory", memWords(*mem, m.now), w))
	}
	if c.Off {
		lines = append(lines, m.row("chief:", "off, in config.yaml: attn starts no desk; one running runs on until you end it", w))
	}
	return lines
}

// lifeLines is the running desk's life, as rows: since when attn last
// started it, the build, its context, a pending reload and why, the last
// reload, a requested new desk, when it next changes shift and how the
// last went.
func (m Model) lifeLines(l model.ChiefLifecycle, w int) []string {
	running := "–"
	if !l.StartedAt.IsZero() {
		running = "since " + model.FormatSince(m.now.Sub(l.StartedAt)) + " ago"
	}
	lines := []string{
		m.row("running", running, w),
		m.row("build", m.buildWords(l), w),
		m.row("context", m.contextText(l.Context, meterForm{bar: fullGauge}), w),
	}
	if r := l.Reload.Waiting; r != nil {
		lines = append(lines, m.row("reload", reloadWaitWords(*r), w))
	}
	if r := l.Reload.Last; r != nil {
		lines = append(lines, m.row("last reload", m.lastReloadWords(*r), w))
	}
	if nd := l.NewDesk; nd != nil {
		lines = append(lines, m.row("new desk", newDeskWords(*nd), w))
	}
	lines = append(lines, m.row("shift change", m.shiftWords(l.Shift), w))
	if last := l.Shift.Last; last != nil {
		lines = append(lines, m.row("last shift", m.lastShiftWords(*last), w))
	}
	return lines
}

// shiftWords says when the desk next changes shift: its rule, or one due
// and what it waits for, or why none comes on its own.
func (m Model) shiftWords(s model.ChiefShift) string {
	switch {
	case !s.HandingOff.IsZero():
		return "under way · handing off since " + model.FormatSince(m.now.Sub(s.HandingOff)) + " ago"
	case s.Due != "":
		return "due · waits for " + orDash(s.Waits)
	case s.Off != "":
		return "off · " + s.Off
	}
	switch s.Rule {
	case model.RotateContext:
		return "context · once its context passes 60% and it is quiet 30 minutes"
	case model.RotateNever:
		return "never · only when you ask: n"
	case model.RotateDaily:
	}
	return "daily · once you're away 6 hours"
}

// lastShiftWords says when the running desk began and why, and how the one
// before handed off.
func (m Model) lastShiftWords(l model.ChiefShiftLast) string {
	parts := []string{model.FormatSince(m.now.Sub(l.At)) + " ago", beganWords(l.Why)}
	switch l.Handoff {
	case model.HandoffDone:
		parts = append(parts, "handoff "+countOf(l.Lines, "line"))
	case model.HandoffFailed:
		parts = append(parts, "handoff failed: "+l.Detail)
	case model.HandoffSkipped:
		parts = append(parts, "no handoff: "+l.Detail)
	case model.HandoffOff:
		parts = append(parts, "no handoff: memory's errands were off")
	case model.HandoffNone:
	}
	return strings.Join(parts, " · ")
}

// beganWords is why a desk began, in words.
func beganWords(why model.BeganWhy) string {
	switch why {
	case model.BeganDaily:
		return "you were away 6 hours"
	case model.BeganContext:
		return "its context filled"
	case model.BeganAsked:
		return "you asked"
	case model.BeganFirst:
	}
	return "the first desk"
}

// memWords is memory at a glance: "412 notes · 3 to merge · merged 10:42",
// then why its compactor waits.
func memWords(mem model.ChiefMemory, now time.Time) string {
	parts := []string{countOf(mem.Notes, "note")}
	if mem.Due > 0 {
		parts = append(parts, fmt.Sprintf("%d to merge", mem.Due))
	}
	if !mem.MergedAt.IsZero() {
		parts = append(parts, "merged "+clockOrDay(mem.MergedAt, now))
	}
	if mem.Waits != "" {
		parts = append(parts, mem.Waits)
	}
	return strings.Join(parts, " · ")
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
	l.Shift.Off, l.Shift.Waits = clean(l.Shift.Off), clean(l.Shift.Waits)
	if last := l.Shift.Last; last != nil {
		c := *last
		c.Detail = clean(c.Detail)
		l.Shift.Last = &c
	}
	return l
}

// deskState is the desk's state in words: while running, its state and
// reason as an agent view says it; else why not, if it needs you (last
// resume failed, Claude crashed), or that it's stopped or never ran.
func (m Model) deskState(c model.Chief) string {
	d := c.Desk
	switch {
	case c.Running && d != nil:
		return m.statusStyle(d.Display.Token).Render(d.Display.Glyph+" "+d.Display.Label) +
			lipgloss.NewStyle().Foreground(m.pal.token(d.Display.Token)).Render(reasonText(*d))
	case c.Running:
		return "starting: Claude hasn't listed it yet"
	case d != nil && d.State == model.StateNeedsYou:
		return lipgloss.NewStyle().Foreground(m.pal.token(d.Display.Token)).Render(d.Detail)
	case d != nil:
		return "not running: its conversation is kept, and the desk resumes it"
	}
	return "never started"
}

// startLines is how to start the desk with your keys, and why attn can't
// if it can't, each wrapped to w cells.
func (m Model) startLines(c model.Chief, w int) []string {
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	var lines []string
	if c.CantStart != "" {
		lines = append(lines, wrapped(lipgloss.NewStyle().Foreground(m.pal.stuck), "attn can't start it now: "+c.CantStart, w)...)
	}
	if k := m.keys.cap(keys.Chief); k != "" {
		lines = append(lines, wrapped(faint, k+" shows the desk in the board's place, starting it first if none runs; "+tmux.DetachKey+" brings the board back", w)...)
	}
	for _, s := range []string{
		"attn chief opens it in any terminal, resuming its last conversation; n, attn chief --new or the palette's New chief desk begins another, the one running ending once its turn does",
		"attn restarts the desk by itself when attn's build, its prompt or the Claude installed changes, at its next safe point, its conversation going on",
		"its words are prompt.md in its home, written again at each start; yours, prompt.local.md beside it, come after them",
	} {
		lines = append(lines, wrapped(faint, s, w)...)
	}
	return lines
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

// chiefLocation is the chief view's location bar: below roomyHeight rows
// the path (barLeft), then the view's name; ? keys on the right, the status
// bar naming the desk's key.
func (m Model) chiefLocation() string {
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	left := m.barLeft(subtle.Render("the chief of staff's desk, beside the board"), viewChief)
	return spread(" "+left, m.navHints()+" ", m.w)
}

// chiefKeys are the chief view's status-bar keys: the desk's, then back.
func (m Model) chiefKeys() []string {
	label := "start the desk"
	if m.chief.Running {
		label = "open the desk"
	}
	pairs := append(m.keys.pair(keys.Chief, label), m.keys.pair(keys.NewChief, "new desk")...)
	if _, ok := m.proposalSelected(); ok {
		pairs = slices.Concat(pairs, m.keys.pair(keys.AcceptProposal, "accept"), m.keys.pair(keys.DeclineProposal, "decline"),
			m.keys.pair(keys.OpenErrandAgent, "its agent"))
	}
	if d, ok := m.deskSelected(); ok && d.Resumable {
		pairs = append(pairs, m.keys.pair(keys.OpenErrandAgent, "resume it")...)
	}
	if _, ok := m.errandSelected(); ok {
		pairs = append(pairs, m.keys.pair(keys.OpenErrandAgent, "its agent")...)
	}
	return append(pairs, keys.Esc, "board ←")
}

// deskSelected is the earlier desk the chief view's cursor is on.
func (m Model) deskSelected() (model.ChiefDeskPast, bool) {
	i := m.errand.row - len(m.proposals.list)
	if i < 0 || i >= len(m.chief.Desks) {
		return model.ChiefDeskPast{}, false
	}
	return m.chief.Desks[i], true
}

// desksSection is the earlier desks, w cells wide, newest first, each with
// when it began, why, how long it ran and its handoff's lines; Enter asks
// to resume the one selected. None where there are none.
func (m Model) desksSection(w int) []string {
	if len(m.chief.Desks) == 0 {
		return nil
	}
	lines := []string{m.sectionTitle("EARLIER DESKS")}
	for i, d := range m.chief.Desks {
		lines = append(lines, m.pastDeskRow(d, w, i+len(m.proposals.list) == m.errand.row))
	}
	if d := m.resuming; d != nil {
		ask := lipgloss.NewStyle().Foreground(m.pal.stuck)
		lines = append(lines, wrapped(ask, "resume the desk begun "+d.BeganAt.Local().Format("Jan 2 15:04")+
			"? y resumes it, the one running handing off first; any other key keeps it", w)...)
	}
	return append(lines, "")
}

// pastDeskRow is an earlier desk, w cells wide: when it began, why, how
// long it ran, and its handoff; faint where it can't be resumed.
func (m Model) pastDeskRow(d model.ChiefDeskPast, w int, selected bool) string {
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	text := lipgloss.NewStyle().Foreground(m.pal.text)
	if selected {
		text = lipgloss.NewStyle().Foreground(m.pal.strong).Bold(true)
	}
	ran := "–"
	if !d.EndedAt.IsZero() {
		ran = model.FormatSince(d.EndedAt.Sub(d.BeganAt))
	}
	handoff := "handoff " + countOf(d.Lines, "line")
	switch {
	case !d.Resumable:
		handoff = "its transcript is gone"
	case d.Handoff == model.HandoffNone && d.Lines == 0:
		handoff = "nothing handed off"
	}
	cells := []string{
		text.Render(fit(d.BeganAt.Local().Format("Jan 2 15:04"), 12)),
		subtle.Render(fit(beganWords(d.BeganWhy), 22)),
		subtle.Render(fitRight(ran, 6)),
	}
	line := ansi.Truncate(" "+strings.Join(cells, " ")+"  "+subtle.Render(handoff), w, "…")
	if !selected {
		return line
	}
	bar := lipgloss.NewStyle().Foreground(m.pal.accent).Render("▌")
	return bar + withBg(strings.TrimPrefix(line, " "), w-1, m.pal.selected)
}

// resumeDesk asks the daemon to resume earlier desk d, the one running
// handing off and ending first, as attn chief --new begins another.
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
