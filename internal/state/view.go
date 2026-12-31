package state

import (
	"cmp"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// detailDue is the detail of an agent whose time came after its run had
// ended.
const detailDue = "ended · its time came"

// exitDetail is the detail of an agent whose process ended without you
// ending it.
var exitDetail = map[model.Exit]string{
	model.ExitClosed:   "ended · its terminal closed, or it was stopped",
	model.ExitVanished: "ended · it crashed or was killed",
}

// view returns a as clients see it. An agent needs you when its process
// ended without you ending it, when attn couldn't resume it, while attn is
// bringing it back, and when it came due with its run gone (you asked to be
// reminded now).
func (s *State) view(a agent) model.Agent {
	rec := a.rec
	st := model.StateOf(rec.Intent.Kind, a.activity)
	because, since := a.because, a.since
	switch {
	case a.reminds():
		st, because, since = model.StateNeedsYou, model.BecauseExited, rec.Intent.At
	case a.exited(), a.unresumed(), s.comingBack(a, st):
		st, because = model.StateNeedsYou, model.BecauseExited
	case rec.Intent.Kind != model.IntentActive:
		since = rec.Intent.At
	}
	var pending *model.Pending
	if a.pending != (model.Pending{}) && st == model.StateNeedsYou {
		pending = &a.pending
	}
	var heard time.Time
	if a.run != "" {
		heard = s.heard[a.run]
	}
	v := model.Agent{
		ID:          rec.ID,
		Title:       rec.Title,
		TitleSource: rec.TitleSource,
		Goal:        rec.Card.Goal,
		DoneWhen:    rec.Card.DoneWhen,
		CreatedAt:   rec.CreatedAt,
		Folder:      folderOf(rec.Cwd, s.opts.HomeDir),
		Cwd:         rec.Cwd,
		Host:        rec.Host,
		Harness:     rec.Harness,
		Kind:        rec.Kind,
		PID:         a.pid,
		TTY:         a.tty,
		Terminal:    a.terminal,
		TerminalID:  a.terminalID,
		Runtime:     a.runtime(),
		RunID:       a.runID,
		Attached:    a.attached,
		AttachedIn:  a.attachedIn,
		Job:         a.job(),
		ShownBy:     a.shownByView(),
		Tab:         a.tabView(),
		Busy:        s.busyOf(a),
		SessionID:   rec.SessionID,
		State:       st,
		Intent:      rec.Intent.Kind,
		Activity:    a.activity,
		Because:     because,
		Lost:        s.lostOf(a, st),
		WaitingOn:   rec.Intent.WaitingOn,
		Note:        rec.Intent.Note,
		Until:       rec.Intent.Until,
		Detail:      s.moveDetail(a, s.restartDetail(a, cmp.Or(s.noteOf(a, st), s.transcriptDetail(a, st, detail(a, st))))),
		Display:     model.DisplayFor(st, because),
		Since:       since,
		Left:        leftOf(st, rec, since),
		Unread:      rec.AttentionSeq > rec.SeenThrough,
		Pending:     pending,
		Turn:        turnOf(a),
		HeardAt:     heard,
		Context:     a.contextView(),
		Model:       a.modelView(),
		Spent:       a.spentView(),
		Version:     a.version,
		Restart:     s.restartView(a),
		Move:        s.moveView(a),
		Parent:      s.parentOf(a),
		Task:        s.taskOf[rec.ID],
		Actions:     actionsFor(st, rec, a.activity != model.ActivityEnded, s.resumable(a)),
		// Set only while its host doesn't answer and its machine isn't running.
		Machine:      a.machine,
		MachineSince: a.machineSince,
	}
	return withGivenTitle(v, rec.Card)
}

// leftOf returns how and when an agent in state st left the board, or nil while
// on it. Done means you or the chief marked it, or its hooks said you ended its
// session; ended while active means its process ended on its own.
func leftOf(st model.State, rec store.Agent, since time.Time) *model.Left {
	switch st {
	case model.StateDone:
		how := model.LeftMarkedDone
		switch rec.Intent.By {
		case store.SourceHook:
			how = model.LeftEndedSession
		case store.SourceChief:
			how = model.LeftChiefDone
		case store.SourceYou, store.SourcePoll, store.SourceTimer, store.SourceAttn, store.SourceAgent:
		}
		return &model.Left{How: how, At: since}
	case model.StateDropped:
		if rec.Intent.By == store.SourceChief {
			return &model.Left{How: model.LeftChiefDropped, At: since}
		}
		return &model.Left{How: model.LeftDropped, At: since}
	case model.StateEnded:
		return &model.Left{How: model.LeftProcessEnded, At: since}
	case model.StateNeedsYou, model.StateRunning, model.StateUnknown, model.StateWaiting, model.StatePaused:
	}
	return nil
}

// withGivenTitle returns v with the title on card, when you or the chief gave
// one, in place of Claude's, which it keeps as its session's title.
func withGivenTitle(v model.Agent, card store.Card) model.Agent {
	if card.Title == "" {
		return v
	}
	v.SessionTitle, v.SessionTitleSource = v.Title, v.TitleSource
	v.Title, v.TitleSource = card.Title, model.TitleFromYou
	if card.TitleBy == model.AuthorChief {
		v.TitleSource = model.TitleFromChief
	}
	return v
}

// runtime returns what hosts a's live run: attn's tmux for a run it has an
// id for, none for an adopted run or once its run has ended.
func (a agent) runtime() model.Runtime {
	if a.runID == "" {
		return ""
	}
	return model.RuntimeTmux
}

// job returns the id Claude gives the background session that is a's live
// run, as its run key carries it; empty for any other run and once its run
// has ended.
func (a agent) job() string {
	id, ok := strings.CutPrefix(a.run, jobRunPrefix)
	if !ok {
		return ""
	}
	return id
}

// shownByView returns the run of attn's tmux whose pane shows a's live run,
// a background job, or nil for none.
func (a agent) shownByView() *model.ShownBy {
	if a.run == "" || a.shownBy.RunID == "" {
		return nil
	}
	shown := a.shownBy
	return &shown
}

// tabView returns a copy of a's live run's place among the tabs of the TUI
// showing it; nil for none and once its run has ended.
func (a agent) tabView() *model.Tab {
	if a.run == "" || a.tab == (model.Tab{}) {
		return nil
	}
	tab := a.tab
	return &tab
}

// tabOf returns r's place among the tabs of the TUI showing it, as the node
// reported it; zero for none.
func tabOf(r node.Run) model.Tab {
	if r.Tab == nil {
		return model.Tab{}
	}
	return *r.Tab
}

// shownByOf returns the run of attn's runtime that pane is, as the node
// placed it; zero for no pane or one attn doesn't host.
func shownByOf(pane node.Pane) model.ShownBy {
	if pane.RunID == "" {
		return model.ShownBy{}
	}
	return model.ShownBy{RunID: pane.RunID, Attached: pane.Attached, AttachedIn: pane.AttachedIn}
}

// modelView returns the model of a's live conversation's last response;
// empty once its run has ended.
func (a agent) modelView() string {
	if a.run == "" {
		return ""
	}
	return a.model
}

// contextView returns how full a's live conversation's context window is;
// nil once its run has ended or while either number is unknown.
func (a agent) contextView() *model.Context {
	if a.run == "" {
		return nil
	}
	return model.ContextOf(a.context.Tokens, a.context.Window)
}

// spentView returns a copy of what a's live conversation spent; nil once its
// run has ended and for a harness that records none.
func (a agent) spentView() *model.Spent {
	if a.run == "" || !a.spends {
		return nil
	}
	spent := a.spent
	return &spent
}

// spentOf returns what r's conversation spent, as the node reported it; zero
// for a harness that records none.
func spentOf(r node.Run) model.Spent {
	if r.Conversation.Spent == nil {
		return model.Spent{}
	}
	return *r.Conversation.Spent
}

func (a agent) inSight() bool {
	return a.run != "" && a.activity != model.ActivityUnknown
}

func (a agent) reminds() bool {
	return a.rec.Due && a.activity == model.ActivityEnded
}

func (a agent) exited() bool {
	return a.rec.Exit != "" && a.activity == model.ActivityEnded
}

func (a agent) unresumed() bool {
	return a.rec.ResumeFailed != "" && a.activity == model.ActivityEnded
}

// comingBack reports whether attn is resuming, restarting or moving a, whose
// process ended while it was active; such an agent is on the board needing you.
// Held and archived agents stay where you put them. Callers hold mu.
func (s *State) comingBack(a agent, st model.State) bool {
	return st == model.StateEnded && s.comesBack(a.rec.ID)
}

// resumable reports whether resume brings a back by resuming its conversation
// in its host's runtime: process ended, a conversation, and its host starts
// runs of its harness (this Mac's node, or a host's that answers and runs it).
// While attn is already resuming it, resume says so (BeginResume), so you
// don't start a second process on it.
func (s *State) resumable(a agent) bool {
	starts := s.opts.Hosts
	if s.remote(a) {
		starts = s.runsHarness(a.rec.Host, a.rec.Harness)
	}
	return a.activity == model.ActivityEnded && a.rec.SessionID != "" && starts && !model.HarnessFactsOf(a.rec.Harness).Watched
}

// harnessName returns the node's name for harness id ("OpenCode"), or id when
// the node runs no such harness. Callers hold mu.
func (s *State) harnessName(id string) string {
	for _, h := range s.opts.Harnesses {
		if h.ID == id {
			return h.Name
		}
	}
	return id
}

var waitingOnText = map[model.WaitingOn]string{
	model.WaitingOnCI:     "CI",
	model.WaitingOnReview: "review",
	model.WaitingOnAgent:  "another agent",
	model.WaitingOnQuota:  "quota",
}

// detail returns the card's line about a's state: what its run is doing
// while active, otherwise what you set, noting when its run has ended.
func detail(a agent, st model.State) string {
	in := a.rec.Intent
	var d string
	switch st {
	case model.StateNeedsYou, model.StateRunning, model.StateUnknown, model.StateEnded:
		switch {
		case a.reminds():
			return detailDue
		case a.unresumed() && strings.HasPrefix(a.rec.ResumeFailed, lostOnHostPrefix):
			// Not a resume that failed: attn resumes on another host once asked.
			return a.rec.ResumeFailed
		case a.unresumed():
			return "couldn't resume: " + a.rec.ResumeFailed
		case a.exited():
			return exitDetail[a.rec.Exit]
		}
		return a.detail
	case model.StateWaiting:
		switch in.WaitingOn {
		case model.WaitingOnTime:
			d = "waiting until " + model.FormatUntil(in.Until, in.At)
		case model.WaitingOnOther:
			d = "waiting: " + in.Note
		case model.WaitingOnCI, model.WaitingOnReview, model.WaitingOnAgent, model.WaitingOnQuota:
			d = "waiting: " + waitingOnText[in.WaitingOn]
			if in.Note != "" {
				d += " · " + in.Note
			}
		}
	case model.StatePaused:
		d = "paused"
		if !in.Until.IsZero() {
			d += " until " + model.FormatUntil(in.Until, in.At)
		}
	case model.StateDone, model.StateDropped:
		d = string(st)
	}
	if a.activity == model.ActivityEnded {
		d += " · ended"
	}
	return d
}
