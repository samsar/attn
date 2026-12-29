package state

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// A move ends the Claude of a session you started in your own tab, at its safe
// point, and resumes the conversation in attn's tmux with the same arguments,
// as the same agent. While it is open the agent stays on the board and its
// Claude's exit isn't counted as yours. A daemon never asks a Claude to end
// more than once. For a harness whose server runs a session for several clients
// (model.HarnessFacts' MovesBeside), a move ends nothing: it opens the session in
// attn's tmux at once, and yours goes on.

// ErrCantMove means attn can't move the agent into its tmux now, or can't call
// its move off; the reason says why.
var ErrCantMove = errors.New("can't move")

// Why a move ended as it did, other than reasons built from what went wrong; %s
// is its agent's harness.
const (
	whyMoveCalledOff = "you called it off"
	whyMoveArchived  = "you archived it"
	whyMoveEnded     = "its %s ended before attn moved it"
	whyMoveOtherRun  = "it runs in another process now"
	whyMoveOutlived  = "the %s attn ended to move it took longer to exit than attn waits for it, so attn didn't start it again: " +
		"resume brings it back"
)

// noteMoving is what a card says while attn resumes its agent's conversation in
// its tmux after ending the Claude in your tab.
const noteMoving = "moving it into attn's tmux"

// moveNotExited is the detail of an ending move whose Claude has outlived End's
// wait. attn.db keeps it, so a daemon taking the move up knows that Claude was
// already asked to end and waited for. %s is its agent's harness.
const moveNotExited = "the %s attn ended in your tab hasn't exited, so attn starts nothing"

// move is an open move: its operation, its Claude's arguments, step, whether a
// previous daemon left it, and whether its ended Claude outlived End's wait
// (kept in attn.db as moveNotExited), after which no daemon asks again. putOff is
// the node's last look at its harness as its step was put off (PutOff), zero for
// one that wasn't; missed is that look where it hadn't found the Claude, whose
// process ran on. checked and changes are as a restart's.
type move struct {
	op       store.Operation
	args     []string
	step     stepState
	left     bool
	outlived bool
	putOff   time.Time
	missed   time.Time
	checked  Resume
	changes  int
}

// gone reports whether the last look found no process of a, m's agent: the Claude
// that m ends has ended, or that look missed it, which the node can tell.
func (move) gone(a agent) bool { return a.run == "" }

// elsewhere reports whether another process than the one m ends carries on the
// conversation of a, m's agent: one you resumed it in, say, as no daemon ran.
func (m move) elsewhere(a agent) bool { return a.run != "" && a.run != m.op.RunKey }

// notExited reports whether the Claude m ended has outlived End's wait with no
// step of m's under way, so attn starts nothing and m can be called off.
func (m move) notExited() bool {
	return m.outlived && m.step == stepNone
}

// MoveStep is a move step for the caller: once BeginEnd confirms, end Run and
// report with MoveEnded. Resume is the resume that will follow, which the
// caller checks before ending anything. Gone says that no process of the agent's
// was found, so the step ends nothing and needs no look first: the caller has the
// node confirm that Run has ended, and puts the step off if it runs on. Beside says
// that it ends nothing, whatever of yours runs on.
type MoveStep struct {
	Op     model.Operation
	Run    string
	Gone   bool
	Beside bool
	Resume Resume
}

// Moves is signalled when a move has a step for the caller (MoveSteps).
func (s *State) Moves() <-chan struct{} { return s.moveDue }

// BeginMove takes a move of agent id into attn's tmux under key. It refuses
// (ErrCantMove) whatever cantMove names; a request already taken under key
// returns its operation with taken false.
func (s *State) BeginMove(id, key string, now time.Time) (op model.Operation, taken bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	hash := moveHash(id)
	if op, ok, err := s.replayMove(key, id, hash); ok || err != nil {
		return op, false, err
	}
	a, err := s.followed(id)
	if err != nil {
		return model.Operation{}, false, err
	}
	if why := s.cantMove(a); why != "" {
		return model.Operation{}, false, refuse(ErrCantMove, "%s", why)
	}
	args, err := s.runArgs(a.run, a.rec.Harness)
	if err != nil {
		return model.Operation{}, false, err
	}
	m := move{op: store.Operation{
		ID: operationID(key), Key: key, Kind: model.OperationMove, AgentID: id, RunKey: a.run, RunID: RunID(key), Hash: hash,
		FromHost: a.rec.Host, FromRuntime: model.RuntimeAdopted, ToHost: s.opts.NodeID, ToRuntime: model.RuntimeTmux,
		State: model.OperationWaiting, CreatedAt: now,
	}, args: args}
	b := newBatch()
	b.ops = append(b.ops, m.op)
	if err := b.event(a.rec, now, store.SourceYou, store.EventMoveAsked, movePayload{Operation: m.op.ID}); err != nil {
		return model.Operation{}, false, err
	}
	if err := s.commit(b, now); err != nil {
		s.settle(false, now)
		return model.Operation{}, false, fmt.Errorf("record the move of %s: %w", id, err)
	}
	if rec, ok := b.agents[id]; ok {
		a.rec = rec
		s.agents[id] = a
	}
	s.moves[id] = m
	s.log.Info("moving a session you started into attn's tmux once it can", "operation", m.op.ID, "agent", id)
	s.opChanged()
	s.advanceMoves(now)
	s.settle(true, now)
	return opView(s.moves[id].op), true, nil
}

// MoveSource returns the run key of agent id's run that a move now would end, or
// open too, and its harness, or why attn can't move it (ErrCantMove). The environment its Claude began
// with is read from that run when a move is asked.
func (s *State) MoveSource(id string) (run, harness string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.followed(id)
	if err != nil {
		return "", "", err
	}
	if why := s.cantMove(a); why != "" {
		return "", "", refuse(ErrCantMove, "%s", why)
	}
	if _, err := s.runArgs(a.run, a.rec.Harness); err != nil {
		return "", "", err
	}
	return a.run, a.rec.Harness, nil
}

// cantMove says why attn can't move a into its tmux now, or "" when it can.
// Callers hold mu.
func (s *State) cantMove(a agent) string {
	_, stopping := s.stops(a)
	word := model.HarnessWord(a.rec.Harness)
	switch {
	case !s.harnessCan(a.rec.Harness, model.CapMove):
		return fmt.Sprintf("attn doesn't move %s agents into its tmux yet", s.harnessName(a.rec.Harness))
	case s.remote(a):
		return elsewhere(a, "moving an agent into attn's tmux")
	case a.run == "" || a.activity == model.ActivityEnded:
		return "its process has ended: resume brings it back, in attn's tmux"
	case s.daemons(a):
		return model.HarnessWordsOf(a.rec.Harness).InDaemon()
	case a.runID != "":
		return "attn hosts it already: it runs in attn's tmux"
	case a.rec.Kind != model.KindInteractive || a.pane != "" || a.startedBy != "":
		return "it runs as a background job of " + word + "'s, in no terminal of yours"
	case a.rec.SessionID == "":
		return word + " hasn't given it a conversation to resume yet"
	case a.cantMove != "":
		return a.cantMove
	case archived(a.rec):
		return "you archived it: resume brings it back first"
	case s.movingNow(a.rec.ID):
		return "attn is moving it already"
	case s.resumingNow(a.rec.ID), s.restartingNow(a.rec.ID), stopping:
		return "attn is ending or resuming its " + word + ": try again in a moment"
	case !s.opts.Hosts:
		return "attn can't start " + word + " here, so it has nowhere to move it"
	case s.inChiefHome(a.rec.Cwd):
		return WhyInChiefHome
	}
	return s.taken(newBatch(), a.rec, a.rec.SessionID)
}

// runArgs returns the arguments run's process, of harness, was started with, as
// attn.db keeps them for a resume; ErrCantMove when the node couldn't read
// them, since a move would lose them. Callers hold mu.
func (s *State) runArgs(run, harness string) ([]string, error) {
	ctx, cancel := storeCtx()
	defer cancel()
	ra, err := s.store.RunArgs(ctx, run)
	switch {
	case isNotFound(err):
		return nil, refuse(ErrCantMove, "attn couldn't read the arguments its %s was started with, so moving it would lose them", model.HarnessWord(harness))
	case err != nil:
		return nil, err
	}
	return ra.Args, nil
}

// CancelMove calls off attn's open move of agent id while it waits, or once its
// Claude has outlived End's wait (notExited), leaving that Claude yours. It
// refuses (ErrCantMove) when none is open or attn is ending or resuming it.
func (s *State) CancelMove(id string, now time.Time) (model.Operation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	if _, err := s.followed(id); err != nil {
		return model.Operation{}, err
	}
	m, ok := s.moves[id]
	switch {
	case ok && (m.op.State == model.OperationWaiting || m.notExited()):
	case ok, s.resuming[id].Kind == model.OperationMove:
		return model.Operation{}, refuse(ErrCantMove, "attn is moving it now: it can't be called off")
	default:
		return model.Operation{}, refuse(ErrCantMove, "attn has no move of it open")
	}
	op := s.endMove(m, model.OperationSkipped, Reason{Text: whyMoveCalledOff}, store.SourceYou, now)
	s.settle(true, now)
	return op, nil
}

// MoveSteps returns the moves' due steps, each handed out once: the Claudes to
// end. Callers take each and report back.
func (s *State) MoveSteps() []MoveStep {
	s.mu.Lock()
	defer s.mu.Unlock()
	var steps []MoveStep
	for _, m := range s.openMoves() {
		if m.step != stepDue {
			continue
		}
		rec, err := s.agentRecord(m.op.AgentID)
		if err != nil {
			s.log.Error("read an agent attn moves", "agent", m.op.AgentID, "err", err)
			continue
		}
		m.step, m.checked = stepTaken, moveResume(m, rec)
		s.moves[m.op.AgentID] = m
		beside := movesBeside(rec.Harness)
		steps = append(steps, MoveStep{
			Op: opView(m.op), Run: m.op.RunKey, Gone: !beside && m.gone(s.agents[m.op.AgentID]), Beside: beside, Resume: m.checked,
		})
	}
	return steps
}

// movesBeside reports whether a move of an agent of harness ends nothing.
func movesBeside(harness string) bool { return model.HarnessFactsOf(harness).MovesBeside }

// moveResume returns what resuming m's agent rec in attn's runtime on this Mac starts: its
// conversation, on its harness, in its folder, with the arguments its Claude
// was started with.
func moveResume(m move, rec store.Agent) Resume {
	return Resume{Op: opView(m.op), New: true, Host: model.HostLocal, Harness: rec.Harness, Dir: rec.Cwd, Session: rec.SessionID, Args: m.args, Begun: hasBegun(rec)}
}

// BeginEnd reports whether move opID should end its agent's Claude now and
// returns that Claude's run key, or "" where it wasn't found (MoveStep.Gone) or the
// move ends none (MoveStep.Beside); if not, the step is due again at the next safe point, or the move is over, its
// conversation going on in another process, taken by another agent (taken), or
// changing time and again.
func (s *State) BeginEnd(opID string, now time.Time) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	m, open := s.moveOp(opID)
	if !open || m.step != stepTaken {
		return "", false
	}
	a := s.agents[m.op.AgentID]
	if m.elsewhere(a) {
		s.moveElsewhere(m, now)
		s.settle(true, now)
		return "", false
	}
	if why := s.taken(newBatch(), a.rec, a.rec.SessionID); why != "" {
		s.endMove(m, model.OperationFailed, Reason{Cause: CauseTaken, Text: why}, store.SourcePoll, now)
		s.settle(true, now)
		return "", false
	}
	gone := m.gone(a)
	ready := !gone && s.moveWaits(m, a) == "" && !archived(a.rec)
	changed := ready && !moveResume(m, a.rec).asChecked(m.checked)
	if changed || !ready && (m.op.State == model.OperationWaiting || !gone) {
		m.step = stepNone
		if changed {
			m.changes++
		}
		s.moves[m.op.AgentID] = m
		if m.changes == maxChanges {
			s.endMove(m, model.OperationFailed, Reason{Cause: CauseChanging, Text: fmt.Sprintf(whyChanging, "move")}, store.SourcePoll, now)
			s.settle(true, now)
		}
		return "", false
	}
	if m.op.State != model.OperationEnding {
		m.op.State = model.OperationEnding
		b := newBatch()
		b.ops = append(b.ops, m.op)
		if err := s.commit(b, now); err != nil {
			s.log.Error("record that a move ends its agent's "+s.wordOf(m.op.AgentID), "operation", opID, "err", err)
			m.op.State, m.step, m.putOff = model.OperationWaiting, stepNone, s.lookOf(m.op.AgentID)
			s.moves[m.op.AgentID] = m
			s.settle(false, now)
			return "", false
		}
		s.opChanged()
		how := "ending its " + s.wordOf(m.op.AgentID)
		if movesBeside(a.rec.Harness) {
			how = "opening it in attn's tmux too"
		}
		s.log.Info("moving a session you started: "+how, "operation", opID, "agent", m.op.AgentID)
	}
	s.moves[m.op.AgentID] = m
	s.settle(true, now)
	if gone || movesBeside(a.rec.Harness) {
		return "", true
	}
	return m.op.RunKey, true
}

// MoveEnded records how ending move opID's Claude went: on nil the move becomes
// a starting resume for the caller, unless another process carries the
// conversation on by then; on node.ErrNotExited it fails once that Claude ends;
// any other error fails it.
func (s *State) MoveEnded(opID string, err error, now time.Time) (res Resume, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	m, open := s.moveOp(opID)
	if !open {
		return Resume{}, false
	}
	m.step = stepNone
	s.moves[m.op.AgentID] = m
	word := s.wordOf(m.op.AgentID)
	switch {
	case errors.Is(err, context.Canceled):
		return Resume{}, false
	case errors.Is(err, node.ErrNotExited):
		if !m.outlived {
			m.outlived, m.op.Detail = true, fmt.Sprintf(moveNotExited, word)
			s.moves[m.op.AgentID] = m
			s.log.Warn("the "+word+" a move asked to end hasn't exited; failing the move once it has",
				"operation", m.op.ID, "agent", m.op.AgentID, "pid", s.agents[m.op.AgentID].pid)
			b := newBatch()
			b.ops = append(b.ops, m.op)
			if err := s.commit(b, now); err != nil {
				// This daemon asks that Claude nothing more; the next asks it
				// to end once, then knows.
				s.log.Error("record that the "+word+" a move asked to end hasn't exited", "operation", m.op.ID, "err", err)
			} else {
				s.opChanged()
			}
		}
		s.settle(true, now)
		return Resume{}, false
	case err != nil:
		s.endMove(m, model.OperationFailed, Reason{Cause: CauseCantEnd, Text: "attn couldn't end its " + word + ", so it left it as it is: " + firstLine(err.Error())},
			store.SourcePoll, now)
		s.settle(true, now)
		return Resume{}, false
	case m.elsewhere(s.agents[m.op.AgentID]):
		s.moveElsewhere(m, now)
		s.settle(true, now)
		return Resume{}, false
	}
	rec, rerr := s.agentRecord(m.op.AgentID)
	if rerr != nil {
		s.log.Error("read an agent attn moves", "agent", m.op.AgentID, "err", rerr)
		m.left = true // tried again at its next observation
		s.moves[m.op.AgentID] = m
		return Resume{}, false
	}
	op := m.op
	op.State, op.Fresh = model.OperationStarting, !hasBegun(rec)
	b := newBatch()
	b.ops = append(b.ops, op)
	b.hosted = append(b.hosted, store.Hosted{RunID: op.RunID, AgentID: op.AgentID, Harness: rec.Harness, Dir: rec.Cwd, Args: m.args, State: store.HostedLive, CreatedAt: now})
	if err := s.commit(b, now); err != nil {
		s.log.Error("record that a move resumes its agent", "operation", op.ID, "err", err)
		m.left = true // its Claude is gone: tried again at its next observation
		s.moves[m.op.AgentID] = m
		s.settle(false, now)
		return Resume{}, false
	}
	delete(s.moves, op.AgentID)
	s.takeResumed(op)
	if !movesBeside(rec.Harness) {
		s.log.Info("moving a session you started: its "+word+" ended, resuming its conversation in attn's tmux", "operation", op.ID, "agent", op.AgentID, "run", op.RunID)
	}
	s.settle(true, now)
	m.op = op
	return moveResume(m, rec), true
}

// MoveFailed records that move opID failed before attn ended its Claude, for
// reason why (no login shell, its folder gone, no transcript to resume, its
// conversation open elsewhere); its Claude goes on as it is.
func (s *State) MoveFailed(opID string, why Reason, now time.Time) model.Operation {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	m, ok := s.moveOp(opID)
	if !ok {
		return s.operationNow(opID)
	}
	op := s.endMove(m, model.OperationFailed, why, store.SourcePoll, now)
	s.settle(true, now)
	return op
}

// CauseCantEnd is the cause of a move that failed because attn couldn't end its
// Claude (the node couldn't inspect or signal its process).
const CauseCantEnd = "cant_end"

// advanceMoves moves each open move on given its agent now and reports whether
// any moved. Callers hold mu.
func (s *State) advanceMoves(now time.Time) bool {
	before := s.opsChanged
	for _, m := range s.openMoves() {
		a, live := s.agents[m.op.AgentID]
		switch {
		case m.op.State == model.OperationEnding:
			s.moveEnding(m, a, now)
		case !live || a.run == "":
			s.endMove(m, model.OperationSkipped, Reason{Text: fmt.Sprintf(whyMoveEnded, s.wordOf(m.op.AgentID))}, store.SourcePoll, now)
		case archived(a.rec):
			s.endMove(m, model.OperationSkipped, Reason{Text: whyMoveArchived}, store.SourcePoll, now)
		case m.elsewhere(a) || a.runID != "":
			s.moveElsewhere(m, now)
		case m.step == stepNone && s.moveWaits(m, a) == "":
			s.moveDueNow(m)
		}
	}
	return s.opsChanged != before
}

// moveEnding moves on a move ending a's Claude: it is over once another process
// carries on the conversation, which must not run twice, and fails once an
// outlived Claude exits; one a previous daemon left, or that attn.db didn't take,
// is due again once its Claude is idle or gone, which one that a look missed isn't
// until a later look. A step under way sees to it itself (BeginEnd, MoveEnded).
// Callers hold mu.
func (s *State) moveEnding(m move, a agent, now time.Time) {
	switch {
	case m.step == stepTaken:
	case m.elsewhere(a):
		s.moveElsewhere(m, now)
	case m.step != stepNone:
	case m.outlived && m.gone(a):
		s.endMove(m, model.OperationFailed, Reason{Cause: CauseNotExited, Text: fmt.Sprintf(whyMoveOutlived, s.wordOf(m.op.AgentID))}, store.SourcePoll, now)
	case m.left && !m.outlived && (m.gone(a) && s.lookWaits(m.op.AgentID, m.missed) == "" || s.moveWaits(m, a) == ""):
		s.moveDueNow(m)
	}
}

// moveElsewhere ends m as another process carries on its agent's conversation.
// Callers hold mu.
func (s *State) moveElsewhere(m move, now time.Time) {
	s.endMove(m, model.OperationSkipped, Reason{Text: whyMoveOtherRun}, store.SourcePoll, now)
}

// moveDueNow makes m's step due and signals the caller. Callers hold mu.
func (s *State) moveDueNow(m move) {
	m.step = stepDue
	s.moves[m.op.AgentID] = m
	s.opChanged()
	signal(s.moveDue)
}

// moveWaits says what m, a's move, waits for, in words that follow "waits for",
// or "" once a is at its safe point (safePointWaits) and seen since m was put
// off, or where m ends nothing. Callers hold mu.
func (s *State) moveWaits(m move, a agent) string {
	if movesBeside(a.rec.Harness) {
		return ""
	}
	return cmp.Or(s.safePointWaits(a, false), s.lookWaits(m.op.AgentID, m.putOff))
}

// endMove ends m in state with reason why, from source, and writes its event;
// when it failed after the agent's Claude ended, the agent needs you. A failed
// write leaves attn.db where m was, for the next daemon. Callers hold mu.
func (s *State) endMove(m move, state model.OperationState, why Reason, source store.Source, now time.Time) model.Operation {
	op := m.op
	op.State, op.Detail, op.EndedAt = state, why.Text, now
	delete(s.moves, op.AgentID)
	s.opChanged()
	rec, err := s.agentRecord(op.AgentID)
	if err != nil {
		s.log.Error("record how a move went", "operation", op.ID, "err", err)
		return opView(op)
	}
	a, followed := s.agents[op.AgentID]
	b := newBatch()
	b.ops = append(b.ops, op)
	typ := store.EventMoveSkipped
	if state == model.OperationFailed {
		typ = store.EventMoveFailed
		if (!followed || a.run == "") && !archived(rec) {
			// Its Claude ended and attn didn't start it again.
			rec.ResumeFailed = why.Text
		}
		s.log.Warn("couldn't move a session you started into attn's tmux", "operation", op.ID, "agent", op.AgentID, "cause", why.Cause)
	} else {
		s.log.Info("not moving a session you started", "operation", op.ID, "agent", op.AgentID, "cause", why.Cause)
	}
	err = b.event(rec, now, source, typ, movePayload{Operation: op.ID, Why: why.Text})
	if err == nil {
		err = s.commit(b, now)
	}
	if err != nil {
		s.log.Error("record how a move went", "operation", op.ID, "err", err)
		return opView(op)
	}
	if written, ok := b.agents[rec.ID]; ok {
		s.keepAgent(written, now)
	}
	return opView(op)
}

// archiveMove skips attn's open move of rec's agent as source archives it; a
// Claude already asked to end still ends. The caller calls done after writing
// b. Callers hold mu.
func (s *State) archiveMove(b *batch, rec store.Agent, source store.Source, now time.Time) (done func(written bool), err error) {
	id := rec.ID
	m, ok := s.moves[id]
	if !ok {
		return func(bool) {}, nil
	}
	skipped := m.op
	skipped.State, skipped.Detail, skipped.EndedAt = model.OperationSkipped, whyMoveArchived, now
	if err := b.event(rec, now, source, store.EventMoveSkipped, movePayload{Operation: skipped.ID, Why: whyMoveArchived}); err != nil {
		return nil, err
	}
	b.ops = append(b.ops, skipped)
	delete(s.moves, id)
	return func(written bool) {
		if !written {
			s.moves[id] = m
			return
		}
		s.opChanged()
		s.log.Info("not moving a session you started", "operation", m.op.ID, "agent", id, "why", whyMoveArchived)
	}, nil
}

// moveEnds reports whether a's live run is the Claude a move ends, or ended to
// resume its conversation in attn's tmux, so nothing it does as it exits counts
// as you ending it. Callers hold mu.
func (s *State) moveEnds(a agent) bool {
	if a.run == "" {
		return false
	}
	if m, ok := s.moves[a.rec.ID]; ok {
		return m.op.State == model.OperationEnding && a.run == m.op.RunKey
	}
	op, ok := s.resuming[a.rec.ID]
	return ok && op.Kind == model.OperationMove && a.run == op.RunKey
}

// movingNow reports whether attn has a move of agent id open that hasn't begun
// resuming it: waiting, or ending its Claude. Callers hold mu.
func (s *State) movingNow(id string) bool {
	_, ok := s.moves[id]
	return ok
}

// moveOp returns move opID while it waits or ends. Callers hold mu.
func (s *State) moveOp(opID string) (move, bool) {
	for _, m := range s.moves {
		if m.op.ID == opID {
			return m, true
		}
	}
	return move{}, false
}

// openMoves returns the waiting or ending moves, oldest first. Callers hold mu.
func (s *State) openMoves() []move {
	out := make([]move, 0, len(s.moves))
	for _, id := range sortedKeys(s.moves) {
		out = append(out, s.moves[id])
	}
	slices.SortStableFunc(out, func(a, b move) int { return a.op.CreatedAt.Compare(b.op.CreatedAt) })
	return out
}

// mergeMoves transfers agent from's open move to into, merged into it, as the
// merge did in attn.db. Callers hold mu.
func (s *State) mergeMoves(from, into string) {
	m, ok := s.moves[from]
	if !ok {
		return
	}
	delete(s.moves, from)
	m.op.AgentID = into
	s.moves[into] = m
}

// recoverMoves takes up the moves a daemon left waiting or ending; one whose
// Claude outlived End's wait (moveNotExited) is asked nothing more. Callers own
// s alone.
func (s *State) recoverMoves(open []store.Operation) error {
	for _, op := range open {
		if op.Kind != model.OperationMove || (op.State != model.OperationWaiting && op.State != model.OperationEnding) {
			continue
		}
		ctx, cancel := storeCtx()
		ra, err := s.store.RunArgs(ctx, op.RunKey)
		cancel()
		if err != nil && !isNotFound(err) {
			return fmt.Errorf("load the arguments of a run a move ends: %w", err)
		}
		outlived := op.State == model.OperationEnding && op.Detail != "" // moveNotExited, the one detail such a move has
		s.moves[op.AgentID] = move{op: op, args: ra.Args, left: true, outlived: outlived}
	}
	return nil
}

// moveView returns a's open move as its view shows it: where it is and what it
// waits for, or that its Claude outlived End's wait. Callers hold mu.
func (s *State) moveView(a agent) *model.Move {
	if m, ok := s.moves[a.rec.ID]; ok {
		v := &model.Move{Operation: m.op.ID, State: m.op.State, NotExited: m.notExited()}
		if m.op.State == model.OperationWaiting || m.left && m.step == stepNone && !m.outlived && !m.gone(a) {
			v.Waits = s.moveWaits(m, a)
		}
		return v
	}
	if op, ok := s.resuming[a.rec.ID]; ok && op.Kind == model.OperationMove {
		return &model.Move{Operation: op.ID, State: op.State}
	}
	return nil
}

// moveDetail returns d, a's card line, with what an open move adds, or, once
// the poll sees the ended Claude still running, that instead. Callers hold mu.
func (s *State) moveDetail(a agent, d string) string {
	m, ok := s.moves[a.rec.ID]
	switch {
	case !ok:
		return d
	case m.op.State == model.OperationWaiting:
		return d + " · will move into attn"
	case m.notExited() && a.pid != 0 && a.run == m.op.RunKey:
		return fmt.Sprintf("the %s attn ended to move it hasn't exited (pid %d)", model.HarnessWord(a.rec.Harness), a.pid)
	case a.run == "":
		return noteMoving
	}
	return d + " · moving into attn"
}

// movePayload is a move event's payload: its operation and why it ended as it
// did.
type movePayload struct {
	Operation string `json:"operation"`
	Run       string `json:"run,omitempty"`
	Why       string `json:"why,omitempty"`
}

// moveWords describes what became of a move of an agent of harness, as the
// Events tab says it.
func moveWords(typ string, p movePayload, harness string) string {
	word := model.HarnessWord(harness)
	if typ == store.EventMoved && movesBeside(harness) {
		return "attn opened it in its tmux; your " + word + " goes on showing it too"
	}
	switch typ {
	case store.EventMoveAsked:
		return "you asked attn to move it into its tmux once it can"
	case store.EventMoved:
		return "attn moved it into its tmux: its " + word + " ended in your tab, its conversation resumed there"
	case store.EventMoveFailed:
		return "attn didn't move it: " + p.Why
	}
	return "the move was called off: " + p.Why
}

// moveHash fingerprints what a move asked (the agent) to tell a retry from
// another request reusing its key.
func moveHash(id string) string {
	sum := sha256.Sum256([]byte("attn/move/v1\x00" + id))
	return hex.EncodeToString(sum[:])
}

// replayMove returns the move already taken under key, if any. Callers hold mu.
func (s *State) replayMove(key, id, hash string) (model.Operation, bool, error) {
	ctx, cancel := storeCtx()
	defer cancel()
	op, err := s.store.OperationByKey(ctx, key)
	switch {
	case isNotFound(err):
		return model.Operation{}, false, nil
	case err != nil:
		return model.Operation{}, false, err
	case op.Kind != model.OperationMove || op.AgentID != id || op.Hash != hash:
		return model.Operation{}, false, refuse(ErrKeyReused, "%q was used for another request", key)
	}
	if m, ok := s.moveOp(op.ID); ok {
		return opView(m.op), true, nil
	}
	if open, ok := s.resumeOp(op.ID); ok {
		return opView(open), true, nil
	}
	return opView(op), true, nil
}
