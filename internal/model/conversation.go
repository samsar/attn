package model

import (
	"encoding/json"
	"time"
)

// ConversationEnd is how one of an agent's conversations ended, per the
// event log.
type ConversationEnd string

const (
	// EndCurrent: the agent's current conversation, its process live.
	EndCurrent ConversationEnd = "current"
	// EndNext: /clear or /resume began another in the same process.
	EndNext ConversationEnd = "next"
	// EndParked: Claude Code parked it (← at its prompt), forking it into
	// a background job with a conversation of its own.
	EndParked ConversationEnd = "parked"
	// EndUnparked: its session took the agent back from that background
	// job.
	EndUnparked ConversationEnd = "unparked"
	// EndExited: you ended its session (/exit, ctrl-c or ctrl-d twice).
	EndExited ConversationEnd = "exited"
	// EndClosed: its terminal closed, or its process was stopped.
	EndClosed ConversationEnd = "closed"
	// EndVanished: its process crashed or was killed.
	EndVanished ConversationEnd = "vanished"
	// EndProcessEnded: its process ended, and nothing said how.
	EndProcessEnded ConversationEnd = "process_ended"
	// EndUnknown: aged out of the event log, which keeps 30 days.
	EndUnknown ConversationEnd = "unknown"
)

// Words is how every client says e.
func (e ConversationEnd) Words() string {
	switch e {
	case EndCurrent:
		return "current · its process runs"
	case EndNext:
		return "/clear or /resume began the next"
	case EndParked:
		return "parked: it went on in a background job"
	case EndUnparked:
		return "its session took the agent back"
	case EndExited:
		return "you ended its session"
	case EndClosed:
		return "its terminal closed, or it was stopped"
	case EndVanished:
		return "it crashed or was killed"
	case EndProcessEnded:
		return "its process ended"
	case EndUnknown:
	}
	return "not in the event log, which keeps 30 days"
}

// Conversation is one of an agent's conversations: one Claude session.
// Number counts from 1 in the order attn first saw them. EndedAt is zero
// while current and once the event log no longer says.
type Conversation struct {
	SessionID string          `json:"session_id"`
	Number    int             `json:"number"`
	StartedAt time.Time       `json:"started_at"`
	EndedAt   time.Time       `json:"ended_at,omitzero"`
	End       ConversationEnd `json:"end"`
}

// Conversations is GET /v1/agents/{id}/conversations, most recent first.
type Conversations struct {
	Agent         string         `json:"agent"`
	Conversations []Conversation `json:"conversations"`
}

// AgentEvent is one event log entry about an agent. Source is who caused
// it (you, the poll, a hook, a timer); Summary is its payload in words.
type AgentEvent struct {
	Seq       int64           `json:"seq"`
	At        time.Time       `json:"at"`
	Source    string          `json:"source"`
	Type      string          `json:"type"`
	SessionID string          `json:"session_id,omitempty"`
	Summary   string          `json:"summary"`
	Payload   json.RawMessage `json:"payload"`
}

// AgentEvents is GET /v1/agents/{id}/events: a page of the agent's events,
// most recent first. More means older ones remain; page with before= the
// last seq.
type AgentEvents struct {
	Agent  string       `json:"agent"`
	Events []AgentEvent `json:"events"`
	More   bool         `json:"more,omitempty"`
}
