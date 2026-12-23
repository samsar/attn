package model

import "time"

// Action names in the registry (GET /v1/actions).
const (
	ActionPark   = "park"
	ActionWait   = "wait"
	ActionResume = "resume"
	ActionDone   = "done"
	ActionDrop   = "drop"
	ActionSeen   = "seen"
	ActionUnread = "unread"
	ActionEdit   = "edit"
)

// Action groups: the palette lists actions by group, and a client words
// what one did by it.
const (
	// GroupStatus sets your intent.
	GroupStatus = "status"
	// GroupRead marks an agent read or unread.
	GroupRead = "read"
	// GroupCard writes what you say about an agent: its card.
	GroupCard = "card"
)

// Nav says where an action takes you, which sets the arrow on its key hint
// (docs/ui.md).
type Nav string

const (
	NavDeeper  Nav = "deeper"
	NavBack    Nav = "back"
	NavLeave   Nav = "leave"
	NavInPlace Nav = "in_place"
)

// ParamKind is how a client asks for a parameter.
type ParamKind string

const (
	// ParamChoice: one of the param's choices.
	ParamChoice ParamKind = "choice"
	// ParamTime: a time in the future.
	ParamTime ParamKind = "time"
	// ParamText: a line of free text.
	ParamText ParamKind = "text"
)

// Action is one entry of the action registry: a named operation clients
// draw keys and buttons from, without code of their own for it.
type Action struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	Group string `json:"group"`
	// Key is the default key, empty for an action clients bind no key to.
	Key string `json:"key"`
	// States are the states it applies to. An agent's own Actions say
	// which apply to it now, read state included.
	States   []State `json:"states"`
	Confirm  bool    `json:"confirm"`
	Nav      Nav     `json:"nav"`
	Executes string  `json:"executes"`
	Params   []Param `json:"params,omitempty"`
}

// Param is a parameter an action takes. A required one is always asked
// for; another only when a choice made earlier Needs it.
type Param struct {
	Name     string    `json:"name"`
	Kind     ParamKind `json:"kind"`
	Label    string    `json:"label"`
	Required bool      `json:"required"`
	Choices  []Choice  `json:"choices,omitempty"`
}

// Choice is one value of a choice param.
type Choice struct {
	Value string `json:"value"`
	Label string `json:"label"`
	// Needs names the param this choice requires next.
	Needs string `json:"needs,omitempty"`
}

// ActionList is GET /v1/actions.
type ActionList struct {
	Actions []Action `json:"actions"`
}

// ActionRequest is the body of POST /v1/agents/{id}/actions/{action}: the
// action's params, each set only when the action takes it.
type ActionRequest struct {
	Until time.Time `json:"until,omitzero"`
	On    WaitingOn `json:"on,omitempty"`
	Note  string    `json:"note,omitempty"`
	// Title, Goal and DoneWhen are an edit's: each set rewrites that field
	// of the card, empty clears it, and nil leaves it as it is.
	Title    *string `json:"title,omitempty"`
	Goal     *string `json:"goal,omitempty"`
	DoneWhen *string `json:"done_when,omitempty"`
	// Process is done's and drop's: what becomes of a hosted agent's
	// Claude. Without it, attn ends an idle Claude and refuses a working
	// one (ProblemWorking), so you choose.
	Process ProcessChoice `json:"process,omitempty"`
	// TurnGoesOn is the daemon's, never decoded: why the turn of an agent
	// whose process done or drop ends goes on in its harness's server.
	TurnGoesOn string `json:"-"`
}

// Edits reports whether r writes any of a card's fields.
func (r ActionRequest) Edits() bool {
	return r.Title != nil || r.Goal != nil || r.DoneWhen != nil
}

// ProcessChoice is what done or drop does to the Claude of an agent attn
// hosts.
type ProcessChoice string

const (
	// ProcessEnd ends it, also while it works: what it was doing is cut
	// short, and resume picks its conversation up later.
	ProcessEnd ProcessChoice = "end"
	// ProcessKeep archives the agent and leaves its Claude running.
	ProcessKeep ProcessChoice = "keep"
)

// ActionResult is what an action did: the agent now, and the change event
// (absent when nothing changed). Operation is the resume attn started for
// an agent whose process had ended. Ending is the run whose Claude a done
// or drop is ending; it exits within moments, closing its tab or split.
type ActionResult struct {
	Agent     Agent      `json:"agent"`
	Change    int64      `json:"change,omitempty"`
	Operation *Operation `json:"operation,omitempty"`
	Ending    string     `json:"ending,omitempty"`
}
