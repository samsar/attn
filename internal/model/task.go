package model

import "time"

// A task is one thing you asked the chief of staff for and the one agent
// that owns it. The chief starts it (POST /v1/tasks); attn starts its agent,
// or keeps it queued until there is a place for it. What the agent does is on
// its card: a task has no status of its own that could disagree with it.

// TaskPhase is how far a task has come. Once started, where it stands is its
// agent's state.
type TaskPhase string

const (
	// TaskQueued: no agent yet; Waits says what for.
	TaskQueued TaskPhase = "queued"
	// TaskStarting: recorded, its agent asked for and not on the board yet.
	TaskStarting TaskPhase = "starting"
	// TaskStarted: Agent has it.
	TaskStarted TaskPhase = "started"
	// TaskEnded: Ended says how. One whose agent you bring back is started
	// again.
	TaskEnded TaskPhase = "ended"
)

// TaskEnd is how a task ended.
type TaskEnd string

const (
	// TaskDone and TaskDropped: its agent was marked so.
	TaskDone    TaskEnd = "done"
	TaskDropped TaskEnd = "dropped"
	// TaskCanceled: called off before it had an agent.
	TaskCanceled TaskEnd = "canceled"
	// TaskFailed: its agent didn't start; Why says why.
	TaskFailed TaskEnd = "failed"
)

// Task is a task as the chief gave it and as it is now.
type Task struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// DoneWhen is what the agent can check itself against.
	DoneWhen string `json:"done_when"`
	Folder   string `json:"folder"`
	Harness  string `json:"harness"`
	// Model is the one the task names, "" for the harness's default.
	Model string `json:"model,omitempty"`
	// After is the task that must be done before this one starts.
	After string    `json:"after,omitempty"`
	Phase TaskPhase `json:"phase"`
	// Waits is what a queued task waits for, in words that follow its title:
	// "after rotate the deploy keys", "a place: 5 of 5 agents are at work".
	Waits string `json:"waits,omitempty"`
	// Held: it is queued and won't start by itself, as the task before it ended
	// without being done. It waits on the chief, or on you to call it off.
	Held  bool    `json:"held,omitempty"`
	Ended TaskEnd `json:"ended,omitempty"`
	// Why is why it failed, in words.
	Why string `json:"why,omitempty"`
	// Outcome is what came of it, a line of the chief's.
	Outcome string `json:"outcome,omitempty"`
	// Quiet: the chief leaves it alone, as you told it to, and attn tells the
	// chief nothing of it.
	Quiet     bool      `json:"quiet,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	// StartedAt is when its agent started, or, while it is starting, its run.
	StartedAt time.Time `json:"started_at,omitzero"`
	EndedAt   time.Time `json:"ended_at,omitzero"`
	// RunID is the run attn's tmux hosts for a starting task, which attn attach
	// opens before its agent is on the board.
	RunID string `json:"run_id,omitempty"`
	// Agent is the agent that has it, as the board shows it, off the board
	// too; absent before it started, and once attn no longer knows it.
	Agent *Agent `json:"agent,omitempty"`
	// Stands, NextStep and Needs are its agent's card's lines.
	Stands   string `json:"stands,omitempty"`
	NextStep string `json:"next_step,omitempty"`
	Needs    string `json:"needs,omitempty"`
	// Steps are the parts of the work as its agent keeps them, and WroteAt when
	// it last wrote any of these lines.
	Steps   []TaskStep `json:"steps,omitempty"`
	WroteAt time.Time  `json:"wrote_at,omitzero"`
	// Checked and Unchecked are what the chief checked before it ended it, and
	// what nobody did.
	Checked   string `json:"checked,omitempty"`
	Unchecked string `json:"unchecked,omitempty"`
}

// TaskStep is a part of a task's work, a few words, and how far it is.
type TaskStep struct {
	Text  string    `json:"text"`
	State StepState `json:"state"`
}

// StepState is how far a step is.
type StepState string

const (
	StepTodo  StepState = "todo"
	StepDoing StepState = "doing"
	StepDone  StepState = "done"
)

// StepsDone is how many of t's steps are done.
func (t Task) StepsDone() int {
	n := 0
	for _, s := range t.Steps {
		if s.State == StepDone {
			n++
		}
	}
	return n
}

// UnseenAfter is how long a started run may go without its agent showing before
// attn says that it waits at something: a harness lists itself within seconds.
const UnseenAfter = time.Minute

// Unseen says, in words, that t's run started a while ago and its agent hasn't
// shown, and what opens it; "" while it may still be coming.
func (t Task) Unseen(now time.Time) string {
	if t.Phase != TaskStarting || t.RunID == "" || now.Sub(t.StartedAt) < UnseenAfter {
		return ""
	}
	return HarnessWord(t.Harness) + " waits at something before it opens, a sign-in say: attn attach " + t.RunID + " shows it"
}

// TaskRequest is what you asked for, in your words, cut to fit, and the tasks
// it became, in the order the chief gave them. Text is "" where attn couldn't
// read the message.
type TaskRequest struct {
	ID    string    `json:"id"`
	Text  string    `json:"text"`
	At    time.Time `json:"at"`
	Tasks []Task    `json:"tasks"`
}

// Tasks is GET /v1/tasks: your requests, the newest first, every one with an
// open task and the latest of the rest.
type Tasks struct {
	Seq      uint64        `json:"seq"`
	Requests []TaskRequest `json:"requests"`
	Limits   TaskLimits    `json:"limits"`
}

// TaskLimits is how many of the chief's agents are at work and how many tasks
// it gave today, each with the most config.yaml allows.
type TaskLimits struct {
	Agents    int `json:"agents"`
	MaxAgents int `json:"max_agents"`
	Today     int `json:"today"`
	MaxADay   int `json:"max_a_day"`
}

// TaskDetail is GET /v1/tasks/{id}: a task, the request it belongs to, and
// what its agent was told.
type TaskDetail struct {
	Task    Task        `json:"task"`
	Request TaskRequest `json:"request"` // without its tasks
	// Brief is the chief's text, and Prompt the whole first message, attn's
	// words around it.
	Brief  string `json:"brief"`
	Prompt string `json:"prompt"`
	// Messages are what the chief sent the agent since, the oldest first.
	Messages []TaskMessage `json:"messages"`
}

// TaskMessage is one message from the chief to a task's agent.
type TaskMessage struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
	// Failed is why the agent didn't take it, "" where it did.
	Failed string `json:"failed,omitempty"`
}

// TaskRecord is GET /v1/tasks/{id}/record: what you said about a task since it began,
// the oldest first, cut to fit, with how many older ones it leaves out; and how many
// messages the chief sent its agent.
type TaskRecord struct {
	Said     []PersonSaid `json:"said"`
	Older    int          `json:"older,omitempty"`
	Messages int          `json:"messages"`
}

// PersonSaid is something you said about a task: to its agent, or, where Asked is
// what the chief asked you, to the chief.
type PersonSaid struct {
	At    time.Time `json:"at"`
	Text  string    `json:"text"`
	Asked string    `json:"asked,omitempty"`
	// Picked means Text is one of the answers the chief offered, in its words.
	Picked bool `json:"picked,omitempty"`
}

// StartTask is POST /v1/tasks, which only the chief may send. Elsewhere is
// text from outside, a ticket or a page, that the agent is told to take as
// data.
type StartTask struct {
	Title     string          `json:"title"`
	Folder    string          `json:"folder"`
	Brief     string          `json:"brief"`
	DoneWhen  string          `json:"done_when"`
	Goal      string          `json:"goal,omitempty"`
	Harness   string          `json:"harness,omitempty"`
	Model     string          `json:"model,omitempty"`
	After     string          `json:"after,omitempty"`
	Elsewhere []TaskElsewhere `json:"elsewhere,omitempty"`
}

// TaskElsewhere is text from outside, and where it came from.
type TaskElsewhere struct {
	Source string `json:"source"`
	Text   string `json:"text"`
}

// TaskActor begins who an attn mcp acts for where that is the agent of a task
// (attn mcp --as task:<id>), the task's id after it.
const TaskActor = "task:"

// OwnCardPatch is the body of PATCH /v1/card: a card's lines, and the steps of
// the agent's task, all of them, where it writes them.
type OwnCardPatch struct {
	CardPatch
	Steps *[]TaskStep `json:"steps,omitempty"`
}

// OwnCard is PATCH /v1/card, which an agent of the chief's writes its own card
// with: the card, and the lines you wrote, which stay as they are.
type OwnCard struct {
	Card  Card     `json:"card"`
	Yours []string `json:"yours,omitempty"`
}

// MessageAgent is POST /v1/tasks/{id}/messages, which only the chief may send:
// what it tells the task's agent, which attn types at its prompt.
type MessageAgent struct {
	Text string `json:"text"`
}

// EndTask is POST /v1/tasks/{id}/end, which only the chief may send: how it
// ended, done or dropped, what came of it, in a line, and what of it the chief
// checked and nobody did.
type EndTask struct {
	How       TaskEnd `json:"how"`
	Outcome   string  `json:"outcome"`
	Checked   string  `json:"checked,omitempty"`
	Unchecked string  `json:"unchecked,omitempty"`
}

// TaskChange is PATCH /v1/tasks/{id}, which only the chief may send: whether it
// leaves the task alone, being told nothing of its agent.
type TaskChange struct {
	Quiet *bool `json:"quiet"`
}

// Problems a task meets, besides ProblemChiefOnly.
const (
	// ProblemTaskCap refuses a task past the day's.
	ProblemTaskCap = "urn:attn:problem:task-cap"
	// ProblemChiefOff refuses a task while config.yaml says chief: off.
	ProblemChiefOff = "urn:attn:problem:chief-off"
	// ProblemTaskBegun refuses what a task doesn't take as it stands: calling off
	// one that has an agent, has one starting, or ended; or the chief ending one
	// whose agent is at work, or in your hands.
	ProblemTaskBegun = "urn:attn:problem:task-begun"
)
