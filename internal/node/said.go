package node

import (
	"context"
	"errors"
	"time"

	"github.com/samsar/attn/internal/model"
)

// Speaks is a node that gives what was said in the conversations its harnesses
// keep, for the control plane's index of it (internal/search): the words alone,
// as the harness's adapter reads them, never a transcript. Its Info has
// model.CapSaid. It reads only as it is asked.
type Speaks interface {
	// Spoken lists the transcripts of q.Harness's conversations, and of the
	// subagents each ran. ErrNoHarness for one that is off or not there,
	// ErrNotSearched for one attn can't read them of.
	Spoken(ctx context.Context, q SpokenQuery) (SpokenList, error)
	// ReadSaid reads what was said in the transcript q names from q.From on, giving
	// it to take in parts, as harness.Searched's ReadSaid does and failing as it
	// does: ErrPlaceNotOfFile too for a transcript that isn't there now.
	ReadSaid(ctx context.Context, q SaidQuery, take func(SaidPart) error) error
}

// SpokenQuery asks for a harness's transcripts. Known is the Mark of the list
// the asker has, "" for none.
type SpokenQuery struct {
	Harness string
	Known   string
}

// SpokenList is a harness's transcripts, a conversation's before those of its
// subagents; or Same, with nothing else: they are as the
// list asked about has them. Mark names the list.
type SpokenList struct {
	Same   bool
	Mark   string
	Spoken []Spoken
	// None means that nothing says what conversations there are: the harness
	// keeps none there, or where it keeps them is gone.
	None bool
	// Missed is why those listed may not be all, "" where they are.
	Missed string
	// DeletedByYou means that the harness deletes a conversation only when you
	// do.
	DeletedByYou bool
	// Unread counts the conversations whose subagents couldn't be listed.
	Unread int
}

// SaidQuery names a transcript as SpokenList had it, and the offset to read on
// from, 0 for its start.
type SaidQuery struct {
	Harness string
	Session string
	Item    string
	Device  uint64
	Inode   uint64
	From    int64
}

// Spoken is a conversation's transcript as it stands on disk, or, with Item,
// that of a subagent it ran, by its id. Size changes with every change to what it
// says: a file's size, or for a harness that keeps its conversations in a
// database, Device and Inode being that file's, a number that is at least any
// Offset read of it.
type Spoken struct {
	Session string
	Item    string
	Path    string `json:"-"` // which no other machine is told
	Device  uint64
	Inode   uint64
	Size    int64
	ModTime time.Time
}

// SaidPart is what a stretch of a transcript says, as far as Offset, where
// the next begins. Title, Named (a title the user gave, which wins) and
// Folder are as last said there, "" where it doesn't say. LeftOut means the
// conversation is one attn doesn't show. End marks the last part there is for
// now. Placed means that a later read goes on from Offset though no part gave the
// folder.
type SaidPart struct {
	Said    []Said
	Title   string
	Named   string
	Folder  string
	LeftOut bool
	Offset  int64
	End     bool
	Placed  bool
}

// Said is one message: a prompt of yours, or words of the harness's. Record
// is its transcript record's id (model.Record).
type Said struct {
	Record string
	Kind   model.RecordKind
	At     time.Time
	Text   string
}

// ErrPlaceNotOfFile means the file was replaced or cut short, so it is read
// again from the start.
var ErrPlaceNotOfFile = errors.New("the place to read on from isn't in this file as it is now")

// ErrTakenBack means that a rewind took back some of what was said before the place
// to read on from, so the transcript is read again from its start.
var ErrTakenBack = errors.New("some of what was said before the place to read on from was taken back")
