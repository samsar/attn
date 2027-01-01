package model

import "time"

// SessionsReview is GET /v1/chief/sessions: what you typed in every session since a
// time, for the chief to learn from, and what you typed again and again. Each text is
// one line, cut, its secrets, pasted text and code left out.
type SessionsReview struct {
	Since time.Time `json:"since"`
	// Prompts is how many there are, and Older how many of those are left out, the
	// oldest first, where there is no room for them all.
	Prompts       int                    `json:"prompts"`
	Older         int                    `json:"older,omitempty"`
	Conversations []ReviewedConversation `json:"conversations"`
	// Repeats is what you typed in several conversations since RepeatsSince.
	Repeats      []Repeated `json:"repeats"`
	RepeatsSince time.Time  `json:"repeats_since"`
	// Note says what the search index, which this is read from, may lack.
	Note string `json:"note,omitempty"`
}

// ReviewedConversation is one conversation and what you typed in it, the oldest first.
type ReviewedConversation struct {
	Harness string     `json:"harness"`
	Host    string     `json:"host,omitempty"`
	Title   string     `json:"title,omitempty"`
	Folder  string     `json:"folder,omitempty"`
	Said    []YourLine `json:"said"`
}

// YourLine is one thing you typed.
type YourLine struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

// Repeated is words you typed in several conversations, near enough the same each
// time: as you last did, how often, in how many conversations and which folders.
type Repeated struct {
	Text          string    `json:"text"`
	Times         int       `json:"times"`
	Conversations int       `json:"conversations"`
	Folders       []string  `json:"folders"`
	First         time.Time `json:"first"`
	Last          time.Time `json:"last"`
}
