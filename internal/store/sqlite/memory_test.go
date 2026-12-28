package sqlite

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/migrations"
)

// addNotes appends texts to scope's log as yours, failing the test on an
// error.
func addNotes(t *testing.T, db *DB, scope memory.Scope, texts ...string) []store.MemoryNote {
	t.Helper()
	notes := make([]store.NewNote, 0, len(texts))
	for _, text := range texts {
		notes = append(notes, store.NewNote{Scope: scope, At: t0, Text: text, Source: memory.SourceYou})
	}
	kept, _, err := db.AddNotes(t.Context(), notes, nil)
	if err != nil {
		t.Fatal(err)
	}
	return kept
}

// Migrations 19 and 20 apply to a version 18 database, keeping every errand
// as a card's, and migrating down removes them, the errands kept.
func TestMigrateToMemory(t *testing.T) {
	d := openTest(t, upTo(t, 18))
	ctx := t.Context()
	if _, err := d.db.ExecContext(ctx, `INSERT INTO agents (id, host, created_at, kind, cwd, title, title_source, session_id, intent,
		waiting_on, note, intent_at, seen_through, attention_seq) VALUES ('a-000000000001', 'local', 0, 'interactive', '/p', 't', 'ai_title', 's-1',
		'active', '', '', 0, 0, 0);
		INSERT INTO errands (id, agent_id, why, card_version, through, model, state, started_at) VALUES
		('e-000000000001', 'a-000000000001', 'turn', 1, 5, 'sonnet', 'done', 0)`); err != nil {
		t.Fatal(err)
	}
	db, err := d.reopen(t, upTo(t, 20), t0)
	if err != nil {
		t.Fatal(err)
	}
	if v := version(t, db); v != 20 {
		t.Fatalf("schema version %d, want 20", v)
	}
	kept, err := db.ErrandsBegun(ctx, time.UnixMilli(0), t0)
	if err != nil || len(kept) != 1 || kept[0].Kind != model.ErrandCard || kept[0].Through != 5 {
		t.Errorf("the errands after the migration: %+v, %v; want the one kept, a card's", kept, err)
	}
	addNotes(t, db, memory.You, "kept through a migration down")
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
	var n int
	if err := db.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM errands`).Scan(&n); err != nil || n != 1 {
		t.Errorf("down again, %d errands, %v", n, err)
	}
}

// A note goes at its scope's next place, dense from 0, and makes due the
// summaries it completes; a repeat of one of the scope's last 10 isn't
// added again; the triggers index its words.
func TestAddNotes(t *testing.T) {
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
	again, repeat, err := db.AddNotes(ctx, []store.NewNote{{Scope: memory.You, At: t0, Text: "beta", Source: memory.SourceChief}}, nil)
	if err != nil || !repeat[0] || again[0].Pos != 1 {
		t.Errorf("a repeat: %+v %v %v", again, repeat, err)
	}
	due, err := db.DueNodes(ctx, 32)
	if err != nil {
		t.Fatal(err)
	}
	places := make([]string, 0, len(due))
	for _, d := range due {
		places = append(places, d.Node.String())
	}
	if want := []string{"1:0", "1:1", "2:0"}; !slices.Equal(places, want) {
		t.Errorf("due %v, want %v", places, want)
	}
	if c := due[0].Children; c[0].Text != "alpha" || c[1].Text != "beta" || !c[0].Merged {
		t.Errorf("1:0's halves: %+v", c)
	}
	if c := due[2].Children; c[0].Merged || c[0].Node != (memory.Node{Level: 1, Idx: 0}) {
		t.Errorf("2:0's halves, due themselves: %+v", c)
	}
	found, err := db.Recall(ctx, memory.Match("gam"), "", 0, 10)
	if err != nil || len(found) != 1 || found[0].Text != "gamma" {
		t.Errorf("recall: %+v, %v", found, err)
	}
	counts, err := db.NoteCounts(ctx, t0)
	if err != nil || counts.Since != 5 || counts.BySource[memory.SourceYou] != 5 || counts.Kept != 5 {
		t.Errorf("counts %+v, %v", counts, err)
	}
	st, err := db.MemoryStats(ctx)
	if err != nil || len(st.Scopes) != 2 || st.Due != 3 || !st.OldestDue.Equal(t0) {
		t.Errorf("stats %+v, %v", st, err)
	}
}

// A merge lands only at the generation it read, and a refusal is counted;
// a forgotten note no longer counts as kept, though the day's writes keep
// it.
func TestMergeAtItsGeneration(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	addNotes(t, db, memory.You, "alpha", "beta")
	due, err := db.DueNodes(ctx, 32)
	if err != nil || len(due) != 1 {
		t.Fatalf("due %+v, %v", due, err)
	}
	if _, err := db.Forget(ctx, memory.You, 0, t0); err != nil {
		t.Fatal(err)
	}
	if counts, err := db.NoteCounts(ctx, t0); err != nil || counts.Kept != 1 || counts.Since != 2 {
		t.Errorf("counts after a forget %+v, %v", counts, err)
	}
	m := store.Merge{Scope: memory.You, Node: due[0].Node, Gen: due[0].Gen, Text: "alpha and beta", Model: "haiku", At: t0}
	if landed, err := db.Merge(ctx, []store.Merge{m}, nil); err != nil || landed != 0 {
		t.Errorf("a merge read before a forget: %d landed, %v", landed, err)
	}
	now, err := db.DueNodes(ctx, 32)
	if err != nil || len(now) != 1 || now[0].Gen == due[0].Gen {
		t.Fatalf("due after the forget: %+v, %v", now, err)
	}
	if _, err := db.Merge(ctx, nil, []store.Merge{{Scope: memory.You, Node: now[0].Node, Gen: now[0].Gen}}); err != nil {
		t.Fatal(err)
	}
	if again, err := db.DueNodes(ctx, 32); err != nil || again[0].Refused != 1 {
		t.Errorf("refused: %+v, %v", again, err)
	}
	m.Gen, m.Text = now[0].Gen, "beta"
	if landed, err := db.Merge(ctx, []store.Merge{m}, nil); err != nil || landed != 1 {
		t.Errorf("a merge at its generation: %d landed, %v", landed, err)
	}
	l, err := db.Log(ctx, memory.You)
	if err != nil || !l.Nodes[m.Node].Merged || l.Nodes[m.Node].Text != "beta" || !l.Notes[0].Forgotten {
		t.Errorf("the log: %+v, %v", l, err)
	}
}

// A forgotten note's word is in none of attn.db's bytes, its write-ahead
// log's, sqlite_dbpage, any summary or the index; a summary over two
// forgotten halves is (forgotten); forgetting it again is nothing.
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
	due, err := db.DueNodes(ctx, 64)
	if err != nil {
		t.Fatal(err)
	}
	merges := make([]store.Merge, 0, len(due))
	for _, n := range due {
		merges = append(merges, store.Merge{Scope: n.Scope, Node: n.Node, Gen: n.Gen, Text: "about " + planted + " and more", Model: "haiku", At: t0})
	}
	if _, err := db.Merge(ctx, merges, nil); err != nil {
		t.Fatal(err)
	}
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
	// The other summaries still say the word: a test of the forget's reach,
	// so make them forgotten too, as the compactor would merge them anew.
	l, err := db.Log(ctx, memory.You)
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range memory.Above(21, 64) {
		if s := l.Nodes[node]; s.Merged || s.Text != "" {
			t.Errorf("%v over the forgotten note: %+v", node, s)
		}
	}
	if _, err := db.db.ExecContext(ctx, `UPDATE memory_nodes SET text = 'merged anew' WHERE text LIKE ?`, "%"+planted+"%"); err != nil {
		t.Fatal(err)
	}
	if err := db.Checkpoint(ctx); err != nil {
		t.Fatal(err)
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

	addNotes(t, db, memory.Project("/p"), "a", "b")
	for _, pos := range []int{0, 1} {
		if _, err := db.Forget(ctx, memory.Project("/p"), pos, t0); err != nil {
			t.Fatal(err)
		}
	}
	pl, err := db.Log(ctx, memory.Project("/p"))
	if err != nil || pl.Nodes[memory.Node{Level: 1, Idx: 0}] != (memory.Summary{Text: memory.Forgotten, Merged: true}) {
		t.Errorf("a summary over two forgotten notes: %+v, %v", pl.Nodes, err)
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
	if due, err := db.DueNodes(ctx, 32); err != nil || len(due) != 0 {
		t.Errorf("due after: %+v, %v", due, err)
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
	if _, _, err := db.AddNotes(f.Context(), []store.NewNote{{Scope: memory.You, At: t0, Text: `say "hi" NEAR(a b) -x ^y text:z *`, Source: memory.SourceYou}}, nil); err != nil {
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
// hosted run's is named and as agents merge, and keeps its handoff and end.
func TestChiefDesks(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	putAgent(t, db, agent("a-000000000001"))
	putAgent(t, db, agent("a-000000000002"))
	desk := store.ChiefDesk{Run: "r-0000000000d1", BeganAt: t0, BeganWhy: model.BeganFirst, WakeThrough: 4}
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
	if _, _, err := db.AddNotes(ctx, []store.NewNote{{Scope: memory.You, At: t0, Text: "an open thread", Source: memory.SourceHandoff,
		Ref: "s-1#rec-9"}}, &store.Handed{Run: desk.Run, At: t0.Add(time.Minute), ID: "rec-9"}); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(db.HandOff(ctx, desk.Run, model.HandoffFailed, "its run failed"),
		db.EndChiefDesk(ctx, "a-000000000001", t0.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	desks, err := db.ChiefDesks(ctx)
	if err != nil || len(desks) != 1 {
		t.Fatalf("desks %+v, %v", desks, err)
	}
	got := desks[0]
	if got.Agent != "a-000000000001" || got.WakeThrough != 4 || got.HandedID != "rec-9" || !got.HandedAt.Equal(t0.Add(time.Minute)) ||
		got.Handoff != model.HandoffFailed || got.HandoffWhy != "its run failed" || !got.EndedAt.Equal(t0.Add(time.Hour)) {
		t.Errorf("the desk: %+v", got)
	}
	if lines, err := db.HandoffLines(ctx); err != nil || lines["s-1"] != 1 {
		t.Errorf("handoff lines %v, %v", lines, err)
	}
	if err := db.ResumeChiefDesk(ctx, "a-000000000001", t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if desks, _ := db.ChiefDesks(ctx); desks[0].BeganWhy != model.BeganAsked || !desks[0].EndedAt.IsZero() {
		t.Errorf("resumed: %+v", desks[0])
	}
}

func TestLooks(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	if l, err := db.Looks(t.Context()); err != nil || l != (store.Looks{}) {
		t.Errorf("before any: %+v, %v", l, err)
	}
	want := store.Looks{At: t0, Away: t0.Add(-8 * time.Hour)}
	if err := db.Write(t.Context(), func(tx store.Tx) error { return tx.PutLooks(want) }); err != nil {
		t.Fatal(err)
	}
	if l, err := db.Looks(t.Context()); err != nil || !l.At.Equal(want.At) || !l.Away.Equal(want.Away) {
		t.Errorf("looks %+v, %v", l, err)
	}
}

func TestWakeAndZoomMatchLogView(t *testing.T) {
	ctx := t.Context()
	db := openTest(t, migrations.FS).DB
	texts := make([]string, 70)
	for i := range texts {
		texts[i] = fmt.Sprintf("note %d", i)
	}
	addNotes(t, db, memory.You, texts...)
	// Merge only half of the due nodes so Wake exercises both merged and pending splits.
	due, err := db.DueNodes(ctx, 20)
	if err != nil {
		t.Fatal(err)
	}
	var merges []store.Merge
	for i, d := range due {
		if i%2 == 0 {
			merges = append(merges, store.Merge{Scope: d.Scope, Node: d.Node, Gen: d.Gen, Text: fmt.Sprintf("sum %s", d.Node), Model: "test", At: t0})
		}
	}
	if _, err := db.Merge(ctx, merges, nil); err != nil {
		t.Fatal(err)
	}
	// Forget one note so forgotten rendering is verified too.
	if _, err := db.Forget(ctx, memory.You, 5, t0); err != nil {
		t.Fatal(err)
	}
	full, err := db.Log(ctx, memory.You)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ through, budget int }{
		{-1, 96}, {-1, 20}, {-1, 4}, {35, 16}, {0, 16},
	} {
		wantLog := full
		if tc.through >= 0 {
			wantLog = wantLog.Upto(tc.through)
		}
		want := memory.View(wantLog, tc.budget)
		got, err := db.WakeLines(ctx, memory.You, tc.through, tc.budget)
		if err != nil {
			t.Fatalf("WakeLines(%d, %d): %v", tc.through, tc.budget, err)
		}
		if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
			t.Errorf("WakeLines(%d, %d) mismatch:\n got %+v\nwant %+v", tc.through, tc.budget, got, want)
		}
	}
	for _, node := range []memory.Node{{Level: 1, Idx: 0}, {Level: 2, Idx: 1}, {Level: 5, Idx: 0}} {
		a, b := node.Children()
		want := []memory.Line{full.LineOf(a), full.LineOf(b)}
		got, err := db.ZoomLines(ctx, memory.You, node)
		if err != nil {
			t.Fatalf("ZoomLines(%s): %v", node, err)
		}
		if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
			t.Errorf("ZoomLines(%s) mismatch:\n got %+v\nwant %+v", node, got, want)
		}
	}
	if _, err := db.ZoomLines(ctx, memory.You, memory.Node{Level: 7, Idx: 0}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("out-of-range ZoomLines: %v, want ErrNotFound", err)
	}
}
