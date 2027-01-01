package model

import "time"

// A proposal is a change the chief of staff may not make itself: a field
// you wrote, a card's title or done-when, or an agent's status; or, about no
// agent, a lesson to keep for future work, a change to its own instructions, or a
// rule or a workflow for your library.
// It waits on you to accept it (y), which makes the change as you, or decline it
// (x); it expires once what it was made against moves on, or after a day, and one
// about no agent after a week.

// ProposalKind is what a proposal changes.
type ProposalKind string

const (
	// ProposalField changes a card's field: one you wrote, its title or its
	// done-when.
	ProposalField ProposalKind = "field"
	// ProposalStatus sets an agent's status: done, drop, or waiting.
	ProposalStatus ProposalKind = "status"
	// ProposalLesson keeps a line in the chief's memory for future work.
	ProposalLesson ProposalKind = "lesson"
	// ProposalInstructions changes the chief's own instructions
	// (prompt.local.md).
	ProposalInstructions ProposalKind = "instructions"
	// ProposalLibrary adds a rule or a workflow to your library.
	ProposalLibrary ProposalKind = "library"
)

// OfNoAgent reports whether a proposal of kind k is about no agent.
func (k ProposalKind) OfNoAgent() bool {
	return k == ProposalLesson || k == ProposalInstructions || k == ProposalLibrary
}

// Lesson is a line the chief asks to keep for future work: its words, the
// project it holds in (Folder, "" for everywhere), and the task it came of.
// Yours says that the words are your own, as you wrote them, which may allow
// something; any others only advise.
type Lesson struct {
	Text   string `json:"text"`
	Folder string `json:"folder,omitempty"`
	Task   string `json:"task,omitempty"`
	Yours  bool   `json:"yours,omitempty"`
}

// LibraryDraft is an item the chief would add to your library: a rule or a workflow
// (Kind), what its file is called, and its text, markdown.
type LibraryDraft struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	Text string `json:"text"`
}

// InstructionsChange is a change to the chief's own instructions: the lines it
// takes out, as they stand there ("" for none), and those it puts in their
// place, or at the end ("" for none).
type InstructionsChange struct {
	Out string `json:"out,omitempty"`
	In  string `json:"in,omitempty"`
}

// ProposalState is where a proposal stands: open until you answer it, it
// expires, or another takes its place.
type ProposalState string

const (
	ProposalOpen       ProposalState = "open"
	ProposalAccepted   ProposalState = "accepted"
	ProposalDeclined   ProposalState = "declined"
	ProposalExpired    ProposalState = "expired"
	ProposalSuperseded ProposalState = "superseded"
)

// ProposalStates is every state, in the order counts list them.
var ProposalStates = []ProposalState{ProposalOpen, ProposalAccepted, ProposalDeclined, ProposalExpired, ProposalSuperseded}

// FieldValue is a card field's value as a proposal carries it: text, or
// the items of a list (decisions).
type FieldValue struct {
	Text  string   `json:"text,omitempty"`
	Items []string `json:"items,omitempty"`
}

// FieldChange is a field proposal: the field, the value it would write,
// and the value now with its writer (empty for Claude's own title).
type FieldChange struct {
	Name  string     `json:"name"`
	To    FieldValue `json:"to"`
	Now   FieldValue `json:"now"`
	NowBy Author     `json:"now_by,omitempty"`
}

// StatusChange is a status proposal: done, drop or wait, a wait with what
// it waits on, until when (on time) or a note (on other).
type StatusChange struct {
	Action string    `json:"action"`
	On     WaitingOn `json:"on,omitempty"`
	Until  time.Time `json:"until,omitzero"`
	Note   string    `json:"note,omitempty"`
}

// Request is the action request s makes, without a process choice.
func (s StatusChange) Request() ActionRequest {
	return ActionRequest{On: s.On, Until: s.Until, Note: s.Note}
}

// Does says what s would do: "mark it done", "drop it", "waiting on CI".
func (s StatusChange) Does() string {
	switch s.Action {
	case ActionDone:
		return "mark it done"
	case ActionDrop:
		return "drop it"
	}
	switch s.On {
	case WaitingOnCI:
		return "waiting on CI"
	case WaitingOnAgent:
		return "waiting on another agent"
	case WaitingOnTime:
		return "waiting until " + s.Until.Local().Format("Jan 2 15:04")
	case WaitingOnOther:
		return "waiting on " + s.Note
	case WaitingOnReview, WaitingOnQuota:
	}
	return "waiting on " + string(s.On)
}

// Did says what s did once accepted: "marked done", "dropped", "waiting
// on CI".
func (s StatusChange) Did() string {
	switch s.Action {
	case ActionDone:
		return "marked done"
	case ActionDrop:
		return "dropped"
	}
	return s.Does()
}

// Evidence is an event a proposal names as what shows it: its seq, and the
// event in words.
type Evidence struct {
	Seq   int64  `json:"seq"`
	Words string `json:"words"`
}

// Proposal is one proposal as GET /v1/proposals serves it: its agent and
// the agent's title, its kind and target, what it would do (Does, and the
// change itself), the chief's why and the events it names, who made it,
// when, when it expires, and where it stands; Detail is attn's words for
// why it ended. A lesson's title is its task's.
type Proposal struct {
	ID     string        `json:"id"`
	Agent  string        `json:"agent"`
	Title  string        `json:"title"`
	Kind   ProposalKind  `json:"kind"`
	Target string        `json:"target"`
	Does   string        `json:"does"`
	Field  *FieldChange  `json:"field,omitempty"`
	Status *StatusChange `json:"status,omitempty"`
	// Lesson, Instructions and Library are those kinds' alone; a lesson whose words
	// were forgotten has none, nor has a draft your library has.
	Lesson       *Lesson             `json:"lesson,omitempty"`
	Instructions *InstructionsChange `json:"instructions,omitempty"`
	Library      *LibraryDraft       `json:"library,omitempty"`

	Why       string        `json:"why"`
	Evidence  []Evidence    `json:"evidence"`
	By        Author        `json:"by"`
	MadeAt    time.Time     `json:"made_at"`
	ExpiresAt time.Time     `json:"expires_at"`
	State     ProposalState `json:"state"`
	Detail    string        `json:"detail,omitempty"`
	EndedAt   time.Time     `json:"ended_at,omitzero"`
}

// Proposals is GET /v1/proposals: newest first; Before reads on.
type Proposals struct {
	Seq       uint64     `json:"seq"`
	Proposals []Proposal `json:"proposals"`
	Before    string     `json:"before,omitempty"`
}

// ProposalsQuery is GET /v1/proposals' query: open (the default), ended or
// all; one agent; the cursor an earlier answer gave; and how many (50
// unless given, 200 at most).
type ProposalsQuery struct {
	State  string
	Agent  string
	Before string
	Limit  int
}

// The states GET /v1/proposals reads.
const (
	ProposalsOpen  = "open"
	ProposalsEnded = "ended"
	ProposalsAll   = "all"
)

// ProposeRequest is POST /v1/proposals, the chief's alone: a change to an
// agent's field (Field, with Value, or Items for decisions) or its status,
// why, and up to 5 of the agent's events that show it; or, of no agent, a lesson,
// a change to its instructions or a draft for your library, and why.
type ProposeRequest struct {
	Agent  string        `json:"agent"`
	Kind   ProposalKind  `json:"kind"`
	Field  string        `json:"field,omitempty"`
	Value  *string       `json:"value,omitempty"`
	Items  []string      `json:"items,omitzero"`
	Status *StatusChange `json:"status,omitempty"`

	Lesson       *Lesson             `json:"lesson,omitempty"`
	Instructions *InstructionsChange `json:"instructions,omitempty"`
	Library      *LibraryDraft       `json:"library,omitempty"`

	Why    string  `json:"why"`
	Events []int64 `json:"events,omitempty"`
}

// Proposed is what a proposal asked for became: the proposal, Repeat
// where the same one was open already, and the one it superseded.
type Proposed struct {
	Proposal   Proposal `json:"proposal"`
	Repeat     bool     `json:"repeat,omitempty"`
	Superseded string   `json:"superseded,omitempty"`
}

// AcceptRequest is POST /v1/proposals/{id}/accept: for done or drop of an
// agent attn hosts, what becomes of its Claude; for a lesson, your own words in
// place of those proposed.
type AcceptRequest struct {
	Process ProcessChoice `json:"process,omitempty"`
	Text    string        `json:"text,omitempty"`
}

// ProposalAnswer is what an answer to a proposal did: the proposal, and
// for an accepted field the card now, or for a status the action's result.
type ProposalAnswer struct {
	Proposal Proposal      `json:"proposal"`
	Card     *Card         `json:"card,omitempty"`
	Action   *ActionResult `json:"action,omitempty"`
}

// ChiefProposals is the proposals open, as GET /v1/chief counts them, and
// the last of the chief's proposals or writes refused past a cap today.
type ChiefProposals struct {
	Open   int              `json:"open"`
	Capped *ProposalsCapped `json:"capped,omitempty"`
}

// ProposalsCapped is a refusal past a cap: when, and attn's words why.
type ProposalsCapped struct {
	At  time.Time `json:"at"`
	Why string    `json:"why"`
}

// Problems a proposal meets.
const (
	// ProblemChiefOnly refuses a proposal or a task from anyone but the chief.
	ProblemChiefOnly = "urn:attn:problem:chief-only"
	// ProblemBadProposal refuses a proposal attn won't keep; the detail
	// says why.
	ProblemBadProposal = "urn:attn:problem:bad-proposal"
	// ProblemDeclinedRecently refuses a proposal you declined in the last
	// 7 days.
	ProblemDeclinedRecently = "urn:attn:problem:declined-recently"
	// ProblemNotYours refuses a field proposal on a field the chief writes
	// itself.
	ProblemNotYours = "urn:attn:problem:not-yours"
	// ProblemProposalCap refuses a proposal or a write of the chief's past
	// a cap; the detail says which.
	ProblemProposalCap = "urn:attn:problem:proposal-cap"
	// ProblemProposalEnded refuses an answer to a proposal declined,
	// expired or superseded.
	ProblemProposalEnded = "urn:attn:problem:proposal-ended"
	// ProblemProposalStale refuses accepting a proposal whose field or
	// agent moved on; attn expires it as it refuses.
	ProblemProposalStale = "urn:attn:problem:proposal-stale"
	// ProblemAnswerIsYours refuses an answer to a proposal from the chief.
	ProblemAnswerIsYours = "urn:attn:problem:answer-is-yours"
)
