package store

import (
	"context"
	"errors"
	"time"

	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/model"
)

// The chief's memory and desks, as attn.db keeps them: notes in a log per
// scope with an index over their words, summaries over each log, a row per
// desk conversation, and your looks. memory.Log is what a view reads.

// NewNote is a note to append to its scope's log: its line, already cleaned
// and scrubbed, who wrote it and where it came from.
type NewNote struct {
	Scope  memory.Scope
	At     time.Time
	Text   string
	Source memory.Source
	Ref    string
}

// MemoryNote is a note as kept: its row id (the cursor recall and the
// listing read on from), its scope and where it came from.
type MemoryNote struct {
	ID    int64
	Scope memory.Scope
	Ref   string
	memory.Note
}

// NoteCounts is the notes written at or after a time, by source and in
// all, forgotten ones too; and the notes kept, forgotten ones left out.
type NoteCounts struct {
	BySource map[memory.Source]int
	Since    int
	Kept     int
}

// Child is a half of a due summary as the compactor reads it: a note's line
// (Forgotten once forgotten) or a summary's (Merged unless it is due too).
type Child struct {
	Node      memory.Node
	Text      string
	Merged    bool
	Forgotten bool
}

// DueNode is a summary due a merge: its place, its generation (a merge
// lands only at the one it read), when it came due, how many answers in a
// row were refused for it, and its two halves.
type DueNode struct {
	Scope    memory.Scope
	Node     memory.Node
	Gen      int
	DueAt    time.Time
	Refused  int
	Children [2]Child
}

// Merge is a summary's line, written only where its generation is still
// the one read.
type Merge struct {
	Scope memory.Scope
	Node  memory.Node
	Gen   int
	Text  string
	Model string
	At    time.Time
}

// ScopeCount is a scope's notes, and those forgotten among them.
type ScopeCount struct {
	Scope     memory.Scope
	Notes     int
	Forgotten int
}

// MemoryStats is memory at a glance: each scope's notes, the summaries due
// and since when the oldest was, and when the compactor last merged.
type MemoryStats struct {
	Scopes    []ScopeCount
	Due       int
	OldestDue time.Time
	MergedAt  time.Time
}

// ChiefDesk is a desk conversation, by the run that began it: its agent
// once known, when and why it began, how many of your notes its view was
// rendered from, the last record a handoff read (its time and id), how its
// handoff went as the next began and why, whether it began before attn
// kept memory, and when another took its place.
type ChiefDesk struct {
	Run          string
	Agent        string
	BeganAt      time.Time
	BeganWhy     model.BeganWhy
	WakeThrough  int
	HandedAt     time.Time
	HandedID     string
	Handoff      model.Handoff
	HandoffWhy   string
	BeforeMemory bool
	EndedAt      time.Time
}

// Handed is how far a handoff read a desk's conversation: the newest
// record's time and id.
type Handed struct {
	Run string
	At  time.Time
	ID  string
}

// Looks is your newest look, and when you last went away 6 hours or more
// (zero once a shift change or a prompt in the desk took that up).
type Looks struct {
	At   time.Time
	Away time.Time
}

// ErrCheckpointBusy means a reader held the write-ahead log, so a
// checkpoint couldn't empty it: try again later.
var ErrCheckpointBusy = errors.New("a reader holds attn.db's write-ahead log")

// Memory keeps the chief's memory and desks.
type Memory interface {
	// AddNotes appends notes in order, each at its scope's next place, makes
	// due the summaries each completes and, with handed, moves that desk's
	// handoff on, in one write. A note the same as one of its scope's last 10
	// isn't added again: it is answered with the one kept, repeat set.
	AddNotes(ctx context.Context, notes []NewNote, handed *Handed) (kept []MemoryNote, repeat []bool, err error)
	// NoteCounts counts the notes written at or after since, and the notes
	// kept, forgotten ones left out.
	NoteCounts(ctx context.Context, since time.Time) (NoteCounts, error)
	// Notes returns up to limit notes of scope ("" for every scope) with ids
	// below before (0 for the newest), newest first, forgotten ones too.
	Notes(ctx context.Context, scope memory.Scope, before int64, limit int) ([]MemoryNote, error)
	// Recall returns up to limit notes matching match (memory.Match's), of
	// scope ("" for every scope), ids below before (0 for the newest),
	// newest first.
	Recall(ctx context.Context, match string, scope memory.Scope, before int64, limit int) ([]MemoryNote, error)
	// Log returns scope's notes and summaries.
	Log(ctx context.Context, scope memory.Scope) (memory.Log, error)
	// WakeLines builds scope's wake view (through notes, all when < 0) in at
	// most budget lines by reading only the needed summary and boundary rows.
	WakeLines(ctx context.Context, scope memory.Scope, through, budget int) ([]memory.Line, error)
	// ZoomLines returns node's two children in scope as view lines without
	// loading the full log, or ErrNotFound if scope does not cover node.
	ZoomLines(ctx context.Context, scope memory.Scope, node memory.Node) ([]memory.Line, error)
	// MemoryStats is memory at a glance.
	MemoryStats(ctx context.Context) (MemoryStats, error)
	// DueNodes returns up to limit summaries due, bottom-up and oldest first
	// within a level.
	DueNodes(ctx context.Context, limit int) ([]DueNode, error)
	// Merge writes merges where their generations hold, and counts a refusal
	// for each of refused where its generation holds; it returns how many
	// merges landed.
	Merge(ctx context.Context, merges []Merge, refused []Merge) (int, error)
	// Forget empties the note at pos in scope, makes every summary above it
	// due again (forgotten at once where both its halves are), and optimizes
	// the index, so its words are in no row, summary or index segment;
	// false for a note already forgotten. ErrNotFound for none.
	Forget(ctx context.Context, scope memory.Scope, pos int, at time.Time) (bool, error)
	// ForgetScope deletes scope's notes and summaries, its log beginning
	// again at 0, and ForgetAll every scope's; each returns the notes it
	// took that were still kept, those forgotten before left out.
	ForgetScope(ctx context.Context, scope memory.Scope) (int, error)
	ForgetAll(ctx context.Context) (int, error)
	// Checkpoint copies the write-ahead log into attn.db and empties it, or
	// returns ErrCheckpointBusy.
	Checkpoint(ctx context.Context) error
	// ChiefDesks returns every desk conversation, the newest first.
	ChiefDesks(ctx context.Context) ([]ChiefDesk, error)
	// EndChiefDesk records that another desk took the place of agent's at
	// at, its handoff as it went, and HandOff records a handoff's end alone.
	EndChiefDesk(ctx context.Context, agent string, at time.Time) error
	HandOff(ctx context.Context, run string, h model.Handoff, why string) error
	// ResumeChiefDesk records that agent's earlier desk begins again at at,
	// as you asked: its shift is judged from then.
	ResumeChiefDesk(ctx context.Context, agent string, at time.Time) error
	// HandoffLines counts the notes each desk conversation's handoffs wrote,
	// by its session id.
	HandoffLines(ctx context.Context) (map[string]int, error)
}
