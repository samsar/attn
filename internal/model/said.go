package model

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// SaidSource is where a conversation the search index holds can be read.
type SaidSource string

const (
	// SaidInTranscript: its harness has the transcript.
	SaidInTranscript SaidSource = "transcript"
	// SaidInCopy: its harness deleted it, and attn keeps a copy.
	SaidInCopy SaidSource = "copy"
	// SaidInIndex: both are gone, and the index alone has its prompts and
	// replies, so it can't be resumed.
	SaidInIndex SaidSource = "index"
)

// ProblemSearchOff and ProblemNoIndex refuse a search of conversations: search:
// is off, or attn can't use the index now. The detail says why.
const (
	ProblemSearchOff = "urn:attn:problem:search-off"
	ProblemNoIndex   = "urn:attn:problem:no-index"
)

// SearchSetting is config.yaml's search:, whether attn indexes what was said
// in your conversations.
type SearchSetting string

const (
	SearchOn  SearchSetting = "on"
	SearchOff SearchSetting = "off"
)

// Known reports whether s is one of the above.
func (s SearchSetting) Known() bool { return s == SearchOn || s == SearchOff }

// SearchState is how the search index stands.
type SearchState string

const (
	// SearchReady: every conversation is searched.
	SearchReady SearchState = "ready"
	// SearchBuilding: attn is still reading the transcripts, and finds what it
	// has read.
	SearchBuilding SearchState = "building"
	// SearchTurnedOff: config.yaml says search: off, and there is no index.
	SearchTurnedOff SearchState = "off"
	// SearchFailed: attn can't use the index, for the reason in Why.
	SearchFailed SearchState = "failed"
)

// SearchStatus is how the search index stands: its conversations, those whose
// text it alone still has (Alone), its size on disk, when it last took in what
// was written (UpdatedAt), and how many transcripts it couldn't read, which it
// tries again. Harnesses are those whose conversations it takes in.
type SearchStatus struct {
	State         SearchState `json:"state"`
	Why           string      `json:"why,omitempty"`
	Conversations int         `json:"conversations"`
	Alone         int         `json:"alone"`
	Messages      int         `json:"messages"`
	Bytes         int64       `json:"bytes"`
	UpdatedAt     time.Time   `json:"updated_at,omitzero"`
	Unread        int         `json:"unread,omitempty"`
	Harnesses     []string    `json:"harnesses,omitempty"`
}

// Searched says which conversations a search goes through, by its harnesses that
// are installed, or all of them where none is.
func (s *Status) Searched() string {
	ids := []string{HarnessClaude}
	if s.Search != nil && len(s.Search.Harnesses) > 0 {
		ids = s.Search.Harnesses
	}
	missing := func(id string) bool {
		return slices.ContainsFunc(s.Harnesses, func(h HarnessStatus) bool { return h.ID == id && h.Missing })
	}
	if here := slices.DeleteFunc(slices.Clone(ids), missing); len(here) > 0 {
		ids = here
	}
	words := make([]string, len(ids))
	for i, id := range ids {
		words[i] = HarnessWord(id)
	}
	return "every " + strings.Join(words, " and ") + " conversation on this machine"
}

// SearchNote is what a search of conversations may have missed, and why; ""
// where it missed nothing.
func SearchNote(state SearchState, why string) string {
	switch state {
	case SearchReady:
		return ""
	case SearchBuilding:
		return "not every conversation is searched yet: " + cmp.Or(why, "attn is still reading them")
	case SearchTurnedOff:
		return "conversations aren't searched: config.yaml says search: off"
	case SearchFailed:
	}
	return "conversations aren't searched: " + why
}

// SaidLine is the line around a message's best match, with where the searched
// words are in it (Marks, each from one rune up to another), and the message
// it is in: its record in the transcript of Session, or of Item, a subagent of
// that conversation's.
type SaidLine struct {
	Session string     `json:"session_id"`
	Item    string     `json:"item,omitempty"`
	Record  string     `json:"record"`
	Kind    RecordKind `json:"kind"`
	At      time.Time  `json:"at,omitzero"`
	Line    string     `json:"line"`
	Marks   [][2]int   `json:"marks"`
}

// Who is whose words s are, in a conversation of harness's.
func (s SaidLine) Who(harness string) string {
	switch {
	case s.Item != "":
		return "subagent"
	case s.Kind == RecordPrompt:
		return "you"
	}
	return cmp.Or(HarnessWordsOf(harness).Command, harness)
}

// FoundConversation is a conversation a search found. Agent is whose it is, ""
// for one attn never knew, and AgentTitle and OnBoard are that agent's; Current
// means it is the one that agent is in, not one before it. Folder is what a
// card calls the one it was in, whose path is Cwd.
// Matches counts its messages that match, and Said has the best of them.
// Resume is how to go on with one attn never knew, for you to run; empty where
// attn's agent is what to resume, or nothing is left to.
type FoundConversation struct {
	Harness    string     `json:"harness"`
	SessionID  string     `json:"session_id"`
	Title      string     `json:"title"`
	Folder     string     `json:"folder"`
	Cwd        string     `json:"cwd"`
	LastAt     time.Time  `json:"last_at,omitzero"`
	Source     SaidSource `json:"source"`
	Agent      string     `json:"agent,omitempty"`
	AgentTitle string     `json:"agent_title,omitempty"`
	OnBoard    bool       `json:"on_board,omitempty"`
	Current    bool       `json:"current,omitempty"`
	Matches    int        `json:"matches"`
	Said       []SaidLine `json:"said"`
	Resume     []string   `json:"resume,omitempty"`
}

// Name is what every client calls f: its agent's title, else its own.
func (f FoundConversation) Name() string {
	switch {
	case f.AgentTitle != "":
		return f.AgentTitle
	case f.Title != "":
		return f.Title
	}
	return "untitled"
}

// Found is GET /v1/search: the conversations where one message holds each
// searched word, the last spoken in first, up to a limit of the Matching.
// Note says what the search may have missed.
type Found struct {
	Search        string              `json:"search"`
	Matching      int                 `json:"matching"`
	Conversations []FoundConversation `json:"conversations"`
	State         SearchState         `json:"state"`
	Note          string              `json:"note,omitempty"`
}

// ResumeCommands are the shell commands that resume a harness's conversation
// session in folder; none for a harness attn can't say it of.
func ResumeCommands(harness, session, folder string) []string {
	if harness != HarnessClaude || folder == "" {
		return nil
	}
	return Agent{Harness: harness, SessionID: session, Cwd: folder}.PickUp()
}

// Words is how the search index stands, as the doctor and status say it at
// now.
func (s SearchStatus) Words(now time.Time) string {
	if s.State == SearchTurnedOff || s.State == SearchFailed {
		return SearchNote(s.State, s.Why)
	}
	words := fmt.Sprintf("%d conversations, %s", s.Conversations, FormatBytes(uint64(max(s.Bytes, 0))))
	if s.State == SearchBuilding {
		return words + " · still reading the transcripts"
	}
	if !s.UpdatedAt.IsZero() {
		words += " · up to date " + FormatSince(now.Sub(s.UpdatedAt)) + " ago"
	}
	return words
}
