package model

import (
	"cmp"
	"strings"
)

// ProblemHostOlder refuses a search of a transcript on a host whose attn is
// from before it. The detail says so.
const ProblemHostOlder = "urn:attn:problem:host-older"

// ProblemNotSearched refuses a search of a transcript of a harness that attn
// can't search yet. The detail names it.
const ProblemNotSearched = "urn:attn:problem:not-searched"

// ProblemTooLong refuses a search of a transcript that is too long to search in the
// time there is. The same search again would be refused too.
const ProblemTooLong = "urn:attn:problem:too-long-to-search"

// MaxMatches is the most matches a search of a transcript answers with.
const MaxMatches = 10_000

// Matches is GET /v1/agents/{id}/transcript/matches: the records of a
// conversation, or of Item, a piece of its background work, that hold every
// word searched for. Matches are the last MaxMatches of them, oldest first, or
// fewer where the text of their passages is too much; Total counts all, and
// InTools those that are tool calls. Search on from End, with after, for what is
// written since: an earlier call that got its result since is then among the
// matches, though it was before. More means the search ran out of time, and
// stopped at End. TooLong is how many lines of the transcript are too long to
// search. Reset means the transcript was replaced or truncated, so the matches
// are of the whole of it. Missing and Indexed are as a Transcript's.
type Matches struct {
	Agent     string  `json:"agent,omitempty"`
	SessionID string  `json:"session_id"`
	Item      string  `json:"item,omitempty"`
	Matches   []Match `json:"matches"`
	Total     int     `json:"total"`
	InTools   int     `json:"in_tools,omitempty"`
	End       string  `json:"end,omitempty"`
	More      bool    `json:"more,omitempty"`
	TooLong   int     `json:"too_long,omitempty"`
	Reset     bool    `json:"reset,omitempty"`
	Missing   bool    `json:"missing,omitempty"`
	Indexed   bool    `json:"indexed,omitempty"`
}

// Match is a record that holds every word searched for, by its ID. Tool says it
// is a tool call. Past is where the words are past what the record shows.
type Match struct {
	Record string   `json:"record"`
	Tool   bool     `json:"tool,omitempty"`
	Past   *Passage `json:"past,omitempty"`
}

// Passage is some lines of a message, of a tool's output or, with Input, of
// what it was given, past what its record shows: Line is the first of them,
// from 1, and Of how many there are in all. A longer line than a record shows
// is cut around the words.
type Passage struct {
	Input bool     `json:"input,omitempty"`
	Line  int      `json:"line"`
	Of    int      `json:"of"`
	Lines []string `json:"lines"`
}

// MatchQuery searches a transcript for Search's words, as a search of the
// conversations does, from its beginning or from After, an End. Host, Session
// and Item are as a TranscriptQuery's.
type MatchQuery struct {
	Search  string
	Host    string
	Session string
	Item    string
	After   string
}

// CompareRecords orders the ids of two records of a transcript as they are in
// it: negative where a's comes first. An id is two whole numbers with a dot
// between.
func CompareRecords(a, b string) int {
	a, inA, _ := strings.Cut(a, ".")
	b, inB, _ := strings.Cut(b, ".")
	return cmp.Or(compareNumbers(a, b), compareNumbers(inA, inB))
}

// compareNumbers compares two numbers in digits, neither begun with a zero.
func compareNumbers(a, b string) int {
	return cmp.Or(cmp.Compare(len(a), len(b)), strings.Compare(a, b))
}
