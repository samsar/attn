package model

import "time"

// ErrandKind is what an errand does: keep an agent's card, merge memory's
// summaries, or hand the desk's conversation into memory.
type ErrandKind string

const (
	ErrandCard    ErrandKind = "card"
	ErrandCompact ErrandKind = "compact"
	ErrandHandoff ErrandKind = "handoff"
)

// ErrandWhy is why the chief of staff ran an errand.
type ErrandWhy string

const (
	// ErrandDue: memory's summaries came due (a compaction).
	ErrandDue ErrandWhy = "due"
	// ErrandQuiet: the desk went quiet after a turn (a handoff).
	ErrandQuiet ErrandWhy = "quiet"
	// ErrandShift: a new desk begins (a handoff).
	ErrandShift ErrandWhy = "shift"

	// ErrandAfterTurn: its turn ended or it came to need you, then 90 s
	// passed with no further event.
	ErrandAfterTurn ErrandWhy = "turn"
	// ErrandOpened: you opened it while its card lagged its events.
	ErrandOpened ErrandWhy = "opened"
	// ErrandTripwire: a tripwire fired during its turn.
	ErrandTripwire ErrandWhy = "tripwire"
)

// ErrandState is an errand's state: running, then done, failed, stale or
// skipped.
type ErrandState string

const (
	ErrandRunning ErrandState = "running"
	// ErrandDone: its answer was taken and written where allowed.
	ErrandDone ErrandState = "done"
	// ErrandFailed: no usable answer; Detail says why.
	ErrandFailed ErrandState = "failed"
	// ErrandStale: you wrote the card after its packet read it, so the
	// answer was dropped.
	ErrandStale ErrandState = "stale"
	// ErrandSkipped: errands were turned off before it answered, or it was
	// refused for how its harness is set up or signed in (Unsent).
	ErrandSkipped ErrandState = "skipped"
)

// Tripwires are model-free rules attn checks on an agent's turn, named as
// the errand they start records them.
const (
	// TripRepeatedFailure: the same tool call failing 3 times in a turn.
	TripRepeatedFailure = "repeated_failure"
	// TripEditsFailingTests: the same file edited 6 times in a turn while
	// a test command keeps failing.
	TripEditsFailingTests = "edits_failing_tests"
	// TripLongTurn: a turn running 20 minutes with no file changed.
	TripLongTurn = "long_turn"
	// TripContext: context past 90%, or 2 compactions within an hour.
	TripContext = "context"
	// TripTokens: a turn's tokens past a mark, with no file changed, no
	// commit and no word to you.
	TripTokens = "tokens"
)

// Errand is one of the chief of staff's errands (GET /v1/chief/errands):
// a short headless run that reads a packet and answers. A card errand
// reads what is new on an agent and answers what to write on its card:
// Version is the card version its packet read and Through the newest event
// it read. Yours is the fields it left because you wrote them. A memory
// errand is booked to the desk's agent: a compaction's Through is the
// summaries it took, a handoff's the time (Unix ms) of the newest record
// it read; Made is the summaries or notes it wrote. Scrubbed counts the
// secrets removed from its packet, never what they were. Detail says why
// it failed, was stale or skipped.
type Errand struct {
	ID           string      `json:"id"`
	Agent        string      `json:"agent"`
	Title        string      `json:"title,omitempty"`
	Kind         ErrandKind  `json:"kind"`
	Why          ErrandWhy   `json:"why"`
	Tripwire     string      `json:"tripwire,omitempty"`
	Version      int64       `json:"card_version"`
	Through      int64       `json:"through"`
	Model        string      `json:"model"`
	State        ErrandState `json:"state"`
	TokensIn     int64       `json:"tokens_in"`
	TokensOut    int64       `json:"tokens_out"`
	TokensCached int64       `json:"tokens_cached"`
	CostUSD      float64     `json:"cost_usd"`
	Turns        int         `json:"turns"`
	Wrote        []string    `json:"wrote"`
	Yours        []string    `json:"yours"`
	Scrubbed     int         `json:"scrubbed"`
	Made         int         `json:"made"`
	Verdict      Verdict     `json:"verdict,omitempty"`
	Detail       string      `json:"detail,omitempty"`
	StartedAt    time.Time   `json:"started_at"`
	EndedAt      time.Time   `json:"ended_at,omitzero"`
}

// Unsent reports whether e was skipped before its packet was sent, refused for
// how its harness is set up or signed in, or stopped by then: it ran on no
// model, so its record names none. It isn't counted among the day's.
func (e Errand) Unsent() bool { return e.State == ErrandSkipped && e.Model == "" }

// ErrandsDay totals the local day's errands against the daily Cap, including
// running ones so far and leaving out those never sent (Unsent); Memory and
// Compactions are memory's errands among them, and its compactions.
type ErrandsDay struct {
	Count        int     `json:"count"`
	Cap          int     `json:"cap"`
	Memory       int     `json:"memory"`
	Compactions  int     `json:"compactions"`
	TokensIn     int64   `json:"tokens_in"`
	TokensOut    int64   `json:"tokens_out"`
	TokensCached int64   `json:"tokens_cached"`
	CostUSD      float64 `json:"cost_usd"`
}

// Stuck is an agent on the board the chief judged stuck.
type Stuck struct {
	Agent string    `json:"agent"`
	Title string    `json:"title"`
	Why   string    `json:"why"`
	At    time.Time `json:"at"`
}

// Errands is GET /v1/chief/errands: a page of errands, newest first
// (Before reads the next, older page), with the day's totals, why errands
// are paused or off, why the last was refused where nothing has changed since,
// and the agents judged stuck.
type Errands struct {
	Seq     uint64     `json:"seq"`
	Today   ErrandsDay `json:"today"`
	Paused  string     `json:"paused,omitempty"`
	Off     string     `json:"off,omitempty"`
	Refused string     `json:"refused,omitempty"`
	Stuck   []Stuck    `json:"stuck"`
	Errands []Errand   `json:"errands"`
	Before  string     `json:"before,omitempty"`
}
