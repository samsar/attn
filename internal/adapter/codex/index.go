package codex

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/textutil"
)

// Codex indexes its threads in state_5.sqlite, which attn opens read-only
// for one short transaction at a time, naming each column it reads: the same
// rows hold whole prompts, and the ids of the user and account that made
// them, and other tables hold more. The 5 is the schema's version, so an
// index of another isn't found.

const indexFile = "state_5.sqlite"

// indexBusy is how long a read waits on Codex's lock before giving up.
const indexBusy = time.Second

// errNoIndex means there is no index, or not one of the form attn reads.
var errNoIndex = errors.New("no index of Codex's threads that attn can read")

// indexColumns are those each table must have, as queryThreads names them.
var indexColumns = []struct {
	table   string
	columns []string
}{
	{"threads", []string{
		"id", "source", "thread_source", "cwd", "name", "first_user_message", "agent_nickname", "model", "cli_version",
		"archived", "created_at_ms", "updated_at_ms",
	}},
	{"thread_spawn_edges", []string{"parent_thread_id", "child_thread_id"}},
}

const (
	queryColumns = `SELECT name FROM pragma_table_info(?)`
	// queryThreads takes no more of a first prompt than a title may need.
	queryThreads = `SELECT t.id, t.source, t.thread_source, t.cwd, t.name, substr(t.first_user_message, 1, 4000),
			t.agent_nickname, t.model, t.cli_version, t.archived, t.created_at_ms, t.updated_at_ms, e.parent_thread_id
		FROM threads t LEFT JOIN thread_spawn_edges e ON e.child_thread_id = t.id`
)

// indexSettled is how long state_5.sqlite and its WAL must be unmodified
// before a cached read is reused, guarding against WAL overwrite-from-zero
// within the same mtime tick.
const indexSettled = 5 * time.Second

// indexed lists the threads in Codex's index, as Threads does. An immutable
// read takes no lock, so if Codex opened the index meanwhile the read may
// have seen a write midway, and is done again. One read runs at a time:
// unopened closes a file of the index, which drops every lock this process
// has on it, those SQLite holds for another read included.
func (r *Reader) indexed(ctx context.Context) ([]Thread, error) {
	r.indexing.Lock()
	defer r.indexing.Unlock()
	path := filepath.Join(r.home, indexFile)
	stamp, dbID := indexFileStamp(path, r.now())
	if r.statement == nil && stamp != "" && stamp == r.indexStamp {
		return slices.Clone(r.indexRows), nil
	}
	immutable, err := unopened(path)
	if err != nil {
		return nil, err
	}
	threads, err := r.readIndex(ctx, path, immutable, dbID)
	if immutable {
		if still, statErr := unopened(path); statErr == nil && !still {
			threads, err = r.readIndex(ctx, path, false, dbID)
		}
	}
	if err == nil && r.statement == nil && stamp != "" {
		if after, _ := indexFileStamp(path, r.now()); after == stamp {
			r.indexStamp = stamp
			r.indexRows = slices.Clone(threads)
		}
	}
	return threads, indexError(err)
}

// indexFileStamp returns a settled fingerprint of path and its WAL (empty when
// recently written or unreadable) and a (dev, ino) identity for schema caching.
func indexFileStamp(path string, now time.Time) (settledStamp, dbID string) {
	info, err := os.Stat(path)
	if err != nil {
		return "", ""
	}
	dev, ino, ok := platform.FileID(info)
	if !ok {
		return "", ""
	}
	dbID = fmt.Sprintf("%d:%d", dev, ino)
	if now.Sub(info.ModTime()) < indexSettled {
		return "", dbID
	}
	var walPart string
	switch winfo, werr := os.Stat(path + "-wal"); {
	case errors.Is(werr, fs.ErrNotExist):
		walPart = "none"
	case werr != nil, now.Sub(winfo.ModTime()) < indexSettled:
		return "", dbID
	default:
		wdev, wino, wok := platform.FileID(winfo)
		if !wok {
			return "", dbID
		}
		walPart = fmt.Sprintf("%d:%d:%d:%d", wdev, wino, winfo.Size(), winfo.ModTime().UnixNano())
	}
	return fmt.Sprintf("%s:%d:%d|%s", dbID, info.Size(), info.ModTime().UnixNano(), walPart), dbID
}

// indexError is err as Threads returns it: whether the index is locked, or
// isn't a database attn can read.
func indexError(err error) error {
	e, ok := errors.AsType[*sqlite.Error](err)
	if !ok {
		return err
	}
	switch e.Code() & 0xff { // the primary code of an extended one
	case sqlite3.SQLITE_BUSY, sqlite3.SQLITE_LOCKED:
		return fmt.Errorf("%w: %w", node.ErrLocked, err)
	case sqlite3.SQLITE_NOTADB, sqlite3.SQLITE_CORRUPT:
		return fmt.Errorf("%w: %w", errNoIndex, err)
	}
	return err
}

// walFormat, at walFormatAt in a database's header, means it is in WAL mode.
const (
	walFormat   = 2
	walFormatAt = 18
)

// unopened reports whether no Codex has the index at path open, so that it
// can be read as an immutable file. Any other read of a database in WAL
// mode would create its log and leave it, in Codex's home. The log is there
// while a Codex has the index open, and may be once none does; a read then
// takes SQLite's locks, which are in a file beside it. In any other mode,
// which Codex can be moved to, nothing says whether one has it open, and a
// read leaves nothing.
func unopened(path string) (_ bool, err error) {
	f, _, err := openRegular(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("%w: there is no %s", errNoIndex, indexFile)
	}
	if err != nil {
		return false, pathless(err)
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	var header [walFormatAt + 1]byte
	if _, err := io.ReadFull(f, header[:]); err != nil {
		return false, fmt.Errorf("%w: %s is no database", errNoIndex, indexFile)
	}
	if header[walFormatAt] != walFormat {
		return false, nil
	}
	_, err = os.Stat(path + "-wal")
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	return false, pathless(err)
}

func (r *Reader) readIndex(ctx context.Context, path string, immutable bool, dbID string) (_ []Thread, err error) {
	if strings.ContainsAny(path, "?#") {
		return nil, errors.New("open Codex's index: its path holds a ? or a #, which the SQLite driver reads as its options")
	}
	options := url.Values{"mode": {"ro"}, "_pragma": {"query_only(1)", fmt.Sprintf("busy_timeout(%d)", indexBusy.Milliseconds())}}
	if immutable {
		options.Set("immutable", "1")
	}
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?"+options.Encode())
	if err != nil {
		return nil, fmt.Errorf("open Codex's index: %w", err)
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	db.SetMaxOpenConns(1)
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("read Codex's index: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // a read transaction's end carries nothing to act on
	if r.statement != nil || dbID == "" || dbID != r.indexSchemaOK {
		if err := r.checkIndex(ctx, tx); err != nil {
			return nil, err
		}
		if r.statement == nil && dbID != "" {
			r.indexSchemaOK = dbID
		}
	}
	var threads []Thread
	err = r.each(ctx, tx, queryThreads, nil, func(rows *sql.Rows) error {
		t, ok, err := scanThread(rows)
		if ok {
			threads = append(threads, t)
		}
		return err
	})
	return threads, err
}

// checkIndex returns errNoIndex when a table or a column attn reads isn't
// there.
func (r *Reader) checkIndex(ctx context.Context, tx *sql.Tx) error {
	for _, want := range indexColumns {
		var have []string
		err := r.each(ctx, tx, queryColumns, []any{want.table}, func(rows *sql.Rows) error {
			var name string
			err := rows.Scan(&name)
			have = append(have, name)
			return err
		})
		if err != nil {
			return err
		}
		for _, c := range want.columns {
			if !slices.Contains(have, c) {
				return fmt.Errorf("%w: its %s has no %s", errNoIndex, want.table, c)
			}
		}
	}
	return nil
}

func (r *Reader) each(ctx context.Context, tx *sql.Tx, query string, args []any, visit func(*sql.Rows) error) error {
	if r.statement != nil {
		r.statement(query)
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("read Codex's index: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := visit(rows); err != nil {
			return fmt.Errorf("read Codex's index: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read Codex's index: %w", err)
	}
	return nil
}

// scanThread reads a row of queryThreads; false for a thread Codex started
// for itself.
func scanThread(rows *sql.Rows) (Thread, bool, error) {
	var (
		t                                                                Thread
		source                                                           string
		threadSource, name, prompt, nickname, modelName, version, parent sql.Null[string]
		created, updated                                                 sql.Null[int64]
	)
	err := rows.Scan(&t.ID, &source, &threadSource, &t.Cwd, &name, &prompt, &nickname, &modelName, &version, &t.Archived, &created, &updated, &parent)
	if err != nil {
		return Thread{}, false, err
	}
	k := kindOf(threadSource.V, json.RawMessage(source))
	t.Parent = parent.V
	if k.subagent && t.Parent == "" {
		t.Parent = k.parent
	}
	t.Source, t.Title = k.source, titleOf(name.V, prompt.V, t.Cwd)
	t.Nickname, t.Model, t.Version = textutil.Clean(nickname.V, nameRunes), textutil.Clean(modelName.V, nameRunes), versionOf(version.V)
	t.Created, t.Updated = fromMillis(created.V), fromMillis(updated.V)
	return t, k.root || k.subagent, nil
}

// versionOf is s when it is a version, else "".
func versionOf(s string) string {
	if model.IsVersion(s) {
		return s
	}
	return ""
}
