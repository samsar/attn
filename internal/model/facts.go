package model

import "time"

// Where facts come from.
const (
	// FromTranscript is the transcript's prompts, words and tool calls,
	// never what a tool gave back.
	FromTranscript = "transcript"
	// FromPRLink is Claude Code's pr-link transcript records.
	FromPRLink = "pr-link"
	// FromRecap is Claude Code's away_summary transcript records, the
	// recap it writes when you come back to a conversation.
	FromRecap = "recap"
)

// Fact is one thing attn read in a conversation, without a model. Items
// holds at most a few names, newest first, while Count counts them all;
// At is when the newest was written. Cut means Text is only how it begins; End
// is then its last paragraph, where an answer says what it wants of you, unless
// that is too long as well.
type Fact struct {
	Text  string    `json:"text,omitempty"`
	Cut   bool      `json:"cut,omitempty"`
	End   string    `json:"end,omitempty"`
	Count int       `json:"count"`
	Items []string  `json:"items,omitempty"`
	At    time.Time `json:"at,omitzero"`
	From  string    `json:"from"`
}

// Facts is GET /v1/agents/{id}/facts: what an agent's current
// conversation says since you last looked (Since; zero for its start),
// read without a model. First is the conversation's first prompt, absent where
// attn didn't find it near the beginning. Prompt, Words and Recap are the latest
// whenever written; the counts cover only Since onward. PRs is absent where the
// harness records none (OpenCode, Codex). Partial means the read stopped before
// Since, so the counts are short; Missing means no transcript was found.
type Facts struct {
	Agent     string    `json:"agent"`
	SessionID string    `json:"session_id"`
	Since     time.Time `json:"since,omitzero"`
	First     *Fact     `json:"first,omitempty"`
	Prompt    *Fact     `json:"prompt,omitempty"`
	Words     *Fact     `json:"words,omitempty"`
	Recap     *Fact     `json:"recap,omitempty"`
	ToolCalls Fact      `json:"tool_calls"`
	Files     Fact      `json:"files"`
	Commits   Fact      `json:"commits"`
	PRs       *Fact     `json:"prs,omitempty"`
	Partial   bool      `json:"partial,omitempty"`
	Missing   bool      `json:"missing,omitempty"`
}
