package model

import "time"

// LostAfter is how long an agent attn has lost sight of (StateUnknown) still
// counts as what it was last seen doing, before attn says that it can't tell. A
// harness may not tell for a look or two in ordinary cases, as Codex can't of a
// process that macOS is slow to open, and with no board open a look comes every
// 15 s: two such looks, and 10 s for a late one. One where every harness takes all
// the time it may comes a few seconds later still, and then some agent can count as
// unknown for those: a longer wait would hold back the news of every one that is
// lost. Looks that fail turn an agent unknown only once the last good one is too
// old, and the time runs from then.
const LostAfter = 40 * time.Second

// Lost is what attn last knew of an agent it has lost sight of.
type Lost struct {
	// At is when it lost sight of it.
	At time.Time `json:"at"`
	// Was is the status it had, and Because why it needed you; both are empty
	// where attn doesn't know, which counts as unknown at once.
	Was     State   `json:"was,omitempty"`
	Because Because `json:"because,omitempty"`
	// Unread: you hadn't marked it seen since the last news before attn lost
	// sight of it, which is news itself.
	Unread bool `json:"unread,omitempty"`
	// Since is when it entered Was; absent without one.
	Since time.Time `json:"since,omitzero"`
	// Long says that LostAfter is over: attn can't tell what the agent does.
	Long bool `json:"long,omitempty"`
}

// Counted is the status a counts as wherever attn sums up or passes on what
// needs you, and why it does: the one it shows, but its last known for LostAfter
// after attn lost sight of it, so that a look that couldn't tell changes
// nothing. Where attn doesn't know one it is unknown at once: the agent may be
// waiting on you, and would be in neither of the counts (Attention).
func (a Agent) Counted() (State, Because) {
	if l := a.Lost; a.State == StateUnknown && l != nil && !l.Long && l.Was != "" {
		return l.Was, l.Because
	}
	return a.State, a.Because
}

// CountedSince is when a entered the status it counts as (Counted), or, where
// attn doesn't know, when it lost sight of it.
func (a Agent) CountedSince() time.Time {
	if st, _ := a.Counted(); st != a.State && !a.Lost.Since.IsZero() {
		return a.Lost.Since
	}
	return a.Since
}

// Attention is what the board sums up in its tab's title and on the status line
// of attn's tmux: how many agents need you, and of how many attn can't tell, as
// each counts (Agent.Counted).
type Attention struct {
	NeedsYou int `json:"needs_you"`
	Unknown  int `json:"unknown"`
}

// Of adds a to n.
func (n *Attention) Of(a Agent) {
	st, _ := a.Counted()
	if st == StateNeedsYou {
		n.NeedsYou++
	}
	if st == StateUnknown {
		n.Unknown++
	}
}

// Attends is what b sums up of what needs you; from a daemon that predates
// Attention, the agents that need you alone.
func (b Board) Attends() Attention {
	if b.Attention == nil {
		return Attention{NeedsYou: b.Counts.NeedsYou}
	}
	return *b.Attention
}

// HintGap parts a run's hint in two, what needs you and what attn can't tell of,
// and comes first where there is only the second. Its line drops the second first,
// where both don't fit.
const HintGap = "  ·  "
