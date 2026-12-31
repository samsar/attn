package state

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

// The chief's tasks as clients see them: each with its agent as the board
// shows it and its card's lines, or what it waits for.

// Tasks is what you asked the chief for, the newest first: every request with
// an open task, and the latest of the rest.
func (s *State) Tasks(now time.Time) (model.Tasks, error) {
	out := model.Tasks{Seq: s.Seq(), Requests: []model.TaskRequest{}}
	ctx, cancel := storeCtx()
	defer cancel()
	requests, of, err := s.store.TaskRequests(ctx, tasksShown)
	if err != nil {
		return model.Tasks{}, err
	}
	if out.Limits, err = s.taskLimits(ctx, now); err != nil {
		return model.Tasks{}, err
	}
	var all []store.Task
	for _, r := range requests {
		all = append(all, of[r.ID]...)
	}
	views, err := s.taskViews(ctx, all)
	if err != nil {
		return model.Tasks{}, err
	}
	for _, r := range requests {
		n := len(of[r.ID])
		out.Requests = append(out.Requests, model.TaskRequest{ID: r.ID, Text: r.Text, At: r.At, Tasks: views[:n:n]})
		views = views[n:]
	}
	return out, nil
}

// Task is task id, with the request it belongs to and what its agent was told.
func (s *State) Task(id string) (model.TaskDetail, error) {
	ctx, cancel := storeCtx()
	defer cancel()
	t, err := s.store.Task(ctx, id)
	if isNotFound(err) {
		return model.TaskDetail{}, refuse(ErrNotFound, "no task %s", id)
	}
	if err != nil {
		return model.TaskDetail{}, err
	}
	views, err := s.taskViews(ctx, []store.Task{t})
	if err != nil {
		return model.TaskDetail{}, err
	}
	r, err := s.store.TaskRequest(ctx, t.RequestID)
	if err != nil {
		return model.TaskDetail{}, err
	}
	out := model.TaskDetail{Task: views[0], Request: model.TaskRequest{ID: r.ID, Text: r.Text, At: r.At, Tasks: []model.Task{}}, Messages: []model.TaskMessage{}}
	if out.Brief, out.Prompt, err = s.store.TaskText(ctx, id); err != nil {
		return model.TaskDetail{}, err
	}
	sent, err := s.store.TaskMessages(ctx, id)
	if err != nil {
		return model.TaskDetail{}, err
	}
	for _, m := range sent {
		out.Messages = append(out.Messages, model.TaskMessage{At: m.At, Text: m.Text, Failed: m.Failed})
	}
	return out, nil
}

// WaitTask returns task id once it isn't starting any more, or as it is when
// ctx ends first.
func (s *State) WaitTask(ctx context.Context, id string) (model.Task, error) {
	for {
		s.mu.RLock()
		changed := s.taskChanged
		starting := s.tasks[id].Phase == model.TaskStarting
		s.mu.RUnlock()
		if starting {
			select {
			case <-changed:
				continue
			case <-ctx.Done():
			}
		}
		d, err := s.Task(id)
		return d.Task, err
	}
}

// OpenTasks is the tasks that haven't ended, in the order given.
func (s *State) OpenTasks() ([]model.Task, error) {
	ctx, cancel := storeCtx()
	defer cancel()
	open, err := s.store.OpenTasks(ctx)
	if err != nil {
		return nil, err
	}
	return s.taskViews(ctx, open)
}

// taskLimits is how many of the chief's agents are at work and how many tasks
// it gave today, with the most of each.
func (s *State) taskLimits(ctx context.Context, now time.Time) (model.TaskLimits, error) {
	today, _, err := s.store.TaskCounts(ctx, midnight(now))
	if err != nil {
		return model.TaskLimits{}, err
	}
	set := s.chiefSetting()
	s.mu.RLock()
	defer s.mu.RUnlock()
	return model.TaskLimits{Agents: s.atWork(newBatch()), MaxAgents: set.MostAgents(), Today: today, MaxADay: set.MostADay()}, nil
}

// taskViews is tasks as clients see them. Callers must not hold mu.
func (s *State) taskViews(ctx context.Context, tasks []store.Task) ([]model.Task, error) {
	byID := make(map[string]store.Task, len(tasks))
	var ids []string
	for _, t := range tasks {
		byID[t.ID] = t
		if t.AgentID != "" {
			ids = append(ids, t.AgentID)
		}
	}
	cards, err := s.store.CardFieldsOf(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]model.Task, 0, len(tasks))
	for _, t := range tasks {
		v := model.Task{
			ID: t.ID, Title: t.Title, DoneWhen: t.DoneWhen, Folder: t.Folder, Harness: t.Harness, Model: t.Model, After: t.After,
			Phase: t.Phase, Ended: t.Ended, Why: t.Why, Outcome: t.Outcome, CreatedAt: t.CreatedAt, StartedAt: t.StartedAt, EndedAt: t.EndedAt, Quiet: t.Quiet,
			Steps: t.Steps, WroteAt: t.StepsAt, Checked: t.Checked, Unchecked: t.Unchecked,
		}
		if t.Phase == model.TaskQueued {
			if v.Waits, v.Held, err = s.taskWaits(ctx, t, byID); err != nil {
				return nil, err
			}
		}
		if t.Phase == model.TaskStarting {
			s.mu.RLock()
			if h := s.hosted[t.RunID]; h.Server != "" {
				v.RunID, v.StartedAt = t.RunID, h.CreatedAt
			}
			s.mu.RUnlock()
		}
		a, ok, err := s.taskAgent(t)
		if err != nil {
			return nil, err
		}
		if ok {
			v.Agent = &a
		}
		for _, f := range cards[t.AgentID] {
			if f.By == model.AuthorAgent && f.At.After(v.WroteAt) {
				v.WroteAt = f.At
			}
			switch f.Name {
			case model.FieldStands:
				v.Stands = f.Value
			case model.FieldNextStep:
				v.NextStep = f.Value
			case model.FieldNeeds:
				v.Needs = f.Value
			}
		}
		out = append(out, v)
	}
	return out, nil
}

// taskAgent is t's agent as the board shows it, and whether there is one: a
// task has none before it started, and once attn no longer knows it.
func (s *State) taskAgent(t store.Task) (model.Agent, bool, error) {
	if t.AgentID == "" {
		return model.Agent{}, false, nil
	}
	a, err := s.readAgent(t.AgentID)
	if errors.Is(err, ErrNotFound) {
		return model.Agent{}, false, nil
	}
	if err != nil {
		return model.Agent{}, false, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.view(a), true, nil
}

// taskWaits is what t, a queued task, waits for, in words that follow its
// title, and whether it is held: the task before it ended without being done.
// The tasks at hand are looked in before attn.db is.
func (s *State) taskWaits(ctx context.Context, t store.Task, at map[string]store.Task) (string, bool, error) {
	if t.After != "" {
		before, ok := at[t.After]
		if !ok {
			var err error
			if before, err = s.store.Task(ctx, t.After); err != nil {
				return "", false, err
			}
		}
		switch before.Ended {
		case "":
			return "after " + before.Title, false, nil
		case model.TaskDropped:
			return "after " + before.Title + ", which was dropped", true, nil
		case model.TaskCanceled:
			return "after " + before.Title + ", which was called off", true, nil
		case model.TaskFailed:
			return "after " + before.Title + ", which didn't start", true, nil
		case model.TaskDone:
		}
	}
	set := s.chiefSetting()
	if set.Off {
		return "while config.yaml says chief: off", false, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	n, most := s.atWork(newBatch()), set.MostAgents()
	if most == 1 {
		return fmt.Sprintf("a place: %d of 1 agent is at work", n), false, nil
	}
	return fmt.Sprintf("a place: %d of %d agents are at work", n, most), false, nil
}
