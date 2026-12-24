package harness

import "github.com/samsar/attn/internal/model"

// The node contract's vocabulary of what a run is doing lives in model.
// Each adapter maps its harness's listing entries and hook events onto it
// with pure functions; Signal is what one hook event says.

// Event is the kind of a hook event, in terms every harness's hooks share,
// for the cases where the node's merge needs more than the run's state.
// The zero Event is any other.
type Event string

const (
	// EventBegin: a conversation begins (new, resumed, after a clear or a
	// compaction).
	EventBegin   Event = "begin"
	EventPrompt  Event = "prompt"
	EventTurnEnd Event = "turn_end"
	// EventAgentEnd: a background agent's turn ended.
	EventAgentEnd Event = "agent_end"
	// EventCompact: a compaction began.
	EventCompact Event = "compact"
)

// Signal is what one hook event says about the run that fired it.
type Signal struct {
	Event Event
	// Activity is what the run is doing now; empty when the event doesn't say.
	Activity model.Activity
	Because  model.Because
	Detail   string
	// Pending is what the run asks the user for, if anything; its ID and Since
	// are the event's.
	Pending model.Pending
	// Held: the request in Pending stays open until an event of its own thread
	// Settles it, whatever else the run does meanwhile. Without it, what the run
	// does next, or the harness's record, ends the wait.
	Held bool
	// Settles is which Held requests of its thread the event ends; none for a
	// harness that says nothing of it.
	Settles Settles
	// AfterTool: the run is running because a tool call ended. That doesn't
	// end a wait on approval or an answer, since the call may have run
	// alongside the one the request is for.
	AfterTool bool
	// FollowUp: the event says some dialog is up but not which (Claude sends
	// the same notification seconds after an approval, question, plan or goal
	// opens). A dialog the node already knows keeps its reason.
	FollowUp bool
	// Exit is how the process is ending, for an event that ends it.
	Exit model.Exit
	// Conversation: the event names the run's conversation as it starts,
	// before the poll may show it.
	Conversation bool
}

// Settles is which of a thread's Held requests an event ends: the root's own,
// or those of the one subagent it names (model.HookEvent.Agent). A thread's
// event ends none of another's, which can still wait for you.
type Settles int

const (
	SettlesNone Settles = iota
	// SettlesCall: the one for the same tool and command, which has run.
	SettlesCall
	// SettlesAsked: those it asked a moment before or longer, since it goes on.
	// Hooks a harness runs in the background can report out of order, so a
	// newer one may be what it did next.
	SettlesAsked
	// SettlesThread: all of them, since its turn is over.
	SettlesThread
)
