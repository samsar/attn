package tui

import (
	"context"
	"errors"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal"
)

// u brings back an agent whose process ended: the daemon resumes its
// conversation in attn's tmux, from the board or Archived; an agent whose
// conversation never began (no transcript) starts afresh. The pick-up panel
// remains for agents attn can't resume here (no conversation, or no tmux).
// Once back, u opens it in the board's split, as b does, where the terminal
// splits; likewise for an attn-hosted agent brought back from Archived whose
// Claude still runs. Resumes the daemon does on its own during recovery open
// nothing.

// resumedMsg is the result of u: resume's answer, then, when shown beside the
// board, what was shown (the agent, or its run until Claude lists it) and why
// the split failed, if it did.
type resumedMsg struct {
	acted    actedMsg
	beside   *model.Agent
	splitErr error
}

// resumesBeside reports whether u on a opens it in the board's split once
// back: in a splitting terminal, when u restarts a's Claude or brings an
// attn-hosted agent back from Archived. On the board, u on a held agent
// whose Claude runs only changes its state.
func (m Model) resumesBeside(a model.Agent) bool {
	if !m.here.CanSplit() || !slices.Contains(a.Actions, model.ActionResume) {
		return false
	}
	return !live(a) || a.Hosted() && !a.State.OnBoard()
}

// onBringBack has the daemon resume a (or unarchive an attn-hosted agent
// whose Claude still runs), then shows it in the board's split within
// openBudget where the terminal splits. Like Enter, b, s and N it runs one at
// a time, toasting after half a second, since the daemon reads the login
// shell's environment and waits for Claude to list the conversation. Starting
// withdraws any toast offering to bring a here: in the split, Enter zooms it.
func (m Model) onBringBack(a model.Agent) (tea.Model, tea.Cmd) {
	if m.opening != nil {
		return m.stillOpening()
	}
	i := slices.IndexFunc(m.actions, func(act model.Action) bool { return act.Name == model.ActionResume })
	if i < 0 {
		return m, nil
	}
	m.withdraw(a)
	act, ctx, api, here, beside, setting, view := m.actions[i], m.ctx, m.api, m.here, m.resumesBeside(a), m.statusLine, m.lineView()
	what := "Resuming “" + a.Title + "” " + runsIn(a)
	if live(a) {
		what = "Bringing “" + a.Title + "” back beside the board"
	}
	return m.begin(what, func() tea.Msg {
		res, err := api.Act(ctx, a.ID, model.ActionResume, model.ActionRequest{}, client.NewIdempotencyKey())
		msg := resumedMsg{acted: actedMsg{action: act, agent: a, res: res, err: err}}
		if target, ok := besideTarget(res); err == nil && beside && ok {
			msg.beside = &target
			msg.splitErr = within(ctx, openBudget, func(ctx context.Context) error { return here.Split(ctx, target, setting, view) })
		}
		return msg
	})
}

// besideTarget is what u shows beside the board once res brought its agent
// back: the agent once it runs in attn's tmux, else the resume's run until
// Claude lists it (attn attach takes either), on the host its id names.
// False if it isn't in attn's tmux.
func besideTarget(res model.ActionResult) (model.Agent, bool) {
	a, op := res.Agent, res.Operation
	switch {
	case live(a) && a.Hosted() && a.RunID != "":
		return a, true
	case op != nil && op.State == model.OperationStarting && op.Run != "":
		run := model.Agent{ID: op.Run, RunID: op.Run, Runtime: model.RuntimeTmux, Title: a.Title}
		if host, _, ok := strings.Cut(op.Run, "/"); ok {
			run.Host = host
		}
		return run, true
	}
	return model.Agent{}, false
}

// onResumed reports how u went: back beside the board, or back in attn's
// tmux with how to open it and why the split failed. An agent with no prior
// conversation says why it started afresh. A refusal shows the pick-up panel
// where attn can't resume, else the daemon's reason.
func (m Model) onResumed(msg resumedMsg) (tea.Model, tea.Cmd) {
	m.endOpening()
	if msg.acted.err != nil {
		return m.onActed(msg.acted)
	}
	a, title := cleanAgent(msg.acted.res.Agent), "“"+msg.acted.agent.Title+"”"
	fresh := msg.acted.res.Operation != nil && msg.acted.res.Operation.Fresh
	var cmd tea.Cmd
	switch {
	case msg.beside != nil && (msg.splitErr == nil || errors.Is(msg.splitErr, terminal.ErrShownNotFocused)):
		cmd = m.sayBeside(a, title, fresh)
	case live(msg.acted.agent):
		cmd = m.sayActed(msg.acted)
	case a.Activity == model.ActivityEnded:
		cmd = m.sayResuming(a, title, fresh)
	default:
		cmd = m.sayResumed(a, title, fresh)
	}
	if msg.splitErr != nil {
		m.addToast(m.openFallback(cleanAgent(*msg.beside), terminal.Attach, true, msg.splitErr))
	}
	return m, cmd
}

// runsIn says where a resumed agent runs: in attn's tmux here, or on its
// host.
func runsIn(a model.Agent) string {
	if a.Remote() {
		return "on " + a.Host
	}
	return "in attn's tmux"
}

// whyFresh is what a toast says, in place of the agent's state, about an
// agent started afresh.
const whyFresh = "it had no conversation yet"

// sayBeside says that a, which u brought back, is beside the board: back or
// resuming, or started fresh. From Archived, the view returns to the board
// with a selected; an agent you archived stays in Archived until its harness
// shows it.
func (m *Model) sayBeside(a model.Agent, title string, fresh bool) tea.Cmd {
	starting := a.Activity == model.ActivityEnded
	beside, comma := " beside the board", ","
	if a.Remote() {
		beside, comma = " on "+a.Host+","+beside, ""
	}
	h := m.harnessWords(a)
	back, how, waiting := title+" is back"+comma+beside, shown(a), h.Word+" is starting"
	switch {
	case fresh && starting:
		back, how, waiting = title+" is starting again"+beside, whyFresh, whyFresh
	case fresh:
		back, how = title+" started again"+beside, whyFresh
	case starting:
		back = title + " is resuming" + beside
	}
	switch {
	case !a.State.OnBoard():
		m.addToast(toastInfo, back+": it's on the board once "+h.Word+" "+h.Shows)
	case m.archived.open:
		if m.open.id == "" {
			m.archived = archivedView{}
		}
		cmd := m.broughtBack(a, back+": "+how)
		if _, _, ok := m.find(a.ID); ok {
			m.follow()
		}
		return cmd
	case starting:
		m.addToast(toastInfo, back+": "+waiting)
	default:
		m.addToast(toastOK, back+": "+how)
	}
	return m.requestFetch()
}

// sayResumed says that a is back (or, fresh, restarted) in attn's tmux and how
// to open it; from Archived, a is selected on the board.
func (m *Model) sayResumed(a model.Agent, title string, fresh bool) tea.Cmd {
	back, how := title+" is back", shown(a)
	if fresh {
		back, how = title+" started again", whyFresh
	}
	if m.archived.open && a.State.OnBoard() {
		return m.broughtBack(a, back+" on the board, "+runsIn(a)+": "+how)
	}
	text := back + " " + runsIn(a) + ": " + how
	if opens := m.keys.says(keys.GoToTab, "opens it"); opens != "" {
		text += "; " + opens
	}
	m.addToast(toastOK, text)
	return m.requestFetch()
}

// sayResuming says that a is still resuming (or, fresh, starting) because
// its harness hasn't shown it yet; an agent you archived reaches the board
// only once it does.
func (m *Model) sayResuming(a model.Agent, title string, fresh bool) tea.Cmd {
	h := m.harnessWords(a)
	doing, how, waiting := title+" is resuming", shown(a), h.Word+" is starting"
	if fresh {
		doing, how, waiting = title+" is starting again", whyFresh, whyFresh
	}
	switch {
	case !a.State.OnBoard():
		m.addToast(toastInfo, doing+" "+runsIn(a)+": it's on the board once "+h.Word+" "+h.Shows)
	case m.archived.open:
		return m.broughtBack(a, doing+" on the board, "+runsIn(a)+": "+how)
	default:
		m.addToast(toastInfo, doing+" "+runsIn(a)+": "+waiting)
	}
	return m.requestFetch()
}
