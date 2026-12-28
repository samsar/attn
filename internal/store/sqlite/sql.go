package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	sqlitedriver "modernc.org/sqlite"
	sqlitelib "modernc.org/sqlite/lib"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/statement"
	"github.com/samsar/attn/internal/textutil"
)

// The sql tool runs one read-only SELECT or WITH over the copy (copy.go),
// for questions the stats tools don't cover. With no authorizer, three
// fences hold: the copy holds only the views; attn checks the statement
// (statement.Check); and the connection is read-only and immutable, with
// ATTACH off and lengths bounded, each query opening its own connection to
// the copy and closing it after.

const (
	// copyEvery is how old the copy may get before a query rebuilds it.
	copyEvery = time.Minute
	// buildTimeout bounds a copy build, under its own context;
	// queryTimeout bounds a query, including its wait for its turn.
	buildTimeout = 5 * time.Second
	queryTimeout = 5 * time.Second
	// maxRows and maxRowBytes cap a query's result; maxValueRunes caps a
	// text value in it.
	maxRows       = 1000
	maxRowBytes   = 256 << 10
	maxValueRunes = 4000
	// maxValueBytes is the longest string or blob a query may make or read.
	maxValueBytes = 1 << 20
)

// queryOptions open the copy read-only and immutable, so no write, lock or
// journal is ever made; query_only is a second fence, which a PRAGMA could
// undo but mode=ro outlasts; defensive refuses writes to the schema and
// raw pages.
const queryOptions = "mode=ro&immutable=1&_query_only=1&_defensive=1"

// StatsSQL runs the sql tool's statements on the copy of attn.db in dir,
// rebuilding it on a query when it is over copyEvery old. One query or
// build runs at a time, so renaming a new copy never replaces a file a
// query has open.
type StatsSQL struct {
	db        *DB
	dir       string
	chiefHome string
	log       *slog.Logger
	now       func() time.Time
	// turn is held by the running query while it builds and reads the
	// copy; asOf is when the current copy was built, zero for none;
	// closed says Remove ran, so a late query can't rebuild a copy the
	// daemon would leave behind.
	turn     chan struct{}
	asOf     time.Time
	builtGen uint64
	closed   bool
	// buildTimeout and queryTimeout are the package's, shortened in tests.
	buildTimeout, queryTimeout time.Duration
}

// NewStatsSQL returns the sql tool over the copy of d in dir, with the
// desk's agents identified by chiefHome. It removes any copy a previous
// daemon left, so none outlives the daemon that built it; Remove does the
// same when this daemon stops.
func (d *DB) NewStatsSQL(dir, chiefHome string, log *slog.Logger) (*StatsSQL, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("make the folder of the stats copy: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // G302: a folder, which its owner must be able to enter
		return nil, fmt.Errorf("restrict the folder of the stats copy: %w", err)
	}
	if err := removeCopies(dir); err != nil {
		return nil, err
	}
	return &StatsSQL{
		db: d, dir: dir, chiefHome: chiefHome, log: log, now: time.Now, turn: make(chan struct{}, 1),
		buildTimeout: buildTimeout, queryTimeout: queryTimeout,
	}, nil
}

// Remove deletes the copy, so a daemon that stops cleanly leaves no
// readable copy of the board behind. A query in flight finishes first.
func (s *StatsSQL) Remove() error {
	s.turn <- struct{}{}
	defer func() { <-s.turn }()
	s.closed = true
	s.asOf = time.Time{}
	return removeCopies(s.dir)
}

// Query runs stmt on the copy. It returns statement.ErrRefused unless stmt
// is one SELECT or WITH; a *statement.QueryError for SQLite's refusal or a
// timeout with nothing read; and another error when the copy couldn't be
// built and there's no older one to read.
func (s *StatsSQL) Query(ctx context.Context, stmt string) (model.SQLResult, error) {
	stmt, err := statement.Check(stmt)
	if err != nil {
		return model.SQLResult{}, err
	}
	qctx, cancel := context.WithTimeout(ctx, s.queryTimeout)
	defer cancel()
	select {
	case s.turn <- struct{}{}:
	case <-qctx.Done():
		return model.SQLResult{}, s.stopped(ctx, "waiting for the query before it")
	}
	defer func() { <-s.turn }()
	if s.closed {
		return model.SQLResult{}, errors.New("the daemon is stopping")
	}
	if err := s.fresh(ctx); err != nil {
		return model.SQLResult{}, err
	}
	qctx, cancel = context.WithTimeout(ctx, s.queryTimeout)
	defer cancel()
	start := time.Now()
	out, err := s.run(qctx, stmt)
	switch {
	case err != nil && qctx.Err() != nil && ctx.Err() == nil:
		return model.SQLResult{}, s.stopped(ctx, "")
	case err != nil:
		return model.SQLResult{}, err
	}
	out.AsOf, out.TookMS = s.asOf, time.Since(start).Milliseconds()
	return out, nil
}

// stopped returns the error for a query that timed out during while, or
// the caller's own cancellation if that came first.
func (s *StatsSQL) stopped(ctx context.Context, while string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	words := fmt.Sprintf("stopped after %s", s.queryTimeout)
	if while != "" {
		words += ", " + while
	}
	return &statement.QueryError{Words: words}
}

// fresh rebuilds the copy if it is over copyEvery old or missing, under
// its own context so the query's deadline doesn't cut the build short. A
// failed build leaves the old copy to answer, its as_of showing its age;
// with none, the query fails. Callers hold the turn.
func (s *StatsSQL) fresh(ctx context.Context) error {
	now := s.now()
	if !s.asOf.IsZero() && now.Sub(s.asOf) <= copyEvery {
		return nil
	}
	gen := s.db.writeGen.Load()
	if !s.asOf.IsZero() && gen == s.builtGen && now.Sub(s.asOf) < time.Hour {
		return nil
	}
	bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.buildTimeout)
	defer cancel()
	err := s.db.buildCopy(bctx, s.dir, s.chiefHome, now)
	if err == nil {
		s.asOf = now
		s.builtGen = gen
		return nil
	}
	if bctx.Err() != nil {
		err = fmt.Errorf("it took over %s: %w", s.buildTimeout, err)
	}
	if s.asOf.IsZero() {
		return fmt.Errorf("attn couldn't build the copy of attn.db that sql reads: %w", err)
	}
	s.log.Warn("the stats copy wasn't built again; sql reads the last one", "err", err, "as_of", s.asOf)
	return nil
}

// run runs stmt on its own connection to the current copy, with the
// limits every query connection gets.
func (s *StatsSQL) run(ctx context.Context, stmt string) (_ model.SQLResult, err error) {
	db, err := sql.Open("sqlite", fileURI(filepath.Join(s.dir, copyName), queryOptions))
	if err != nil {
		return model.SQLResult{}, fmt.Errorf("open the stats copy: %w", err)
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	conn, err := db.Conn(ctx)
	if err != nil {
		return model.SQLResult{}, fmt.Errorf("open the stats copy: %w", err)
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	if err := limit(conn); err != nil {
		return model.SQLResult{}, err
	}
	rows, err := conn.QueryContext(ctx, materialized(stmt))
	if err != nil {
		return model.SQLResult{}, sqliteError(err)
	}
	defer rows.Close()
	return readRows(rows)
}

// materialized wraps stmt so its first maxRows+1 rows are all computed in
// the first step, the only one the driver interrupts when the query's
// context ends; otherwise a statement with a slow second row would run
// past its time. stmt ends in neither ; nor a comment (statement.Check),
// and the line break before ) ends any line comment in it.
func materialized(stmt string) string {
	return fmt.Sprintf("WITH attn_rows AS MATERIALIZED (SELECT * FROM (\n%s\n) LIMIT %d) SELECT * FROM attn_rows", stmt, maxRows+1)
}

// limit bounds statements on conn: no attached database (a file,
// :memory:, or VACUUM INTO's), no string or blob over maxValueBytes, and
// no statement over statement.MaxBytes.
func limit(conn *sql.Conn) error {
	for _, l := range []struct{ id, value int }{
		{sqlitelib.SQLITE_LIMIT_ATTACHED, 0},
		{sqlitelib.SQLITE_LIMIT_LENGTH, maxValueBytes},
		{sqlitelib.SQLITE_LIMIT_SQL_LENGTH, statement.MaxBytes},
	} {
		if _, err := sqlitedriver.Limit(conn, l.id, l.value); err != nil {
			return fmt.Errorf("limit the stats copy's connection: %w", err)
		}
	}
	return nil
}

// readRows returns rows' columns and up to maxRows rows within
// maxRowBytes, noting where it stopped short.
func readRows(rows *sql.Rows) (model.SQLResult, error) {
	names, err := rows.Columns()
	if err != nil {
		return model.SQLResult{}, sqliteError(err)
	}
	types, err := rows.ColumnTypes()
	if err != nil {
		return model.SQLResult{}, sqliteError(err)
	}
	out := model.SQLResult{Columns: make([]model.SQLColumn, len(names)), Rows: [][]any{}}
	for i, n := range names {
		out.Columns[i] = model.SQLColumn{Name: cleanText(n), Type: strings.ToUpper(types[i].DatabaseTypeName())}
	}
	size := 0
	for rows.Next() {
		if len(out.Rows) == maxRows {
			out.Cut = model.SQLCutRows
			return out, nil
		}
		row, err := scanRow(rows, len(names))
		if err != nil {
			return model.SQLResult{}, err
		}
		if size += rowJSONSize(row); size > maxRowBytes {
			out.Cut = model.SQLCutBytes
			return out, nil
		}
		typeColumns(out.Columns, row)
		out.Rows = append(out.Rows, row)
	}
	if err := rows.Err(); err != nil {
		return model.SQLResult{}, sqliteError(err)
	}
	return out, nil
}

// scanRow scans the current row, converting each value (value).
func scanRow(rows *sql.Rows, n int) ([]any, error) {
	vals := make([]any, n)
	ptrs := make([]any, n)
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		return nil, sqliteError(err)
	}
	for i, v := range vals {
		vals[i] = value(v)
	}
	return vals, nil
}

// rowJSONSize computes the encoded JSON byte length of row without allocating
// a JSON buffer per row.
func rowJSONSize(row []any) int {
	if len(row) == 0 {
		return 2 // "[]"
	}
	n := 2 + len(row) - 1 // '[' + ']' + commas
	var num [32]byte
	for _, v := range row {
		switch x := v.(type) {
		case nil:
			n += 4 // null
		case int64:
			n += len(strconv.AppendInt(num[:0], x, 10))
		case float64:
			n += len(strconv.AppendFloat(num[:0], x, 'g', -1, 64))
		case bool:
			if x {
				n += 4
			} else {
				n += 5
			}
		case string:
			n += jsonStringSize(x)
		case model.SQLBlob:
			// {"blob_bytes":<N>}
			n += 15 + len(strconv.AppendInt(num[:0], int64(x.Bytes), 10))
		default:
			n += jsonStringSize(fmt.Sprint(x))
		}
	}
	return n
}

func jsonStringSize(s string) int {
	n := 2 + len(s)
	for i := range len(s) {
		c := s[i]
		switch {
		case c == '"' || c == '\\':
			n++
		case c == '<' || c == '>' || c == '&':
			n += 5 // \u003c etc. as encoding/json escapes HTML
		case c < 0x20:
			switch c {
			case '\b', '\f', '\n', '\r', '\t':
				n++
			default:
				n += 5 // \u00xx
			}
		}
	}
	return n
}

// value converts a SQLite value for the result: integers and reals as is
// (non-finite reals as words), text cut to maxValueRunes and cleaned like
// every attn mcp string, and a blob as its length only.
func value(v any) any {
	switch v := v.(type) {
	case float64:
		if math.IsInf(v, 0) || math.IsNaN(v) {
			return fmt.Sprint(v)
		}
		return v
	case string:
		return cleanText(v)
	case []byte:
		return model.SQLBlob{Bytes: len(v)}
	case time.Time:
		return v.Format(time.RFC3339Nano)
	}
	return v
}

// cleanText sanitizes s like every attn mcp string: escape sequences and
// control characters removed, on one line, cut to maxValueRunes.
func cleanText(s string) string {
	text, _ := textutil.Text(s, 0)
	return textutil.Clean(text, maxValueRunes)
}

// typeColumns gives each untyped column (an expression's) the type of its
// first non-NULL value.
func typeColumns(cols []model.SQLColumn, row []any) {
	for i, v := range row {
		if cols[i].Type != "" || v == nil {
			continue
		}
		switch v.(type) {
		case int64:
			cols[i].Type = "INTEGER"
		case float64:
			cols[i].Type = "REAL"
		case model.SQLBlob:
			cols[i].Type = "BLOB"
		default:
			cols[i].Type = "TEXT"
		}
	}
}

// sqliteError returns SQLite's refusal of a statement in its own words,
// cleaned, for the caller to correct.
func sqliteError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return err
	}
	// The driver ends SQLite's message with its result code, "(1)".
	words := resultCode.ReplaceAllString(err.Error(), "")
	return &statement.QueryError{Words: cleanText(words)}
}

// resultCode matches the result code the driver appends to SQLite's
// message.
var resultCode = regexp.MustCompile(` \([0-9]+\)$`)
