package sqlite

import (
	"bytes"
	"database/sql"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/statement"
	"github.com/samsar/attn/internal/stats"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/migrations"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata")

// statsDB returns a database holding what the copy's views show and what
// they omit, with a secret planted everywhere no view reads: run and
// hosted-run arguments, an idempotency answer, an operation's hashes, and
// a transcript path. Its agent's card has the chief's health line, and
// the chief ran an errand on it.
func statsDB(t *testing.T, fsys fs.FS) *DB {
	t.Helper()
	db := openTest(t, fsys).DB
	ctx := t.Context()
	a := agent("a-000000000001")
	a.Cwd = "/Users/test/projects/api/.claude/worktrees/fix"
	desk := agent("a-0000000000c1")
	desk.Cwd = "/tmp/attn/chief"
	err := db.Write(ctx, func(tx store.Tx) error {
		for _, x := range []store.Agent{a, desk} {
			if err := tx.PutAgent(x); err != nil {
				return err
			}
		}
		if err := tx.PutCardField(a.ID, yours(model.FieldTitle, "fix the refresh", 1)); err != nil {
			return err
		}
		if err := tx.PutCardField(a.ID, store.CardField{Name: model.FieldHealth, Value: `{"verdict":"watch","why":"the same test failing"}`,
			By: model.AuthorChief, At: t0, Version: 2}); err != nil {
			return err
		}
		if err := tx.PutErrand(model.Errand{ID: "e-000000000001", Agent: a.ID, Why: model.ErrandTripwire, Tripwire: model.TripRepeatedFailure,
			Version: 1, Through: 1, Model: "sonnet", State: model.ErrandDone, TokensIn: 900, TokensOut: 80, CostUSD: 0.0125,
			Wrote: []string{model.FieldHealth}, Verdict: model.VerdictWatch, StartedAt: t0, EndedAt: t0.Add(30 * time.Second)}); err != nil {
			return err
		}
		if err := tx.PutRun(store.Run{Key: "pid:1:1", AgentID: a.ID, PID: 1, StartedAt: t0}); err != nil {
			return err
		}
		if err := tx.PutRunArgs("pid:1:1", []string{"--append-system-prompt", "SECRET-RUN-ARGS"}); err != nil {
			return err
		}
		if err := tx.PutHosted(store.Hosted{RunID: "r-000000000001", AgentID: desk.ID, Harness: "claude", Dir: "/tmp/attn/chief",
			Args: []string{"SECRET-HOSTED-ARGS"}, State: store.HostedLive, CreatedAt: t0}); err != nil {
			return err
		}
		if err := tx.PutRequest(store.Request{Key: "k-1", AgentID: a.ID, Action: "park", Hash: "h", Response: []byte("SECRET-RESPONSE"), At: t0}); err != nil {
			return err
		}
		if err := tx.PutOperation(store.Operation{ID: "o-1", Key: "k-2", Kind: "reply", AgentID: a.ID, Hash: "SECRET-OP-HASH",
			PromptHash: "SECRET-PROMPT-HASH", State: model.OperationSent, CreatedAt: t0}); err != nil {
			return err
		}
		if err := tx.PutTranscriptRead(store.TranscriptRead{Path: "/Users/test/.claude/projects/SECRET-PATH/s-1.jsonl", SessionID: "s-1"}); err != nil {
			return err
		}
		if err := tx.PutConversation("s-1", a.ID, t0); err != nil {
			return err
		}
		if err := tx.AddTokens(store.Tokens{SessionID: "s-1", Day: "2026-10-03", Model: "claude-opus-5-5", Responses: 3, Output: 30}); err != nil {
			return err
		}
		if err := tx.PutClaudeTotal(store.ClaudeTotal{SessionID: "s-1", Process: 9, CostUSD: 0.5, ReadAt: t0}); err != nil {
			return err
		}
		for _, s := range []store.UsageSample{
			{Host: "local", Harness: "claude", ConfigDir: "/c", Limit: "claude", Window: "five_hour", Minutes: 300, ReportedAt: t0, UsedPercent: 12.5, ResetsAt: t0},
			{Host: "box", Harness: "other", ConfigDir: "/o", Limit: "extra", Window: "primary", ReportedAt: t0, UsedPercent: 104.5},
		} {
			if err := tx.PutUsageSample(s); err != nil {
				return err
			}
		}
		for _, e := range []store.Event{
			{At: t0, Source: store.SourcePoll, Type: store.EventAdopted, AgentID: a.ID, Payload: []byte(`{"run":"pid:1:1"}`)},
			{At: t0, Source: store.SourceYou, Type: store.EventIntent, AgentID: a.ID, Payload: []byte(`{"from":{"intent":"active"},"to":{"intent":"done"},"claude":"ended","process":"pid:9:SECRET-PROCESS"}`)},
		} {
			if _, err := tx.Append(e); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RollUp(ctx, "2026-10-03", []store.AgentDay{{Day: "2026-10-03", AgentID: a.ID, Metric: "turns", Value: 2}}, t0); err != nil {
		t.Fatal(err)
	}
	return db
}

// newSQL returns the sql tool over db's copy in a temporary folder, with
// the desk's home /tmp/attn/chief and clock now.
func newSQL(t *testing.T, db *DB, now func() time.Time) *StatsSQL {
	t.Helper()
	s, err := db.NewStatsSQL(filepath.Join(t.TempDir(), "stats"), "/tmp/attn/chief", slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	s.now = now
	return s
}

// clock is a clock a test moves.
type clock struct{ at time.Time }

func (c *clock) now() time.Time { return c.at }

func query(t *testing.T, s *StatsSQL, stmt string) model.SQLResult {
	t.Helper()
	res, err := s.Query(t.Context(), stmt)
	if err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
	return res
}

// Remove deletes the copy, so a daemon that stops cleanly leaves no board
// copy behind.
func TestStatsSQLRemove(t *testing.T) {
	d := openTest(t, migrations.FS)
	s := newSQL(t, d.DB, (&clock{at: t0}).now)
	query(t, s, "SELECT 1 AS n")
	path := filepath.Join(s.dir, copyName)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("no copy to remove: %v", err)
	}
	temp := filepath.Join(s.dir, copyTemp)
	if err := os.WriteFile(temp, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(s.dir, "keep.txt")
	if err := os.WriteFile(foreign, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the copy remains: %v", err)
	}
	if _, err := os.Stat(temp); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the unfinished copy remains: %v", err)
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Errorf("a file attn didn't write was removed: %v", err)
	}
	if err := s.Remove(); err != nil {
		t.Errorf("a second remove: %v", err)
	}
	if _, err := s.Query(t.Context(), "SELECT 1 AS n"); err == nil {
		t.Error("a query after remove rebuilt the copy")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a late query left the copy: %v", err)
	}
}

// Remove waits for a query already reading the copy before it takes it
// away.
func TestStatsSQLRemoveWaits(t *testing.T) {
	d := openTest(t, migrations.FS)
	s := newSQL(t, d.DB, (&clock{at: t0}).now)
	query(t, s, "SELECT 1 AS n")
	s.turn <- struct{}{} // a query holds the turn
	done := make(chan error, 1)
	go func() { done <- s.Remove() }()
	select {
	case <-done:
		t.Fatal("Remove returned while a query held the turn")
	case <-time.After(20 * time.Millisecond):
	}
	<-s.turn
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.dir, copyName)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the copy remains: %v", err)
	}
}

// The copy's tables and columns match testdata/copy_schema.golden (which
// attn mcp's test checks the sql tool's description against), and nothing
// else: no attn.db table beyond its views, and no journal beside the file.
func TestCopySchema(t *testing.T) {
	db := statsDB(t, upTo(t, latest(t)))
	s := newSQL(t, db, (&clock{t0}).now)
	res := query(t, s, `SELECT m.name, group_concat(p.name || ' ' || p.type, ', ')
		FROM sqlite_master m JOIN pragma_table_info(m.name) p WHERE m.type = 'table' GROUP BY m.name ORDER BY m.rowid`)
	lines := make([]string, 0, len(res.Rows))
	for _, row := range res.Rows {
		lines = append(lines, fmt.Sprintf("%s: %s", row[0], row[1]))
	}
	got := strings.Join(lines, "\n") + "\n"
	path := filepath.Join("testdata", "copy_schema.golden")
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("the copy's schema:\n%s\nwant:\n%s", got, want)
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != copyName {
		t.Errorf("the copy's folder holds %v; want the copy alone", entries)
	}
	for _, p := range []string{s.dir, filepath.Join(s.dir, copyName)} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if want := map[bool]os.FileMode{true: 0o700, false: 0o600}[info.IsDir()]; info.Mode().Perm() != want {
			t.Errorf("%s mode %v, want %v", filepath.Base(p), info.Mode().Perm(), want)
		}
	}
}

// The copy's views hold what they claim: an agent's project, a worktree
// counted as its repository's, the user's title where written, the desk's
// agent marked, each conversation's agent beside its tokens and totals, and
// the usage samples of every harness.
func TestCopyViews(t *testing.T) {
	db := statsDB(t, upTo(t, latest(t)))
	s := newSQL(t, db, (&clock{t0}).now)
	res := query(t, s, `SELECT id, project, title, chief FROM agents ORDER BY id`)
	want := [][]any{
		{"a-000000000001", "/Users/test/projects/api", "fix the refresh", int64(0)},
		{"a-0000000000c1", "/tmp/attn/chief", "a title", int64(1)},
	}
	if fmt.Sprint(res.Rows) != fmt.Sprint(want) {
		t.Errorf("agents %v, want %v", res.Rows, want)
	}
	res = query(t, s, `SELECT t.agent_id, c.agent_id, t.output, c.cost_usd FROM tokens t JOIN claude_totals c USING (session_id)`)
	if fmt.Sprint(res.Rows) != fmt.Sprint([][]any{{"a-000000000001", "a-000000000001", int64(30), 0.5}}) {
		t.Errorf("tokens and totals %v", res.Rows)
	}
	res = query(t, s, `SELECT payload FROM events ORDER BY seq`)
	if want := [][]any{{`{"run":"pid:1:1"}`}, {`{"from":{"intent":"active"},"to":{"intent":"done"},"claude":"ended"}`}}; fmt.Sprint(res.Rows) != fmt.Sprint(want) {
		t.Errorf("events %v, want %v", res.Rows, want)
	}
	res = query(t, s, `SELECT field, author, json_extract(value, '$.verdict') FROM cards WHERE field = 'health'`)
	if fmt.Sprint(res.Rows) != fmt.Sprint([][]any{{"health", "chief", "watch"}}) {
		t.Errorf("the health line %v", res.Rows)
	}
	res = query(t, s, `SELECT agent_id, why, tripwire, state, verdict, wrote, started_at, ended_at - started_at FROM errands`)
	if want := [][]any{{"a-000000000001", "tripwire", "repeated_failure", "done", "watch", `["health"]`, t0.UnixMilli(), int64(30000)}}; fmt.Sprint(res.Rows) != fmt.Sprint(want) {
		t.Errorf("errands %v, want %v", res.Rows, want)
	}
	// Another harness's sample, without a length or a reset time, reads null.
	res = query(t, s, `SELECT host, harness, limit_id, window, minutes, used_percent, resets_at FROM usage_samples ORDER BY harness`)
	if want := [][]any{{"local", "claude", "claude", "five_hour", int64(300), 12.5, t0.UnixMilli()}, {"box", "other", "extra", "primary", nil, 104.5, nil}}; fmt.Sprint(res.Rows) != fmt.Sprint(want) {
		t.Errorf("usage samples %v, want %v", res.Rows, want)
	}
}

// No column a view omits can be read from the copy by any statement: no
// secret planted where no view reads is in the copy's bytes, nor in any
// page sqlite_dbpage returns.
func TestCopyHoldsOnlyTheViews(t *testing.T) {
	db := statsDB(t, upTo(t, latest(t)))
	s := newSQL(t, db, (&clock{t0}).now)
	query(t, s, "SELECT 1")
	file := filepath.Join(s.dir, copyName)
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	pages, err := sql.Open("sqlite", fileURI(file, "mode=ro"))
	if err != nil {
		t.Fatal(err)
	}
	defer pages.Close()
	var dump string
	if err := pages.QueryRowContext(t.Context(), `SELECT group_concat(hex(data), '') FROM sqlite_dbpage`).Scan(&dump); err != nil {
		t.Fatal(err)
	}
	raw, err := hex.DecodeString(dump)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"SECRET-RUN-ARGS", "SECRET-HOSTED-ARGS", "SECRET-RESPONSE", "SECRET-OP-HASH", "SECRET-PROMPT-HASH", "SECRET-PATH", "SECRET-PROCESS"} {
		if bytes.Contains(b, []byte(secret)) || bytes.Contains(raw, []byte(secret)) {
			t.Errorf("the copy holds %s", secret)
		}
	}
	if !bytes.Contains(raw, []byte("fix the refresh")) {
		t.Error("the pages read hold none of the views' rows: the check reads nothing")
	}
}

// The copy is built at most once a minute: a query within a minute of the
// last build reads it as it was; a later one gets a new copy with the
// changes.
func TestCopyBuiltOnceAMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := statsDB(t, upTo(t, latest(t)))
		s := newSQL(t, db, time.Now)
		first := query(t, s, "SELECT COUNT(*) FROM agents")
		putAgent(t, db, agent("a-000000000002"))
		time.Sleep(30 * time.Second)
		again := query(t, s, "SELECT COUNT(*) FROM agents")
		if !again.AsOf.Equal(first.AsOf) || fmt.Sprint(again.Rows) != "[[2]]" {
			t.Errorf("within a minute: as of %v (first %v), rows %v; want the same copy", again.AsOf, first.AsOf, again.Rows)
		}
		time.Sleep(31 * time.Second)
		later := query(t, s, "SELECT COUNT(*) FROM agents")
		if !later.AsOf.After(first.AsOf) || fmt.Sprint(later.Rows) != "[[3]]" {
			t.Errorf("past a minute: as of %v (first %v), rows %v; want a new copy with the new agent", later.AsOf, first.AsOf, later.Rows)
		}
	})
}

// A build past its deadline leaves the old copy to answer, its as_of
// showing its age, and no file of its own; with no copy, the query fails,
// saying the copy couldn't be built.
func TestCopyPastItsDeadline(t *testing.T) {
	db := statsDB(t, upTo(t, latest(t)))
	c := &clock{t0}
	s := newSQL(t, db, c.now)
	first := query(t, s, "SELECT COUNT(*) FROM agents")
	s.buildTimeout = time.Nanosecond
	c.at = c.at.Add(2 * time.Minute)
	stale := query(t, s, "SELECT COUNT(*) FROM agents")
	if !stale.AsOf.Equal(first.AsOf) {
		t.Errorf("as of %v, want the old copy's %v", stale.AsOf, first.AsOf)
	}
	if _, err := os.Stat(filepath.Join(s.dir, copyTemp)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the failed build left its file: %v", err)
	}
	none := newSQL(t, db, c.now)
	none.buildTimeout = time.Nanosecond
	if _, err := none.Query(t.Context(), "SELECT 1"); err == nil || !strings.Contains(err.Error(), "couldn't build the copy") {
		t.Errorf("with no copy: %v; want the build's failure", err)
	}
}

// One SELECT or WITH runs; attn refuses anything else before SQLite sees
// it; and SQLite refuses, on the copy's connection, whatever attn lets
// through that would write, load code or read another file.
func TestSQLStatements(t *testing.T) {
	db := statsDB(t, upTo(t, latest(t)))
	s := newSQL(t, db, (&clock{t0}).now)
	for _, ok := range []string{
		"SELECT id FROM agents",
		"with x as (select 1 as one) select one from x",
		"SELECT ';' AS semi -- a comment; PRAGMA query_only = 0",
		"/* first */ SELECT \"id\" FROM [agents] WHERE `title` != 'it''s; DROP';",
	} {
		if _, err := s.Query(t.Context(), ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, refused := range []string{
		"SELECT 1; SELECT 2", "PRAGMA query_only = 0", "ATTACH DATABASE ':memory:' AS m", "DETACH DATABASE main",
		"VACUUM INTO '/tmp/attn-test-vacuum.db'", "EXPLAIN SELECT 1", "SELECT 1; PRAGMA query_only = 0", "", "  ;  ",
		"DELETE FROM events", "SELECT 'unclosed", "SELECT 1\x00; PRAGMA query_only = 0", "VALUES (1)",
	} {
		if _, err := s.Query(t.Context(), refused); !errors.Is(err, statement.ErrRefused) {
			t.Errorf("%q: %v; want attn's refusal", refused, err)
		}
	}
	for _, tt := range []struct{ statement, want string }{
		{"WITH x AS (SELECT 1) DELETE FROM events", "syntax error"},
		{"WITH x AS (SELECT 1) INSERT INTO agents (id) SELECT 'a-x' FROM x", "syntax error"},
		{"SELECT load_extension('/tmp/x')", "not authorized"},
		{"SELECT zeroblob(1e8)", "too big"},
		{"SELECT printf('%.*c', 5e6, 'x')", "too big"},
		{"SELECT writefile('/tmp/x', 'y')", "no such function"},
		{"SELECT * FROM src.agents", "no such table"},
		{"SELECT args FROM runs", "no such column: args"},
		{"SELECT * FROM operations", "no such table"},
	} {
		_, err := s.Query(t.Context(), tt.statement)
		qerr, ok := errors.AsType[*statement.QueryError](err)
		if !ok || !strings.Contains(qerr.Words, tt.want) || strings.HasSuffix(qerr.Words, ")") {
			t.Errorf("%q: %v; want SQLite's refusal saying %q, without its result code", tt.statement, err, tt.want)
		}
	}
	if _, err := os.Stat("/tmp/attn-test-vacuum.db"); err == nil {
		t.Error("VACUUM INTO wrote a file")
	}
	// A PRAGMA's table-valued form takes no argument, so it changes nothing
	// either.
	if _, err := s.Query(t.Context(), "SELECT * FROM pragma_query_only(0)"); err == nil {
		t.Error("pragma_query_only(0) ran")
	}
}

// Results stop at 1,000 rows or 256 KB, saying so. A statement past its
// time is stopped at once, saying how long it ran, even when its second
// row is the slow one, since rows are computed in the first step, which
// the driver interrupts. Values come as SQLite gives them, text cleaned
// and cut, a blob as its length.
func TestSQLAnswer(t *testing.T) {
	db := statsDB(t, upTo(t, latest(t)))
	s := newSQL(t, db, (&clock{t0}).now)
	if res := query(t, s, "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n LIMIT 2000) SELECT i FROM n"); len(res.Rows) != 1000 || res.Cut != model.SQLCutRows {
		t.Errorf("2000 rows: %d, cut %q; want 1000, rows", len(res.Rows), res.Cut)
	}
	if res := query(t, s, "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n LIMIT 500) SELECT printf('%.*c', 2000, 'x') FROM n"); res.Cut != model.SQLCutBytes || len(res.Rows) == 0 || len(res.Rows) >= 500 {
		t.Errorf("1 MB of rows: %d, cut %q; want fewer than 500, bytes", len(res.Rows), res.Cut)
	}
	if res := query(t, s, "SELECT 1 WHERE 0"); res.Cut != "" || len(res.Rows) != 0 || res.Rows == nil {
		t.Errorf("no rows: %v, cut %q", res.Rows, res.Cut)
	}
	s.queryTimeout = 300 * time.Millisecond
	for _, slow := range []string{
		"WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n) SELECT COUNT(*) FROM n",
		"WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n) SELECT i FROM n WHERE i % 1000000000000 = 1",
	} {
		start := time.Now()
		_, err := s.Query(t.Context(), slow)
		if qerr, ok := errors.AsType[*statement.QueryError](err); !ok || !strings.Contains(qerr.Words, "stopped after 300ms") || time.Since(start) > 3*time.Second {
			t.Errorf("%q: %v after %v; want it stopped after its time", slow, err, time.Since(start))
		}
	}
	// The connection answers again afterwards, its limits kept.
	s.queryTimeout = queryTimeout
	if _, err := s.Query(t.Context(), "SELECT zeroblob(1e8)"); err == nil {
		t.Error("a query after one stopped lost its limits")
	}
	res := query(t, s, "SELECT 'a \x1b[31mred\x1b[0m word', printf('%.*c', 5000, 'y'), x'00ff', 2.5, NULL, 7, 1e999, length('a')")
	row := res.Rows[0]
	if row[0] != "a red word" || len([]rune(row[1].(string))) != maxValueRunes || row[2] != (model.SQLBlob{Bytes: 2}) ||
		row[3] != 2.5 || row[4] != nil || row[5] != int64(7) || row[6] != "+Inf" {
		t.Errorf("values %#v", row)
	}
	if types := fmt.Sprint(res.Columns); types != "[{'a red word' TEXT} {printf('%.*c', 5000, 'y') TEXT} {x'00ff' BLOB} {2.5 REAL} {NULL } {7 INTEGER} {1e999 TEXT} {length('a') INTEGER}]" {
		t.Errorf("columns %s", types)
	}
	if res := query(t, s, "SELECT 1 -- a comment the wrapping must end"); fmt.Sprint(res.Rows) != "[[1]]" {
		t.Errorf("a statement ending in a line comment: %v", res.Rows)
	}
	if res := query(t, s, "SELECT id, created_at FROM agents LIMIT 1"); res.Columns[0].Type != "TEXT" || res.Columns[1].Type != "INTEGER" {
		t.Errorf("a view's columns: %+v", res.Columns)
	}
}

// The copy's connection is the second fence: read-only and immutable, so
// writing the copy fails whatever PRAGMA runs first (query_only, which a
// PRAGMA can undo, guards only the temp schema); ATTACH and VACUUM INTO's
// file are refused by a limit of 0; and no journal or log appears beside
// the copy.
func TestCopyConnectionIsReadOnly(t *testing.T) {
	db := statsDB(t, upTo(t, latest(t)))
	s := newSQL(t, db, (&clock{t0}).now)
	query(t, s, "SELECT 1")
	conn, err := sql.Open("sqlite", fileURI(filepath.Join(s.dir, copyName), queryOptions))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	c, err := conn.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := limit(c); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ statement, want string }{
		{"CREATE TEMP TABLE made (x)", "readonly"},
		{"WITH x AS (SELECT 1) DELETE FROM events", "readonly"},
		{"PRAGMA query_only = 0; INSERT INTO agents (id) VALUES ('a-x')", "readonly"},
		{"ATTACH DATABASE ':memory:' AS m", "too many attached"},
		{"VACUUM INTO '/tmp/attn-test-vacuum-2.db'", "too many attached"},
	} {
		if _, err := c.ExecContext(t.Context(), tt.statement); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%q: %v; want it refused, %q", tt.statement, err, tt.want)
		}
	}
	if _, err := os.Stat("/tmp/attn-test-vacuum-2.db"); err == nil {
		t.Error("VACUUM INTO wrote a file")
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil || len(entries) != 1 {
		t.Errorf("the copy's folder holds %v, %v; want the copy alone", entries, err)
	}
}

// One query runs at a time: the next waits its turn within its own time,
// and past it is told it waited.
func TestSQLOneAtATime(t *testing.T) {
	db := statsDB(t, upTo(t, latest(t)))
	s := newSQL(t, db, (&clock{t0}).now)
	query(t, s, "SELECT 1")
	s.queryTimeout = 50 * time.Millisecond
	s.turn <- struct{}{}
	_, err := s.Query(t.Context(), "SELECT 1")
	<-s.turn
	if qerr, ok := errors.AsType[*statement.QueryError](err); !ok || !strings.Contains(qerr.Words, "waiting for the query before it") {
		t.Errorf("a query whose turn didn't come: %v", err)
	}
}

// The copy's project matches internal/stats's: a Claude Code worktree, or
// a folder in one, counts as its repository's.
func TestProjectIsStats(t *testing.T) {
	db := openTest(t, upTo(t, latest(t))).DB
	cwds := []string{
		"/Users/test/projects/api", "/Users/test/projects/api/.claude/worktrees/fix", "/Users/test/projects/api/.claude/worktrees/fix/sub",
		"/Users/test/projects/api/.claude/worktrees", "/Users/test/.claude/worktrees/x/.claude/worktrees/y", "/", "",
	}
	for i, cwd := range cwds {
		a := agent(fmt.Sprintf("a-%012d", i))
		a.Cwd = cwd
		putAgent(t, db, a)
	}
	s := newSQL(t, db, (&clock{t0}).now)
	res := query(t, s, "SELECT folder, project FROM agents ORDER BY id")
	for _, row := range res.Rows {
		if want := stats.Project(row[0].(string)); row[1] != want {
			t.Errorf("the project of %q: %q in the copy, %q in internal/stats", row[0], row[1], want)
		}
	}
}

func TestCopySkipsRebuildWhenUnchanged(t *testing.T) {
	db := statsDB(t, upTo(t, latest(t)))
	c := &clock{t0}
	s := newSQL(t, db, c.now)
	first := query(t, s, "SELECT COUNT(*) FROM agents")
	info1, err := os.Stat(filepath.Join(s.dir, copyName))
	if err != nil {
		t.Fatal(err)
	}
	// Advance past copyEvery without writing to attn.db: no rebuild should run.
	c.at = c.at.Add(5 * time.Minute)
	second := query(t, s, "SELECT COUNT(*) FROM agents")
	info2, err := os.Stat(filepath.Join(s.dir, copyName))
	if err != nil {
		t.Fatal(err)
	}
	if !second.AsOf.Equal(first.AsOf) || !os.SameFile(info1, info2) {
		t.Errorf("unchanged DB rebuilt copy: asOf %v -> %v", first.AsOf, second.AsOf)
	}
	// Once a write commits, a query past copyEvery rebuilds and sees the new row.
	putAgent(t, db, agent("a-000000000099"))
	c.at = c.at.Add(2 * time.Minute)
	third := query(t, s, "SELECT COUNT(*) FROM agents")
	if !third.AsOf.After(first.AsOf) || fmt.Sprint(third.Rows) != "[[3]]" {
		t.Errorf("after write: asOf %v, rows %v; want rebuilt copy with 3 agents", third.AsOf, third.Rows)
	}
}
