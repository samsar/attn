package model

// Intent is what you said about an agent (docs/architecture.md). Only you
// change it, or one of its rules: a timer ending, a waiting agent picking
// itself up.
type Intent string

const (
	IntentActive  Intent = "active"
	IntentWaiting Intent = "waiting"
	IntentPaused  Intent = "paused"
	IntentDone    Intent = "done"
	IntentDropped Intent = "dropped"
)

// WaitingOn is what a waiting agent waits on.
type WaitingOn string

const (
	WaitingOnCI     WaitingOn = "ci"
	WaitingOnReview WaitingOn = "review"
	WaitingOnAgent  WaitingOn = "agent"
	WaitingOnQuota  WaitingOn = "quota"
	// WaitingOnTime ends by itself at the intent's Until.
	WaitingOnTime WaitingOn = "time"
	// WaitingOnOther is described in the intent's Note.
	WaitingOnOther WaitingOn = "other"
)

// State is the status a client shows, from intent and activity together.
type State string

const (
	StateNeedsYou State = "needs_you"
	StateRunning  State = "running"
	StateUnknown  State = "unknown"
	StateWaiting  State = "waiting"
	StatePaused   State = "paused"
	StateDone     State = "done"
	StateDropped  State = "dropped"
	// StateEnded is an active agent whose process is gone.
	StateEnded State = "ended"
)

// StateOf combines intent and activity: a set intent wins, and an active
// agent shows its activity.
func StateOf(i Intent, a Activity) State {
	switch i {
	case IntentWaiting:
		return StateWaiting
	case IntentPaused:
		return StatePaused
	case IntentDone:
		return StateDone
	case IntentDropped:
		return StateDropped
	case IntentActive:
	}
	switch a {
	case ActivityNeedsYou:
		return StateNeedsYou
	case ActivityRunning:
		return StateRunning
	case ActivityEnded:
		return StateEnded
	case ActivityUnknown:
	}
	return StateUnknown
}

// OnBoard reports whether the board shows agents in state s.
func (s State) OnBoard() bool {
	switch s {
	case StateNeedsYou, StateRunning, StateUnknown, StateWaiting, StatePaused:
		return true
	case StateDone, StateDropped, StateEnded:
	}
	return false
}
