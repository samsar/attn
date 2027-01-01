package store

import (
	"context"
	"time"

	"github.com/samsar/attn/internal/model"
)

// ProposalRetention is how long an ended proposal is kept: as long as
// events. An open one is kept until it ends, and a lesson you answered for good,
// so that it isn't proposed again.
const ProposalRetention = EventRetention

// EventProposal* are a proposal's events, on its agent: made and
// superseded by the chief, accepted and declined by you, expired by attn.
// Their payloads hold its id, kind and target and attn's words, never a
// value, the why or a title.
const (
	EventProposalMade       = "proposal.made"
	EventProposalSuperseded = "proposal.superseded"
	EventProposalAccepted   = "proposal.accepted"
	EventProposalDeclined   = "proposal.declined"
	EventProposalExpired    = "proposal.expired"
)

// Proposal is a proposal's row: its agent, kind and target, what it would
// do as JSON (Payload), the hash a repeat is known by, the chief's why and
// the events it names, who made it and from which desk conversation (Ref),
// what it was made against (the card's version, and Against, attn's token
// for what moves it on), where it stands and attn's words why it ended,
// the one that superseded it, how many secrets were scrubbed from its
// words, and when it was made, expires and ended.
type Proposal struct {
	ID           string
	AgentID      string
	Kind         model.ProposalKind
	Target       string
	Payload      string
	Hash         string
	Why          string
	Evidence     []int64
	By           model.Author
	Ref          string
	CardVersion  int64
	Against      string
	State        model.ProposalState
	Detail       string
	SupersededBy string
	Scrubbed     int
	MadeAt       time.Time
	ExpiresAt    time.Time
	EndedAt      time.Time
}

// ProposalTally is the proposals of a kind made in a range, by state.
type ProposalTally struct {
	Kind    model.ProposalKind
	ByState map[model.ProposalState]int
}

// Proposals keeps the chief's proposals.
type Proposals interface {
	// OpenProposals returns every open proposal, oldest first: what a
	// starting daemon holds.
	OpenProposals(ctx context.Context) ([]Proposal, error)
	// Proposal returns proposal id; ErrNotFound for none.
	Proposal(ctx context.Context, id string) (Proposal, error)
	// ProposalList returns a page of proposals newest first: up to limit,
	// open, ended or both, of agent ("" for every agent), older than
	// proposal before ("" for the newest; ErrNotFound for an unknown one).
	ProposalList(ctx context.Context, state, agent, before string, limit int) ([]Proposal, error)
	// ProposalsMade counts the proposals made at or after since.
	ProposalsMade(ctx context.Context, since time.Time) (int, error)
	// Declined returns when you last declined a proposal with hash at or
	// after since, zero if you didn't.
	Declined(ctx context.Context, hash string, since time.Time) (time.Time, error)
	// Answered returns how you last answered a proposal with hash, accepted or
	// declined, and when; "" and zero where you never did.
	Answered(ctx context.Context, hash string) (model.ProposalState, time.Time, error)
	// ProposalTallies counts the proposals made in [from, to), by kind and
	// state.
	ProposalTallies(ctx context.Context, from, to time.Time) ([]ProposalTally, error)
	// DeskCardWrites counts the card writes the chief's desk made at or
	// after since (each a card event marked desk).
	DeskCardWrites(ctx context.Context, since time.Time) (int, error)
	// EventsAt returns the events with these seqs, any agent's, in seq
	// order; one pruned or never written is left out.
	EventsAt(ctx context.Context, seqs []int64) ([]Event, error)
	// CardFieldsOf returns the card fields of each of these agents, by
	// agent, in one read; an agent whose card holds none is left out.
	CardFieldsOf(ctx context.Context, agentIDs []string) (map[string][]CardField, error)
}
