// Package codex is attn's adapter of OpenAI's Codex CLI, as of Codex 0.180.0.
// A session is a run of its TUI's process where that runs its own threads
// (codex --no-daemon), and else a thread of the daemon every plain codex
// shares (codex:<thread id>), whose TUI is told where it can be (placing.go).
// The files and processes say which there are (observe.go); attn's hooks, and
// the end of each thread's rollout, what they are doing (hooks.go, state.go).
//
// It changes nothing in Codex's home but attn's own hooks (install.go). It runs
// Codex as the agents you ask for (launch.go), and to ask it whether you trust
// those hooks (trust.go) and how much of its account's limits is used
// (metering.go).
//
// Codex's files also hold what attn must never keep, show or log: its
// system prompt and developer messages, encrypted reasoning, and the ids of
// the user and account that made a thread. So each read decodes the fields
// it names and no others, and an error says neither a path nor a value.
package codex

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"regexp"
	"sync"
	"sync/atomic"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
)

// ID names Codex in the node contract.
const ID = model.HarnessCodex

// uuidPattern is the shape of Codex's ids: threads, rollouts and turns.
const uuidPattern = `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`

var threadID = regexp.MustCompile(`^` + uuidPattern + `$`)

// Reader reads one Codex home (~/.codex). It is safe for concurrent use.
type Reader struct {
	home string
	log  *slog.Logger
	// waiting counts reads waiting for a transcript to grow; warned is when
	// the log last said that one was refused, in Unix nanoseconds.
	waiting atomic.Int32
	warned  atomic.Int64
	// indexing is held while Codex's index is read, and guards the cached
	// index snapshot and schema verification state.
	indexing      sync.Mutex
	indexStamp    string
	indexRows     []Thread
	indexSchemaOK string
	// origins keeps what the first line of each rollout read says, by its id.
	originsMu sync.Mutex
	origins   map[string]origin
	// listed are the rollouts as of listedAt, for reads of many
	// conversations' files in a row.
	listedMu sync.Mutex
	listed   rollouts
	listedAt time.Time
	// spokenLast is what there was to index as it was last listed.
	spokenMu   sync.Mutex
	spokenLast spokenThreads
	// statement, for tests, sees each SQL statement run.
	statement func(query string)
	// openFiles lists what a process holds open (platform.OpenFiles).
	openFiles func(pid int) ([]platform.OpenFile, error)
	now       func() time.Time
}

// NewReader returns a Reader of the Codex home at home, logging to log
// (slog.Default when nil).
func NewReader(home string, log *slog.Logger) *Reader {
	if log == nil {
		log = slog.Default()
	}
	return &Reader{home: home, log: log, origins: map[string]origin{}, openFiles: platform.OpenFiles, now: time.Now}
}

// pathless strips the path the os package puts in err: one under Codex's
// home names the user and the thread, which no log or response may hold.
func pathless(err error) error {
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		return fmt.Errorf("%s a Codex file: %w", pe.Op, pe.Err)
	}
	if le, ok := errors.AsType[*os.LinkError](err); ok {
		return fmt.Errorf("%s a Codex file: %w", le.Op, le.Err)
	}
	return err
}

// parseTime parses a line's timestamp; zero when it has none attn reads.
func parseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// fromMillis is the time ms after the epoch; zero for none.
func fromMillis(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}
