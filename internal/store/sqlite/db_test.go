package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/migrations"
)

var t0 = time.Date(2026, 10, 3, 12, 0, 0, 0, time.Local)

// testDB is a fresh database in a temporary directory, with the backup
// directory beside it.
type testDB struct {
	*DB
	dir string
}

func openTest(t *testing.T, fsys fs.FS) testDB {
	t.Helper()
	dir := t.TempDir()
	db, err := open(t.Context(), filepath.Join(dir, "attn.db"), filepath.Join(dir, "backups"), fsys, t0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return testDB{db, dir}
}

// Deleted rows are overwritten, so a pruned prompt or argument doesn't
// linger in attn.db's free pages.
func TestSecureDelete(t *testing.T) {
	d := openTest(t, migrations.FS)
	var on int
	if err := d.db.QueryRowContext(t.Context(), "PRAGMA secure_delete").Scan(&on); err != nil || on != 1 {
		t.Errorf("secure_delete = %d, %v; want 1", on, err)
	}
}

func (d testDB) reopen(t *testing.T, fsys fs.FS, now time.Time) (*DB, error) {
	t.Helper()
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := open(t.Context(), filepath.Join(d.dir, "attn.db"), filepath.Join(d.dir, "backups"), fsys, now)
	if err == nil {
		t.Cleanup(func() { db.Close() })
	}
	return db, err
}

func version(t *testing.T, db *DB) int64 {
	t.Helper()
	var v int64
	if err := db.db.QueryRowContext(t.Context(), `SELECT MAX(version_id) FROM goose_db_version`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// event returns event seq from the log, or a zero Event if it isn't there.
func event(t *testing.T, db *DB, seq int64) store.Event {
	t.Helper()
	var (
		e               store.Event
		at              int64
		source, payload string
	)
	err := db.db.QueryRowContext(t.Context(), `SELECT seq, at, source, type, agent_id, session_id, payload FROM events WHERE seq = ?`, seq).
		Scan(&e.Seq, &at, &source, &e.Type, &e.AgentID, &e.SessionID, &payload)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return store.Event{}
	case err != nil:
		t.Fatal(err)
	}
	e.At, e.Source, e.Payload = fromMS(at), store.Source(source), []byte(payload)
	return e
}

func mode(t *testing.T, path string) fs.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

// upTo returns the real migrations up to version v. Their numbers may
// skip ones used by parallel branches.
func upTo(t *testing.T, v int) fstest.MapFS {
	t.Helper()
	names, err := fs.Glob(migrations.FS, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	fsys := fstest.MapFS{}
	for _, name := range names {
		n, err := goose.NumericComponent(name)
		if err != nil {
			t.Fatal(err)
		}
		if n > int64(v) {
			continue
		}
		b, err := fs.ReadFile(migrations.FS, name)
		if err != nil {
			t.Fatal(err)
		}
		fsys[name] = &fstest.MapFile{Data: b}
	}
	if len(fsys) == 0 {
		t.Fatalf("no migrations up to %d", v)
	}
	return fsys
}

// latest returns the schema version this attn knows, its newest
// migration's.
func latest(t *testing.T) int {
	t.Helper()
	v, err := schemaOf(migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	return int(v)
}

// withNext returns the real migrations plus one more, from a newer attn.
func withNext(t *testing.T) fs.FS {
	t.Helper()
	fsys := upTo(t, latest(t))
	fsys[fmt.Sprintf("%03d_test.sql", latest(t)+1)] = &fstest.MapFile{
		Data: []byte("-- +goose Up\nCREATE TABLE test_next (x INTEGER) STRICT;\n-- +goose Down\nDROP TABLE test_next;\n"),
	}
	return fsys
}

func TestOpenCreatesAndMigrates(t *testing.T) {
	d := openTest(t, migrations.FS)
	if v := version(t, d.DB); v != int64(latest(t)) {
		t.Errorf("schema version %d, want %d", v, latest(t))
	}
	if m := mode(t, filepath.Join(d.dir, "attn.db")); m != 0o600 {
		t.Errorf("attn.db mode %v, want 0600", m)
	}
	var journal string
	if err := d.db.QueryRowContext(t.Context(), `PRAGMA journal_mode`).Scan(&journal); err != nil || journal != "wal" {
		t.Errorf("journal mode %q, %v; want wal", journal, err)
	}
	// A fresh database has nothing to copy before migrating.
	if _, err := os.Stat(filepath.Join(d.dir, "backups")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a fresh database was backed up: %v", err)
	}
	// Reopening at the same version changes nothing.
	db, err := d.reopen(t, migrations.FS, t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if v := version(t, db); v != int64(latest(t)) {
		t.Errorf("schema version %d after reopening, want %d", v, latest(t))
	}
}

// Schema is the version Open migrates to, which a newer attn's migrations
// raise.
func TestSchema(t *testing.T) {
	v, err := Schema()
	if err != nil || v != int64(latest(t)) {
		t.Errorf("Schema() = %d, %v; want %d", v, err, latest(t))
	}
	if v, err := schemaOf(withNext(t)); err != nil || v != int64(latest(t)+1) {
		t.Errorf("with a newer migration: %d, %v; want %d", v, err, latest(t)+1)
	}
	bad := fstest.MapFS{"first.sql": &fstest.MapFile{}}
	if _, err := schemaOf(bad); err == nil || !strings.Contains(err.Error(), "first.sql") {
		t.Errorf("a migration without a version: %v", err)
	}
}

// A database holding data is copied before a migration, and the copy is
// the database as it was.
func TestMigrateCopiesFirst(t *testing.T) {
	d := openTest(t, migrations.FS)
	putAgent(t, d.DB, agent("a-000000000001"))

	db, err := d.reopen(t, withNext(t), t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	next := latest(t) + 1
	if v := version(t, db); v != int64(next) {
		t.Errorf("schema version %d, want %d", v, next)
	}
	backups, err := filepath.Glob(filepath.Join(d.dir, "backups", fmt.Sprintf("attn-*-before-v%d.db", next)))
	if err != nil || len(backups) != 1 {
		t.Fatalf("backups %v, %v; want one copy before v%d", backups, err, next)
	}
	if m := mode(t, backups[0]); m != 0o600 {
		t.Errorf("backup mode %v, want 0600", m)
	}
	copied, err := sql.Open("sqlite", backups[0]+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer copied.Close()
	var n int
	if err := copied.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM agents`).Scan(&n); err != nil || n != 1 {
		t.Errorf("the copy holds %d agents, %v; want the one written before", n, err)
	}
	if err := copied.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM test_next`).Scan(&n); err == nil {
		t.Error("the copy has the migrated table: it was taken after the migration")
	}
}

// A version 1 database gains the due flag, its agents not due. Only SQL
// reads it here, since the store reads the newest schema's columns.
func TestMigrateToDue(t *testing.T) {
	d := openTest(t, upTo(t, 1))
	if _, err := d.db.ExecContext(t.Context(), `INSERT INTO agents VALUES
		('a-000000000001', 'local', 0, 'interactive', '/p', 't', 'folder', '', 'paused', '', '', NULL, 0, 0, '', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	db, err := d.reopen(t, upTo(t, 2), t0)
	if err != nil {
		t.Fatal(err)
	}
	var (
		due    bool
		intent string
	)
	err = db.db.QueryRowContext(t.Context(), `SELECT due, intent FROM agents WHERE id = 'a-000000000001'`).Scan(&due, &intent)
	if err != nil || due || intent != string(model.IntentPaused) {
		t.Errorf("after the migration: due %v, intent %s, %v", due, intent, err)
	}
	if backups, err := filepath.Glob(filepath.Join(d.dir, "backups", "attn-*-before-v2.db")); err != nil || len(backups) != 1 {
		t.Errorf("backups %v, %v; want one copy before v2", backups, err)
	}
}

// A version 2 database loses the columns undo used, and keeps the rest of
// its agents.
func TestMigrateDropsUndo(t *testing.T) {
	d := openTest(t, upTo(t, 2))
	if _, err := d.db.ExecContext(t.Context(), `INSERT INTO agents VALUES
		('a-000000000001', 'local', 0, 'interactive', '/p', 't', 'folder', 's-1', 'paused', '', 'after lunch', NULL, 0, 7, 'you', 3, 5, 1)`); err != nil {
		t.Fatal(err)
	}
	db, err := d.reopen(t, upTo(t, 3), t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(t.Context(), `SELECT change_seq, change_source FROM agents`); err == nil {
		t.Error("the columns undo kept are still there")
	}
	var note string
	var seen, attention int64
	err = db.db.QueryRowContext(t.Context(), `SELECT note, seen_through, attention_seq FROM agents`).Scan(&note, &seen, &attention)
	if err != nil || note != "after lunch" || seen != 3 || attention != 5 {
		t.Errorf("after the migration: %q, %d, %d, %v", note, seen, attention, err)
	}
	if backups, err := filepath.Glob(filepath.Join(d.dir, "backups", "attn-*-before-v3.db")); err != nil || len(backups) != 1 {
		t.Errorf("backups %v, %v; want one copy before v3", backups, err)
	}
}

// A version 3 database gains the exit column, its agents ending as before;
// the store reads them whole, an agent with no record of when attn first
// saw its conversation counting as begun (migration 11).
func TestMigrateToExit(t *testing.T) {
	d := openTest(t, upTo(t, 3))
	if _, err := d.db.ExecContext(t.Context(), `INSERT INTO agents VALUES
		('a-000000000001', 'local', 0, 'interactive', '/p', 't', 'folder', 's-1', 'paused', '', 'after lunch', NULL, 0, 3, 5, 1)`); err != nil {
		t.Fatal(err)
	}
	db, err := d.reopen(t, migrations.FS, t0)
	if err != nil {
		t.Fatal(err)
	}
	a, err := db.Agent(t.Context(), "a-000000000001")
	want := store.Agent{
		ID: "a-000000000001", Host: "local", Harness: "claude", CreatedAt: fromMS(0), Kind: "interactive", Cwd: "/p", Title: "t",
		TitleSource: model.TitleFromFolder, SessionID: "s-1",
		Intent:      store.Intent{Kind: model.IntentPaused, Note: "after lunch", At: fromMS(0)},
		SeenThrough: 3, AttentionSeq: 5, Due: true, Begun: true,
	}
	if err != nil || a != want {
		t.Errorf("after the migration: %+v, %v; want %+v", a, err, want)
	}
	exited := agent("a-000000000002")
	exited.Exit = model.ExitClosed
	putAgent(t, db, exited)
	if got, err := db.Agent(t.Context(), exited.ID); err != nil || got.Exit != model.ExitClosed {
		t.Errorf("an exited agent reads back as %+v, %v", got, err)
	}
	if backups, err := filepath.Glob(filepath.Join(d.dir, "backups", fmt.Sprintf("attn-*-before-v%d.db", latest(t)))); err != nil || len(backups) != 1 {
		t.Errorf("backups %v, %v; want one copy before the migration", backups, err)
	}
}

// A version 4 database gains the cards table, which version 14 splits into
// fields: its agents have none until the user writes one, and the store
// keeps the card apart from the agent's row, so agent writes leave it
// alone; a cleared field reads back empty.
func TestMigrateToCards(t *testing.T) {
	d := openTest(t, upTo(t, 4))
	if _, err := d.db.ExecContext(t.Context(), `INSERT INTO agents VALUES
		('a-000000000001', 'local', 0, 'interactive', '/p', 't', 'ai_title', 's-1', 'active', '', '', NULL, 0, 3, 5, 0, '')`); err != nil {
		t.Fatal(err)
	}
	db, err := d.reopen(t, migrations.FS, t0)
	if err != nil {
		t.Fatal(err)
	}
	a, err := db.Agent(t.Context(), "a-000000000001")
	if err != nil || a.Card != (store.Card{}) || a.Title != "t" {
		t.Fatalf("after the migration: %+v, %v", a, err)
	}
	putFields(t, db, a.ID, yours(model.FieldTitle, "fix the race", 1), yours(model.FieldGoal, "refresh tokens safely", 1),
		yours(model.FieldDoneWhen, "CI green", 1), yours(model.FieldStands, "tests pass", 2))
	a.Title = "a newer title of Claude's"
	putAgent(t, db, a) // its card as read before: empty
	a.Card = store.Card{Title: "fix the race", Goal: "refresh tokens safely", DoneWhen: "CI green", Version: 2}
	if got, err := db.Agent(t.Context(), a.ID); err != nil || got != a {
		t.Errorf("with a card: %+v, %v; want %+v", got, err, a)
	}
	putFields(t, db, a.ID, yours(model.FieldTitle, "", 3), yours(model.FieldGoal, "", 3), yours(model.FieldDoneWhen, "", 3))
	if got, err := db.Agent(t.Context(), a.ID); err != nil || got.Card != (store.Card{Version: 3}) {
		t.Errorf("once cleared: %+v, %v", got.Card, err)
	}
	if backups, err := filepath.Glob(filepath.Join(d.dir, "backups", fmt.Sprintf("attn-*-before-v%d.db", latest(t)))); err != nil || len(backups) != 1 {
		t.Errorf("backups %v, %v; want one copy before the migration", backups, err)
	}
}

// Version 13's cards become the user's fields at version 1, dated by the
// last edit in the event log, else the agent's start, with one write per
// carded agent; the last-seen time comes from the last seen event.
// Migrating down keeps the cards table.
func TestMigrateToCardVersions(t *testing.T) {
	d := openTest(t, upTo(t, 13))
	ctx := t.Context()
	agentRow := `('%s', 'local', 7, 'interactive', '/p', 't', 'ai_title', 's', 'active', '', '', NULL, 0, 3, 5, 0, '', '', '', 1)`
	if _, err := d.db.ExecContext(ctx, `INSERT INTO agents VALUES `+fmt.Sprintf(agentRow, "a-000000000001")+`, `+
		fmt.Sprintf(agentRow, "a-000000000002")+`, `+fmt.Sprintf(agentRow, "a-000000000003")+`;
		INSERT INTO cards VALUES ('a-000000000001', 'mine', 'ship it', ''), ('a-000000000002', '', '', 'CI green');
		INSERT INTO events (at, source, type, v, agent_id, session_id, payload) VALUES
			(100, 'you', 'card', 1, 'a-000000000001', 's', '{"from":{},"to":{"title":"first","goal":"ship it"}}'),
			(200, 'you', 'card', 1, 'a-000000000001', 's', '{"from":{"title":"first","goal":"ship it"},"to":{"title":"mine","goal":"ship it"}}'),
			(300, 'you', 'seen', 1, 'a-000000000001', 's', '{"through":3}'),
			(400, 'you', 'seen', 1, 'a-000000000001', 's', '{"through":4}'),
			(500, 'you', 'seen', 1, 'a-000000000003', 's', '{"through":4}')`); err != nil {
		t.Fatal(err)
	}
	db, err := d.reopen(t, migrations.FS, t0)
	if err != nil {
		t.Fatal(err)
	}
	fields := func(id string) map[string]store.CardField {
		t.Helper()
		got, err := db.CardFields(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]store.CardField{}
		for _, f := range got {
			out[f.Name] = f
		}
		return out
	}
	want := map[string]store.CardField{
		model.FieldTitle: {Name: model.FieldTitle, Value: "mine", By: model.AuthorYou, At: fromMS(200), Version: 1},
		model.FieldGoal:  {Name: model.FieldGoal, Value: "ship it", By: model.AuthorYou, At: fromMS(100), Version: 1},
	}
	if got := fields("a-000000000001"); !maps.Equal(got, want) {
		t.Errorf("the first agent's card: %+v, want %+v", got, want)
	}
	want = map[string]store.CardField{model.FieldDoneWhen: {Name: model.FieldDoneWhen, Value: "CI green", By: model.AuthorYou, At: fromMS(7), Version: 1}}
	if got := fields("a-000000000002"); !maps.Equal(got, want) {
		t.Errorf("the second agent's card, no edit in the log: %+v, want %+v", got, want)
	}
	if got := fields("a-000000000003"); len(got) != 0 {
		t.Errorf("an agent without a card has fields %+v", got)
	}
	for id, wantAgent := range map[string]struct {
		card   store.Card
		seen   int64
		seenAt time.Time
	}{
		"a-000000000001": {store.Card{Title: "mine", Goal: "ship it", Version: 1}, 1, fromMS(400)},
		"a-000000000002": {store.Card{DoneWhen: "CI green", Version: 1}, 1, time.Time{}},
		"a-000000000003": {store.Card{}, 0, fromMS(500)},
	} {
		a, err := db.Agent(ctx, id)
		if err != nil || a.Card != wantAgent.card || a.CardSeen != wantAgent.seen || !a.SeenAt.Equal(wantAgent.seenAt) {
			t.Errorf("%s: card %+v, seen %d at %v, %v; want %+v", id, a.Card, a.CardSeen, a.SeenAt, err, wantAgent)
		}
	}
	if v, err := db.CardVersions(ctx, "a-000000000001", 10); err != nil || len(v) != 1 ||
		v[0].Version != 1 || v[0].By != model.AuthorYou || !v[0].At.Equal(fromMS(200)) || !slices.Equal(v[0].Fields, []string{model.FieldTitle, model.FieldGoal}) {
		t.Errorf("the first agent's versions: %+v, %v", v, err)
	}

	// Down again: the cards table holds what was written.
	p, err := goose.NewProvider(goose.DialectSQLite3, db.db, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 13); err != nil {
		t.Fatal(err)
	}
	var title, goal, doneWhen string
	if err := db.db.QueryRowContext(ctx, `SELECT title, goal, done_when FROM cards WHERE agent_id = 'a-000000000001'`).Scan(&title, &goal, &doneWhen); err != nil ||
		title != "mine" || goal != "ship it" || doneWhen != "" {
		t.Errorf("down again: %q %q %q, %v", title, goal, doneWhen, err)
	}
}

// A version 5 database learns who set each agent's intent from its last
// intent event, and gains the index for when each agent's last run ended.
func TestMigrateToArchived(t *testing.T) {
	d := openTest(t, upTo(t, 5))
	ctx := t.Context()
	if _, err := d.db.ExecContext(ctx, `INSERT INTO agents VALUES
		('a-000000000001', 'local', 0, 'interactive', '/p', 't', 'ai_title', 's-1', 'done', '', '', NULL, 0, 3, 5, 0, ''),
		('a-000000000002', 'local', 0, 'interactive', '/p', 't', 'ai_title', 's-2', 'dropped', '', '', NULL, 0, 3, 5, 0, ''),
		('a-000000000003', 'local', 0, 'interactive', '/p', 't', 'ai_title', 's-3', 'active', '', '', NULL, 0, 3, 5, 0, '')`); err != nil {
		t.Fatal(err)
	}
	// The first marked done by the user, then back, then done by its /exit;
	// the second dropped by the user; the third never set.
	if _, err := d.db.ExecContext(ctx, `INSERT INTO events (at, source, type, v, agent_id, session_id, payload) VALUES
		(1, 'you', 'intent', 1, 'a-000000000001', 's-1', '{}'),
		(2, 'poll', 'intent', 1, 'a-000000000001', 's-1', '{}'),
		(3, 'hook', 'intent', 1, 'a-000000000001', 's-1', '{}'),
		(4, 'poll', 'activity', 1, 'a-000000000001', 's-1', '{}'),
		(5, 'you', 'intent', 1, 'a-000000000002', 's-2', '{}'),
		(6, 'poll', 'activity', 1, 'a-000000000003', 's-3', '{}')`); err != nil {
		t.Fatal(err)
	}
	db, err := d.reopen(t, migrations.FS, t0)
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]store.Source{"a-000000000001": store.SourceHook, "a-000000000002": store.SourceYou, "a-000000000003": ""} {
		if a, err := db.Agent(ctx, id); err != nil || a.Intent.By != want {
			t.Errorf("%s: set by %q, %v; want %q", id, a.Intent.By, err, want)
		}
	}
	var n int
	if err := db.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'runs_agent'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("runs_agent: %d, %v", n, err)
	}
}

// Archived is every agent Followed omits, with when its last run ended;
// who set its intent reads back as written.
func TestArchived(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	done := agent("a-000000000001")
	done.Intent = store.Intent{Kind: model.IntentDone, At: t0, By: store.SourceHook}
	dropped := agent("a-000000000002")
	dropped.Intent = store.Intent{Kind: model.IntentDropped, At: t0, By: store.SourceYou}
	ended := agent("a-000000000003")
	live := agent("a-000000000004")
	paused := agent("a-000000000005")
	paused.Intent = store.Intent{Kind: model.IntentPaused, At: t0, By: store.SourceYou}
	due := agent("a-000000000006")
	due.Due = true
	exited := agent("a-000000000007")
	exited.Exit = model.ExitClosed
	err := db.Write(ctx, func(tx store.Tx) error {
		return errors.Join(
			tx.PutAgent(done), tx.PutAgent(dropped), tx.PutAgent(ended), tx.PutAgent(live), tx.PutAgent(paused),
			tx.PutAgent(due), tx.PutAgent(exited),
			// The done agent ran twice; the live one ran once before.
			tx.PutRun(store.Run{Key: "pid:1:1", AgentID: done.ID, PID: 1, StartedAt: t0}),
			tx.EndRun("pid:1:1", t0.Add(time.Minute)),
			tx.PutRun(store.Run{Key: "pid:1:2", AgentID: done.ID, PID: 1, StartedAt: t0}),
			tx.EndRun("pid:1:2", t0.Add(time.Hour)),
			tx.PutRun(store.Run{Key: "pid:3:3", AgentID: ended.ID, PID: 3, StartedAt: t0}),
			tx.EndRun("pid:3:3", t0.Add(2*time.Hour)),
			tx.PutRun(store.Run{Key: "pid:4:3", AgentID: live.ID, PID: 4, StartedAt: t0}),
			tx.EndRun("pid:4:3", t0.Add(time.Minute)),
			tx.PutRun(store.Run{Key: "pid:4:4", AgentID: live.ID, PID: 4, StartedAt: t0}),
		)
	})
	if err != nil {
		t.Fatal(err)
	}
	archived, err := db.Archived(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []store.Archived{{Agent: done, RunEnded: t0.Add(time.Hour)}, {Agent: dropped}, {Agent: ended, RunEnded: t0.Add(2 * time.Hour)}}
	if !slices.Equal(archived, want) {
		t.Errorf("Archived = %+v\nwant %+v", archived, want)
	}
	for id, want := range map[string]time.Time{done.ID: t0.Add(time.Hour), dropped.ID: {}, live.ID: t0.Add(time.Minute)} {
		if got, err := db.RunEnded(ctx, id); err != nil || !got.Equal(want) {
			t.Errorf("RunEnded(%s) = %v, %v; want %v", id, got, err, want)
		}
	}
	// When each agent's last run ended is read through the index, not by
	// scanning every run for each archived agent.
	if plan := queryPlan(t, db, selectArchived); !strings.Contains(plan, "runs_agent") {
		t.Errorf("the query plan doesn't use runs_agent:\n%s", plan)
	}
}

// An agent's conversations are its session ids and when attn first saw
// them, in that order.
func TestConversations(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	a := agent("a-000000000001")
	err := db.Write(t.Context(), func(tx store.Tx) error {
		return errors.Join(tx.PutAgent(a), tx.PutAgent(agent("a-000000000002")),
			tx.PutConversation("s-b", a.ID, t0.Add(time.Minute)),
			tx.PutConversation("s-a", a.ID, t0),
			tx.PutConversation("s-c", "a-000000000002", t0))
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []store.Conversation{{SessionID: "s-a", StartedAt: t0}, {SessionID: "s-b", StartedAt: t0.Add(time.Minute)}}
	if got, err := db.Conversations(t.Context(), a.ID); err != nil || !slices.Equal(got, want) {
		t.Errorf("Conversations = %+v, %v", got, err)
	}
	if got, err := db.Conversations(t.Context(), "a-ffffffffffff"); err != nil || len(got) != 0 {
		t.Errorf("an agent without any: %q, %v", got, err)
	}
}

// A version 6 database gains the index for reading one agent's events.
func TestMigrateToEventsByAgent(t *testing.T) {
	d := openTest(t, upTo(t, 6))
	if _, err := d.db.ExecContext(t.Context(), `INSERT INTO agents VALUES
		('a-000000000001', 'local', 0, 'interactive', '/p', 't', 'ai_title', 's-1', 'active', '', '', NULL, 0, 3, 5, 0, '', '');
		INSERT INTO events (at, source, type, v, agent_id, session_id, payload) VALUES
		(1, 'poll', 'agent.adopted', 1, 'a-000000000001', 's-1', '{}')`); err != nil {
		t.Fatal(err)
	}
	db, err := d.reopen(t, migrations.FS, t0)
	if err != nil {
		t.Fatal(err)
	}
	if events, err := db.Events(t.Context(), "a-000000000001", 0, 10); err != nil || len(events) != 1 || events[0].Type != store.EventAdopted {
		t.Errorf("after the migration: %+v, %v", events, err)
	}
	if backups, err := filepath.Glob(filepath.Join(d.dir, "backups", fmt.Sprintf("attn-*-before-v%d.db", latest(t)))); err != nil || len(backups) != 1 {
		t.Errorf("backups %v, %v; want one copy before the migration", backups, err)
	}
}

// An agent's events page from the newest back, before a seq; its
// lifecycle is the events that begin and end its runs and conversations,
// oldest first. Both read through events_agent, never every agent's
// events.
func TestEvents(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	a, b := agent("a-000000000001"), agent("a-000000000002")
	var seqs []int64
	err := db.Write(ctx, func(tx store.Tx) error {
		if err := errors.Join(tx.PutAgent(a), tx.PutAgent(b)); err != nil {
			return err
		}
		for i, e := range []store.Event{
			{AgentID: a.ID, Type: store.EventAdopted, Source: store.SourcePoll, SessionID: "s-1"},
			{AgentID: a.ID, Type: store.EventActivity, Source: store.SourceHook, SessionID: "s-1", Payload: json.RawMessage(`{"activity":"running"}`)},
			{AgentID: b.ID, Type: store.EventAdopted, Source: store.SourcePoll, SessionID: "s-9"},
			{AgentID: a.ID, Type: store.EventConversationStarted, Source: store.SourcePoll, SessionID: "s-2"},
			{AgentID: a.ID, Type: store.EventIntent, Source: store.SourceYou, SessionID: "s-2"},
			{AgentID: a.ID, Type: store.EventRunEnded, Source: store.SourcePoll, SessionID: "s-2", Payload: json.RawMessage(`{"run":"pid:1:1","exit":"on_purpose"}`)},
		} {
			e.At = t0.Add(time.Duration(i) * time.Minute)
			if e.Payload == nil {
				e.Payload = json.RawMessage(`{}`)
			}
			seq, err := tx.Append(e)
			if err != nil {
				return err
			}
			seqs = append(seqs, seq)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	types := func(events []store.Event) []string {
		out := make([]string, len(events))
		for i, e := range events {
			out[i] = e.Type
		}
		return out
	}
	newest, err := db.Events(ctx, a.ID, 0, 3)
	if want := []string{store.EventRunEnded, store.EventIntent, store.EventConversationStarted}; err != nil || !slices.Equal(types(newest), want) {
		t.Fatalf("the newest 3: %q, %v", types(newest), err)
	}
	if e := newest[0]; e.Seq != seqs[5] || e.Source != store.SourcePoll || e.SessionID != "s-2" || !e.At.Equal(t0.Add(5*time.Minute)) || string(e.Payload) != `{"run":"pid:1:1","exit":"on_purpose"}` {
		t.Errorf("the newest: %+v", e)
	}
	older, err := db.Events(ctx, a.ID, newest[2].Seq, 10)
	if want := []string{store.EventActivity, store.EventAdopted}; err != nil || !slices.Equal(types(older), want) {
		t.Errorf("before seq %d: %q, %v", newest[2].Seq, types(older), err)
	}
	life, err := db.Lifecycle(ctx, a.ID)
	if want := []string{store.EventAdopted, store.EventConversationStarted, store.EventRunEnded}; err != nil || !slices.Equal(types(life), want) {
		t.Errorf("lifecycle %q, %v", types(life), err)
	}
	if none, err := db.Events(ctx, "a-ffffffffffff", 0, 10); err != nil || len(none) != 0 {
		t.Errorf("an agent without any: %+v, %v", none, err)
	}
	for _, q := range []string{selectEvents + ` AND seq < ? ORDER BY seq DESC LIMIT ?`, selectEvents + ` AND type IN (?, ?) ORDER BY seq DESC`} {
		if plan := queryPlan(t, db, q, a.ID, 1, 2); !strings.Contains(plan, "events_agent") {
			t.Errorf("the query plan doesn't use events_agent:\n%s", plan)
		}
	}
}

// What each agent with a live run was last seen doing: its newest event that
// says so, found through events_agent rather than by reading every event.
func TestLastActivities(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	live, begun, gone, silent := agent("a-000000000001"), agent("a-000000000002"), agent("a-000000000003"), agent("a-000000000004")
	want := map[string]int64{}
	err := db.Write(ctx, func(tx store.Tx) error {
		for i, a := range []store.Agent{live, begun, gone, silent} {
			if err := errors.Join(tx.PutAgent(a), tx.PutRun(store.Run{Key: "pid:" + a.ID, AgentID: a.ID, PID: i + 1, StartedAt: t0})); err != nil {
				return err
			}
		}
		for _, e := range []store.Event{
			{AgentID: live.ID, Type: store.EventAdopted},
			{AgentID: live.ID, Type: store.EventActivity},
			{AgentID: begun.ID, Type: store.EventRunStarted},
			{AgentID: gone.ID, Type: store.EventActivity},
			{AgentID: live.ID, Type: store.EventIntent},
			{AgentID: silent.ID, Type: store.EventIntent},
		} {
			e.At, e.Source, e.Payload = t0, store.SourcePoll, json.RawMessage(`{}`)
			seq, err := tx.Append(e)
			if err != nil {
				return err
			}
			if e.Type != store.EventIntent && e.AgentID != gone.ID {
				want[e.AgentID] = seq
			}
		}
		return tx.EndRun("pid:"+gone.ID, t0)
	})
	if err != nil {
		t.Fatal(err)
	}
	last, err := db.LastActivities(ctx)
	got := map[string]int64{}
	for id, e := range last {
		got[id] = e.Seq
	}
	if err != nil || !maps.Equal(got, want) {
		t.Errorf("LastActivities = %v, %v; want %v", got, err, want)
	}
	plan := queryPlan(t, db, selectLastActivities, store.EventAdopted, store.EventRunStarted, store.EventActivity)
	if !strings.Contains(plan, "events_agent") || strings.Contains(plan, "SCAN e") {
		t.Errorf("the query plan reads every event:\n%s", plan)
	}
}

// An agent's open runs are its unended ones, oldest first, found through
// runs_agent rather than by scanning every run.
func TestOpenRuns(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	a, b := agent("a-000000000001"), agent("a-000000000002")
	err := db.Write(ctx, func(tx store.Tx) error {
		return errors.Join(tx.PutAgent(a), tx.PutAgent(b),
			tx.PutRun(store.Run{Key: "bg:5f3e9a1c", AgentID: a.ID, PID: 2, StartedAt: t0.Add(time.Hour)}),
			tx.PutRun(store.Run{Key: "pid:1:1", AgentID: a.ID, PID: 1, StartedAt: t0}),
			tx.PutRun(store.Run{Key: "pid:1:0", AgentID: a.ID, PID: 1, StartedAt: t0.Add(-time.Hour)}),
			tx.EndRun("pid:1:0", t0),
			tx.PutRun(store.Run{Key: "pid:3:3", AgentID: b.ID, PID: 3, StartedAt: t0}))
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := db.OpenRuns(ctx, a.ID); err != nil || !slices.Equal(got, []string{"pid:1:1", "bg:5f3e9a1c"}) {
		t.Errorf("OpenRuns = %q, %v", got, err)
	}
	if got, err := db.OpenRuns(ctx, "a-ffffffffffff"); err != nil || len(got) != 0 {
		t.Errorf("an agent without any: %q, %v", got, err)
	}
	if plan := queryPlan(t, db, selectOpenRuns, a.ID); !strings.Contains(plan, "runs_agent") {
		t.Errorf("the query plan doesn't use runs_agent:\n%s", plan)
	}
}

// queryPlan returns SQLite's plan for query with args, one step per line.
func queryPlan(t *testing.T, db *DB, query string, args ...any) string {
	t.Helper()
	rows, err := db.db.QueryContext(t.Context(), `EXPLAIN QUERY PLAN `+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(detail + "\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return plan.String()
}

func TestOpenRefusesANewerDatabase(t *testing.T) {
	d := openTest(t, withNext(t))
	_, err := d.reopen(t, migrations.FS, t0)
	want := fmt.Sprintf("attn.db is from a newer attn: it is at schema version %d, and this attn knows %d;", latest(t)+1, latest(t))
	if !errors.Is(err, ErrNewerSchema) || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want ErrNewerSchema saying %q", err, want)
	}
	db, err := d.reopen(t, withNext(t), t0)
	if err != nil {
		t.Fatal(err)
	}
	if v := version(t, db); v != int64(latest(t)+1) {
		t.Errorf("schema version %d after the refusal, want %d: it was touched", v, latest(t)+1)
	}
}

func TestOpenRefusesAQuestionMark(t *testing.T) {
	dir := t.TempDir()
	_, err := Open(t.Context(), filepath.Join(dir, "a?b", "attn.db"), dir, t0)
	if err == nil || !strings.Contains(err.Error(), "holds a ?") {
		t.Errorf("err = %v", err)
	}
}

func agent(id string) store.Agent {
	return store.Agent{
		ID: id, Host: "local", Harness: "claude", CreatedAt: t0, Kind: model.KindInteractive, Cwd: "/Users/test/p",
		Title: "a title", TitleSource: model.TitleFromAITitle, SessionID: "00000000-0000-4000-8000-000000000001",
		Intent: store.Intent{Kind: model.IntentActive, At: t0},
	}
}

func putAgent(t *testing.T, db *DB, a store.Agent) {
	t.Helper()
	if err := db.Write(t.Context(), func(tx store.Tx) error { return tx.PutAgent(a) }); err != nil {
		t.Fatal(err)
	}
}

func putFields(t *testing.T, db *DB, id string, fields ...store.CardField) {
	t.Helper()
	err := db.Write(t.Context(), func(tx store.Tx) error {
		for _, f := range fields {
			if err := tx.PutCardField(id, f); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// yours returns a card field the user wrote at t0, at version v.
func yours(name, value string, v int64) store.CardField {
	return store.CardField{Name: name, Value: value, By: model.AuthorYou, At: t0, Version: v}
}

func TestRecordsRoundTrip(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	paused := agent("a-000000000001")
	paused.Intent = store.Intent{Kind: model.IntentPaused, Until: t0.Add(time.Hour), At: t0, Note: "after lunch"}
	paused.SeenThrough, paused.AttentionSeq = 1, 3
	live := agent("a-000000000002")
	gone := agent("a-000000000003")
	due := agent("a-000000000004")
	due.Due = true
	exited := agent("a-000000000005")
	exited.Exit = model.ExitVanished
	exited.Card = store.Card{Goal: "find out why it crashed", Version: 1}
	exited.CardSeen, exited.SeenAt = 1, t0.Add(time.Minute)
	unresumed := agent("a-000000000006")
	unresumed.ResumeFailed = "its folder, /Users/test/p, is gone"
	unresumed.Begun = true

	var seq int64
	err := db.Write(ctx, func(tx store.Tx) error {
		var err error
		// An event can precede the row it points at, since references are
		// checked at commit.
		if seq, err = tx.Append(store.Event{At: t0, Source: store.SourcePoll, Type: store.EventAdopted, AgentID: live.ID, Payload: []byte(`{"run":"pid:2:2"}`)}); err != nil {
			return err
		}
		return errors.Join(
			tx.PutAgent(paused), tx.PutAgent(live), tx.PutAgent(gone), tx.PutAgent(due), tx.PutAgent(exited), tx.PutAgent(unresumed),
			tx.PutCardField(exited.ID, yours(model.FieldGoal, exited.Card.Goal, 1)),
			tx.PutRun(store.Run{Key: "pid:2:2", AgentID: live.ID, PID: 2, StartedAt: t0}),
			tx.PutRun(store.Run{Key: "pid:3:3", AgentID: gone.ID, PID: 3, StartedAt: t0}),
			tx.EndRun("pid:3:3", t0.Add(time.Minute)),
			tx.PutConversation("s-1", live.ID, t0),
			tx.PutConversation("s-1", gone.ID, t0), // already the live agent's
			tx.PutRequest(store.Request{Key: "k-1", AgentID: live.ID, Action: "park", Hash: "h", Response: []byte(`{}`), At: t0}),
		)
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, a := range []store.Agent{paused, due, exited, unresumed} {
		if got, err := db.Agent(ctx, a.ID); err != nil || got != a {
			t.Errorf("Agent = %+v, %v; want %+v", got, err, a)
		}
	}
	if _, err := db.Agent(ctx, "a-ffffffffffff"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a missing agent: %v", err)
	}
	if id, err := db.AgentForRun(ctx, "pid:3:3"); err != nil || id != gone.ID {
		t.Errorf("AgentForRun = %q, %v", id, err)
	}
	if _, err := db.AgentForRun(ctx, "pid:9:9"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a missing run: %v", err)
	}
	if id, err := db.AgentForSession(ctx, "s-1"); err != nil || id != live.ID {
		t.Errorf("AgentForSession = %q, %v; want the first agent it was recorded for", id, err)
	}
	if e := event(t, db, seq); e.Type != store.EventAdopted || e.AgentID != live.ID || !e.At.Equal(t0) || string(e.Payload) != `{"run":"pid:2:2"}` || e.Source != store.SourcePoll {
		t.Errorf("event %d = %+v", seq, e)
	}
	if r, err := db.Request(ctx, "k-1"); err != nil || r.Action != "park" || string(r.Response) != "{}" {
		t.Errorf("Request = %+v, %v", r, err)
	}

	// Followed: the held agent (all its runs ended or absent), the one with a
	// live run (with that run), the due one, the one that exited without the
	// user ending it, and the one whose resume failed.
	followed, err := db.Followed(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []store.Followed{{Agent: paused}, {Agent: live, RunKey: "pid:2:2"}, {Agent: due}, {Agent: exited}, {Agent: unresumed}}
	if !slices.Equal(followed, want) {
		t.Errorf("Followed = %+v, want %+v", followed, want)
	}

	// A run that comes back is live again.
	if err := db.Write(ctx, func(tx store.Tx) error {
		return tx.PutRun(store.Run{Key: "pid:3:3", AgentID: gone.ID, PID: 3, StartedAt: t0})
	}); err != nil {
		t.Fatal(err)
	}
	if followed, _ := db.Followed(ctx); len(followed) != 6 || followed[2].RunKey != "pid:3:3" {
		t.Errorf("after the run came back: %+v", followed)
	}
}

func TestWriteIsAllOrNothing(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	boom := errors.New("boom")
	err := db.Write(t.Context(), func(tx store.Tx) error {
		if err := tx.PutAgent(agent("a-000000000001")); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if _, err := db.Agent(t.Context(), "a-000000000001"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a failed write left its agent: %v", err)
	}
	// An event pointing at no agent fails the commit.
	err = db.Write(t.Context(), func(tx store.Tx) error {
		_, err := tx.Append(store.Event{At: t0, Source: store.SourcePoll, Type: store.EventActivity, AgentID: "a-ffffffffffff", Payload: []byte(`{}`)})
		return err
	})
	if err == nil {
		t.Error("an event for an agent that doesn't exist was committed")
	}
}

func TestPrune(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	now := t0.Add(60 * 24 * time.Hour)
	a := agent("a-000000000001")
	var old, recent int64
	err := db.Write(ctx, func(tx store.Tx) error {
		var err error
		if old, err = tx.Append(store.Event{At: now.Add(-31 * 24 * time.Hour), Source: store.SourcePoll, Type: store.EventActivity, AgentID: a.ID, Payload: []byte(`{}`)}); err != nil {
			return err
		}
		if recent, err = tx.Append(store.Event{At: now.Add(-29 * 24 * time.Hour), Source: store.SourcePoll, Type: store.EventActivity, AgentID: a.ID, Payload: []byte(`{}`)}); err != nil {
			return err
		}
		return errors.Join(tx.PutAgent(a),
			tx.PutRequest(store.Request{Key: "old", AgentID: a.ID, Action: "park", Hash: "h", Response: []byte(`{}`), At: now.Add(-25 * time.Hour)}),
			tx.PutRequest(store.Request{Key: "recent", AgentID: a.ID, Action: "park", Hash: "h", Response: []byte(`{}`), At: now.Add(-23 * time.Hour)}),
			tx.PutOperation(endedOperation("op-old", "k-old", a.ID, now.Add(-25*time.Hour))),
			tx.PutOperation(endedOperation("op-recent", "k-recent", a.ID, now.Add(-23*time.Hour))),
			tx.PutOperation(operation("op-open", "k-open", a.ID, model.OperationSent)),
			tx.PutHosted(endedHosted("r-00000000000a", a.ID, now.Add(-31*24*time.Hour))),
			tx.PutHosted(endedHosted("r-00000000000b", a.ID, now.Add(-29*24*time.Hour))),
			tx.PutHosted(hosted("r-00000000000c", a.ID, t0)),
			// The chief's desk: two runs of one agent ended 40 and 35 days ago, the
			// newer kept; one of another agent ended 31 days ago, kept.
			tx.PutHosted(inChiefsHome(endedHosted("r-00000000000d", a.ID, now.Add(-40*24*time.Hour)))),
			tx.PutHosted(inChiefsHome(endedHosted("r-00000000000e", a.ID, now.Add(-35*24*time.Hour)))),
			tx.PutHosted(inChiefsHome(endedHosted("r-00000000000f", "a-000000000003", now.Add(-31*24*time.Hour)))),
			tx.PutRun(store.Run{Key: "pid:1:1", AgentID: a.ID, PID: 1, StartedAt: t0}),
			tx.PutRun(store.Run{Key: "pid:2:2", AgentID: a.ID, PID: 2, StartedAt: t0}),
			tx.PutRun(store.Run{Key: "pid:3:3", AgentID: a.ID, PID: 3, StartedAt: t0}),
			tx.PutRunArgs("pid:1:1", []string{"--model", "opus"}),
			tx.PutRunArgs("pid:2:2", []string{"--model", "opus"}),
			tx.PutRunArgs("pid:3:3", []string{"--model", "opus"}),
			tx.EndRun("pid:1:1", now.Add(-31*24*time.Hour)),
			tx.EndRun("pid:2:2", now.Add(-29*24*time.Hour)))
	})
	if err != nil {
		t.Fatal(err)
	}
	// 60 writes of a card, the first nine 31 days old and the rest newer, and
	// a card of 3 writes, all 31 days old.
	b := agent("a-000000000002")
	err = db.Write(ctx, func(tx store.Tx) error {
		errs := []error{tx.PutAgent(b)}
		for v := int64(1); v <= 60; v++ {
			at := now.Add(-29 * 24 * time.Hour)
			if v < 10 {
				at = now.Add(-31 * 24 * time.Hour)
			}
			errs = append(errs, tx.PutCardVersion(store.CardVersion{AgentID: a.ID, Version: v, By: model.AuthorYou, At: at, Fields: []string{model.FieldGoal}}))
		}
		for v := int64(1); v <= 3; v++ {
			errs = append(errs, tx.PutCardVersion(store.CardVersion{AgentID: b.ID, Version: v, By: model.AuthorYou, At: now.Add(-31 * 24 * time.Hour), Fields: []string{model.FieldGoal}}))
		}
		return errors.Join(errs...)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Prune(ctx, now, chiefsHome); err != nil {
		t.Fatal(err)
	}
	if v, err := db.CardVersions(ctx, a.ID, 100); err != nil || len(v) != 51 || v[50].Version != 10 {
		t.Errorf("after pruning, %d versions, the oldest %+v, %v; want 51: the last 50, and every one of the last 30 days", len(v), v[len(v)-1], err)
	}
	if v, err := db.CardVersions(ctx, b.ID, 100); err != nil || len(v) != 3 {
		t.Errorf("after pruning, %d versions of a card written 3 times a month ago, %v; want all 3, its last 50", len(v), err)
	}
	if e := event(t, db, old); e.Seq != 0 {
		t.Errorf("an event 31 days old survived: %+v", e)
	}
	if e := event(t, db, recent); e.Seq != recent {
		t.Errorf("an event 29 days old was pruned")
	}
	if _, err := db.Request(ctx, "old"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a request 25 hours old survived: %v", err)
	}
	if _, err := db.Request(ctx, "recent"); err != nil {
		t.Errorf("a request 23 hours old was pruned: %v", err)
	}
	if _, err := db.Operation(ctx, "op-old"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("an operation ended 25 hours ago survived: %v", err)
	}
	for _, id := range []string{"op-recent", "op-open"} {
		if _, err := db.Operation(ctx, id); err != nil {
			t.Errorf("%s was pruned: %v", id, err)
		}
	}
	var runs []string
	rows, err := db.db.QueryContext(ctx, `SELECT run_id FROM hosted ORDER BY run_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		runs = append(runs, id)
	}
	if want := []string{"r-00000000000b", "r-00000000000c", "r-00000000000e", "r-00000000000f"}; !slices.Equal(runs, want) {
		t.Errorf("hosted runs %q, want %q: the one ended 31 days ago pruned, the others kept, and each agent's newest in the chief's home", runs, want)
	}
	if got, err := db.RunArgs(ctx, "pid:1:1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the arguments of a run ended 31 days ago survived: %+v, %v", got, err)
	}
	for _, key := range []string{"pid:2:2", "pid:3:3"} {
		if got, err := db.RunArgs(ctx, key); err != nil || !slices.Equal(got.Args, []string{"--model", "opus"}) {
			t.Errorf("the arguments of %s, ended 29 days ago or live, were pruned: %+v, %v", key, got, err)
		}
	}
}

// operation returns agent's reply operation under key, in state.
func operation(id, key, agent string, state model.OperationState) store.Operation {
	return store.Operation{
		ID: id, Key: key, Kind: model.OperationReply, AgentID: agent, RunKey: "pid:1:1", RunID: "r-0123456789ab",
		Hash: "request-hash", PromptHash: model.PromptHash("yes"), State: state, CreatedAt: t0,
	}
}

// hosted returns a live attn-hosted run of agent's, begun at created.
func hosted(run, agent string, created time.Time) store.Hosted {
	return store.Hosted{
		RunID: run, AgentID: agent, Harness: "claude", Dir: "/Users/test/p", Args: []string{"--model", "opus"},
		Server: "4242@1791858682", State: store.HostedLive, CreatedAt: created,
	}
}

// chiefsHome is the chief of staff's home in a test's attn home.
const chiefsHome = "/Users/test/.attn/chief"

// inChiefsHome returns h, started in the chief's home.
func inChiefsHome(h store.Hosted) store.Hosted {
	h.Dir = chiefsHome
	return h
}

// endedHosted returns a hosted run whose process exited at ended.
func endedHosted(run, agent string, ended time.Time) store.Hosted {
	h := hosted(run, agent, ended.Add(-time.Hour))
	h.State, h.EndedAt = store.HostedEnded, ended
	return h
}

// endedOperation returns a delivered reply operation that ended at ended.
func endedOperation(id, key, agent string, ended time.Time) store.Operation {
	o := operation(id, key, agent, model.OperationDelivered)
	o.CreatedAt, o.EndedAt = ended.Add(-time.Second), ended
	return o
}

// An operation reads back as stored, by id or key, and as it changes;
// unended ones are what a starting daemon finds, oldest first.
func TestOperations(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	a := agent("a-000000000001")
	typing := operation("op-1", "k-1", a.ID, model.OperationTyping)
	typing.Command = true
	sent := operation("op-2", "k-2", a.ID, model.OperationSent)
	sent.CreatedAt, sent.Deadline = t0.Add(time.Second), t0.Add(16*time.Second)
	failed := operation("op-3", "k-3", a.ID, model.OperationFailed)
	failed.Detail, failed.EndedAt = "a terminal shows it", t0
	fresh := operation("op-5", "k-5", a.ID, model.OperationStarted)
	fresh.Kind, fresh.RunKey, fresh.PromptHash, fresh.Fresh, fresh.EndedAt = model.OperationResume, "", "", true, t0
	err := db.Write(ctx, func(tx store.Tx) error {
		return errors.Join(tx.PutAgent(a), tx.PutOperation(sent), tx.PutOperation(typing), tx.PutOperation(failed), tx.PutOperation(fresh))
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := db.Operation(ctx, "op-2"); err != nil || got != sent {
		t.Errorf("Operation = %+v, %v; want %+v", got, err, sent)
	}
	if got, err := db.OperationByKey(ctx, "k-1"); err != nil || got != typing {
		t.Errorf("OperationByKey = %+v, %v; want %+v", got, err, typing)
	}
	if got, err := db.Operation(ctx, "op-5"); err != nil || got != fresh {
		t.Errorf("a resume that started its agent afresh = %+v, %v; want %+v", got, err, fresh)
	}
	if _, err := db.Operation(ctx, "op-9"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("no such operation: %v", err)
	}
	open, err := db.OpenOperations(ctx)
	if err != nil || len(open) != 2 || open[0] != typing || open[1] != sent {
		t.Errorf("OpenOperations = %+v, %v; want typing, then sent", open, err)
	}

	delivered := sent
	delivered.State, delivered.EndedAt = model.OperationDelivered, t0.Add(3*time.Second)
	if err := db.Write(ctx, func(tx store.Tx) error { return tx.PutOperation(delivered) }); err != nil {
		t.Fatal(err)
	}
	if got, err := db.Operation(ctx, "op-2"); err != nil || got != delivered {
		t.Errorf("after it changed: %+v, %v", got, err)
	}
	if open, err := db.OpenOperations(ctx); err != nil || len(open) != 1 || open[0].ID != "op-1" {
		t.Errorf("OpenOperations after: %+v, %v", open, err)
	}
	// A started restart keeps the Claude it got, replacing the one asked for,
	// and the process it ended.
	restart := operation("op-6", "k-6", a.ID, model.OperationStarting)
	restart.Kind, restart.PromptHash, restart.Version = model.OperationRestart, "", "2.1.301"
	started := restart
	started.State, started.Version, started.RunKey, started.EndedAt = model.OperationStarted, "2.1.302", "pid:2:2", t0.Add(4*time.Second)
	err = db.Write(ctx, func(tx store.Tx) error { return errors.Join(tx.PutOperation(restart), tx.PutOperation(started)) })
	if err != nil {
		t.Fatal(err)
	}
	if got, err := db.Operation(ctx, "op-6"); err != nil || got != started {
		t.Errorf("a restart started: %+v, %v; want %+v", got, err, started)
	}
	// A key belongs to one operation.
	again := operation("op-4", "k-1", a.ID, model.OperationTyping)
	if err := db.Write(ctx, func(tx store.Tx) error { return tx.PutOperation(again) }); err == nil {
		t.Error("a second operation under a key was kept")
	}
}

func TestDailyBackupAndRetention(t *testing.T) {
	d := openTest(t, migrations.FS)
	putAgent(t, d.DB, agent("a-000000000001"))
	ctx := context.Background()

	first, err := d.DailyBackup(ctx, t0)
	if err != nil || first == "" {
		t.Fatalf("first daily backup: %q, %v", first, err)
	}
	if again, err := d.DailyBackup(ctx, t0.Add(23*time.Hour)); err != nil || again != "" {
		t.Errorf("a backup under a day after the last: %q, %v", again, err)
	}
	for day := 1; day <= 9; day++ {
		if name, err := d.DailyBackup(ctx, t0.Add(time.Duration(day)*25*time.Hour)); err != nil || name == "" {
			t.Fatalf("day %d: %q, %v", day, name, err)
		}
	}
	names, err := d.backupsOf(KindDaily)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != keepDaily || slices.Contains(names, first) {
		t.Errorf("%d daily backups kept (want %d), the first among them: %v", len(names), keepDaily, slices.Contains(names, first))
	}
	leftovers, err := filepath.Glob(filepath.Join(d.dir, "backups", ".*.tmp"))
	if err != nil || len(leftovers) != 0 {
		t.Errorf("temporary files left behind: %v, %v", leftovers, err)
	}
}

// Copies taken before a merge are kept like those before a migration, the
// newest 3, separately from the daily ones.
func TestBackupBeforeMergeRetention(t *testing.T) {
	d := openTest(t, migrations.FS)
	putAgent(t, d.DB, agent("a-000000000001"))
	ctx := t.Context()
	daily, err := d.DailyBackup(ctx, t0)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, 5)
	for i := range cap(names) {
		name, err := d.Backup(ctx, store.BackupBeforeMerge, t0.Add(time.Duration(i+1)*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(name, "-before-merge.db") {
			t.Errorf("backup %s", filepath.Base(name))
		}
		names = append(names, name)
	}
	kept, err := d.backupsOf(store.BackupBeforeMerge)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(kept, names[2:]) {
		t.Errorf("kept %q, want the newest 3 of %q", kept, names)
	}
	if dailies, err := d.backupsOf(KindDaily); err != nil || !slices.Equal(dailies, []string{daily}) {
		t.Errorf("daily backups %q (%v), want the one taken", dailies, err)
	}
}

// A backup a daemon stopped midway leaves a temporary copy, which the next
// backup removes.
func TestBackupRemovesUnfinishedOnes(t *testing.T) {
	d := openTest(t, migrations.FS)
	dir := filepath.Join(d.dir, "backups")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	unfinished := filepath.Join(dir, ".attn-20261002T120000Z-daily.db.tmp")
	theirs := filepath.Join(dir, "notes.tmp")
	for _, path := range []string{unfinished, theirs} {
		if err := os.WriteFile(path, []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Backup(t.Context(), KindDaily, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(unfinished); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the unfinished backup is still there: %v", err)
	}
	if _, err := os.Stat(theirs); err != nil {
		t.Errorf("a file that isn't a backup was removed: %v", err)
	}
}

// Info reports attn.db's size, when the newest backup was taken, and why
// the last daily backup failed, until one works.
func TestInfo(t *testing.T) {
	d := openTest(t, migrations.FS)
	info, err := d.Info()
	if err != nil || info.SizeBytes == 0 || !info.LastBackup.IsZero() || info.BackupError != "" {
		t.Fatalf("fresh: %+v, %v", info, err)
	}
	// A file where the backup directory goes fails the backup.
	dir := filepath.Join(d.dir, "backups")
	if err := os.WriteFile(dir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DailyBackup(t.Context(), t0); err == nil {
		t.Fatal("a backup without its directory worked")
	}
	if info, err := d.Info(); err == nil || !strings.Contains(info.BackupError, "not a directory") {
		t.Errorf("after a failed backup: %+v, %v", info, err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DailyBackup(t.Context(), t0); err != nil {
		t.Fatal(err)
	}
	if info, err := d.Info(); err != nil || info.BackupError != "" || !info.LastBackup.Equal(t0) {
		t.Errorf("after a backup that worked: %+v, %v", info, err)
	}
}

func TestBackupTime(t *testing.T) {
	got, err := backupTime("/x/backups/attn-20261003T120000Z-before-v2.db")
	if err != nil || !got.Equal(time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)) {
		t.Errorf("backupTime = %s, %v", got, err)
	}
}

// Merging an agent into another moves its runs, conversations, events,
// requests and operations unchanged, and its card since the other's was
// never written, then drops it; the other agent's own records are
// untouched.
func TestMergeAgent(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	into, from := agent("a-000000000001"), agent("a-000000000002")
	var seqs []int64
	err := db.Write(ctx, func(tx store.Tx) error {
		for _, e := range []store.Event{
			{At: t0, Source: store.SourcePoll, Type: store.EventAdopted, AgentID: into.ID, SessionID: "s-1", Payload: []byte(`{"run":"pid:1:1"}`)},
			{At: t0.Add(time.Minute), Source: store.SourcePoll, Type: store.EventAdopted, AgentID: from.ID, SessionID: "s-2", Payload: []byte(`{"run":"bg:5f3e9a1c"}`)},
		} {
			seq, err := tx.Append(e)
			if err != nil {
				return err
			}
			seqs = append(seqs, seq)
		}
		return errors.Join(
			tx.PutAgent(into), tx.PutAgent(from), tx.PutCardField(from.ID, yours(model.FieldTitle, "the job", 1)),
			tx.PutCardVersion(store.CardVersion{AgentID: from.ID, Version: 1, By: model.AuthorYou, At: t0, Fields: []string{model.FieldTitle}}),
			tx.PutRun(store.Run{Key: "pid:1:1", AgentID: into.ID, PID: 1, StartedAt: t0}),
			tx.PutRun(store.Run{Key: "bg:5f3e9a1c", AgentID: from.ID, PID: 2, StartedAt: t0.Add(time.Minute)}),
			tx.PutConversation("s-1", into.ID, t0),
			tx.PutConversation("s-2", from.ID, t0.Add(time.Minute)),
			tx.PutRequest(store.Request{Key: "k-1", AgentID: from.ID, Action: "edit", Hash: "h", Response: []byte(`{}`), At: t0}),
			tx.PutOperation(operation("op-1", "k-2", from.ID, model.OperationDelivered)),
			tx.PutHosted(hosted("r-000000000001", from.ID, t0)),
			tx.PutKeptTranscript(keptOf("s-2", from.ID)),
		)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Write(ctx, func(tx store.Tx) error { return tx.MergeAgent(from.ID, into.ID) }); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Agent(ctx, from.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the merged agent: %v", err)
	}
	if a, err := db.Agent(ctx, into.ID); err != nil || a.Card != (store.Card{Title: "the job", Version: 1}) {
		t.Errorf("the card after the merge: %+v (%v); want the merged agent's", a.Card, err)
	}
	if v, err := db.CardVersions(ctx, into.ID, 10); err != nil || len(v) != 1 || v[0].AgentID != into.ID {
		t.Errorf("the card's versions after the merge: %+v (%v)", v, err)
	}
	for _, key := range []string{"pid:1:1", "bg:5f3e9a1c"} {
		if id, err := db.AgentForRun(ctx, key); err != nil || id != into.ID {
			t.Errorf("run %s is %q's (%v)", key, id, err)
		}
	}
	if got, err := db.Conversations(ctx, into.ID); err != nil || !slices.Equal(sessionIDs(got), []string{"s-1", "s-2"}) {
		t.Errorf("conversations %+v (%v)", got, err)
	}
	if e := event(t, db, seqs[1]); e.AgentID != into.ID || e.SessionID != "s-2" || !e.At.Equal(t0.Add(time.Minute)) || string(e.Payload) != `{"run":"bg:5f3e9a1c"}` {
		t.Errorf("the merged agent's event: %+v", e)
	}
	if r, err := db.Request(ctx, "k-1"); err != nil || r.AgentID != into.ID {
		t.Errorf("request %+v (%v)", r, err)
	}
	if o, err := db.Operation(ctx, "op-1"); err != nil || o.AgentID != into.ID {
		t.Errorf("operation %+v (%v)", o, err)
	}
	if h, err := db.LastHosted(ctx, into.ID); err != nil || h.RunID != "r-000000000001" {
		t.Errorf("hosted run %+v (%v)", h, err)
	}
	if k, err := db.KeptOf(ctx, "s-2"); err != nil || k.AgentID != into.ID {
		t.Errorf("kept transcript %+v (%v)", k, err)
	}
}

// A hosted run reads back as stored, its arguments whole, and as it
// changes: linked to its agent, its server noted, its turn, attn ending
// it, and ended or lost. The live ones are what a starting daemon judges,
// oldest first; an agent's latest is what a resume continues from.
func TestHosted(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	a := agent("a-000000000001")
	first := hosted("r-000000000001", "", t0)
	first.Server, first.Args = "", []string{"--append-system-prompt", "two words; and $HOME", "--add-dir", "/a", "/b"}
	second := hosted("r-000000000002", a.ID, t0.Add(time.Minute))
	second.Args = nil
	if err := db.Write(ctx, func(tx store.Tx) error {
		return errors.Join(tx.PutAgent(a), tx.PutHosted(second), tx.PutHosted(first))
	}); err != nil {
		t.Fatal(err)
	}
	live, err := db.LiveHosted(ctx)
	second.Args = []string{}
	if err != nil || len(live) != 2 || !sameHosted(live[0], first) || !sameHosted(live[1], second) {
		t.Errorf("LiveHosted = %+v, %v; want the first, then the second", live, err)
	}

	first.AgentID, first.Server, first.Turn, first.Ending = a.ID, "4242@1791858682", true, true
	second.State, second.EndedAt = store.HostedLost, t0.Add(2*time.Minute)
	if err := db.Write(ctx, func(tx store.Tx) error {
		return errors.Join(tx.PutHosted(first), tx.PutHosted(second))
	}); err != nil {
		t.Fatal(err)
	}
	if live, err := db.LiveHosted(ctx); err != nil || len(live) != 1 || !sameHosted(live[0], first) {
		t.Errorf("LiveHosted after = %+v, %v; want the first, linked, its server noted, attn ending it", live, err)
	}
	if last, err := db.LastHosted(ctx, a.ID); err != nil || !sameHosted(last, second) {
		t.Errorf("LastHosted = %+v, %v; want the second, lost", last, err)
	}
	if _, err := db.LastHosted(ctx, "a-ffffffffffff"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("an agent never hosted: %v", err)
	}
	desk := inChiefsHome(hosted("r-000000000003", a.ID, t0.Add(3*time.Minute)))
	if err := db.Write(ctx, func(tx store.Tx) error { return tx.PutHosted(desk) }); err != nil {
		t.Fatal(err)
	}
	if in, err := db.HostedIn(ctx, chiefsHome); err != nil || len(in) != 1 || !sameHosted(in[0], desk) {
		t.Errorf("HostedIn(the chief's home) = %+v, %v; want the desk's run alone", in, err)
	}
	if in, err := db.HostedIn(ctx, "/Users/test/p"); err != nil || len(in) != 2 || in[0].RunID != first.RunID || in[1].RunID != second.RunID {
		t.Errorf("HostedIn(a project) = %+v, %v; want the first, then the second, whatever their state", in, err)
	}
}

// The live runs of skipped resumes are for a starting daemon to stop: not
// a resume's run still starting, one that started, a skipped resume's run
// once ended, or a run a reply types into.
func TestSkippedHosted(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	a := agent("a-000000000001")
	resume := func(id string, state model.OperationState, run string) store.Operation {
		o := operation(id, "k-"+id, a.ID, state)
		o.Kind, o.RunKey, o.RunID, o.Hash, o.PromptHash = model.OperationResume, "", run, "", ""
		return o
	}
	reply := operation("op-5", "k-op-5", a.ID, model.OperationFailed)
	reply.RunID = "r-000000000005"
	reply.EndedAt = t0
	err := db.Write(ctx, func(tx store.Tx) error {
		return errors.Join(tx.PutAgent(a),
			tx.PutOperation(resume("op-1", model.OperationSkipped, "r-000000000001")),
			tx.PutOperation(resume("op-2", model.OperationStarting, "r-000000000002")),
			tx.PutOperation(resume("op-3", model.OperationStarted, "r-000000000003")),
			tx.PutOperation(resume("op-4", model.OperationSkipped, "r-000000000004")),
			tx.PutOperation(reply),
			tx.PutOperation(resume("op-6", model.OperationSkipped, "r-000000000006")),
			tx.PutHosted(hosted("r-000000000006", a.ID, t0)),
			tx.PutHosted(hosted("r-000000000001", a.ID, t0.Add(time.Second))),
			tx.PutHosted(hosted("r-000000000002", a.ID, t0)),
			tx.PutHosted(hosted("r-000000000003", a.ID, t0)),
			tx.PutHosted(endedHosted("r-000000000004", a.ID, t0)),
			tx.PutHosted(hosted("r-000000000005", a.ID, t0)))
	})
	if err != nil {
		t.Fatal(err)
	}
	if runs, err := db.SkippedHosted(ctx); err != nil || !slices.Equal(runs, []string{"r-000000000006", "r-000000000001"}) {
		t.Errorf("SkippedHosted = %q, %v; want r-…06, then r-…01", runs, err)
	}
}

func sameHosted(a, b store.Hosted) bool {
	return a.RunID == b.RunID && a.AgentID == b.AgentID && a.Harness == b.Harness && a.Dir == b.Dir && slices.Equal(a.Args, b.Args) &&
		a.Server == b.Server && a.State == b.State && a.Turn == b.Turn && a.Ending == b.Ending &&
		a.CreatedAt.Equal(b.CreatedAt) && a.EndedAt.Equal(b.EndedAt)
}

// Schema 9 keeps every operation, now of two kinds including a resume's
// states; agents have no failed resume, and no run is hosted yet.
func TestMigrateToHosted(t *testing.T) {
	d := openTest(t, upTo(t, 8))
	if _, err := d.db.ExecContext(t.Context(), `INSERT INTO agents VALUES
		('a-000000000001', 'local', 0, 'interactive', '/p', 't', 'ai_title', 's-1', 'active', '', '', NULL, 0, 3, 5, 0, '', '');
		INSERT INTO operations VALUES ('o-1', 'k-1', 'reply', 'a-000000000001', 'pid:1:1', 'r-0123456789ab', 'h', 'p', 0, 'sent', '', 1, 2, NULL)`); err != nil {
		t.Fatal(err)
	}
	db, err := d.reopen(t, migrations.FS, t0)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if a, err := db.Agent(ctx, "a-000000000001"); err != nil || a.ResumeFailed != "" {
		t.Errorf("the agent: %+v, %v", a, err)
	}
	if open, err := db.OpenOperations(ctx); err != nil || len(open) != 1 || open[0].ID != "o-1" || open[0].State != model.OperationSent {
		t.Errorf("the operations: %+v, %v", open, err)
	}
	if live, err := db.LiveHosted(ctx); err != nil || len(live) != 0 {
		t.Errorf("hosted runs: %+v, %v", live, err)
	}
	resume := operation("o-2", "k-2", "a-000000000001", model.OperationStarting)
	resume.Kind, resume.RunKey, resume.PromptHash = model.OperationResume, "", ""
	if err := db.Write(ctx, func(tx store.Tx) error { return tx.PutOperation(resume) }); err != nil {
		t.Errorf("a resume: %v", err)
	}
	if open, err := db.OpenOperations(ctx); err != nil || len(open) != 2 || open[1] != resume {
		t.Errorf("the open operations, a resume starting among them: %+v, %v", open, err)
	}
	for _, st := range []model.OperationState{model.OperationStarted, model.OperationSkipped, model.OperationFailed} {
		resume.State, resume.EndedAt = st, t0
		if err := db.Write(ctx, func(tx store.Tx) error { return tx.PutOperation(resume) }); err != nil {
			t.Errorf("a resume %s: %v", st, err)
		}
	}
	if backups, err := filepath.Glob(filepath.Join(d.dir, "backups", fmt.Sprintf("attn-*-before-v%d.db", latest(t)))); err != nil || len(backups) != 1 {
		t.Errorf("backups %v, %v; want one copy before the migration", backups, err)
	}
}

// The card of the agent merged into stands; the merged agent's card goes
// with it.
func TestMergeAgentKeepsTheOthersCard(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	into, from := agent("a-000000000001"), agent("a-000000000002")
	putAgent(t, db, into)
	putAgent(t, db, from)
	putFields(t, db, into.ID, yours(model.FieldGoal, "the session's goal", 1))
	putFields(t, db, from.ID, yours(model.FieldGoal, "the job's goal", 1), yours(model.FieldStands, "half done", 2))
	if err := db.Write(ctx, func(tx store.Tx) error { return tx.MergeAgent(from.ID, into.ID) }); err != nil {
		t.Fatal(err)
	}
	if f, err := db.CardFields(ctx, into.ID); err != nil || len(f) != 1 || f[0].Value != "the session's goal" {
		t.Errorf("the card after the merge: %+v (%v); want its own alone", f, err)
	}
	if f, err := db.CardFields(ctx, from.ID); err != nil || len(f) != 0 {
		t.Errorf("the merged agent's card: %+v (%v); want it gone", f, err)
	}
}

// A card's fields read back as written, a list's as its JSON, and its
// writes newest first, as many as asked for.
func TestCardFieldsAndVersions(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	a := agent("a-000000000001")
	putAgent(t, db, a)
	if f, err := db.CardFields(ctx, a.ID); err != nil || len(f) != 0 {
		t.Errorf("a card nothing was written on: %+v, %v", f, err)
	}
	chief := store.CardField{Name: model.FieldDecisions, Value: `["a mutex, not a queue"]`, By: model.AuthorChief, At: t0.Add(time.Minute), Version: 2}
	putFields(t, db, a.ID, yours(model.FieldGoal, "ship it", 1), chief)
	err := db.Write(ctx, func(tx store.Tx) error {
		return errors.Join(
			tx.PutCardVersion(store.CardVersion{AgentID: a.ID, Version: 1, By: model.AuthorYou, At: t0, Fields: []string{model.FieldGoal}}),
			tx.PutCardVersion(store.CardVersion{AgentID: a.ID, Version: 2, By: model.AuthorChief, At: t0.Add(time.Minute), Fields: []string{model.FieldDecisions}}),
		)
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.CardFields(ctx, a.ID)
	slices.SortFunc(got, func(x, y store.CardField) int { return int(x.Version - y.Version) })
	if want := []store.CardField{yours(model.FieldGoal, "ship it", 1), chief}; err != nil || !slices.Equal(got, want) {
		t.Errorf("CardFields = %+v, %v; want %+v", got, err, want)
	}
	v, err := db.CardVersions(ctx, a.ID, 1)
	if err != nil || len(v) != 1 || v[0].Version != 2 || v[0].By != model.AuthorChief || !v[0].At.Equal(t0.Add(time.Minute)) ||
		!slices.Equal(v[0].Fields, []string{model.FieldDecisions}) || v[0].AgentID != a.ID {
		t.Errorf("CardVersions = %+v, %v", v, err)
	}
	if err := db.Write(ctx, func(tx store.Tx) error {
		return tx.PutCardVersion(store.CardVersion{AgentID: a.ID, Version: 2, By: model.AuthorYou, At: t0, Fields: []string{model.FieldGoal}})
	}); err == nil {
		t.Error("a version written twice")
	}
	if err := db.Write(ctx, func(tx store.Tx) error {
		return tx.PutCardField(a.ID, store.CardField{Name: "progress", Value: "x", By: model.AuthorYou, At: t0, Version: 3})
	}); err == nil {
		t.Error("a field cards don't have was written")
	}
}

// Every agent's events after a seq, or from a time, come oldest first, as
// many as asked for.
func TestEventsAfter(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	a, b := agent("a-000000000001"), agent("a-000000000002")
	var seqs []int64
	err := db.Write(ctx, func(tx store.Tx) error {
		for i, id := range []string{a.ID, b.ID, a.ID, b.ID} {
			seq, err := tx.Append(store.Event{At: t0.Add(time.Duration(i) * time.Minute), Source: store.SourcePoll, Type: store.EventActivity, AgentID: id, Payload: []byte(`{}`)})
			if err != nil {
				return err
			}
			seqs = append(seqs, seq)
		}
		return errors.Join(tx.PutAgent(a), tx.PutAgent(b))
	})
	if err != nil {
		t.Fatal(err)
	}
	seqsOf := func(events []store.Event) []int64 {
		out := make([]int64, len(events))
		for i, e := range events {
			out[i] = e.Seq
		}
		return out
	}
	for _, tt := range []struct {
		name  string
		after int64
		since time.Time
		limit int
		want  []int64
	}{
		{"after a seq", seqs[0], time.Time{}, 10, seqs[1:]},
		{"from a time", 0, t0.Add(2 * time.Minute), 10, seqs[2:]},
		{"both", seqs[2], t0, 10, seqs[3:]},
		{"as many as asked for", 0, time.Time{}, 2, seqs[:2]},
		{"none after the last", seqs[3], time.Time{}, 10, []int64{}},
	} {
		got, err := db.EventsAfter(ctx, tt.after, tt.since, tt.limit)
		if err != nil || !slices.Equal(seqsOf(got), tt.want) {
			t.Errorf("%s: %v, %v; want %v", tt.name, seqsOf(got), err, tt.want)
		}
	}
	if got, err := db.EventsAfter(ctx, 0, time.Time{}, 1); err != nil || len(got) != 1 || got[0].AgentID != a.ID || got[0].Type != store.EventActivity {
		t.Errorf("the first event: %+v, %v", got, err)
	}
	if seq, err := db.LastSeq(ctx); err != nil || seq != seqs[3] {
		t.Errorf("LastSeq = %d, %v; want %d", seq, err, seqs[3])
	}
	if seq, err := openTest(t, migrations.FS).LastSeq(ctx); err != nil || seq != 0 {
		t.Errorf("LastSeq of an empty log = %d, %v", seq, err)
	}
}

// Merging an agent into itself would drop it, so it is refused, even for
// one nothing else references, whose drop no foreign key would stop.
func TestMergeAgentRefusesItself(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	lone := agent("a-000000000001")
	putAgent(t, db, lone)
	if err := db.Write(t.Context(), func(tx store.Tx) error { return tx.MergeAgent(lone.ID, lone.ID) }); err == nil {
		t.Error("an agent merged into itself")
	}
	if _, err := db.Agent(t.Context(), lone.ID); err != nil {
		t.Errorf("the agent asked to merge into itself: %v", err)
	}
}

// A run put again for another agent becomes that agent's: a job forked
// off when its session is unparked.
func TestPutRunMovesARun(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	a, b := agent("a-000000000001"), agent("a-000000000002")
	err := db.Write(ctx, func(tx store.Tx) error {
		return errors.Join(tx.PutAgent(a), tx.PutAgent(b),
			tx.PutRun(store.Run{Key: "bg:5f3e9a1c", AgentID: a.ID, PID: 2, StartedAt: t0}))
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Write(ctx, func(tx store.Tx) error {
		return tx.PutRun(store.Run{Key: "bg:5f3e9a1c", AgentID: b.ID, PID: 3, StartedAt: t0.Add(time.Hour)})
	}); err != nil {
		t.Fatal(err)
	}
	if id, err := db.AgentForRun(ctx, "bg:5f3e9a1c"); err != nil || id != b.ID {
		t.Errorf("the run is %q's (%v)", id, err)
	}
	var started int64
	if err := db.db.QueryRowContext(ctx, `SELECT started_at FROM runs WHERE key = 'bg:5f3e9a1c'`).Scan(&started); err != nil || !fromMS(started).Equal(t0) {
		t.Errorf("started %v (%v); want when it first began", fromMS(started), err)
	}
}

// sessionIDs returns the session ids of cs, in order.
func sessionIDs(cs []store.Conversation) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.SessionID
	}
	return out
}

// Schema 10 keeps every hosted run as it was, none of them being ended by
// attn, and accepts one that is.
func TestMigrateToEnding(t *testing.T) {
	d := openTest(t, upTo(t, 9))
	if _, err := d.db.ExecContext(t.Context(), `INSERT INTO agents VALUES
		('a-000000000001', 'local', 0, 'interactive', '/p', 't', 'ai_title', 's-1', 'done', '', '', NULL, 0, 3, 5, 0, '', '', '');
		INSERT INTO hosted VALUES ('r-000000000001', 'a-000000000001', '/p', '["--model","opus"]', '4242@1791858682', 'live', 1, 1, NULL)`); err != nil {
		t.Fatal(err)
	}
	db, err := d.reopen(t, migrations.FS, t0)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	live, err := db.LiveHosted(ctx)
	if err != nil || len(live) != 1 || live[0].Ending || !slices.Equal(live[0].Args, []string{"--model", "opus"}) || live[0].Server != "4242@1791858682" {
		t.Fatalf("the hosted run after the migration: %+v, %v; want it kept, attn not ending it", live, err)
	}
	ending := live[0]
	ending.Ending = true
	if err := db.Write(ctx, func(tx store.Tx) error { return tx.PutHosted(ending) }); err != nil {
		t.Fatal(err)
	}
	if live, err := db.LiveHosted(ctx); err != nil || len(live) != 1 || !live[0].Ending {
		t.Errorf("a run attn ends: %+v, %v", live, err)
	}
}

// Version 10's agents learn from the event log whether their conversation
// has begun (a never-begun one resumes fresh): begun with Claude's AI title
// or any turn event, or when first seen before the events' 30 days; not
// begun for no turn events (a prompt, or an approval or dialog Claude can
// show first), no conversation, or a turn before a /clear.
func TestMigrateToBegun(t *testing.T) {
	d := openTest(t, upTo(t, 10))
	recent, old := time.Now().Add(-24*time.Hour).UnixMilli(), time.Now().Add(-40*24*time.Hour).UnixMilli()
	type conv struct {
		session string
		at      int64
	}
	for _, a := range []struct {
		id, titleSource, session string
		conv                     *conv
		events                   [][3]string // type, session, payload
	}{
		{"a-000000000001", "ai_title", "s-1", &conv{"s-1", recent}, nil},
		{"a-000000000002", "you", "s-2", &conv{"s-2", recent}, [][3]string{
			{"agent.adopted", "s-2", `{"run":"pid:2:2","activity":"needs_you","because":"turn_done"}`},
			{"intent", "s-2", `{"from":{"intent":"active"},"to":{"intent":"done"}}`},
			{"run.ended", "s-2", `{"run":"pid:2:2","exit":"on_purpose"}`},
		}},
		{"a-000000000003", "name", "s-3", &conv{"s-3", recent}, [][3]string{{"activity", "s-3", `{"activity":"running"}`}}},
		{"a-000000000004", "name", "s-4", &conv{"s-4", recent}, [][3]string{{"reply.delivered", "s-4", `{"operation":"o-1"}`}}},
		{"a-000000000005", "name", "s-5", &conv{"s-5", recent}, [][3]string{{"run.started", "s-5", `{"run":"pid:5:5"}`}}},
		{"a-000000000006", "name", "s-6", &conv{"s-6", recent}, [][3]string{{"resume.started", "s-6", `{"run":"r-6"}`}}},
		{"a-000000000007", "name", "s-7", &conv{"s-7", recent}, [][3]string{{"agent.adopted", "s-7", `{"run":"pid:7:7","activity":"running"}`}}},
		{"a-000000000008", "name", "s-8", &conv{"s-8", old}, nil},
		{"a-000000000009", "name", "s-9", nil, nil},
		{"a-000000000010", "folder", "", nil, nil},
		{"a-000000000011", "name", "s-11b", &conv{"s-11b", recent}, [][3]string{
			{"activity", "s-11a", `{"activity":"running"}`},
			{"conversation.started", "s-11b", `{"session_id":"s-11b"}`},
		}},
		{"a-000000000012", "name", "s-12", &conv{"s-12", recent}, [][3]string{{"activity", "s-12", `{"activity":"needs_you","because":"approval"}`}}},
		{"a-000000000013", "name", "s-13", &conv{"s-13", recent}, [][3]string{{"activity", "s-13", `{"activity":"needs_you","because":"dialog"}`}}},
		{"a-000000000014", "name", "s-14", &conv{"s-14", recent}, [][3]string{{"agent.adopted", "s-14", `{"run":"pid:14:14","activity":"needs_you","because":"question"}`}}},
	} {
		if _, err := d.db.ExecContext(t.Context(), `INSERT INTO agents VALUES (?, 'local', 0, 'interactive', '/p', 't', ?, ?, 'active', '', '', NULL, 0, 0, 0, 0, '', '', '')`,
			a.id, a.titleSource, a.session); err != nil {
			t.Fatal(err)
		}
		if a.conv != nil {
			if _, err := d.db.ExecContext(t.Context(), `INSERT INTO conversations VALUES (?, ?, ?)`, a.conv.session, a.id, a.conv.at); err != nil {
				t.Fatal(err)
			}
		}
		for _, e := range a.events {
			if _, err := d.db.ExecContext(t.Context(), `INSERT INTO events (at, source, type, v, agent_id, session_id, payload) VALUES (?, 'poll', ?, 1, ?, ?, ?)`,
				recent, e[0], a.id, e[1], e[2]); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := d.db.ExecContext(t.Context(), `INSERT INTO operations VALUES
		('o-1', 'k-1', 'resume', 'a-000000000002', '', 'r-0123456789ab', '', '', 0, 'started', '', 1, NULL, 2)`); err != nil {
		t.Fatal(err)
	}
	db, err := d.reopen(t, migrations.FS, t0)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"a-000000000001": true, "a-000000000002": false, "a-000000000003": true, "a-000000000004": true,
		"a-000000000005": true, "a-000000000006": true, "a-000000000007": true, "a-000000000008": true,
		"a-000000000009": true, "a-000000000010": false, "a-000000000011": false, "a-000000000012": false,
		"a-000000000013": false, "a-000000000014": false,
	}
	for id, begun := range want {
		if a, err := db.Agent(t.Context(), id); err != nil || a.Begun != begun {
			t.Errorf("%s after the migration: begun %v, %v; want %v", id, a.Begun, err, begun)
		}
	}
	if op, err := db.Operation(t.Context(), "o-1"); err != nil || op.Fresh || op.State != model.OperationStarted {
		t.Errorf("a resume after the migration: %+v, %v; want it kept, not fresh", op, err)
	}
}

// Schema 12 keeps every operation as it was, none a restart, and accepts
// restarts: waiting, saving and starting open, whether each saves first
// and the Claude it restarts onto kept, and their ends.
func TestMigrateToRestart(t *testing.T) {
	d := openTest(t, upTo(t, 11))
	if _, err := d.db.ExecContext(t.Context(), `INSERT INTO agents VALUES
		('a-000000000001', 'local', 0, 'interactive', '/p', 't', 'ai_title', 's-1', 'active', '', '', NULL, 0, 3, 5, 0, '', '', '', 1);
		INSERT INTO operations VALUES ('o-1', 'k-1', 'reply', 'a-000000000001', 'pid:1:1', 'r-0123456789ab', 'h', 'p', 0, 'sent', '', 1, 2, NULL, 0)`); err != nil {
		t.Fatal(err)
	}
	db, err := d.reopen(t, migrations.FS, t0)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	open, err := db.OpenOperations(ctx)
	if err != nil || len(open) != 1 || open[0].ID != "o-1" || open[0].State != model.OperationSent || open[0].Save || open[0].Version != "" {
		t.Fatalf("the operations after the migration: %+v, %v; want the reply kept", open, err)
	}
	restart := operation("o-2", "k-2", "a-000000000001", model.OperationWaiting)
	restart.Kind, restart.PromptHash, restart.Save, restart.Version = model.OperationRestart, "", true, "2.1.301"
	for _, st := range []model.OperationState{model.OperationWaiting, model.OperationSaving, model.OperationStarting} {
		restart.State, restart.RunKey = st, "pid:2:"+string(st)
		if err := db.Write(ctx, func(tx store.Tx) error { return tx.PutOperation(restart) }); err != nil {
			t.Fatalf("a restart %s: %v", st, err)
		}
		if open, err := db.OpenOperations(ctx); err != nil || len(open) != 2 || open[1] != restart {
			t.Errorf("open, a restart %s among them: %+v, %v; want %+v", st, open, err, restart)
		}
	}
	for _, st := range []model.OperationState{model.OperationStarted, model.OperationFailed, model.OperationSkipped} {
		restart.State, restart.EndedAt = st, t0
		if err := db.Write(ctx, func(tx store.Tx) error { return tx.PutOperation(restart) }); err != nil {
			t.Errorf("a restart %s: %v", st, err)
		}
	}
	if got, err := db.Operation(ctx, "o-2"); err != nil || got != restart {
		t.Errorf("the restart, ended: %+v, %v", got, err)
	}
}

// Migration 13 accepts a fourth operation kind, move, with its ending
// state, where it runs and where it goes; keeps every operation as it
// was; and gives runs arguments, none for those before it.
func TestMigrateToMove(t *testing.T) {
	d := openTest(t, upTo(t, 12))
	if _, err := d.db.ExecContext(t.Context(), `INSERT INTO agents VALUES
		('a-000000000001', 'local', 0, 'interactive', '/p', 't', 'ai_title', 's-1', 'active', '', '', NULL, 0, 3, 5, 0, '', '', '', 1);
		INSERT INTO runs VALUES ('pid:1:1', 'a-000000000001', 1, 1, NULL);
		INSERT INTO operations VALUES ('o-1', 'k-1', 'restart', 'a-000000000001', 'pid:1:1', 'r-0123456789ab', 'h', '', 0, 0, 1,
			'2.1.301', 'waiting', '', 1, NULL, NULL)`); err != nil {
		t.Fatal(err)
	}
	db, err := d.reopen(t, migrations.FS, t0)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	open, err := db.OpenOperations(ctx)
	if err != nil || len(open) != 1 || open[0].Kind != model.OperationRestart || !open[0].Save || open[0].Version != "2.1.301" || open[0].FromHost != "" {
		t.Fatalf("the operations after the migration: %+v, %v; want the restart kept", open, err)
	}
	if _, err := db.RunArgs(ctx, "pid:1:1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a run from before: %v, want no arguments kept", err)
	}
	move := operation("o-2", "k-2", "a-000000000001", model.OperationWaiting)
	move.Kind, move.PromptHash = model.OperationMove, ""
	move.FromHost, move.FromRuntime, move.ToHost, move.ToRuntime = "local", model.RuntimeAdopted, "local", model.RuntimeTmux
	for _, st := range []model.OperationState{model.OperationWaiting, model.OperationEnding, model.OperationStarting} {
		move.State = st
		if err := db.Write(ctx, func(tx store.Tx) error { return tx.PutOperation(move) }); err != nil {
			t.Fatalf("a move %s: %v", st, err)
		}
		if open, err := db.OpenOperations(ctx); err != nil || len(open) != 2 || open[1] != move {
			t.Errorf("open, a move %s among them: %+v, %v; want %+v", st, open, err, move)
		}
	}
	for _, st := range []model.OperationState{model.OperationStarted, model.OperationFailed, model.OperationSkipped} {
		move.State, move.EndedAt = st, t0
		if err := db.Write(ctx, func(tx store.Tx) error { return tx.PutOperation(move) }); err != nil {
			t.Errorf("a move %s: %v", st, err)
		}
	}
	if got, err := db.Operation(ctx, "o-2"); err != nil || got != move {
		t.Errorf("the move, ended: %+v, %v; want %+v", got, err, move)
	}
}

// Migration 15 names every agent's and hosted run's harness, Claude's for
// existing rows, and refuses an empty harness; migrating down drops the
// columns and keeps the rows.
func TestMigrateToHarnesses(t *testing.T) {
	d := openTest(t, upTo(t, 14))
	ctx := t.Context()
	if _, err := d.db.ExecContext(ctx, `INSERT INTO agents VALUES
		('a-000000000001', 'local', 0, 'interactive', '/p', 't', 'ai_title', 's-1', 'active', '', '', NULL, 0, 3, 5, 0, '', '', '', 1, 0, NULL),
		('a-000000000002', 'local', 0, 'interactive', '/q', 't', 'ai_title', 's-2', 'done', '', '', NULL, 0, 3, 5, 0, '', 'you', '', 1, 0, NULL);
		INSERT INTO hosted VALUES ('r-000000000001', 'a-000000000001', '/p', '["--model","opus"]', '4242@1791858682', 'live', 1, 1, NULL, 0)`); err != nil {
		t.Fatal(err)
	}
	db, err := d.reopen(t, upTo(t, 15), t0)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a-000000000001", "a-000000000002"} {
		if a, err := db.Agent(ctx, id); err != nil || a.Harness != "claude" {
			t.Errorf("%s after the migration: harness %q, %v; want claude", id, a.Harness, err)
		}
	}
	if live, err := db.LiveHosted(ctx); err != nil || len(live) != 1 || live[0].Harness != "claude" {
		t.Errorf("the hosted run after the migration: %+v, %v; want claude's", live, err)
	}
	if backups, err := filepath.Glob(filepath.Join(d.dir, "backups", "attn-*-before-v15.db")); err != nil || len(backups) != 1 {
		t.Errorf("backups %v, %v; want one copy before v15", backups, err)
	}
	nameless := agent("a-000000000003")
	nameless.Harness = ""
	if err := db.Write(ctx, func(tx store.Tx) error { return tx.PutAgent(nameless) }); err == nil {
		t.Error("an agent of no harness was kept")
	}

	p, err := goose.NewProvider(goose.DialectSQLite3, db.db, upTo(t, 15))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 14); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"agents", "hosted"} {
		var n int
		if err := db.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = 'harness'`, table).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s down again: %d harness columns, %v; want none", table, n, err)
		}
	}
	var agents, runs int
	if err := db.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM agents), (SELECT COUNT(*) FROM hosted)`).Scan(&agents, &runs); err != nil || agents != 2 || runs != 1 {
		t.Errorf("down again: %d agents and %d hosted runs, %v; want both kept", agents, runs, err)
	}
}

// An agent and a hosted run keep the harness their first write named,
// since a conversation never moves between harnesses.
func TestHarnessIsKept(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	a := agent("a-000000000001")
	a.Harness = "opencode"
	h := hosted("r-000000000001", a.ID, t0)
	h.Harness = "opencode"
	if err := db.Write(ctx, func(tx store.Tx) error { return errors.Join(tx.PutAgent(a), tx.PutHosted(h)) }); err != nil {
		t.Fatal(err)
	}
	a.Harness, a.Title = "claude", "a later title"
	h.Harness, h.Turn = "claude", true
	if err := db.Write(ctx, func(tx store.Tx) error { return errors.Join(tx.PutAgent(a), tx.PutHosted(h)) }); err != nil {
		t.Fatal(err)
	}
	if got, err := db.Agent(ctx, a.ID); err != nil || got.Harness != "opencode" || got.Title != "a later title" {
		t.Errorf("the agent after a later put: harness %q, title %q, %v; want opencode, the later title", got.Harness, got.Title, err)
	}
	if live, err := db.LiveHosted(ctx); err != nil || len(live) != 1 || live[0].Harness != "opencode" || !live[0].Turn {
		t.Errorf("the hosted run after a later put: %+v, %v; want opencode's, its turn taken", live, err)
	}
}

// A run's arguments are kept as given, none as an empty list; a resume
// takes them from the agent's latest run with kept arguments, whatever
// later runs lack them.
func TestRunArgs(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	rec := agent("a-000000000001")
	err := db.Write(ctx, func(tx store.Tx) error {
		return errors.Join(tx.PutAgent(rec),
			tx.PutRun(store.Run{Key: "pid:1:1", AgentID: rec.ID, PID: 1, StartedAt: t0}),
			tx.PutRun(store.Run{Key: "pid:2:2", AgentID: rec.ID, PID: 2, StartedAt: t0.Add(time.Hour)}),
			tx.PutRun(store.Run{Key: "pid:3:3", AgentID: rec.ID, PID: 3, StartedAt: t0.Add(2 * time.Hour)}),
			tx.PutRunArgs("pid:1:1", []string{"--model", "opus"}),
			tx.PutRunArgs("pid:2:2", nil))
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := db.RunArgs(ctx, "pid:1:1"); err != nil || !slices.Equal(got.Args, []string{"--model", "opus"}) || !got.StartedAt.Equal(t0) {
		t.Errorf("RunArgs(pid:1:1) = %+v, %v", got, err)
	}
	if got, err := db.RunArgs(ctx, "pid:2:2"); err != nil || got.Args == nil || len(got.Args) != 0 {
		t.Errorf("RunArgs(pid:2:2) = %+v, %v; want none, kept", got, err)
	}
	if _, err := db.RunArgs(ctx, "pid:3:3"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("RunArgs(pid:3:3) = %v, want ErrNotFound", err)
	}
	if got, err := db.LastRunArgs(ctx, rec.ID); err != nil || got.Key != "pid:2:2" {
		t.Errorf("LastRunArgs = %+v, %v; want pid:2:2's", got, err)
	}
	if _, err := db.LastRunArgs(ctx, "a-000000000002"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("LastRunArgs of an agent without = %v, want ErrNotFound", err)
	}
}

// LastRun is an agent's latest run, live or ended.
func TestLastRun(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	rec, other := agent("a-000000000001"), agent("a-000000000002")
	if err := db.Write(ctx, func(tx store.Tx) error {
		return errors.Join(tx.PutAgent(rec), tx.PutAgent(other),
			tx.PutRun(store.Run{Key: "pid:2:2", AgentID: rec.ID, PID: 2, StartedAt: t0.Add(time.Hour)}),
			tx.PutRun(store.Run{Key: "pid:1:1", AgentID: rec.ID, PID: 1, StartedAt: t0}),
			tx.PutRun(store.Run{Key: "pid:3:3", AgentID: other.ID, PID: 3, StartedAt: t0.Add(2 * time.Hour)}))
	}); err != nil {
		t.Fatal(err)
	}
	want := store.Run{Key: "pid:2:2", AgentID: rec.ID, PID: 2, StartedAt: t0.Add(time.Hour)}
	if got, err := db.LastRun(ctx, rec.ID); err != nil || got.Key != want.Key || got.AgentID != rec.ID || got.PID != 2 || !got.StartedAt.Equal(want.StartedAt) || !got.EndedAt.IsZero() {
		t.Errorf("LastRun = %+v, %v; want %+v", got, err, want)
	}
	if err := db.Write(ctx, func(tx store.Tx) error { return tx.EndRun("pid:2:2", t0.Add(3*time.Hour)) }); err != nil {
		t.Fatal(err)
	}
	if got, err := db.LastRun(ctx, rec.ID); err != nil || got.Key != want.Key || !got.EndedAt.Equal(t0.Add(3*time.Hour)) {
		t.Errorf("LastRun, ended = %+v, %v", got, err)
	}
	if _, err := db.LastRun(ctx, "a-000000000009"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("LastRun of an agent without = %v, want ErrNotFound", err)
	}
}

// Migration 18 stores the control plane's position in each host's log,
// one row per host, never this Mac's, refusing rows without node or epoch,
// coming up from 17 with 016's errands and 017's stats kept; down to 17
// only its table goes; down to 15 the agents stay.
func TestMigrateToHostLogs(t *testing.T) {
	d := openTest(t, upTo(t, 17))
	ctx := t.Context()
	putAgent(t, d.DB, agent("a-000000000001"))
	db, err := d.reopen(t, upTo(t, 18), t0)
	if err != nil {
		t.Fatal(err)
	}
	if logs, err := db.HostLogs(ctx); err != nil || len(logs) != 0 {
		t.Errorf("after the migration: %+v, %v; want none", logs, err)
	}
	for _, bad := range []store.HostLog{
		{Host: model.HostLocal, Node: "n-0123456789ab", Epoch: "0a1b2c3d", Seq: 1, At: t0},
		{Host: "box", Epoch: "0a1b2c3d", Seq: 1, At: t0},
		{Host: "box", Node: "n-0123456789ab", Seq: 1, At: t0},
	} {
		if err := db.Write(ctx, func(tx store.Tx) error { return tx.PutHostLog(bad) }); err == nil {
			t.Errorf("%+v was kept", bad)
		}
	}
	p, err := goose.NewProvider(goose.DialectSQLite3, db.db, upTo(t, 18))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 17); err != nil {
		t.Fatal(err)
	}
	if tables := tableNames(t, db); slices.Contains(tables, "host_logs") || !slices.Contains(tables, "errands") || !slices.Contains(tables, "agent_days") {
		t.Errorf("down to 17: tables %v; want 016's and 017's without host_logs", tables)
	}
	if _, err := p.DownTo(ctx, 15); err != nil {
		t.Fatal(err)
	}
	var tables, agents int
	if err := db.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM sqlite_master WHERE name = 'host_logs'), (SELECT COUNT(*) FROM agents)`).
		Scan(&tables, &agents); err != nil || tables != 0 || agents != 1 {
		t.Errorf("down again: %d host_logs tables and %d agents, %v; want none and the one", tables, agents, err)
	}
}

// Each host's log position round-trips, a later put replacing an earlier
// one, and a dropped host is forgotten.
func TestHostLogs(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	box := store.HostLog{Host: "box", Node: "n-0123456789ab", Epoch: "0a1b2c3d", Seq: 41, At: t0}
	other := store.HostLog{Host: "another", Node: "n-ba9876543210", Epoch: "ffffffff", Seq: 0, At: t0.Add(time.Minute)}
	if err := db.Write(ctx, func(tx store.Tx) error { return errors.Join(tx.PutHostLog(box), tx.PutHostLog(other)) }); err != nil {
		t.Fatal(err)
	}
	box.Seq, box.At = 42, t0.Add(time.Second)
	if err := db.Write(ctx, func(tx store.Tx) error { return tx.PutHostLog(box) }); err != nil {
		t.Fatal(err)
	}
	if logs, err := db.HostLogs(ctx); err != nil || !slices.Equal(logs, []store.HostLog{other, box}) {
		t.Errorf("HostLogs = %+v, %v", logs, err)
	}
	if err := db.Write(ctx, func(tx store.Tx) error { return tx.DropHostLog("another") }); err != nil {
		t.Fatal(err)
	}
	if logs, err := db.HostLogs(ctx); err != nil || !slices.Equal(logs, []store.HostLog{box}) {
		t.Errorf("after dropping another: %+v, %v", logs, err)
	}
}
