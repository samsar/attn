package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	sqlitedriver "modernc.org/sqlite"
	sqlitelib "modernc.org/sqlite/lib"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

// search.db, the index of what was said in every conversation: a database
// apart from attn.db, so nothing the board reads waits on it. It alone has the
// words of conversations whose transcripts are gone, so one of an earlier version
// is brought up to this one in place; one that can't be read as either is
// damaged, and is built again.

// searchSchema is search.db's version, its user_version: raise it with any
// change to searchTables, and carry the earlier ones over to it (carry).
const searchSchema = 2

// conversationsTable is keyed by the host a conversation is on, "" for this
// machine, and its id there: a home folder kept on two machines has the same ids
// on both.
const conversationsTable = `
CREATE TABLE conversations (
	id       INTEGER PRIMARY KEY,
	host     TEXT    NOT NULL DEFAULT '',
	harness  TEXT    NOT NULL,
	session  TEXT    NOT NULL,
	title    TEXT    NOT NULL DEFAULT '',
	named    TEXT    NOT NULL DEFAULT '',
	folder   TEXT    NOT NULL DEFAULT '',
	last_at  INTEGER NOT NULL DEFAULT 0,
	source   TEXT    NOT NULL DEFAULT 'transcript' CHECK (source IN ('transcript', 'copy', 'index')),
	left_out INTEGER NOT NULL DEFAULT 0 CHECK (left_out IN (0, 1)),
	UNIQUE (host, session)
) STRICT;
`

// wholeTable is when every transcript of a host's had been read.
const wholeTable = `
CREATE TABLE whole (host TEXT PRIMARY KEY, at INTEGER NOT NULL) STRICT, WITHOUT ROWID;
`

const searchTables = conversationsTable + wholeTable + `
CREATE TABLE files (
	conversation INTEGER NOT NULL REFERENCES conversations (id) ON DELETE CASCADE,
	item         TEXT    NOT NULL,
	device       INTEGER NOT NULL,
	inode        INTEGER NOT NULL,
	size         INTEGER NOT NULL,
	place        INTEGER NOT NULL,
	PRIMARY KEY (conversation, item)
) STRICT, WITHOUT ROWID;
CREATE TABLE messages (
	id           INTEGER PRIMARY KEY,
	conversation INTEGER NOT NULL REFERENCES conversations (id) ON DELETE CASCADE,
	item         TEXT    NOT NULL,
	record       TEXT    NOT NULL,
	kind         TEXT    NOT NULL,
	at           INTEGER NOT NULL,
	text         TEXT    NOT NULL
) STRICT;
CREATE INDEX messages_of ON messages (conversation, item, id);
CREATE VIRTUAL TABLE words USING fts5 (
	text, content = 'messages', content_rowid = 'id', tokenize = 'unicode61 remove_diacritics 2'
);
CREATE TRIGGER messages_insert AFTER INSERT ON messages BEGIN
	INSERT INTO words (rowid, text) VALUES (new.id, new.text);
END;
CREATE TRIGGER messages_delete AFTER DELETE ON messages BEGIN
	INSERT INTO words (words, rowid, text) VALUES ('delete', old.id, old.text);
END;
`

// searchReaders is how many searches run at once.
const searchReaders = 2

// SearchDB is search.db.
type SearchDB struct {
	path string
	// writer holds the one connection that writes, and reader those that
	// search, which in WAL mode neither wait for it nor hold it up.
	writer, reader *sql.DB
	// writing has one write at a time wait here, not on SQLite's lock.
	writing sync.Mutex
}

var _ store.SearchIndex = (*SearchDB)(nil)

// OpenSearch opens the index at path, making it if there is none. It fails
// with store.ErrSearchDamaged for a file that isn't an index of this version,
// or no longer whole.
func OpenSearch(ctx context.Context, path string) (*SearchDB, error) {
	if strings.ContainsRune(path, '?') {
		return nil, errors.New("the search index's path holds a ?, which the SQLite driver reads as the start of its options")
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create the search index: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("create the search index: %w", err)
	}
	writer, err := sql.Open("sqlite", path+"?"+options)
	if err != nil {
		return nil, fmt.Errorf("open the search index: %w", err)
	}
	writer.SetMaxOpenConns(1)
	d := &SearchDB{path: path, writer: writer}
	if err := d.ready(ctx); err != nil {
		return nil, errors.Join(err, writer.Close())
	}
	if d.reader, err = sql.Open("sqlite", path+"?"+options+"&_query_only=1"); err != nil {
		return nil, errors.Join(fmt.Errorf("open the search index: %w", err), writer.Close())
	}
	d.reader.SetMaxOpenConns(searchReaders)
	return d, nil
}

// ready makes the tables of a new index, and checks one that was there.
func (d *SearchDB) ready(ctx context.Context) error {
	const what = "open the search index"
	var version, tables int
	if err := d.writer.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return searchErr(what, err)
	}
	if err := d.writer.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema`).Scan(&tables); err != nil {
		return searchErr(what, err)
	}
	switch {
	case version == 0 && tables == 0:
		return d.write(ctx, "make the search index", func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, searchTables+fmt.Sprintf(`PRAGMA user_version = %d;`, searchSchema))
			return err
		})
	case version == 1:
		if err := d.carry(ctx); err != nil {
			return err
		}
	case version != searchSchema:
		return fmt.Errorf("%w: it is version %d, and this attn makes %d", store.ErrSearchDamaged, version, searchSchema)
	}
	var found string
	if err := d.writer.QueryRowContext(ctx, `PRAGMA quick_check(1)`).Scan(&found); err != nil {
		return searchErr(what, err)
	}
	if found != "ok" {
		return fmt.Errorf("%w: SQLite's check of it failed", store.ErrSearchDamaged)
	}
	return nil
}

// carry brings an index of version 1, which had this machine's conversations
// alone, up to version 2: their table is made again with a host, and everything
// else, their messages above all, stays as it is.
func (d *SearchDB) carry(ctx context.Context) (err error) {
	const what = "bring the search index up to date"
	// Dropping a table others refer to must not delete their rows, and SQLite
	// takes this only outside a transaction. The writer has one connection.
	if _, err := d.writer.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return searchErr(what, err)
	}
	defer func() {
		if _, on := d.writer.ExecContext(context.WithoutCancel(ctx), `PRAGMA foreign_keys = ON`); on != nil {
			err = errors.Join(err, searchErr(what, on))
		}
	}()
	return d.write(ctx, what, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, strings.Replace(conversationsTable, "TABLE conversations", "TABLE carried", 1)+`
			INSERT INTO carried (id, harness, session, title, named, folder, last_at, source, left_out)
				SELECT id, harness, session, title, named, folder, last_at, source, left_out FROM conversations;
			DROP TABLE conversations;
			ALTER TABLE carried RENAME TO conversations;
			ALTER TABLE whole RENAME TO whole_was;`+wholeTable+`
			INSERT INTO whole (host, at) SELECT '', at FROM whole_was;
			DROP TABLE whole_was;
			PRAGMA user_version = 2;`)
		return err
	})
}

// RemoveSearch deletes the index at path, which nothing has open, and its
// write-ahead log.
func RemoveSearch(path string) error {
	var errs []error
	// The log first: left beside a new index, it would be taken for its own.
	for _, name := range []string{path + "-wal", path + "-shm", path} {
		if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("delete the search index: %w", err))
		}
	}
	return errors.Join(errs...)
}

func (d *SearchDB) Close() error {
	if err := errors.Join(d.reader.Close(), d.writer.Close()); err != nil {
		return fmt.Errorf("close the search index: %w", err)
	}
	return nil
}

// searchErr says what failed, as store.ErrSearchDamaged where the file is at
// fault, and never what was searched for.
func searchErr(what string, err error) error {
	if e, ok := errors.AsType[*sqlitedriver.Error](err); ok {
		switch e.Code() & 0xff {
		case sqlitelib.SQLITE_CORRUPT, sqlitelib.SQLITE_NOTADB:
			return fmt.Errorf("%s: %w: %w", what, store.ErrSearchDamaged, err)
		case sqlitelib.SQLITE_ERROR:
			// FTS5's words for a query it refuses quote it.
			return fmt.Errorf("%s: SQLite refused it", what)
		}
	}
	return fmt.Errorf("%s: %w", what, err)
}

// write runs fn in a transaction.
func (d *SearchDB) write(ctx context.Context, what string, fn func(*sql.Tx) error) error {
	d.writing.Lock()
	defer d.writing.Unlock()
	tx, err := d.writer.BeginTx(ctx, nil)
	if err != nil {
		return searchErr(what, err)
	}
	if err := fn(tx); err != nil {
		return errors.Join(searchErr(what, err), rollback(tx))
	}
	if err := tx.Commit(); err != nil {
		return searchErr(what, err)
	}
	return nil
}

// rollback ends tx, which a canceled context may have ended already.
func rollback(tx *sql.Tx) error {
	if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
		return err
	}
	return nil
}

func (d *SearchDB) SearchFiles(ctx context.Context) ([]store.SearchFile, error) {
	const what = "read what the search index has read"
	rows, err := d.reader.QueryContext(ctx, `SELECT c.host, c.harness, c.session, f.item, f.device, f.inode, f.size, f.place, c.folder != '', c.left_out
		FROM files f JOIN conversations c ON c.id = f.conversation`)
	if err != nil {
		return nil, searchErr(what, err)
	}
	defer rows.Close()
	var out []store.SearchFile
	for rows.Next() {
		var (
			f          store.SearchFile
			dev, inode int64
		)
		if err := rows.Scan(&f.Host, &f.Harness, &f.Session, &f.Item, &dev, &inode, &f.Size, &f.Place, &f.Placed, &f.LeftOut); err != nil {
			return nil, searchErr(what, err)
		}
		f.Device, f.Inode = uint64(dev), uint64(inode) //nolint:gosec // G115: stored as the same bits
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, searchErr(what, err)
	}
	return out, nil
}

func (d *SearchDB) PutSaid(ctx context.Context, f store.SearchFile, part harness.SaidPart, afresh bool) error {
	last := int64(0)
	for _, s := range part.Said {
		last = max(last, sinceEpoch(s.At))
	}
	return d.write(ctx, "index a transcript", func(tx *sql.Tx) error {
		var id int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO conversations (host, harness, session, title, named, folder, last_at, left_out)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (host, session) DO UPDATE SET
				title = COALESCE(NULLIF(excluded.title, ''), title), named = COALESCE(NULLIF(excluded.named, ''), named),
				folder = COALESCE(NULLIF(excluded.folder, ''), folder), last_at = MAX(last_at, excluded.last_at),
				left_out = MAX(left_out, excluded.left_out)
			RETURNING id`,
			f.Host, f.Harness, f.Session, part.Title, part.Named, part.Folder, last, part.LeftOut).Scan(&id); err != nil {
			return err
		}
		if afresh || part.LeftOut {
			if _, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE conversation = ? AND (item = ? OR ?)`, id, f.Item, part.LeftOut); err != nil {
				return err
			}
		}
		if len(part.Said) > 0 && !part.LeftOut {
			if err := putMessages(ctx, tx, id, f.Item, part.Said); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO files (conversation, item, device, inode, size, place) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (conversation, item) DO UPDATE SET device = excluded.device, inode = excluded.inode, size = excluded.size,
				place = excluded.place`,
			id, f.Item, int64(f.Device), int64(f.Inode), f.Size, f.Place) //nolint:gosec // G115: stored as the same bits
		return err
	})
}

func putMessages(ctx context.Context, tx *sql.Tx, conversation int64, item string, said []harness.Said) error {
	add, err := tx.PrepareContext(ctx, `INSERT INTO messages (conversation, item, record, kind, at, text) VALUES (?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	for _, s := range said {
		if _, err := add.ExecContext(ctx, conversation, item, s.Record, string(s.Kind), sinceEpoch(s.At), s.Text); err != nil {
			return errors.Join(err, add.Close())
		}
	}
	return add.Close()
}

// sinceEpoch is t as the index keeps it, 0 for none.
func sinceEpoch(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return ms(t)
}

func fromEpoch(at int64) time.Time {
	if at == 0 {
		return time.Time{}
	}
	return fromMS(at)
}

func (d *SearchDB) KeepHarnesses(ctx context.Context, ids []string) error {
	keep, err := json.Marshal(append([]string{}, ids...)) // none is [], not null
	if err != nil {
		return err
	}
	return d.write(ctx, "delete the conversations of a harness that is off", func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM conversations WHERE harness NOT IN (SELECT value FROM json_each(?))`, string(keep))
		return err
	})
}

func (d *SearchDB) KeepHosts(ctx context.Context, names []string) error {
	keep, err := json.Marshal(append([]string{}, names...))
	if err != nil {
		return err
	}
	return d.write(ctx, "delete the conversations of a host that was removed", func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM conversations WHERE host != '' AND host NOT IN (SELECT value FROM json_each(?))`, string(keep)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM whole WHERE host != '' AND host NOT IN (SELECT value FROM json_each(?))`, string(keep))
		return err
	})
}

func (d *SearchDB) PutSources(ctx context.Context, host string, sources map[string]model.SaidSource, unlisted map[string]store.Unlisted) error {
	return d.write(ctx, "record where conversations can be read", func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id, harness, session, source FROM conversations WHERE host = ?`, host)
		if err != nil {
			return err
		}
		moved := map[int64]model.SaidSource{}
		var deleted []int64
		for rows.Next() {
			var (
				id                    int64
				harness, session, was string
			)
			if err := rows.Scan(&id, &harness, &session, &was); err != nil {
				return errors.Join(err, rows.Close())
			}
			now, named := sources[session]
			switch {
			case named:
			case unlisted[harness] == store.UnlistedDeleted:
				deleted = append(deleted, id)
				continue
			case unlisted[harness] == store.UnlistedKept:
				now = model.SaidInIndex
			default:
				continue
			}
			if string(now) != was {
				moved[id] = now
			}
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		for id, now := range moved {
			if _, err := tx.ExecContext(ctx, `UPDATE conversations SET source = ? WHERE id = ?`, string(now), id); err != nil {
				return err
			}
		}
		for _, id := range deleted {
			if _, err := tx.ExecContext(ctx, `DELETE FROM conversations WHERE id = ?`, id); err != nil {
				return err
			}
		}
		return nil
	})
}

func (d *SearchDB) PutWhole(ctx context.Context, host string, at time.Time) error {
	return d.write(ctx, "record a whole pass", func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO whole (host, at) VALUES (?, ?) ON CONFLICT (host) DO UPDATE SET at = excluded.at`, host, ms(at))
		return err
	})
}

func (d *SearchDB) SearchStats(ctx context.Context) (store.SearchStats, error) {
	const what = "read the search index's numbers"
	s := store.SearchStats{WholeAt: map[string]time.Time{}}
	if err := d.reader.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(*) FILTER (WHERE source = 'index'),
		(SELECT COUNT(*) FROM messages) FROM conversations WHERE left_out = 0`).
		Scan(&s.Conversations, &s.Alone, &s.Messages); err != nil {
		return s, searchErr(what, err)
	}
	rows, err := d.reader.QueryContext(ctx, `SELECT host, at FROM whole`)
	if err != nil {
		return s, searchErr(what, err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			host string
			at   int64
		)
		if err := rows.Scan(&host, &at); err != nil {
			return s, searchErr(what, err)
		}
		s.WholeAt[host] = fromMS(at)
	}
	if err := rows.Err(); err != nil {
		return s, searchErr(what, err)
	}
	for _, name := range []string{d.path, d.path + "-wal"} {
		switch info, err := os.Stat(name); {
		case err == nil:
			s.Bytes += info.Size()
		case !errors.Is(err, fs.ErrNotExist):
			return s, fmt.Errorf("%s: %w", what, err)
		}
	}
	return s, nil
}

func (d *SearchDB) FindSaid(ctx context.Context, match string, each, limit int) ([]store.SaidHit, int, error) {
	const what = "search what was said"
	if match == "" {
		return nil, 0, nil
	}
	if limit <= 0 {
		limit = -1 // SQLite's word for no limit
	}
	rows, err := d.reader.QueryContext(ctx, `
		WITH found AS MATERIALIZED (SELECT rowid AS id, rank AS score FROM words WHERE words MATCH ?),
		placed AS (
			SELECT m.id, m.conversation, f.score, COUNT(*) OVER (PARTITION BY m.conversation) AS matches,
				ROW_NUMBER() OVER (PARTITION BY m.conversation ORDER BY f.score, m.id DESC) AS place
			FROM found f JOIN messages m ON m.id = f.id
		),
		listed AS (
			SELECT id, DENSE_RANK() OVER (ORDER BY last_at DESC, id) AS nth, COUNT(*) OVER () AS total
			FROM conversations WHERE id IN (SELECT conversation FROM placed)
		)
		SELECT c.host, c.harness, c.session, COALESCE(NULLIF(c.named, ''), c.title), c.folder, c.last_at, c.source, p.matches, p.score, l.total,
			m.item, m.record, m.kind, m.at, m.text
		FROM listed l JOIN conversations c ON c.id = l.id JOIN placed p ON p.conversation = l.id JOIN messages m ON m.id = p.id
		WHERE p.place <= ? AND (? < 0 OR l.nth <= ?) ORDER BY l.nth, p.place`, match, each, limit, limit)
	if err != nil {
		return nil, 0, searchErr(what, err)
	}
	defer rows.Close()
	var out []store.SaidHit
	total := 0
	for rows.Next() {
		var (
			h            store.SaidHit
			source, kind string
			last, at     int64
		)
		if err := rows.Scan(&h.Host, &h.Harness, &h.Session, &h.Title, &h.Folder, &last, &source, &h.Matches, &h.Score, &total,
			&h.Item, &h.Record, &kind, &at, &h.Text); err != nil {
			return nil, 0, searchErr(what, err)
		}
		h.LastAt, h.At, h.Source, h.Kind = fromEpoch(last), fromEpoch(at), model.SaidSource(source), model.RecordKind(kind)
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, searchErr(what, err)
	}
	return out, total, nil
}

func (d *SearchDB) PromptsSince(ctx context.Context, since time.Time, limit int) ([]store.SaidPrompt, error) {
	const what = "read what you typed"
	rows, err := d.reader.QueryContext(ctx, `
		SELECT c.host, c.harness, c.session, COALESCE(NULLIF(c.named, ''), c.title), c.folder, c.source, m.record, m.at, m.text
		FROM conversations c JOIN messages m ON m.conversation = c.id AND m.item = ''
		WHERE c.last_at >= ?1 AND m.kind = ?2 AND m.at >= ?1 ORDER BY m.at DESC, m.id DESC LIMIT ?3`,
		sinceEpoch(since), string(model.RecordPrompt), limit)
	if err != nil {
		return nil, searchErr(what, err)
	}
	defer rows.Close()
	var out []store.SaidPrompt
	for rows.Next() {
		var (
			p      store.SaidPrompt
			source string
			at     int64
		)
		if err := rows.Scan(&p.Host, &p.Harness, &p.Session, &p.Title, &p.Folder, &source, &p.Record, &at, &p.Text); err != nil {
			return nil, searchErr(what, err)
		}
		p.Source, p.Kind, p.At = model.SaidSource(source), model.RecordPrompt, fromEpoch(at)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, searchErr(what, err)
	}
	return out, nil
}

func (d *SearchDB) SaidIn(ctx context.Context, c store.ConversationKey) (store.SaidIn, error) {
	var (
		in     store.SaidIn
		source string
	)
	err := d.reader.QueryRowContext(ctx, `SELECT harness, folder, source FROM conversations WHERE host = ? AND session = ? AND left_out = 0`, c.Host, c.Session).
		Scan(&in.Harness, &in.Folder, &source)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return store.SaidIn{}, store.ErrNotFound
	case err != nil:
		return store.SaidIn{}, searchErr("find a conversation in the search index", err)
	}
	in.Source = model.SaidSource(source)
	return in, nil
}

func (d *SearchDB) SaidAround(ctx context.Context, c store.ConversationKey, item string, q store.SaidQuery) (store.SaidPage, error) {
	const what = "read what the search index kept"
	var conversation int64
	err := d.reader.QueryRowContext(ctx, `SELECT id FROM conversations WHERE host = ? AND session = ? AND left_out = 0`, c.Host, c.Session).Scan(&conversation)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return store.SaidPage{}, nil
	case err != nil:
		return store.SaidPage{}, searchErr(what, err)
	}
	var before, after []keptSaid
	read := func(from int64, back bool, limit int) ([]keptSaid, error) {
		return d.saidFrom(ctx, conversation, item, from, back, limit)
	}
	switch {
	case q.After > 0, q.First:
		after, err = read(q.After, false, q.Limit)
	case q.Before > 0:
		before, err = read(q.Before, true, q.Limit)
	case q.Record != "":
		var at int64
		err = d.reader.QueryRowContext(ctx, `SELECT id FROM messages WHERE conversation = ? AND item = ? AND record = ? ORDER BY id LIMIT 1`,
			conversation, item, q.Record).Scan(&at)
		if errors.Is(err, sql.ErrNoRows) {
			return store.SaidPage{}, nil
		}
		if err == nil {
			before, err = read(at, true, q.Limit/2)
		}
		if err == nil {
			after, err = read(at-1, false, q.Limit-q.Limit/2)
		}
	default:
		before, err = read(1<<62, true, q.Limit)
	}
	if err != nil {
		return store.SaidPage{}, searchErr(what, err)
	}
	return d.pageOf(ctx, conversation, item, slices.Concat(before, after))
}

// keptSaid is a message with its id.
type keptSaid struct {
	id int64
	harness.Said
}

// saidFrom returns up to limit messages of item in conversation, oldest first:
// those before id from (back), or after it.
func (d *SearchDB) saidFrom(ctx context.Context, conversation int64, item string, from int64, back bool, limit int) ([]keptSaid, error) {
	query := `SELECT id, record, kind, at, text FROM messages WHERE conversation = ? AND item = ? AND id > ? ORDER BY id LIMIT ?`
	if back {
		query = `SELECT id, record, kind, at, text FROM messages WHERE conversation = ? AND item = ? AND id < ? ORDER BY id DESC LIMIT ?`
	}
	rows, err := d.reader.QueryContext(ctx, query, conversation, item, from, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []keptSaid
	for rows.Next() {
		var (
			s    keptSaid
			kind string
			at   int64
		)
		if err := rows.Scan(&s.id, &s.Record, &kind, &at, &s.Text); err != nil {
			return nil, err
		}
		s.Kind, s.At = model.RecordKind(kind), fromEpoch(at)
		out = append(out, s)
	}
	if back {
		slices.Reverse(out)
	}
	return out, rows.Err()
}

// pageOf is said as a page, with whether there is more around it.
func (d *SearchDB) pageOf(ctx context.Context, conversation int64, item string, said []keptSaid) (store.SaidPage, error) {
	if len(said) == 0 {
		return store.SaidPage{}, nil
	}
	p := store.SaidPage{First: said[0].id, Last: said[len(said)-1].id}
	for _, s := range said {
		p.Said = append(p.Said, s.Said)
	}
	if err := d.reader.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM messages WHERE conversation = ?1 AND item = ?2 AND id < ?3),
		EXISTS (SELECT 1 FROM messages WHERE conversation = ?1 AND item = ?2 AND id > ?4)`,
		conversation, item, p.First, p.Last).Scan(&p.Earlier, &p.Later); err != nil {
		return store.SaidPage{}, searchErr("read what the search index kept", err)
	}
	return p, nil
}
