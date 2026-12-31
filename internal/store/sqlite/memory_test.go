package sqlite

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/migrations"
)

// addNotes appends texts to scope's log as yours, failing the test on an
// error.
func addNotes(t *testing.T, db *DB, scope memory.Scope, texts ...string) []store.MemoryNote {
	t.Helper()
	kept := make([]store.MemoryNote, 0, len(texts))
	for _, text := range texts {
		n, _, err := db.AddNote(t.Context(), store.NewNote{Scope: scope, At: t0, Text: text, Source: memory.SourceYou})
		if err != nil {
			t.Fatal(err)
		}
		kept = append(kept, n)
	}
	return kept
}

// Migrations 19 and 20 apply to a version 18 database, and migrating down
// removes their tables.
func TestMigrateToMemory(t *testing.T) {
	d := openTest(t, upTo(t, 18))
	ctx := t.Context()
	db, err := d.reopen(t, upTo(t, 20), t0)
	if err != nil {
		t.Fatal(err)
	}
	if v := version(t, db); v != 20 {
		t.Fatalf("schema version %d, want 20", v)
	}
	addNotes(t, db, memory.You, "a note")
	p, err := goose.NewProvider(goose.DialectSQLite3, db.db, upTo(t, 20))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 18); err != nil {
		t.Fatal(err)
	}
	tables := tableNames(t, db)
	for _, gone := range []string{"memory_notes", "memory_fts", "memory_nodes", "chief_desks", "looks"} {
		if slices.Contains(tables, gone) {
			t.Errorf("down again, %s is still there", gone)
		}
	}
}

// A note goes at its scope's next place, dense from 0; a repeat of one of
// the scope's last 10 isn't added again; the triggers index its words; and
// counts leave a forgotten note out of those kept, not of the day's.
func TestAddNote(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	kept := addNotes(t, db, memory.You, "alpha", "beta", "gamma", "delta")
	for i, n := range kept {
		if n.Pos != i || n.Scope != memory.You {
			t.Errorf("note %d at %d in %s", i, n.Pos, n.Scope)
		}
	}
	project := memory.Project("/src/attn")
	if p := addNotes(t, db, project, "its own log"); p[0].Pos != 0 {
		t.Errorf("a project's first note at %d", p[0].Pos)
	}
	again, repeat, err := db.AddNote(ctx, store.NewNote{Scope: memory.You, At: t0, Text: "beta", Source: memory.SourceChief})
	if err != nil || !repeat || again.Pos != 1 {
		t.Errorf("a repeat: %+v %v %v", again, repeat, err)
	}
	found, err := db.Recall(ctx, memory.Match("gam"), "", 0, 10)
	if err != nil || len(found) != 1 || found[0].Text != "gamma" {
		t.Errorf("recall: %+v, %v", found, err)
	}
	counts, err := db.NoteCounts(ctx, t0)
	if err != nil || counts.Since != 5 || counts.BySource[memory.SourceYou] != 5 || counts.Kept != 5 {
		t.Errorf("counts %+v, %v", counts, err)
	}
	if _, err := db.Forget(ctx, memory.You, 0, t0); err != nil {
		t.Fatal(err)
	}
	if counts, err := db.NoteCounts(ctx, t0); err != nil || counts.Kept != 4 || counts.Since != 5 {
		t.Errorf("counts after a forget %+v, %v", counts, err)
	}
	scopes, err := db.NoteScopes(ctx)
	if want := []store.ScopeCount{{Scope: project, Notes: 1}, {Scope: memory.You, Notes: 4, Forgotten: 1}}; err != nil || !slices.Equal(scopes, want) {
		t.Errorf("scopes %+v, %v; want %+v", scopes, err, want)
	}
}

// The newest notes come newest first, below a place where one is given,
// forgotten ones left out, with how many older ones there are.
func TestNewestNotes(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	addNotes(t, db, memory.You, "a", "b", "c", "d", "e")
	addNotes(t, db, memory.Project("/p"), "another log's")
	if _, err := db.Forget(ctx, memory.You, 2, t0); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		through, limit int
		want           string
		older          int
	}{
		{-1, 10, "edba", 0},
		{-1, 2, "ed", 2},
		{4, 2, "db", 1},
		{3, 10, "ba", 0},
		{0, 10, "", 0},
		{-1, 0, "", 4},
	} {
		notes, older, err := db.NewestNotes(ctx, memory.You, tt.through, tt.limit)
		var got strings.Builder
		for _, n := range notes {
			got.WriteString(n.Text)
		}
		if err != nil || got.String() != tt.want || older != tt.older {
			t.Errorf("below %d, %d at most: %q and %d older, %v; want %q and %d", tt.through, tt.limit, got.String(), older, err, tt.want, tt.older)
		}
	}
}

// A forgotten note's word is in none of attn.db's bytes, its write-ahead
// log's, sqlite_dbpage or the index; forgetting it again is nothing.
func TestForgetLeavesNoWord(t *testing.T) {
	d := openTest(t, migrations.FS)
	db, ctx := d.DB, t.Context()
	const planted = "zebracornword"
	texts := make([]string, 0, 64)
	for i := range 64 {
		texts = append(texts, fmt.Sprintf("filler note %d about the project", i))
	}
	texts[21] = "the codename is " + planted
	addNotes(t, db, memory.You, texts...)
	forgot, err := db.Forget(ctx, memory.You, 21, t0)
	if err != nil || !forgot {
		t.Fatalf("forget: %v, %v", forgot, err)
	}
	if err := db.Checkpoint(ctx); err != nil {
		t.Fatal(err)
	}
	if again, err := db.Forget(ctx, memory.You, 21, t0); err != nil || again {
		t.Errorf("forget again: %v, %v", again, err)
	}
	if _, err := db.Forget(ctx, memory.You, 99, t0); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("forget past the log: %v", err)
	}
	if found, err := db.Recall(ctx, memory.Match(planted), "", 0, 10); err != nil || len(found) != 0 {
		t.Errorf("recall after the forget: %+v, %v", found, err)
	}
	var pages int
	if err := db.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_dbpage WHERE instr(data, CAST(? AS BLOB)) > 0`, planted).Scan(&pages); err != nil || pages != 0 {
		t.Errorf("%d pages hold the word, %v", pages, err)
	}
	for _, f := range []string{"attn.db", "attn.db-wal"} {
		b, err := os.ReadFile(filepath.Join(d.dir, f))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte(planted)) {
			t.Errorf("%s holds the word", f)
		}
	}
}

// A scope forgotten whole begins its log again at 0; all forgets every
// scope.
func TestForgetScope(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	addNotes(t, db, memory.You, "a", "b", "c")
	addNotes(t, db, memory.Project("/p"), "d")
	if n, err := db.ForgetScope(ctx, memory.You); err != nil || n != 3 {
		t.Errorf("forget you: %d, %v", n, err)
	}
	if again := addNotes(t, db, memory.You, "first again"); again[0].Pos != 0 {
		t.Errorf("your log begins again at %d", again[0].Pos)
	}
	if n, err := db.ForgetAll(ctx); err != nil || n != 2 {
		t.Errorf("forget all: %d, %v", n, err)
	}
}

// A scope forgotten whole counts the notes it still kept: one forgotten
// before keeps its row but was counted by its own forget, here and in all.
func TestForgetScopeCountsKeptNotes(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	addNotes(t, db, memory.You, "a", "b", "c")
	addNotes(t, db, memory.Project("/p"), "d", "e")
	for _, f := range []struct {
		scope memory.Scope
		pos   int
	}{{memory.You, 1}, {memory.Project("/p"), 0}} {
		if forgot, err := db.Forget(ctx, f.scope, f.pos, t0); err != nil || !forgot {
			t.Fatalf("forget %s #%d: %v, %v", f.scope, f.pos, forgot, err)
		}
	}
	if n, err := db.ForgetScope(ctx, memory.You); err != nil || n != 2 {
		t.Errorf("forget you, a note forgotten before: %d, %v; want the 2 kept", n, err)
	}
	if n, err := db.ForgetAll(ctx); err != nil || n != 1 {
		t.Errorf("forget all, a note forgotten before: %d, %v; want the 1 kept", n, err)
	}
	if n, err := db.ForgetAll(ctx); err != nil || n != 0 {
		t.Errorf("forget all again: %d, %v", n, err)
	}
}

// A reader in the write-ahead log makes a checkpoint answer busy at once,
// never after the busy timeout, and the connection waits as before after.
func TestCheckpointWhileAReaderHoldsTheLog(t *testing.T) {
	d := openTest(t, migrations.FS)
	db, ctx := d.DB, t.Context()
	addNotes(t, db, memory.You, "before the reader")
	reader, err := sql.Open("sqlite", filepath.Join(d.dir, "attn.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reader.Close() })
	tx, err := reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM memory_notes`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	addNotes(t, db, memory.You, "while it reads")
	start := time.Now()
	if err := db.Checkpoint(ctx); !errors.Is(err, store.ErrCheckpointBusy) || time.Since(start) > 2*time.Second {
		t.Errorf("a checkpoint under a reader: %v after %v", err, time.Since(start))
	}
	var wait string
	if err := db.db.QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&wait); err != nil || wait != busyTimeout {
		t.Errorf("the busy timeout after: %q, %v", wait, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := db.Checkpoint(ctx); err != nil {
		t.Errorf("a checkpoint once the reader left: %v", err)
	}
}

// Recall reads every word as a word, whatever FTS5 syntax it holds.
func FuzzRecall(f *testing.F) {
	dir := f.TempDir()
	db, err := open(f.Context(), filepath.Join(dir, "attn.db"), filepath.Join(dir, "backups"), migrations.FS, t0)
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { db.Close() })
	if _, _, err := db.AddNote(f.Context(), store.NewNote{Scope: memory.You, At: t0, Text: `say "hi" NEAR(a b) -x ^y text:z *`, Source: memory.SourceYou}); err != nil {
		f.Fatal(err)
	}
	for _, seed := range []string{`"`, `*`, `NEAR(a b)`, `-x`, `^y`, `text:z`, `a OR b`, `(`, `""`, `a"b`, "\x00", `{text}:x`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, q string) {
		if _, err := db.Recall(t.Context(), memory.Match(q), "", 0, 10); err != nil {
			t.Errorf("recall %q (%s): %v", q, memory.Match(q), err)
		}
	})
}

// A desk's row is kept by the run that began it, takes its agent as the
// hosted run's is named and as agents merge, ends as another takes its
// place, and begins again as it is resumed.
func TestChiefDesks(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	putAgent(t, db, agent("a-000000000001"))
	putAgent(t, db, agent("a-000000000002"))
	desk := store.ChiefDesk{Run: "r-0000000000d1", BeganAt: t0, WakeThrough: 4}
	if err := db.Write(ctx, func(tx store.Tx) error {
		return errors.Join(tx.PutChiefDesk(desk), tx.PutHosted(store.Hosted{RunID: desk.Run, Harness: "claude", Dir: "/h", State: store.HostedLive, CreatedAt: t0}))
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Write(ctx, func(tx store.Tx) error {
		return tx.PutHosted(store.Hosted{RunID: desk.Run, AgentID: "a-000000000002", Harness: "claude", Dir: "/h", State: store.HostedLive, CreatedAt: t0})
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Write(ctx, func(tx store.Tx) error { return tx.MergeAgent("a-000000000002", "a-000000000001") }); err != nil {
		t.Fatal(err)
	}
	if err := db.EndChiefDesk(ctx, "a-000000000001", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	desks, err := db.ChiefDesks(ctx)
	if err != nil || len(desks) != 1 {
		t.Fatalf("desks %+v, %v", desks, err)
	}
	if got := desks[0]; got.Agent != "a-000000000001" || got.WakeThrough != 4 || !got.EndedAt.Equal(t0.Add(time.Hour)) {
		t.Errorf("the desk: %+v", got)
	}
	if err := db.ResumeChiefDesk(ctx, "a-000000000001", t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if desks, _ := db.ChiefDesks(ctx); !desks[0].BeganAt.Equal(t0.Add(2*time.Hour)) || !desks[0].EndedAt.IsZero() {
		t.Errorf("resumed: %+v", desks[0])
	}
}
