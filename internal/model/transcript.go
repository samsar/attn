package model

import (
	"fmt"
	"time"
)

// RecordKind is what a transcript record shows. Thinking, and the records
// Claude Code keeps for itself (attachments, titles, modes, snapshots),
// aren't records.
type RecordKind string

const (
	// RecordPrompt is what you typed: a prompt, a slash command or a
	// shell command (!), including while Claude worked.
	RecordPrompt RecordKind = "prompt"
	RecordText   RecordKind = "text"
	// RecordTool is a tool call, with its result once it has one.
	RecordTool RecordKind = "tool"
	// RecordNotice is what Claude Code says beside the conversation.
	RecordNotice RecordKind = "notice"
	// RecordOutput is a line of a background command's output, read in
	// place of a transcript.
	RecordOutput RecordKind = "output"
)

// NoticeKind is what a notice says.
type NoticeKind string

const (
	NoticeCompacted   NoticeKind = "compacted"   // the conversation was compacted
	NoticeInterrupted NoticeKind = "interrupted" // you interrupted Claude
	NoticeError       NoticeKind = "error"       // an API error, or a refusal
	NoticeTask        NoticeKind = "task"        // a background task ended
	NoticeOutput      NoticeKind = "output"      // what a slash or shell command printed
	NoticeInfo        NoticeKind = "info"        // anything else Claude Code says
)

// Record is one transcript record, as every client shows it. Text keeps
// its lines and is truncated past a record's limit (Cut).
type Record struct {
	// ID is stable as the transcript grows, so a later page's Updates can
	// name it.
	ID     string     `json:"id"`
	At     time.Time  `json:"at,omitzero"`
	Kind   RecordKind `json:"kind"`
	Notice NoticeKind `json:"notice,omitempty"`
	Text   string     `json:"text,omitempty"`
	Cut    bool       `json:"cut,omitempty"`
	Tool   *ToolCall  `json:"tool,omitempty"`
	// Suggested means a prompt you sent was the harness's words, which it
	// suggested and you took.
	Suggested bool `json:"suggested,omitempty"`
}

// ToolCall is one tool call. Input is its argument on one line (the
// command, the file, the pattern); Result is nil until the tool answers.
type ToolCall struct {
	Name   string      `json:"name"`
	Input  string      `json:"input,omitempty"`
	Result *ToolResult `json:"result,omitempty"`
}

// ToolResult is what a tool gave back: its line count and first lines.
// Error means it failed or was refused. TooLong means it was too big to
// read at all; only its size (Bytes) is known.
type ToolResult struct {
	Error   bool     `json:"error,omitempty"`
	Lines   int      `json:"lines"`
	Head    []string `json:"head,omitempty"`
	TooLong bool     `json:"too_long,omitempty"`
	Bytes   int64    `json:"bytes,omitempty"`
}

// Summary is r folded to one line.
func (r ToolResult) Summary() string {
	switch {
	case r.TooLong:
		return FormatBytes(uint64(max(r.Bytes, 0))) + " of output, too long to show"
	case r.Lines == 0:
		return "(no output)"
	case r.Lines == 1 && len(r.Head) == 1:
		return r.Head[0]
	}
	return fmt.Sprintf("%d lines", r.Lines)
}

// Transcript is GET /v1/agents/{id}/transcript: a window of a
// conversation, oldest first. Page back with before=Start ("" at the
// beginning) and follow with after=End. When following, Updates are
// earlier records that changed (a tool call that got its result). More means
// others follow End already. Reset means the transcript was replaced or
// truncated, or no longer has the record asked for, so Records, those at its
// end, replace what was shown. Item is a piece of background work read instead: a subagent
// or workflow agent's transcript, or a command's output. KeptAt means
// Claude deleted the transcript, found so at DeletedAt, and this is attn's
// copy, made at KeptAt. Indexed means neither is left, and Records are the
// prompts and replies the search index kept; or, with Apart, that the host of that name,
// which has the transcript, isn't answering (IndexedWords). Agent is "" for a
// conversation of no agent's.
type Transcript struct {
	Agent     string   `json:"agent,omitempty"`
	SessionID string   `json:"session_id"`
	Item      string   `json:"item,omitempty"`
	Records   []Record `json:"records"`
	Updates   []Record `json:"updates,omitempty"`
	Start     string   `json:"start,omitempty"`
	End       string   `json:"end,omitempty"`
	More      bool     `json:"more,omitempty"`
	Reset     bool     `json:"reset,omitempty"`
	Missing   bool     `json:"missing,omitempty"`

	KeptAt    time.Time `json:"kept_at,omitzero"`
	DeletedAt time.Time `json:"deleted_at,omitzero"`
	Indexed   bool      `json:"indexed,omitempty"`
	Apart     string    `json:"apart,omitempty"`
}

// TranscriptQuery asks for a window before a cursor (or the end), around a
// record by its ID (At), or after a cursor, waiting up to Wait for something
// new. An empty Session means the current conversation; Host is the host a
// conversation of no agent's is on, "" for this machine; Item is a WorkItem's
// ID to read instead, of that conversation; Limit 0 means the daemon's
// default.
type TranscriptQuery struct {
	Host    string
	Session string
	Item    string
	Before  string
	After   string
	At      string
	Limit   int
	Wait    time.Duration
}
