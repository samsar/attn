package state

import (
	"cmp"
	"errors"
	"fmt"
	"time"

	"github.com/samsar/attn/internal/awake"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// Done or drop ends the Claude of an agent attn hosts: an idle one unasked, a
// working one only if you say so. The run is marked with your intent and hung
// up at each judging until gone. attn never ends a process it didn't start.

// What became of a hosted agent's Claude when you archived it, as its intent
// event says.
const (
	claudeEnded = "ended"
	claudeKept  = "kept"
)

// Kinds of refusal of done and drop, each wrapped in a *Refusal.
var (
	// ErrWorking refuses archiving, with no process choice, a hosted agent
	// whose Claude is working; the reason says how it works.
	ErrWorking = errors.New("it is working")
	// ErrCantEnd refuses ending the Claude of an agent attn didn't start.
	ErrCantEnd = errors.New("attn didn't start it")
	// ErrEnding refuses keeping a Claude attn is already ending.
	ErrEnding = errors.New("attn ends it already")
)

// Why attn refuses an agent whose harness (named by %s) it is still ending:
// resume would put two processes on its conversation, and done or drop can
// no longer leave it running. Once a moment won't settle it, the words are
// notExited's (model.Agent, NotExitedRefusal).
const (
	whyEnding   = "attn is ending its %s, as you archived it: try again in a moment"
	whyCantKeep = "attn is ending its %s already, as you archived it: it can't be left running"
	// whyTurnGoesOn is why for a served harness (%s) whose TUI attn ended
	// while its turn goes on in its server.
	whyTurnGoesOn = "its turn goes on in %s's server: try again once it ends"
)

// exitWait is how long a Claude attn ended may take to exit, its machine awake
// (awake.Span), before attn says it hasn't: Claude force-exits 5 s after its
// SessionEnd hooks' time, which their timeouts cap at 60 s.
const exitWait = 70 * time.Second

// exitWatch is how long, awake, a stopped run whose Claude attn ends has been
// exiting since judging first found it so, or a served harness's turn going on
// without it; how long, awake, attn hasn't been able to tell whether that turn
// does (zero while it can); whether the log has said it took longer than
// exitWait, which of the two it said (served), and its harness. Once late, ended
// is the process attn ended as the run's, by its key, from attn.db
// (endedProcess), and looked and found are the process last looked at by itself
// and what that found (SawUnexited).
type exitWatch struct {
	exiting       awake.Span
	unsure        awake.Span
	late, served  bool
	harness       string
	ended, looked string
	found         processFound
}

// hostsLive reports whether attn hosts a's live run, so its Claude is one attn
// started and may end.
func hostsLive(a agent) bool { return a.run != "" && a.runID != "" }

// busy says, in words that follow its title, what ending a's Claude would cut
// short, or "" while it idles. What a finished turn left running doesn't make it
// busy (cutsShort). claude --bg jobs go on as their own agents and aren't counted.
func busy(a agent) string {
	work := a.work
	work.Jobs = 0
	switch {
	case a.activity == model.ActivityRunning && !a.background:
		return "is working"
	case a.activity == model.ActivityRunning && work.Any():
		return "has " + work.Words() + " running"
	case a.activity == model.ActivityRunning:
		return "is working in the background"
	case a.activity == model.ActivityUnknown:
		return "may be working"
	case a.because == model.BecauseApproval:
		return "is waiting for your approval"
	case a.because == model.BecauseQuestion:
		return "is asking you a question"
	case a.because == model.BecauseDialog:
		return "has a dialog open"
	}
	return ""
}

// cutsShort is what ending a's process would cut short, as busy says it: where
// all that attn hosts of a harness ends with its process, and it can run several
// sessions (CapHostsAlone), also what finished turns left running, and the turns
// of the others, which its card alone can't show. Where the last look couldn't see
// all that the process does, it may cut something short. Callers hold mu.
func (s *State) cutsShort(a agent) string {
	work := a.work
	work.Jobs = 0
	if b := busy(a); b != "" {
		return b
	}
	switch {
	case work.Any() && s.harnessCan(a.rec.Harness, model.CapHostsAlone):
		return "has " + work.Words() + " running"
	case a.unsure:
		return "may be working"
	}
	return ""
}

// turnGoesOn reports whether a's turn hasn't ended: it runs, or waits for your
// approval or answer. An unknown activity tells neither, so it is no reason to
// say one goes on.
func turnGoesOn(a agent) bool {
	return a.activity != model.ActivityUnknown && busy(a) != ""
}

// busyOf returns what a's view says of it, as busy, only for a hosted agent
// whose Claude runs and that attn isn't already ending.
func (s *State) busyOf(a agent) string {
	if _, ending := s.stops(a); !hostsLive(a) || ending {
		return ""
	}
	return s.cutsShort(a)
}

// stops returns the run attn is stopping that a's live process is, if any: a
// skipped resume's or one whose Claude attn ends, by run id, or one whose
// Claude attn ends that the node can no longer place (endsAs). Callers hold mu.
func (s *State) stops(a agent) (string, bool) {
	if _, ok := s.stopping[a.runID]; ok {
		return a.runID, true
	}
	for run, id := range s.stopping {
		if r := s.hosted[run]; id == a.rec.ID && r.Ending && s.endsAs(a, r) {
			return run, true
		}
	}
	return "", false
}

// endsAs reports whether a's live process is r's, whose Claude attn ends: by
// run id or, without one (a later daemon, or a host's next node, after its session
// went), on another host the very process attn ended, and else a process of a's
// that began after attn recorded r and before you archived a. The latter tells
// there too of one with that process's pid and another start, which is what the
// same process has once a node begins after its host's clock was set. For a served
// harness, a's session going on in its server after attn ended r's TUI is r's
// by agent alone: its run is the session's, begun when the session was, which
// for a resumed session is long before r. It is r's even with no turn going
// on, until judging ends r (stillExits): a turn that ends just before mustn't
// bring back the agent you archived. Where what attn hosts ends with its
// process (goesOn), it is never r's. One not seen since this daemon started, on
// a host that doesn't answer, may be r's, so it is taken for it until the host
// answers. Callers hold mu.
func (s *State) endsAs(a agent, r store.Hosted) bool {
	switch {
	case a.run == "":
		return false
	case a.runID != "":
		return a.runID == r.RunID
	case a.started.IsZero() && !s.reachOf(a.rec.Host, a.rec.Harness).answers:
		return r.AgentID == a.rec.ID
	case s.servedOnly(a):
		return s.goesOn(a.rec.Harness) && r.AgentID == a.rec.ID
	}
	if s.hostOfRun(r.RunID) != s.opts.NodeID {
		// Its start is by that host's clock, and the rest by this Mac's.
		switch ended := s.endedProcess(r); {
		case ended == "":
		case a.process == ended:
			return true
		case !s.samePID(a.rec.Host, a.process, ended):
			return false
		}
	}
	return !a.started.Before(r.CreatedAt) && a.started.Before(a.rec.Intent.At)
}

// mayBeYours reports whether r's agent, of a served harness, shows its session
// in no pane of attn's tmux: a TUI of yours, or r's own, which a later daemon
// can't place until attn's tmux answers. Not while its turn goes on, which is
// waited for whichever it is (stillExits). Callers hold mu.
func (s *State) mayBeYours(r store.Hosted) bool {
	a := s.agents[r.AgentID]
	return s.servedOnly(a) && s.endsAs(a, r) && !turnGoesOn(a)
}

// TurnToStop is the turn that req, done or drop with process end under key,
// would cut short in agent id, for a harness whose turns outlive its
// process (CapInterrupt), which the caller stops before it acts: an agent
// attn hosts that is working. false for any other, and for a request Act
// would answer from key or refuse, so no turn is stopped for it.
func (s *State) TurnToStop(id, action string, req model.ActionRequest, key string) (node.InterruptSpec, string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !archives(action) || req.Process != model.ProcessEnd {
		return node.InterruptSpec{}, "", false
	}
	in, replayed, err := s.admit(id, action, req, key)
	if replayed || err != nil {
		return node.InterruptSpec{}, "", false
	}
	if err := noParams(action, in.req); err != nil {
		return node.InterruptSpec{}, "", false
	}
	a := in.a
	if !hostsLive(a) || busy(a) == "" || a.rec.SessionID == "" || !s.harnessCan(a.rec.Harness, model.CapInterrupt) {
		return node.InterruptSpec{}, "", false
	}
	return node.InterruptSpec{Harness: a.rec.Harness, Session: a.rec.SessionID, Run: a.run}, a.runID, true
}

// claudeFate is what done or drop does to a hosted agent's Claude: what its
// intent event says became of it, whether attn ends it, and the run whose
// Claude attn ends.
type claudeFate struct {
	claude string
	ends   bool
	ending string
}

// claudeFor decides what done or drop with process p does to a's Claude:
// without p attn ends an idle one and refuses a working one (ErrWorking); it
// won't end one it didn't start (ErrCantEnd) or keep one it is ending
// (ErrEnding). Callers hold mu.
func (s *State) claudeFor(a agent, p model.ProcessChoice) (claudeFate, error) {
	run, stopping := s.stops(a)
	r, restarting := s.restarts[a.rec.ID]
	switch {
	case a.run == "" && restarting && r.op.State == model.OperationStarting:
		// Its Claude ended as attn restarts it: the one it starts in its run is
		// the one to end.
		return claudeFate{claude: claudeEnded, ends: true, ending: r.op.RunID}, nil
	case a.run == "":
		return claudeFate{}, nil
	case stopping && p == model.ProcessKeep:
		return claudeFate{}, &Refusal{Kind: ErrEnding, Reason: fmt.Sprintf(whyCantKeep, model.HarnessWord(a.rec.Harness)), Harness: a.rec.Harness}
	case stopping:
		return claudeFate{ending: run}, nil
	case !hostsLive(a) && p == model.ProcessEnd:
		where := cmp.Or(a.terminal.Name(), "a terminal of yours")
		return claudeFate{}, refuse(ErrCantEnd, "attn never ends %s it didn't start: “%s” runs in %s", model.HarnessWordsOf(a.rec.Harness).A(), s.view(a).Title, where)
	case !hostsLive(a):
		return claudeFate{}, nil
	case p == model.ProcessKeep:
		return claudeFate{claude: claudeKept}, nil
	case p == "":
		if b := s.cutsShort(a); b != "" {
			return claudeFate{}, &Refusal{Kind: ErrWorking, Reason: fmt.Sprintf("“%s” %s", s.view(a).Title, b), Harness: a.rec.Harness}
		}
	}
	return claudeFate{claude: claudeEnded, ends: true, ending: a.runID}, nil
}

// endHosted writes to b that attn ends run, rec's agent's, as you archived it:
// its record is marked so, and a run attn had no record of gets one as the poll
// would have made it, of the agent's harness, in its folder. Callers hold mu.
func (s *State) endHosted(b *batch, rec store.Agent, run string, now time.Time) {
	r, known := s.hosted[run]
	if !known {
		r = store.Hosted{RunID: run, Harness: rec.Harness, Dir: rec.Cwd, State: store.HostedLive, CreatedAt: now}
	}
	r.AgentID, r.Ending = rec.ID, true
	b.hosted = append(b.hosted, r)
}

// ended takes in that attn ends run, agent id's, now written: it becomes one to
// stop, and the runs are judged, which stops it. Callers hold mu.
func (s *State) ended(id, run string) {
	s.stopping[run] = id
	delete(s.endedAs, run) // it can run another process by now
	harness := s.hosted[run].Harness
	s.log.Info("ending the "+model.HarnessWord(harness)+" of an agent you archived", "agent", id, "run", run, "harness", harness)
	signal(s.judge)
}

// stopWords says why resume refuses an agent while attn stops its run: for
// a process slow to exit, how to end it; for one attn can't tell of, what it
// waits for; for a served harness's session whose turn goes on in its server,
// that it does. An archived agent leaves s.agents as its process ends, before
// its run is judged, so the run's record names the harness. Callers hold mu.
func (s *State) stopWords(run string) string {
	a := s.agents[s.stopping[run]]
	name := model.HarnessWord(s.hosted[run].Harness)
	switch {
	case !s.hosted[run].Ending:
		return whyStopping
	case a.run != "" && s.servedOnly(a) && turnGoesOn(a) && s.reachOf(a.rec.Host, a.rec.Harness).answers:
		return fmt.Sprintf(whyTurnGoesOn, name)
	}
	if n := s.notExited(a); n != nil {
		return s.view(a).NotExitedRefusal(*n)
	}
	return fmt.Sprintf(whyEnding, name)
}

// stillExits reports whether r's Claude, which attn ends, is still exiting
// or, for a served harness whose TUI has gone, its session's turn goes on in
// its server. A session merely open in a TUI of yours is neither. Where attn
// can't tell whether a turn goes on, it takes it that one does, for exitWait at
// most, so resume isn't refused for good. Past exitWait it logs once what goes
// on, with the process's pid where attn is sure of it (ownProcess), and resume
// says so. looked is when the look that found r so was taken, as time.Now
// returned it: only time awake counts. Callers hold mu.
func (s *State) stillExits(r store.Hosted, looked time.Time) bool {
	now := stamp(looked)
	a := s.agents[r.AgentID]
	served := s.servedOnly(a)
	unsure := served && a.activity == model.ActivityUnknown
	if !s.endsAs(a, r) || served && !unsure && !turnGoesOn(a) {
		return false
	}
	w, seen := s.exits[r.RunID]
	if !seen {
		w = exitWatch{harness: r.Harness}
	}
	waited := w.exiting.Since(looked)
	switch {
	case !unsure:
		w.unsure = awake.Span{}
	case w.unsure.Since(looked) >= exitWait:
		delete(s.exits, r.RunID) // or exited would say the turn has ended
		s.log.Info("can't tell whether the turn of an agent you archived goes on in its harness's server; resume no longer waits for it",
			"agent", r.AgentID, "run", r.RunID, "harness", r.Harness, "waited", exitWait.String())
		return false
	}
	switch {
	case w.late || unsure || waited < exitWait:
	case served:
		w.late, w.served = true, true
		s.log.Info("the turn of an agent you archived goes on in its harness's server; resume waits until it ends",
			"agent", r.AgentID, "run", r.RunID, "harness", r.Harness, "waited", waited.String())
	default:
		w.late, w.ended = true, s.endedProcess(r)
		s.exits[r.RunID] = w // for ownProcess
		about := []any{"agent", r.AgentID, "run", r.RunID}
		if pid, _, ok := s.processKey(a.rec.Host, s.ownProcess(a, r.RunID)); ok {
			about = append(about, "pid", pid)
		}
		s.log.Warn("the "+model.HarnessWord(r.Harness)+" attn ended as you archived its agent hasn't exited; resume waits until it has",
			append(about, "waited", waited.String())...)
		s.settle(true, now) // what Archived says of it
	}
	s.exits[r.RunID] = w
	return true
}

// exited forgets run, whose record ended, as one whose Claude attn waits to
// exit, logging that if it had said that Claude hadn't, or that a served
// harness's turn went on. Callers hold mu.
func (s *State) exited(run string) {
	w, seen := s.exits[run]
	if !seen {
		return
	}
	delete(s.exits, run)
	switch {
	case w.late && w.served:
		s.log.Info("the turn of an agent you archived that went on in its harness's server has ended", "run", run)
	case w.late:
		s.log.Info("the "+model.HarnessWord(w.harness)+" attn ended that hadn't exited has", "run", run)
	}
}
