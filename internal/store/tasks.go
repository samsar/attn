package store

import (
	"context"
	"time"

	"github.com/samsar/attn/internal/model"
)

// TaskRequest is a turn of the chief's desk that gave a task: the desk's
// conversation and the prompt of yours it was answering (Ref), your words as
// attn could read them, and when you asked.
type TaskRequest struct {
	ID   string
	Ref  string
	Text string
	At   time.Time
}

// Task is a task's row: its request and place among every task, what the
// chief gave, the hash a repeat is known by, the run and conversation attn
// starts for it, its agent ("" until attn sees that run), and how far it came.
// Brief and Prompt, the whole first message its agent gets, are written once
// and read only by TaskText.
type Task struct {
	ID        string
	RequestID string
	Position  int64
	Title     string
	Goal      string
	DoneWhen  string
	Folder    string
	Harness   string
	Model     string
	After     string
	Brief     string
	Prompt    string
	Hash      string
	RunID     string
	SessionID string
	AgentID   string
	Phase     model.TaskPhase
	Ended     model.TaskEnd
	Why       string
	Outcome   string
	CreatedAt time.Time
	StartedAt time.Time
	EndedAt   time.Time
	// Told is what the desk was last told of it, a kind of news of the
	// state's, "" for nothing yet, and ToldAt when; Quiet says the chief
	// leaves it alone, and is told nothing. YoursAt is when you last prompted
	// its agent yourself, zero for never.
	Told    string
	ToldAt  time.Time
	Quiet   bool
	YoursAt time.Time
	// Steps are its agent's, last written at StepsAt; Checked and Unchecked are
	// what the chief checked before it ended it, and what nobody did.
	Steps              []model.TaskStep
	StepsAt            time.Time
	Checked, Unchecked string
}

// Tasks keeps the chief's tasks. They are never pruned.
type Tasks interface {
	// OpenTasks returns every task that hasn't ended, in the order given.
	OpenTasks(ctx context.Context) ([]Task, error)
	// TaskAgents maps every agent that has a task to it, its newest.
	TaskAgents(ctx context.Context) (map[string]string, error)
	// Task returns task id, and TaskOfRun the one attn starts run for;
	// ErrNotFound for none.
	Task(ctx context.Context, id string) (Task, error)
	TaskOfRun(ctx context.Context, run string) (Task, error)
	// TaskText returns task id's brief and its agent's whole first message.
	TaskText(ctx context.Context, id string) (brief, prompt string, err error)
	// TaskRequest returns request id; ErrNotFound for none.
	TaskRequest(ctx context.Context, id string) (TaskRequest, error)
	// TaskRequests returns the requests, the newest first: every one with an
	// open task, and the newest of the rest until there are most of them all
	// told; and their tasks, by request, each in the order given.
	TaskRequests(ctx context.Context, most int) ([]TaskRequest, map[string][]Task, error)
	// TaskCounts counts the tasks given at or after since, and returns the
	// place of the newest of all, 0 for none.
	TaskCounts(ctx context.Context, since time.Time) (given int, last int64, err error)
}
