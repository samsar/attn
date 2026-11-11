package model

import "time"

// Changes is GET /v1/changes: what changed on agents since an event seq
// (After) or a time (Since), the most recently changed agent first.
// Through is the newest event read, to pass as After next time; More means
// there are more events after Through.
type Changes struct {
	After   int64          `json:"after,omitempty"`
	Since   time.Time      `json:"since,omitzero"`
	Through int64          `json:"through"`
	More    bool           `json:"more,omitempty"`
	Agents  []AgentChanges `json:"agents"`
}

// AgentChanges is what changed on one agent: its current title, state and
// detail, its event count, its card writes (oldest first) and its newest
// events in words.
type AgentChanges struct {
	Agent  string        `json:"agent"`
	Title  string        `json:"title"`
	State  State         `json:"state"`
	Detail string        `json:"detail"`
	Events int           `json:"events"`
	Card   []CardVersion `json:"card,omitempty"`
	Latest []EventWords  `json:"latest"`
}

// EventWords is an event as words.
type EventWords struct {
	Seq     int64     `json:"seq"`
	At      time.Time `json:"at"`
	Source  string    `json:"source"`
	Type    string    `json:"type"`
	Summary string    `json:"summary"`
}
