package state

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

// The chief's tasks: what you asked it for, each with the one agent that owns
// it. A task is recorded first, then started by the API's one loop (RunTasks):
// at once, or once there is a place for it and the task it comes after is
// done. Its run's id and its conversation's are made from its own id, so a
// start tried again, by this daemon or the next, is the same start. The agent
// attn sees in that run is the task's, in the same write; from then on the
// task follows it: done as you mark it done, started again as you bring it
// back.

// tasksShown is how many requests Tasks lists, but for those with an open
// task, which it lists whatever their number.
const tasksShown = 20

// Kinds of refusal of a task, each wrapped in a *Refusal, besides ErrInvalid,
// ErrNotFound and ErrKeyReused.
var (
	// ErrChiefOff refuses a task while config.yaml says chief: off.
	ErrChiefOff = errors.New("the chief is off")
	// ErrTasksToday refuses a task past the day's.
	ErrTasksToday = errors.New("past the day's tasks")
	// ErrTaskBegun refuses calling off a task that isn't queued.
	ErrTaskBegun = errors.New("the task isn't queued")
)

// NewTask is a task as the chief gave it, its words cleaned: with its harness,
// its agent's whole first message, your words it answers, and the turn of the
// desk that gave it.
type NewTask struct {
	model.StartTask
	Prompt string
	Asked  string
	From   FromDesk
	// Request is the request it goes on with, where a line of attn's woke the
	// desk (WokenBy); "" for one of its turn's own.
	Request string
}

// TaskStart is a task whose agent is to be started now: as run Run, in Folder,
// its conversation under Session. Again means that a start of it was recorded
// before and never reported: attn's tmux may have its run, or have had it.
type TaskStart struct {
	ID, Run, Session       string
	Harness, Folder, Model string
	Again                  bool
}

// TaskID is the id of the task given under key.
func TaskID(key string) string { return madeID("t-", "attn/task/v1", key) }

// madeID is prefix and an id derived from of, a kind's own.
func madeID(prefix, kind, of string) string {
	sum := sha256.Sum256([]byte(kind + "\x00" + of))
	return prefix + hex.EncodeToString(sum[:6])
}

// taskRun is the run attn starts for task id, and taskSession the conversation
// it begins there, shaped as the UUID Claude takes.
func taskRun(id string) string { return RunID("task:" + id) }

func taskSession(id string) string {
	sum := sha256.Sum256([]byte("attn/task-session/v1\x00" + id))
	b := sum[:16]
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// taskHash is what a repeat of req is known by.
func taskHash(req model.StartTask) (string, error) {
	b, err := json.Marshal(req)
	if err != nil {
		return "", fmt.Errorf("encode a task: %w", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16]), nil
}

// requestFor is the request n's task belongs to: one a prompt of yours the
// desk was answering, or a turn of its where attn couldn't read the prompt;
// where it knows neither, the task's own.
func requestFor(n NewTask, id string, now time.Time) store.TaskRequest {
	if n.Request != "" {
		return store.TaskRequest{ID: n.Request, At: stamp(now)} // on record already
	}
	r := store.TaskRequest{Ref: n.From.Ref, Text: n.Asked, At: stamp(now)}
	conversation, _, _ := strings.Cut(n.From.Ref, "#")
	of := id
	for _, began := range []time.Time{n.From.Prompt, n.From.Turn} {
		if conversation != "" && !began.IsZero() {
			r.At = stamp(began)
			of = conversation + "@" + r.At.UTC().Format(time.RFC3339Nano)
			break
		}
	}
	r.ID = madeID("q-", "attn/task-request/v1", of)
	return r
}

// loadTasks reads the open tasks, and which agent has which. Callers own s.
func (s *State) loadTasks(ctx context.Context) error {
	open, err := s.store.OpenTasks(ctx)
	if err != nil {
		return err
	}
	for _, t := range open {
		s.tasks[t.ID] = t
	}
	if s.taskOf, err = s.store.TaskAgents(ctx); err != nil {
		return err
	}
	return nil
}

// chiefSetting is config.yaml's chief: setting now.
func (s *State) chiefSetting() model.ChiefSetting {
	if s.opts.ChiefSetting == nil {
		return model.ChiefSetting{}
	}
	return s.opts.ChiefSetting()
}

// StartTask records n, given under key, and returns its id: it starts now, or
// waits its turn (TasksDue). One given already, under this key or word for
// word in the same request and still open, is that one (true).
func (s *State) StartTask(n NewTask, key string, now time.Time) (string, bool, error) {
	hash, err := taskHash(n.StartTask)
	if err != nil {
		return "", false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	id := TaskID(key)
	switch was, err := s.task(id); {
	case err == nil && was.Hash != hash:
		return "", false, refuse(ErrKeyReused, "%q was used for another task", key)
	case err == nil:
		return id, true, nil
	case !isNotFound(err):
		return "", false, err
	}
	request := requestFor(n, id, now)
	for _, t := range s.tasks {
		if t.RequestID == request.ID && t.Hash == hash {
			return t.ID, true, nil
		}
	}
	last, err := s.taskRoom(n, now)
	if err != nil {
		return "", false, err
	}
	b := newBatch()
	b.taskRequests = append(b.taskRequests, request)
	b.tasks = append(b.tasks, store.Task{
		ID: id, RequestID: request.ID, Position: last + 1, Title: n.Title, Goal: n.Goal, DoneWhen: n.DoneWhen, Folder: n.Folder,
		Harness: n.Harness, Model: n.Model, After: n.After, Brief: n.Brief, Prompt: n.Prompt, Hash: hash,
		RunID: taskRun(id), SessionID: taskSession(id), Phase: model.TaskQueued, CreatedAt: now,
	})
	err = s.promote(b)
	if err == nil {
		err = s.commit(b, now)
	}
	if err != nil {
		s.settle(false, now)
		return "", false, fmt.Errorf("record the task: %w", err)
	}
	s.settle(true, now)
	return id, false, nil
}

// taskRoom refuses n where the chief is off, gave as many tasks today as it
// may, or names a task to come after that attn doesn't know. It returns the
// place of the last task given. Callers hold mu.
func (s *State) taskRoom(n NewTask, now time.Time) (int64, error) {
	set := s.chiefSetting()
	if set.Off {
		return 0, refuse(ErrChiefOff, "config.yaml says chief: off, so attn starts no agent for the chief until the person takes it out")
	}
	if n.After != "" {
		if _, err := s.task(n.After); isNotFound(err) {
			return 0, refuse(ErrInvalid, "after: there is no task %s: tasks lists them by id", n.After)
		} else if err != nil {
			return 0, err
		}
	}
	ctx, cancel := storeCtx()
	defer cancel()
	given, last, err := s.store.TaskCounts(ctx, midnight(now))
	switch {
	case err != nil:
		return 0, err
	case given >= set.MostADay():
		return 0, refuse(ErrTasksToday, "the chief gave %d today, the most config.yaml lets it (chief: starts_a_day: %d): the person can raise it, or start this agent themselves",
			given, set.MostADay())
	}
	return last, nil
}

// task returns task id as it is now: an open one from memory, one that ended
// from attn.db. Callers hold mu.
func (s *State) task(id string) (store.Task, error) {
	if t, ok := s.tasks[id]; ok {
		return t, nil
	}
	ctx, cancel := storeCtx()
	defer cancel()
	return s.store.Task(ctx, id)
}

// taskIn is task id as b leaves it. Callers hold mu.
func (s *State) taskIn(b *batch, id string) (store.Task, error) {
	for _, t := range slices.Backward(b.tasks) {
		if t.ID == id {
			return t, nil
		}
	}
	return s.task(id)
}

// openIn is the open tasks of phase as b leaves them, in the order given.
// Callers hold mu.
func (s *State) openIn(b *batch, phase model.TaskPhase) []store.Task {
	now := maps.Clone(s.tasks)
	for _, t := range b.tasks {
		now[t.ID] = t
	}
	var out []store.Task
	for _, t := range now {
		if t.Phase == phase {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b store.Task) int { return cmp.Compare(a.Position, b.Position) })
	return out
}

// promote has b start the queued tasks that may start now, in the order given:
// each whose task before it is done, while there is a place. One that waits for
// another task, or is held, holds up none behind it. Callers hold mu.
func (s *State) promote(b *batch) error {
	set := s.chiefSetting()
	if set.Off {
		return nil
	}
	queued := s.openIn(b, model.TaskQueued)
	if len(queued) == 0 {
		return nil
	}
	free := set.MostAgents() - s.atWork(b)
	for _, t := range queued {
		if free <= 0 {
			return nil
		}
		if t.After != "" {
			before, err := s.taskIn(b, t.After)
			if err != nil {
				return err
			}
			if before.Ended != model.TaskDone {
				continue
			}
		}
		t.Phase = model.TaskStarting
		b.tasks = append(b.tasks, t)
		free--
	}
	return nil
}

// atWork counts the chief's agents at work, as b leaves its tasks: one for
// each task starting, and each agent of a task whose process runs or that attn
// brings back, whatever became of the task. A run attn's tmux had and attn
// hasn't judged yet counts, as its agent may be about to be resumed. Callers
// hold mu.
func (s *State) atWork(b *batch) int {
	at := map[string]bool{}
	for id, a := range s.agents {
		if s.taskOf[id] != "" && (a.run != "" || s.comesBack(id)) {
			at[id] = true
		}
	}
	for _, h := range s.hosted {
		if s.taskOf[h.AgentID] != "" {
			at[h.AgentID] = true
		}
	}
	return len(s.openIn(b, model.TaskStarting)) + len(at)
}

// TasksDue has the queued tasks that may start now start, and returns every
// task whose agent is to be started, in the order given: those, and one that
// a start never reported on, this daemon's or the last one's. One whose run
// started waits for attn to see its agent, and isn't among them.
func (s *State) TasksDue(now time.Time) []TaskStart {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.tasks) == 0 {
		return nil
	}
	now = stamp(now)
	b := newBatch()
	err := s.promote(b)
	if err == nil && len(b.tasks) > 0 {
		err = s.commit(b, now)
		s.settle(err == nil, now)
	}
	if err != nil {
		s.log.Error("can't start the tasks that wait; trying again at the next look", "err", err)
	}
	var due []TaskStart
	for _, t := range s.openIn(newBatch(), model.TaskStarting) {
		h, live := s.hosted[t.RunID]
		if h.Server != "" || h.AgentID != "" {
			continue
		}
		due = append(due, TaskStart{ID: t.ID, Run: t.RunID, Session: t.SessionID, Harness: t.Harness, Folder: t.Folder, Model: t.Model, Again: live})
	}
	return due
}

// TasksWait is signalled when a task changes, so that whatever waits for it
// may start.
func (s *State) TasksWait() <-chan struct{} { return s.taskDue }

// TaskPrompt is task id's agent's whole first message.
func (s *State) TaskPrompt(id string) (string, error) {
	ctx, cancel := storeCtx()
	defer cancel()
	_, prompt, err := s.store.TaskText(ctx, id)
	return prompt, err
}

// FirstMessage is what a new run of agent's is told first where it begins
// conversation session afresh: the message of the task it was started for, in
// that conversation, which never got it; "" for any other agent.
func (s *State) FirstMessage(agent, session string) (string, error) {
	s.mu.RLock()
	id := s.taskOf[agent]
	s.mu.RUnlock()
	if id == "" || session != taskSession(id) {
		return "", nil
	}
	return s.TaskPrompt(id)
}

// TaskFailed ends task id, whose agent didn't start, for why. One whose agent
// attn sees after all goes on (giveAgent).
func (s *State) TaskFailed(id, why string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	t, ok := s.tasks[id]
	if !ok || t.Phase != model.TaskStarting {
		return
	}
	b := newBatch()
	b.tasks = append(b.tasks, failedTask(t, why, now))
	if err := s.commit(b, now); err != nil {
		s.log.Error("record that a task didn't start", "task", id, "err", err)
		s.settle(false, now)
		return
	}
	s.settle(true, now)
}

func failedTask(t store.Task, why string, now time.Time) store.Task {
	t.Phase, t.Ended, t.Why, t.EndedAt = model.TaskEnded, model.TaskFailed, why, now
	return t
}

// CancelTask calls off task id, which must be queued. One called off already is
// answered as it is.
func (s *State) CancelTask(id string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cancelTask(id, nil, stamp(now))
}

// cancelTask is CancelTask, or, with ending, the chief's own. Callers hold mu.
func (s *State) cancelTask(id string, ending *taskEnding, now time.Time) error {
	t, err := s.task(id)
	switch {
	case isNotFound(err):
		return refuse(ErrNotFound, "no task %s", id)
	case err != nil:
		return err
	case t.Ended == model.TaskCanceled:
		return nil
	case t.Phase == model.TaskEnded:
		return refuse(ErrTaskBegun, "it has ended already")
	case t.Phase != model.TaskQueued:
		return refuse(ErrTaskBegun, "it has an agent, or one is starting: mark that done or drop it instead")
	}
	t.Phase, t.Ended, t.EndedAt = model.TaskEnded, model.TaskCanceled, now
	t = ending.on(t, now)
	b := newBatch()
	b.tasks = append(b.tasks, t)
	if err := s.commit(b, now); err != nil {
		s.settle(false, now)
		return fmt.Errorf("call off task %s: %w", id, err)
	}
	s.settle(true, now)
	return nil
}

// tasksMoved adds to b what it does to the tasks: a run started for one whose
// agent it names has that agent take the task; one that ended before any was
// seen fails it; and a task ends, or goes on, with its agent's intent. Callers
// hold mu.
func (s *State) tasksMoved(b *batch, now time.Time) error {
	for _, h := range b.hosted {
		switch {
		case h.AgentID != "" && s.hosted[h.RunID].AgentID != h.AgentID:
			if err := s.giveAgent(b, h, now); err != nil {
				return err
			}
		case h.AgentID == "" && h.State != store.HostedLive:
			for _, t := range s.openIn(b, model.TaskStarting) {
				if t.RunID == h.RunID {
					b.tasks = append(b.tasks, failedTask(t, whyNoAgent(t, h), now))
				}
			}
		}
	}
	for _, id := range b.intents {
		task, ok := s.taskOf[id]
		if !ok {
			continue
		}
		t, err := s.taskIn(b, task)
		if err != nil {
			return err
		}
		if next, moved := follows(t, b.agents[id].Intent.Kind, now); moved {
			b.tasks = append(b.tasks, b.ending.on(next, now))
		}
	}
	return nil
}

// giveAgent writes to b that h's agent, which attn sees now, has the task h was
// started for, if any, and its card's title, goal and done-when as the chief
// gave them, but for what you wrote there. Callers hold mu.
func (s *State) giveAgent(b *batch, h store.Hosted, now time.Time) error {
	ctx, cancel := storeCtx()
	defer cancel()
	t, err := s.store.TaskOfRun(ctx, h.RunID)
	if isNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if t, err = s.taskIn(b, t.ID); err != nil || t.AgentID != "" {
		return err
	}
	rec, ok := b.agents[h.AgentID]
	if !ok {
		a, err := s.followed(h.AgentID)
		if err != nil {
			return err
		}
		rec = a.rec
	}
	was, err := s.cardFields(rec.ID)
	if err != nil {
		return err
	}
	unwritten := func(name, value string) *string {
		if f, ok := was[name]; value == "" || ok && f.By == model.AuthorYou && !emptyValue(f.Value) {
			return nil
		}
		return &value
	}
	p := model.CardPatch{Title: unwritten(model.FieldTitle, t.Title), Goal: unwritten(model.FieldGoal, t.Goal), DoneWhen: unwritten(model.FieldDoneWhen, t.DoneWhen)}
	if rec, err = writeCard(b, rec, was, model.AuthorChief, writeNote{}, p, now); err != nil {
		return err
	}
	t.AgentID, t.Phase, t.Ended, t.Why, t.StartedAt, t.EndedAt = rec.ID, model.TaskStarted, "", "", now, time.Time{}
	t, _ = follows(t, rec.Intent.Kind, now)
	b.tasks = append(b.tasks, t)
	return nil
}

// follows is t, which has an agent, as that agent's intent has it: ended as it
// is done or dropped, else started. It reports whether that moved t.
func follows(t store.Task, intent model.Intent, now time.Time) (store.Task, bool) {
	var ended model.TaskEnd
	switch intent { //nolint:exhaustive // every other intent is an agent still at it
	case model.IntentDone:
		ended = model.TaskDone
	case model.IntentDropped:
		ended = model.TaskDropped
	}
	if t.Ended == ended && (t.Phase == model.TaskEnded) == (ended != "") {
		return t, false
	}
	// What came of it is of an end it no longer has.
	t.Phase, t.Ended, t.EndedAt, t.Outcome = model.TaskStarted, ended, time.Time{}, ""
	if ended != "" {
		t.Phase, t.EndedAt = model.TaskEnded, now
	}
	return t, true
}

// whyNoAgent is why t failed, whose run h ended before attn saw an agent in it.
func whyNoAgent(t store.Task, h store.Hosted) string {
	w := model.HarnessWordsOf(t.Harness)
	if h.State == store.HostedLost {
		return "attn's tmux stopped as " + w.Word + " started"
	}
	return w.Word + " exited as it started"
}

// keepTasks takes in the tasks b wrote. Callers hold mu.
func (s *State) keepTasks(b *batch) {
	if len(b.tasks) == 0 {
		return
	}
	for _, t := range b.tasks {
		t.Brief, t.Prompt = "", ""
		if t.Phase == model.TaskEnded {
			delete(s.tasks, t.ID)
		} else {
			s.tasks[t.ID] = t
		}
		if t.AgentID != "" {
			s.taskOf[t.AgentID] = t.ID
		}
	}
	close(s.taskChanged)
	s.taskChanged = make(chan struct{})
	signal(s.taskDue)
}

// moveTasks gives agent from's task to into, which it merged into, as attn.db
// does. Callers hold mu.
func (s *State) moveTasks(from, into string) {
	id, ok := s.taskOf[from]
	if !ok {
		return
	}
	delete(s.taskOf, from)
	s.taskOf[into] = id
	if t, open := s.tasks[id]; open {
		t.AgentID = into
		s.tasks[id] = t
	}
}

// startsForTask reports whether r is recorded as started for a task and
// nothing says that it was: a daemon stopped between recording the run and
// hearing of it, or its start is still to come. RunTasks looks for it, and
// starts it again under its id. Callers hold mu.
func (s *State) startsForTask(r store.Hosted) bool {
	if r.Server != "" || r.AgentID != "" {
		return false
	}
	for _, t := range s.tasks {
		if t.RunID == r.RunID {
			return t.Phase == model.TaskStarting
		}
	}
	return false
}
