package codex

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/node"
)

// row is a thread in Codex's index; the ids of who made it are always
// planted.
type row struct {
	id, source, threadSource, name, prompt, nickname string
	archived                                         bool
	updated                                          int64
}

// index writes the home's index in the given journal mode, returning a
// connection that keeps it open, as a running Codex does.
func (h *testHome) index(mode string, rows ...row) *sql.DB {
	h.t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(h.dir, indexFile)+"?_pragma=journal_mode("+mode+")")
	if err != nil {
		h.t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	h.t.Cleanup(func() { db.Close() })
	h.exec(db, fixture(h.t, "schema-0.180.0.sql"))
	for _, r := range rows {
		h.exec(db, `INSERT INTO threads (id, rollout_path, created_at, updated_at, source, thread_source, model_provider, cwd, title, sandbox_policy,
				approval_mode, archived, cli_version, first_user_message, agent_nickname, model, name, creator_user_id, creator_account_id)
			VALUES (?, 'PLANTED-path', 1767358800, ?, ?, ?, 'openai', '/Users/test/projects/proj-1', 'PLANTED-title', 'x',
				'x', ?, '0.180.0', ?, nullif(?, ''), 'gpt-6.3-astra', nullif(?, ''), 'PLANTED-user-id', 'PLANTED-account-id')`,
			r.id, 1767358800+r.updated, r.source, r.threadSource, r.archived, r.prompt, r.nickname, r.name)
	}
	return db
}

func (h *testHome) exec(db *sql.DB, query string, args ...any) {
	h.t.Helper()
	if _, err := db.ExecContext(h.t.Context(), query, args...); err != nil {
		h.t.Fatal(err)
	}
}

func (h *testHome) threads() Listing {
	h.t.Helper()
	l, err := h.read.Threads(h.t.Context())
	if err != nil {
		h.t.Fatal(err)
	}
	return l
}

const spawnedByRoot = `{"subagent":{"thread_spawn":{"parent_thread_id":"` + rootThread + `","depth":1,"agent_path":null,"agent_nickname":"Fakename","agent_role":null}}}`

// showThread is a thread on one line, but for its times.
func showThread(t Thread) string {
	return fmt.Sprintf("%s root=%s parent=%s %q nick=%q source=%q %s %s archived=%v %s", last(t.ID), last(t.Root), last(t.Parent), t.Title, t.Nickname, t.Source, t.Model, t.Version, t.Archived, t.Cwd)
}

func last(id string) string { return id[max(len(id)-2, 0):] }

func showThreads(l Listing) []string {
	out := make([]string, 0, len(l.Threads))
	for _, t := range l.Threads {
		out = append(out, showThread(t))
	}
	return out
}

func TestThreadsFromTheIndex(t *testing.T) {
	for _, mode := range []string{"wal", "delete"} {
		for _, open := range []bool{true, false} {
			h := newHome(t)
			db := h.index(mode,
				row{id: turnsThread, source: "vscode", threadSource: "user", name: "fake name", prompt: "fake words 3", updated: 9},
				row{id: rootThread, source: "cli", prompt: "# Context\n## My request for Codex:\n\nfake words 84\nand more", updated: 8},
				row{id: childThread, source: spawnedByRoot, threadSource: "subagent", nickname: "Fakename", updated: 7},
				row{id: killedThread, source: "exec", archived: true, updated: 6},
				row{id: guardianThread, source: `{"subagent":{"other":"guardian"}}`, threadSource: "guardian_review", updated: 5},
				row{id: threadN(1), source: `{"subagent":"review"}`, threadSource: "subagent", updated: 4},
				row{id: threadN(2), source: `{"internal":"memory_consolidation"}`, updated: 3},
				row{id: threadN(3), source: "cli", threadSource: "memory_consolidation", updated: 2},
				row{id: threadN(4), source: `{"custom":"fake"}`, prompt: "fake", updated: 1},
				row{id: threadN(5), source: "cli", threadSource: "subagent", updated: 0},
			)
			h.exec(db, `INSERT INTO thread_spawn_edges VALUES (?, ?, 'open'), (?, ?, 'open')`, rootThread, childThread, childThread, threadN(5))
			if !open {
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
			}
			before := h.files()
			l := h.threads()
			equalLines(t, showThreads(l), []string{
				`01 root=01 parent= "fake name" nick="" source="vscode" gpt-6.3-astra 0.180.0 archived=false /Users/test/projects/proj-1`,
				`03 root=03 parent= "fake words 84" nick="" source="cli" gpt-6.3-astra 0.180.0 archived=false /Users/test/projects/proj-1`,
				`04 root=03 parent=03 "proj-1" nick="Fakename" source="" gpt-6.3-astra 0.180.0 archived=false /Users/test/projects/proj-1`,
				`06 root=06 parent= "proj-1" nick="" source="exec" gpt-6.3-astra 0.180.0 archived=true /Users/test/projects/proj-1`,
				`04 root=04 parent= "fake" nick="" source="" gpt-6.3-astra 0.180.0 archived=false /Users/test/projects/proj-1`,
				`05 root=03 parent=04 "proj-1" nick="" source="cli" gpt-6.3-astra 0.180.0 archived=false /Users/test/projects/proj-1`,
			})
			if l.NoIndex != "" || l.Skipped != 0 || !l.Threads[0].Updated.Equal(time.Unix(1767358809, 0)) || !l.Threads[0].Created.Equal(time.Unix(1767358800, 0)) {
				t.Errorf("listing = %+v", l)
			}
			if after := h.files(); !slices.Equal(before, after) {
				t.Errorf("%s, open %v: reading left %q, was %q", mode, open, after, before)
			}
		}
	}
}

// files is the home's files, those beside the index included.
func (h *testHome) files() []string {
	h.t.Helper()
	entries, err := os.ReadDir(h.dir)
	if err != nil {
		h.t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

var rolloutListing = []string{
	`01 root=01 parent= "fake name, renamed" nick="" source="vscode" gpt-6.3-astra 0.180.0 archived=false /Users/test/projects/proj-1`,
	`03 root=03 parent= "fake name 2" nick="" source="vscode" gpt-6.3-astra 0.180.0 archived=false /Users/test/projects/proj-1`,
	`04 root=03 parent=03 "fake words 130" nick="Fakename" source="" gpt-6.3-astra 0.180.0 archived=false /Users/test/projects/proj-1`,
	`05 root=05 parent= "fake words 84" nick="" source="vscode" gpt-6.3-astra 0.180.0 archived=false /Users/test/projects/proj-1`,
	`06 root=06 parent= "fake words 140" nick="" source="cli" gpt-6.3-astra 0.180.0 archived=true /Users/test/projects/proj-1`,
}

// With no index attn can read, the rollouts themselves are listed.
func TestThreadsFromTheRollouts(t *testing.T) {
	for why, spoil := range map[string]func(*testHome){
		"there is no state_5.sqlite": func(*testHome) {},
		"its threads has no name": func(h *testHome) {
			h.exec(h.index("wal", row{id: threadN(1), source: "cli"}), `ALTER TABLE threads RENAME COLUMN name TO label`)
		},
		"its thread_spawn_edges has no parent_thread_id": func(h *testHome) {
			h.exec(h.index("wal", row{id: threadN(1), source: "cli"}), `DROP TABLE thread_spawn_edges`)
		},
		"file is not a database":        func(h *testHome) { h.write(filepath.Join(h.dir, indexFile), strings.Repeat("not a database ", 100)) },
		"state_5.sqlite is no database": func(h *testHome) { h.write(filepath.Join(h.dir, indexFile), "") },
	} {
		h := recordedHome(t)
		h.write(filepath.Join(h.dir, "session_index.jsonl"), fixture(t, "session_index-0.180.0.jsonl")+`{"id":"cut`)
		if err := os.MkdirAll(filepath.Join(h.dir, archiveDir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(h.path(killedThread), filepath.Join(h.dir, archiveDir, filepath.Base(h.path(killedThread)))); err != nil {
			t.Fatal(err)
		}
		spoil(h)
		l := h.threads()
		got := showThreads(l)
		slices.Sort(got)
		equalLines(t, got, rolloutListing)
		if !strings.Contains(l.NoIndex, why) || strings.Contains(l.NoIndex, h.dir) || l.Skipped != 0 {
			t.Errorf("no index: %q, want %q; %d skipped", l.NoIndex, why, l.Skipped)
		}
	}
}

// The first thing said in a thread that isn't an answer names it.
func TestThreadsNoneNamedForAnAnswer(t *testing.T) {
	h := newHome(t)
	h.rollout(threadN(1), begin(threadN(1), "").turn().prompt("<"+answerTag+"Tea</"+answerTag).prompt("now make it").done().String())
	if l := h.threads(); len(l.Threads) != 1 || l.Threads[0].Title != "now make it" {
		t.Errorf("threads = %+v", l.Threads)
	}
}

func TestThreadsCountsWhatItCantRead(t *testing.T) {
	h := newHome(t)
	h.rollout(threadN(1), begin(threadN(1), "").String()) // not prompted yet
	h.rollout(threadN(2), "not a rollout\n")
	h.write(h.path(threadN(3))+packedExt, "not zstd")
	l := h.threads()
	if len(l.Threads) != 1 || l.Skipped != 2 || l.Threads[0].Title != "proj-1" {
		t.Errorf("listing = %+v", l)
	}
}

func TestThreadsOfAnEmptyHome(t *testing.T) {
	if l := newHome(t).threads(); len(l.Threads) != 0 || l.NoIndex == "" {
		t.Errorf("listing = %+v", l)
	}
	gone := NewReader(filepath.Join(t.TempDir(), "gone"), nil)
	if l, err := gone.Threads(t.Context()); err != nil || len(l.Threads) != 0 {
		t.Errorf("a home that isn't there: %+v, %v", l, err)
	}
}

func TestThreadsWhileTheIndexIsLocked(t *testing.T) {
	h := newHome(t)
	db := h.index("delete", row{id: threadN(1), source: "cli"})
	h.exec(db, `BEGIN EXCLUSIVE`)
	if _, err := h.read.Threads(t.Context()); !errors.Is(err, node.ErrLocked) {
		t.Errorf("err = %v, want ErrLocked", err)
	}
	h.exec(db, `ROLLBACK`)
	if l := h.threads(); len(l.Threads) != 1 || l.NoIndex != "" {
		t.Errorf("listing = %+v", l)
	}
}

func TestThreadsStopsWithItsCaller(t *testing.T) {
	h := recordedHome(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := h.read.Threads(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

// The statements run name each column they read, and never those of who made
// a thread.
func TestIndexIsReadByNamedColumns(t *testing.T) {
	h := newHome(t)
	h.index("wal", row{id: threadN(1), source: "cli"})
	var run []string
	h.read.statement = func(q string) {
		run = append(run, q)
		// Another read's end would drop the locks this one has.
		if h.read.indexing.TryLock() {
			h.read.indexing.Unlock()
			t.Error("another read of the index could run beside this one")
		}
	}
	h.threads()
	if len(run) != len(indexColumns)+1 {
		t.Fatalf("%d statements", len(run))
	}
	for _, q := range run {
		if strings.Contains(q, "*") || strings.Contains(q, "creator") || strings.Contains(q, "account") {
			t.Errorf("statement reads what it shouldn't: %s", q)
		}
	}
	for _, want := range indexColumns {
		for _, c := range want.columns {
			if !strings.Contains(queryThreads, "."+c) {
				t.Errorf("%s.%s is checked for but never read", want.table, c)
			}
		}
	}
}

func TestRootsAreBounded(t *testing.T) {
	loop := []Thread{{ID: "a", Parent: "b"}, {ID: "b", Parent: "a"}, {ID: "c", Parent: "gone"}}
	setRoots(loop)
	if loop[2].Root != "gone" || loop[0].Root == "" {
		t.Errorf("roots = %+v", loop)
	}
}

func TestIndexCacheReuseOnSettledDB(t *testing.T) {
	h := newHome(t)
	db := h.index("wal", row{id: threadN(1), source: "cli"}, row{id: threadN(2), source: "cli"})
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Minute)
	idxPath := filepath.Join(h.dir, indexFile)
	if err := os.Chtimes(idxPath, past, past); err != nil {
		t.Fatal(err)
	}
	first, err := h.read.indexed(t.Context())
	if err != nil || len(first) != 2 {
		t.Fatalf("first indexed: %d, %v", len(first), err)
	}
	if h.read.indexStamp == "" || h.read.indexSchemaOK == "" {
		t.Fatalf("expected index cache populated, got stamp=%q schema=%q", h.read.indexStamp, h.read.indexSchemaOK)
	}
	second, err := h.read.indexed(t.Context())
	if err != nil || len(second) != 2 {
		t.Fatalf("second indexed: %d, %v", len(second), err)
	}
}

func BenchmarkReadCodexIndexSettled(b *testing.B) {
	dir := b.TempDir()
	idxPath := filepath.Join(dir, indexFile)
	db, err := sql.Open("sqlite", idxPath)
	if err != nil {
		b.Fatal(err)
	}
	if _, err := db.Exec(`
		CREATE TABLE threads (
			id TEXT PRIMARY KEY, source TEXT, thread_source TEXT, cwd TEXT, name TEXT,
			first_user_message TEXT, agent_nickname TEXT, model TEXT, cli_version TEXT,
			archived INTEGER, created_at_ms INTEGER, updated_at_ms INTEGER
		);
		CREATE TABLE thread_spawn_edges (parent_thread_id TEXT, child_thread_id TEXT);
	`); err != nil {
		b.Fatal(err)
	}
	for i := range 200 {
		if _, err := db.Exec(`INSERT INTO threads VALUES (?, 'cli', 'cli', '/work/repo', ?, ?, '', 'gpt-5', '0.180.0', 0, 1700000000000, 1700000000000)`,
			fmt.Sprintf("01960000-0000-7000-8000-%012d", i), fmt.Sprintf("thread %d", i), strings.Repeat("prompt ", 100)); err != nil {
			b.Fatal(err)
		}
	}
	_ = db.Close()
	past := time.Now().Add(-time.Minute)
	if err := os.Chtimes(idxPath, past, past); err != nil {
		b.Fatal(err)
	}
	b.Run("Uncached", func(b *testing.B) {
		r := NewReader(dir, nil)
		r.now = func() time.Time { return past } // never settled -> always reads SQLite
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if _, err := r.indexed(b.Context()); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Cached", func(b *testing.B) {
		r := NewReader(dir, nil)
		if _, err := r.indexed(b.Context()); err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if _, err := r.indexed(b.Context()); err != nil {
				b.Fatal(err)
			}
		}
	})
}
