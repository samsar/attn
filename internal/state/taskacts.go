package state

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/textutil"
)

// What the chief does about its tasks once their agents run: it writes to one,
// ends one, leaves one alone, and has a line for you. And what an agent of its
// writes on its own card.

// MessagePrefix begins what the chief sends an agent, which says whose words they
// are, and keeps them from being a command.
const MessagePrefix = "From your chief of staff: "

// MessageTask takes text, the chief's to the agent of task id, under key, as
// BeginReply does a reply of yours. It is refused, in words for the chief, where
// the task has no agent at its prompt (ErrCantReply), or you have its terminal
// open, and past messagesAlone.
func (s *State) MessageTask(id, text, key string, now time.Time) (Begun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	t, err := s.task(id)
	if isNotFound(err) {
		return Begun{}, refuse(ErrNotFound, "you have no task %s: tasks lists yours by id", id)
	}
	if err != nil {
		return Begun{}, err
	}
	typed := model.NormalizeReply(MessagePrefix + text)
	if err := model.CheckReplyText(typed); err != nil {
		return Begun{}, refuse(ErrInvalid, "%s", err)
	}
	key = messageKeyPrefix + id + ":" + key
	hash := model.PromptHash(typed)
	if op, ok, err := s.replayReply(key, t.AgentID, hash); ok || err != nil {
		return Begun{Op: op}, err
	}
	a, why := s.cantMessage(t)
	if why != "" {
		return Begun{}, refuse(ErrCantReply, "%s", why)
	}
	since := s.hears.yours
	if t.YoursAt.After(since) {
		since = t.YoursAt
	}
	ctx, cancel := storeCtx()
	defer cancel()
	switch sent, err := s.store.MessagesSince(ctx, t.ID, since); {
	case err != nil:
		return Begun{}, err
	case sent >= messagesAlone:
		return Begun{}, refuse(ErrCantReply, "you wrote to it %d times since the person last wrote to you or to it, the most you may: tell_person tells them where it stands, and you go on once they write", sent)
	}
	op := store.Operation{
		ID: operationID(key), Key: key, Kind: model.OperationReply, AgentID: a.rec.ID, RunKey: a.run, RunID: a.runID,
		Hash: hash, PromptHash: hash, State: model.OperationTyping, CreatedAt: now,
	}
	b := newBatch()
	b.ops = append(b.ops, op)
	b.messages = append(b.messages, store.TaskMessage{ID: op.ID, TaskID: t.ID, At: now, Text: text, Hash: hash})
	s.closeSays(b, now, ofTask(t.ID)) // whatever it asked you of it, it knows
	if err := s.commit(b, now); err != nil {
		s.settle(false, now)
		return Begun{}, fmt.Errorf("record the chief's message to %s: %w", a.rec.ID, err)
	}
	s.replies[op.ID] = op
	s.opChanged()
	s.settle(true, now)
	return Begun{Op: opView(op), Text: typed, New: true}, nil
}

// cantMessage returns t's agent, and says to the chief why it can't write to it
// now; "" where it can. Callers hold mu.
func (s *State) cantMessage(t store.Task) (agent, string) {
	switch t.Phase {
	case model.TaskQueued:
		return agent{}, "it hasn't started, so it has no agent to tell"
	case model.TaskStarting:
		return agent{}, "its agent is starting: attn tells you once it ends its turn or needs something"
	case model.TaskEnded:
		if t.AgentID == "" {
			return agent{}, "it ended without an agent"
		}
		return agent{}, "it is " + string(t.Ended) + ": the person can bring it back (u on it), or start another"
	case model.TaskStarted:
	}
	a := s.agents[t.AgentID]
	switch {
	case s.comesBack(t.AgentID):
		return a, "attn is starting it again: try in a moment"
	case a.run == "" || a.activity == model.ActivityEnded:
		return a, "its process has ended: the person can bring it back (r on it), or start another"
	case a.attached:
		return a, "the person has its terminal open, and it is theirs while they do"
	case a.activity == model.ActivityRunning:
		return a, "it is working: attn tells you as it ends its turn"
	case a.because == model.BecauseApproval:
		return a, "it needs an approval, which is the person's to give: they have a card of it"
	case a.because == model.BecauseQuestion:
		return a, "it asks a question in its own session, which is the person's to answer there: they have a card of it"
	case a.because == model.BecauseDialog || a.pending != (model.Pending{}):
		return a, "it has a dialog open, which is the person's to answer: they have a card of it"
	case s.inFlight(t.AgentID):
		return a, "a message to it is on its way already"
	}
	return a, s.cantReply(a)
}

// endsTask is what the chief's end of task t does: the action on its agent, ""
// for one that has none to end.
func endsTask(t store.Task, how model.TaskEnd) (action string, req model.ActionRequest) {
	if t.Phase != model.TaskStarted {
		return "", model.ActionRequest{}
	}
	if how == model.TaskDropped {
		return model.ActionDrop, model.ActionRequest{Process: model.ProcessEnd}
	}
	return model.ActionDone, model.ActionRequest{}
}

// TaskAction is the action on an agent that the chief's end of task id takes, for
// a caller that first stops a turn it cuts short (TurnToStop); "" for none.
func (s *State) TaskAction(id string, how model.TaskEnd) (agent, action string, req model.ActionRequest) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.tasks[id]
	if !ok || s.whyNotEnded(t, how) != "" {
		return "", "", model.ActionRequest{}
	}
	action, req = endsTask(t, how)
	return t.AgentID, action, req
}

// whyNotEnded says to the chief why it can't end t's agent now; "" where it can.
// Callers hold mu.
func (s *State) whyNotEnded(t store.Task, how model.TaskEnd) string {
	a, ok := s.agents[t.AgentID]
	switch {
	case !ok || a.run == "":
		return ""
	case a.attached:
		return "the person has its terminal open: ending it would close it under them. Say what you would do instead"
	case how == model.TaskDone && a.activity == model.ActivityRunning:
		return "it is working: attn tells you as it ends its turn. dropped ends it now, and loses what it is at"
	case how == model.TaskDone && busy(a) != "":
		return "it waits on the person, so it isn't done: dropped ends it as it is"
	}
	return ""
}

// EndTask ends task id as the chief judges it, done or dropped, with what came of
// it and what was checked: its agent as D and X do, one that waits called off, and
// one that ended already only given those. goesOn is why its agent's turn goes on
// (TurnGoesOn). A repeat under key does nothing more.
func (s *State) EndTask(id string, end model.EndTask, goesOn, key string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	how := end.How
	if how != model.TaskDone && how != model.TaskDropped {
		return refuse(ErrInvalid, "how is done or dropped, not %q", how)
	}
	t, err := s.task(id)
	switch {
	case isNotFound(err):
		return refuse(ErrNotFound, "you have no task %s: tasks lists yours by id", id)
	case err != nil:
		return err
	}
	ending := &taskEnding{outcome: end.Outcome, checked: end.Checked, unchecked: end.Unchecked}
	switch t.Phase {
	case model.TaskQueued:
		return s.cancelTask(id, ending, now)
	case model.TaskStarting:
		return refuse(ErrTaskBegun, "its agent is starting: end it once it has")
	case model.TaskEnded:
		if ending.says(t) && t.Told == string(t.Ended) {
			return nil
		}
		b := newBatch()
		b.tasks = append(b.tasks, ending.on(t, now))
		if err := s.commit(b, now); err != nil {
			s.settle(false, now)
			return fmt.Errorf("record what came of task %s: %w", id, err)
		}
		s.settle(true, now)
		return nil
	case model.TaskStarted:
	}
	if why := s.whyNotEnded(t, how); why != "" {
		return refuse(ErrTaskBegun, "%s", why)
	}
	action, req := endsTask(t, how)
	req.TurnGoesOn = goesOn
	_, err = s.act(t.AgentID, action, req, "end:"+id+":"+key, now, acting{source: store.SourceChief, ending: ending})
	return err
}

// LeaveTask has attn tell the chief nothing of task id's agent, or tell it again,
// as it asks.
func (s *State) LeaveTask(id string, quiet bool, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	t, err := s.task(id)
	switch {
	case isNotFound(err):
		return refuse(ErrNotFound, "you have no task %s: tasks lists yours by id", id)
	case err != nil:
		return err
	case t.Phase == model.TaskEnded:
		return refuse(ErrTaskBegun, "it has ended, so there is nothing to leave alone")
	case t.Quiet == quiet:
		return nil
	}
	t.Quiet = quiet
	b := newBatch()
	b.tasks = append(b.tasks, t)
	if err := s.commit(b, now); err != nil {
		s.settle(false, now)
		return fmt.Errorf("record that the chief leaves task %s alone: %w", id, err)
	}
	s.settle(true, now)
	return nil
}

// Say takes line, which the chief has for you, in place of any open one about the
// same task, or, about none, of the open one about none.
func (s *State) Say(line model.TellPerson, now time.Time) (model.ChiefSays, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	if line.Task != "" {
		switch t, err := s.task(line.Task); {
		case isNotFound(err):
			return model.ChiefSays{}, refuse(ErrNotFound, "you have no task %s: tasks lists yours by id", line.Task)
		case err != nil:
			return model.ChiefSays{}, err
		case t.Phase == model.TaskEnded:
			return model.ChiefSays{}, refuse(ErrInvalid, "%s has ended: leave task out", line.Task)
		}
	}
	ctx, cancel := storeCtx()
	defer cancel()
	said, err := s.store.SaysSince(ctx, midnight(now))
	switch {
	case err != nil:
		return model.ChiefSays{}, err
	case said >= saysADay:
		return model.ChiefSays{}, refuse(ErrSaysToday, "you had %d lines for the person today, the most in a day: say it in your next reply to them", said)
	}
	b := newBatch()
	s.closeSays(b, now, ofTask(line.Task))
	c := store.ChiefSay{ID: s.hears.lastSay + 1, At: now, Text: line.Text, Task: line.Task, Why: line.Why, Choices: line.Choices, Suggest: line.Suggest}
	b.says = append(b.says, c)
	if err := s.commit(b, now); err != nil {
		s.settle(false, now)
		return model.ChiefSays{}, fmt.Errorf("record the chief's line: %w", err)
	}
	s.settle(true, now)
	return sayView(c), nil
}

func sayView(c store.ChiefSay) model.ChiefSays {
	return model.ChiefSays{ID: c.ID, At: c.At, Text: c.Text, Task: c.Task, Why: c.Why, Choices: c.Choices, Suggest: c.Suggest}
}

// ChiefSays is the lines the chief has for you, the oldest first.
func (s *State) ChiefSays() []model.ChiefSays {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []model.ChiefSays
	for _, c := range s.hears.says {
		if c.SeenAt.IsZero() {
			out = append(out, sayView(c))
		}
	}
	return out
}

// AnswerSay takes text, your answer to line id of the chief's, which its desk is
// told as soon as it can be. The same answer twice is one; a line that is over
// takes none (ErrTaskBegun).
func (s *State) AnswerSay(id int64, text string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	c, ok := s.sayOf(id)
	switch {
	case ok && c.Answer == text:
		return nil
	case !ok || !c.SeenAt.IsZero():
		return refuse(ErrTaskBegun, "the chief doesn't ask that any more")
	}
	c.Answer, c.AnsweredAt, c.SeenAt = text, now, now
	b := newBatch()
	b.says = append(b.says, c)
	// You wrote to it, so it may go on writing to its agents by itself.
	if t, open := s.tasks[c.Task]; open {
		t.YoursAt = now
		b.tasks = append(b.tasks, t)
	}
	if err := s.commit(b, now); err != nil {
		s.settle(false, now)
		return fmt.Errorf("record your answer to the chief: %w", err)
	}
	if c.Task == "" {
		s.hears.yours = now
	}
	s.settle(true, now)
	return nil
}

// WriteOwnCard writes p on the card of the agent that has task id, as that agent:
// where it stands, its next step, what it needs from you and its decisions, and
// nothing else (ErrInvalid), scrubbed; and the task's steps. The lines you wrote
// stay, and their names are returned.
func (s *State) WriteOwnCard(id string, own model.OwnCardPatch, now time.Time) (model.Card, []string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	p := own.CardPatch
	switch {
	case p.Title != nil || p.Goal != nil || p.DoneWhen != nil || p.Links != nil:
		return model.Card{}, nil, refuse(ErrInvalid, "card writes where you stand, your next step, what you need, your decisions and your steps: the rest isn't yours to write")
	case !p.Writes() && own.Steps == nil:
		return model.Card{}, nil, refuse(ErrInvalid, "card needs a line to write: stands, next_step, needs, decisions or steps")
	}
	t, err := s.task(id)
	if err != nil && !isNotFound(err) {
		return model.Card{}, nil, err
	}
	if err != nil || t.AgentID == "" {
		return model.Card{}, nil, refuse(ErrNotFound, "attn doesn't see your session yet: try again in a moment")
	}
	a, err := s.followed(t.AgentID)
	if err != nil {
		return model.Card{}, nil, err
	}
	was, err := s.cardFields(t.AgentID)
	if err != nil {
		return model.Card{}, nil, err
	}
	mine, yours, err := splitYours(p, was, a.rec.Title)
	if err != nil {
		return model.Card{}, nil, err
	}
	b := newBatch()
	if own.Steps != nil {
		if t.Steps, err = s.taskSteps(*own.Steps); err != nil {
			return model.Card{}, nil, err
		}
		t.StepsAt = now
		b.tasks = append(b.tasks, t)
	}
	if mine.Writes() {
		var scrubbed int
		mine, scrubbed = s.scrubPatch(mine)
		if a.rec, err = writeCard(b, a.rec, was, model.AuthorAgent, writeNote{scrubbed: scrubbed}, mine, now); err != nil {
			return model.Card{}, nil, err
		}
	}
	if err := s.commit(b, now); err != nil {
		s.settle(false, now)
		return model.Card{}, nil, fmt.Errorf("save the card of %s: %w", t.AgentID, err)
	}
	if written, ok := b.agents[t.AgentID]; ok {
		a.rec = written
	}
	s.take(a)
	s.settle(!b.empty(), now)
	fields := make([]store.CardField, 0, len(was)+len(b.cardFields))
	for _, f := range b.cardFields {
		was[f.field.Name] = f.field
	}
	for _, f := range was {
		fields = append(fields, f)
	}
	c, err := cardOf(a.rec, fields, b.cardVersions, a.rec.CardSeen)
	return c, yours, err
}

// taskSteps is steps as attn keeps them, cleaned and scrubbed.
func (s *State) taskSteps(steps []model.TaskStep) ([]model.TaskStep, error) {
	if len(steps) > maxSteps {
		return nil, refuse(ErrInvalid, "steps are %d, and may be %d at most: a step is a part of the work, not every action", len(steps), maxSteps)
	}
	out := make([]model.TaskStep, 0, len(steps))
	for i, step := range steps {
		text, _ := s.scrub(textutil.Clean(step.Text, 0))
		switch n := utf8.RuneCountInString(text); {
		case n == 0:
			return nil, refuse(ErrInvalid, "step %d has no words", i+1)
		case n > maxStepRunes:
			return nil, refuse(ErrInvalid, "step %d is %d characters, and may be %d at most: a few words", i+1, n, maxStepRunes)
		case step.State != model.StepTodo && step.State != model.StepDoing && step.State != model.StepDone:
			return nil, refuse(ErrInvalid, "step %d's state is todo, doing or done, not %q", i+1, textutil.Clean(string(step.State), 40))
		}
		out = append(out, model.TaskStep{Text: text, State: step.State})
	}
	return out, nil
}

// maxSteps is how many steps a task shows, each of maxStepRunes at most.
const maxSteps, maxStepRunes = 10, 80

// TaskOf is the task whose agent acts as actor, which its attn mcp says it does
// (model.TaskActor); false for any other.
func TaskOf(actor string) (string, bool) {
	id, ok := strings.CutPrefix(actor, model.TaskActor)
	return id, ok && id != ""
}
