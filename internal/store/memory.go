package store

import (
	"context"
	"errors"
	"time"

	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/model"
)

// The chief's memory and desks, as attn.db keeps them: notes in a log per
// scope with an index over their words, and a row per desk conversation.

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

// ScopeCount is a scope's notes, and those forgotten among them.
type ScopeCount struct {
	Scope     memory.Scope
	Notes     int
	Forgotten int
}

// ChiefDesk is a desk conversation, by the run that began it: its agent
// once known, when it began, how many of your notes its view was rendered
// from, and when another took its place.
type ChiefDesk struct {
	Run         string
	Agent       string
	BeganAt     time.Time
	WakeThrough int
	EndedAt     time.Time
}

// ErrCheckpointBusy means a reader held the write-ahead log, so a
// checkpoint couldn't empty it: try again later.
var ErrCheckpointBusy = errors.New("a reader holds attn.db's write-ahead log")

// InstructionsVersion is the chief's instructions as they were from At on: their
// whole text, who wrote it, and why.
type InstructionsVersion struct {
	Version int64
	At      time.Time
	Text    string
	By      model.Author
	Why     string
}

// ByHand reports whether v was found in the file, not written there by attn.
func (v InstructionsVersion) ByHand() bool { return v.By == model.AuthorYou && v.Why == "" }

// TaskTally counts tasks that ended: all of them, those in which you wrote to the
// agent or answered the chief about it, and those dropped.
type TaskTally struct{ Ended, Needed, Dropped int }

// Instructions keeps the versions of the chief's instructions.
type Instructions interface {
	// NewestInstructions returns the newest most versions, newest first.
	NewestInstructions(ctx context.Context, most int) ([]InstructionsVersion, error)
	// TasksUnder tallies the tasks given in [from, to) that ended, to the
	// present where to is zero.
	TasksUnder(ctx context.Context, from, to time.Time) (TaskTally, error)
}

// Memory keeps the chief's memory and desks.
type Memory interface {
	// AddNote appends n at its scope's next place. A note the same as one of
	// its scope's last 10 isn't added again: it is answered with the one kept,
	// repeat true.
	AddNote(ctx context.Context, n NewNote) (kept MemoryNote, repeat bool, err error)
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
	// NewestNotes returns up to limit of scope's notes at places below through
	// (every place when < 0), newest first and forgotten ones left out, and how
	// many older ones there are.
	NewestNotes(ctx context.Context, scope memory.Scope, through, limit int) (notes []MemoryNote, older int, err error)
	// NoteScopes counts each scope's notes.
	NoteScopes(ctx context.Context) ([]ScopeCount, error)
	// Forget empties the note at pos in scope and optimizes the index, so its
	// words are in no row or index segment; false for a note already
	// forgotten. ErrNotFound for none.
	Forget(ctx context.Context, scope memory.Scope, pos int, at time.Time) (bool, error)
	// ForgetScope deletes scope's notes, its log beginning again at 0, and
	// ForgetAll every scope's; each returns the notes it took that were still
	// kept, those forgotten before left out.
	ForgetScope(ctx context.Context, scope memory.Scope) (int, error)
	ForgetAll(ctx context.Context) (int, error)
	// Checkpoint copies the write-ahead log into attn.db and empties it, or
	// returns ErrCheckpointBusy.
	Checkpoint(ctx context.Context) error
	// ChiefDesks returns every desk conversation, the newest first.
	ChiefDesks(ctx context.Context) ([]ChiefDesk, error)
	// EndChiefDesk records that another desk took the place of agent's at
	// at, and ResumeChiefDesk that agent's earlier desk begins again at at, as
	// you asked.
	EndChiefDesk(ctx context.Context, agent string, at time.Time) error
	ResumeChiefDesk(ctx context.Context, agent string, at time.Time) error
}
