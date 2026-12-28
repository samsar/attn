package state

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

// The desk keeps itself current: when attn's build, the desk's recipe or the
// installed Claude changes, attn reloads the chief's desk in place (a restart
// without the save). Reloads are spaced by ReloadPause, a failed reload's
// causes aren't retried alone, and while a terminal shows the desk a reload
// waits until it is left or its keys go quiet. Reload state belongs to one desk
// agent.

const (
	// ReloadPause is how long the next desk reload waits after the last ended,
	// however it went, unless you ask, so a day of rebuilds reloads at most
	// every 5 minutes.
	ReloadPause = 5 * time.Minute
	// KeysQuiet is how long the terminals showing the desk must go without a
	// key before a reload stops waiting for them to leave: a draft left that
	// long at the prompt may be lost.
	KeysQuiet = 2 * time.Minute
	// DeskComesBack bounds the wait for the reloaded desk's Claude to be
	// listed, from when the poll sees the previous Claude gone; past it the
	// reload has failed and the desk needs you.
	DeskComesBack = 60 * time.Second
	// AskCounts is how long your asking for the desk counts toward its next
	// reload: longer than the two looks, 15 s apart with no board watching,
	// that a recipe change takes to count.
	AskCounts = time.Minute
)

// keyFresh is how long a terminal's last key, as the caller read it, says
// anything about now; an older read is from an earlier look a key may since
// have made stale.
const keyFresh = time.Second

// WaitsLeave is what a desk reload waits for while a terminal shows it, beyond
// a restart's own, in words that follow "waits for".
const WaitsLeave = "you to leave it, or 2 minutes without a key"

// Why a desk reload ended as it did, other than what its restart says.
const (
	whyNewDesk    = "a new desk begins in its place"
	whyNotBack    = "the desk's Claude wasn't listed again within 60 s of the one before exiting, so attn stopped waiting for it: attn chief resumes it"
	whyDeskExited = "the chief's Claude exited as attn reloaded the desk"
)

// deskLife is the state kept of the desk's reloads beyond the open one: pacing,
// failed causes, the last reload, terminal keys, and a requested new desk.
type deskLife struct {
	agent       string
	pausedUntil time.Time
	askedAt     time.Time
	failed      []model.ReloadCause
	last        *model.ReloadLast
	lastKey     time.Time
	keyRead     time.Time
	logged      string
	newDesk     *newDesk
	// shiftAway is when the absence the shift change asked for began;
	// shiftFailed the absence whose shift change didn't begin, which isn't
	// tried again, and shiftWhy why.
	shiftAway   time.Time
	shiftFailed time.Time
	shiftWhy    string
}

// newDesk is a new desk asked for, under key, while one runs in run: by you,
// or by attn for a shift change (auto, why daily or context), where resume
// names an earlier desk's agent to resume in place of a new conversation;
// when it was asked, when its handoff began, and, if it didn't begin, why.
type newDesk struct {
	key     string
	run     string
	asked   time.Time
	failed  string
	auto    bool
	why     model.BeganWhy
	resume  string
	handing time.Time
}

// DeskChange is a new desk due to begin: the key it was asked under, the
// running desk's agent it replaces ("" for none), why, the earlier desk's
// agent it resumes ("" for a new conversation), and whether attn asked
// for it.
type DeskChange struct {
	Key    string
	Desk   string
	Why    model.BeganWhy
	Resume string
	Auto   bool
}

// shownIn reports whether nd is still news while the desk runs in run: waiting,
// or failed in the run you asked it in. One that failed says nothing once the
// desk has been started again since.
func (nd *newDesk) shownIn(run string) bool {
	return nd.failed == "" || nd.run == run
}

// DeskStep is what a desk reload, a restart's step, says of itself: its causes,
// and the build and Claude it reloads onto.
type DeskStep struct {
	Causes []model.ReloadCause
	Build  string
	Claude string
}

// runningDesk returns the desk's agent while it runs in attn's runtime (live
// run, not being ended, process seen); the latest, since a new desk starts
// before the old one ends. Callers hold mu.
func (s *State) runningDesk() (agent, bool) {
	var desk agent
	found := false
	for _, h := range s.liveHosted() {
		if !s.inChiefHome(h.Dir) || h.Ending || h.AgentID == "" {
			continue
		}
		if a, ok := s.agents[h.AgentID]; ok && a.run != "" && a.runID == h.RunID {
			desk, found = a, true
		}
	}
	return desk, found
}

// keepLifeOf makes the kept reload state desk agent a's, resetting it when it
// was another agent's; a requested new desk that didn't begin is forgotten once
// the desk runs in another run, and a shift change's failure once another
// desk runs. Callers hold mu.
func (s *State) keepLifeOf(a agent) {
	nd := s.desk.newDesk
	if nd != nil && !nd.shownIn(a.runID) {
		nd = nil
	}
	if s.desk.agent != a.rec.ID {
		s.desk = deskLife{agent: a.rec.ID, shiftFailed: s.desk.shiftFailed}
	}
	s.desk.newDesk = nd
}

// asked reports whether you asked for the desk within AskCounts of now. Callers
// hold mu.
func (s *State) asked(now time.Time) bool {
	return !s.desk.askedAt.IsZero() && now.Sub(s.desk.askedAt) < AskCounts
}

// ReloadDesk reloads the running desk for causes, adding Claude's when the desk
// is behind, subject to ReloadPause, failed causes and a pending new desk
// (AskDesk lifts the first two).
func (s *State) ReloadDesk(causes []model.ReloadCause, build string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	a, ok := s.runningDesk()
	if !ok {
		return
	}
	s.keepLifeOf(a)
	installed := s.healthOf(a.rec.Harness).Version
	if model.Behind(a.version, installed) {
		causes = append(causes, model.ReloadClaude)
	}
	causes = sortedCauses(causes)
	if len(causes) == 0 {
		return
	}
	if r, open := s.restarts[a.rec.ID]; open {
		s.joinReload(r, causes, build)
		return
	}
	switch {
	case s.desk.newDesk != nil && s.desk.newDesk.failed == "":
		return
	case s.asked(now):
	case now.Before(s.desk.pausedUntil), subset(causes, s.desk.failed):
		return
	}
	b := newBatch()
	key := "desk-reload:" + a.runID + ":" + strconv.FormatInt(now.UnixMilli(), 10)
	op := store.Operation{
		ID: operationID(key), Key: key, Kind: model.OperationRestart, AgentID: a.rec.ID, RunKey: a.run, RunID: a.runID,
		Hash: restartHash(a.rec.ID, model.RestartRequest{NoSave: true}), Version: installed, State: model.OperationWaiting, CreatedAt: now,
	}
	b.ops = append(b.ops, op)
	payload := restartPayloadOf(op, "")
	payload.Causes = causes
	if err := b.event(a.rec, now, store.SourcePoll, store.EventRestartAsked, payload); err != nil {
		s.log.Error("record a reload of the chief's desk", "err", err)
		return
	}
	if err := s.commit(b, now); err != nil {
		// Logged once per streak of failed writes (stored), and asked again at
		// the next poll.
		s.settle(false, now)
		return
	}
	s.restarts[a.rec.ID] = restart{op: op, desk: true, causes: causes, build: build}
	s.desk.askedAt, s.desk.logged = time.Time{}, ""
	s.log.Info("reloading the chief's desk once it can", "operation", op.ID, "causes", causeWords(causes))
	s.opChanged()
	s.advanceRestarts(now)
	s.settle(true, now)
}

// joinReload adds causes to the desk's open reload while it waits; a starting
// one keeps what it had, and the next poll judges the rest. Callers hold mu.
func (s *State) joinReload(r restart, causes []model.ReloadCause, build string) {
	if !r.desk || r.op.State != model.OperationWaiting {
		return
	}
	joined := sortedCauses(append(slices.Clone(r.causes), causes...))
	if slices.Equal(joined, r.causes) && (build == r.build || !slices.Contains(causes, model.ReloadBuild)) {
		return
	}
	r.causes = joined
	if slices.Contains(causes, model.ReloadBuild) {
		r.build = build
	}
	s.restarts[r.op.AgentID] = r
	s.log.Info("more causes join the chief's desk's reload", "operation", r.op.ID, "causes", causeWords(joined))
	s.opChanged()
}

// AskDesk records you asking for the desk at now (attn chief, a new desk): a
// reload asked within AskCounts no longer waits out ReloadPause or skips the
// causes of the last failed one.
func (s *State) AskDesk(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.askDesk(stamp(now))
}

// askDesk notes that you asked for the running desk at now. Callers hold mu.
func (s *State) askDesk(now time.Time) {
	if a, ok := s.runningDesk(); ok {
		s.keepLifeOf(a)
	}
	s.desk.askedAt = now
}

// DeskKeys reports whether the caller should read when a terminal showing the
// desk last had a key, and in which run: while a reload or a shift change
// waits at its safe point for such a terminal.
func (s *State) DeskKeys() (run string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, running := s.runningDesk()
	if !running || !a.attached || s.safePointWaits(a, true) != "" {
		return "", false
	}
	r, open := s.restarts[a.rec.ID]
	reload := open && r.desk && r.op.State == model.OperationWaiting
	shift := s.desk.newDesk != nil && s.desk.newDesk.auto && s.desk.newDesk.failed == ""
	if !reload && !shift {
		return "", false
	}
	return a.runID, true
}

// DeskKeyAt takes in when a terminal showing the desk last had a key, as the
// caller read it at now (zero if it couldn't read one), and moves the desk's
// reload on with it.
func (s *State) DeskKeyAt(at, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	s.desk.lastKey, s.desk.keyRead = stamp(at), now
	if s.advanceRestarts(now) {
		s.settle(true, now)
	}
}

// deskWaits says what a desk reload waits for, in words that follow "waits
// for", or "" once it may end Claude: a safe point and, when attached, no
// terminal or quiet keys (keysQuiet). Callers hold mu.
func (s *State) deskWaits(a agent, attached bool, now time.Time) string {
	if a.runID == "" {
		return waitsPlaced
	}
	if why := s.safePointWaits(a, true); why != "" {
		return why
	}
	if attached && a.attached && !s.keysQuiet(now) {
		return WaitsLeave
	}
	return ""
}

// keysQuiet reports whether the terminals showing the desk had no key for
// KeysQuiet in a read within keyFresh of now; an older or missing read says
// nothing, so ending Claude never rests on it. Callers hold mu.
func (s *State) keysQuiet(now time.Time) bool {
	key, read := s.desk.lastKey, s.desk.keyRead
	return !key.IsZero() && now.Sub(read) < keyFresh && read.Sub(key) >= KeysQuiet
}

// neverPrompted reports whether a waits at its prompt with no turn of its run
// ended yet, needing you for nothing it names and asking nothing, as a
// just-started desk does.
func neverPrompted(a agent) bool {
	return a.activity == model.ActivityNeedsYou && a.because == "" && a.pending == (model.Pending{})
}

// logDeskWaits logs at debug what r, the desk's reload, waits for, once per
// change. Callers hold mu.
func (s *State) logDeskWaits(r restart, waits string) {
	if waits == s.desk.logged {
		return
	}
	s.desk.logged = waits
	if waits != "" {
		s.log.Debug("the chief's desk's reload waits", "operation", r.op.ID, "for", waits)
	}
}

// RestartCommand records cmd as what shows why restart opID's Claude exited, in
// place of an agent's claude --resume: the desk's recipe, which the state
// doesn't have.
func (s *State) RestartCommand(opID, cmd string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.restartOp(opID); ok {
		r.command = cmd
		s.restarts[r.op.AgentID] = r
	}
}

// deskReloadEnded takes in that r, a desk reload, ended in state for reason
// why: it becomes the last reload, the next waits ReloadPause, and, if it
// failed, its causes aren't retried alone. Callers hold mu.
func (s *State) deskReloadEnded(r restart, state model.OperationState, why Reason, now time.Time) {
	s.desk.agent = r.op.AgentID
	s.desk.last = &model.ReloadLast{At: now, Causes: r.causes, State: state}
	if state != model.OperationStarted {
		s.desk.last.Why = why.Text
	}
	s.desk.pausedUntil, s.desk.failed, s.desk.logged = now.Add(ReloadPause), nil, ""
	switch state {
	case model.OperationStarted:
		took := now.Sub(r.op.CreatedAt)
		if !r.began.IsZero() {
			took = now.Sub(r.began)
		}
		s.log.Info("reloaded the chief's desk", "operation", r.op.ID, "causes", causeWords(r.causes), "took", took.Round(time.Millisecond).String())
	case model.OperationFailed:
		s.desk.failed = r.causes
		// Never log the reason's words, which may hold the desk's command,
		// paths and conversation; attn chief shows them.
		s.log.Warn("couldn't reload the chief's desk", "operation", r.op.ID, "causes", causeWords(r.causes), "cause", why.Cause, "shows_why", "attn chief")
	case model.OperationSkipped:
		s.log.Info("not reloading the chief's desk", "operation", r.op.ID, "cause", why.Cause)
	case model.OperationTyping, model.OperationSent, model.OperationDelivered, model.OperationUnconfirmed, model.OperationStarting,
		model.OperationWaiting, model.OperationSaving, model.OperationEnding:
	}
}

// AskNewDesk takes your request, under key, for a new desk while one runs,
// resuming the earlier desk of agent resume where it names one; it begins at
// the running desk's safe point, a shift change attn asked for or a waiting
// reload called off for it. It returns what it waits for, and running false
// when no desk runs.
func (s *State) AskNewDesk(key, resume string, now time.Time) (waits string, running bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	a, ok := s.runningDesk()
	if !ok {
		return "", false
	}
	s.askDesk(now)
	if nd := s.desk.newDesk; nd == nil || nd.key != key {
		s.desk.newDesk = &newDesk{key: key, run: a.runID, asked: now, why: model.BeganAsked, resume: resume}
		s.log.Info("a new chief's desk begins once the one running ends its turn", "resumes", resume != "")
	}
	s.callOffReload(a, store.SourceYou, now)
	s.settle(true, now)
	return s.deskWaits(a, false, now), true
}

// callOffReload calls off a's reload while it waits, for a new desk source
// asked for. Callers hold mu.
func (s *State) callOffReload(a agent, source store.Source, now time.Time) {
	if r, open := s.restarts[a.rec.ID]; open && r.desk && r.op.State == model.OperationWaiting {
		s.endRestart(r, model.OperationSkipped, Reason{Text: whyNewDesk}, source, now)
	}
}

// AskShift asks, as attn, for a shift change for why (daily or context),
// unless a new desk is asked for already or one for the absence that began
// at away failed: it begins at the running desk's safe point, while a
// terminal shows it once it is left or its keys go quiet, a waiting reload
// called off. It reports whether one is asked for now.
func (s *State) AskShift(why model.BeganWhy, away, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	a, ok := s.runningDesk()
	switch {
	case !ok:
		return false
	case s.desk.newDesk != nil:
		return s.desk.newDesk.auto && s.desk.newDesk.failed == ""
	case !away.IsZero() && away.Equal(s.desk.shiftFailed):
		return false
	}
	s.keepLifeOf(a)
	key := "shift-" + a.runID + "-" + strconv.FormatInt(now.UnixMilli(), 10)
	s.desk.newDesk = &newDesk{key: key, run: a.runID, asked: now, auto: true, why: why}
	s.desk.shiftAway = away
	s.log.Info("the chief's desk changes shift once it can", "why", why)
	s.callOffReload(a, store.SourceAttn, now)
	s.settle(true, now)
	return true
}

// CallOffShift calls off the shift change attn asked for, unless its
// handoff has begun: its rule no longer holds.
func (s *State) CallOffShift(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if nd := s.desk.newDesk; nd != nil && nd.auto && nd.handing.IsZero() {
		s.desk.newDesk = nil
		s.log.Info("the chief's shift change was called off: its rule no longer holds")
		s.settle(true, stamp(now))
	}
}

// ShiftHanding notes that the handoff of the new desk asked under key began
// at at; zero at says it ended.
func (s *State) ShiftHanding(key string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if nd := s.desk.newDesk; nd != nil && nd.key == key {
		nd.handing = stamp(at)
		s.settle(true, stamp(at))
	}
}

// Shift returns the new desk attn asked for, why, what it waits for, and
// since when its handoff runs; ok false where none is asked for.
func (s *State) Shift(now time.Time) (why model.BeganWhy, waits string, handing time.Time, ok bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	nd := s.desk.newDesk
	if nd == nil || !nd.auto || nd.failed != "" {
		return "", "", time.Time{}, false
	}
	if a, running := s.runningDesk(); running {
		waits = s.deskWaits(a, true, stamp(now))
	}
	return nd.why, waits, nd.handing, true
}

// NewDeskDue returns the new desk asked for once the running desk is at its
// safe point (and, for a shift change, left or quiet where a terminal shows
// it) with no restart of it starting.
func (s *State) NewDeskDue(now time.Time) (DeskChange, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	nd := s.desk.newDesk
	if nd == nil || nd.failed != "" {
		return DeskChange{}, false
	}
	change := DeskChange{Key: nd.key, Why: nd.why, Resume: nd.resume, Auto: nd.auto}
	a, running := s.runningDesk()
	if !running {
		return change, true
	}
	if r, open := s.restarts[a.rec.ID]; open && r.op.State == model.OperationStarting {
		return DeskChange{}, false
	}
	if s.deskWaits(a, nd.auto, stamp(now)) != "" {
		return DeskChange{}, false
	}
	change.Desk = a.rec.ID
	return change, true
}

// NewDeskEnded takes in that the new desk asked under key began or, with why,
// didn't: the running desk runs on, and the chief's view says why until you ask
// again. A shift change that didn't begin is tried again only once you are
// next away, or when you ask.
func (s *State) NewDeskEnded(key, why string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if nd := s.desk.newDesk; nd != nil && nd.key == key {
		switch {
		case why == "":
			s.desk.newDesk = nil
			if nd.auto {
				s.desk.shiftWhy = ""
			}
		case nd.auto:
			s.desk.newDesk, s.desk.shiftFailed, s.desk.shiftWhy = nil, s.desk.shiftAway, why
		default:
			nd.failed = why
		}
	}
	s.settle(true, stamp(now))
}

// ShiftFailed is why the last shift change attn asked for didn't begin, ""
// once one has since, or none failed.
func (s *State) ShiftFailed() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.desk.shiftWhy
}

// DeskLifecycle returns the running desk's life as the state knows it: its
// Claude and the installed one, its context, its waiting and last reloads, and
// a new desk you asked for. Nil while none runs.
func (s *State) DeskLifecycle(now time.Time) *model.ChiefLifecycle {
	s.mu.RLock()
	defer s.mu.RUnlock()
	now = stamp(now)
	a, ok := s.runningDesk()
	if !ok {
		return nil
	}
	l := &model.ChiefLifecycle{Claude: a.version, Installed: s.healthOf(a.rec.Harness).Version, Context: s.view(a).Context}
	if s.desk.agent == a.rec.ID {
		l.Reload.Last = s.desk.last
	}
	if r, open := s.restarts[a.rec.ID]; open && r.desk {
		w := &model.ReloadWaiting{Operation: r.op.ID, State: r.op.State, Causes: r.causes}
		if r.op.State == model.OperationWaiting {
			w.Waits = s.deskWaits(a, true, now)
		}
		if slices.Contains(r.causes, model.ReloadBuild) {
			w.Build = r.build
		}
		if slices.Contains(r.causes, model.ReloadClaude) {
			w.Claude = l.Installed
		}
		l.Reload.Waiting = w
	}
	if nd := s.desk.newDesk; nd != nil && !nd.auto && nd.shownIn(a.runID) {
		l.NewDesk = &model.ChiefNewDesk{AskedAt: nd.asked, Failed: nd.failed}
		if nd.failed == "" {
			l.NewDesk.Waits = s.deskWaits(a, false, now)
		}
	}
	return l
}

// loadLastReload loads the desk's last reload from the last desk agent's events
// when a daemon starts. Callers own s.
func (s *State) loadLastReload(ctx context.Context) error {
	id := s.lastChief()
	if id == "" {
		return nil
	}
	s.desk.agent = id
	events, err := s.store.Events(ctx, id, 0, lastReloadEvents)
	if err != nil {
		return fmt.Errorf("load the chief's desk's last reload: %w", err)
	}
	for _, e := range events {
		state, ended := map[string]model.OperationState{
			store.EventRestarted: model.OperationStarted, store.EventRestartFailed: model.OperationFailed, store.EventRestartSkipped: model.OperationSkipped,
		}[e.Type]
		if !ended {
			continue
		}
		var p restartPayload
		if json.Unmarshal(e.Payload, &p) != nil || len(p.Causes) == 0 {
			continue
		}
		s.desk.last = &model.ReloadLast{At: e.At, Causes: p.Causes, State: state, Why: p.Why}
		return nil
	}
	return nil
}

// lastReloadEvents is how many of the desk's newest events a starting daemon
// searches for its last reload.
const lastReloadEvents = 100

// sortedCauses returns causes deduplicated, in ReloadCauses' order.
func sortedCauses(causes []model.ReloadCause) []model.ReloadCause {
	out := make([]model.ReloadCause, 0, len(causes))
	for _, c := range model.ReloadCauses {
		if slices.Contains(causes, c) {
			out = append(out, c)
		}
	}
	return out
}

// subset reports whether every cause in a is in b, and b is not empty.
func subset(a, b []model.ReloadCause) bool {
	if len(b) == 0 {
		return false
	}
	for _, c := range a {
		if !slices.Contains(b, c) {
			return false
		}
	}
	return true
}

// causeWords returns causes as the log names them.
func causeWords(causes []model.ReloadCause) string {
	words := make([]string, 0, len(causes))
	for _, c := range causes {
		words = append(words, string(c))
	}
	return strings.Join(words, ",")
}

// reloadWords describes what became of a desk reload, as its Events tab says
// it.
func reloadWords(typ string, p restartPayload) string {
	why := model.ReloadReasons(p.Causes)
	switch typ {
	case store.EventRestartAsked:
		return "attn asked to reload the desk once it can: " + why
	case store.EventRestarted:
		return "attn reloaded the desk (" + why + "): its conversation resumed in the same run"
	case store.EventRestartFailed:
		return "attn didn't reload the desk: " + p.Why
	}
	return "the reload was called off: " + p.Why
}
