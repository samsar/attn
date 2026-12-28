package antigravity

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	// The same SQLite driver attn.db uses, opened read-only here.
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
)

// agy keeps each conversation, a subagent's too, in a SQLite database of its
// own, and a list of them all in another. attn reads both read-only: the steps
// table of the one, the summaries of the other, and no other table.
//
// Each read is one short transaction on its own connection, closed before
// returning, so attn never holds back agy's checkpoints or grows its WAL. SQLite
// takes the write lock for one that caught the WAL's index half written, for as
// long as it takes to read that again: agy waits 2 s or 5 s for a lock, by the
// DSNs in its binary (1.6.4). A read locked out past busyTimeout fails
// (node.ErrLocked), and is left until the next look.

const (
	// busyTimeout is how long a read waits on agy's lock.
	busyTimeout = 200 * time.Millisecond
	// stepsVersion and summariesVersion are the user_version of each database
	// (agy 1.6.3 and 1.6.4).
	stepsVersion     = 1
	summariesVersion = 3
	// maxPayload is the largest payload read, and all of it is: a tool's
	// arguments, a whole file's text among them, come before the step's
	// history. The largest seen was 99 KB.
	maxPayload = 4 << 20
	// maxOpen is how many unfinished steps are read; a conversation has a
	// few. canceledAtOnce is how many canceled ones one statement reads.
	maxOpen        = 64
	canceledAtOnce = 64
	// repliesWithin is among how many of the last steps an agent's reply is looked
	// for, where another agy can have written some in later places than its own, and
	// maxReply the largest payload read for that.
	repliesWithin = 256
	maxReply      = 256 << 10
	settled       = 10 * time.Second // more than a write takes to show, or a disk's clock counts in
	lateFor       = 20 * time.Second // more than between two looks
	// maxDepth bounds the walk from a conversation down to its subagents'
	// subagents, and maxChildren how many of them are read.
	maxDepth    = 16
	maxChildren = 64
)

var (
	// errNoDatabase means there is no database at the path: agy hasn't made it
	// yet, or it has been deleted.
	errNoDatabase = errors.New("there is no such database")
	// errFormat means a database isn't one of a kind attn knows. The error says
	// what differs.
	errFormat = errors.New("agy keeps it in a way attn doesn't know")
)

// The statements a read runs; ids are passed as one JSON array.
const (
	queryVersion = `PRAGMA user_version`
	queryColumns = `SELECT name FROM pragma_table_info(?)`

	// stepColumns are a step's, its payload left out where it is over a size:
	// SQLite reads all of one to give a part, and nothing to give its length.
	stepColumns = `idx, step_type, status, CASE WHEN length(step_payload) <= ? THEN step_payload END`
	// queryOpen is the steps that aren't finished, and any with a status attn
	// doesn't know. The + keeps SQLite on the index on status, where it would
	// walk every step to get them in order.
	queryOpen = `SELECT ` + stepColumns + ` FROM steps
		WHERE status < 3 OR status IN (4, 5) OR status BETWEEN 8 AND 11 OR status > 12 ORDER BY +idx DESC LIMIT ?`
	queryCanceled = `SELECT ` + stepColumns + ` FROM steps WHERE status = 6 AND idx < ? ORDER BY idx DESC LIMIT ?`
	queryLast     = `SELECT ` + stepColumns + ` FROM steps WHERE idx < ? ORDER BY idx DESC LIMIT ?`
	// queryReply is where the agent last spoke.
	queryReply = `SELECT ` + stepColumns + ` FROM steps WHERE step_type = 15 AND idx < ? ORDER BY idx DESC LIMIT ?`
	// queryTurn is the step the current turn began with.
	queryTurn = `SELECT ` + stepColumns + ` FROM steps WHERE step_type IN (14, 101) AND idx < ? ORDER BY idx DESC LIMIT ?`

	summaryColumns = `conversation_id, parent_conversation_id, title, status, not_fully_idle, workspace_uris, last_modified_time`
	querySummaries = `SELECT ` + summaryColumns + ` FROM conversation_summaries WHERE conversation_id IN (SELECT value FROM json_each(?))`
	// queryChildren is the conversations begun by the given ones that are at
	// work, or that the second list names.
	queryChildren = `SELECT ` + summaryColumns + ` FROM conversation_summaries
		WHERE parent_conversation_id IN (SELECT value FROM json_each(?))
		AND (status <> '` + summaryIdle + `' OR not_fully_idle <> 0 OR conversation_id IN (SELECT value FROM json_each(?)))
		ORDER BY last_modified_time DESC LIMIT ?`
)

// The status of a conversation in the summaries.
const (
	summaryRunning   = "CASCADE_RUN_STATUS_RUNNING"
	summaryIdle      = "CASCADE_RUN_STATUS_IDLE"
	summaryBusy      = "CASCADE_RUN_STATUS_BUSY"
	summaryCanceling = "CASCADE_RUN_STATUS_CANCELING"
)

// steps is what attn reads of a conversation's own database.
type steps struct {
	// open is its unfinished steps and any with a status attn doesn't know, and
	// canceled the canceled ones, back to when the agy came at least; both newest
	// first.
	open, canceled []step
	// last is its last step by place, turn the one its current turn began with, and
	// reply the agent's last; each nil where there is none. spoke is
	// when the agent last replied, wherever that is.
	last, turn, reply *step
	spoke             time.Time
	// newest is the one with the latest time, whatever its place, nil unless wanted.
	newest *step
	files  string    // the database onDisk just before those two were read of all late steps
	seen   time.Time // when that was
	// lost says that the step asked for isn't there any more, or is another.
	lost bool
}

// wanted is what to read of a conversation: for an agy that came at came, with every
// place its last reply can be in, and whether step waits, one that waited, is there. over
// is when another was there last, zero for none: with no later step last, the newest is
// wanted. was is what the last look read of that, for while agy writes nothing.
type wanted struct {
	came    stay
	replies bool
	waits   *step
	over    time.Time
	was     steps
	now     time.Time
}

// summary is what attn reads of a conversation's row in the summaries. busy
// says something of it runs on, the turn itself or work it left. changed is when
// agy last wrote the row, zero where it doesn't say.
type summary struct {
	id, parent, title, status string
	busy                      bool
	folders                   string
	changed                   time.Time
}

// folder is the first folder s was opened in, "" where the row names none.
func (s summary) folder() string {
	var uris []string
	if json.Unmarshal([]byte(s.folders), &uris) != nil || len(uris) == 0 {
		return ""
	}
	u, err := url.Parse(uris[0])
	if err != nil || u.Scheme != "file" {
		return ""
	}
	return u.Path
}

// reader reads agy's databases. busy is the wait on a lock, busyTimeout if
// zero; log, for tests, sees each statement run; cache, when set, skips
// reopening settled unchanged databases and re-checking unchanged schemas.
type reader struct {
	busy  time.Duration
	log   func(query string)
	now   func() time.Time
	cache *dbCache
}

const (
	maxCachedSteps   = 128
	maxCachedSchemas = 256
)

type dbCache struct {
	mu        sync.Mutex
	steps     map[string]cachedSteps
	summaries *cachedSummaries
	schemas   map[schemaKey]bool
}

type cachedSteps struct {
	files string
	of    wanted
	got   steps
}

type cachedSummaries struct {
	path  string
	files string
	ids   []string
	open  []string
	got   family
}

type schemaKey struct {
	file    string
	version int
	table   string
}

func newDBCache() *dbCache {
	return &dbCache{
		steps:   map[string]cachedSteps{},
		schemas: map[schemaKey]bool{},
	}
}

func sameWanted(a, b wanted) bool {
	if a.came != b.came || a.replies != b.replies || !a.over.Equal(b.over) {
		return false
	}
	if (a.waits == nil) != (b.waits == nil) {
		return false
	}
	if a.waits != nil && (a.waits.idx != b.waits.idx || !a.waits.at.Equal(b.waits.at)) {
		return false
	}
	return true
}

func cloneSteps(s steps) steps {
	s.open = slices.Clone(s.open)
	s.canceled = slices.Clone(s.canceled)
	return s
}

func (c *dbCache) getSteps(path, files string, of wanted) (steps, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.steps[path]
	if !ok || e.files != files || !sameWanted(e.of, of) {
		return steps{}, false
	}
	return cloneSteps(e.got), true
}

func (c *dbCache) putSteps(path, files string, of wanted, got steps) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.steps[path]; !ok && len(c.steps) >= maxCachedSteps {
		for k := range c.steps {
			delete(c.steps, k)
			break
		}
	}
	// Strip transient pointer history from cached wanted key.
	key := wanted{came: of.came, replies: of.replies, over: of.over}
	if of.waits != nil {
		w := *of.waits
		key.waits = &w
	}
	c.steps[path] = cachedSteps{files: files, of: key, got: cloneSteps(got)}
}

func (c *dbCache) getSummaries(path, files string, ids, open []string) (family, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.summaries
	if s == nil || s.path != path || s.files != files || !slices.Equal(s.ids, ids) || !slices.Equal(s.open, open) {
		return family{}, false
	}
	return family{rows: maps.Clone(s.got.rows), more: s.got.more}, true
}

func (c *dbCache) putSummaries(path, files string, ids, open []string, got family) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.summaries = &cachedSummaries{
		path: path, files: files, ids: slices.Clone(ids), open: slices.Clone(open),
		got: family{rows: maps.Clone(got.rows), more: got.more},
	}
}

func (c *dbCache) hasSchema(file string, version int, table string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.schemas[schemaKey{file: file, version: version, table: table}]
}

func (c *dbCache) markSchema(file string, version int, table string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := schemaKey{file: file, version: version, table: table}
	if !c.schemas[k] && len(c.schemas) >= maxCachedSchemas {
		for old := range c.schemas {
			delete(c.schemas, old)
			break
		}
	}
	c.schemas[k] = true
}

func dbIdentity(path string) string {
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	dev, ino, ok := platform.FileID(info)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%s:%d:%d", path, dev, ino)
}

// steps reads of the conversation whose database is at path what of asks.
func (r reader) steps(ctx context.Context, path string, of wanted) (steps, error) {
	var got steps
	files := ""
	if !of.now.IsZero() {
		files = onDisk(path, of.now)
	}
	if r.cache != nil && r.log == nil && files != "" {
		if cached, ok := r.cache.getSteps(path, files, of); ok {
			return cached, nil
		}
	}
	id := ""
	if r.cache != nil && r.log == nil {
		id = dbIdentity(path)
	}
	err := r.within(ctx, path, func(tx *sql.Tx) error {
		got = steps{}
		if err := r.checkCached(ctx, tx, id, stepsVersion, "steps", "idx", "step_type", "status", "step_payload"); err != nil {
			return err
		}
		var err error
		if got.open, err = r.readSteps(ctx, tx, queryOpen, maxPayload, maxOpen); err != nil {
			return err
		}
		if got.canceled, err = r.canceled(ctx, tx, of.came); err != nil {
			return err
		}
		if got.last, err = r.readStep(ctx, tx, queryLast); err != nil {
			return err
		}
		if got.turn, err = r.readStep(ctx, tx, queryTurn, stepPrompt, stepSystem); err != nil {
			return err
		}
		if got.reply, err = r.readStep(ctx, tx, queryReply, stepReply); err != nil {
			return err
		}
		if got.reply != nil {
			got.spoke = got.reply.at
		}
		switch {
		case !of.replies && (of.over.IsZero() || got.last == nil || got.last.at.After(of.over)):
		case files != "" && files == of.was.files && !of.now.Before(of.was.seen) && of.now.Sub(of.was.seen) < lateFor:
			got.newest, got.spoke, got.files = of.was.newest, of.was.spoke, files
		default:
			late, err := r.readSteps(ctx, tx, queryLast, maxReply, math.MaxInt64, repliesWithin)
			if err != nil {
				return err
			}
			got.files = files
			for _, s := range late {
				if got.newest == nil || s.at.After(got.newest.at) {
					got.newest = &s // alone, not with all of late
				}
				if s.kind == stepReply && s.at.After(got.spoke) {
					got.spoke = s.at
				}
			}
		}
		if of.waits == nil {
			return nil
		}
		is, err := r.readSteps(ctx, tx, queryLast, maxPayload, of.waits.idx+1, 1)
		got.lost = len(is) == 0 || is[0].idx != of.waits.idx ||
			!is[0].at.IsZero() && !slices.ContainsFunc(is[0].waited, of.waits.at.Equal)
		return err
	})
	if err == nil && r.cache != nil && r.log == nil && files != "" && onDisk(path, of.now) == files {
		r.cache.putSteps(path, files, of, got)
	}
	return got, err
}

// canceled reads the canceled steps back to the first from before came: an agy
// marks what the ones before it left as it comes, and so each that another marked
// since is among these.
func (r reader) canceled(ctx context.Context, tx *sql.Tx, came stay) ([]step, error) {
	var out []step
	for below := int64(math.MaxInt64); ; below = out[len(out)-1].idx {
		more, err := r.readSteps(ctx, tx, queryCanceled, maxPayload, below, canceledAtOnce)
		out = append(out, more...)
		if err != nil || len(more) < canceledAtOnce || slices.ContainsFunc(more, func(s step) bool { return !s.at.IsZero() && came.before(s.at) }) {
			return out, err
		}
	}
}

// readStep reads the newest step query gives that is of one of kinds, or of any for
// none: a row of theirs can have another step's payload (step.readPayload).
func (r reader) readStep(ctx context.Context, tx *sql.Tx, query string, kinds ...int) (*step, error) {
	for below := int64(math.MaxInt64); ; {
		rows, err := r.readSteps(ctx, tx, query, maxPayload, below, 1)
		if err != nil || len(rows) == 0 {
			return nil, err
		}
		if len(kinds) == 0 || slices.Contains(kinds, rows[0].kind) {
			return &rows[0], nil
		}
		below = rows[0].idx
	}
}

func (r reader) readSteps(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]step, error) {
	var out []step
	err := r.each(ctx, tx, query, args, func(rows *sql.Rows) error {
		var (
			s       step
			payload []byte
		)
		if err := rows.Scan(&s.idx, &s.kind, &s.status, &payload); err != nil {
			return err
		}
		s.readPayload(payload)
		out = append(out, s)
		return nil
	})
	return out, err
}

// family is the summaries of some conversations and of their subagents at
// work, by id. more says there were more of those than attn reads.
type family struct {
	rows map[string]summary
	more bool
}

// summaries reads the rows of ids, and of the subagents under them that are at
// work or among open, the conversations whose databases an agy holds open.
func (r reader) summaries(ctx context.Context, path string, ids, open []string) (family, error) {
	files := ""
	if r.cache != nil && r.log == nil && r.now != nil {
		files = onDisk(path, r.now())
		if files != "" {
			if cached, ok := r.cache.getSummaries(path, files, ids, open); ok {
				return cached, nil
			}
		}
	}
	id := ""
	if r.cache != nil && r.log == nil {
		id = dbIdentity(path)
	}
	var got family
	err := r.within(ctx, path, func(tx *sql.Tx) error {
		got = family{rows: map[string]summary{}}
		if err := r.checkCached(ctx, tx, id, summariesVersion, "conversation_summaries", strings.Split(summaryColumns, ", ")...); err != nil {
			return err
		}
		if err := r.readSummaries(ctx, tx, got.rows, nil, querySummaries, jsonList(ids)); err != nil {
			return err
		}
		under := ids
		for depth := 0; len(under) > 0 && depth < maxDepth && !got.more; depth++ {
			var next []string
			if err := r.readSummaries(ctx, tx, got.rows, &next, queryChildren, jsonList(under), jsonList(open), maxChildren+1); err != nil {
				return err
			}
			got.more = len(next) > maxChildren
			under = next
		}
		return nil
	})
	if err == nil && r.cache != nil && r.log == nil && files != "" && onDisk(path, r.now()) == files {
		r.cache.putSummaries(path, files, ids, open, got)
	}
	return got, err
}

// readSummaries adds the rows query gives to rows, and the ids of those not
// there before to added.
func (r reader) readSummaries(ctx context.Context, tx *sql.Tx, rows map[string]summary, added *[]string, query string, args ...any) error {
	return r.each(ctx, tx, query, args, func(res *sql.Rows) error {
		var (
			s       summary
			busy    sql.Null[float64] // a column of numeric affinity
			changed any               // a time.Time, or what isn't one, as it is
		)
		if err := res.Scan(&s.id, &s.parent, &s.title, &s.status, &busy, &s.folders, &changed); err != nil {
			return err
		}
		s.busy = busy.V != 0
		s.changed, _ = changed.(time.Time)
		if _, known := rows[s.id]; !known && added != nil {
			*added = append(*added, s.id)
		}
		rows[s.id] = s
		return nil
	})
}

// checkCached skips repeated user_version and pragma_table_info queries once
// the same (path, device, inode) database file has been verified.
func (r reader) checkCached(ctx context.Context, tx *sql.Tx, fileID string, version int, table string, columns ...string) error {
	if r.cache != nil && fileID != "" && r.cache.hasSchema(fileID, version, table) {
		return nil
	}
	if err := r.check(ctx, tx, version, table, columns...); err != nil {
		return err
	}
	if r.cache != nil && fileID != "" {
		r.cache.markSchema(fileID, version, table)
	}
	return nil
}

// check returns errFormat unless the database is of version, and table has
// columns.
func (r reader) check(ctx context.Context, tx *sql.Tx, version int, table string, columns ...string) error {
	var is int
	if err := r.each(ctx, tx, queryVersion, nil, func(rows *sql.Rows) error { return rows.Scan(&is) }); err != nil {
		return err
	}
	have := map[string]bool{}
	err := r.each(ctx, tx, queryColumns, []any{table}, func(rows *sql.Rows) error {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		have[name] = true
		return nil
	})
	switch {
	case err != nil:
		return err
	case is == 0 && len(have) == 0:
		return errNoDatabase // agy is making it
	case is != version:
		return fmt.Errorf("%w: version %d of %s, where attn knows %d", errFormat, is, table, version)
	}
	for _, c := range columns {
		if !have[c] {
			return fmt.Errorf("%w: %s has no %s", errFormat, table, c)
		}
	}
	return nil
}

// within runs read in its own read transaction on the database at path. An
// immutable read takes no lock, so if agy opened the database meanwhile (its
// WAL appeared) the read may have seen a write midway, and is redone normally;
// read must start afresh each time.
func (r reader) within(ctx context.Context, path string, read func(*sql.Tx) error) error {
	immutable, err := r.once(ctx, path, true, read)
	if immutable && !closed(path) {
		_, err = r.once(ctx, path, false, read)
	}
	if locked(err) {
		return fmt.Errorf("%w: %w", node.ErrLocked, err)
	}
	return err
}

// locked reports whether err is SQLite's busy or locked error, given once the
// busy timeout is up.
func locked(err error) bool {
	var e *sqlite.Error
	if !errors.As(err, &e) {
		return false
	}
	code := e.Code() & 0xff // the primary code of an extended one
	return code == sqlite3.SQLITE_BUSY || code == sqlite3.SQLITE_LOCKED
}

// once is one attempt of within, opening the file immutable when
// mayBeImmutable and agy has it closed.
func (r reader) once(ctx context.Context, path string, mayBeImmutable bool, read func(*sql.Tx) error) (immutable bool, err error) {
	dsn, immutable, err := r.dsn(path, mayBeImmutable)
	if err != nil {
		return false, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return immutable, fmt.Errorf("open it: %w", err)
	}
	defer func() {
		if cerr := db.Close(); cerr != nil {
			err = errors.Join(err, fmt.Errorf("close it: %w", cerr))
		}
	}()
	db.SetMaxOpenConns(1)
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return immutable, fmt.Errorf("read it: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // a read transaction's end carries nothing to act on
	return immutable, read(tx)
}

// dsn is the driver's read-only DSN for path. When mayBeImmutable and no agy
// has the database open, it is opened immutable: agy removes the WAL and its
// index about 30 s after a conversation falls idle, and a plain read-only open
// would then have to make them. A path holding ? or # is refused, as the
// driver would parse it as options.
func (r reader) dsn(path string, mayBeImmutable bool) (_ string, immutable bool, _ error) {
	switch file, err := os.Stat(path); {
	case errors.Is(err, fs.ErrNotExist):
		return "", false, errNoDatabase
	case err != nil:
		return "", false, fmt.Errorf("open it: %w", cause(err))
	case file.Size() == 0:
		return "", false, errNoDatabase // SQLite deletes a WAL beside an empty file, read-only or not
	}
	if strings.ContainsAny(path, "?#") {
		return "", false, errors.New("open it: its path holds a ? or a #, which the SQLite driver reads as its options")
	}
	busy := r.busy
	if busy == 0 {
		busy = busyTimeout
	}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "query_only(1)")
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busy.Milliseconds()))
	immutable = mayBeImmutable && closed(path)
	if immutable {
		q.Set("immutable", "1")
	}
	return "file:" + (&url.URL{Path: path}).EscapedPath() + "?" + q.Encode(), immutable, nil
}

// onDisk is how the disk lists the database at path and its WAL, which is written anew from
// its start in the size it had: "" where one was last written to within settled of now.
func onDisk(path string, now time.Time) (as string) {
	for _, file := range []string{path, path + "-wal"} {
		switch info, err := os.Stat(file); {
		case file != path && errors.Is(err, fs.ErrNotExist):
		case err != nil, now.Sub(info.ModTime()) < settled:
			return ""
		default:
			device, inode, _ := platform.FileID(info)
			as += fmt.Sprintln(device, inode, info.Size(), info.ModTime().UnixNano())
		}
	}
	return as
}

// closed reports whether no agy has the database at path open: its WAL, which
// the last to close it removes, is missing.
func closed(path string) bool {
	_, err := os.Stat(path + "-wal")
	return errors.Is(err, fs.ErrNotExist)
}

// cause is err without the path it names, which holds a conversation's id.
func cause(err error) error {
	if e, ok := errors.AsType[*fs.PathError](err); ok {
		return e.Err
	}
	return err
}

func (r reader) each(ctx context.Context, tx *sql.Tx, query string, args []any, visit func(*sql.Rows) error) error {
	if r.log != nil {
		r.log(query)
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("read it: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := visit(rows); err != nil {
			return fmt.Errorf("read it: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read it: %w", err)
	}
	return nil
}

func jsonList(ids []string) string {
	if ids == nil {
		ids = []string{}
	}
	b, err := json.Marshal(slices.Compact(slices.Sorted(slices.Values(ids))))
	if err != nil {
		panic(err) // strings always marshal
	}
	return string(b)
}
