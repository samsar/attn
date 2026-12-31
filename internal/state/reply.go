package state

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// Replies (see docs/architecture.md). A reply is typed at a hosted agent's idle
// prompt and recorded first, so it is never typed twice; a UserPromptSubmit
// hook confirms it, or, where the node looks before it presses Enter
// (model.HarnessFacts.Guarded), the harness's own record, which the node reads for
// it. One for a harness that keeps a queue (model.CapQueue) goes
// there instead, and the node, which waits for the harness to take it and takes
// it back when it doesn't, says how it ended (node.Snapshot's Replies).

const (
	// ReplyWait is how long a reply waits, from when attn pressed Enter, for
	// Claude to say it took it. Claude runs its UserPromptSubmit hooks within a
	// second of taking a prompt; the rest leaves room for your own hooks that run
	// first.
	ReplyWait = 15 * time.Second
	// queuedWait is how long one on a queue waits for the node to say how it
	// ended: past the longest the node takes, so that only a node that lost it
	// says nothing by then.
	queuedWait = 6 * node.QueueWait
	// awayWait is how long, from its sending, one on a queue of a host that
	// stopped answering waits for it to answer, as long as its node keeps how a
	// reply ended. queuedWait begins once it does.
	awayWait = 24 * time.Hour
	// unreadWait is how long before the end of its wait, at most, its host must
	// last have been read for one on a queue there to end untold. A host that
	// answers is read every 15 seconds or so; one lost while this Mac slept still
	// reads as answering until its dead stream is noticed, 30 seconds at most
	// after it wakes.
	unreadWait = 30 * time.Second
)

// Kinds of reply refusal besides Act's, each wrapped in a *Refusal.
var (
	// ErrCantReply means the agent can't take a reply now, or it couldn't be
	// typed; the reason says why.
	ErrCantReply = errors.New("can't reply")
	// ErrMovedOn means the agent moved on from the turn the reply answers.
	ErrMovedOn = errors.New("it moved on")
)

// Why a reply wasn't confirmed or typed, in words for the person who sent it;
// %s is its agent's harness (whyReply). The terminal-showing reason is fixed
// text clients build on (model.ReplyOpenInTerminal).
const (
	whyAttached   = model.ReplyOpenInTerminal
	whyNotReady   = "it isn't taking a paste at its prompt"
	whyNoRun      = "attn's tmux no longer runs it"
	whyMaybeTyped = "typing failed partway, so some or all of it may be in its prompt: look in its session"
	whyNotAtEase  = "attn couldn't see that %s waits at its prompt with nothing asked of you, so it typed nothing: look in its session"
	whyNoEnter    = "attn pasted it, but couldn't see that %s still waited at its prompt with nothing asked of you, so it didn't press Enter: the text may be at its prompt, so look in its session before you send it again"
	whyTextLeft   = "an earlier reply may still be at its prompt, and this one would go with it: open its session, and send or clear what is there"
	whyTimedOut   = "%s didn't say it took it within 15s: look in its session before you send it again"
	whyCommand    = "%s doesn't say when it takes a command: look in its session"
	whyAnother    = "%s took a prompt other than this reply (was something left typed at its prompt?): look in its session"
	whyOldHook    = "%s took a prompt, but the attn its hooks run is older than the daemon and didn't say which: look in its session"
	whyUnreadable = "%[1]s took a prompt, but attn's hook couldn't read which from what %[1]s gave it: look in its session"
	whyEnded      = "its process ended before %s took it"
	whyRestarted  = "the daemon stopped as it typed it: look in its session"
)

// Why a reply put on its harness's queue, or refused there, wasn't delivered; %s
// is the harness.
const (
	whyNotBegun = "its conversation hasn't begun, and %s's queue takes nothing until it has: give it its first prompt in its session"
	whyHeld     = "you interrupted its last turn, and %s takes nothing from its queue after that until you prompt it in its session"
	whyUnsent   = "attn couldn't put it on %s's queue, so it was never sent: send it again"
	whyNotTaken = "%s didn't take it within 30s, so attn took it back"
	whyPassed   = "%s took another prompt first, so attn took it back"
	whyUntold   = "it isn't on %[1]s's queue, but attn's hooks didn't say that %[1]s took it: look in its session before you send it again"
	whyStuck    = "%s hasn't taken it, and attn couldn't take it back: it may still take it, so look in its session before you send it again"
	whyUnheard  = "attn can't tell whether %s took it: look in its session before you send it again"
)

// waitsHost is why a reply on a queue waits longer: its host, %[1]s, doesn't
// answer.
const waitsHost = "%[1]s stopped answering: its attn takes the reply back if %[2]s doesn't take it in 30s, and says which once %[1]s answers"

// Begun is a reply BeginReply took: its operation and, when new, the text to
// type with line breaks as \n. A request already taken under its key returns
// its operation with nothing to type.
type Begun struct {
	Op   model.Operation
	Text string
	New  bool
}

// BeginReply takes req, a reply to agent id, under key, and records it as
// typing; it refuses invalid text (ErrInvalid), an agent that can't take a
// reply now (ErrCantReply), or a turn that moved on (ErrMovedOn).
func (s *State) BeginReply(id string, req model.ReplyRequest, key string, now time.Time) (Begun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	text := model.NormalizeReply(req.Text)
	if err := s.checkReply(id, text, req.Command); err != nil {
		return Begun{}, err
	}
	hash, err := replyHash(id, text, req)
	if err != nil {
		return Begun{}, err
	}
	if op, ok, err := s.replayReply(key, id, hash); ok || err != nil {
		return Begun{Op: op}, err
	}
	a, err := s.replying(id, req.Turn)
	if err != nil {
		return Begun{}, err
	}
	op := store.Operation{
		ID: operationID(key), Key: key, Kind: model.OperationReply, AgentID: id, RunKey: a.run, RunID: a.runID,
		Hash: hash, PromptHash: model.PromptHash(text), Command: req.Command, State: model.OperationTyping, CreatedAt: now,
	}
	b := newBatch()
	b.ops = append(b.ops, op)
	if err := s.commit(b, now); err != nil {
		s.settle(false, now)
		return Begun{}, fmt.Errorf("record the reply to %s: %w", id, err)
	}
	s.replies[op.ID] = op
	s.opChanged()
	return Begun{Op: opView(op), Text: text, New: true}, nil
}

// checkReply refuses text that can't be a reply, or a command not sent as one,
// in the words of agent id's harness. Callers hold mu.
func (s *State) checkReply(id, text string, command bool) error {
	harness := ""
	if rec, err := s.agentRecord(id); err == nil {
		harness = rec.Harness // without one, replying says why
	}
	if err := model.CheckReply(text, harness); err != nil {
		return refuse(ErrInvalid, "%s", err)
	}
	if command {
		return nil
	}
	if err := model.CheckCommand(text, harness, ": send it as a command to mean it"); err != nil {
		return refuse(ErrInvalid, "%s", err)
	}
	return nil
}

// replying returns agent id as long as it can take a reply now for turn.
// Callers hold mu.
func (s *State) replying(id, turn string) (agent, error) {
	a, ok := s.agents[id]
	if !ok {
		if _, err := s.followed(id); err != nil {
			return agent{}, err
		}
		return agent{}, refuse(ErrCantReply, "its process has ended")
	}
	if why := s.cantReply(a); why != "" {
		return agent{}, refuse(ErrCantReply, "%s", why)
	}
	if turn != turnOf(a) {
		return agent{}, refuse(ErrMovedOn, "it moved on since you began the reply: read what it says now, then send it again")
	}
	return a, nil
}

// cantReply says why a can't take a reply now, or "" when it can. Callers hold
// mu.
func (s *State) cantReply(a agent) string {
	harness := model.HarnessWordsOf(a.rec.Harness)
	hooked := harness.Facts.Guarded || s.hooked(a.rec) // its own record does instead
	switch {
	case !s.harnessCan(a.rec.Harness, model.CapReply):
		return harness.WhyNoReply(s.harnessName(harness.ID))
	case a.run == "" || a.activity == model.ActivityEnded:
		return "its process has ended"
	case s.daemons(a):
		return harness.InDaemon()
	case a.runID == "":
		where := "a terminal of yours"
		if name := s.view(a).TerminalName(); name != "" {
			where = name
		}
		return "it runs in " + where + ", which attn doesn't type into: attn replies only to the agents it started (attn new)"
	case a.machine != "":
		// Shown as it was while its host sleeps, but out of reach: the host's
		// own words say why.
		return cmp.Or(s.reachOf(a.rec.Host, a.rec.Harness).host.Why, a.rec.Host+" isn't answering")
	case s.remote(a) && s.cantQueueThere(a) != "":
		return s.cantQueueThere(a)
	case harness.Facts.Guarded && s.remote(a) && s.typesBlindly(a):
		return fmt.Sprintf("attn there is older: it would press Enter without looking whether %s asks you something: attn host add %s again upgrades it", harness.Word, a.rec.Host)
	case !hooked && s.remote(a):
		return "attn's hooks aren't in " + harness.HooksIn + " on " + a.rec.Host + ", and they are how " + harness.Word + " says it took a reply: attn host add " + a.rec.Host + " --hooks puts them there"
	case !hooked:
		return s.unhooked(a.rec.Harness, "a reply")
	case s.inFlight(a.rec.ID):
		return "a reply to it is on its way already: wait for " + harness.Word + " to take it"
	case s.queues(harness.ID) && a.activity == model.ActivityNeedsYou && a.pending.AfterTurn:
		// A message on the queue lands in no dialog, and is a turn of its own.
		return ""
	case harness.Facts.Guarded && a.unsure:
		return "attn couldn't see all that it's doing now: look in its session"
	case harness.Facts.Guarded && a.shellLeft:
		return "a command its last turn left still runs, and " + harness.Word + " goes on by itself as that ends: reply once it has, or in its session"
	}
	return atPrompt(a)
}

// typesBlindly reports whether a's host answers and its node doesn't say that it
// replies to agents of a's harness, as an older one that knows no looks. Callers hold
// mu.
func (s *State) typesBlindly(a agent) bool {
	h := s.reachOf(a.rec.Host, a.rec.Harness).host
	return h.Answering && !slices.Contains(h.Replying, a.rec.Harness)
}

// cantQueueThere says why a's host can't put a reply to it on its harness's queue
// now, or take note that the harness took it; "" when it can, when attn's hooks
// aren't in the harness there at all, and for a harness that keeps no queue.
// Callers hold mu.
func (s *State) cantQueueThere(a agent) string {
	id, h := a.rec.Harness, s.reachOf(a.rec.Host, a.rec.Harness).host
	word, stand := model.HarnessWord(id), h.Unhooked[id]
	const how = " (they are how %s says it took a reply)"
	switch {
	case !s.queues(id):
		return ""
	case !h.Answering:
		return fmt.Sprintf("%s isn't answering, so attn can't reach its %s: reply once it does (%s)", a.rec.Host, word, offline(h))
	case !slices.Contains(h.Queues, id):
		return fmt.Sprintf("the attn on %[1]s is older than this machine's, and doesn't know %[2]s's queue: attn host add %[1]s again upgrades it", a.rec.Host, word)
	case stand.Waiting != "":
		return fmt.Sprintf("on %s, %s"+how, a.rec.Host, model.HooksWaitingWords(id, stand.Waiting), word)
	case stand.Unsure != "":
		return fmt.Sprintf("on %s, attn's hooks are in it, but %s"+how, a.rec.Host, stand.Unsure, word)
	}
	return ""
}

// unhooked says why attn's hooks don't tell it that harness, on this Mac, took
// what, and what to do. Callers hold mu.
func (s *State) unhooked(harness, what string) string {
	h, how := s.healthOf(harness).Hooks, "they are how "+model.HarnessWord(harness)+" says it took "+what
	switch {
	case h.Waiting != "":
		return model.HooksWaitingWords(harness, h.Waiting) + " (" + how + ")"
	case h.Unsure != "":
		return "attn's hooks are in it, but " + h.Unsure + " (" + how + ")"
	}
	return "attn's hooks aren't installed, and " + how + ": run attn install hooks"
}

// queues reports whether attn puts replies to agents of harness on a queue that
// the harness keeps, rather than type them. Callers hold mu.
func (s *State) queues(harness string) bool { return s.harnessCan(harness, model.CapQueue) }

// atPrompt says why a isn't waiting at its prompt with no dialog open, or ""
// when it is: its turn is done, or ended in an error, and it asks nothing.
func atPrompt(a agent) string {
	switch {
	case a.activity == model.ActivityRunning:
		return "it's working: reply once its turn has ended"
	case a.activity == model.ActivityUnknown:
		return "attn can't tell what it's doing now (" + a.detail + ")"
	case a.because == model.BecauseApproval:
		return "it waits for your approval in its session, which attn doesn't answer: answer it there"
	case a.because == model.BecauseQuestion:
		return "it asks you a question in its session, which attn doesn't answer: answer it there"
	case a.because == model.BecauseDialog || a.pending != (model.Pending{}):
		return "a dialog is open in its session, which attn doesn't answer: answer it there"
	case a.activity == model.ActivityNeedsYou && (a.because == model.BecauseTurnDone || a.because == model.BecauseError):
		return ""
	}
	return "it isn't waiting at its prompt"
}

// inFlight reports whether a reply to agent id is being typed or waits for
// Claude to take it. Callers hold mu.
func (s *State) inFlight(id string) bool {
	for _, op := range s.replies {
		if op.AgentID == id {
			return true
		}
	}
	return false
}

// moveReplies transfers the replies in flight to agent from, merged into into,
// to into, as the merge did in attn.db. Callers hold mu.
func (s *State) moveReplies(from, into string) {
	for id, op := range s.replies {
		if op.AgentID == from {
			op.AgentID = into
			s.replies[id] = op
		}
	}
}

// ReplyTyped records how sending operation id went, err being Send's result:
// sent, failed (nothing submitted), or unconfirmed (maybe typed). One that may be on
// its harness's queue counts as sent, since the node says how it ends. A hook
// confirmation that arrived meanwhile stands.
func (s *State) ReplyTyped(id string, err error, now time.Time) (model.Operation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.replyTyped(id, err, stamp(now))
}

// replyTyped is ReplyTyped. Callers hold mu.
func (s *State) replyTyped(id string, err error, now time.Time) (model.Operation, error) {
	op, ok := s.replies[id]
	if !ok {
		return s.storedOperation(id)
	}
	if op.State != model.OperationTyping {
		return opView(op), nil
	}
	b := newBatch()
	harness := s.harnessOf(op.AgentID)
	switch {
	case s.queues(harness) && (err == nil || errors.Is(err, node.ErrMaybeTyped)):
		op.State, op.Deadline = model.OperationSent, now.Add(queuedWait)
		s.log.Info("queued a reply", "operation", op.ID, "agent", op.AgentID, "run", op.RunID, "err", err)
		signal(s.timers)
	case err == nil:
		op.State, op.Deadline = model.OperationSent, now.Add(ReplyWait)
		s.log.Info("typed a reply", "operation", op.ID, "agent", op.AgentID, "run", op.RunID)
		signal(s.timers)
	case errors.Is(err, node.ErrMaybeTyped):
		endReply(&op, model.OperationUnconfirmed, whyMaybeTyped, now)
		s.log.Warn("typing a reply failed partway", "operation", op.ID, "agent", op.AgentID, "run", op.RunID, "err", err)
	default:
		endReply(&op, model.OperationFailed, s.whyFailed(op.AgentID, err), now)
		s.log.Info("a reply wasn't sent", "operation", op.ID, "agent", op.AgentID, "run", op.RunID, "err", err)
	}
	if err := s.writeReply(b, op, store.SourceYou, now); err != nil {
		s.log.Error("record how typing a reply went", "operation", op.ID, "err", err)
	}
	s.settle(true, now)
	return opView(op), nil
}

// whyFailed says why sending a reply to agent id was refused, with nothing submitted.
// Callers hold mu.
func (s *State) whyFailed(id string, err error) string {
	rec := s.recordOf(id)
	word, there := model.HarnessWord(rec.Harness), ""
	if rec.Host != s.opts.NodeID {
		there = " on " + rec.Host
	}
	switch {
	case errors.Is(err, node.ErrNoEnter): // whatever else it wraps
		return fmt.Sprintf(whyNoEnter, word)
	case errors.Is(err, node.ErrLeft):
		return whyTextLeft
	case errors.Is(err, node.ErrSignedOut):
		return fmt.Sprintf("%s%s isn't signed in: %s signs it in, then send it again", word, there, model.SignInCommand(rec.Host, rec.Harness))
	case errors.Is(err, node.ErrNotAnswering) && s.queues(rec.Harness):
		return "nothing was sent: " + firstLine(err.Error())
	case errors.Is(err, node.ErrNotBegun):
		return fmt.Sprintf(whyNotBegun, word)
	case errors.Is(err, node.ErrHeld):
		return fmt.Sprintf(whyHeld, word)
	case errors.Is(err, node.ErrAttached):
		return whyAttached
	case errors.Is(err, node.ErrTyped):
		return firstLine(err.Error())
	case errors.Is(err, node.ErrNotReady) && model.HarnessFactsOf(rec.Harness).Guarded:
		return fmt.Sprintf(whyNotAtEase, word)
	case errors.Is(err, node.ErrNotReady):
		return whyNotReady
	case errors.Is(err, node.ErrNoRun):
		return whyNoRun
	case s.queues(rec.Harness):
		return "attn couldn't put it on " + word + "'s queue" + there + ": " + firstLine(err.Error())
	}
	return "attn's tmux failed: " + firstLine(err.Error())
}

// whyReply is why, one of the reasons above that name a harness, of reply op's
// agent's. Callers hold mu.
func (s *State) whyReply(why string, op store.Operation) string {
	return fmt.Sprintf(why, s.wordOf(op.AgentID))
}

// endReply ends op in state with reason why.
func endReply(op *store.Operation, state model.OperationState, why string, now time.Time) {
	op.State, op.Detail, op.EndedAt = state, why, now
}

// writeReply stores op with its event and drops it from the replies in flight
// once ended. A failed write leaves the old state in attn.db, which a restart
// settles without retyping. Callers hold mu.
func (s *State) writeReply(b *batch, op store.Operation, source store.Source, now time.Time) error {
	s.replies[op.ID] = op
	if op.State.Final() {
		delete(s.replies, op.ID)
		s.tookSave(op)
	}
	s.opChanged()
	b.ops = append(b.ops, op)
	rec, err := s.agentRecord(op.AgentID)
	if err != nil {
		return err
	}
	p := replyPayload{Operation: op.ID, Command: op.Command, Detail: op.Detail, Save: strings.HasPrefix(op.Key, saveKeyPrefix)}
	switch {
	case strings.HasPrefix(op.Key, wakeKeyPrefix):
		p.Of = replyWake
		if op.State.Final() {
			if err := s.wakeEnded(b, op, now); err != nil {
				return err
			}
		}
	case strings.HasPrefix(op.Key, messageKeyPrefix):
		p.Of = replyMessage
		if op.State.Final() && op.State != model.OperationDelivered {
			b.unsent = map[string]string{op.ID: op.Detail}
		}
	}
	if p.Of != "" && source == store.SourceYou {
		source = replySource[p.Of]
	}
	if err := b.event(rec, now, source, replyEvents[op.State], p); err != nil {
		return err
	}
	if err := s.commit(b, now); err != nil {
		return err
	}
	if a, ok := s.agents[rec.ID]; ok {
		a.rec = b.agents[rec.ID]
		s.agents[rec.ID] = a
	}
	return nil
}

// Who a reply is from, where it isn't you: attn's line for the desk, or the
// chief's message to an agent of its.
const (
	replyWake    = "wake"
	replyMessage = "message"
)

var replySource = map[string]store.Source{replyWake: store.SourceAttn, replyMessage: store.SourceChief}

// replyEvents maps each reply state to the event written on reaching it.
var replyEvents = map[model.OperationState]string{
	model.OperationSent:        store.EventReplySent,
	model.OperationDelivered:   store.EventReplyDelivered,
	model.OperationUnconfirmed: store.EventReplyUnconfirmed,
	model.OperationFailed:      store.EventReplyFailed,
}

// harnessOf returns agent id's harness as the state or attn.db has it; "" for
// an agent neither knows, which no harness the node runs has. Callers hold mu.
func (s *State) harnessOf(id string) string { return s.recordOf(id).Harness }

// recordOf is agentRecord, zero for an agent neither the state nor attn.db knows.
// Callers hold mu.
func (s *State) recordOf(id string) store.Agent {
	rec, err := s.agentRecord(id)
	if err != nil {
		s.log.Error("read an agent's row", "agent", id, "err", err)
	}
	return rec
}

// wordOf names agent id's harness in a sentence. Callers hold mu.
func (s *State) wordOf(id string) string { return model.HarnessWord(s.harnessOf(id)) }

// agentRecord returns agent id's row as the state follows it or the store keeps
// it. Callers hold mu.
func (s *State) agentRecord(id string) (store.Agent, error) {
	if a, ok := s.agents[id]; ok {
		return a.rec, nil
	}
	ctx, cancel := storeCtx()
	defer cancel()
	return s.store.Agent(ctx, id)
}

// confirm settles the replies in flight against snap's hook prompts and ended
// runs, or, for those on a harness's queue, what the node says of each, and
// reports whether any changed. Callers hold mu.
func (s *State) confirm(snap node.Snapshot, now time.Time) bool {
	live := make(map[string]bool, len(s.agents))
	for _, a := range s.agents {
		live[a.run] = true
	}
	changed := false
	for _, id := range sortedKeys(s.replies) {
		op := s.replies[id]
		source := store.SourceHook
		if model.HarnessFactsOf(s.harnessOf(op.AgentID)).Guarded {
			source = store.SourcePoll
		}
		if s.queues(s.harnessOf(op.AgentID)) {
			switch end, ok := howEnded(snap.Replies[op.RunKey], op); {
			case !ok:
				s.awaitsHost(op, now)
			case end.How == node.ReplyUnsent && op.State == model.OperationTyping:
				// Its Send is about to say so too, with why.
			default:
				s.queuedEnded(op, end, now)
				changed = true
			}
			continue
		}
		switch p, ok := firstPromptSince(snap.Prompts[op.RunKey], op.CreatedAt); {
		case ok && p.Hash == op.PromptHash:
			op.State, op.EndedAt = model.OperationDelivered, now
		case ok && p.Hash == "":
			endReply(&op, model.OperationUnconfirmed, s.whyReply(whyOldHook, op), now)
		case ok && p.Hash == model.PromptUnreadable:
			endReply(&op, model.OperationUnconfirmed, s.whyReply(whyUnreadable, op), now)
		case ok:
			endReply(&op, model.OperationUnconfirmed, s.whyReply(whyAnother, op), now)
		case op.State == model.OperationSent && !live[op.RunKey] && s.healthOf(s.harnessOf(op.AgentID)).LastSuccess.After(op.CreatedAt):
			source = store.SourcePoll
			endReply(&op, model.OperationUnconfirmed, s.whyReply(whyEnded, op), now)
		default:
			continue
		}
		s.logOutcome(op)
		if err := s.writeReply(newBatch(), op, source, now); err != nil {
			s.log.Error("record how a reply ended", "operation", op.ID, "err", err)
		}
		changed = true
	}
	return changed
}

// howEnded returns how op, on a queue, ended, once ends, its run's, has it: by its
// id, since nothing a host's node dates can be held against this Mac's clock.
func howEnded(ends []node.ReplyEnd, op store.Operation) (node.ReplyEnd, bool) {
	for _, e := range ends {
		if e.ID == op.ID {
			return e, true
		}
	}
	return node.ReplyEnd{}, false
}

// awaitsHost reports whether op, sent and on a harness's queue, waits on its host,
// whose node goes on without this Mac: it takes op back unless its harness takes
// it first, and says which once it is read again. So op waits on while the host
// doesn't answer, saying so, and past its deadline while nothing was read of the
// host since; for awayWait at most. One typed waits for no host: nothing takes it
// back. Callers hold mu.
func (s *State) awaitsHost(op store.Operation, now time.Time) bool {
	if op.State != model.OperationSent || !s.queues(s.harnessOf(op.AgentID)) {
		return false
	}
	rec, why, until := s.recordOf(op.AgentID), "", time.Time{}
	at := s.reachOf(rec.Host, rec.Harness)
	read := at.host.ReadAt
	switch {
	case now.Sub(op.CreatedAt) >= awayWait:
	case !at.answers:
		until, why = now.Add(queuedWait), fmt.Sprintf(waitsHost, rec.Host, model.HarnessWord(rec.Harness))
	case !op.Deadline.After(now) && !read.IsZero() && read.Before(op.Deadline.Add(-unreadWait)):
		until = now.Add(unreadWait)
	}
	waits := !until.IsZero()
	if waits {
		op.Deadline = until
	}
	if waits || op.Detail != why {
		op.Detail = why
		s.replies[op.ID] = op
	}
	return waits
}

// queuedEnded records that op, on its harness's queue, ended as end says: one
// taken on this Mac, when it was, which a restart goes by (saveEnded). Callers
// hold mu.
func (s *State) queuedEnded(op store.Operation, end node.ReplyEnd, now time.Time) {
	source := store.SourcePoll
	switch end.How {
	case node.ReplyTaken:
		source = store.SourceHook
		op.State, op.Detail, op.EndedAt = model.OperationDelivered, "", now
		if s.recordOf(op.AgentID).Host == s.opts.NodeID && !end.TakenAt.IsZero() {
			op.EndedAt = stamp(end.TakenAt)
		}
	case node.ReplyUnsent:
		endReply(&op, model.OperationFailed, s.whyReply(whyUnsent, op), now)
	case node.ReplyNotTaken:
		endReply(&op, model.OperationFailed, s.whyReply(whyNotTaken, op), now)
	case node.ReplyPassed:
		endReply(&op, model.OperationFailed, s.whyReply(whyPassed, op), now)
	case node.ReplyUntold:
		endReply(&op, model.OperationUnconfirmed, s.whyReply(whyUntold, op), now)
	case node.ReplyStuck:
		endReply(&op, model.OperationUnconfirmed, s.whyReply(whyStuck, op), now)
	default:
		endReply(&op, model.OperationUnconfirmed, s.whyReply(whyUnheard, op), now)
	}
	s.logOutcome(op)
	if err := s.writeReply(newBatch(), op, source, now); err != nil {
		s.log.Error("record how a reply ended", "operation", op.ID, "err", err)
	}
}

// firstPromptSince returns the first of prompts submitted at or after since.
func firstPromptSince(prompts []node.Prompt, since time.Time) (node.Prompt, bool) {
	for _, p := range prompts {
		if !p.At.Before(since) {
			return p, true
		}
	}
	return node.Prompt{}, false
}

// logOutcome logs how op ended, by its id and words alone.
func (s *State) logOutcome(op store.Operation) {
	if op.State == model.OperationDelivered {
		s.log.Info(s.wordOf(op.AgentID)+" took a reply", "operation", op.ID, "agent", op.AgentID, "run", op.RunID)
		return
	}
	s.log.Warn("a reply wasn't delivered", "operation", op.ID, "agent", op.AgentID, "run", op.RunID, "why", op.Detail)
}

// expireReplies ends as unconfirmed the replies whose wait is over. It waits
// for the node's first observation, whose spooled hooks may confirm a reply
// typed before a restart. Callers hold mu.
func (s *State) expireReplies(now time.Time) bool {
	observed := false
	for h := range s.harnessHealths() {
		observed = observed || !h.LastSuccess.IsZero()
	}
	if !observed {
		return false
	}
	changed := false
	for _, id := range sortedKeys(s.replies) {
		op := s.replies[id]
		if op.State != model.OperationSent || op.Deadline.After(now) || s.awaitsHost(op, now) {
			continue
		}
		why := whyTimedOut
		switch {
		case s.queues(s.harnessOf(op.AgentID)):
			why = whyUnheard
		case op.Command:
			why = whyCommand
		}
		endReply(&op, model.OperationUnconfirmed, s.whyReply(why, op), now)
		s.logOutcome(op)
		if err := s.writeReply(newBatch(), op, store.SourceTimer, now); err != nil {
			s.log.Error("record how a reply ended", "operation", op.ID, "err", err)
		}
		changed = true
	}
	return changed
}

// nextReplyDeadline returns when the first reply in flight stops waiting, or
// zero. Callers hold mu.
func (s *State) nextReplyDeadline() time.Time {
	var next time.Time
	for _, op := range s.replies {
		if d := op.Deadline; op.State == model.OperationSent && (next.IsZero() || d.Before(next)) {
			next = d
		}
	}
	return next
}

// recoverReplies takes up a previous daemon's replies: a sent one waits on,
// since spooled hooks may confirm it; one being typed becomes unconfirmed and
// is never retyped. One for a queue waits for what the node knows of it, sent or
// not, and is never queued again. Callers hold mu, or own s alone.
func (s *State) recoverReplies(open []store.Operation, now time.Time) error {
	for _, op := range open {
		switch {
		case op.Kind != model.OperationReply:
			continue
		case s.queues(s.harnessOf(op.AgentID)):
			op.State, op.Deadline = model.OperationSent, now.Add(queuedWait)
			s.replies[op.ID] = op
			continue
		case op.State == model.OperationSent:
			s.replies[op.ID] = op
			continue
		case strings.HasPrefix(op.Key, wakeKeyPrefix):
			// The desk's hooks say whether it took it: told twice, or not at all,
			// is worse than told a little late.
			op.State, op.Deadline = model.OperationSent, now.Add(ReplyWait)
			s.replies[op.ID] = op
			continue
		}
		endReply(&op, model.OperationUnconfirmed, whyRestarted, now)
		s.logOutcome(op)
		if err := s.writeReply(newBatch(), op, store.SourceTimer, now); err != nil {
			return fmt.Errorf("record a reply the daemon stopped as it typed: %w", err)
		}
	}
	return nil
}

// Operation returns operation id as it is now.
func (s *State) Operation(id string) (model.Operation, error) {
	s.mu.RLock()
	if op, ok := s.replies[id]; ok {
		s.mu.RUnlock()
		return opView(op), nil
	}
	if op, ok := s.resumeOp(id); ok {
		s.mu.RUnlock()
		return opView(op), nil
	}
	if r, ok := s.restartOp(id); ok {
		s.mu.RUnlock()
		return opView(r.op), nil
	}
	if m, ok := s.moveOp(id); ok {
		s.mu.RUnlock()
		return opView(m.op), nil
	}
	s.mu.RUnlock()
	return s.storedOperation(id)
}

// storedOperation returns operation id as attn.db keeps it.
func (s *State) storedOperation(id string) (model.Operation, error) {
	ctx, cancel := storeCtx()
	defer cancel()
	op, err := s.store.Operation(ctx, id)
	if isNotFound(err) {
		return model.Operation{}, refuse(ErrNotFound, "no operation %s", id)
	}
	if err != nil {
		return model.Operation{}, err
	}
	return opView(op), nil
}

// WaitOperation returns operation id once it has ended, or as it is when ctx
// ends first.
func (s *State) WaitOperation(ctx context.Context, id string) (model.Operation, error) {
	for {
		s.mu.RLock()
		changed := s.opsChanged
		s.mu.RUnlock()
		op, err := s.Operation(id)
		if err != nil || op.State.Final() {
			return op, err
		}
		select {
		case <-ctx.Done():
			// Read again: what it waits for may be another by now (awaitsHost).
			return s.Operation(id)
		case <-changed:
		}
	}
}

// opChanged wakes whoever waits for an operation to change. Callers hold mu.
func (s *State) opChanged() {
	close(s.opsChanged)
	s.opsChanged = make(chan struct{})
}

// replayReply returns the answer to a reply already taken under key, if any.
// Callers hold mu.
func (s *State) replayReply(key, id, hash string) (model.Operation, bool, error) {
	ctx, cancel := storeCtx()
	defer cancel()
	op, err := s.store.OperationByKey(ctx, key)
	switch {
	case isNotFound(err):
		return model.Operation{}, false, nil
	case err != nil:
		return model.Operation{}, false, err
	case op.AgentID != id || op.Hash != hash:
		return model.Operation{}, false, refuse(ErrKeyReused, "%q was used for another request", key)
	}
	if open, ok := s.replies[op.ID]; ok {
		op = open
	}
	return opView(op), true, nil
}

// opView returns op as clients see it, a move's with where its agent ran and
// where it goes.
func opView(op store.Operation) model.Operation {
	v := model.Operation{
		ID: op.ID, Kind: op.Kind, Agent: op.AgentID, Run: op.RunID, State: op.State, Detail: op.Detail,
		Command: op.Command, Fresh: op.Fresh, Save: op.Save, Version: op.Version, CreatedAt: op.CreatedAt,
		Deadline: op.Deadline, EndedAt: op.EndedAt,
	}
	if op.Kind == model.OperationMove {
		v.From = &model.RunPlace{Host: op.FromHost, Runtime: op.FromRuntime, Run: op.RunKey}
		v.To = &model.RunPlace{Host: op.ToHost, Runtime: op.ToRuntime, Run: op.RunID}
	}
	return v
}

// operationID returns the id of the operation asked under key, so a retry under
// the same key names the same operation.
func operationID(key string) string {
	sum := sha256.Sum256([]byte("attn/operation/v1\x00" + key))
	return "o-" + hex.EncodeToString(sum[:6])
}

// replyHash fingerprints what a reply asked (the agent, text, turn and whether
// it is a command) to tell a retry from another request reusing its key.
func replyHash(id, text string, req model.ReplyRequest) (string, error) {
	b, err := json.Marshal([]any{id, text, req.Turn, req.Command})
	if err != nil {
		return "", fmt.Errorf("encode the reply: %w", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// turnOf names what a's live run is doing now (run, conversation, activity,
// since), for a reply to be bound to; empty when attn doesn't host it or its
// run has ended.
func turnOf(a agent) string {
	if a.run == "" || a.runID == "" {
		return ""
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "attn/turn/v1\x00%s\x00%s\x00%s\x00%s\x00%t\x00%d",
		a.run, a.rec.SessionID, a.activity, a.because, a.background, a.since.UnixMilli()))
	return "t-" + hex.EncodeToString(sum[:6])
}

// replyPayload is a reply event's payload: its operation, whether it is a
// command, a restart's save prompt or not yours, and why it ended so; never its
// text.
type replyPayload struct {
	Operation string `json:"operation"`
	Command   bool   `json:"command,omitempty"`
	Save      bool   `json:"save,omitempty"`
	Of        string `json:"of,omitempty"` // replyWake or replyMessage
	Detail    string `json:"detail,omitempty"`
}
