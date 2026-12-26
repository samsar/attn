package store

import (
	"context"
	"errors"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
)

// ErrSearchDamaged means the search index can't be read as one: it is to be
// deleted and built again.
var ErrSearchDamaged = errors.New("the search index is damaged")

// SearchIndex keeps what was said in every conversation, and finds words in
// it: a cache of the transcripts apart from attn.db, except for the text of
// conversations whose transcripts are gone. An error wraps ErrSearchDamaged
// when the index itself is at fault, and never holds text or searched words.
type SearchIndex interface {
	// SearchFiles returns how far each transcript was read.
	SearchFiles(ctx context.Context) ([]SearchFile, error)
	// PutSaid records a part read of f's transcript, as far as f.Place. With
	// afresh it takes the place of all read of f before, as a subagent's always
	// does. A part that leaves the conversation out drops all said in it.
	PutSaid(ctx context.Context, f SearchFile, part harness.SaidPart, afresh bool) error
	// KeepHarnesses deletes all that is of any harness but ids.
	KeepHarnesses(ctx context.Context, ids []string) error
	// PutSources records where each conversation can be read now, by session:
	// those not named, nowhere when sources are all there are, else where they
	// could be before.
	PutSources(ctx context.Context, sources map[string]model.SaidSource, all bool) error
	// PutWhole records that every transcript had been read at at, and
	// SearchStats returns it with the index's numbers.
	PutWhole(ctx context.Context, at time.Time) error
	SearchStats(ctx context.Context) (SearchStats, error)
	// FindSaid returns the messages that match, an FTS5 query (memory.Match),
	// up to each of a conversation's, the best first, of up to limit
	// conversations (0 for all), the last spoken in first; and how many
	// conversations match.
	FindSaid(ctx context.Context, match string, each, limit int) ([]SaidHit, int, error)
	// SaidIn returns the harness and folder of session, a conversation the index
	// holds, or ErrNotFound.
	SaidIn(ctx context.Context, session string) (harnessID, folder string, err error)
	// SaidAround returns a page of what was said in session, or in item, a
	// subagent of its: up to limit messages before one, after one, or around
	// record, else the last.
	SaidAround(ctx context.Context, session, item string, q SaidQuery) (SaidPage, error)
	Close() error
}

// SearchFile is how far a transcript, a conversation's or its subagent Item's,
// was read: the file, its size when last looked at, and Place, where the next
// read begins. A copy attn keeps has no Device or Inode. Placed says that the
// conversation's folder was read, and with it whether it is left out; LeftOut
// marks one the index leaves out.
type SearchFile struct {
	Harness string
	Session string
	Item    string
	Device  uint64
	Inode   uint64
	Size    int64
	Place   int64
	Placed  bool
	LeftOut bool
}

// SearchStats is the index's numbers: its conversations, those among them
// whose text it alone still has, its messages, its size on disk, and when
// every transcript had been read, zero before the first time.
type SearchStats struct {
	Conversations int
	Alone         int
	Messages      int
	Bytes         int64
	WholeAt       time.Time
}

// SaidHit is a message found, with its conversation: its title and folder,
// when it was last spoken in, where it can be read, and how many of its
// messages match. Score is how well this one does: the lower, the better.
type SaidHit struct {
	Harness string
	Session string
	Title   string
	Folder  string
	LastAt  time.Time
	Source  model.SaidSource
	Matches int
	Score   float64
	Item    string
	harness.Said
}

// SaidQuery asks for a page of a conversation's messages, its last unless it has
// one of Before and After, ids SaidPage gave, Record, a transcript record's id,
// and First, for the first.
type SaidQuery struct {
	Before int64
	After  int64
	Record string
	First  bool
	Limit  int
}

// SaidPage is a page of what was said, oldest first. First and Last are the
// ids of its ends, 0 where it is empty; Earlier and Later say there is more
// before and after it.
type SaidPage struct {
	Said           []harness.Said
	First, Last    int64
	Earlier, Later bool
}
