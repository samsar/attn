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
	// KeepHarnesses deletes all that is of any harness but ids, on every machine,
	// and KeepHosts all that was said on any host but names: this machine's stays.
	KeepHarnesses(ctx context.Context, ids []string) error
	KeepHosts(ctx context.Context, names []string) error
	// PutSources records where each of host's conversations can be read now, by
	// session. One not named is as unlisted says of its harness, or, of a harness
	// that isn't in it, where it was before.
	PutSources(ctx context.Context, host string, sources map[string]model.SaidSource, unlisted map[string]Unlisted) error
	// PutWhole records that every transcript on host had been read at at, and
	// SearchStats returns it with the index's numbers.
	PutWhole(ctx context.Context, host string, at time.Time) error
	SearchStats(ctx context.Context) (SearchStats, error)
	// FindSaid returns the messages that match, an FTS5 query (memory.Match),
	// up to each of a conversation's, the best first, of up to limit
	// conversations (0 for all), the last spoken in first; and how many
	// conversations match.
	FindSaid(ctx context.Context, match string, each, limit int) ([]SaidHit, int, error)
	// PromptsSince returns what you typed in every conversation at or after since,
	// the newest first, up to limit.
	PromptsSince(ctx context.Context, since time.Time, limit int) ([]SaidPrompt, error)
	// SaidIn returns what the index holds of c, or ErrNotFound.
	SaidIn(ctx context.Context, c ConversationKey) (SaidIn, error)
	// SaidAround returns a page of what was said in c, or in item, a subagent of its: up to limit messages before one, after one, or around
	// record, else the last.
	SaidAround(ctx context.Context, c ConversationKey, item string, q SaidQuery) (SaidPage, error)
	Close() error
}

// ConversationKey names a conversation the index holds: its harness's id for it, and
// the host it is on, "" for this machine. A home folder kept on two machines has the
// same ids on both.
type ConversationKey struct{ Host, Session string }

// SaidIn is a conversation the index holds: its harness and folder, and where it can
// be read.
type SaidIn struct {
	Harness string
	Folder  string
	Source  model.SaidSource
}

// Unlisted is what a harness's list of its conversations, whole, says of one that
// isn't in it.
type Unlisted string

const (
	// UnlistedKept: its harness deletes them by age, so the index keeps its words,
	// alone.
	UnlistedKept Unlisted = "kept"
	// UnlistedDeleted: you deleted it, so it leaves the index.
	UnlistedDeleted Unlisted = "deleted"
)

// SearchFile is how far a transcript, a conversation's or its subagent Item's,
// was read: the file, its size when last looked at, and Place, where the next
// read begins. Host is where it is, "" for this machine. A copy attn keeps has no
// Device or Inode. Placed says that the conversation's folder was read, and with
// it whether it is left out; LeftOut marks one the index leaves out.
type SearchFile struct {
	Host    string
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
// whose text it alone still has, its messages, its size on disk, and by host, ""
// for this machine, when every transcript there had been read, absent before the
// first time.
type SearchStats struct {
	Conversations int
	Alone         int
	Messages      int
	Bytes         int64
	WholeAt       map[string]time.Time
}

// SaidHit is a message found, with its conversation: its title and folder,
// when it was last spoken in, where it can be read, and how many of its
// messages match. Score is how well this one does: the lower, the better.
type SaidHit struct {
	Host    string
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

// SaidPrompt is a prompt of yours, with its conversation.
type SaidPrompt struct {
	ConversationKey
	Harness string
	Title   string
	Folder  string
	Source  model.SaidSource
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
