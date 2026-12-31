package state

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/textutil"
)

// Hosted runs and their recovery. attn records each run it starts and judges
// the live ones against what its runtime hosts: a run whose process exited
// while its server ran has ended; one whose server went with it was lost, and
// attn resumes its conversation unless you archived it. A resume is recorded
// before it starts, under a run id derived from its key, so it never starts
// twice and never puts two processes on one conversation.

// What a resumed agent's card says at its prompt until its next turn, and
// while attn resumes it; likewise for one started afresh because its
// conversation never began.
const (
	noteRestarted    = "resumed after a restart"
	noteCutShort     = "its turn was cut short"
	noteResuming     = "resuming it in attn's tmux"
	noteStartedAgain = "started again after a restart"
	noteStarting     = "starting it again in attn's tmux"
	// Of one started afresh whose harness gives a conversation its id only with a
	// first prompt: it was started with one, or attn couldn't look.
	notePrompted = "its first prompt may have been sent: look before you send it again"
	noteCantTell = "started again; attn couldn't tell whether it had a conversation"
	noteNeither  = noteCantTell + ", and its first prompt may have been sent: look before you send it again"
)

// Why attn didn't resume an agent whose run the runtime lost, as its log
// says, or skipped a resume it had begun because you archived the agent.
const (
	skipArchived    = "you had archived it"
	skipRunning     = "its conversation runs already"
	skipResuming    = "attn resumes it already"
	skipYouArchived = "you archived it as attn resumed it"
)

// whyNoConversation is why a run its harness, %s, never gave a conversation
// can't be resumed.
const whyNoConversation = "%s never gave it a conversation to resume"

// whyNoRecord is why attn doesn't resume an agent on the conversation its lost run had,
// where it can't make that the agent's.
const whyNoRecord = "attn couldn't read what it keeps of it"

// Why attn doesn't resume an agent on a conversation another agent runs on, or may.
const (
	whyTaken  = "its conversation runs already, as another agent"
	whyMayRun = "its conversation may run already: attn couldn't read what it keeps of another agent it is bringing back; try again in a moment"
)

// Reason is why a resume ended as it did. Text is what its operation, card
// and events say, which may name its folder; for a failure, Cause is a word
// for what failed, which the log names instead.
type Reason struct {
	Cause string
	Text  string
}

// Causes of a failed resume or restart that the state detects itself:
// CauseNotExited, the hung-up Claude outlived its run; CauseNoAnswer, attn's tmux
// didn't answer as a restart hung it up; CauseDaemonStopped, the daemon stopped
// meanwhile; CauseNotSaved, the save a restart waited for didn't come;
// CauseChanging, the session kept changing (maxChanges);
// CauseNotBack, a desk reload's new Claude wasn't listed within DeskComesBack.
const (
	CauseNoConversation = "no_conversation"
	CauseTaken          = "conversation_taken"
	CauseExited         = "exited"
	CauseLost           = "lost"
	CauseNotExited      = "not_exited"
	CauseNoAnswer       = "no_answer"
	CauseDaemonStopped  = "daemon_stopped"
	CauseNotSaved       = "not_saved"
	CauseChanging       = "changing"
	CauseNotBack        = "not_back"
	CauseNoAgent        = "no_agent"
)

// whyLost is why a resume failed whose run attn's tmux lost with its server
// before Claude listed it (attn resumes the agent again); whyLostAfresh is
// the same for one that started its agent afresh.
const (
	whyLost       = "attn's tmux stopped as it resumed it"
	whyLostAfresh = "attn's tmux stopped as it started it again"
)

// WhyExited is why a resume failed whose harness exited before showing the
// run, with the command that shows why; for the desk, only the chief's words,
// since only the API knows the desk's recipe (resumeFailure).
func (s *State) WhyExited(harness, dir, session string, fresh bool) string {
	switch {
	case s.inChiefHome(dir) && fresh:
		return "the chief's Claude exited as it began its conversation again"
	case s.inChiefHome(dir):
		return "the chief's Claude exited as it resumed its conversation"
	}
	h := model.HarnessWordsOf(harness)
	did := "resumed it"
	if fresh && (h.Begin == "" || h.Begin != h.Resume) {
		did = "started it again"
	}
	return h.Word + " exited as it " + did + h.SeeWhy(dir, session, fresh)
}

// ErrCantResume means attn can't resume the agent now because it is already
// resuming it; the reason says so.
var ErrCantResume = errors.New("can't resume")

// Resume is a resume for the caller to start: its operation and, when New,
// Harness in Dir on Host resuming Session with Args. Begun says whether attn
// saw the conversation begin; if not, and there's no transcript, it starts
// afresh. With no Session, Lost is the key of the lost run's process, "" where attn
// saw none: whether it had one after all is for the node to say (ResumeRecalled).
type Resume struct {
	Op      model.Operation
	New     bool
	Host    string
	Harness string
	Dir     string
	Session string
	Args    []string
	Begun   bool
	Lost    string
}

// asChecked reports whether what a check of the resume checked found holds for res:
// it goes on with the same conversation, begun or not, in the same folder.
func (res Resume) asChecked(checked Resume) bool {
	return res.Session == checked.Session && res.Begun == checked.Begun && res.Dir == checked.Dir
}

// A move or a restart (%s) whose session isn't as checked any more is checked anew,
// but gives up the maxChanges-th time.
const (
	maxChanges  = 3
	whyChanging = "its conversation or folder kept changing as attn went to %s it, so attn didn't: it goes on as it is"
)

// Judged is what JudgeHosting found: the resumes to start, oldest first; the
// runs to stop (those of skipped resumes the runtime hosts); and whether the
// runtime's server hosts nothing, so the caller can end it.
type Judged struct {
	Resumes []Resume
	Stop    []string
	Idle    bool
}

// resumedNote is what an agent's card says of run while it waits at its prompt
// after a resume or restart; for a restart, the note stands only while version
// is the installed Claude.
type resumedNote struct {
	run, text, version string
}

// RunID returns the run id of the run started under key. Deriving it from
// the key means a retried start names the same run, which the runtime starts
// once.
func RunID(key string) string {
	sum := sha256.Sum256([]byte("attn/run/v1\x00" + key))
	return "r-" + hex.EncodeToString(sum[:6])
}

// restartKey returns the key of the resume of lost, a run the runtime lost
// with its server: one per run, so a run judged twice is resumed once.
func restartKey(lost string) string { return restartPrefix + lost }

// restartPrefix begins the key of every resume after a restart.
const restartPrefix = "restart:"

// Hosting is signalled when the hosted runs need judging: on the first
// observation, when hosted runs end, appear or are skipped, and every poll
// while any resume, restart or uncertain run is pending.
func (s *State) Hosting() <-chan struct{} { return s.judge }

// BeginHosted records the run spec asks for before the caller starts it (attn
// new), so every hosted run is one attn.db knows. It refuses the chief's home
// (ErrChiefHome), which is on this Mac.
func (s *State) BeginHosted(spec node.RunSpec, now time.Time) error {
	if s.hostOfRun(spec.ID) == s.opts.NodeID && s.ChiefFolder(spec.Dir) {
		return refuse(ErrChiefHome, "%s", whyChiefHome)
	}
	return s.beginHosted(spec, newBatch(), now)
}

// beginHosted is BeginHosted for any folder.
func (s *State) beginHosted(spec node.RunSpec, b *batch, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	if _, live := s.hosted[spec.ID]; live {
		return nil
	}
	args := spec.Args
	if s.opts.Carried != nil {
		if carried, ok := s.opts.Carried(spec.Harness, spec.Args); ok {
			args = carried
		} else {
			args = nil
		}
	}
	b.hosted = append(b.hosted, store.Hosted{RunID: spec.ID, Harness: spec.Harness, Dir: spec.Dir, Args: args, State: store.HostedLive, CreatedAt: now})
	if err := s.commit(b, now); err != nil {
		s.settle(false, now)
		return fmt.Errorf("record run %s: %w", spec.ID, err)
	}
	return nil
}

// StartedOn notes that run started on server, as the node reported at start. A
// judging before any listing hosts the run judges it by that server.
func (s *State) StartedOn(run, server string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	r, live := s.hosted[run]
	if !live || server == "" || r.Server == server {
		return
	}
	r.Server = server
	b := newBatch()
	b.hosted = append(b.hosted, r)
	if err := s.commit(b, now); err != nil {
		s.log.Error("record the server a run started on", "run", run, "err", err)
		s.settle(false, now)
	}
}

// JudgeHosting judges host's live hosted runs against h, its runtime's
// listing, its run ids named as the state names them (OnHost). A listed run
// goes on, or is stopped if skipped or being ended. An unlisted run has
// ended if its server answered; otherwise it was lost once gone says its
// server stopped, and its agent is resumed: on this Mac by itself, on
// another host once you ask (u), its card saying so. gone is called without mu
// held, at most once per distinct server. It writes what it finds at once.
func (s *State) JudgeHosting(host string, h node.Hosting, gone func(server string) (bool, error), now time.Time) Judged {
	probed := map[string]goneResult{}
	s.mu.Lock()
	var starting map[string]store.Operation
	for {
		starting = make(map[string]store.Operation, len(s.resuming))
		for _, op := range s.resuming {
			starting[op.RunID] = op
		}
		need := s.serversToProbe(host, h, starting, probed)
		if len(need) == 0 {
			break
		}
		s.mu.Unlock()
		for _, server := range need {
			stopped, err := gone(server)
			probed[server] = goneResult{stopped: stopped, err: err}
		}
		s.mu.Lock()
	}
	defer s.mu.Unlock()
	looked := now // with its monotonic reading, which stands still while this machine sleeps
	now = stamp(now)
	delete(s.unconfirmed, host)
	delete(s.unshown, host)
	if s.unanswered[serverOn(host, h.Server)] {
		delete(s.unanswered, serverOn(host, h.Server))
		s.log.Info("attn's tmux server answers again", "host", host, "server", h.Server)
	}
	b := newBatch()
	var (
		resumes []Resume
		stop    []string
		exited  []store.Operation
		// restarts holds the starting restarts whose runs ended, and why;
		// outlived is whether one ended while the Claude it hung up runs on, and
		// exiting whether one hung up late does.
		restarts = map[string]Reason{}
		outlived bool
		exiting  bool
	)
	for _, r := range s.liveOn(host) {
		op, resuming := starting[r.RunID]
		switch {
		case slices.Contains(h.Runs, r.RunID):
			if r.Server != h.Server {
				r.Server = h.Server
				b.hosted = append(b.hosted, r)
			}
			if _, skipped := s.stopping[r.RunID]; skipped {
				stop = append(stop, r.RunID)
			}
			if !resuming && s.agents[r.AgentID].run == "" {
				// Its Claude is still exiting or not listed yet: judged again
				// next poll.
				s.unshown[host] = true
			}
			s.restartAnswered(r, now)
		case r.Ending && (!s.polled || s.unlooked(r) && s.runsHarness(s.opts.NodeID, r.Harness)):
			// Whether its Claude is still exiting isn't observed yet (the
			// daemon just started): judged once it is. Of a harness that is off
			// no look will tell, so there it counts as ended.
		case r.Ending && r.Server != "" && r.Server != h.Server && s.mayBeYours(r) && !s.serverGone(host, r.Server, probed[r.Server]):
			// Its server runs but didn't answer, so its TUI may never have been
			// stopped: judged, and stopped if it runs, once it answers.
		case r.Ending && s.stillExits(r, looked):
			// Stopped, or its server gone, with its Claude still exiting or its
			// turn going on: judged again at each poll until that ends. Until
			// then its run brings its agent back by no rule (stops).
		case r.Ending:
			// attn ended it, whatever became of its server since.
			r.State, r.EndedAt = store.HostedEnded, now
			b.hosted = append(b.hosted, r)
			s.tuiWent(r, tuiEnded)
		case s.startsForTask(r):
			// Its task's start says how that went, tried again under its id where a
			// daemon stopped before it did.
		case resuming && !s.awaiting[op.ID]:
			// Its start reports how that went.
		case resuming && r.Server == "" && h.Server == "":
			// No server answered and none is noted for it: a listing that
			// answers, at a later poll, will tell whether it runs.
		case resuming && (r.Server == "" || r.Server == h.Server):
			exited = append(exited, op)
		case resuming && !s.serverGone(host, r.Server, probed[r.Server]):
			// Its server didn't answer but runs: every poll rejudges while a
			// resume awaits Claude.
		case resuming:
			r.State, r.EndedAt = store.HostedLost, now
			b.hosted = append(b.hosted, r)
			s.tuiWent(r, tuiLost)
			s.loseResume(b, op, now)
			if host != s.opts.NodeID {
				continue // resumed there once you ask, as its card now says
			}
			if res, ok := s.decide(b, r, now); ok {
				resumes = append(resumes, res)
			}
		case r.Server == h.Server && s.restartLate(r) && s.restartOutlives(r):
			// Hung up late by its restart, and still exiting: judged again at each
			// poll until it has.
			exiting = true
		case r.Server == "" || r.Server == h.Server:
			r.State, r.EndedAt = store.HostedEnded, now
			b.hosted = append(b.hosted, r)
			s.tuiWent(r, tuiQuit)
			s.quitOnPurpose(b, r.RunID, now)
			switch {
			case s.restartOutlives(r):
				// The Claude a restart hung up runs on: the restart fails once
				// the poll has seen it end (restartStarting).
				outlived = s.restartOutlived(r) || outlived
			case s.restartLate(r):
				// The new process had given up by then, so its agent is brought back
				// as after a lost run.
				restarts[r.RunID] = Reason{Cause: CauseNoAnswer, Text: fmt.Sprintf(whyCameLate, model.HarnessWord(r.Harness))}
				if res, ok := s.decide(b, r, now); ok {
					resumes = append(resumes, res)
				}
			case s.restartStartingOn(r.RunID):
				restarts[r.RunID] = Reason{Cause: CauseExited, Text: s.restartExited(r)}
			}
		case !s.polled, s.agents[r.AgentID].runID == r.RunID:
			// Lost, but the agent's process isn't observed yet (first poll
			// failed) or is still ending: judged once it has, which signals
			// judging again.
		case !s.serverGone(host, r.Server, probed[r.Server]):
			// Its server didn't answer but runs: judged again next poll.
			s.unconfirmed[host] = true
		case s.unlooked(r):
			// Lost, but its process may run on: judged again at each poll until a
			// look can tell, and for a harness that is off once attn starts with it on.
			if s.runsHarness(s.opts.NodeID, r.Harness) {
				s.unshown[host] = true
			}
		case host != s.opts.NodeID:
			r.State, r.EndedAt = store.HostedLost, now
			b.hosted = append(b.hosted, r)
			delete(s.quit, r.RunID)
			s.tuiWent(r, tuiLost)
			s.lostOnHost(b, r, host, now)
		default:
			r.State, r.EndedAt = store.HostedLost, now
			b.hosted = append(b.hosted, r)
			delete(s.quit, r.RunID)
			s.tuiWent(r, tuiLost)
			if s.restartStartingOn(r.RunID) {
				restarts[r.RunID] = Reason{Cause: CauseLost, Text: whyRestartLost}
			}
			if res, ok := s.decide(b, r, now); ok {
				resumes = append(resumes, res)
			}
		}
	}
	if err := s.commit(b, now); err != nil {
		s.log.Error("record how the runs attn hosts are", "err", err)
		s.settle(false, now)
		return Judged{}
	}
	for _, id := range sortedKeys(b.agents) {
		s.keepAgent(b.agents[id], now)
	}
	for _, op := range b.ops {
		if op.State == model.OperationStarting {
			s.takeResumed(op)
			s.followResumed(op.AgentID, now)
		}
	}
	s.woke(host, func(run string) bool { return slices.Contains(h.Runs, run) })
	for _, op := range exited {
		s.endResume(op, model.OperationFailed, s.exitedReason(op), now)
	}
	for _, run := range sortedKeys(restarts) {
		s.restartRunEnded(run, restarts[run], now)
	}
	s.forgetUnanswered(host)
	s.settle(len(b.events) > 0 || len(resumes) > 0 || outlived, now)
	return Judged{Resumes: resumes, Stop: stop, Idle: h.Server != "" && len(h.Runs) == 0 && !exiting && !s.resumingOn(host)}
}

// serverOn names server, a server's name as host's Hosting gave it, among
// every host's: two machines may give their servers the same name.
func serverOn(host, server string) string { return host + "\x00" + server }

type goneResult struct {
	stopped bool
	err     error
}

// serversToProbe returns the distinct server names among host's live hosted
// runs that JudgeHosting needs to probe via gone, excluding those already in
// probed. Callers hold mu.
func (s *State) serversToProbe(host string, h node.Hosting, starting map[string]store.Operation, probed map[string]goneResult) []string {
	var need []string
	add := func(server string) {
		if server == "" {
			return
		}
		if _, ok := probed[server]; ok || slices.Contains(need, server) {
			return
		}
		need = append(need, server)
	}
	for _, r := range s.liveOn(host) {
		op, resuming := starting[r.RunID]
		switch {
		case slices.Contains(h.Runs, r.RunID):
		case r.Ending && (!s.polled || s.unlooked(r) && s.runsHarness(s.opts.NodeID, r.Harness)):
		case r.Ending && r.Server != "" && r.Server != h.Server && s.mayBeYours(r):
			add(r.Server)
		case r.Ending:
		case resuming && !s.awaiting[op.ID]:
		case resuming && r.Server == "" && h.Server == "":
		case resuming && (r.Server == "" || r.Server == h.Server):
		case resuming:
			add(r.Server)
		case r.Server == h.Server && s.restartLate(r) && s.restartOutlives(r):
		case r.Server == "" || r.Server == h.Server:
		case !s.polled, s.agents[r.AgentID].runID == r.RunID:
		default:
			add(r.Server)
		}
	}
	return need
}

// serverGone reports whether server, on host, which a listing didn't name,
// no longer runs, per res; when probing couldn't tell, the server counts as
// running. Each change of answer is logged once. Callers hold mu.
func (s *State) serverGone(host, server string, res goneResult) bool {
	stopped, err := res.stopped, res.err
	switch {
	case err != nil:
		if !s.cantTell[host] {
			s.cantTell[host] = true
			s.log.Warn("can't tell whether attn's tmux server has stopped; judging its runs at every poll until it can", "host", host, "server", server, "err", err)
		}
		return false
	case s.cantTell[host]:
		delete(s.cantTell, host)
		s.log.Info("can tell whether attn's tmux server has stopped again", "host", host)
	}
	switch on := serverOn(host, server); {
	case !stopped && !s.unanswered[on]:
		s.unanswered[on] = true
		s.log.Info("attn's tmux server doesn't answer, but runs: judging its runs at every poll until it answers or stops", "host", host, "server", server)
	case stopped && s.unanswered[on]:
		delete(s.unanswered, on)
		s.log.Info("attn's tmux server that didn't answer has stopped", "host", host, "server", server)
	}
	return stopped
}

// forgetUnanswered forgets each of host's servers the log said doesn't
// answer once no live run is noted on it (its runs ended some other way),
// logging that once. Callers hold mu.
func (s *State) forgetUnanswered(host string) {
	for on := range s.unanswered {
		server, isHosts := strings.CutPrefix(on, serverOn(host, ""))
		if !isHosts || slices.ContainsFunc(s.liveOn(host), func(r store.Hosted) bool { return r.Server == server }) {
			continue
		}
		delete(s.unanswered, on)
		s.log.Info("no longer waiting on attn's tmux server that didn't answer: no run of attn's is noted on it", "host", host, "server", server)
	}
}

// lostOnHostPrefix begins what the card of an agent says whose run attn's
// tmux on another host lost with its server: the card says it as is.
const lostOnHostPrefix = "lost with attn's tmux on "

// lostOnHost writes to b that lost, a run on host other than this Mac, was
// lost with attn's tmux there. Its agent isn't resumed by itself: unless
// you archived it, its card says so and what you can do (whyLostOn). Callers
// hold mu.
func (s *State) lostOnHost(b *batch, lost store.Hosted, host string, now time.Time) {
	// First, so the log says how the host lost a run whatever its agent.
	lostOn := s.whyLostOn(b, host, lost.AgentID)
	if lost.AgentID == "" {
		s.log.Info("a run attn's tmux lost on a host had no agent: "+model.HarnessWord(lost.Harness)+" never listed it", "host", host, "run", lost.RunID)
		return
	}
	a, err := s.followed(lost.AgentID)
	if err != nil {
		s.log.Error("record a run attn's tmux lost on a host", "host", host, "run", lost.RunID, "agent", lost.AgentID, "err", err)
		return
	}
	if why := s.notResumed(a); why != "" {
		s.log.Info("an agent attn's tmux lost on a host goes on", "agent", a.rec.ID, "run", lost.RunID, "why", why)
		return
	}
	s.failResume(b, a.rec, store.Operation{Kind: model.OperationResume, RunID: lost.RunID}, lostOn, now)
}

// whyLostOn is why agent id of host's needs you, its run lost with attn's tmux there:
// with no conversation, or a taken one, u is refused (BeginResume), so it isn't
// promised. Callers hold mu.
func (s *State) whyLostOn(b *batch, host, id string) Reason {
	todo := ": u resumes it there"
	if rec, err := s.agentRecord(id); err == nil && rec.SessionID == "" {
		todo = ", with no conversation attn can resume: N starts another there"
	} else if why := s.taken(b, rec, rec.SessionID); why != "" {
		todo = ", and " + why
	}
	return Reason{Cause: CauseLost, Text: lostOnHostPrefix + host + s.lostHow(host) + todo}
}

// sleep is a host's machine as last seen stopped or asleep while the host
// didn't answer, and since when; logged says the log has said how the host
// came back without attn's tmux.
type sleep struct {
	state  model.MachineState
	since  time.Time
	logged bool
}

// lostHow says how a run of attn's on host was lost, beyond with attn's
// tmux there, by how host's machine last slept: when it stopped, dated, as
// attn.db keeps the words for good; while it was asleep, which a pause that
// keeps memory shouldn't lose; else nothing. The log says either once per
// note. Callers hold mu.
func (s *State) lostHow(host string) string {
	n, ok := s.slept[host]
	if !ok {
		return ""
	}
	if !n.logged {
		n.logged = true
		s.slept[host] = n
		if n.state == model.MachineAsleep {
			s.log.Warn("a host came back from asleep without attn's tmux: its provider's pause didn't keep its memory", "host", host)
		} else {
			s.log.Info("a host came back from a stop without attn's tmux: a stop ends it", "host", host)
		}
	}
	if n.state == model.MachineAsleep {
		return " while its machine was asleep"
	}
	return " when its machine stopped on " + n.since.Local().Format("Jan 2 15:04")
}

// noteSleeps notes each host of snap that doesn't answer whose machine is
// stopped or asleep, and forgets a host's note once it answers with a view
// that stands and every run attn hosts there is shown: nothing was lost.
// Callers hold mu.
func (s *State) noteSleeps(snap node.Snapshot) {
	shown := map[string]bool{}
	for _, r := range snap.Runs {
		shown[r.RunID] = true
	}
	for _, h := range snap.Hosts {
		switch {
		case !h.Answering && (h.Machine == model.MachineStopped || h.Machine == model.MachineAsleep):
			s.slept[h.Name] = sleep{state: h.Machine, since: h.MachineSince}
		case h.Answering && !h.Stale:
			s.woke(h.Name, func(run string) bool { return shown[run] })
		}
	}
}

// woke forgets host's note once has holds every run attn hosts there, so
// none is left to judge lost. Callers hold mu.
func (s *State) woke(host string, has func(run string) bool) {
	if _, ok := s.slept[host]; !ok {
		return
	}
	if !slices.ContainsFunc(s.liveOn(host), func(r store.Hosted) bool { return !has(r.RunID) }) {
		delete(s.slept, host)
	}
}

// hostOfRun returns the host a hosted run id is on: the host it names, else
// this Mac.
func (s *State) hostOfRun(run string) string {
	if host, _, ok := strings.Cut(run, "/"); ok {
		return host
	}
	return s.opts.NodeID
}

// liveOn returns host's live hosted runs, oldest first. Callers hold mu.
func (s *State) liveOn(host string) []store.Hosted {
	return slices.DeleteFunc(s.liveHosted(), func(r store.Hosted) bool { return s.hostOfRun(r.RunID) != host })
}

// resumingOn reports whether attn resumes an agent on host now. Callers
// hold mu.
func (s *State) resumingOn(host string) bool {
	for _, op := range s.resuming {
		if s.hostOfRun(op.RunID) == host {
			return true
		}
	}
	return false
}

// exitedReason returns why resume op failed when its Claude exited before
// listing the run. Callers hold mu.
func (s *State) exitedReason(op store.Operation) Reason {
	rec, err := s.agentRecord(op.AgentID)
	if err != nil {
		s.log.Error("read an agent whose resume failed", "agent", op.AgentID, "err", err)
	}
	return Reason{Cause: CauseExited, Text: s.WhyExited(s.hosted[op.RunID].Harness, s.hosted[op.RunID].Dir, rec.SessionID, op.Fresh)}
}

// liveHosted returns the live hosted runs, oldest first. Callers hold mu.
func (s *State) liveHosted() []store.Hosted {
	out := make([]store.Hosted, 0, len(s.hosted))
	for _, id := range sortedKeys(s.hosted) {
		out = append(out, s.hosted[id])
	}
	slices.SortStableFunc(out, func(a, b store.Hosted) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out
}

// tuiEnd is how judging found the run of a TUI in attn's tmux went.
type tuiEnd int

const (
	// tuiQuit: it ended with attn's tmux running, so you quit it.
	tuiQuit tuiEnd = iota + 1
	// tuiLost: it was lost with attn's tmux.
	tuiLost
	// tuiEnded: attn ended it as you archived its agent.
	tuiEnded
)

// tuiWent notes that r, a run of attn's tmux judging just ended, went as how,
// for a session that can outlive its TUI, or an agy whose orderly shutdown
// needs the server's verdict. Callers hold mu.
func (s *State) tuiWent(r store.Hosted, how tuiEnd) {
	if a, ok := s.agents[r.AgentID]; ok && a.run != "" && (s.goesOn(a.rec.Harness) || a.rec.Harness == model.HarnessAntigravity && a.runID == r.RunID) {
		s.tuiEnds[r.AgentID] = how
	}
}

// closedHow is how a's run ended, a served harness's whose TUI said it was
// closing, which a TUI says whether you quit it, attn's tmux ended or attn
// ended it. It closed where attn resumes it, where attn ended that TUI, and
// where judging found that TUI's run lost (how, if judged); it ended on
// purpose where you quit the TUI, or no TUI of attn's showed it. Where
// judging is still to tell, it returns that TUI's live run, and on purpose.
// Callers hold mu.
func (s *State) closedHow(a agent, how tuiEnd, judged bool) (string, model.Exit) {
	run := a.runID
	if run == "" {
		// Its session went on in its server after its TUI closed: that TUI's
		// run, if attn's tmux showed it and judging hasn't ended it.
		run = s.liveRunOf(a.rec.ID)
	}
	r, live := s.hosted[run]
	switch {
	case s.resumingNow(a.rec.ID):
		// attn brings it back, having found its TUI lost.
		return "", model.ExitClosed
	case live && r.Ending:
		return "", model.ExitClosed
	case live:
		return run, model.ExitOnPurpose
	case a.runID == "" && judged && how != tuiQuit:
		return "", model.ExitClosed
	}
	return "", model.ExitOnPurpose
}

// liveRunOf returns the latest live run of attn's runtime of agent id, or "".
// Callers hold mu.
func (s *State) liveRunOf(id string) string {
	run := ""
	for _, r := range s.liveHosted() {
		if r.AgentID == id {
			run = r.RunID
		}
	}
	return run
}

// quitOnPurpose takes in that run ended with attn's tmux still running: if
// its client said it was closing (State.quit), you quit it, and its agent,
// still active and with no run, is done as when you end a session. Callers
// hold mu.
func (s *State) quitOnPurpose(b *batch, run string, now time.Time) {
	id, ok := s.quit[run]
	if !ok {
		return
	}
	delete(s.quit, run)
	a, ok := s.agents[id]
	if !ok || a.run != "" || a.rec.Intent.Kind != model.IntentActive {
		return
	}
	if _, err := youEnded(b, a.rec, now); err != nil {
		s.log.Error("record that you ended a session", "agent", id, "err", err)
	}
}

// decide settles lost, a run lost with its server: its agent's conversation is
// resumed under an operation written to b, or not (logged), or, without a
// conversation, it fails, or for a harness that can have none until your first prompt
// (model.HarnessFacts.IDAtPrompt) starts afresh. Callers hold mu.
func (s *State) decide(b *batch, lost store.Hosted, now time.Time) (Resume, bool) {
	if lost.AgentID == "" {
		s.log.Info("can't resume a run attn's tmux lost: "+model.HarnessWord(lost.Harness)+" never listed it", "run", lost.RunID)
		return Resume{}, false
	}
	a, err := s.followed(lost.AgentID)
	if err != nil {
		s.log.Error("can't resume a run attn's tmux lost", "run", lost.RunID, "agent", lost.AgentID, "err", err)
		return Resume{}, false
	}
	why := s.notResumed(a)
	if why == "" && slices.ContainsFunc(b.ops, func(op store.Operation) bool {
		return op.AgentID == a.rec.ID && op.State == model.OperationStarting
	}) {
		why = skipResuming // another lost run of the same agent resumes it
	}
	if why != "" {
		s.log.Info("not resuming an agent attn's tmux lost", "agent", a.rec.ID, "run", lost.RunID, "why", why)
		return Resume{}, false
	}
	if why := s.taken(b, a.rec, a.rec.SessionID); why != "" {
		s.failResume(b, a.rec, store.Operation{Kind: model.OperationResume, RunID: lost.RunID}, Reason{Cause: CauseTaken, Text: why}, now)
		return Resume{}, false
	}
	from := ""
	switch {
	case a.rec.SessionID != "":
	case model.HarnessFactsOf(a.rec.Harness).IDAtPrompt:
		from = s.lastProcess(a.rec.ID, lost.CreatedAt)
	default:
		s.failResume(b, a.rec, store.Operation{Kind: model.OperationResume, RunID: lost.RunID}, Reason{Cause: CauseNoConversation, Text: fmt.Sprintf(whyNoConversation, model.HarnessWordsOf(a.rec.Harness).Word)}, now)
		return Resume{}, false
	}
	lost = s.carried(lost)
	op := takeResume(b, a.rec.ID, restartKey(lost.RunID), RunID(restartKey(lost.RunID)), lost, from, !hasBegun(a.rec), s.goesOn(lost.Harness), now)
	return Resume{Op: opView(op), New: true, Host: s.opts.NodeID, Harness: lost.Harness, Dir: lost.Dir, Session: a.rec.SessionID, Args: lost.Args, Begun: hasBegun(a.rec), Lost: from}, true
}

// hasBegun reports whether rec's conversation has begun, for a resume of it. One that
// its harness named itself (model.HarnessFacts.IDAtPrompt) counts as begun whatever attn
// saw of it, also with no prompt yet: it is resumed by its id, never begun under it.
func hasBegun(rec store.Agent) bool {
	return rec.Begun || rec.SessionID != "" && model.HarnessFactsOf(rec.Harness).IDAtPrompt
}

// lastProcess is the key of the process of agent id's latest run, "" where attn has
// seen none since since. Callers hold mu.
func (s *State) lastProcess(id string, since time.Time) string {
	ctx, cancel := storeCtx()
	defer cancel()
	r, err := s.store.LastRun(ctx, id)
	if err != nil && !isNotFound(err) {
		s.log.Error("read an agent's latest run", "agent", id, "err", err)
	}
	if err != nil || r.StartedAt.Before(since) {
		return ""
	}
	return r.Key
}

// notResumed says why attn doesn't resume a after its run was lost, or "": its
// process lives, another process runs its conversation, Codex's daemon included
// (which taken says of a harness it is asked for, and by which agent), attn is
// already resuming it, or you archived it. Callers hold mu.
func (s *State) notResumed(a agent) string {
	switch {
	case a.run != "" && !s.servedOnly(a):
		return skipRunning
	case !model.HarnessFactsOf(a.rec.Harness).OneProcess && s.sessionRuns(a.rec.SessionID):
		return skipRunning
	case s.resumingNow(a.rec.ID):
		return skipResuming
	case archived(a.rec):
		return skipArchived
	}
	return ""
}

// sessionRuns reports whether any agent's live run carries conversation
// session; resuming it again would put a second process on it. A session
// only its harness's server runs, which no pane of attn's tmux shows, isn't
// counted: two clients may show one OpenCode session. A Codex thread of its
// daemon's is: one process at a time has it open to write. Callers hold mu.
func (s *State) sessionRuns(session string) bool {
	if session == "" {
		return false
	}
	for _, a := range s.agents {
		if a.run != "" && a.rec.SessionID == session && (!s.servedOnly(a) || s.daemons(a)) {
			return true
		}
	}
	return false
}

// taken is why rec's agent isn't brought back on conversation session, or "": another
// agent runs on it, or is being brought back on it, by an operation under way or one b
// takes. It is asked only where a harness has a conversation in one process at a time
// (model.HarnessFacts.OneProcess): two started on one at once would each find it free.
// Where attn can't read which conversation one of those is on, it may be this one.
//
// An operation under way is the claim, be it a resume, a restart or a move. Whoever
// takes one, or gives an agent a conversation while it has one, asks first and holds mu
// from then on, so that of two only one gets it; and it is let go as the operation ends,
// however it does. A restart and a move ask again before they end anything. Callers hold
// mu.
func (s *State) taken(b *batch, rec store.Agent, session string) string {
	if session == "" || !model.HarnessFactsOf(rec.Harness).OneProcess {
		return ""
	}
	for id, other := range s.agents {
		if id != rec.ID && other.run != "" && other.rec.SessionID == session {
			return takenBy(other.rec)
		}
	}
	// One whose run has gone may be followed no longer, until what brings it back is
	// written.
	ids := slices.Concat(sortedKeys(s.resuming), sortedKeys(s.restarts), sortedKeys(s.moves))
	for _, op := range b.ops {
		if op.State == model.OperationStarting {
			ids = append(ids, op.AgentID)
		}
	}
	unread := ""
	for _, id := range ids {
		if id == rec.ID {
			continue
		}
		other, err := s.agentRecord(id)
		if err != nil {
			s.log.Error("not bringing an agent back, as attn can't read which conversation another is brought back on", "agent", rec.ID, "other", id, "err", err)
			unread = whyMayRun
			continue
		}
		if other.SessionID == session {
			return takenBy(other)
		}
	}
	return unread
}

// takenBy is why no other agent is brought back on rec's conversation.
func takenBy(rec store.Agent) string {
	return fmt.Sprintf("%s: “%s”", whyTaken, cmp.Or(rec.Card.Title, rec.Title))
}

// harnessCan reports whether the node runs harness with part among its
// handshake's capabilities. Callers hold mu.
func (s *State) harnessCan(harness, part string) bool {
	i := slices.IndexFunc(s.opts.Harnesses, func(h node.HarnessInfo) bool { return h.ID == harness })
	return i >= 0 && slices.Contains(s.opts.Harnesses[i].Capabilities, part)
}

// servedOnly reports whether a's live run has no process of its own and no
// pane of attn's tmux: an OpenCode session going on in its server, or open
// in a TUI of yours, or a Codex one of its shared daemon's. Its key tells, before
// a look has shown its pid too. Callers hold mu.
func (s *State) servedOnly(a agent) bool {
	_, _, own := s.processKey(a.rec.Host, a.run)
	return !own && a.runID == "" && s.harnessCan(a.rec.Harness, model.CapServed)
}

// unlooked reports whether r's agent has a run in a process that no look since attn
// started has shown, or shown to have gone: its harness can't be read yet. Callers
// hold mu.
func (s *State) unlooked(r store.Hosted) bool {
	a := s.agents[r.AgentID]
	return a.run != "" && a.unshown && !s.servedOnly(a)
}

// daemons reports whether a shared server of a's harness runs it, where the
// harness runs those attn hosts in their own processes: a Codex of its daemon's.
// Callers hold mu.
func (s *State) daemons(a agent) bool {
	return s.servedOnly(a) && s.harnessCan(a.rec.Harness, model.CapHostsAlone)
}

// goesOn reports whether a session of harness that attn hosts goes on in the
// harness's server once its own process ends, as OpenCode's does. Callers hold
// mu.
func (s *State) goesOn(harness string) bool {
	return s.harnessCan(harness, model.CapServed) && !s.harnessCan(harness, model.CapHostsAlone)
}

// takeResume writes to b a starting resume of agent id's conversation under
// key, in run, as last hosted in from. lost is the key of the process that run
// had, where what it was on is still to be asked (Resume.Lost), which the operation
// keeps for a later daemon. fresh means attn never saw the conversation begin, so it
// expects to start afresh (ResumeAfresh); served that its harness's server runs its
// turns on without it.
func takeResume(b *batch, id, key, run string, from store.Hosted, lost string, fresh, served bool, now time.Time) store.Operation {
	op := store.Operation{
		ID: operationID(key), Key: key, Kind: model.OperationResume, AgentID: id, RunKey: lost, RunID: run,
		State: model.OperationStarting, Detail: resumeNote(key, from.Turn, fresh, served), Fresh: fresh, CreatedAt: now,
	}
	b.ops = append(b.ops, op)
	b.hosted = append(b.hosted, store.Hosted{RunID: op.RunID, AgentID: id, Harness: from.Harness, Dir: from.Dir, Args: from.Args, State: store.HostedLive, CreatedAt: now})
	return op
}

// takeResumed keeps op, a starting resume, and what its agent's card will say
// once its run shows (noteOf), so the card says it from the first poll that
// sees the run, before the start has returned. Callers hold mu.
func (s *State) takeResumed(op store.Operation) {
	s.resuming[op.AgentID] = op
	if op.Detail != "" {
		s.notes[op.AgentID] = resumedNote{run: op.RunID, text: op.Detail}
	}
}

// keepAgent follows rec as a write left it: an agent the state already
// follows, or one off the board that now needs you because its resume
// failed. Callers hold mu.
func (s *State) keepAgent(rec store.Agent, now time.Time) {
	if a, ok := s.agents[rec.ID]; ok {
		a.rec = rec
		s.take(a)
		return
	}
	if kept(rec) {
		s.agents[rec.ID] = endedAgent(rec, now)
	}
}

// followResumed loads agent id, which attn is resuming, from attn.db when the
// state doesn't already follow it: its process ended and nothing kept it on
// the board, which it returns to as it is resumed (follows). Callers hold mu.
func (s *State) followResumed(id string, now time.Time) {
	if _, ok := s.agents[id]; ok {
		return
	}
	ctx, cancel := storeCtx()
	defer cancel()
	rec, err := s.store.Agent(ctx, id)
	if err != nil {
		s.log.Error("follow an agent attn resumes", "agent", textutil.LogValue(id), "err", textutil.LogError(err))
		return
	}
	s.take(endedAgent(rec, now))
}

// BeginResume takes a resume of agent id's conversation under key; false for an
// agent whose process lives, which Act resumes. It refuses what can't resume
// here (ErrEnded), one already resuming (ErrCantResume), and the desk.
func (s *State) BeginResume(id, key string, now time.Time) (Resume, bool, error) {
	return s.beginResume(id, key, false, now)
}

// beginResume is BeginResume of agent id; with chief set it resumes only the
// chief's desk, refusing any other agent, and otherwise refuses the desk.
func (s *State) beginResume(id, key string, chief bool, now time.Time) (Resume, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	if op, ok, err := s.replayResume(key, id); ok || err != nil {
		return Resume{Op: op}, ok, err
	}
	a, err := s.followed(id)
	stoppingRun, stopping := s.stoppingFor(id)
	taken := s.taken(newBatch(), a.rec, a.rec.SessionID)
	switch {
	case err != nil:
		return Resume{}, false, err
	case chief && !s.isChief(id):
		return Resume{}, false, refuse(ErrCantResume, "%s", whyNotChief)
	case !chief && s.isChief(id):
		return Resume{}, false, refuse(ErrCantResume, "%s", whyChiefsDesk)
	case a.activity != model.ActivityEnded:
		return Resume{}, false, nil
	case s.remote(a) && !s.runsHarness(a.rec.Host, a.rec.Harness):
		return Resume{}, false, refuse(ErrEnded, "%s", remoteResume(a, s.view(a)))
	case (!s.remote(a) && !s.opts.Hosts) || a.rec.SessionID == "", model.HarnessFactsOf(a.rec.Harness).Watched:
		return Resume{}, false, refuse(ErrEnded, "%s", endedRefusal(s.view(a)))
	case s.movingNow(id), s.resuming[id].Kind == model.OperationMove:
		return Resume{}, false, refuse(ErrCantResume, "attn is moving it into its tmux: it's on the board as it starts")
	case s.resumingNow(id):
		return Resume{}, false, refuse(ErrCantResume, "%s", resumingRefusal(a.rec, s.resuming[id].Fresh))
	case s.restartingNow(id):
		return Resume{}, false, refuse(ErrCantResume, "attn is restarting it: it's on the board as it starts")
	case stopping:
		return Resume{}, false, refuse(ErrCantResume, "%s", s.stopWords(stoppingRun))
	case taken != "":
		return Resume{}, false, refuse(ErrCantResume, "%s", taken)
	case s.sessionRuns(a.rec.SessionID):
		return Resume{}, false, refuse(ErrCantResume, "%s", whyTaken)
	}
	last, err := s.resumeFrom(a)
	if err != nil {
		return Resume{}, false, err
	}
	switch {
	case chief:
		last.Dir = s.opts.ChiefHome
	case s.inChiefHome(last.Dir):
		return Resume{}, false, refuse(ErrCantResume, "%s", WhyInChiefHome)
	}
	b := newBatch()
	if held(a.rec.Intent.Kind) {
		if _, err := setIntent(b, a.rec, store.Intent{Kind: model.IntentActive, At: now}, now, store.SourceYou, ""); err != nil {
			return Resume{}, false, err
		}
	}
	last.Harness = a.rec.Harness
	op := takeResume(b, id, key, s.keyOn(a.rec.Host, RunID(key)), last, "", !hasBegun(a.rec), s.goesOn(last.Harness), now)
	if err := s.commit(b, now); err != nil {
		s.settle(false, now)
		return Resume{}, false, fmt.Errorf("record the resume of %s: %w", id, err)
	}
	s.takeResumed(op)
	if rec, ok := b.agents[id]; ok {
		s.keepAgent(rec, now)
	}
	s.followResumed(id, now)
	s.settle(true, now)
	return Resume{Op: opView(op), New: true, Host: a.rec.Host, Harness: last.Harness, Dir: last.Dir, Session: a.rec.SessionID, Args: last.Args, Begun: hasBegun(a.rec)}, true, nil
}

// resumeFrom returns the folder and arguments of a's latest run, hosted or
// yours (if attn read its arguments), or a's folder with none. Callers hold mu.
func (s *State) resumeFrom(a agent) (store.Hosted, error) {
	ctx, cancel := storeCtx()
	defer cancel()
	last, err := s.store.LastHosted(ctx, a.rec.ID)
	if err != nil && !isNotFound(err) {
		return store.Hosted{}, err
	}
	yours, err := s.store.LastRunArgs(ctx, a.rec.ID)
	switch {
	case isNotFound(err):
	case err != nil:
		return store.Hosted{}, err
	case last.RunID == "" || yours.StartedAt.After(last.CreatedAt):
		last = store.Hosted{Args: yours.Args}
	}
	last.Dir = cmp.Or(last.Dir, a.rec.Cwd)
	last.Harness = cmp.Or(last.Harness, a.rec.Harness)
	return s.carried(last), nil
}

// carried returns from with the arguments a resume carries, as its harness
// knows; a harness that can't say keeps none.
func (s *State) carried(from store.Hosted) store.Hosted {
	if s.opts.Carried == nil {
		return from
	}
	if args, ok := s.opts.Carried(from.Harness, from.Args); ok {
		from.Args = args
	} else {
		from.Args = nil
	}
	return from
}

// resumingRefusal says why resume refuses rec, which attn is already resuming
// (or starting afresh), and where it is meanwhile.
func resumingRefusal(rec store.Agent, fresh bool) string {
	doing := "attn is resuming it already"
	if fresh {
		doing = "attn is starting it again already"
	}
	if archived(rec) {
		h := model.HarnessWordsOf(rec.Harness)
		return doing + ": it's on the board once " + h.Word + " " + h.Shows
	}
	return doing + ": it's on the board as it starts"
}

func (s *State) resumingNow(id string) bool {
	_, ok := s.resuming[id]
	return ok
}

// replayResume returns the resume already taken under key, if any. Callers
// hold mu.
func (s *State) replayResume(key, id string) (model.Operation, bool, error) {
	ctx, cancel := storeCtx()
	defer cancel()
	op, err := s.store.OperationByKey(ctx, key)
	switch {
	case isNotFound(err):
		return model.Operation{}, false, nil
	case err != nil:
		return model.Operation{}, false, err
	case op.Kind != model.OperationResume || op.AgentID != id:
		return model.Operation{}, false, refuse(ErrKeyReused, "%q was used for another request", key)
	}
	if open, ok := s.resuming[id]; ok && open.ID == op.ID {
		op = open
	}
	return opView(op), true, nil
}

// OpenResumes returns, once, the resumes a daemon left starting, for the caller
// to restart under their run ids. One whose start noted a server waits for
// Claude instead, since a silent server might get a second copy. One on a
// host that isn't answering waits for it, and one whose agent or old process
// can't be read until it can: an observation then has the runs judged, which
// hands it out (leftWaiting).
func (s *State) OpenResumes(now time.Time) []Resume {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.polled || len(s.left) == 0 {
		return nil
	}
	now = stamp(now)
	var out []Resume
	for _, op := range s.openResumes() {
		r, shows := s.hosted[op.RunID], s.runShows(op.RunID)
		if !s.left[op.ID] || !s.reachOf(s.hostOfRun(op.RunID), r.Harness).answers || s.unlooked(r) {
			continue
		}
		rec, err := s.agentRecord(op.AgentID)
		if err != nil && !shows && r.Server == "" {
			if isNotFound(err) {
				s.log.Error("can't resume an agent a daemon was resuming, as attn.db has it no more", "agent", op.AgentID)
				s.endResume(op, model.OperationFailed, Reason{Cause: CauseNoAgent, Text: "attn has no record of its agent any more"}, now)
			} else if !s.unread[op.ID] {
				s.unread[op.ID] = true
				s.log.Error("can't resume an agent a daemon was resuming, as attn can't read it; trying again at every poll", "agent", op.AgentID, "err", err)
			}
			continue
		}
		delete(s.left, op.ID)
		run, taken := s.agents[op.AgentID].run, s.taken(newBatch(), rec, rec.SessionID)
		switch {
		case shows:
			s.endResume(op, model.OperationStarted, Reason{Text: op.Detail}, now)
		case run == "" && taken != "":
			s.endResume(op, model.OperationFailed, Reason{Cause: CauseTaken, Text: taken}, now)
		case run != "" || s.sessionRuns(rec.SessionID):
			s.endResume(op, model.OperationSkipped, Reason{Text: skipRunning}, now)
		case r.Server != "":
			s.awaiting[op.ID] = true
			s.log.Info("waiting for "+s.wordOf(op.AgentID)+" to list the run of a resume a daemon left", "agent", op.AgentID, "run", op.RunID)
		default:
			if _, ok := s.agents[op.AgentID]; !ok {
				s.take(endedAgent(rec, now)) // unread until now: on the board as it starts
				s.settle(true, now)
			}
			lost := ""
			if rec.SessionID == "" {
				lost = op.RunKey
			}
			out = append(out, Resume{Op: opView(op), New: true, Host: s.hostOfRun(op.RunID), Harness: r.Harness, Dir: r.Dir, Session: rec.SessionID, Args: r.Args, Begun: hasBegun(rec), Lost: lost})
		}
	}
	return out
}

// leftWaiting reports whether a resume a daemon left waits on a host that
// answers now, for OpenResumes to hand out. Callers hold mu.
func (s *State) leftWaiting() bool {
	for _, op := range s.resuming {
		if s.left[op.ID] && s.reachOf(s.hostOfRun(op.RunID), s.hosted[op.RunID].Harness).answers {
			return true
		}
	}
	return false
}

// runShows reports whether the poll shows run, a run id in the runtime, as
// an agent's live run, meaning Claude listed it. Callers hold mu.
func (s *State) runShows(run string) bool {
	for _, a := range s.agents {
		if a.run != "" && a.runID == run {
			return true
		}
	}
	return false
}

// observedHosting takes in an observation, judging the hosted runs on the first
// and whenever Hosting would be pending, and reports whether a resume started.
// Callers hold mu.
func (s *State) observedHosting(now time.Time) bool {
	if !s.polled {
		s.polled = true
		signal(s.judge)
	}
	started := false
	for _, op := range s.openResumes() {
		if s.awaiting[op.ID] && s.runShows(op.RunID) {
			s.endResume(op, model.OperationStarted, Reason{Text: op.Detail}, now)
			started = true
		}
	}
	if len(s.awaiting) > 0 || len(s.stopping) > 0 || len(s.unconfirmed) > 0 || len(s.unshown) > 0 || s.restartsStarting() || s.leftWaiting() {
		signal(s.judge)
	}
	return started
}

// openResumes returns the resumes in flight, oldest first. Callers hold mu.
func (s *State) openResumes() []store.Operation {
	out := make([]store.Operation, 0, len(s.resuming))
	for _, id := range sortedKeys(s.resuming) {
		out = append(out, s.resuming[id])
	}
	slices.SortStableFunc(out, func(a, b store.Operation) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out
}

// ResumeStarted records that resume op started its run; it has started once the
// poll shows that run, and fails if the runtime stops hosting it first.
func (s *State) ResumeStarted(opID string, now time.Time) model.Operation {
	s.mu.Lock()
	defer s.mu.Unlock()
	op, ok := s.resumeOp(opID)
	switch {
	case !ok:
		return s.operationNow(opID)
	case s.runShows(op.RunID):
		return s.endResume(op, model.OperationStarted, Reason{Text: op.Detail}, stamp(now))
	}
	s.awaiting[op.ID] = true
	return opView(op)
}

// ResumeSays adds says, a clause, to what the card of resume opID's agent says at its
// prompt: what the start couldn't give it. It comes before ResumeStarted, so its run may
// show already.
func (s *State) ResumeSays(opID, says string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	op, ok := s.resumeOp(opID)
	if !ok {
		return
	}
	if op.Detail != "" {
		says = op.Detail + "; " + says
	}
	op.Detail = says
	s.startsAs(newBatch(), op, stamp(now))
}

// ResumeAfresh settles, once the caller has looked for a transcript, whether
// resume opID starts afresh or resumes. The agent is the same either way.
func (s *State) ResumeAfresh(opID string, afresh bool, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	op, ok := s.resumeOp(opID)
	if !ok {
		return
	}
	// Where attn couldn't tell of one, ResumeRecalled has said so.
	if afresh && op.Detail != noteCantTell && op.Detail != noteNeither {
		s.log.Info("starting an agent afresh: its conversation never began", "agent", op.AgentID, "run", op.RunID, "operation", op.ID)
	}
	if op.Fresh == afresh {
		return
	}
	if !afresh {
		s.log.Info("resuming an agent attn never saw begin: its transcript is there", "agent", op.AgentID, "run", op.RunID, "operation", op.ID)
	}
	// A conversation attn never saw begin had no turn to cut short.
	op.Fresh, op.Detail = afresh, resumeNote(op.Key, false, afresh, false)
	s.startsAs(newBatch(), op, stamp(now))
}

// ResumeRecalled settles how resume opID starts an agent of which attn knows no
// conversation, by what its lost run left (node.Recaller): on the one it had, which
// is the agent's from now; or afresh, with a card that says what attn can't know:
// that its first prompt, which attn never gives a second time, may have been sent,
// or, for err, whether it had one at all. It returns why the agent can't be resumed,
// changing nothing, where the conversation is one that another agent runs on, or is
// being brought back on (taken), or where the agent's own record can't be read.
func (s *State) ResumeRecalled(opID string, got node.Recalled, err error, now time.Time) Reason {
	s.mu.Lock()
	defer s.mu.Unlock()
	op, ok := s.resumeOp(opID)
	if !ok {
		return Reason{}
	}
	about := []any{"agent", op.AgentID, "run", op.RunID, "operation", op.ID}
	var rec store.Agent
	if err == nil && got.Session != "" {
		var unread error
		if rec, unread = s.agentRecord(op.AgentID); unread != nil {
			s.log.Error("record the conversation an agent had", append(about, "err", unread)...)
			return Reason{Cause: CauseNoConversation, Text: whyNoRecord}
		}
		if why := s.taken(newBatch(), rec, got.Session); why != "" {
			return Reason{Cause: CauseTaken, Text: why}
		}
	}
	now = stamp(now)
	b := newBatch()
	op.Fresh, op.Detail = true, resumeNote(op.Key, false, true, false)
	switch {
	case err != nil:
		s.log.Warn("can't tell whether an agent attn's tmux lost had a conversation; starting it afresh", append(about, "prompted", got.Prompted, "err", err)...)
		if op.Detail = noteCantTell; got.Prompted {
			op.Detail = noteNeither
		}
	case got.Session != "":
		s.log.Info("resuming an agent whose conversation attn never saw: its lost run had one", about...)
		op.Fresh, op.Detail = false, resumeNote(op.Key, false, false, false)
		rec.SessionID, rec.Begun = got.Session, true
		b.save(rec)
		b.convs = append(b.convs, conversation{sessionID: got.Session, agentID: rec.ID, at: now})
	}
	if err == nil && op.Fresh && got.Prompted {
		op.Detail = notePrompted
	}
	s.startsAs(b, op, now)
	return Reason{}
}

// startsAs keeps, with b, how op, a starting resume, is to start its agent. Callers
// hold mu.
func (s *State) startsAs(b *batch, op store.Operation, now time.Time) {
	b.ops = append(b.ops, op)
	if err := s.commit(b, now); err != nil {
		// attn.db keeps how it was to start, which a later daemon judges anew;
		// this one starts it as found regardless.
		s.log.Error("record how a resume starts its agent", "operation", op.ID, "fresh", op.Fresh, "err", err)
	}
	// Written or not: a conversation it starts on is its agent's from now (taken).
	for _, rec := range b.agents {
		s.keepAgent(rec, now)
	}
	delete(s.notes, op.AgentID)
	s.takeResumed(op)
	s.settle(true, now)
}

// resumeNote returns what an agent's card says at its prompt after the resume
// under key: resumed, or started again if fresh, after a restart; cut short if
// a turn was running when its run was lost, unless served, its harness's
// server running that turn on (OpenCode's next server resumes it), which a
// resume you asked for says nothing of; nothing for one you asked back.
func resumeNote(key string, turn, fresh, served bool) string {
	restart := strings.HasPrefix(key, restartPrefix)
	switch {
	case fresh && restart:
		return noteStartedAgain
	case fresh:
		return ""
	case turn && !served:
		return noteCutShort
	case restart:
		return noteRestarted
	}
	return ""
}

// resumesInto reports whether run, a run id in the runtime, is the run an
// attn resume of agent id starts. Callers hold mu.
func (s *State) resumesInto(id, run string) bool {
	op, ok := s.resuming[id]
	return ok && run != "" && op.RunID == run
}

// startsAfresh reports whether run, a run id in the runtime, is agent id's
// run that an attn resume starts afresh. Callers hold mu.
func (s *State) startsAfresh(id, run string) bool {
	return s.resumesInto(id, run) && s.resuming[id].Fresh
}

// ResumeFailed records that resume op didn't start, for the reason why; its
// agent then needs you, saying so, unless you archived it.
func (s *State) ResumeFailed(opID string, why Reason, now time.Time) model.Operation {
	s.mu.Lock()
	defer s.mu.Unlock()
	op, ok := s.resumeOp(opID)
	if !ok {
		return s.operationNow(opID)
	}
	return s.endResume(op, model.OperationFailed, why, stamp(now))
}

// resumeOp returns resume op opID while it is starting. Callers hold mu.
func (s *State) resumeOp(opID string) (store.Operation, bool) {
	for _, op := range s.resuming {
		if op.ID == opID {
			return op, true
		}
	}
	return store.Operation{}, false
}

// operationNow returns operation id as attn.db has it, or as asked when it
// can't be read. Callers hold mu.
func (s *State) operationNow(id string) model.Operation {
	op, err := s.storedOperation(id)
	if err != nil {
		s.log.Error("read a resume", "operation", id, "err", err)
		return model.Operation{ID: id, Kind: model.OperationResume}
	}
	return op
}

// endResume ends op in state with reason why. A failed write leaves attn.db
// saying it is starting, so the next daemon retries under the same run id.
// Callers hold mu.
func (s *State) endResume(op store.Operation, state model.OperationState, why Reason, now time.Time) model.Operation {
	op.State, op.Detail, op.EndedAt = state, why.Text, now
	delete(s.resuming, op.AgentID)
	delete(s.awaiting, op.ID)
	delete(s.left, op.ID)
	s.opChanged()
	rec, err := s.agentRecord(op.AgentID)
	if err != nil && why.Cause != CauseNoAgent {
		s.log.Error("record how a resume went", "operation", op.ID, "err", err)
		return opView(op)
	}
	b := newBatch()
	b.ops = append(b.ops, op)
	if state != model.OperationStarted {
		delete(s.notes, op.AgentID)
	}
	switch {
	case state == model.OperationStarted && op.Kind == model.OperationMove:
		err = b.event(rec, now, store.SourcePoll, store.EventMoved, movePayload{Operation: op.ID, Run: op.RunID})
		s.log.Info("moved a session you started into attn's tmux", "operation", op.ID, "agent", op.AgentID, "run", op.RunID, "fresh", op.Fresh)
	case state == model.OperationStarted:
		p := resumePayload{Operation: op.ID, Run: op.RunID, Restart: strings.HasPrefix(op.Key, restartPrefix), Fresh: op.Fresh, Note: why.Text}
		err = b.event(rec, now, store.SourcePoll, store.EventResumed, p)
		s.log.Info("resumed an agent in attn's tmux", "agent", op.AgentID, "run", op.RunID, "fresh", op.Fresh)
	case state == model.OperationFailed:
		if r, ok := s.hosted[op.RunID]; ok {
			r.State, r.EndedAt = store.HostedEnded, now
			b.hosted = append(b.hosted, r)
		}
		if err == nil {
			s.failResume(b, rec, op, why, now)
		}
		err = nil // with no agent to say it on, its claim is let go all the same
	case state == model.OperationSkipped:
		s.log.Info("not resuming an agent a daemon was resuming", "agent", op.AgentID, "run", op.RunID, "cause", why.Cause)
		if op.Kind == model.OperationMove {
			err = b.event(rec, now, store.SourcePoll, store.EventMoveSkipped, movePayload{Operation: op.ID, Why: why.Text})
		}
	}
	if err == nil {
		err = s.commit(b, now)
	}
	if err != nil {
		s.log.Error("record how a resume went", "operation", op.ID, "err", err)
	} else {
		if written, ok := b.agents[rec.ID]; ok {
			s.keepAgent(written, now)
		}
		if state == model.OperationSkipped {
			s.stopSkipped(op)
		}
	}
	s.settle(true, now)
	return opView(op)
}

// archiveResume skips attn's starting resume of rec's agent as source archives
// it. The caller calls done after writing b, which stops the resume's run, or
// restores the resume if the write failed. Callers hold mu.
func (s *State) archiveResume(b *batch, rec store.Agent, source store.Source, now time.Time) (done func(written bool), err error) {
	id := rec.ID
	op, ok := s.resuming[id]
	if !ok {
		return func(bool) {}, nil
	}
	skipped := op
	skipped.State, skipped.Detail, skipped.EndedAt = model.OperationSkipped, skipYouArchived, now
	if op.Kind == model.OperationMove {
		if err := b.event(rec, now, source, store.EventMoveSkipped, movePayload{Operation: op.ID, Why: whyMoveArchived}); err != nil {
			return nil, err
		}
	}
	b.ops = append(b.ops, skipped)
	awaiting, left := s.awaiting[op.ID], s.left[op.ID]
	note, noted := s.notes[id]
	delete(s.resuming, id)
	delete(s.awaiting, op.ID)
	delete(s.left, op.ID)
	delete(s.notes, id)
	return func(written bool) {
		if !written {
			s.resuming[id] = op
			if awaiting {
				s.awaiting[op.ID] = true
			}
			if left {
				s.left[op.ID] = true
			}
			if noted {
				s.notes[id] = note
			}
			return
		}
		s.opChanged()
		s.log.Info("not resuming an agent attn was resuming", "agent", id, "run", op.RunID, "why", skipYouArchived)
		s.stopSkipped(op)
	}, nil
}

// stopSkipped has the run of op, a resume skipped as it started, stopped
// once the runtime hosts it (if it started or starts), and the runs judged,
// which stops it. Callers hold mu.
func (s *State) stopSkipped(op store.Operation) {
	r, live := s.hosted[op.RunID]
	if !live {
		return
	}
	s.skipped(r)
	signal(s.judge)
}

// skipped keeps r, the live run of a resume skipped as it started, as one to
// stop: if it began, it began after its record was made. Callers hold mu.
func (s *State) skipped(r store.Hosted) {
	s.stopping[r.RunID] = r.AgentID
	s.skippedRuns[r.AgentID] = span{from: r.CreatedAt}
}

// stopped forgets run, whose record ended now, as one to stop and as one
// whose Claude attn waits to exit; the skipped resume's run, if it began,
// began before now. Callers hold mu.
func (s *State) stopped(run string, now time.Time) {
	s.exited(run)
	delete(s.endedAs, run)
	id, ok := s.stopping[run]
	if !ok {
		return
	}
	delete(s.stopping, run)
	if sp, skipped := s.skippedRuns[id]; skipped && sp.until.IsZero() {
		s.skippedRuns[id] = span{from: sp.from, until: now}
	}
	const (
		skippedRunKeep = time.Hour
		maxSkippedRuns = 256
	)
	if len(s.skippedRuns) > 16 {
		for aid, sp := range s.skippedRuns {
			if !sp.until.IsZero() && now.Sub(sp.until) > skippedRunKeep {
				delete(s.skippedRuns, aid)
			}
		}
		for len(s.skippedRuns) > maxSkippedRuns {
			var oldestID string
			var oldest time.Time
			for aid, sp := range s.skippedRuns {
				if sp.until.IsZero() {
					continue
				}
				if oldestID == "" || sp.until.Before(oldest) {
					oldestID, oldest = aid, sp.until
				}
			}
			if oldestID == "" {
				break
			}
			delete(s.skippedRuns, oldestID)
		}
	}
}

// span is the time from one moment until another, open while until is zero.
type span struct{ from, until time.Time }

func (sp span) holds(t time.Time) bool {
	return !t.Before(sp.from) && (sp.until.IsZero() || !t.After(sp.until))
}

// ranSkipped reports whether a's run began while attn was starting and then
// stopping a resume of a's that it skipped: that resume's run, whatever run
// id the node gave it (none once its session is gone). Callers hold mu.
func (s *State) ranSkipped(a agent) bool {
	sp, ok := s.skippedRuns[a.rec.ID]
	return ok && !a.started.IsZero() && sp.holds(a.started)
}

// Stopping reports whether run is the run of a skipped resume that attn is
// still stopping (its record live).
func (s *State) Stopping(run string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.stopping[run]
	return ok
}

// stoppingFor returns a run of agent id that attn is stopping and that may
// still run: a skipped resume's, or one whose Claude attn is ending. Callers
// hold mu.
func (s *State) stoppingFor(id string) (string, bool) {
	for run, agent := range s.stopping {
		if agent == id {
			return run, true
		}
	}
	return "", false
}

// whyStopping is why resume refuses an agent while attn stops one of its
// runs: starting another beside it would put a second process on its
// conversation.
const whyStopping = "attn is stopping the resume you archived it during: try again in a moment"

// Starting reports whether resume op opID is still to start as the caller is
// about to start it: not once skipped because you archived its agent. It
// returns the operation as it is.
func (s *State) Starting(opID string) (model.Operation, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if op, ok := s.resumeOp(opID); ok {
		return opView(op), true
	}
	return s.operationNow(opID), false
}

// loseResume writes to b that resume op failed, its run lost with attn's tmux
// before Claude listed it, so the caller judges its agent again, or, on another
// host, its card says what you can do (whyLostOn). Callers hold mu.
func (s *State) loseResume(b *batch, op store.Operation, now time.Time) {
	why := Reason{Cause: CauseLost, Text: whyLost}
	if op.Fresh {
		why.Text = whyLostAfresh
	}
	if host := s.hostOfRun(op.RunID); host != s.opts.NodeID {
		why = s.whyLostOn(b, host, op.AgentID)
	}
	op.State, op.Detail, op.EndedAt = model.OperationFailed, why.Text, now
	delete(s.resuming, op.AgentID)
	delete(s.awaiting, op.ID)
	delete(s.left, op.ID)
	delete(s.notes, op.AgentID)
	s.opChanged()
	b.ops = append(b.ops, op)
	rec, err := s.agentRecord(op.AgentID)
	if err != nil {
		s.log.Error("record how a resume went", "operation", op.ID, "err", err)
		return
	}
	s.failResume(b, rec, op, why, now)
}

// failResume writes to b that resuming rec's conversation in op's run (or
// starting it afresh) failed: its event and, unless you archived it, why on the
// agent, which then needs you. Callers hold mu.
func (s *State) failResume(b *batch, rec store.Agent, op store.Operation, why Reason, now time.Time) {
	if !archived(rec) {
		rec.ResumeFailed = why.Text
	}
	typ, p := store.EventResumeFailed, any(resumePayload{Run: op.RunID, Fresh: op.Fresh, Why: why.Text})
	if op.Kind == model.OperationMove {
		typ, p = store.EventMoveFailed, movePayload{Operation: op.ID, Run: op.RunID, Why: why.Text}
	}
	if err := b.event(rec, now, store.SourcePoll, typ, p); err != nil {
		s.log.Error("record a resume that failed", "agent", rec.ID, "err", err)
	}
	// Its words often name its folder: the card and events carry them, the log
	// only its cause.
	s.log.Warn("couldn't resume an agent in attn's tmux", "agent", rec.ID, "run", op.RunID, "kind", op.Kind, "cause", why.Cause)
}

// moveHosted transfers what attn keeps of agent from's hosted runs to into,
// as a merge did in attn.db: resumes, runs to stop, when a skipped one ran,
// and its place as the chief's desk. Callers hold mu.
func (s *State) moveHosted(from, into string) {
	s.mergeChief(from, into)
	for id, h := range s.hosted {
		if h.AgentID == from {
			h.AgentID = into
			s.hosted[id] = h
		}
	}
	if op, ok := s.resuming[from]; ok {
		delete(s.resuming, from)
		op.AgentID = into
		s.resuming[into] = op
	}
	for run, id := range s.stopping {
		if id == from {
			s.stopping[run] = into
		}
	}
	if sp, ok := s.skippedRuns[from]; ok {
		delete(s.skippedRuns, from)
		s.skippedRuns[into] = sp
	}
	delete(s.notes, from)
}

// hostedSeen keeps r's hosted run record as agent id's; a hosted run attn.db
// has no record of gets one, and the runs are judged. They are judged too
// when the agent's run leaves the hosted run it showed in and lives on, as
// a session does that a served harness's TUI let go: that hosted run ended
// or was lost, with no run of the agent's ending to say so. Callers hold mu.
func (s *State) hostedSeen(b *batch, id string, r node.Run, observed bool, now time.Time) {
	if was := s.agents[id].runID; was != "" && was != r.RunID {
		signal(s.judge)
	}
	if r.Kind == model.KindInteractive {
		// A TUI shows its session: that ends as this one goes, not the last.
		delete(s.tuiEnds, id)
	}
	turn := r.Activity == model.ActivityRunning && !r.Background
	if n, ok := s.notes[id]; ok && !s.notePending(id, r.RunID) && (n.run != r.RunID || turn) {
		delete(s.notes, id)
	}
	if r.RunID == "" {
		return
	}
	h, known := s.hosted[r.RunID]
	if !known {
		h = store.Hosted{RunID: r.RunID, Harness: r.Harness, Dir: r.Cwd, State: store.HostedLive, CreatedAt: now}
		signal(s.judge)
	}
	next := h
	next.AgentID = id
	if observed && r.Activity != model.ActivityUnknown {
		next.Turn = turn
	}
	if !known || next.AgentID != h.AgentID || next.Turn != h.Turn {
		b.hosted = append(b.hosted, next)
	}
}

// notePending reports whether agent id's card note is for the run a resume
// in flight starts, while the agent shows in run, another: its session going
// on in its harness's server until a TUI shows it again. Callers hold mu.
func (s *State) notePending(id, run string) bool {
	n, ok := s.notes[id]
	return ok && n.run != run && s.resumesInto(id, n.run)
}

// noteOf returns what a's card says of its resume, or "": that attn is resuming
// or restarting it, or why it is back while it waits at its prompt. Callers
// hold mu.
func (s *State) noteOf(a agent, st model.State) string {
	if op, ok := s.resuming[a.rec.ID]; ok && a.run == "" {
		switch {
		case op.Kind == model.OperationMove:
			return noteMoving
		case op.Fresh:
			return noteStarting
		}
		return noteResuming
	}
	n, ok := s.notes[a.rec.ID]
	if ok && n.run == a.runID && st == model.StateNeedsYou && a.because == model.BecauseTurnDone &&
		(n.version == "" || n.version == s.healthOf(a.rec.Harness).Version) {
		return n.text
	}
	return ""
}

// resumePayload is a resume event's payload: its operation and run, whether
// attn resumed it after a restart, whether it started afresh, and what its card
// says or why it failed.
type resumePayload struct {
	Operation string `json:"operation,omitempty"`
	Run       string `json:"run"`
	Restart   bool   `json:"restart,omitempty"`
	Fresh     bool   `json:"fresh,omitempty"`
	Note      string `json:"note,omitempty"`
	Why       string `json:"why,omitempty"`
}

// resumeWords describes what became of a resume, as the Events tab says it.
func resumeWords(typ string, p resumePayload) string {
	switch {
	case typ == store.EventResumeFailed && p.Fresh:
		return "attn couldn't start it again: " + p.Why
	case typ == store.EventResumeFailed:
		return "attn couldn't resume its conversation: " + p.Why
	case p.Fresh && p.Restart:
		return "attn's tmux had stopped: attn started it again there; " + freshWords(p.Note)
	case p.Fresh:
		return "you brought it back: attn started it again in attn's tmux; " + freshWords(p.Note)
	}
	words := "you brought it back: attn resumed its conversation in attn's tmux"
	if p.Restart {
		words = "attn's tmux had stopped: attn resumed its conversation there"
	}
	// What its card says beside that: its turn cut short, or what the start couldn't
	// give it (ResumeSays).
	said := []string{words}
	for clause := range strings.SplitSeq(p.Note, "; ") {
		if clause != "" && clause != noteRestarted {
			said = append(said, clause)
		}
	}
	return strings.Join(said, "; ")
}

// freshWords is what the event of a start afresh says of the conversation there was,
// as the agent's card does by note.
func freshWords(note string) string {
	switch note {
	case noteCantTell, noteNeither:
		return strings.TrimPrefix(note, "started again; ")
	case notePrompted:
		return "it had no conversation yet, and " + note
	}
	return "it had no conversation yet"
}
