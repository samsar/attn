package tui

import (
	"context"
	"errors"
	"maps"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/model"
)

// An agent you mark done or drop has its process ended by attn, which its
// toast says as it begins. Should that process not exit in the time the daemon
// gives it, the board that ended it says so in one more toast, with the command
// that ends it: how what you did went, not news. Archived says it from then on,
// which is where you find it with no board open.

const (
	// exitLookAfter is when the board first looks whether a process attn ended
	// has exited: once the daemon has had its 70 s to tell, and a poll.
	exitLookAfter = 75 * time.Second
	// exitLookAgain is the delay before looking again while the daemon can't
	// tell yet: it restarted, and began the wait again, or a host is silent.
	exitLookAgain = 15 * time.Second
	// exitLooks is how many looks the board takes, about five minutes' worth.
	exitLooks = 16
)

// exitWatch is a process attn ends that the board watches exit: its agent, the
// run it is, and the looks taken.
type exitWatch struct {
	agent, run string
	looks      int
}

type (
	// exitLookMsg: time to look at a watched exit.
	exitLookMsg struct {
		watch exitWatch
	}
	// exitSeenMsg is the watched agent as a look found it, or why it failed.
	exitSeenMsg struct {
		watch exitWatch
		agent model.Agent
		err   error
	}
)

// watchExit watches run, agent id's, which attn ends, exit; nil while the board
// watches it already, or has said that it hasn't.
func (m *Model) watchExit(id, run string) tea.Cmd {
	if m.exits[id] == run {
		return nil
	}
	exits := maps.Clone(m.exits)
	if exits == nil {
		exits = map[string]string{}
	}
	exits[id] = run
	m.exits = exits
	return m.later(exitLookAfter, exitLookMsg{watch: exitWatch{agent: id, run: run}})
}

// unwatchExit forgets the exit watched of agent id.
func (m *Model) unwatchExit(id string) {
	m.exits = maps.Clone(m.exits)
	delete(m.exits, id)
}

// lookAtExit reads w's agent, unless a later run of its is watched instead.
func (m Model) lookAtExit(w exitWatch) tea.Cmd {
	if m.exits[w.agent] != w.run {
		return nil
	}
	ctx, api := m.ctx, m.api
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		d, err := api.Agent(ctx, w.agent)
		return exitSeenMsg{watch: w, agent: d.Agent, err: err}
	}
}

// onExitSeen takes a look at a watched exit: exited, or its agent back on the
// board, it says nothing; not exited, it says so once, and how to end it; not
// known yet, it looks again, exitLooks times at most.
func (m Model) onExitSeen(msg exitSeenMsg) (tea.Model, tea.Cmd) {
	w, a := msg.watch, cleanAgent(msg.agent)
	switch {
	case m.exits[w.agent] != w.run, errors.Is(msg.err, context.Canceled):
		return m, nil
	case msg.err != nil && refused(msg.err), msg.err == nil && (a.Left == nil || a.Activity == model.ActivityEnded):
		m.unwatchExit(w.agent)
		return m, nil
	case msg.err == nil && a.Left.NotExited != nil && a.Left.NotExited.Unsure == "":
		m.addErrToast("", a, a.NotExitedNews(*a.Left.NotExited))
		return m, nil
	}
	if w.looks++; w.looks >= exitLooks {
		m.unwatchExit(w.agent)
		return m, nil
	}
	return m, m.later(exitLookAgain, exitLookMsg{watch: w})
}
