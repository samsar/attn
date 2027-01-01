package tui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
	"github.com/samsar/attn/internal/terminal"
	"github.com/samsar/attn/internal/terminal/rex"
)

// maxToastTitle caps how many cells of an agent's title a toast quotes, so
// the rest of the message still fits.
const maxToastTitle = 32

const (
	// openBudget bounds a whole Enter, b or s, from key to terminal in front:
	// attn's tmux and the terminal app each answer well under a second, so a
	// key that takes longer is broken.
	openBudget = 5 * time.Second
	// openSlow is how long one runs before a toast says it's under way.
	openSlow = 500 * time.Millisecond
)

// opening is the Enter, b or s in flight; only one at a time.
type opening struct {
	seq  int    // sequence number, telling it from the others
	what string // what it does, for its toast: Going to “…”
}

// openSlowMsg: the Enter, b or s numbered seq has run for openSlow.
type openSlowMsg struct{ seq int }

// beginOpening starts open (an Enter, b or s doing what) and the timer for
// openSlowMsg. done builds its result message, which arrives within
// openBudget whatever open does.
func (m Model) beginOpening(what string, open func(context.Context) error, done func(error) tea.Msg) (tea.Model, tea.Cmd) {
	ctx := m.ctx
	return m.begin(what, func() tea.Msg { return done(within(ctx, openBudget, open)) })
}

// begin starts run, which does what, as the one Enter, b, s or N in flight,
// plus the openSlowMsg timer. run bounds itself.
func (m Model) begin(what string, run tea.Cmd) (tea.Model, tea.Cmd) {
	m.openings++
	m.opening = &opening{seq: m.openings, what: what}
	return m, tea.Batch(run, m.later(openSlow, openSlowMsg{seq: m.openings}))
}

// within runs do with a context that ends after d, returning do's error, or
// the context's if it ends first. The context alone wouldn't bound it: a
// stat on a hung network mount ignores it, and a cancelled command can hold
// its output for another second. A do left running is told to stop by its
// context, and its result is ignored.
func within(ctx context.Context, d time.Duration, do func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	done := make(chan error, 1) // buffered, so an abandoned do can still finish
	go func() { done <- do(ctx) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// onOpenSlow toasts what the in-flight Enter, b or s is doing once it has
// taken openSlow; one that has since ended says nothing.
func (m Model) onOpenSlow(msg openSlowMsg) (tea.Model, tea.Cmd) {
	if m.opening != nil && m.opening.seq == msg.seq {
		m.holdToast(m.opening.what + "…")
	}
	return m, nil
}

// stillOpening handles an Enter, b or s pressed while another is in flight:
// it does nothing but toast, rather than ignoring the key silently. Running
// it after the other ends could act on another agent, or open over the tab
// the other just brought to the front.
func (m Model) stillOpening() (tea.Model, tea.Cmd) {
	m.holdToast("Still " + strings.ToLower(m.opening.what[:1]) + m.opening.what[1:] + ": one at a time, so that did nothing")
	return m, nil
}

// endOpening marks the in-flight Enter, b or s ended and removes its toast;
// the next toast says what it did or why not.
func (m *Model) endOpening() {
	m.opening = nil
	m.dropHeld()
}

// Focuser brings an agent's terminal tab to the front: internal/terminal's
// apps, or a test fake.
type Focuser interface {
	// CanFocus reports whether Focus can look for a's tab: its run is live
	// in a terminal app attn can script.
	CanFocus(a model.Agent) bool
	// Focus brings a's tab to the front, or returns one of
	// internal/terminal's errors saying why not.
	Focus(ctx context.Context, a model.Agent) error
}

// Opener opens attn-hosted agents in the board's own terminal:
// internal/terminal's Here, or a test fake. Its errors are all
// internal/terminal's, for the board's fallbacks.
type Opener interface {
	// CanOpen reports whether the board's terminal opens tabs, and CanSplit
	// agents and shells beside the board too, in splits, or in windows where
	// OpensWindows; App names that terminal.
	CanOpen() bool
	CanSplit() bool
	OpensWindows() bool
	App() model.Terminal
	// InPlace reports whether the board shows a hosted agent in its own
	// terminal, in place of itself. Handover is attn attach on an agent or run
	// id there, for the board to hand its terminal to; it ends with ctx, and
	// holds the terminal's frame when it draws with synchronized updates
	// (synced).
	InPlace() bool
	Handover(ctx context.Context, id string, synced bool) (*terminal.Handover, error)
	// SignIn is attn host signin of harness on host there, which shows what it
	// prints, ending with ctx; where Handover can't open, nor can it.
	SignIn(ctx context.Context, host, harness string, ifNeeded bool) (*terminal.Handover, error)
	// Login is attn host login there, as SignIn is a sign-in.
	Login(ctx context.Context, l terminal.Login) (*terminal.Handover, error)
	// Enter is o on a hosted agent: it goes to the terminal showing it or
	// opens a new tab. GoTo is Enter on one when the board shows agents in
	// its place: it goes to the terminal showing it, moving nothing, but
	// returns terminal.ErrInSplit for the board's split, terminal.ErrNotShown
	// for none, and terminal.ErrShownElsewhere for one it can't bring forward.
	Enter(ctx context.Context, a model.Agent) error
	GoTo(ctx context.Context, a model.Agent) error
	// Split shows a hosted agent in the split beside the board (or, by run
	// id, the run of one being resumed that Claude hasn't listed yet), its
	// status line per setting and view; Shell opens a shell in any agent's
	// folder in a split there.
	Split(ctx context.Context, a model.Agent, setting model.StatusLine, view model.View) error
	Shell(ctx context.Context, a model.Agent) error
	// TabOf is the tab your own session a runs in, read when a move into
	// attn's tmux is requested while its Claude runs. Reattach runs attn
	// attach on the agent id in that tab once the move has started and its
	// shell is back at its prompt (else terminal.ErrNotAtPrompt), in a
	// terminal app that can type into tabs (else terminal.ErrCantOpen).
	TabOf(a model.Agent) terminal.Tab
	Reattach(ctx context.Context, tab terminal.Tab, id string) error
	// Relaunch is the command that brings the board back in its terminal
	// once the terminal restarts (relaunch.go); nil for none.
	Relaunch() []string
}

// enteredMsg is the result of going to an agent; err is why it failed.
type enteredMsg struct {
	agent model.Agent
	err   error
}

// onEnter goes to the current agent where it is. An attn-hosted one, when
// the board shows agents in its place, is looked up (Here's GoTo, then
// onWent): a terminal showing it comes to the front, nothing moved; the
// board's split is zoomed; if open nowhere, it is shown in the board's
// terminal. Others behave as o does (onOpenTab). Enter on an agent a toast
// offers to bring here brings it (bringHere). One at a time with o, b, s
// and N. For one on another host, a toast says where it is.
func (m Model) onEnter() (tea.Model, tea.Cmd) {
	a, ok := m.current()
	switch {
	case !ok:
		return m, nil
	case m.readsInstead(a):
		return m.showTranscript(a)
	}
	return m.enter(a)
}

// showTranscript opens a's transcript, on the tab of its page where that is open.
func (m Model) showTranscript(a model.Agent) (tea.Model, tea.Cmd) {
	if m.open.id == a.ID {
		return m.showTab(tabTranscript)
	}
	return m.openAgent(a, tabTranscript)
}

// readsInstead reports whether Enter on a opens its transcript rather than going to it:
// on a narrow screen, as a phone's is, for one in a terminal of its own, which attn
// would bring forward where you aren't. That is your own session's terminal, on this Mac
// or another host, or the one that shows an attn-hosted agent; not the split beside the
// board, nor one a toast offers to bring here. o still goes to it.
func (m Model) readsInstead(a model.Agent) bool {
	switch {
	case !m.narrow() || !live(a) || unshown(a) || m.offered(a):
		return false
	case a.Remote():
		return !a.Hosted() && a.Activity != model.ActivityUnknown && a.Machine == ""
	case asOpened(a).Hosted():
		return openElsewhere(a) && asOpened(a).AttachedIn != model.PlaceSplit
	}
	return true
}

// enter is Enter on a: the current agent or the chief's desk. One attn
// started on another host opens here, in place of the board as attn
// attach over ssh -t, never held in sync, since this Mac can't tell which
// of its terminals shows it there; where the board shows nothing in place,
// in a tab, as o does.
func (m Model) enter(a model.Agent) (tea.Model, tea.Cmd) {
	switch {
	case m.opening != nil:
		return m.stillOpening()
	case a.Remote() && !enters(a):
		m.addToast(toastInfo, remoteNoTab(cleanAgent(a)))
		return m, nil
	case a.Remote() && m.here.InPlace():
		return m.showHere(a, a.ID, false)
	case a.Remote():
		return m.openTab(a)
	case !m.showsHere(a):
		return m.openTab(a)
	case m.offered(a):
		return m.bringHere(a)
	}
	here, at := m.here, asOpened(a)
	return m.beginOpening("Going to "+quote(cleanAgent(a).Title),
		func(ctx context.Context) error { return here.GoTo(ctx, at) },
		func(err error) tea.Msg { return wentMsg{agent: a, err: err} })
}

// runShape is the API-documented shape of an attn tmux run id; anything else
// counts as none.
var runShape = regexp.MustCompile(`^r-[0-9a-f]{12}$`)

// asOpened is a as Enter, o and b open it. If its live run is a background
// session shown by an attn tmux run (ShownBy: the session that handed it
// over), it is that run, as an attn-hosted agent standing for a by run id,
// which attn attach takes; otherwise a itself. Messages and marking read
// still use a.
func asOpened(a model.Agent) model.Agent {
	if a.Hosted() || a.ShownBy == nil || !runShape.MatchString(a.ShownBy.RunID) || !live(a) {
		return a
	}
	s := a
	s.ID, s.Runtime, s.RunID = a.ShownBy.RunID, model.RuntimeTmux, a.ShownBy.RunID
	s.Attached, s.AttachedIn = a.ShownBy.Attached, a.ShownBy.AttachedIn
	return s
}

// unshown reports whether a is a background session that no findable
// terminal shows: Claude's, whose live run is on its own pty, visible only
// through a background-host client (claude attach) that names no session
// attn can read, or one that runs on in its harness's server.
func unshown(a model.Agent) bool {
	return a.Kind == model.KindBackground && live(a) && a.Terminal == "" && !asOpened(a).Hosted()
}

// showsHere reports whether Enter goes to a where it is, showing it in the
// board's terminal if no other terminal does: a live attn-hosted agent, or
// one an attn tmux run shows (asOpened), when the board shows agents in its
// place. An ended run has nothing to show, as o's toast says.
func (m Model) showsHere(a model.Agent) bool {
	return asOpened(a).Hosted() && live(a) && m.here.InPlace()
}

// openElsewhere reports whether, per the daemon's last word, a terminal
// shows a (an attn-hosted agent, or the attn tmux run showing it): its one
// place, which Enter goes to.
func openElsewhere(a model.Agent) bool {
	s := asOpened(a)
	return s.Hosted() && s.Attached
}

// zooms reports whether Enter zooms a, per the daemon's last word: an agent
// Enter goes to in place that a board's split shows, the daemon not saying
// whose (Enter on another board's split goes to it).
func (m Model) zooms(a model.Agent) bool {
	return m.showsHere(a) && openElsewhere(a) && asOpened(a).AttachedIn == model.PlaceSplit
}

// wentMsg is the result of Enter on an attn-hosted agent when the board
// shows agents in its place: terminal.ErrNotShown if no terminal shows it,
// terminal.ErrInSplit if the board's split does, else why it didn't reach
// the terminal showing it.
type wentMsg struct {
	agent model.Agent
	err   error
}

// onWent shows the Enter's agent in the board's terminal when no terminal
// shows it, or zoomed from the board's split, which reopens on it once the
// board is back. If a terminal attn can't bring forward shows it, a toast
// says so and offers to bring it here on a second Enter. One it reached is
// marked read, since you're looking at it.
func (m Model) onWent(msg wentMsg) (tea.Model, tea.Cmd) {
	m.endOpening()
	a := cleanAgent(msg.agent)
	switch {
	case errors.Is(msg.err, terminal.ErrNotShown):
		return m.showHere(msg.agent, asOpened(msg.agent).ID, false)
	case errors.Is(msg.err, terminal.ErrInSplit):
		return m.showHere(msg.agent, asOpened(msg.agent).ID, true)
	case errors.Is(msg.err, terminal.ErrShownElsewhere):
		kind, text := notGoneTo(m.elsewhere(quote(a.Title), true), msg.err)
		m.offerHere(msg.agent, kind, text)
	case msg.err != nil:
		m.addToast(m.openFallback(cleanAgent(asOpened(msg.agent)), terminal.Attach, false, msg.err))
	case msg.agent.Unread:
		return m, m.markRead(msg.agent)
	}
	return m, nil
}

// notGoneTo is said, then why attn couldn't bring the agent's terminal
// forward when it tried (err), last so a truncated toast loses it first.
func notGoneTo(said string, err error) (toastKind, string) {
	switch {
	case errors.Is(err, terminal.ErrNotPermitted):
		return toastErr, said + ". macOS doesn't let attn control that terminal: allow it in System Settings › Privacy & Security › Automation, under the terminal attn runs in"
	case errors.Is(err, terminal.ErrRemoteControlOff):
		return toastErr, said + ". " + remoteControlOff
	case errors.Is(err, terminal.ErrAppClosed):
		return toastErr, said + ". Rex isn't open"
	case errors.Is(err, terminal.ErrNotRaised):
		return toastInfo, said + ". " + notRaised
	case errors.Is(err, terminal.ErrWindowBehind):
		return toastInfo, said + ". " + windowBehind
	case errors.Is(err, terminal.ErrNotListening):
		return toastInfo, said + ". " + notListening
	case errors.Is(err, context.DeadlineExceeded):
		return toastErr, said + ". That terminal didn't answer in time: if macOS asks whether attn may control it, allow it"
	}
	if code, ok := failureCode(err); ok {
		return toastErr, fmt.Sprintf("%s. attn couldn't bring it to the front (%s)", said, code)
	}
	return toastInfo, said
}

// onOpenTab goes to the current agent, then marks it read. For an adopted
// agent that's its tab (for a background session, the tab of the session
// that handed it over); for an attn-hosted one, or one an attn tmux run
// shows (asOpened), the terminal showing it or a new tab in the board's
// terminal, where attn opens tabs (CanOpen); elsewhere it says how to
// open it. One at a time. It withdraws any toast offering to bring the agent
// here (withdraw), so the tab it opens once the other terminal lets go is
// one Enter goes to, never one it closes. An agent on another host has no
// tab here, as a toast says.
func (m Model) onOpenTab() (tea.Model, tea.Cmd) {
	a, ok := m.current()
	if !ok {
		return m, nil
	}
	return m.openTab(a)
}

// openTab is o on a.
func (m Model) openTab(a model.Agent) (tea.Model, tea.Cmd) {
	switch {
	case m.opening != nil:
		return m.stillOpening()
	case a.Remote() && !enters(a):
		m.addToast(toastInfo, remoteNoTab(cleanAgent(a)))
		return m, nil
	}
	goTo, at := m.focus.Focus, asOpened(a)
	if at.Hosted() {
		if !m.here.CanOpen() && !openElsewhere(a) {
			m.addToast(toastInfo, hostedNoTab(cleanAgent(at)))
			return m, nil
		}
		goTo = m.here.Enter
	}
	m.withdraw(a)
	return m.beginOpening("Going to "+quote(cleanAgent(a).Title),
		func(ctx context.Context) error { return goTo(ctx, at) },
		func(err error) tea.Msg { return enteredMsg{agent: a, err: err} })
}

// enters reports whether Enter, o and b open a, an agent on another host:
// one attn started there, live, its host answering. One marked with its
// host's machine, which the daemon does only while the host doesn't answer,
// is out of reach, whatever the machine's state.
func enters(a model.Agent) bool {
	return a.Hosted() && live(a) && a.Activity != model.ActivityUnknown && a.Machine == ""
}

// remoteNoTab says why a, an agent on another host, doesn't open: it has
// ended (u, if offered, resumes it), its host's machine isn't running, its host
// isn't answering, or it runs in a terminal there, which attn can't enter.
func remoteNoTab(a model.Agent) string {
	switch {
	case !live(a) && slices.Contains(a.Actions, model.ActionResume):
		return quote(a.Title) + " on " + a.Host + " has ended: u resumes it there"
	case !live(a):
		return quote(a.Title) + " on " + a.Host + " has ended"
	case a.Machine != "":
		// A machine state this board doesn't know has no words of its own.
		return quote(a.Title) + " is " + cmp.Or(machineText(a), "with "+a.Host+", which isn't answering")
	case a.Activity == model.ActivityUnknown:
		return quote(a.Title) + " is " + a.Detail
	}
	return quote(a.Title) + " runs on " + a.Host + " in a terminal there, which attn can't enter: Enter opens the agents attn starts there"
}

// remoteShell says how to open a shell in the folder of a, an agent on
// another host: ssh to it, as the daemon names its destination.
func (m Model) remoteShell(a model.Agent) string {
	how := "a shell there is yours to open"
	if i := slices.IndexFunc(m.hosts, func(h model.Host) bool { return h.Name == a.Host }); i >= 0 && m.hosts[i].SSH != "" {
		how = "ssh " + m.hosts[i].SSH + " opens a shell there"
	}
	return quote(a.Title) + " runs on " + a.Host + ", in " + a.Cwd + ": " + how
}

// hostedNoTab says how to open attn-hosted a (or the attn tmux run showing
// it, asOpened) in a terminal, command first so it stays whole on one line
// to copy. Only a harness that attaches to its background sessions by job has
// a host to hand one over to.
func hostedNoTab(a model.Agent) string {
	where := "it runs in attn's tmux"
	if h := model.HarnessWordsOf(a.Harness); a.ShownBy != nil && h.Attach != "" {
		where = "the session that handed it over to " + h.Word + "'s background host shows it, in attn's tmux"
	}
	return a.AttachCommand() + " opens " + quote(a.Title) + " in a terminal: " + where
}

// backgroundNoTab says how to open a, a background session no findable
// terminal shows (unshown): its harness's command, first so it stays whole on
// one line to copy (claude attach on Claude's id, or claude agents when the
// daemon gave no id; for a session in OpenCode's server, opencode --session in
// its folder); for a harness attn knows none of, why alone.
func backgroundNoTab(a model.Agent) string {
	h := model.HarnessWordsOf(a.Harness)
	switch o := h.OpensUnshown(a); {
	case o.Command == "":
		return quote(a.Title) + ": " + h.Unshown
	case o.Folder != "":
		return o.Command + " in " + o.Folder + " " + o.Does + " " + quote(a.Title) + ": " + h.Unshown
	case o.Does == "lists":
		return o.Command + " lists " + quote(a.Title) + ": " + h.Unshown
	default:
		return o.Command + " opens " + quote(a.Title) + " in a terminal: " + h.Unshown
	}
}

// onEntered reports an o (or an Enter acting as o) that failed: where the
// agent is when its tab couldn't be focused, or how to open an attn-hosted
// one; one open in a terminal attn can't bring forward is offered to Enter
// to bring here. Success needs no message: you're there, and the watch
// stream updates the board. Then the agent is marked read, after the o has
// ended, by a separate daemon call with its own timestamp. One that
// couldn't be reached stays unread.
func (m Model) onEntered(msg enteredMsg) (tea.Model, tea.Cmd) {
	m.endOpening()
	a, at := cleanAgent(msg.agent), cleanAgent(asOpened(msg.agent))
	switch {
	case errors.Is(msg.err, terminal.ErrShownElsewhere) && at.Hosted():
		m.offerHere(msg.agent, toastInfo, m.elsewhere(quote(a.Title), false))
	case msg.err != nil && at.Hosted():
		m.addToast(m.openFallback(at, terminal.Attach, false, msg.err))
	case msg.err != nil:
		m.addToast(fallback(a, msg.err))
	case msg.agent.Unread:
		return m, m.markRead(msg.agent)
	}
	return m, nil
}

// fallback is a toast for when a's tab couldn't be focused: why, and where
// a is so you can go yourself; for an unshown background session, the
// command that opens it. Never the terminal's raw error: failure kinds are
// worded here. The longest (macOS not permitting it) says where a is first,
// so that survives truncation.
func fallback(a model.Agent, err error) (toastKind, string) {
	title, app, where := quote(a.Title), a.Terminal.Name(), whereIs(a)
	switch {
	case errors.Is(err, terminal.ErrRunEnded):
		return toastInfo, title + " has ended: it has no tab to go to (it was in " + a.Folder + ")"
	case errors.Is(err, terminal.ErrUnsupported) && a.Kind == model.KindBackground && app == "":
		return toastInfo, backgroundNoTab(a)
	case errors.Is(err, terminal.ErrUnsupported) && unplaced(a):
		return toastInfo, "attn can't tell which terminal shows " + title + ", which " + model.HarnessWord(a.Harness) + "'s server runs: it's " + where
	case errors.Is(err, terminal.ErrUnsupported) && app == "":
		return toastInfo, "attn can't tell which terminal " + title + " runs in: it's " + where
	case errors.Is(err, terminal.ErrUnsupported):
		return toastInfo, "attn can't switch to " + app + " yet: " + title + " is " + where
	case errors.Is(err, terminal.ErrNotFound):
		return toastInfo, "No " + app + " tab shows " + quote(tabTitle(a)) + ": it's " + where
	case errors.Is(err, terminal.ErrAmbiguous):
		return toastInfo, "Several " + app + " tabs could be " + quote(tabTitle(a)) + ": it's " + where
	case errors.Is(err, terminal.ErrNotPermitted):
		return toastErr, title + " is " + where + ". macOS doesn't let attn control " + app +
			": allow it in System Settings › Privacy & Security › Automation, under the terminal attn runs in"
	case errors.Is(err, terminal.ErrRemoteControlOff):
		return toastErr, title + " is in front in its Rex session, " + where + ". " + remoteControlOff
	case errors.Is(err, terminal.ErrAppClosed):
		return toastErr, "Rex isn't open: " + title + " is in front in its Rex session, " + where
	case errors.Is(err, terminal.ErrNotRaised):
		return toastInfo, title + "'s tab is in front in another window, " + where + ". " + notRaised
	case errors.Is(err, terminal.ErrWindowBehind):
		return toastInfo, title + "'s tab is in front in another window, " + where + ". " + windowBehind
	case errors.Is(err, terminal.ErrNotListening):
		return toastInfo, title + " is " + where + ". " + notListening
	case errors.Is(err, context.DeadlineExceeded): // openBudget, or a call within it, ran out
		return toastErr, app + " didn't answer " + answerTime(app) + ": " + title + " is " + where + asked(app)
	}
	if code, ok := failureCode(err); ok {
		return toastErr, fmt.Sprintf("Couldn't switch to %s (%s): %s is %s", app, code, title, where)
	}
	return toastErr, "Couldn't switch to " + app + ": " + title + " is " + where
}

// tabTitle is the title a's terminal shows: Claude's session title, never
// one you or the chief gave the agent.
func tabTitle(a model.Agent) string {
	if a.TitleSource.Given() {
		return a.SessionTitle
	}
	return a.Title
}

// whereIs says where a runs, as far as attn knows: tty and folder.
func whereIs(a model.Agent) string {
	if tty := strings.TrimPrefix(a.TTY, "/dev/"); tty != "" {
		return "on " + tty + ", in " + a.Folder
	}
	return "in " + a.Folder
}

// quote is a title as a toast quotes it, cut to fit.
func quote(title string) string {
	return "“" + ansi.Truncate(title, maxToastTitle, "…") + "”"
}

// enterHint is the status bar's word for Enter on a: where it goes, or,
// when attn can't focus or open its tab, what it tells you. An attn-hosted
// agent, when the board shows agents in its place, is brought here while a
// toast offers it (onEnter's order), gone to where a terminal shows it,
// zoomed from the board's split, or else opened here in place of the board;
// otherwise Enter does what o does. On a narrow screen it may read the agent instead
// (readsInstead).
func (m Model) enterHint(a model.Agent) string {
	switch {
	case m.readsInstead(a):
		return "transcript →"
	case m.showsHere(a) && m.offered(a):
		return "bring it here"
	case m.zooms(a):
		return "zoom"
	case m.showsHere(a) && openElsewhere(a):
		return "go to it ↗"
	case m.showsHere(a):
		return "open here"
	case asOpened(a).Hosted():
		return m.tabHint(a)
	}
	return m.ownTabHint(a)
}

// ownTabHint is the word for going to a, which attn doesn't host.
func (m Model) ownTabHint(a model.Agent) string {
	switch {
	case m.focus.CanFocus(a):
		return "go to its " + a.Terminal.Name() + " tab ↗"
	case unshown(a):
		return "how to open it"
	}
	return "where is it"
}

// tabHint is the word for o on attn-hosted a (or the attn tmux run showing
// it, asOpened): a terminal showing it is gone to, wherever it is (a tab, a
// board's split or own tab); else a tab opens if the board's terminal can;
// else it says how to open it. On one attn doesn't host, o goes to its tab.
func (m Model) tabHint(a model.Agent) string {
	switch {
	case !asOpened(a).Hosted():
		return m.ownTabHint(a)
	case openElsewhere(a):
		return "go to it ↗"
	case m.here.CanOpen():
		return "open in a tab ↗"
	}
	return "how to open it"
}

// opensTab reports whether o does something Enter doesn't for a: an
// attn-hosted agent, open nowhere, that Enter opens here and o in a tab. Not
// when Enter goes to the terminal showing it or zooms the board's split (o
// brings the split forward with the agent beside the board), nor when Enter
// already does o's job, nor when o would only say how to open it. Where Enter reads
// the agent instead (readsInstead), o is what goes to it.
func (m Model) opensTab(a model.Agent) bool {
	return m.readsInstead(a) || m.showsHere(a) && !openElsewhere(a) && m.here.CanOpen()
}

// tabPair is o's hint, beside Enter's, when it does more than Enter.
func (m Model) tabPair(a model.Agent) []string {
	if !m.opensTab(a) {
		return nil
	}
	return m.keys.pair(keys.OpenTab, m.tabHint(a))
}

// splits reports whether the split key opens a beside the board: an
// attn-hosted agent, or one an attn tmux run shows (asOpened), in a
// terminal that splits, or opens windows for it.
func (m Model) splits(a model.Agent) bool { return asOpened(a).Hosted() && m.here.CanSplit() }

// besideIs is the word for what opens beside the board: a split, or a window
// where its terminal can't split.
func (m Model) besideIs() string {
	if m.here.OpensWindows() {
		return "window"
	}
	return "split"
}

// besideMsg is the result of opening a split beside the board: the agent
// in attn attach, or a shell in its folder in attn shell; unzoom means the
// board's split reopened on the agent Enter zoomed.
type besideMsg struct {
	agent  model.Agent
	verb   terminal.Verb
	err    error
	unzoom bool
}

// onBeside opens a split beside the board for the current agent running
// verb: attn attach for an attn-hosted agent, attn shell for any. If it
// can't, a toast says why and gives the manual command. One at a time, with
// Enter.
func (m Model) onBeside(verb terminal.Verb) (tea.Model, tea.Cmd) {
	a, ok := m.current()
	switch {
	case !ok:
		return m, nil
	case m.opening != nil:
		return m.stillOpening()
	}
	clean := cleanAgent(a)
	switch {
	case verb == terminal.Shell && a.Remote():
		m.addToast(toastInfo, m.remoteShell(clean))
		return m, nil
	case verb == terminal.Attach && a.Remote() && !enters(a):
		m.addToast(toastInfo, remoteNoTab(clean))
		return m, nil
	case verb == terminal.Attach && a.Activity == model.ActivityEnded:
		m.addToast(toastInfo, quote(clean.Title)+" has ended: there is nothing to open beside the board")
		return m, nil
	case verb == terminal.Attach && unshown(a):
		m.addToast(toastInfo, backgroundNoTab(clean))
		return m, nil
	case verb == terminal.Attach && !asOpened(a).Hosted():
		m.addToast(toastInfo, "Only the agents attn started open beside the board: "+quote(clean.Title)+" is "+where(clean))
		return m, nil
	case !m.here.CanSplit():
		m.addToast(m.openFallback(cleanAgent(target(a, verb)), verb, true, terminal.ErrCantOpen))
		return m, nil
	}
	return m.beside(a, verb, false)
}

// target is what verb runs on for a: attn attach on a, or on the attn tmux
// run showing it (asOpened); attn shell in a's own folder.
func target(a model.Agent, verb terminal.Verb) model.Agent {
	if verb == terminal.Attach {
		return asOpened(a)
	}
	return a
}

// beside opens a split beside the board for a running verb, or shows a in
// the existing split; unzoom reopens the split Enter zoomed a from, now the
// board is back. Showing a there withdraws any toast offering to bring it
// here: in the board's split, a is Enter's to zoom. A shell moves no agent
// and leaves the offer.
func (m Model) beside(a model.Agent, verb terminal.Verb, unzoom bool) (tea.Model, tea.Cmd) {
	here, setting, view, title, on := m.here, m.statusLine, m.lineView(), quote(cleanAgent(a).Title), target(a, verb)
	open := func(ctx context.Context, a model.Agent) error { return here.Split(ctx, a, setting, view) }
	what := "Opening " + title + " beside the board"
	if verb == terminal.Shell {
		open, what = here.Shell, "Opening a shell in the folder of "+title
	}
	if verb == terminal.Attach {
		m.withdraw(a)
	}
	return m.beginOpening(what,
		func(ctx context.Context) error { return open(ctx, on) },
		func(err error) tea.Msg { return besideMsg{agent: a, verb: verb, err: err, unzoom: unzoom} })
}

// onBesideOpened reports a failed split; success needs no message. The
// split Enter zoomed an agent from stays closed, silently, if the agent's
// run ended meanwhile: you ended it (/exit), and the board shows it ended.
func (m Model) onBesideOpened(msg besideMsg) (tea.Model, tea.Cmd) {
	m.endOpening()
	ended := msg.unzoom && errors.Is(msg.err, terminal.ErrRunEnded)
	if msg.err != nil && !ended {
		m.addToast(m.openFallback(cleanAgent(target(msg.agent, msg.verb)), msg.verb, true, msg.err))
	}
	return m, nil
}

// where says where a, an agent attn didn't start, runs: terminal, tty and
// folder.
func where(a model.Agent) string {
	if name := a.Terminal.Name(); name != "" {
		return "in " + name + ", " + whereIs(a)
	}
	return whereIs(a)
}

// openFallback is a toast for when attn couldn't open a tab or split
// (beside) for a running verb (attn attach or attn shell): the manual
// command, whole on its line, then why in the board's own words. An ended
// run has no command.
func (m Model) openFallback(a model.Agent, verb terminal.Verb, beside bool, err error) (toastKind, string) {
	title, app := quote(a.Title), orName(m.here.App().Name(), "this terminal")
	command := "attn " + string(verb) + " " + a.ID + " opens " + title + " in a terminal"
	if verb == terminal.Shell {
		command = "attn shell " + a.ID + " opens a shell in the folder of " + title
	}
	what := "a tab"
	if beside {
		what = "a " + m.besideIs()
	}
	switch {
	case errors.Is(err, terminal.ErrRunEnded):
		return toastInfo, title + " has ended: attn's tmux no longer runs it"
	case errors.Is(err, terminal.ErrShownNotFocused):
		return notFocused(title, app, m.besideIs(), err)
	case errors.Is(err, terminal.ErrShownElsewhere):
		return toastInfo, m.elsewhere(title, false)
	case errors.Is(err, terminal.ErrNoFolder) && a.Cwd == "":
		return toastInfo, "attn doesn't know the folder of " + title + ": there is no shell to open"
	case errors.Is(err, terminal.ErrNoFolder):
		return toastInfo, title + "'s folder is gone: there is no shell to open in " + a.Cwd
	case errors.Is(err, terminal.ErrTmuxStuck):
		return toastErr, command + ": attn's tmux didn't answer, so attn stopped. Try again in a moment"
	case errors.Is(err, terminal.ErrCantOpen) && !beside:
		return toastInfo, hostedNoTab(a)
	case errors.Is(err, terminal.ErrCantOpen):
		return toastInfo, command + ": attn can't split panes in " + app
	case errors.Is(err, terminal.ErrNotPermitted):
		return toastErr, command + ". macOS doesn't let attn control " + app +
			": allow it in System Settings › Privacy & Security › Automation, under the terminal attn runs in"
	case errors.Is(err, terminal.ErrRemoteControlOff):
		return toastErr, title + " is in front in its Rex session. " + remoteControlOff
	case errors.Is(err, terminal.ErrAppClosed):
		return toastErr, "Rex isn't open: " + title + " is in front in its Rex session"
	case errors.Is(err, terminal.ErrNotListening):
		return toastInfo, command + ". " + notListening
	case errors.Is(err, terminal.ErrPath):
		return toastErr, command + ": attn's own path has a space or a character a terminal's command line would change, so it can't open " + what
	case errors.Is(err, terminal.ErrNotFound):
		return toastErr, command + ": attn couldn't find its own window in " + app + " to open " + what + " in"
	case errors.Is(err, context.DeadlineExceeded): // openBudget, or a call within it, ran out
		return toastErr, command + ": nothing answered " + answerTime(app) + ", so attn stopped" + asked(app)
	}
	if code, ok := failureCode(err); ok {
		return toastErr, fmt.Sprintf("Couldn't open %s in %s (%s): %s", what, app, code, command)
	}
	return toastErr, "Couldn't open " + what + " in " + app + ": " + command
}

// notFocused says that title is in the split (or window: beside) beside the
// board, which attn couldn't bring forward in app, and why, in the board's own
// words. It never gives the opening command, which would pull it out of there.
func notFocused(title, app, beside string, err error) (toastKind, string) {
	shown := title + " is in the " + beside + " beside the board, but attn couldn't bring it to the front: "
	switch {
	case errors.Is(err, terminal.ErrWindowBehind):
		return toastInfo, shown + "switch to it yourself"
	case errors.Is(err, terminal.ErrNotPermitted):
		return toastErr, shown + "macOS doesn't let attn control " + app +
			": allow it in System Settings › Privacy & Security › Automation, under the terminal attn runs in"
	case errors.Is(err, context.DeadlineExceeded):
		return toastErr, shown + app + " didn't answer in time" + asked(app)
	}
	if code, ok := failureCode(err); ok {
		return toastErr, shown + code
	}
	return toastErr, shown + app + " didn't do it"
}

// elsewhere says that attn-hosted title is open in a terminal attn can't
// bring forward: go there yourself or, when the board shows agents in its
// place, bring it here with Enter (again: after an Enter that said so). The
// toast carries the offer (offerHere). Elsewhere it is open in one place,
// so o opens it from here once you detach it there.
func (m Model) elsewhere(title string, again bool) string {
	if m.offersHere() {
		brings := "brings it here"
		if again {
			brings = "again " + brings
		}
		return title + " is open in another terminal: go there, or " + m.keys.says(keys.GoToTab, brings)
	}
	retry := "try again"
	if key := m.keys.cap(m.goesToTerminal()); key != "" {
		retry = "press " + key + " again"
	}
	return title + " is open in another terminal: go there, or detach it (" + tmux.DetachKey + ") and " + retry
}

// offersHere reports whether a toast saying an attn-hosted agent is open in
// an unreachable terminal offers Enter to bring it here: when the board
// shows agents in its place and Enter has a key.
func (m Model) offersHere() bool { return m.here.InPlace() && m.keys.cap(keys.GoToTab) != "" }

// offerHere toasts text of kind about attn-hosted a, open in a terminal
// attn can't bring forward; if it offers to bring it here (offersHere),
// Enter on a does so while the toast shows (bringHere). o, b and u on a
// withdraw the offer as they start moving it, so Enter looks again; keys
// that move nothing (s, or one that only says why it can't) leave it.
func (m *Model) offerHere(a model.Agent, kind toastKind, text string) {
	t := toast{text: text, kind: kind, at: m.now}
	if m.offersHere() {
		t.offers = a.ID
	}
	m.push(t)
}

// offered reports whether a showing toast offers to bring a here.
func (m Model) offered(a model.Agent) bool {
	return slices.ContainsFunc(m.toasts, func(t toast) bool { return t.offers == a.ID })
}

// bringHere shows a in the board's terminal, taking it from the terminal
// attn couldn't bring forward, as the offering toast said; the toast goes,
// its job done. attn attach takes a from anywhere.
func (m Model) bringHere(a model.Agent) (tea.Model, tea.Cmd) {
	m.withdraw(a)
	return m.showHere(a, asOpened(a).ID, false)
}

// withdraw removes the toasts offering to bring a here. The toasts are
// cloned first because an earlier copy of the Model still shows them.
func (m *Model) withdraw(a model.Agent) {
	m.toasts = slices.DeleteFunc(slices.Clone(m.toasts), func(t toast) bool { return t.offers == a.ID })
}

// goesToTerminal is the binding that opens a tab for an attn-hosted agent
// no terminal shows: o when Enter shows such an agent here, else Enter.
func (m Model) goesToTerminal() string {
	if m.here.InPlace() {
		return keys.OpenTab
	}
	return keys.GoToTab
}

// asked is what a toast adds when app didn't answer in time: macOS holds
// attn's first script for an app until you answer whether attn may control
// it, which outlasts openBudget. Rex, reached through its CLI, runs no
// script, so macOS asks nothing.
func asked(app string) string {
	if !scripted(app) {
		return ""
	}
	return ". If macOS asks whether attn may control " + app + ", allow it, then try again"
}

// scripted reports whether attn drives app by AppleScript, rather than by the
// app's own command or, for Ghostty on Linux, the session bus.
func scripted(app string) bool {
	if app == model.TerminalGhostty.Name() {
		return terminal.Scriptable
	}
	return app != model.TerminalRex.Name() && app != model.TerminalKitty.Name() && app != model.TerminalWezTerm.Name()
}

// remoteControlOff is the toast when Rex brought an agent's tab to the front
// of its session: Rex's app shows it for attn only with Remote Control on.
// It's phrased as a condition, since the app may already show that session
// and a board outside Rex can't tell.
const remoteControlOff = "If Rex shows another tab, turn on Remote Control in Rex's Settings, under Rex Server: Rex switches tabs for attn only with it on"

// notRaised, windowBehind and notListening are the toasts' words where WezTerm
// won't raise a window, where the desktop didn't, and where kitty takes no commands yet.
const (
	notRaised    = "WezTerm brings a tab forward in its own window only: switch to that window yourself"
	windowBehind = "attn couldn't bring that window forward: switch to it yourself"
	notListening = "To let attn switch and open kitty tabs, add allow_remote_control socket-only and listen_on unix:/tmp/kitty to kitty.conf, and restart kitty"
)

// answerTime is how long a toast says app had to answer: Enter's whole
// bound (openBudget), which an iTerm2 or Ghostty script outlasts; Rex's CLI
// calls end sooner (rex.CLI.Run), so for Rex just "in time".
func answerTime(app string) string {
	if !scripted(app) {
		return "in time"
	}
	return "in " + openBudget.String()
}

// failureCode distinguishes failures with no wording of their own by the
// error's code: Rex's CLI exit status or AppleScript's error number. Never
// the error's own words, which would be Rex's or AppleScript's.
func failureCode(err error) (string, bool) {
	if cli, ok := errors.AsType[*rex.CLIError](err); ok {
		return fmt.Sprintf("rex exited %d", cli.Exit.Code), true
	}
	if cli, ok := errors.AsType[*terminal.CLIError](err); ok {
		return fmt.Sprintf("%s exited %d", cli.Command, cli.Exit.Code), true
	}
	if n, ok := terminal.ErrorNumber(err); ok {
		return fmt.Sprintf("AppleScript error %d", n), true
	}
	return "", false
}
