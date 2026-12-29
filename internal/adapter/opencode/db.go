package opencode

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	// The same SQLite driver attn.db uses, opened read-only here.
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
)

// attn reads opencode.db read-only, and only its session tables
// (session_v2, session_message and, from OpenCode 2.4, session_part). The
// same file holds OpenCode's credentials and accounts, which no query may
// name; a test checks every statement.
//
// Each read is one short transaction on its own connection, closed before
// returning, so attn never holds back OpenCode's checkpoints or grows its
// WAL. A database locked past busyTimeout fails that read (node.ErrLocked);
// it is never retried in a loop.

// busyTimeout is how long a read waits on OpenCode's lock before giving up
// until the next poll.
const busyTimeout = time.Second

// maxDepth bounds the walk between a session and its root; OpenCode's
// subagents nest only a few deep.
const maxDepth = 16

// ErrNotV2 means the database isn't OpenCode 2's: no session_v2, or a
// session table lacks a column attn reads.
var ErrNotV2 = errors.New("opencode.db isn't OpenCode 2's")

// ErrNoDatabase means there is no database at the path.
var ErrNoDatabase = errors.New("no opencode.db")

// tables lists the columns each read needs, checked first; session_v2's
// are in sessionColumns' order, but for time_updated, which only querySpoken reads.
var tables = []struct {
	name    string
	columns []string
}{
	{"session_v2", []string{
		"id", "parent_id", "directory", "title", "model", "agent",
		"time_created", "time_updated", "time_compacting", "time_archived", "time_suspended", "time_idle", "idle_outcome",
		"tokens_input", "tokens_output", "tokens_reasoning", "tokens_cache_read", "tokens_cache_write", "cost",
	}},
	{"session_message", []string{"id", "session_id", "type", "seq", "time_created", "time_updated", "data"}},
}

// partColumns are the columns of session_part a read of what a session says
// needs. OpenCode 2.4 added the table; only those reads look for it.
var partColumns = []string{"message_id", "session_id", "ordinal", "type", "time_updated", "data"}

// sessionColumns must stay in step with scanSession.
const sessionColumns = `s.id, s.parent_id, s.directory, s.title, s.model, s.agent, s.time_created, s.time_compacting,
	s.time_archived, s.time_suspended, s.time_idle, s.idle_outcome, s.tokens_input, s.tokens_output, s.tokens_reasoning,
	s.tokens_cache_read, s.tokens_cache_write, s.cost`

// The statements a read runs. Each names only the session tables or the
// column pragma; ids are passed as one JSON array, so any number of them
// takes one statement.
const (
	queryColumns  = `SELECT name FROM pragma_table_info(?)`
	querySessions = `SELECT ` + sessionColumns + ` FROM session_v2 s WHERE s.id IN (SELECT value FROM json_each(?))`
	// queryUnder is every session under the given roots, with its root, down
	// to maxDepth.
	queryUnder = `WITH RECURSIVE under(id, root, depth) AS (
			SELECT s.id, s.parent_id, 1 FROM session_v2 s WHERE s.parent_id IN (SELECT value FROM json_each(?))
			UNION ALL
			SELECT s.id, under.root, under.depth + 1 FROM session_v2 s JOIN under ON s.parent_id = under.id
			WHERE under.depth < ?
		)
		SELECT ` + sessionColumns + `, under.root FROM under JOIN session_v2 s ON s.id = under.id`
	// queryUsage is each root's newest response with tokens after its last
	// completed compaction, as OpenCode's clients compute a session's
	// context (client/src/solid/usage.ts).
	queryUsage = `WITH newest(id, seq) AS (
			SELECT r.value, (SELECT m.seq FROM session_message m
				WHERE m.session_id = r.value AND m.type = 'assistant' AND json_type(m.data, '$.tokens') = 'object'
				AND m.seq > coalesce((SELECT max(c.seq) FROM session_message c WHERE c.session_id = r.value
					AND c.type = 'compaction' AND json_extract(c.data, '$.status') = 'completed'), -1)
				ORDER BY m.seq DESC LIMIT 1)
			FROM json_each(?) r
		)
		SELECT n.id, json_extract(m.data, '$.tokens'), json_extract(m.data, '$.model')
		FROM newest n JOIN session_message m ON m.session_id = n.id AND m.seq = n.seq`
	// queryFailures is each session's last error type; OpenCode keeps it
	// only in the turn's idle message.
	queryFailures = `SELECT r.value, (SELECT json_extract(m.data, '$.error.type') FROM session_message m
			WHERE m.session_id = r.value AND m.type = 'idle' ORDER BY m.seq DESC LIMIT 1)
		FROM json_each(?) r`
)

// session is what attn reads of a session_v2 row. Model is providerID/id;
// times are zero where the column is null; Spent excludes subagents.
type session struct {
	ID, Parent, Directory, Title, Model, Agent string
	// Compacting is set only by OpenCode 1 (kept by its migration).
	// Suspended is the running turn's claim, held until it ends. Idle is
	// when the last turn ended and Outcome how (succeeded, failed,
	// interrupted). Failure is the error type, read only for failed roots.
	Created, Compacting, Archived, Suspended, Idle time.Time
	Outcome, Failure                               string
	Spent                                          model.Spent
}

// usage is a session's context size in tokens and the model (providerID/id)
// that reported it.
type usage struct {
	tokens int64
	model  string
}

// sessions is one read of OpenCode's database: rows by id, the root of each
// session under a requested root, and each root's context usage.
type sessions struct {
	rows  map[string]session
	root  map[string]string
	usage map[string]usage
}

// dbStamp identifies one committed state of opencode.db and its WAL without
// taking any SQLite lock or creating any file. Two equal valid stamps mean no
// transaction committed between them.
type dbStamp struct {
	valid    bool
	path     string
	dbDev    uint64
	dbIno    uint64
	dbSize   int64
	dbMtime  int64
	dbHdr    [20]byte // SQLite header bytes [24:44] when no WAL is present
	hasWAL   bool
	walDev   uint64
	walIno   uint64
	walSize  int64
	walMtime int64
	shmHdr   [52]byte // WAL-index header copy 1 [0:48] + nBackfill [96:100]
}

// stamp takes a lock-free snapshot of the database and WAL state. It returns
// valid=false when the database is absent, a WAL commit is in flight, or file
// identity cannot be read, so callers fall back to opening SQLite normally.
func (r reader) stamp() dbStamp {
	info, err := os.Stat(r.path)
	if err != nil {
		return dbStamp{}
	}
	dbDev, dbIno, ok := platform.FileID(info)
	if !ok {
		return dbStamp{}
	}
	s := dbStamp{
		path:    r.path,
		dbDev:   dbDev,
		dbIno:   dbIno,
		dbSize:  info.Size(),
		dbMtime: info.ModTime().UnixNano(),
	}
	winfo, err := os.Stat(r.path + "-wal")
	if errors.Is(err, fs.ErrNotExist) {
		f, err := os.Open(r.path)
		if err != nil {
			return dbStamp{}
		}
		_, rerr := f.ReadAt(s.dbHdr[:], 24)
		_ = f.Close()
		if rerr != nil {
			return dbStamp{}
		}
		s.valid = true
		return s
	}
	if err != nil {
		return dbStamp{}
	}
	walDev, walIno, ok := platform.FileID(winfo)
	if !ok {
		return dbStamp{}
	}
	sf, err := os.Open(r.path + "-shm")
	if err != nil {
		return dbStamp{}
	}
	var shm [100]byte
	_, srerr := sf.ReadAt(shm[:], 0)
	_ = sf.Close()
	if srerr != nil || !bytes.Equal(shm[:48], shm[48:96]) {
		return dbStamp{}
	}
	s.hasWAL = true
	s.walDev, s.walIno = walDev, walIno
	s.walSize, s.walMtime = winfo.Size(), winfo.ModTime().UnixNano()
	copy(s.shmHdr[:48], shm[:48])
	copy(s.shmHdr[48:52], shm[96:100])
	s.valid = true
	return s
}

// reader reads OpenCode's database at path, waiting busy (busyTimeout if
// zero) on a lock. log, for tests, sees each statement run.
type reader struct {
	path string
	busy time.Duration
	log  func(query string)
}

// within runs read in its own read transaction. An immutable read takes no
// lock, so if OpenCode opened the database meanwhile (its WAL appeared) the
// read may have seen a write midway, and is redone normally; read must
// start afresh each time.
func (r reader) within(ctx context.Context, read func(*sql.Tx) error) error {
	immutable, err := r.once(ctx, true, read)
	if immutable && !r.idle() {
		_, err = r.once(ctx, false, read)
	}
	if locked(err) {
		return fmt.Errorf("%w: %w", node.ErrLocked, err)
	}
	return err
}

// locked reports whether err is SQLite's busy or locked error, given once
// the busy timeout is up.
func locked(err error) bool {
	var e *sqlite.Error
	if !errors.As(err, &e) {
		return false
	}
	code := e.Code() & 0xff // the primary code of an extended one
	return code == sqlite3.SQLITE_BUSY || code == sqlite3.SQLITE_LOCKED
}

// once is one attempt of within, opening the file immutable when
// mayBeImmutable and OpenCode has it closed.
func (r reader) once(ctx context.Context, mayBeImmutable bool, read func(*sql.Tx) error) (immutable bool, err error) {
	dsn, immutable, err := r.dsn(mayBeImmutable)
	if err != nil {
		return false, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return immutable, fmt.Errorf("open opencode.db: %w", err)
	}
	defer func() {
		if cerr := db.Close(); cerr != nil {
			err = errors.Join(err, fmt.Errorf("close opencode.db: %w", cerr))
		}
	}()
	db.SetMaxOpenConns(1)
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return immutable, fmt.Errorf("read opencode.db: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // a read transaction's end carries nothing to act on
	if err := r.checkColumns(ctx, tx); err != nil {
		return immutable, err
	}
	return immutable, read(tx)
}

// read reads, in one transaction, the sessions of ids, their ancestors up
// to each root, every session under those roots, each root's context usage
// and each failed root's error type.
func (r reader) read(ctx context.Context, ids []string) (sessions, error) {
	var got sessions
	err := r.within(ctx, func(tx *sql.Tx) error {
		got = sessions{rows: map[string]session{}, root: map[string]string{}, usage: map[string]usage{}}
		want := ids
		for range maxDepth {
			if len(want) == 0 {
				break
			}
			if err := r.readRows(ctx, tx, want, got.rows); err != nil {
				return err
			}
			want = missingParents(got.rows)
		}
		var roots, failed []string
		for _, s := range got.rows {
			if s.Parent == "" {
				roots = append(roots, s.ID)
			}
			if s.Parent == "" && s.Outcome == "failed" {
				failed = append(failed, s.ID)
			}
		}
		slices.Sort(roots)
		if err := r.readUnder(ctx, tx, roots, got.rows, got.root); err != nil {
			return err
		}
		if err := r.readUsage(ctx, tx, roots, got.usage); err != nil {
			return err
		}
		return r.readFailures(ctx, tx, failed, got.rows)
	})
	return got, err
}

// CheckDatabase reads OpenCode's database at path as an observation would,
// returning ErrNoDatabase or ErrNotV2 if it can't be used.
func CheckDatabase(ctx context.Context, path string) error {
	_, err := reader{path: path}.read(ctx, nil)
	return err
}

// dsn is the driver's read-only DSN for path. When mayBeImmutable and no
// OpenCode has the database open, it is opened immutable: a plain read-only
// open would create and leave the WAL and its index, OpenCode's files that
// attn must never write. A path holding ? or # is refused, as the driver
// would parse it as options.
func (r reader) dsn(mayBeImmutable bool) (_ string, immutable bool, _ error) {
	switch _, err := os.Stat(r.path); {
	case errors.Is(err, fs.ErrNotExist):
		return "", false, ErrNoDatabase
	case err != nil:
		return "", false, fmt.Errorf("open opencode.db: %w", err)
	}
	if strings.ContainsAny(r.path, "?#") {
		return "", false, errors.New("open opencode.db: its path holds a ? or a #, which the SQLite driver reads as its options")
	}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "query_only(1)")
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", cmp.Or(r.busy, busyTimeout).Milliseconds()))
	immutable = mayBeImmutable && r.idle()
	if immutable {
		q.Set("immutable", "1")
	}
	return "file:" + (&url.URL{Path: r.path}).EscapedPath() + "?" + q.Encode(), immutable, nil
}

// idle reports whether no OpenCode has the database open: its WAL, which
// the last OpenCode to close it removes, is missing.
func (r reader) idle() bool {
	_, err := os.Stat(r.path + "-wal")
	return errors.Is(err, fs.ErrNotExist)
}

// checkColumns returns ErrNotV2 when a session table is missing or lacks a
// column a read needs.
func (r reader) checkColumns(ctx context.Context, tx *sql.Tx) error {
	for _, t := range tables {
		have, err := r.columnsOf(ctx, tx, t.name)
		if err != nil {
			return err
		}
		if len(have) == 0 {
			return fmt.Errorf("%w: it has no %s", ErrNotV2, t.name)
		}
		for _, c := range t.columns {
			if !have[c] {
				return fmt.Errorf("%w: its %s has no %s", ErrNotV2, t.name, c)
			}
		}
	}
	return nil
}

// splitParts reports whether the database keeps responses' parts as rows
// of session_part, as OpenCode does from 2.4 on: false where it has no such
// table, ErrNotV2 where the table lacks a column a read needs.
func (r reader) splitParts(ctx context.Context, tx *sql.Tx) (bool, error) {
	have, err := r.columnsOf(ctx, tx, "session_part")
	if err != nil || len(have) == 0 {
		return false, err
	}
	for _, c := range partColumns {
		if !have[c] {
			return false, fmt.Errorf("%w: its session_part has no %s", ErrNotV2, c)
		}
	}
	return true, nil
}

// columnsOf is table's columns; none if there is no such table.
func (r reader) columnsOf(ctx context.Context, tx *sql.Tx, table string) (map[string]bool, error) {
	have := map[string]bool{}
	err := r.each(ctx, tx, queryColumns, []any{table}, func(rows *sql.Rows) error {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		have[name] = true
		return nil
	})
	return have, err
}

func (r reader) readRows(ctx context.Context, tx *sql.Tx, ids []string, rows map[string]session) error {
	return r.each(ctx, tx, querySessions, []any{jsonList(ids)}, func(res *sql.Rows) error {
		s, err := scanSession(res)
		if err == nil {
			rows[s.ID] = s
		}
		return err
	})
}

func (r reader) readUnder(ctx context.Context, tx *sql.Tx, roots []string, rows map[string]session, under map[string]string) error {
	if len(roots) == 0 {
		return nil
	}
	return r.each(ctx, tx, queryUnder, []any{jsonList(roots), maxDepth}, func(res *sql.Rows) error {
		var root string
		s, err := scanSession(res, &root)
		if err == nil {
			rows[s.ID], under[s.ID] = s, root
		}
		return err
	})
}

func (r reader) readUsage(ctx context.Context, tx *sql.Tx, roots []string, out map[string]usage) error {
	if len(roots) == 0 {
		return nil
	}
	return r.each(ctx, tx, queryUsage, []any{jsonList(roots)}, func(res *sql.Rows) error {
		var (
			id                  string
			tokensRaw, modelRaw sql.Null[string]
		)
		if err := res.Scan(&id, &tokensRaw, &modelRaw); err != nil {
			return err
		}
		if !tokensRaw.Valid || tokensRaw.V == "" {
			return nil
		}
		var t struct {
			Input     int64 `json:"input"`
			Output    int64 `json:"output"`
			Reasoning int64 `json:"reasoning"`
			Cache     struct {
				Read  int64 `json:"read"`
				Write int64 `json:"write"`
			} `json:"cache"`
		}
		if err := json.Unmarshal([]byte(tokensRaw.V), &t); err != nil {
			return fmt.Errorf("a response's tokens: %w", err)
		}
		tokens := t.Input + t.Output + t.Reasoning + t.Cache.Read + t.Cache.Write
		if tokens > 0 {
			out[id] = usage{tokens: tokens, model: modelOf(modelRaw.V)}
		}
		return nil
	})
}

func (r reader) readFailures(ctx context.Context, tx *sql.Tx, failed []string, rows map[string]session) error {
	if len(failed) == 0 {
		return nil
	}
	return r.each(ctx, tx, queryFailures, []any{jsonList(failed)}, func(res *sql.Rows) error {
		var (
			id  string
			typ sql.Null[string]
		)
		if err := res.Scan(&id, &typ); err != nil {
			return err
		}
		s := rows[id]
		s.Failure = typ.V
		rows[id] = s
		return nil
	})
}

// scanSession scans sessionColumns, then extra.
func scanSession(res *sql.Rows, extra ...any) (session, error) {
	var (
		s                                               session
		parent, title, modelRaw, agent, outcome         sql.Null[string]
		created, compacting, archived, suspended, idled sql.Null[int64]
	)
	dest := append([]any{&s.ID, &parent, &s.Directory, &title, &modelRaw, &agent, &created, &compacting, &archived, &suspended, &idled, &outcome,
		&s.Spent.Input, &s.Spent.Output, &s.Spent.Reasoning, &s.Spent.CacheRead, &s.Spent.CacheWrite, &s.Spent.CostUSD}, extra...)
	if err := res.Scan(dest...); err != nil {
		return session{}, err
	}
	s.Parent, s.Title, s.Agent, s.Outcome, s.Model = parent.V, title.V, agent.V, outcome.V, modelOf(modelRaw.V)
	s.Created, s.Compacting, s.Archived = millis(created), millis(compacting), millis(archived)
	s.Suspended, s.Idle = millis(suspended), millis(idled)
	return s, nil
}

func (r reader) each(ctx context.Context, tx *sql.Tx, q string, args []any, visit func(*sql.Rows) error) error {
	if r.log != nil {
		r.log(q)
	}
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return fmt.Errorf("read opencode.db: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := visit(rows); err != nil {
			return fmt.Errorf("read opencode.db: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read opencode.db: %w", err)
	}
	return nil
}

func jsonList(ids []string) string {
	b, err := json.Marshal(ids)
	if err != nil {
		panic(err) // strings always marshal
	}
	return string(b)
}

// missingParents is the parents rows doesn't hold yet, sorted.
func missingParents(rows map[string]session) []string {
	var out []string
	for _, s := range rows {
		if _, ok := rows[s.Parent]; s.Parent != "" && !ok && !slices.Contains(out, s.Parent) {
			out = append(out, s.Parent)
		}
	}
	slices.Sort(out)
	return out
}

// millis converts OpenCode's epoch milliseconds; zero for null.
func millis(v sql.Null[int64]) time.Time {
	if !v.Valid {
		return time.Time{}
	}
	return time.UnixMilli(v.V)
}

// modelOf turns OpenCode's model JSON ({"id", "providerID", "variant"})
// into providerID/id; "" for none or one that doesn't decode.
func modelOf(raw string) string {
	if raw == "" {
		return ""
	}
	var m struct {
		ID       string `json:"id"`
		Provider string `json:"providerID"`
	}
	if json.Unmarshal([]byte(raw), &m) != nil {
		return ""
	}
	return modelRef(m.Provider, m.ID)
}

// modelRef is providerID/id, or id alone without a provider; "" without
// an id.
func modelRef(provider, id string) string {
	switch {
	case id == "":
		return ""
	case provider == "":
		return id
	}
	return provider + "/" + id
}
