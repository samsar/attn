package tui

import (
	"cmp"
	"errors"
	"sync/atomic"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal"
	"github.com/samsar/attn/internal/textutil"
)

// Enter shows an attn-hosted agent in the board's own terminal: the board
// hands its terminal to attn attach via Bubble Tea's Exec (which leaves
// and restores the alternate screen and modes; the tab status stays,
// tabstatus.go) and takes it back when the agent detaches (ctrl+\) or its
// Claude exits. The model and timers wait meanwhile, but the watch stream
// is still read, its news delivered as one message.

// backMsg: the board has its terminal back from attn attach, which showed
// agent in its place; err is why that failed; zoomed means it came from the
// board's split, which reopens on it; held, that the terminal holds the
// board's frame until the board has drawn itself again (screen.go).
type backMsg struct {
	agent  model.Agent
	err    error
	zoomed bool
	held   bool
}

// redrawnMsg comes after the board drew itself back from attn attach:
// Bubble Tea takes messages one at a time, drawing the board after each, so
// its view is the board's again, not the blank one it drew as it let go.
type redrawnMsg struct{}

// heldBack is a handover whose terminal holds the board's frame from the
// moment attn attach has ended and the frame is written (screen.holdBack).
type heldBack struct {
	*terminal.Handover
	out *screen
}

func (h heldBack) Run() error {
	return errors.Join(h.Handover.Run(), h.out.holdBack())
}

// unlessQuitting is a handover that does nothing where the board quits
// before it begins, as it can by a ctrl+c right behind what asked for it.
type unlessQuitting struct {
	tea.ExecCommand
	quits *atomic.Bool
}

func (u unlessQuitting) Run() error {
	if u.quits.Load() {
		return nil
	}
	return u.ExecCommand.Run()
}

// showHere hands the board's terminal to attn attach on id (a's, its run's,
// or the attn tmux run showing a, asOpened) until attn-hosted a detaches or
// ends; attn attach takes it from any terminal showing it and marks it read.
// Meanwhile the board's modes are restored to the terminal's and its scheme
// notices are off (scheme.go). With synchronized updates, each side's last
// frame is held until the other's first, so no main-screen frame flashes
// between (screen.go). zoomed means the board's split showed a and reopens
// afterwards (onBack); it travels in the handover's message so nothing
// outlives the handover. One at a time with o, b, s and N.
func (m Model) showHere(a model.Agent, id string, zoomed bool) (tea.Model, tea.Cmd) {
	return m.handOver(a, id, zoomed, m.syncs && m.out != nil)
}

// handOver is showHere, holding the board's frame (held) until the agent's
// first: its attn attach takes it from there, over ssh too, where the
// update's sequences pass through.
func (m Model) handOver(a model.Agent, id string, zoomed, held bool) (tea.Model, tea.Cmd) {
	h, err := m.here.Handover(m.ctx, id, held)
	if err != nil {
		m.addToast(m.openFallback(cleanAgent(asOpened(a)), terminal.Attach, false, err))
		return m, nil
	}
	return m.lend(h, "Opening "+quote(cleanAgent(a).Title)+" here", held, func(err error) tea.Msg { return backMsg{agent: a, err: err, zoomed: zoomed, held: held} })
}

// lend hands the board's terminal to h, which does what, until it ends
// (back): the board's modes are the terminal's meanwhile, then the board's
// again, with its title, around what h writes itself. held has the terminal
// keep the board's frame until h's first ends that update, and h draw the
// board back.
func (m Model) lend(h *terminal.Handover, what string, held bool, back func(error) tea.Msg) (Model, tea.Cmd) {
	h.Before = ansi.ResetModeLightDark + m.scroll.restore() + h.Before
	h.After += m.scroll.resend() + ansi.SetModeLightDark + m.titledAgain()
	m.openings++
	m.opening = &opening{seq: m.openings, what: what}
	var run tea.ExecCommand = h
	if held {
		m.out.hold()
		// The frame Bubble Tea draws as it lets go, and again first once it has
		// the terminal back.
		h.Back = m.lastFrame()
		run = heldBack{Handover: h, out: m.out}
	}
	return m, tea.Exec(unlessQuitting{run, m.quits}, back)
}

// takeBack takes the terminal back from what it was lent to: clock and
// toasts brought to now, changes fetched at once rather than waiting for the
// watch stream, and the terminal background queried again since the scheme
// may have changed while notices were off (scheme.go).
func (m *Model) takeBack(held bool) tea.Cmd {
	m.endOpening()
	m.now = m.clock()
	m.renews.keyed = m.now // a key just brought you back
	m.expireToasts()
	m.termBg.owed = true
	fetch := tea.Batch(m.requestFetch(), m.askSoon())
	if held {
		fetch = tea.Batch(fetch, func() tea.Msg { return redrawnMsg{} })
	}
	return fetch
}

// onBack takes the terminal back (takeBack): the board as it was, the agent
// selected. A failed attach says why. Back from a zoom, the board's split
// reopens on the agent as b does (beside), so zooming out undoes the zoom;
// Split checks whether the run still runs and opens nothing for an ended
// one.
func (m Model) onBack(msg backMsg) (tea.Model, tea.Cmd) {
	fetch := m.takeBack(msg.held)
	if msg.err != nil {
		m.addToast(toastErr, notShown(cleanAgent(msg.agent), msg.err))
	}
	if !msg.zoomed {
		return m, fetch
	}
	next, split := m.beside(msg.agent, terminal.Attach, true)
	return next, tea.Batch(fetch, split)
}

// onRedrawn ends the terminal's hold once the board has drawn itself back,
// with a frame Bubble Tea redraws whole, so one comes even if the board
// looks as the held frame does.
func (m Model) onRedrawn() (tea.Model, tea.Cmd) {
	if m.out == nil {
		return m, nil
	}
	m.out.release()
	return m, tea.ClearScreen
}

// notShown says why the board couldn't show a in its place: attn attach's
// last words (its own or tmux's), or why ssh to its host failed, else how it
// ended.
func notShown(a model.Agent, err error) string {
	why, host := cleanErr(err), ""
	if a.Remote() {
		host = a.Host
	}
	if h, ok := errors.AsType[*terminal.HandoverError](err); ok {
		why = cmp.Or(textutil.Clean(h.Why(host), 200), why)
	}
	return "Couldn't show " + quote(a.Title) + " here: " + why
}
