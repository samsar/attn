package model

import (
	"slices"
	"time"
)

// Author is who wrote a field of an agent's card.
type Author string

const (
	// AuthorYou is you, from the board, the CLI or the API.
	AuthorYou Author = "you"
	// AuthorChief is the chief of staff, which may write only the fields
	// you haven't: yours always win.
	AuthorChief Author = "chief"
	// AuthorAgent is the agent itself, one the chief started, which writes
	// where it stands, its next step, what it needs and its decisions.
	AuthorAgent Author = "agent"
	// AuthorClaude is Claude Code, whose own title shows until you set one.
	// That title is not a card write: it has no time or version.
	AuthorClaude Author = "claude"
)

// The card's fields, by the names the API gives them, in the order every
// client shows them.
const (
	FieldTitle     = "title"
	FieldGoal      = "goal"
	FieldDoneWhen  = "done_when"
	FieldStands    = "stands"
	FieldNextStep  = "next_step"
	FieldNeeds     = "needs"
	FieldDecisions = "decisions"
	FieldLinks     = "links"
)

// CardFields is every field of a card, in the order clients show them.
var CardFields = []string{FieldTitle, FieldGoal, FieldDoneWhen, FieldStands, FieldNextStep, FieldNeeds, FieldDecisions, FieldLinks}

// FieldLabel is how a client names a card's field to you.
func FieldLabel(name string) string {
	switch name {
	case FieldDoneWhen:
		return "done when"
	case FieldStands:
		return "where it stands"
	case FieldNextStep:
		return "next step"
	case FieldNeeds:
		return "needs from you"
	}
	return name
}

// Link is a link on a card: an http or https URL and a label.
type Link struct {
	URL   string `json:"url"`
	Label string `json:"label,omitempty"`
}

// Written is who wrote a card field, when, and at which card version; the
// time and version are absent for Claude's own title. Changed means
// someone other than you wrote it since you last looked.
type Written struct {
	By      Author    `json:"by,omitempty"`
	At      time.Time `json:"at,omitzero"`
	Version int64     `json:"version,omitempty"`
	Changed bool      `json:"changed,omitempty"`
}

// Field is one card field and who wrote it. An unwritten field holds its
// zero value (an empty list for a list).
type Field[T any] struct {
	Value T `json:"value"`
	Written
}

// Card is GET /v1/agents/{id}/card: what an agent is working on. Every
// write raises Version and is compare-and-set: one made at an older
// version is refused. Seen is the version when you last looked at the
// agent; a field's Changed is judged against it, or against the version a
// reader asks with. Versions are the latest writes, newest first.
type Card struct {
	Agent     string          `json:"agent"`
	Version   int64           `json:"version"`
	Seen      int64           `json:"seen"`
	SeenAt    time.Time       `json:"seen_at,omitzero"`
	Title     Field[string]   `json:"title"`
	Goal      Field[string]   `json:"goal"`
	DoneWhen  Field[string]   `json:"done_when"`
	Stands    Field[string]   `json:"stands"`
	NextStep  Field[string]   `json:"next_step"`
	Needs     Field[string]   `json:"needs"`
	Decisions Field[[]string] `json:"decisions"`
	Links     Field[[]Link]   `json:"links"`
	Versions  []CardVersion   `json:"versions"`
	// Proposals are what a write by the chief made of the fields you
	// wrote, which wait on you; only a write answers them.
	Proposals []Proposed `json:"proposals,omitempty"`
}

// TextField is c's text field called name, nil for a non-text or unknown
// field.
func (c *Card) TextField(name string) *Field[string] {
	switch name {
	case FieldTitle:
		return &c.Title
	case FieldGoal:
		return &c.Goal
	case FieldDoneWhen:
		return &c.DoneWhen
	case FieldStands:
		return &c.Stands
	case FieldNextStep:
		return &c.NextStep
	case FieldNeeds:
		return &c.Needs
	}
	return nil
}

// WrittenOf is who wrote c's field called name.
func (c Card) WrittenOf(name string) Written {
	switch name {
	case FieldDecisions:
		return c.Decisions.Written
	case FieldLinks:
		return c.Links.Written
	}
	if f := c.TextField(name); f != nil {
		return f.Written
	}
	return Written{}
}

// Changed names the fields someone other than you wrote since you last
// looked, in display order.
func (c Card) Changed() []string {
	return slices.DeleteFunc(slices.Clone(CardFields), func(name string) bool { return !c.WrittenOf(name).Changed })
}

// CardVersion is one write of a card.
type CardVersion struct {
	Version int64     `json:"version"`
	By      Author    `json:"by"`
	At      time.Time `json:"at"`
	Fields  []string  `json:"fields"`
}

// CardPatch is the body of PATCH /v1/agents/{id}/card. A nil field is
// left alone and an empty one cleared. Version (or If-Match) is the version
// the card was read at. Writing Claude's own title makes the card follow
// Claude's again. Why is the chief's alone: why it would change each field
// you wrote, which its write proposes instead.
type CardPatch struct {
	Version   *int64    `json:"version,omitempty"`
	Title     *string   `json:"title,omitempty"`
	Goal      *string   `json:"goal,omitempty"`
	DoneWhen  *string   `json:"done_when,omitempty"`
	Stands    *string   `json:"stands,omitempty"`
	NextStep  *string   `json:"next_step,omitempty"`
	Needs     *string   `json:"needs,omitempty"`
	Decisions *[]string `json:"decisions,omitempty"`
	Links     *[]Link   `json:"links,omitempty"`
	Why       string    `json:"why,omitempty"`
}

// Writes reports whether p writes any field.
func (p CardPatch) Writes() bool {
	return p.Title != nil || p.Goal != nil || p.DoneWhen != nil || p.Stands != nil || p.NextStep != nil ||
		p.Needs != nil || p.Decisions != nil || p.Links != nil
}

// ProblemStaleCard refuses a card write made at an outdated version. The
// detail gives the current version; the writer reads the card again.
const ProblemStaleCard = "urn:attn:problem:stale-card"

// ProblemYours refuses a write by anyone but you to a field you wrote,
// until you clear it.
const ProblemYours = "urn:attn:problem:yours"
