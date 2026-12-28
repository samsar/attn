package state

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/textutil"
)

// Kinds of refusal Act returns, each wrapped in a *Refusal.
var (
	// ErrNotFound means no such agent or no such action.
	ErrNotFound = errors.New("not found")
	// ErrInvalid means the action's params don't fit it.
	ErrInvalid = errors.New("invalid")
	// ErrKeyReused means the idempotency key was used for another request.
	ErrKeyReused = errors.New("idempotency key reused")
	// ErrEnded means the action needs the agent's process, which has ended.
	ErrEnded = errors.New("its process has ended")
)

// Refusal is an action Act refused: Kind, one of the errors above, says why,
// and Reason explains it in words fit for the person who asked.
type Refusal struct {
	Kind   error
	Reason string
	// Harness is the harness of the agent whose process Kind is about, for
	// ErrWorking and ErrEnding.
	Harness string
}

func (r *Refusal) Error() string { return r.Reason }
func (r *Refusal) Unwrap() error { return r.Kind }

func refuse(kind error, format string, args ...any) error {
	return &Refusal{Kind: kind, Reason: fmt.Sprintf(format, args...)}
}

const (
	maxNoteRunes = 200
	// maxUntil is how far ahead an intent may end by itself.
	maxUntil = 366 * 24 * time.Hour
)

// Act takes action on agent id under the idempotency key as you; a repeated key
// gets its earlier answer. Each change commits with its event before any client
// sees it. Archiving ends any resume in progress and, for a hosted agent, its
// Claude as req.Process says (claudeFor).
func (s *State) Act(id, action string, req model.ActionRequest, key string, now time.Time) (model.ActionResult, error) {
	return s.ActAs(store.SourceYou, id, action, req, key, now)
}

// ActAs is Act on source's behalf: you, or attn on its own (store.SourceAttn),
// whose acts are no look of yours, no news and no action of yours in the
// stats.
func (s *State) ActAs(source store.Source, id, action string, req model.ActionRequest, key string, now time.Time) (model.ActionResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.act(source, id, action, req, key, stamp(now), nil)
}

// act is ActAs under mu. With accepting, it is that proposal's effect: its
// intent event names the proposal, and the proposal is accepted in the same
// write.
func (s *State) act(source store.Source, id, action string, req model.ActionRequest, key string, now time.Time, accepting *store.Proposal) (model.ActionResult, error) {
	in, replayed, err := s.admit(id, action, req, key)
	if replayed || err != nil {
		return in.answer, err
	}
	a, fate := in.a, in.fate
	b := newBatch()
	var proposal string
	if accepting != nil {
		proposal = accepting.ID
	}
	said := intentPayload{Claude: fate.claude, Proposal: proposal}
	if fate.claude != "" {
		said.Turn = in.turn
		if a.rec.Harness != model.HarnessClaude {
			said.Harness = a.rec.Harness
		}
	}
	switch {
	case fate.ends:
		said.Process = s.ownProcess(a, fate.ending)
	case fate.claude != "":
		// Left running. Ending it later by the same action changes no intent, and
		// so writes no event to name it.
		said.Process = s.ownProcess(a, a.runID)
	}
	rec, err := s.apply(b, a.rec, action, in.req, said, source, now)
	if err != nil {
		return model.ActionResult{}, err
	}
	a.rec = rec
	// The change is the event apply wrote, not whatever else archiving writes.
	changed := len(b.events)
	resumeEnded, restartEnded, moveEnded := func(bool) {}, func(bool) {}, func(bool) {}
	if archives(action) {
		if resumeEnded, err = s.archiveResume(b, a.rec, source, now); err != nil {
			return model.ActionResult{}, err
		}
		if restartEnded, err = s.archiveRestart(b, a.rec, source, now); err != nil {
			resumeEnded(false)
			return model.ActionResult{}, err
		}
		if moveEnded, err = s.archiveMove(b, a.rec, source, now); err != nil {
			resumeEnded(false)
			restartEnded(false)
			return model.ActionResult{}, err
		}
		if a.rec, err = s.clearHealth(b, a.rec, now); err != nil {
			resumeEnded(false)
			restartEnded(false)
			moveEnded(false)
			return model.ActionResult{}, err
		}
	}
	if fate.ends {
		s.endHosted(b, a.rec, fate.ending, now)
	}
	if accepting != nil {
		if err := accept(b, *accepting, a.rec, now); err != nil {
			resumeEnded(false)
			restartEnded(false)
			moveEnded(false)
			return model.ActionResult{}, err
		}
	}
	b.request = &store.Request{Key: key, AgentID: id, Action: action, Hash: in.hash, At: now}
	var res model.ActionResult
	b.respond = func(b *batch) ([]byte, error) {
		if written, ok := b.agents[id]; ok {
			a.rec = written
		}
		res = model.ActionResult{Agent: s.view(a)}
		if changed > 0 {
			res.Change = b.events[changed-1].Seq
		}
		if fate.ending != "" {
			// The view is built as the write commits, before the state records
			// that attn is ending its Claude, so nothing it is doing is worth
			// asking about.
			res.Ending, res.Agent.Busy = fate.ending, ""
		}
		return json.Marshal(res)
	}
	if err := s.commit(b, now); err != nil {
		resumeEnded(false)
		restartEnded(false)
		moveEnded(false)
		s.settle(false, now)
		return model.ActionResult{}, fmt.Errorf("save %s of %s: %w", action, id, err)
	}
	resumeEnded(true)
	restartEnded(true)
	moveEnded(true)
	if fate.ends {
		s.ended(id, fate.ending)
	}
	s.take(a)
	s.settle(len(b.events) > 0, now)
	if !a.rec.Intent.Until.IsZero() {
		signal(s.timers)
	}
	return res, nil
}

// admission is a request act takes, vetted before anything is written: its
// hash, the agent, the request less the daemon's own fields, what done or
// drop does to the agent's process, and why its turn goes on (TurnGoesOn);
// or, for a request already taken under its key, the answer given then.
type admission struct {
	answer model.ActionResult
	hash   string
	a      agent
	req    model.ActionRequest
	fate   claudeFate
	turn   string
}

// admit vets action on agent id under key as act takes it: the answer
// already given under key (true), a refusal, or the request to apply, whose
// params apply checks as it writes. Callers hold mu.
func (s *State) admit(id, action string, req model.ActionRequest, key string) (admission, bool, error) {
	hash, err := requestHash(req)
	if err != nil {
		return admission{}, false, err
	}
	if res, ok, err := s.replay(key, id, action, hash); ok || err != nil {
		return admission{answer: res}, ok, err
	}
	in := admission{hash: hash, req: req, turn: req.TurnGoesOn}
	process := req.Process
	in.req.Process, in.req.TurnGoesOn = "", ""
	if err := checkProcess(action, process); err != nil {
		return admission{}, false, err
	}
	if in.a, err = s.followed(id); err != nil {
		return admission{}, false, err
	}
	switch run, stopping := s.stops(in.a); {
	case NeedsProcess(action) && in.a.activity == model.ActivityEnded:
		return admission{}, false, refuse(ErrEnded, "%s", endedRefusal(s.view(in.a)))
	case action == model.ActionResume && stopping:
		return admission{}, false, refuse(ErrCantResume, "%s", s.stopWords(run))
	}
	if archives(action) {
		if in.fate, err = s.claudeFor(in.a, process); err != nil {
			return admission{}, false, err
		}
	}
	return in, false, nil
}

// endedRefusal says why v, whose process has ended, can't be resumed here and
// how to resume its session yourself; without a session it names only the
// folder, since a fresh start there would be another agent.
func endedRefusal(v model.Agent) string {
	here, on, there := "here", "", ""
	if v.Remote() {
		here, on, there = "on "+v.Host, " on "+v.Host, " there"
	}
	if v.SessionID == "" {
		return "its process has ended, and it has no session attn can resume; to go to its folder, run this in a terminal" + on + ": " + strings.Join(v.PickUp(), " && ")
	}
	return "its process has ended, and attn can't start " + model.HarnessWordsOf(v.Harness).Word + " " + here + v.PickUpWords(there)
}

// replay returns the answer to a request already taken under key, if any.
func (s *State) replay(key, id, action, hash string) (model.ActionResult, bool, error) {
	ctx, cancel := storeCtx()
	defer cancel()
	r, err := s.store.Request(ctx, key)
	switch {
	case isNotFound(err):
		return model.ActionResult{}, false, nil
	case err != nil:
		return model.ActionResult{}, false, err
	case r.AgentID != id || r.Action != action || r.Hash != hash:
		return model.ActionResult{}, false, refuse(ErrKeyReused, "%q was used for %s of %s", key, r.Action, r.AgentID)
	}
	var res model.ActionResult
	if err := json.Unmarshal(r.Response, &res); err != nil {
		return model.ActionResult{}, false, fmt.Errorf("read the answer kept for %q: %w", key, err)
	}
	return res, true, nil
}

// followed returns agent id: one the state follows, or one the store keeps
// whose run has ended, which an action can still change. Callers hold mu.
func (s *State) followed(id string) (agent, error) {
	if a, ok := s.agents[id]; ok {
		return a, nil
	}
	ctx, cancel := storeCtx()
	defer cancel()
	rec, err := s.store.Agent(ctx, id)
	if isNotFound(err) {
		return agent{}, refuse(ErrNotFound, "no agent %s", id)
	}
	if err != nil {
		return agent{}, err
	}
	ended, err := s.store.RunEnded(ctx, id)
	if err != nil {
		return agent{}, err
	}
	return endedAgent(rec, ended), nil
}

// readAgent returns agent id from memory under RLock, or from the store
// without holding mu. Callers must NOT hold mu.
func (s *State) readAgent(id string) (agent, error) {
	s.mu.RLock()
	if a, ok := s.agents[id]; ok {
		s.mu.RUnlock()
		return a, nil
	}
	s.mu.RUnlock()
	ctx, cancel := storeCtx()
	defer cancel()
	rec, err := s.store.Agent(ctx, id)
	if isNotFound(err) {
		return agent{}, refuse(ErrNotFound, "no agent %s", id)
	}
	if err != nil {
		return agent{}, err
	}
	ended, err := s.store.RunEnded(ctx, id)
	if err != nil {
		return agent{}, err
	}
	return endedAgent(rec, ended), nil
}

// SessionID returns agent id's current conversation session id, or "" when
// attn doesn't know the agent or it has none. Unlike Agent, it reads no
// conversation history and never holds mu across store I/O.
func (s *State) SessionID(id string) string {
	s.mu.RLock()
	if a, ok := s.agents[id]; ok {
		sid := a.rec.SessionID
		s.mu.RUnlock()
		return sid
	}
	s.mu.RUnlock()
	ctx, cancel := storeCtx()
	defer cancel()
	rec, err := s.store.Agent(ctx, id)
	if err != nil {
		return ""
	}
	return rec.SessionID
}

// endedAgent builds an agent the state doesn't follow, whose last run ended
// at runEnded. An archived one has been in its state since you archived it;
// an active one since its process ended, or since you last set it if later.
func endedAgent(rec store.Agent, runEnded time.Time) agent {
	since := rec.Intent.At
	if rec.Intent.Kind == model.IntentActive && runEnded.After(since) {
		since = runEnded
	}
	return agent{rec: rec, activity: model.ActivityEnded, detail: detailEnded, since: stamp(since)}
}

// take keeps a as the change left it. An agent whose run has ended stays
// followed only while you hold it, it is due, it ended without you ending
// it, or attn is resuming it. Callers hold mu.
func (s *State) take(a agent) {
	if !s.follows(a) {
		delete(s.agents, a.rec.ID)
		return
	}
	s.agents[a.rec.ID] = a
}

func archives(action string) bool { return action == model.ActionDone || action == model.ActionDrop }

// checkProcess refuses a process choice on an action that doesn't archive,
// and one done and drop don't know.
func checkProcess(action string, p model.ProcessChoice) error {
	switch {
	case p == "":
		return nil
	case !archives(action):
		return refuse(ErrInvalid, "%s takes no process: it goes with done and drop", action)
	case p != model.ProcessEnd && p != model.ProcessKeep:
		return refuse(ErrInvalid, "process must be end or keep, not %q", p)
	}
	return nil
}

// apply works out what action, source's, does to rec and writes it to b;
// said is what an intent's event says beside the change: what became of its
// Claude when an agent attn hosts is archived, and the proposal it carries
// out. Callers hold mu.
func (s *State) apply(b *batch, rec store.Agent, action string, req model.ActionRequest, said intentPayload, source store.Source, now time.Time) (store.Agent, error) {
	switch action {
	case model.ActionEdit:
		return s.editCard(b, rec, req, now)
	case model.ActionSeen, model.ActionUnread:
		if err := noParams(action, req); err != nil {
			return store.Agent{}, err
		}
		return markRead(b, rec, action == model.ActionSeen, source, now)
	}
	to, err := intentFor(action, req, now)
	switch {
	case err != nil:
		return store.Agent{}, err
	case req.Edits():
		return store.Agent{}, refuse(ErrInvalid, "%s takes no title, goal or done_when", action)
	}
	return changeIntent(b, rec, to, now, source, said)
}

// intentFor returns the intent action sets, with its params checked.
func intentFor(action string, req model.ActionRequest, now time.Time) (store.Intent, error) {
	to := store.Intent{At: now}
	switch action {
	case model.ActionPark, model.ActionResume, model.ActionDone, model.ActionDrop:
		if err := noParams(action, req); err != nil {
			return store.Intent{}, err
		}
		to.Kind = map[string]model.Intent{
			model.ActionPark: model.IntentPaused, model.ActionResume: model.IntentActive,
			model.ActionDone: model.IntentDone, model.ActionDrop: model.IntentDropped,
		}[action]
		return to, nil
	case model.ActionWait:
		return waitIntent(req, now)
	}
	return store.Intent{}, refuse(ErrNotFound, "no action %q", action)
}

// waitIntent returns the intent wait sets: what it waits on, with until for
// a time and a note for anything else.
func waitIntent(req model.ActionRequest, now time.Time) (store.Intent, error) {
	to := store.Intent{Kind: model.IntentWaiting, WaitingOn: req.On, Note: textutil.Clean(req.Note, maxNoteRunes), Until: stamp(req.Until), At: now}
	switch req.On {
	case model.WaitingOnTime:
		return to, checkUntil(to.Until, now)
	case model.WaitingOnOther:
		if to.Note == "" {
			return store.Intent{}, refuse(ErrInvalid, "waiting on something else takes a note saying what")
		}
	case model.WaitingOnCI, model.WaitingOnReview, model.WaitingOnAgent, model.WaitingOnQuota:
	default:
		return store.Intent{}, refuse(ErrInvalid, "on must be ci, review, agent, quota, time or other, not %q", req.On)
	}
	if !to.Until.IsZero() {
		return store.Intent{}, refuse(ErrInvalid, "until goes with on time")
	}
	return to, nil
}

func checkUntil(until, now time.Time) error {
	switch {
	case until.IsZero():
		return refuse(ErrInvalid, "until is required")
	case !until.After(now):
		return refuse(ErrInvalid, "until must be in the future")
	case until.Sub(now) > maxUntil:
		return refuse(ErrInvalid, "until must be within a year")
	}
	return nil
}

func noParams(action string, req model.ActionRequest) error {
	if req != (model.ActionRequest{}) {
		return refuse(ErrInvalid, "%s takes no params", action)
	}
	return nil
}

// setIntent changes rec's intent to to, set by source, with its event, unless
// it already has it. Any intent change clears due, exited and resume-failed.
func setIntent(b *batch, rec store.Agent, to store.Intent, now time.Time, source store.Source, why string) (store.Agent, error) {
	return changeIntent(b, rec, to, now, source, intentPayload{Why: why})
}

// changeIntent is setIntent with an event that also says what p does besides
// the change itself.
func changeIntent(b *batch, rec store.Agent, to store.Intent, now time.Time, source store.Source, p intentPayload) (store.Agent, error) {
	if rec.Intent.Same(to) {
		return rec, nil
	}
	to.By = source
	if source == store.SourceAttn {
		// intent_by names you, a hook, the poll or a timer (its CHECK);
		// attn's own change leaves it unsaid, its event saying whose it was.
		to.By = ""
	}
	p.From, p.To = rec.Intent, to
	rec.Intent, rec.Due, rec.Exit, rec.ResumeFailed = to, false, "", ""
	b.intents = append(b.intents, rec.ID)
	return rec, b.event(rec, now, source, store.EventIntent, p)
}

// markRead marks rec seen through its last event you didn't cause, or unread.
// Seen also notes the card's version and when you looked, so later writes and
// turns count as changes; marking a read agent seen moves where you were
// without writing an event.
func markRead(b *batch, rec store.Agent, seen bool, source store.Source, now time.Time) (store.Agent, error) {
	unread := rec.AttentionSeq > rec.SeenThrough
	switch {
	case seen && !unread:
		rec.CardSeen, rec.SeenAt = rec.Card.Version, now
		b.save(rec)
		return rec, nil
	case seen != unread:
		return rec, nil
	}
	typ := store.EventUnread
	rec.SeenThrough = rec.AttentionSeq - 1
	if seen {
		typ, rec.SeenThrough = store.EventSeen, rec.AttentionSeq
		rec.CardSeen, rec.SeenAt = rec.Card.Version, now
	}
	return rec, b.event(rec, now, source, typ, seenPayload{Through: rec.SeenThrough})
}

// editCard writes req's card fields as you at the current version, for older
// clients; newer ones use PATCH /v1/agents/{id}/card, which names the version.
// Callers hold mu.
func (s *State) editCard(b *batch, rec store.Agent, req model.ActionRequest, now time.Time) (store.Agent, error) {
	switch {
	case !req.Edits():
		return store.Agent{}, refuse(ErrInvalid, "edit takes a title, a goal or a done_when")
	case !req.Until.IsZero() || req.On != "" || req.Note != "":
		return store.Agent{}, refuse(ErrInvalid, "edit takes title, goal and done_when only")
	}
	was, err := s.cardFields(rec.ID)
	if err != nil {
		return store.Agent{}, err
	}
	return writeCard(b, rec, was, model.AuthorYou, writeNote{}, model.CardPatch{Title: req.Title, Goal: req.Goal, DoneWhen: req.DoneWhen}, now)
}

// NextTimer returns when the next intent ends by itself, the next reply stops
// waiting for Claude, the next restart's save times out, the next proposal
// expires, or the next agent attn lost sight of counts as unknown; zero for none.
func (s *State) NextTimer() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.nextReplyDeadline()
	for _, r := range s.restarts {
		if d := r.op.Deadline; r.op.State == model.OperationSaving && !d.IsZero() && (next.IsZero() || d.Before(next)) {
			next = d
		}
	}
	for _, a := range s.agents {
		if u := a.rec.Intent.Until; held(a.rec.Intent.Kind) && !u.IsZero() && (next.IsZero() || u.Before(next)) {
			next = u
		}
	}
	if p := s.nextProposalExpiry(); !p.IsZero() && (next.IsZero() || p.Before(next)) {
		next = p
	}
	if l := s.nextLong(); !l.IsZero() && (next.IsZero() || l.Before(next)) {
		next = l
	}
	return next
}

// Expire ends the intents whose time has come and reports whether anything a
// client shows changed. An agent with no live run in sight becomes due, as the
// reminder you asked for; it also expires replies, restarts and proposals, and
// has agents attn lost sight of a while ago count as unknown.
func (s *State) Expire(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	intents := s.expireIntents(now)
	replies := s.expireReplies(now)
	restarts := s.advanceRestarts(now)
	proposals := s.expireProposals(now)
	sights := s.expireSights(now)
	if replies || restarts || proposals || sights {
		s.settle(true, now)
	}
	return intents || replies || restarts || proposals || sights
}

// expireIntents ends the intents whose time has come, as Expire describes.
// Callers hold mu.
func (s *State) expireIntents(now time.Time) bool {
	b := newBatch()
	var due []agent
	var err error
	for _, id := range sortedKeys(s.agents) {
		a := s.agents[id]
		if u := a.rec.Intent.Until; !held(a.rec.Intent.Kind) || u.IsZero() || u.After(now) || err != nil {
			continue
		}
		a.rec, err = setIntent(b, a.rec, store.Intent{Kind: model.IntentActive, At: now}, now, store.SourceTimer, "its time came")
		if !a.inSight() {
			a.rec.Due = true
			b.save(a.rec)
		}
		due = append(due, a)
	}
	if len(due) == 0 {
		return false
	}
	if err != nil {
		s.stored(err, now)
		return s.settle(false, now)
	}
	if err := s.commit(b, now); err != nil {
		return s.settle(false, now)
	}
	for _, a := range due {
		a.rec = b.agents[a.rec.ID]
		s.take(a)
	}
	return s.settle(true, now)
}

// requestHash fingerprints what a request asked, to tell a retry from
// another request reusing its key.
func requestHash(req model.ActionRequest) (string, error) {
	b, err := json.Marshal(req)
	if err != nil {
		return "", fmt.Errorf("encode the request: %w", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// signal wakes whoever waits on ch without blocking.
func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}
