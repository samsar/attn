package model

import "time"

// The chief of staff's memory, as the API serves it: notes in a log per
// scope (you, or a project's folder), summaries over them, and the view a
// desk begins from.

// MemoryScope is one scope's log: its notes, those forgotten among them.
type MemoryScope struct {
	Scope     string `json:"scope"`
	Notes     int    `json:"notes"`
	Forgotten int    `json:"forgotten"`
}

// Memory is GET /v1/memory: each scope's notes, the summaries due, when
// the compactor last merged and why it waits, why memory's errands don't
// run (Off), and why a note would be refused now (Full).
type Memory struct {
	Seq      uint64        `json:"seq"`
	Scopes   []MemoryScope `json:"scopes"`
	Notes    int           `json:"notes"`
	Due      int           `json:"due"`
	MergedAt time.Time     `json:"merged_at,omitzero"`
	Waits    string        `json:"waits,omitempty"`
	Off      string        `json:"off,omitempty"`
	Full     string        `json:"full,omitempty"`
	// Unreached is what a forget doesn't reach, in words.
	Unreached string `json:"unreached"`
}

// MemoryNote is one note: its scope and place in the scope's log, when, who
// wrote it, and its line ("" once forgotten).
type MemoryNote struct {
	Scope     string    `json:"scope"`
	Pos       int       `json:"pos"`
	At        time.Time `json:"at"`
	Source    string    `json:"source"`
	Text      string    `json:"text"`
	Forgotten bool      `json:"forgotten,omitempty"`
}

// NotesQuery is GET /v1/memory/notes' query: Q's words (each a prefix,
// every one required; every note newest first without it), one scope, the
// cursor an earlier answer gave, and how many (50 at most).
type NotesQuery struct {
	Q      string
	Scope  string
	Before string
	Limit  int
}

// MemoryNotes is GET /v1/memory/notes: notes newest first, recall's
// matches where asked; Before reads on.
type MemoryNotes struct {
	Notes  []MemoryNote `json:"notes"`
	Before string       `json:"before,omitempty"`
}

// MemoryLine is a line of a view: a note whole, a summary of its node's
// notes, or notes with no line yet (pending). Level and Idx place it for
// memory_zoom; FromPos and ToPos are the notes it covers, both counted.
type MemoryLine struct {
	Scope   string    `json:"scope"`
	Kind    string    `json:"kind"`
	Level   int       `json:"level"`
	Idx     int       `json:"idx"`
	FromPos int       `json:"from_pos"`
	ToPos   int       `json:"to_pos"`
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
	Source  string    `json:"source,omitempty"`
	Text    string    `json:"text"`
	// Line is the line as the desk reads it, its place first.
	Line string `json:"line"`
}

// MemoryWake is GET /v1/memory/wake: your view, a project's beside it if
// asked, and the projects with notes.
type MemoryWake struct {
	Lines    []MemoryLine  `json:"lines"`
	Projects []MemoryScope `json:"projects"`
}

// MemoryZoom is GET /v1/memory/zoom: a summary's two halves.
type MemoryZoom struct {
	Children []MemoryLine `json:"children"`
}

// NoteRequest is POST /v1/memory/notes: a line into a scope's log (yours
// when empty).
type NoteRequest struct {
	Scope string `json:"scope,omitempty"`
	Text  string `json:"text"`
}

// NoteAnswer is the note a POST /v1/memory/notes kept, Repeat where it was
// kept already.
type NoteAnswer struct {
	Note   MemoryNote `json:"note"`
	Repeat bool       `json:"repeat,omitempty"`
}

// ForgetRequest is POST /v1/memory/forget: one note (Scope and Pos), a
// scope whole (Scope alone), or All.
type ForgetRequest struct {
	Scope string `json:"scope,omitempty"`
	Pos   *int   `json:"pos,omitempty"`
	All   bool   `json:"all,omitempty"`
}

// Forgotten is how many notes a forget took, and what it can't reach.
type Forgotten struct {
	Notes     int    `json:"notes"`
	Unreached string `json:"unreached"`
}

// ProblemMemoryFull refuses a note past a cap: the chief's 3 a turn or 30
// a day, 200 a day in all, or 100,000 kept. The detail says which.
const ProblemMemoryFull = "urn:attn:problem:memory-full"
