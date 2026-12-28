package antigravity

import (
	"database/sql"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var statements = []string{
	queryVersion, queryColumns, queryOpen, queryCanceled, queryLast, queryReply, queryTurn, querySummaries, queryChildren,
}

// The statements an observation runs name two tables of agy's and no other,
// and of the summaries no preview.
func TestWhichTablesAreRead(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		onTurn(w, at(w.now, 1, stepTool, statusWaiting).calls("run_command"))
		w.summary(convB, row{parent: convA, status: summaryRunning})
		w.look()
		for _, q := range statements {
			if !w.statements[q] {
				t.Errorf("a statement no look ran: %q", q)
			}
		}
		from := regexp.MustCompile(`(?i)\b(?:from|join|into|update|table)\s+([a-z_]+)`)
		for q := range w.statements {
			if !slices.Contains(statements, q) {
				t.Errorf("ran a statement of no read's: %q", q)
			}
			for _, m := range from.FindAllStringSubmatch(q, -1) {
				if !slices.Contains([]string{"steps", "conversation_summaries", "json_each", "pragma_table_info"}, m[1]) {
					t.Errorf("%q reads %s", q, m[1])
				}
			}
			if regexp.MustCompile(`(?i)preview|raw_summary|app_data_dir|checkpoint`).MatchString(q) {
				t.Errorf("%q", q)
			}
		}
	})
}

// Both versions' summaries read the same. 1.6.4 has columns more.
func TestSummariesOfBothVersions(t *testing.T) {
	for _, version := range []string{"1.6.3", "1.6.4"} {
		inWorld(t, func(t *testing.T, w *world) {
			w.dropDB(summaries)
			w.makeDB(summaries, "summaries-"+version+".sql")
			w.summary(convA, row{title: "A", status: summaryRunning, busy: true, folders: `["file:///work"]`})
			w.summary(convB, row{parent: convA, status: summaryRunning})
			w.summary(convC, row{parent: convB, busy: true})
			w.summary(convD, row{parent: convA})
			got, err := w.a.db.summaries(t.Context(), w.path(summaries), []string{convA}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if ids := slices.Sorted(maps.Keys(got.rows)); !slices.Equal(ids, []string{convA, convB, convC}) || got.more {
				t.Errorf("%s: %v, more: %v", version, ids, got.more)
			}
			if a := got.rows[convA]; a.title != "A" || a.status != summaryRunning || !a.busy || a.folder() != "/work" {
				t.Errorf("%s: %+v", version, a)
			}
			under := make([]string, 0, 2)
			for _, s := range got.under(convA) {
				under = append(under, s.id)
			}
			if !slices.Equal(under, []string{convB, convC}) {
				t.Errorf("%s: under it %v", version, under)
			}
			got, err = w.a.db.summaries(t.Context(), w.path(summaries), []string{convA}, []string{convA, convD})
			if _, ok := got.rows[convD]; err != nil || !ok {
				t.Errorf("%s: an idle subagent whose database is open isn't read: %v", version, err)
			}
		})
	}
}

// A family that loops ends.
func TestAFamilyThatLoops(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.summary(convA, row{parent: convB, status: summaryRunning})
		w.summary(convB, row{parent: convA, status: summaryRunning})
		got, err := w.a.db.summaries(t.Context(), w.path(summaries), []string{convA}, nil)
		if err != nil || len(got.under(convA)) != 1 || len(got.under(convC)) != 0 {
			t.Errorf("%+v, %v", got, err)
		}
	})
}

// A step past the first of many is found by an index, not by walking them.
func TestTheStepsQueriesUseTheirIndexes(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.steps(convA)
		for _, q := range []string{queryOpen, queryCanceled, queryLast, queryReply, queryTurn} {
			var plan []string
			args := make([]any, strings.Count(q, "?"))
			for i := range args {
				args[i] = 1
			}
			rows, err := w.dbs[stepsName(convA)].Query("EXPLAIN QUERY PLAN "+q, args...)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					t.Fatal(err)
				}
				plan = append(plan, detail)
			}
			if err := rows.Close(); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(plan, "; "); strings.Contains(got, "SCAN") && q != queryLast {
				t.Errorf("%q: %s", q, got)
			}
		}
	})
}

// Reads during agy's writes always see both of two steps written together,
// never fail, and hold back no checkpoint: one afterwards takes the whole WAL.
func TestReadsUnderAWriter(t *testing.T) {
	w := newWorld(t)
	w.steps(convA, at(w.now, 0, stepReply, statusGenerating))
	db := w.dbs[stepsName(convA)]
	path := w.path(stepsName(convA))
	var writes atomic.Int64
	stop, done := make(chan struct{}), make(chan error, 1)
	go func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
			// Agy finishes a reply and asks to run its tool in one commit.
			tx, err := db.Begin()
			if err == nil {
				_, err = tx.Exec("DELETE FROM steps")
			}
			for n, s := range []written{at(w.now, 2*i, stepReply, statusDone), at(w.now, 2*i+1, stepTool, statusWaiting).calls("run_command")} {
				if err == nil {
					_, err = tx.Exec("INSERT INTO steps (idx, step_type, status, step_payload) VALUES (?, ?, ?, ?)", 2*i+n, s.kind, s.status, s.payload())
				}
			}
			if err == nil {
				err = tx.Commit()
			}
			if err != nil {
				done <- err
				return
			}
			writes.Add(1)
		}
	}()
	for writes.Load() == 0 {
		select {
		case err := <-done:
			t.Fatal(err)
		default:
		}
	}
	for range 300 {
		got, err := w.a.db.steps(t.Context(), path, wanted{})
		if err != nil {
			t.Fatal(err)
		}
		if len(got.open) != 1 || got.last.idx != got.open[0].idx || got.reply.idx != got.last.idx-1 {
			t.Fatalf("%d open, the last %d, the last reply %d", len(got.open), got.last.idx, got.reply.idx)
		}
	}
	close(stop)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var busy, pages, moved int
	if err := db.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &pages, &moved); err != nil || busy != 0 {
		t.Errorf("a checkpoint after the reads: busy %d, %v", busy, err)
	}
}

// Once agy has closed a database, a read makes no file beside it.
func TestAReadMakesNoFileOfAgys(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		onTurn(w, at(w.now, 1, stepReply, statusDone))
		w.summary(convA, row{})
		w.closeDB(convA)
		before := listing(t, w.home)
		w.pass(time.Minute)
		if got := w.says(); got != saysDone {
			t.Errorf("says %q", got)
		}
		if after := listing(t, w.home); !maps.Equal(before, after) {
			t.Errorf("files %v became %v", before, after)
		}
	})
}

// An empty file is no database yet, and the WAL beside it stays: SQLite would
// delete that one even as it opens the file to read.
func TestAnEmptyDatabaseKeepsItsWAL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.db")
	for name, holds := range map[string]string{path: "", path + "-wal": "agy's own"} {
		if err := os.WriteFile(name, []byte(holds), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := (reader{}).steps(t.Context(), path, wanted{}); !errors.Is(err, errNoDatabase) {
		t.Errorf("read as %v", err)
	}
	if b, err := os.ReadFile(path + "-wal"); err != nil || string(b) != "agy's own" {
		t.Errorf("its WAL holds %q, %v", b, err)
	}
}

// listing is every file under dir, with its size and when it was written.
func listing(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err == nil && !strings.HasSuffix(path, "-shm") {
			out[path] = info.ModTime().String() + " " + info.Mode().String()
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// The canceled steps are read back to when the agy came, however many, and no
// further than the read that finds one from before.
func TestCanceledStepsAreReadBack(t *testing.T) {
	w := newWorld(t)
	came := w.now
	all := make([]written, 4*canceledAtOnce)
	for i := range all {
		all[i] = at(came.Add(time.Duration(i-canceledAtOnce)*time.Minute), i, stepTool, statusCanceled, 1, 6)
	}
	w.steps(convA, all...)
	for _, tt := range []struct {
		came stay
		want int
	}{{stay{after: came, by: came}, 4 * canceledAtOnce}, {stay{after: came.Add(24 * time.Hour), by: came.Add(24 * time.Hour)}, canceledAtOnce}, {stay{}, 4 * canceledAtOnce}} {
		if got, err := w.a.db.steps(t.Context(), w.path(stepsName(convA)), wanted{came: tt.came}); err != nil || len(got.canceled) != tt.want {
			t.Errorf("for an agy that came at %v: %d canceled steps, %v; want %d", tt.came.after, len(got.canceled), err, tt.want)
		}
	}
}

// Of two agys one can write a step in the place of another's, whose type the row
// keeps. The newest reply and prompt are those by their payloads.
func TestARowWithAnothersPayload(t *testing.T) {
	w := newWorld(t)
	inPlaceOf := func(kind int, s written) written { s.raw, s.kind = s.payload(), kind; return s }
	w.steps(convA,
		at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusDone),
		inPlaceOf(stepPrompt, at(w.now, 2, stepTool, statusWaiting).calls("run_command")),
		inPlaceOf(stepReply, at(w.now, 3, stepTool, statusRunning).calls("run_command")))
	got, err := w.a.db.steps(t.Context(), w.path(stepsName(convA)), wanted{})
	if err != nil || got.turn == nil || got.reply == nil || got.turn.idx != 0 || got.reply.idx != 1 || got.last.kind != stepTool || len(got.open) != 2 {
		t.Errorf("%+v, %v", got, err)
	}
}

// If agy opens and writes a database it had closed while attn reads it, the
// read is redone and sees the write.
func TestAReadAsAgyOpensTheDatabase(t *testing.T) {
	w := newWorld(t)
	w.steps(convA, at(w.now, 0, stepReply, statusDone))
	w.closeDB(convA)
	path := w.path(stepsName(convA))
	var agys *sql.DB
	reads := 0
	r := reader{log: func(q string) {
		if q != queryOpen {
			return
		}
		if reads++; agys != nil {
			return
		}
		var err error
		if agys, err = sql.Open("sqlite", path+"?_pragma=journal_mode(wal)"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = agys.Close() })
		if _, err := agys.Exec("INSERT INTO steps (idx, step_type, status, step_payload) VALUES (1, 132, 9, ?)", at(w.now, 1, stepTool, statusWaiting).payload()); err != nil {
			t.Fatal(err)
		}
	}}
	got, err := r.steps(t.Context(), path, wanted{})
	if err != nil || reads != 2 || len(got.open) != 1 {
		t.Errorf("%d reads, %d open steps, %v; want a second read that sees the write", reads, len(got.open), err)
	}
}

// A path the SQLite driver would read options from is refused.
func TestAPathWithOptions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a?mode=rw")
	if err := os.WriteFile(path, []byte("not empty"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (reader{}).steps(t.Context(), path, wanted{}); err == nil || strings.Contains(err.Error(), path) {
		t.Errorf("%v, want it refused, unnamed", err)
	}
}

func TestDBCacheReuseOnSettledDB(t *testing.T) {
	w := newWorld(t)
	w.steps(convA, at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusDone))
	w.closeDB(convA)
	path := w.path(stepsName(convA))
	past := time.Now().Add(-time.Minute)
	if err := os.Chtimes(path, past, past); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	r := reader{now: func() time.Time { return now }, cache: newDBCache()}
	first, err := r.steps(t.Context(), path, wanted{now: now})
	if err != nil || first.reply == nil || first.reply.idx != 1 {
		t.Fatalf("first read: %+v, %v", first, err)
	}
	// Cached hit returns the same data even before reopening SQLite.
	second, err := r.steps(t.Context(), path, wanted{now: now})
	if err != nil || second.reply == nil || second.reply.idx != 1 {
		t.Fatalf("second read: %+v, %v", second, err)
	}
	if len(r.cache.steps) != 1 || len(r.cache.schemas) != 1 {
		t.Errorf("cache sizes steps=%d schemas=%d, want 1, 1", len(r.cache.steps), len(r.cache.schemas))
	}
}

func BenchmarkReadStepsSettled(b *testing.B) {
	dir := b.TempDir()
	path := filepath.Join(dir, "conv.pb.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		b.Fatal(err)
	}
	if _, err := db.Exec(`
		PRAGMA user_version = 1;
		CREATE TABLE steps (idx INTEGER PRIMARY KEY, step_type INTEGER, status INTEGER, step_payload BLOB);
		CREATE INDEX steps_status ON steps (status);
		INSERT INTO steps (idx, step_type, status, step_payload) VALUES (0, 14, 3, X''), (1, 15, 3, X'');
	`); err != nil {
		b.Fatal(err)
	}
	_ = db.Close()
	past := time.Now().Add(-time.Minute)
	if err := os.Chtimes(path, past, past); err != nil {
		b.Fatal(err)
	}
	now := time.Now()
	b.Run("Uncached", func(b *testing.B) {
		r := reader{}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if _, err := r.steps(b.Context(), path, wanted{now: now}); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Cached", func(b *testing.B) {
		r := reader{now: func() time.Time { return now }, cache: newDBCache()}
		if _, err := r.steps(b.Context(), path, wanted{now: now}); err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if _, err := r.steps(b.Context(), path, wanted{now: now}); err != nil {
				b.Fatal(err)
			}
		}
	})
}
