package store

import (
	"context"
	"time"
)

// What the chief hears from its agents, and what it says to them and to you.

// WakeRetention is how long a line attn typed into the desk is kept.
const WakeRetention = 30 * 24 * time.Hour

// Wake is a line attn typed into the chief's desk, by the operation that typed
// it: the hash of its prompt (model.PromptHash), what it told of which tasks,
// and whether a reply of the desk's waited unread then. TakenAt is when the desk took it, and OverAt when the turn it
// began was over, or the line was given up on; each zero until then.
type Wake struct {
	ID      string
	At      time.Time
	Text    string
	Hash    string
	News    []WakeNews
	Unread  bool
	TakenAt time.Time
	OverAt  time.Time
}

// WakeNews is what a wake told of one task: Kind is what the task is kept as
// told (Task's Told).
type WakeNews struct {
	// Task is "" where it told of none: of an answer, or of the week to go through.
	Task string `json:"task"`
	Kind string `json:"kind"`
	// Say is the line of the chief's whose answer it told, 0 for none.
	Say int64 `json:"say,omitempty"`
}

// DeskPrompt is when the desk last took a prompt, and in which run, by key; and
// Yours when it last took one of yours, in whichever run, zero for never.
type DeskPrompt struct {
	Run       string
	At, Yours time.Time
}

// TaskMessage is what the chief told a task's agent, by the operation that
// typed it, the hash of its prompt (model.PromptHash), and why it didn't arrive:
// "" while it is on its way and once it did.
type TaskMessage struct {
	ID     string
	TaskID string
	At     time.Time
	Text   string
	Hash   string
	Failed string
}

// ChiefSay is a line the chief has for you, as model.ChiefSays has it. SeenAt is
// when it was over, by your answer among others; zero while it is open. Answer is
// what you answered at AnsweredAt, and HeardAt when the desk was told; each zero
// until then.
type ChiefSay struct {
	ID         int64
	At         time.Time
	Text       string
	Task       string
	Why        string
	Choices    []string
	Suggest    int
	SeenAt     time.Time
	Answer     string
	AnsweredAt time.Time
	HeardAt    time.Time
}

// Hearing keeps what the chief hears and says.
type Hearing interface {
	// UntoldTasks returns the tasks that ended with nothing told of it to the
	// desk, in the order given, those the chief leaves alone left out.
	UntoldTasks(ctx context.Context) ([]Task, error)
	// OpenWakes returns the wakes not over, the oldest first.
	OpenWakes(ctx context.Context) ([]Wake, error)
	// WakeWith returns the newest wake of that text, its id, time and news;
	// ErrNotFound for none.
	WakeWith(ctx context.Context, text string) (Wake, error)
	// DeskPrompt returns the last prompt the desk took; ErrNotFound for none.
	DeskPrompt(ctx context.Context) (DeskPrompt, error)
	// ReviewedAt returns when the chief last went through what you typed in all your
	// sessions, or was told to; zero for never.
	ReviewedAt(ctx context.Context) (time.Time, error)
	// TaskMessages returns what the chief told task id's agent, the oldest
	// first.
	TaskMessages(ctx context.Context, id string) ([]TaskMessage, error)
	// MessagesSince counts what the chief told task id's agent after since.
	MessagesSince(ctx context.Context, id string, since time.Time) (int, error)
	// AttnTyped reports whether hash is that of a prompt attn typed for the
	// chief: a wake, or a message to a task's agent.
	AttnTyped(ctx context.Context, hash string) (bool, error)
	// OpenSays returns the lines the chief has for you, the oldest first, those
	// you answered that the desk hasn't heard among them.
	OpenSays(ctx context.Context) ([]ChiefSay, error)
	// Say returns line id; ErrNotFound for none.
	Say(ctx context.Context, id int64) (ChiefSay, error)
	// SaysAnswered returns the lines about task that you answered, oldest first.
	SaysAnswered(ctx context.Context, task string) ([]ChiefSay, error)
	// LastSay returns the id of the newest line of all, 0 for none.
	LastSay(ctx context.Context) (int64, error)
	// SaysSince counts the lines said at or after since.
	SaysSince(ctx context.Context, since time.Time) (int, error)
}
