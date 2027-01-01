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
)

// A restart ends a hosted agent's Claude at its safe point and resumes the
// conversation in the same run on the installed Claude, so a terminal showing
// it stays put. By default it first types a save prompt and waits up to
// SaveWait for that turn. While it is open the agent stays on the board, and
// its Claude's exit isn't counted as yours.

// SaveWait is how long a restart that saves first waits, from typing the save
// prompt, for that turn to end at a safe point; past it the agent goes on as it
// is, not restarted.
const SaveWait = 10 * time.Minute

// saveOpening begins every save prompt.
const saveOpening = "attn will restart this session on a newer "

// SavePrompt is what a restart that saves first types at the prompt of an agent
// of a harness by that name, word in a sentence: plain words asking it to save
// what it would want after the restart, then stop without starting other work.
func SavePrompt(name, word string) string {
	return saveOpening + name + " in a moment: it ends this " + word + " and " +
		"resumes this conversation, which is kept, in a new one. Before that, save to your memory or notes anything " +
		"you'd want after the restart that isn't written down yet, such as where you are and what's next. " +
		"Don't start any other work. Once it's saved, stop."
}

// saveKeyPrefix begins the idempotency key of a restart's save prompt (a
// reply); the restart's operation id follows.
const saveKeyPrefix = "restart-save:"

// ErrCantRestart means attn can't restart the agent's Claude now, or can't call
// its restart off; the reason says why.
var ErrCantRestart = errors.New("can't restart")

// What a restart waits for, in words that follow "waits for"; %s is its
// agent's harness.
const (
	waitsTurn     = "its turn to end"
	waitsWork     = "its background work to stop"
	waitsYou      = "you to answer it"
	waitsSessions = "the other sessions in its %s to end their turns"
	waitsUnknown  = "attn to tell what it's doing"
	waitsLook     = "attn to see it again: its last look failed"
	waitsPlaced   = "attn's tmux to place it"
	waitsReply    = "%s to take your reply"
	waitsTerminal = "no terminal to show it, as attn types the save prompt only where no one may be typing"
	waitsHooks    = "attn's hooks, which say when %s took the save prompt"
	waitsSave     = "%s to take the save prompt"
	waitsSaved    = "its save to end"
)

// Why a restart ended as it did, other than reasons built from what went wrong;
// %s is its agent's harness.
const (
	whyCalledOff    = "you called it off"
	whyArchived     = "you archived it"
	whyHarnessEnded = "its %s ended before attn restarted it"
	whyOtherRun     = "it runs in another process now"
	whySaveTooLong  = "its save ran past 10 minutes, so attn didn't restart it: it goes on as it is"
	whyNoLook       = "its save ended, but attn couldn't look at it again before its 10 minutes were over, so attn didn't restart it: it goes on as it is"
	whyLeft         = "the daemon stopped before it ended its %s: nothing changed, so restart it again"
	// whyLeftQuitting is whyLeft for a harness that quits on ctrl+c, which may
	// have had some, and may quit yet, the new one starting then.
	whyLeftQuitting    = "the daemon stopped as it restarted its %s: look at it, and restart it again if it is still on the old version"
	whyRestartLost     = "attn's tmux stopped as attn restarted it"
	whyRestartExited   = "%s exited as attn restarted it"
	whyRestartOutlived = "the %s attn hung up took longer to exit than attn waits for it, so attn didn't start it again: " +
		"resume brings it back"
	// Where attn's tmux didn't answer the hangup: it came later, or never.
	whyCameLate  = "attn's tmux didn't answer as attn hung up its %s, which ended later: attn resumes it"
	whyNeverCame = "attn's tmux didn't answer as attn hung up its %s, which goes on as it is: restart it again"
)

// stepState is where a restart's step is: none due, due for the caller to take
// (Restarts signals it), or taken until the caller reports back.
type stepState int

const (
	stepNone stepState = iota
	stepDue
	stepTaken
)

// restart is an open restart: its operation, save reply, step, whether a
// previous daemon left it, whether the hung-up Claude outlived its run, and when
// its step was put off, as a move's. late is that tmux didn't answer the hangup in
// time, which can come yet, and answered when tmux first did since, the old process
// still there. checked is the resume its step was handed out with, in place of process
// replaces, changes how often that had changed by the end. says is what the start
// couldn't give it (RestartSays).
// A desk reload (desk.go) carries its causes and timing too.
type restart struct {
	op       store.Operation
	save     store.Operation
	step     stepState
	left     bool
	outlived bool
	late     bool
	answered time.Time
	desk     bool
	causes   []model.ReloadCause
	build    string
	command  string
	began    time.Time
	gone     time.Time
	putOff   time.Time
	checked  Resume
	replaces string
	changes  int
	says     string
}

// RestartStep is a restart step for the caller: type Save and report with
// SaveTyped, or, once BeginStart confirms, Start: end Claude and resume in the
// same run, in place of the process Replace. Desk marks a desk reload.
type RestartStep struct {
	Op      model.Operation
	Save    *Begun
	Start   *Resume
	Replace string
	Desk    *DeskStep
}

// Restarts is signalled when a restart has a step for the caller
// (RestartSteps).
func (s *State) Restarts() <-chan struct{} { return s.restartDue }

// BeginRestart takes a restart of agent id's Claude onto the installed one
// under key, refusing (ErrCantRestart) what cantRestart names. A repeated key
// returns its operation with taken false.
func (s *State) BeginRestart(id string, req model.RestartRequest, key string, now time.Time) (op model.Operation, taken bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	hash := restartHash(id, req)
	if op, ok, err := s.replayRestart(key, id, hash); ok || err != nil {
		return op, false, err
	}
	a, err := s.followed(id)
	if err != nil {
		return model.Operation{}, false, err
	}
	save := s.saves(a, !req.NoSave)
	if why := s.cantRestart(a, save); why != "" {
		return model.Operation{}, false, refuse(ErrCantRestart, "%s", why)
	}
	b := newBatch()
	took, err := s.takeRestart(b, a, key, hash, save, now)
	if err != nil {
		return model.Operation{}, false, err
	}
	if err := s.commit(b, now); err != nil {
		s.settle(false, now)
		return model.Operation{}, false, fmt.Errorf("record the restart of %s: %w", id, err)
	}
	s.tookRestarts(b, now)
	return s.operationOf(took.ID), true, nil
}

// RestartAll takes a restart, as BeginRestart does, of each hosted agent on an
// older harness version with none open, oldest first, under keys derived from
// key. With nothing to take it refuses (ErrCantRestart), saying why.
func (s *State) RestartAll(req model.RestartRequest, key string, now time.Time) ([]model.Operation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	// What a refusal says is installed: of the harnesses attn restarts alone.
	var installed []string
	var known []model.HarnessWords
	for h := range s.harnessHealths() {
		if h.Version != "" && s.harnessCan(h.Harness, model.CapRestart) {
			installed = append(installed, h.Version)
			known = append(known, model.HarnessWordsOf(h.Harness))
		}
	}
	if len(installed) == 0 {
		return nil, refuse(ErrCantRestart, "%s", whyNoInstalled(s.restarted()...))
	}
	b := newBatch()
	var ops []model.Operation
	var unhooked []model.HarnessWords
	for _, a := range s.byAge() {
		if !hostsLive(a) || !model.Behind(a.version, s.healthOf(a.rec.Harness).Version) {
			continue
		}
		agentKey, hash := key+":"+a.rec.ID, restartHash(a.rec.ID, req)
		switch op, ok, err := s.replayRestart(agentKey, a.rec.ID, hash); {
		case err != nil:
			return nil, err
		case ok:
			ops = append(ops, op)
			continue
		}
		// The hooks, which only a save needs, are looked at apart, to name the
		// harnesses that lack them.
		if s.cantRestart(a, false) != "" {
			continue
		}
		save := s.saves(a, !req.NoSave)
		if save && !s.tellsTaking(a.rec.Harness) {
			unhooked = append(unhooked, model.HarnessWordsOf(a.rec.Harness))
			continue
		}
		op, err := s.takeRestart(b, a, agentKey, hash, save, now)
		if err != nil {
			return nil, err
		}
		ops = append(ops, opView(op))
	}
	switch {
	case len(ops) == 0 && len(unhooked) > 0:
		return nil, s.noHooks(unhooked)
	case len(ops) == 0:
		return nil, refuse(ErrCantRestart, "no agent attn started runs an older %s than the %s installed, with no restart open", orWords(known), strings.Join(installed, " or "))
	}
	if err := s.commit(b, now); err != nil {
		s.settle(false, now)
		return nil, fmt.Errorf("record the restarts: %w", err)
	}
	s.tookRestarts(b, now)
	for i := range ops {
		ops[i] = s.operationOf(ops[i].ID)
	}
	return ops, nil
}

// byAge returns the agents the state follows, oldest first. Callers hold mu.
func (s *State) byAge() []agent {
	out := make([]agent, 0, len(s.agents))
	for _, id := range sortedKeys(s.agents) {
		out = append(out, s.agents[id])
	}
	slices.SortStableFunc(out, func(a, b agent) int { return a.rec.CreatedAt.Compare(b.rec.CreatedAt) })
	return out
}

// restarted is the harnesses whose agents attn restarts, in the node's order.
func (s *State) restarted() []model.HarnessWords {
	var out []model.HarnessWords
	for _, h := range s.opts.Harnesses {
		if s.harnessCan(h.ID, model.CapRestart) {
			out = append(out, model.HarnessWordsOf(h.ID))
		}
	}
	return out
}

// orWords names harnesses in a sentence, each once: Claude or Codex.
func orWords(harnesses []model.HarnessWords) string {
	var words []string
	for _, h := range harnesses {
		if !slices.Contains(words, h.Word) {
			words = append(words, h.Word)
		}
	}
	return strings.Join(words, " or ")
}

// whyNoInstalled is why attn restarts nothing when it can't tell which version
// of any of harnesses is installed.
func whyNoInstalled(harnesses ...model.HarnessWords) string {
	commands := make([]string, len(harnesses))
	for i, h := range harnesses {
		commands[i] = cmp.Or(h.Command, h.Word)
	}
	return "attn can't tell which " + orWords(harnesses) + " is installed: the " + strings.Join(commands, " or ") +
		" it starts agents with isn't one whose install names its version"
}

// cantRestart says why attn can't restart a's Claude now, saving first or not,
// or "" when it can. Callers hold mu.
func (s *State) cantRestart(a agent, save bool) string {
	_, stopping := s.stops(a)
	h, harness := s.healthOf(a.rec.Harness), model.HarnessWordsOf(a.rec.Harness)
	installed, word := h.Version, harness.Word
	switch {
	case s.isChief(a.rec.ID):
		return "it is the chief of staff's desk, which attn reloads itself onto the " + word + " installed once it can"
	case !s.harnessCan(a.rec.Harness, model.CapRestart):
		return fmt.Sprintf("attn doesn't restart %s agents onto a new version yet", s.harnessName(a.rec.Harness))
	case s.remote(a):
		return elsewhere(a, "restarting an agent onto a new version")
	case a.run == "" || a.activity == model.ActivityEnded:
		return "its process has ended: resume brings it back, on the " + word + " installed"
	case s.daemons(a):
		return harness.InDaemon()
	case a.runID == "":
		where := "a terminal of yours"
		if name := a.terminal.Name(); name != "" {
			where = name
		}
		return fmt.Sprintf("attn restarts only the agents it started (attn new): “%s” runs in %s", s.view(a).Title, where)
	case a.rec.SessionID == "" && harness.Facts.IDAtPrompt:
		return word + " hasn't given it a conversation to resume yet"
	case archived(a.rec):
		return "you archived it: resume brings it back first"
	case s.restartingNow(a.rec.ID):
		return "attn is restarting it already"
	case s.resumingNow(a.rec.ID), stopping:
		return "attn is ending or resuming its " + word + ": try again in a moment"
	case installed == "":
		return whyNoInstalled(harness)
	case a.version == "":
		why := "attn can't tell which " + word + " it runs"
		if harness.NoVersion != "" {
			why += ": " + harness.NoVersion
		}
		return why
	}
	switch order, ok := model.CompareVersions(a.version, installed); {
	case !ok:
		return fmt.Sprintf("attn can't tell whether %s %s is older than the %s installed", word, a.version, installed)
	case order == 0:
		return "it runs " + word + " " + installed + ", the one installed"
	case order > 0:
		return fmt.Sprintf("it runs %s %s, newer than the %s installed", word, a.version, installed)
	}
	if save && !s.tellsTaking(a.rec.Harness) {
		return s.unhookedSave(a.rec.Harness)
	}
	return s.taken(newBatch(), a.rec, a.rec.SessionID)
}

// tellsTaking reports whether attn hears that harness took a prompt it typed: from
// attn's hooks in it, or from its own record (model.HarnessFacts.Guarded). Callers hold
// mu.
func (s *State) tellsTaking(harness string) bool {
	return model.HarnessFactsOf(harness).Guarded || s.healthOf(harness).Hooks.Installed
}

// unhookedSave is unhooked, of the save prompt, with what else to do. Callers
// hold mu.
func (s *State) unhookedSave(harness string) string {
	why := s.unhooked(harness, "the save prompt")
	if h := s.healthOf(harness).Hooks; h.Waiting != "" || h.Unsure != "" {
		return why + "; a restart without saving needs none of them"
	}
	return why + orNoSave
}

const orNoSave = ", or restart it without saving"

// whyNoHooks is why attn won't restart agents saving first where none of their
// harnesses, %s, has its hooks, which say when one took the save prompt.
const whyNoHooks = "attn's hooks aren't installed, and they are how %s says it took the save prompt: run attn install hooks" + orNoSave

// noHooks refuses to restart agents of harnesses, saving first, as nothing would
// say that any of them took the save prompt: those attn's hooks aren't in, else
// the first they are in without telling. Callers hold mu.
func (s *State) noHooks(harnesses []model.HarnessWords) error {
	var without []model.HarnessWords
	for _, h := range harnesses {
		if in := s.healthOf(h.ID).Hooks; in.Waiting == "" && in.Unsure == "" {
			without = append(without, h)
		}
	}
	if len(without) == 0 {
		return refuse(ErrCantRestart, "%s", s.unhookedSave(harnesses[0].ID))
	}
	return refuse(ErrCantRestart, whyNoHooks, orWords(without))
}

// saves reports whether a restart of a that you asked to save first does. A
// harness attn doesn't reply to can't be asked. A conversation not begun has
// nothing to save, and a harness's queue would take no prompt for it. Callers
// hold mu.
func (s *State) saves(a agent, asked bool) bool {
	return asked && s.harnessCan(a.rec.Harness, model.CapReply) && (a.rec.Begun || !s.queues(a.rec.Harness))
}

// takeRestart writes to b a restart of a asked under key (hash fingerprints the
// request), saving first or not: its waiting operation and its event. Callers
// hold mu.
func (s *State) takeRestart(b *batch, a agent, key, hash string, save bool, now time.Time) (store.Operation, error) {
	op := store.Operation{
		ID: operationID(key), Key: key, Kind: model.OperationRestart, AgentID: a.rec.ID, RunKey: a.proc(), RunID: a.runID,
		Hash: hash, Save: save, Version: s.healthOf(a.rec.Harness).Version, State: model.OperationWaiting, CreatedAt: now,
	}
	b.ops = append(b.ops, op)
	if err := b.event(a.rec, now, store.SourceYou, store.EventRestartAsked, restartPayloadOf(op, "")); err != nil {
		return store.Operation{}, err
	}
	return op, nil
}

// tookRestarts takes in the restarts b wrote, now written: open and judged
// against their agents at once, their cards saying so in place of any earlier
// resume or restart note. Callers hold mu.
func (s *State) tookRestarts(b *batch, now time.Time) {
	for _, op := range b.ops {
		s.restarts[op.AgentID] = restart{op: op}
		delete(s.notes, op.AgentID)
		s.log.Info("restarting an agent's "+s.wordOf(op.AgentID)+" once it can", "operation", op.ID, "agent", op.AgentID, "save", op.Save, "onto", op.Version)
	}
	for id, rec := range b.agents {
		if a, ok := s.agents[id]; ok {
			a.rec = rec
			s.agents[id] = a
		}
	}
	s.opChanged()
	s.advanceRestarts(now)
	s.settle(true, now)
}

// CancelRestart calls off attn's open restart of agent id while it waits or
// saves, leaving its Claude as is. It refuses (ErrCantRestart) when none is
// open or attn is already ending its Claude.
func (s *State) CancelRestart(id string, now time.Time) (model.Operation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	if _, err := s.followed(id); err != nil {
		return model.Operation{}, err
	}
	r, ok := s.restarts[id]
	switch {
	case !ok:
		return model.Operation{}, refuse(ErrCantRestart, "attn has no restart of it open")
	case r.op.State == model.OperationStarting:
		return model.Operation{}, refuse(ErrCantRestart, "attn is restarting it now: it can't be called off")
	}
	op := s.endRestart(r, model.OperationSkipped, Reason{Text: whyCalledOff}, store.SourceYou, now)
	s.settle(true, now)
	return op, nil
}

// RestartSteps returns the restarts' due steps, each handed out once: save
// prompts to type and restarts to start. Callers take each and report back.
func (s *State) RestartSteps() []RestartStep {
	s.mu.Lock()
	defer s.mu.Unlock()
	var steps []RestartStep
	for _, r := range s.openRestarts() {
		if r.step != stepDue {
			continue
		}
		step := RestartStep{Op: opView(r.op)}
		if r.desk {
			// Onto the Claude installed now, which its resume runs.
			installed := s.healthOf(s.agents[r.op.AgentID].rec.Harness).Version
			step.Desk = &DeskStep{Causes: r.causes, Build: r.build, Claude: installed}
		}
		switch save, typing := s.replies[saveID(r.op.ID)]; {
		case r.op.State == model.OperationSaving && typing && save.State == model.OperationTyping:
			step.Save = &Begun{Op: opView(save), Text: s.savePrompt(r.op.AgentID), New: true}
		default:
			res, ok := s.restartResume(r)
			if !ok {
				// Its run is gone or unplaced since it came due: judged again
				// when its agent is next observed.
				r.step = stepNone
				s.restarts[r.op.AgentID] = r
				continue
			}
			step.Start, step.Replace = &res, s.agents[r.op.AgentID].proc()
			r.checked, r.replaces = res, step.Replace
		}
		r.step = stepTaken
		s.restarts[r.op.AgentID] = r
		steps = append(steps, step)
	}
	return steps
}

// restartResume returns what restarting r's agent resumes, as its live run was
// started: its folder, arguments and conversation. Callers hold mu.
func (s *State) restartResume(r restart) (Resume, bool) {
	a, ok := s.agents[r.op.AgentID]
	if !ok || a.runID == "" {
		return Resume{}, false
	}
	h := s.hosted[a.runID]
	dir := h.Dir
	if dir == "" {
		dir = a.rec.Cwd
	}
	op := opView(r.op)
	op.Run = a.runID
	return Resume{Op: op, New: true, Host: s.opts.NodeID, Harness: a.rec.Harness, Dir: dir, Session: a.rec.SessionID, Args: h.Args, Begun: hasBegun(a.rec)}, true
}

// SaveTyped records how typing restart opID's save prompt went, err being what
// the node's Send returned, as ReplyTyped does for a reply; the restart then
// waits for Claude to take it.
func (s *State) SaveTyped(opID string, err error, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	if _, rerr := s.replyTyped(saveID(opID), err, now); rerr != nil {
		s.log.Error("record how typing a restart's save prompt went", "operation", opID, "err", rerr)
	}
	if r, ok := s.restartOp(opID); ok && r.step == stepTaken {
		r.step = stepNone
		s.restarts[r.op.AgentID] = r
	}
	s.advanceRestarts(now)
	s.settle(true, now)
}

// BeginStart reports whether restart opID should end its agent's Claude now:
// still at its safe point, as its step was checked for, its conversation no other
// agent's (taken, which fails it), and not called off. If so
// it records the restart starting and returns the run to start and the process it
// replaces.
func (s *State) BeginStart(opID string, now time.Time) (res Resume, replace string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	r, open := s.restartOp(opID)
	if !open || r.step != stepTaken || r.op.State == model.OperationStarting {
		return Resume{}, "", false
	}
	a := s.agents[r.op.AgentID]
	if why := s.taken(newBatch(), a.rec, a.rec.SessionID); why != "" {
		s.endRestart(r, model.OperationFailed, Reason{Cause: CauseTaken, Text: why}, store.SourcePoll, now)
		s.settle(true, now)
		return Resume{}, "", false
	}
	res, _ = s.restartResume(r)
	if ready := s.readyToStart(r, a, now); !ready || !res.asChecked(r.checked) || a.proc() != r.replaces {
		r.step = stepNone
		if ready {
			r.changes++
		}
		s.restarts[r.op.AgentID] = r
		if r.changes == maxChanges {
			s.endRestart(r, model.OperationFailed, Reason{Cause: CauseChanging, Text: fmt.Sprintf(whyChanging, "restart")}, store.SourcePoll, now)
			s.settle(true, now)
		}
		return Resume{}, "", false
	}
	was := r
	r.op.State, r.op.RunKey, r.op.RunID, r.op.Deadline = model.OperationStarting, a.proc(), a.runID, time.Time{}
	r.began, r.left = now, false
	b := newBatch()
	b.ops = append(b.ops, r.op)
	if err := s.commit(b, now); err != nil {
		s.log.Error("record that a restart ends its agent's "+model.HarnessWord(a.rec.Harness), "operation", opID, "err", err)
		was.step, was.putOff = stepNone, s.lookOf(r.op.AgentID)
		s.restarts[r.op.AgentID] = was
		s.settle(false, now)
		return Resume{}, "", false
	}
	s.restarts[r.op.AgentID] = r
	s.opChanged()
	if r.desk {
		s.log.Info("reloading the chief's desk: ending its Claude and resuming its conversation", "operation", opID, "run", a.runID)
	} else {
		s.log.Info("restarting an agent's "+model.HarnessWord(a.rec.Harness)+": ending it and resuming its conversation", "operation", opID, "agent", a.rec.ID, "run", a.runID)
	}
	s.settle(true, now)
	res, _ = s.restartResume(r)
	return res, r.op.RunKey, true
}

// PutOff puts back the step of the move or restart opID, handed out and not
// begun, as the node couldn't look at its agent anew, or a look had missed its
// process. It comes due again once a later look has seen the agent at its safe
// point, or its process gone, never by the one that failed or missed it, which
// would have the caller look again at once, and so on.
func (s *State) PutOff(opID string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m, ok := s.moveOp(opID); ok && m.step == stepTaken {
		m.step, m.putOff = stepNone, s.lookOf(m.op.AgentID)
		if m.gone(s.agents[m.op.AgentID]) {
			m.missed = m.putOff
		}
		s.moves[m.op.AgentID] = m
	} else if r, ok := s.restartOp(opID); ok && r.step == stepTaken {
		r.step, r.putOff = stepNone, s.lookOf(r.op.AgentID)
		s.restarts[r.op.AgentID] = r
	} else {
		return
	}
	s.opChanged()
	s.settle(true, stamp(now))
}

// lookOf is when the node last saw what the sessions of agent id's harness do.
// Callers hold mu.
func (s *State) lookOf(id string) time.Time { return s.healthOf(s.harnessOf(id)).LastSuccess }

// lookWaits says that a step of agent id's, put off at look putOff (zero for
// never), waits for the next one, or "" once there was one. Callers hold mu.
func (s *State) lookWaits(id string, putOff time.Time) string {
	if putOff.IsZero() || s.lookOf(id).After(putOff) {
		return ""
	}
	return waitsLook
}

// readyToStart reports whether r's agent a is where r may end its Claude: at
// its safe point (deskWaits for a desk reload) and, if it saved, back there
// since Claude took the save prompt. Callers hold mu.
func (s *State) readyToStart(r restart, a agent, now time.Time) bool {
	switch {
	case a.run == "" || s.lookWaits(r.op.AgentID, r.putOff) != "":
		return false
	case r.desk:
		return s.deskWaits(a, true, now) == ""
	case s.restartWaits(a, false) != "":
		return false
	}
	if !r.op.Save {
		return true
	}
	return r.save.State == model.OperationDelivered && s.saveEnded(r, a)
}

// saveEnded reports whether r's agent a, now at its prompt, came back to it
// since its harness took the save prompt. A harness that keeps a queue can take
// it a moment after the turn before ended, and a snapshot that says so still show
// that turn as done, so only an end after the taking counts. Callers hold mu.
func (s *State) saveEnded(r restart, a agent) bool {
	if !s.queues(a.rec.Harness) {
		return turnEndedSince(a, r.save.CreatedAt)
	}
	ended := a.changed
	if ended.IsZero() {
		ended = a.since
	}
	return ended.After(r.save.EndedAt)
}

// turnEndedSince reports whether a, now at its prompt, came back to it after t:
// what it does changed since, or the node says it entered its current activity
// after t (covering a turn begun and ended between observations).
func turnEndedSince(a agent, t time.Time) bool {
	return a.since.After(t) || a.changed.After(t)
}

// StartTaken records how the start of restart opID went: on nil it has started
// once the new process shows; on node.ErrNotExited it fails once the outliving
// Claude ends; on node.ErrMaybeHungUp it stays open too, until the old process
// ends (JudgeHosting) or is seen to go on (restartStarting).
func (s *State) StartTaken(opID string, err error, now time.Time) model.Operation {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	r, ok := s.restartOp(opID)
	if !ok {
		return s.operationOf(opID)
	}
	r.step = stepNone
	if errors.Is(err, node.ErrNotExited) && s.agents[r.op.AgentID].proc() == r.op.RunKey && !r.outlived {
		r.outlived = true
		s.logOutlived(r)
	}
	if errors.Is(err, node.ErrMaybeHungUp) {
		r.late = true
		s.log.Warn("attn's tmux didn't answer as a restart hung up its "+s.wordOf(r.op.AgentID)+", which may end yet: its agent is brought back if it does",
			"operation", r.op.ID, "agent", r.op.AgentID, "run", r.op.RunID, "pid", s.agents[r.op.AgentID].pid)
	}
	s.restarts[r.op.AgentID] = r
	s.advanceRestarts(now)
	s.settle(true, now)
	return s.operationOf(opID)
}

// RestartSays adds says, a clause, to what the card of restart opID's agent says at its
// prompt: what the start couldn't give it. The new process may show before or after.
func (s *State) RestartSays(opID, says string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.restartOp(opID); ok {
		r.says = says
		s.restarts[r.op.AgentID] = r
		return
	}
	op := s.operationOf(opID)
	if n, ok := s.notes[op.Agent]; ok && op.State == model.OperationStarted && n.run == op.Run {
		n.text = restartedNote(model.HarnessWord(s.harnessOf(op.Agent))+" "+op.Version, says)
		s.notes[op.Agent] = n
		s.settle(true, stamp(now))
	}
}

// restartedNote is what the card says of an agent restarted on version, and says of
// what its start couldn't give it, "" for nothing.
func restartedNote(version, says string) string {
	if says == "" {
		return "restarted on " + version
	}
	return "restarted on " + version + "; " + says
}

// logOutlived logs that r's run ended while the Claude it hung up ran on.
// Callers hold mu.
func (s *State) logOutlived(r restart) {
	s.log.Warn("the "+s.wordOf(r.op.AgentID)+" a restart hung up hasn't exited, and its run has ended; failing the restart once it has",
		"operation", r.op.ID, "agent", r.op.AgentID, "run", r.op.RunID, "pid", s.agents[r.op.AgentID].pid)
}

// restartOutlives reports whether a restart starting on run h, which has ended,
// finds the Claude it hung up still the agent's live process: the run's new
// process (attn exec-run) gave up waiting for it. Callers hold mu.
func (s *State) restartOutlives(h store.Hosted) bool {
	r, ok := s.restarts[h.AgentID]
	return ok && r.op.State == model.OperationStarting && r.op.RunID == h.RunID && s.agents[h.AgentID].proc() == r.op.RunKey
}

// restartOutlived notes, once, that the restart starting on ended run h finds
// the hung-up Claude still running; it fails once the poll sees that Claude
// end. It reports whether that is news. Callers hold mu.
func (s *State) restartOutlived(h store.Hosted) bool {
	r := s.restarts[h.AgentID]
	if r.outlived {
		return false
	}
	r.outlived = true
	s.restarts[h.AgentID] = r
	s.logOutlived(r)
	return true
}

// restartLate reports whether the restart starting on run h got no answer to its
// hangup, which can come yet. Callers hold mu.
func (s *State) restartLate(h store.Hosted) bool {
	r := s.restarts[h.AgentID]
	return r.late && r.op.State == model.OperationStarting && r.op.RunID == h.RunID
}

// restartAnswered notes that attn's tmux hosts run h, whose restart got no answer
// to its hangup: that has come by now, or never will, as tmux takes what it is
// asked in turn. Callers hold mu.
func (s *State) restartAnswered(h store.Hosted, now time.Time) {
	if r := s.restarts[h.AgentID]; s.restartLate(h) && r.answered.IsZero() {
		r.answered = now
		s.restarts[h.AgentID] = r
	}
}

// RestartFailed records that restart opID failed for reason why; if its Claude
// had ended, its agent needs you, saying why, as after a failed resume.
func (s *State) RestartFailed(opID string, why Reason, now time.Time) model.Operation {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	r, ok := s.restartOp(opID)
	if !ok {
		return s.operationOf(opID)
	}
	op := s.endRestart(r, model.OperationFailed, why, store.SourcePoll, now)
	s.settle(true, now)
	return op
}

// advanceRestarts moves each open restart on given its agent now and reports
// whether any moved. Callers hold mu.
func (s *State) advanceRestarts(now time.Time) bool {
	before := s.opsChanged
	for _, r := range s.openRestarts() {
		a, live := s.agents[r.op.AgentID]
		starting := r.op.State == model.OperationStarting
		switch {
		case starting:
			s.restartStarting(r, a, now)
		case !live || a.run == "":
			s.endRestart(r, model.OperationSkipped, Reason{Text: fmt.Sprintf(whyHarnessEnded, s.wordOf(r.op.AgentID))}, store.SourcePoll, now)
		case archived(a.rec):
			s.endRestart(r, model.OperationSkipped, Reason{Text: whyArchived}, store.SourcePoll, now)
		case r.op.State == model.OperationWaiting:
			s.restartWaiting(r, a, now)
		case r.op.State == model.OperationSaving:
			s.restartSaving(r, a, now)
		}
	}
	return s.opsChanged != before
}

// restartWaiting makes r's step due once its agent a is at its safe point: its
// save prompt (recorded as typing, r saving) or its start. Callers hold mu.
func (s *State) restartWaiting(r restart, a agent, now time.Time) {
	if r.desk {
		waits := s.deskWaits(a, true, now)
		s.logDeskWaits(r, waits)
		if waits != "" {
			return
		}
	} else if s.restartWaits(a, r.op.Save) != "" {
		return
	}
	if r.step != stepNone || s.lookWaits(r.op.AgentID, r.putOff) != "" {
		return
	}
	if r.op.Save {
		save := saveReply(r, a, s.savePrompt(a.rec.ID), now)
		r.op.State, r.op.RunKey, r.op.RunID, r.op.Deadline = model.OperationSaving, a.proc(), a.runID, now.Add(SaveWait)
		b := newBatch()
		b.ops = append(b.ops, r.op, save)
		if err := s.commit(b, now); err != nil {
			// Logged once per streak of failed writes (stored), and retried
			// when its agent is next observed.
			return
		}
		s.replies[save.ID] = save
	}
	r.step = stepDue
	s.restarts[r.op.AgentID] = r
	s.opChanged()
	signal(s.restartDue)
}

// saveReply returns r's save prompt as a typing reply to its agent a, under a
// key of r's so it is never typed twice; prompt is what it types.
func saveReply(r restart, a agent, prompt string, now time.Time) store.Operation {
	key := saveKeyPrefix + r.op.ID
	sum := sha256.Sum256([]byte("attn/save/v1\x00" + key))
	return store.Operation{
		ID: operationID(key), Key: key, Kind: model.OperationReply, AgentID: a.rec.ID, RunKey: a.run, RunID: a.runID,
		Hash: hex.EncodeToString(sum[:]), PromptHash: model.PromptHash(prompt), State: model.OperationTyping, CreatedAt: now,
	}
}

// saveID returns the operation id of restart opID's save prompt.
func saveID(opID string) string { return operationID(saveKeyPrefix + opID) }

// restartSaving moves a saving r on: it fails if its save prompt wasn't taken;
// once taken and its agent a is back at its safe point, its start is due; past
// SaveWait first, it fails, for want of a look where its start was put off for one
// (PutOff). Callers hold mu.
func (s *State) restartSaving(r restart, a agent, now time.Time) {
	switch {
	case r.step != stepNone:
	case !a.unshown && a.proc() != r.op.RunKey:
		s.endRestart(r, model.OperationSkipped, Reason{Text: whyOtherRun}, store.SourcePoll, now)
	case r.save.ID == "":
		// Claude hasn't taken it yet, and its wait hasn't ended.
	case r.save.State != model.OperationDelivered:
		s.endRestart(r, model.OperationFailed, Reason{Cause: CauseNotSaved, Text: s.saveFailure(r.save, a.rec.Harness)}, store.SourcePoll, now)
	case s.readyToStart(r, a, now):
		r.step = stepDue
		s.restarts[r.op.AgentID] = r
		s.opChanged()
		signal(s.restartDue)
	case !now.Before(r.op.Deadline):
		why := whySaveTooLong
		if s.lookWaits(r.op.AgentID, r.putOff) != "" {
			why = whyNoLook
		}
		s.endRestart(r, model.OperationFailed, Reason{Cause: CauseNotSaved, Text: why}, store.SourceTimer, now)
	}
}

// savePrompt is the save prompt for agent id. Callers hold mu.
func (s *State) savePrompt(id string) string {
	harness := s.harnessOf(id)
	return SavePrompt(s.harnessName(harness), model.HarnessWord(harness))
}

// saveFailure returns why a restart failed whose save prompt save wasn't taken
// by its agent's harness, as its reply says. Callers hold mu.
func (s *State) saveFailure(save store.Operation, harness string) string {
	switch word := model.HarnessWord(harness); {
	case save.State == model.OperationFailed && s.queues(harness):
		return word + " didn't take the save prompt (" + save.Detail + "), so attn didn't restart it"
	case save.State == model.OperationFailed && model.HarnessFactsOf(harness).Guarded:
		return "attn didn't submit the save prompt (" + save.Detail + "), so it didn't restart it"
	case save.State == model.OperationFailed:
		return "attn couldn't type the save prompt (" + save.Detail + "), so it didn't restart it"
	default:
		return word + " didn't say it took the save prompt (" + save.Detail + "), so attn didn't restart it"
	}
}

// restartStarting settles a starting r: started once its agent has a new
// process in r's run, failed once an outliving Claude ends, one whose hangup got no
// answer still runs exitWait after tmux answers again, a stopped daemon left it
// unended, or a desk's new Claude misses DeskComesBack. Callers hold mu.
func (s *State) restartStarting(r restart, a agent, now time.Time) {
	switch {
	case a.run != "" && a.runID == r.op.RunID && a.proc() != r.op.RunKey:
		s.endRestart(r, model.OperationStarted, Reason{}, store.SourcePoll, now)
	case r.outlived && a.proc() != r.op.RunKey:
		s.endRestart(r, model.OperationFailed, Reason{Cause: CauseNotExited, Text: fmt.Sprintf(whyRestartOutlived, model.HarnessWord(a.rec.Harness))}, store.SourcePoll, now)
	case !r.answered.IsZero() && now.Sub(r.answered) >= exitWait && a.proc() == r.op.RunKey:
		s.endRestart(r, model.OperationFailed, Reason{Cause: CauseNoAnswer, Text: fmt.Sprintf(whyNeverCame, model.HarnessWord(a.rec.Harness))}, store.SourcePoll, now)
	case r.step == stepNone && r.left && a.proc() == r.op.RunKey && a.runID == r.op.RunID:
		why := whyLeft
		if s.harnessCan(a.rec.Harness, model.CapQuit) {
			why = whyLeftQuitting
		}
		s.endRestart(r, model.OperationFailed, Reason{Cause: CauseDaemonStopped, Text: fmt.Sprintf(why, model.HarnessWord(a.rec.Harness))}, store.SourcePoll, now)
	case r.desk && a.proc() != r.op.RunKey && r.gone.IsZero():
		r.gone = now
		s.restarts[r.op.AgentID] = r
	case r.desk && !r.gone.IsZero() && now.Sub(r.gone) >= DeskComesBack:
		s.endRestart(r, model.OperationFailed, Reason{Cause: CauseNotBack, Text: whyNotBack}, store.SourceTimer, now)
	}
}

// restartWaits says what a restart of a waits for, in words that follow "waits
// for", or "" once it can go: a safe point (safePointWaits) and, to ask it to
// save first, word of its taking that (tellsTaking) and, where it is typed, no
// terminal showing the agent. Callers hold mu.
func (s *State) restartWaits(a agent, saving bool) string {
	if a.runID == "" {
		return waitsPlaced
	}
	if why := s.safePointWaits(a, false); why != "" {
		return why
	}
	switch {
	case saving && !s.tellsTaking(a.rec.Harness):
		return fmt.Sprintf(waitsHooks, model.HarnessWord(a.rec.Harness))
	case saving && a.attached && !s.queues(a.rec.Harness):
		return waitsTerminal
	}
	return ""
}

// safePointWaits says, in words that follow "waits for", what a's Claude must
// reach before ending it loses nothing: idle at its prompt, only claude --bg
// jobs behind it, nothing asked, no reply on its way. With fresh, a
// never-prompted run counts. Callers hold mu.
func (s *State) safePointWaits(a agent, fresh bool) string {
	work := a.work
	work.Jobs = 0
	switch {
	case a.activity == model.ActivityUnknown, a.unsure:
		return waitsUnknown
	case a.activity == model.ActivityRunning && !a.background:
		return waitsTurn
	case work.Sessions > 0:
		return fmt.Sprintf(waitsSessions, model.HarnessWord(a.rec.Harness))
	case a.activity == model.ActivityRunning, a.shellLeft, work.Any():
		return waitsWork
	case a.because == model.BecauseApproval, a.because == model.BecauseQuestion, a.because == model.BecauseDialog,
		a.pending != (model.Pending{}):
		return waitsYou
	case atPrompt(a) != "" && (!fresh || !neverPrompted(a)):
		return waitsTurn
	case s.inFlight(a.rec.ID):
		return fmt.Sprintf(waitsReply, model.HarnessWord(a.rec.Harness))
	}
	return ""
}

// endRestart ends r in state with reason why, from source; when it failed after
// its Claude ended, the agent needs you. Callers hold mu.
func (s *State) endRestart(r restart, state model.OperationState, why Reason, source store.Source, now time.Time) model.Operation {
	op := r.op
	op.State, op.Detail, op.EndedAt = state, why.Text, now
	a, followed := s.agents[op.AgentID]
	if state == model.OperationStarted && followed && a.version != "" {
		// The Claude it got: the one installed when it restarted.
		op.Version = a.version
	}
	delete(s.restarts, op.AgentID)
	s.opChanged()
	if r.desk {
		s.deskReloadEnded(r, state, why, now)
	}
	rec, err := s.agentRecord(op.AgentID)
	if err != nil {
		s.log.Error("record how a restart went", "operation", op.ID, "err", err)
		return opView(op)
	}
	b := newBatch()
	b.ops = append(b.ops, op)
	switch state {
	case model.OperationStarted:
		s.notes[op.AgentID] = resumedNote{run: op.RunID, text: restartedNote(model.HarnessWord(rec.Harness)+" "+op.Version, r.says), version: op.Version}
		if !r.desk {
			s.log.Info("restarted an agent's "+model.HarnessWord(rec.Harness), "operation", op.ID, "agent", op.AgentID, "run", op.RunID, "onto", op.Version)
		}
	case model.OperationFailed:
		// Its Claude ended and attn didn't start it again: it needs you, saying
		// why, unless recovery resumes it because its tmux was lost.
		if (!followed || a.run == "") && why.Cause != CauseLost {
			rec.ResumeFailed = why.Text
		}
		if !r.desk {
			s.log.Warn("couldn't restart an agent's "+model.HarnessWord(rec.Harness), "operation", op.ID, "agent", op.AgentID, "run", op.RunID, "cause", why.Cause)
		}
	case model.OperationSkipped:
		if !r.desk {
			s.log.Info("not restarting an agent's "+model.HarnessWord(rec.Harness), "operation", op.ID, "agent", op.AgentID, "cause", why.Cause)
		}
	case model.OperationTyping, model.OperationSent, model.OperationDelivered, model.OperationUnconfirmed, model.OperationStarting,
		model.OperationWaiting, model.OperationSaving, model.OperationEnding:
	}
	payload := restartPayloadOf(op, why.Text)
	payload.Causes = r.causes
	err = b.event(rec, now, source, restartEvents[state], payload)
	if err == nil {
		err = s.commit(b, now)
	}
	if err != nil {
		s.log.Error("record how a restart went", "operation", op.ID, "err", err)
		return opView(op)
	}
	if written, ok := b.agents[rec.ID]; ok {
		s.keepAgent(written, now)
	}
	return opView(op)
}

// restartEvents maps each end state of a restart to its event.
var restartEvents = map[model.OperationState]string{
	model.OperationStarted: store.EventRestarted,
	model.OperationFailed:  store.EventRestartFailed,
	model.OperationSkipped: store.EventRestartSkipped,
}

// archiveRestart skips attn's open restart of rec's agent as source archives
// it. The caller calls done after writing b; if the write failed, the restart
// is remembered again. Callers hold mu.
func (s *State) archiveRestart(b *batch, rec store.Agent, source store.Source, now time.Time) (done func(written bool), err error) {
	id := rec.ID
	r, ok := s.restarts[id]
	if !ok {
		return func(bool) {}, nil
	}
	skipped := r.op
	skipped.State, skipped.Detail, skipped.EndedAt = model.OperationSkipped, whyArchived, now
	if err := b.event(rec, now, source, store.EventRestartSkipped, restartPayloadOf(skipped, whyArchived)); err != nil {
		return nil, err
	}
	b.ops = append(b.ops, skipped)
	delete(s.restarts, id)
	return func(written bool) {
		if !written {
			s.restarts[id] = r
			return
		}
		s.opChanged()
		s.log.Info("not restarting an agent's "+model.HarnessWord(rec.Harness), "operation", r.op.ID, "agent", id, "why", whyArchived)
	}, nil
}

// restartRunEnded fails the restart starting on run, whose session ended before
// Claude listed a process there, for reason why: lost with attn's tmux, or its
// new Claude exiting. Callers hold mu.
func (s *State) restartRunEnded(run string, why Reason, now time.Time) {
	for _, r := range s.openRestarts() {
		if r.op.State == model.OperationStarting && r.op.RunID == run {
			s.endRestart(r, model.OperationFailed, why, store.SourcePoll, now)
		}
	}
}

// restartStartingOn reports whether a starting restart ends and starts Claude
// in run. Callers hold mu.
func (s *State) restartStartingOn(run string) bool {
	return slices.ContainsFunc(s.openRestarts(), func(r restart) bool {
		return r.op.State == model.OperationStarting && r.op.RunID == run
	})
}

// restartsStarting reports whether any restart is starting. Callers hold mu.
func (s *State) restartsStarting() bool {
	for _, r := range s.restarts {
		if r.op.State == model.OperationStarting {
			return true
		}
	}
	return false
}

// restartExited returns why a restart failed whose run h ended before Claude
// listed its new process, which exited: with the command that shows why in a
// terminal, as for a failed resume. Callers hold mu.
func (s *State) restartExited(h store.Hosted) string {
	if r, ok := s.restarts[h.AgentID]; ok && r.desk {
		if r.command == "" {
			return whyDeskExited + ": attn chief resumes it"
		}
		return whyDeskExited + "; to see why, run this in a terminal: " + r.command
	}
	rec, err := s.agentRecord(h.AgentID)
	harness := model.HarnessWordsOf(h.Harness)
	why := fmt.Sprintf(whyRestartExited, harness.Word)
	if err != nil || rec.SessionID == "" {
		return why
	}
	return why + harness.SeeWhy(h.Dir, rec.SessionID, false)
}

// restartEnds reports whether a's live run ends with the process a starting
// restart ends: attn hangs it up, and nothing it does as it exits counts as you
// ending it. Callers hold mu.
func (s *State) restartEnds(a agent) bool {
	r, ok := s.restarts[a.rec.ID]
	return ok && r.op.State == model.OperationStarting && a.endsWith(r.op.RunKey)
}

// restartingNow reports whether attn has a restart of agent id open. Callers
// hold mu.
func (s *State) restartingNow(id string) bool {
	_, ok := s.restarts[id]
	return ok
}

// restartOp returns restart opID while it is open. Callers hold mu.
func (s *State) restartOp(opID string) (restart, bool) {
	for _, r := range s.restarts {
		if r.op.ID == opID {
			return r, true
		}
	}
	return restart{}, false
}

// openRestarts returns the open restarts, oldest first. Callers hold mu.
func (s *State) openRestarts() []restart {
	out := make([]restart, 0, len(s.restarts))
	for _, id := range sortedKeys(s.restarts) {
		out = append(out, s.restarts[id])
	}
	slices.SortStableFunc(out, func(a, b restart) int { return a.op.CreatedAt.Compare(b.op.CreatedAt) })
	return out
}

// tookSave takes in that save, a restart's save prompt, ended; its restart
// moves on with it. Callers hold mu.
func (s *State) tookSave(save store.Operation) {
	opID, ok := strings.CutPrefix(save.Key, saveKeyPrefix)
	if !ok {
		return
	}
	if r, open := s.restartOp(opID); open {
		r.save = save
		s.restarts[r.op.AgentID] = r
	}
}

// moveRestarts transfers agent from's open restart to into, merged into it, as
// the merge did in attn.db. Callers hold mu.
func (s *State) moveRestarts(from, into string) {
	r, ok := s.restarts[from]
	if !ok {
		return
	}
	delete(s.restarts, from)
	r.op.AgentID = into
	s.restarts[into] = r
}

// recoverRestarts takes up the restarts a daemon left open, each due again at
// its agent's next safe point. A starting one whose run already ended fails
// once its outliving Claude ends. Callers own s alone.
func (s *State) recoverRestarts(open []store.Operation) error {
	for _, op := range open {
		if op.Kind != model.OperationRestart {
			continue
		}
		// A desk reload is taken up as one; its causes return with the poll's
		// (ReloadDesk), the build's taken from started.json.
		r := restart{op: op, left: true, desk: s.isChief(op.AgentID)}
		if _, live := s.hosted[op.RunID]; op.State == model.OperationStarting && !live {
			r.outlived = true
		}
		if op.State == model.OperationSaving && !slices.ContainsFunc(open, func(o store.Operation) bool { return o.ID == saveID(op.ID) }) {
			ctx, cancel := storeCtx()
			save, err := s.store.Operation(ctx, saveID(op.ID))
			cancel()
			if err != nil && !isNotFound(err) {
				return fmt.Errorf("load a restart's save prompt: %w", err)
			}
			r.save = save
		}
		s.restarts[op.AgentID] = r
	}
	return nil
}

// restartView returns r as a's view shows it: where it is, and what it waits
// for while waiting or saving. Callers hold mu.
func (s *State) restartView(a agent) *model.Restart {
	r, ok := s.restarts[a.rec.ID]
	if !ok {
		return nil
	}
	v := &model.Restart{Operation: r.op.ID, State: r.op.State, Save: r.op.Save, Version: r.op.Version}
	if h := s.healthOf(a.rec.Harness); r.op.State != model.OperationStarting {
		if server, ok := (model.HarnessStatus{Version: r.op.Version, ServerVersion: h.ServerVersion}).Replacing(); ok {
			v.Replaces = server.From
		}
	}
	switch r.op.State {
	case model.OperationWaiting:
		v.Waits = cmp.Or(s.restartWaits(a, r.op.Save), s.lookWaits(r.op.AgentID, r.putOff))
	case model.OperationSaving:
		v.Waits = s.savingWaits(r, a)
	case model.OperationTyping, model.OperationSent, model.OperationDelivered, model.OperationUnconfirmed, model.OperationFailed,
		model.OperationStarting, model.OperationStarted, model.OperationSkipped, model.OperationEnding:
	}
	return v
}

// savingWaits returns what a saving r waits for: Claude to take the save
// prompt, then the save to end, then its agent's safe point. Callers hold mu.
func (s *State) savingWaits(r restart, a agent) string {
	switch {
	case r.save.ID == "":
		return fmt.Sprintf(waitsSave, model.HarnessWord(a.rec.Harness))
	case !s.saveEnded(r, a), a.activity == model.ActivityRunning && !a.background:
		return waitsSaved
	}
	return cmp.Or(s.restartWaits(a, false), s.lookWaits(r.op.AgentID, r.putOff))
}

// restartDetail returns d, a's card line, with what an open restart adds, or,
// once the poll sees the hung-up Claude still running after its run ended, that
// instead. Callers hold mu.
func (s *State) restartDetail(a agent, d string) string {
	r, ok := s.restarts[a.rec.ID]
	if !ok {
		return d
	}
	switch r.op.State {
	case model.OperationWaiting:
		return d + " · will restart on " + r.op.Version
	case model.OperationSaving:
		return d + " · saving before a restart"
	case model.OperationStarting:
		switch {
		case a.run == "":
			return "restarting it on " + model.HarnessWord(a.rec.Harness) + " " + r.op.Version
		case r.late:
			return fmt.Sprintf("attn's tmux didn't answer as attn hung up its %s: it restarts once that ends", model.HarnessWord(a.rec.Harness))
		case r.outlived && a.pid != 0:
			return fmt.Sprintf("the %s attn hung up to restart it hasn't exited (pid %d)", model.HarnessWord(a.rec.Harness), a.pid)
		}
		return d + " · restarting on " + r.op.Version
	case model.OperationTyping, model.OperationSent, model.OperationDelivered, model.OperationUnconfirmed, model.OperationFailed,
		model.OperationStarted, model.OperationSkipped, model.OperationEnding:
	}
	return d
}

// restartPayload is a restart event's payload: its operation, whether it saves
// first, the Claude it restarts onto, why it ended as it did, and, for a reload
// of the chief's desk, its causes.
type restartPayload struct {
	Operation string              `json:"operation"`
	Save      bool                `json:"save,omitempty"`
	Version   string              `json:"version"`
	Why       string              `json:"why,omitempty"`
	Causes    []model.ReloadCause `json:"causes,omitempty"`
}

// restartPayloadOf returns op's event payload, with why saying why it ended.
func restartPayloadOf(op store.Operation, why string) restartPayload {
	return restartPayload{Operation: op.ID, Save: op.Save, Version: op.Version, Why: why}
}

// restartWords describes what became of a restart of an agent of harness, word,
// as the Events tab says it.
func restartWords(typ string, p restartPayload, word string) string {
	if len(p.Causes) > 0 {
		return reloadWords(typ, p)
	}
	switch typ {
	case store.EventRestartAsked:
		how := "saving first"
		if !p.Save {
			how = "without saving"
		}
		return "you asked attn to restart it on " + word + " " + p.Version + " once it can, " + how
	case store.EventRestarted:
		return "attn restarted it on " + word + " " + p.Version + ": its conversation resumed in the same run"
	case store.EventRestartFailed:
		return "attn didn't restart it: " + p.Why
	}
	return "the restart was called off: " + p.Why
}

// restartHash fingerprints what a restart asked (the agent, and whether it
// saves first) to tell a retry from another request reusing its key.
func restartHash(id string, req model.RestartRequest) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "attn/restart/v1\x00%s\x00%t", id, req.NoSave))
	return hex.EncodeToString(sum[:])
}

// replayRestart returns the restart already taken under key, if any. Callers
// hold mu.
func (s *State) replayRestart(key, id, hash string) (model.Operation, bool, error) {
	ctx, cancel := storeCtx()
	defer cancel()
	op, err := s.store.OperationByKey(ctx, key)
	switch {
	case isNotFound(err):
		return model.Operation{}, false, nil
	case err != nil:
		return model.Operation{}, false, err
	case op.Kind != model.OperationRestart || op.AgentID != id || op.Hash != hash:
		return model.Operation{}, false, refuse(ErrKeyReused, "%q was used for another request", key)
	}
	return s.operationOf(op.ID), true, nil
}

// operationOf returns restart id as it is now: as the state holds it while
// open, else as attn.db keeps it, or as asked when it can't be read. Callers
// hold mu.
func (s *State) operationOf(id string) model.Operation {
	if r, ok := s.restartOp(id); ok {
		return opView(r.op)
	}
	op, err := s.storedOperation(id)
	if err != nil {
		s.log.Error("read a restart", "operation", id, "err", err)
		return model.Operation{ID: id, Kind: model.OperationRestart}
	}
	return op
}
