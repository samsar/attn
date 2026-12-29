package opencode

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samsar/attn/internal/node"
)

// fixtureDB builds an opencode.db in WAL mode from the named fixtures and
// keeps a connection open, as OpenCode's server does, so the WAL stays.
func fixtureDB(t *testing.T, fixtures ...string) (string, *sql.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "opencode.db")
	db, err := sql.Open("sqlite", path+"?_pragma=journal_mode(wal)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	for _, f := range fixtures {
		b, err := os.ReadFile(filepath.Join("testdata", f))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(b)); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}
	return path, db
}

// openCodeDB is an OpenCode 2.1.0 database: its session tables and rows,
// plus the tables attn never reads.
func openCodeDB(t *testing.T) (string, *sql.DB) {
	t.Helper()
	return fixtureDB(t, "schema-2.1.0.sql", "forbidden-2.1.0.sql", "sessions-2.1.0.sql")
}

// A read takes the sessions asked for, their ancestors up to the root, and
// every session under those roots, each mapped to its root.
func TestReadTakesSessionsTheirRootsAndWhatIsUnder(t *testing.T) {
	path, _ := openCodeDB(t)
	got, err := reader{path: path}.read(t.Context(), []string{"ses_fakechild0005", "ses_fakedone0002", "ses_nosuch"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"ses_fakechild0001", "ses_fakechild0002", "ses_fakechild0003", "ses_fakechild0004", "ses_fakechild0005", "ses_fakedone0002", "ses_fakeroot0001"}
	if ids := slices.Sorted(maps.Keys(got.rows)); !slices.Equal(ids, want) {
		t.Errorf("rows %v", ids)
	}
	under := map[string]string{}
	for i := 1; i <= 5; i++ {
		under["ses_fakechild000"+string(rune('0'+i))] = "ses_fakeroot0001"
	}
	if !maps.Equal(got.root, under) {
		t.Errorf("under = %v, want %v", got.root, under)
	}
	root := got.rows["ses_fakeroot0001"]
	if root.Directory != "/Users/test/projects/proj-1" || root.Title != "proj-1 task" || root.Model != "opencode/fake-model-1" ||
		root.Suspended != time.UnixMilli(1792500060000) || !root.Idle.IsZero() || root.Parent != "" {
		t.Errorf("root = %+v", root)
	}
	if child := got.rows["ses_fakechild0005"]; child.Parent != "ses_fakeroot0001" {
		t.Errorf("child = %+v", child)
	}
}

// A read's statements name only OpenCode's session tables, never its
// credentials, accounts, shares, key-value store, secrets or OpenCode 1's
// tables
// (quoted words inside JSON paths aside).
func TestNoStatementNamesAForbiddenTable(t *testing.T) {
	quoted := regexp.MustCompile(`'[^']*'`)
	forbidden := regexp.MustCompile(`(?i)\b(account|account_state|control_account|credential|session_share|kv|env_secret|session|message|part|event|permission)\b`)
	for _, q := range statements {
		if m := forbidden.FindString(quoted.ReplaceAllString(q, "''")); m != "" {
			t.Errorf("%q names %s", q, m)
		}
	}
}

// An observation and every agent-view read, over a database with secrets
// planted in each table attn never reads, run only attn's statements (each
// at least once) and return none of the secrets.
func TestTheForbiddenTablesAreNeverRead(t *testing.T) {
	path, _ := messagesDB(t)
	var mu sync.Mutex
	ran := map[string]bool{}
	a, _ := testAdapter(t, path, func(q string) {
		mu.Lock()
		defer mu.Unlock()
		ran[q] = true
	})
	tuiShows(a, tuiKey, "ses_fakeroot0001", "ses_fakedone0002", "ses_fakefail0004", msgsSession)
	obs, err := a.Observe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got := runStrings(obs.Runs)
	end := ""
	for _, q := range []node.TranscriptQuery{{SessionID: msgsSession}, {SessionID: msgsSession, Before: "14.0.0"}, {SessionID: msgsSession, Item: fgKid}} {
		tr := read(t, a, q)
		got = append(got, describeAll(tr.Records)...)
		end = cmp.Or(end, tr.End)
	}
	write(t, db(t, path), fmt.Sprintf("UPDATE session_message SET time_updated = %d WHERE session_id = '%s' AND seq = 21", msgsBase+99000, msgsSession))
	tr := read(t, a, node.TranscriptQuery{SessionID: msgsSession, After: end})
	got = append(got, describeAll(tr.Updates)...)
	work, err := a.Work(t.Context(), node.WorkQuery{SessionID: msgsSession})
	if err != nil {
		t.Fatal(err)
	}
	facts, err := a.Facts(t.Context(), node.FactsQuery{SessionID: msgsSession})
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, fmt.Sprintf("%+v", work), fmt.Sprintf("%+v %+v %+v", facts, facts.Prompt, facts.Words))
	got = append(got, everythingSaid(t, a)...)
	mu.Lock()
	defer mu.Unlock()
	for _, q := range statements {
		if !ran[q] {
			t.Errorf("a statement no read ran: %q", q)
		}
	}
	for q := range ran {
		if !slices.Contains(statements, q) {
			t.Errorf("ran a statement of no read's: %q", q)
		}
	}
	planted := regexp.MustCompile(`PLANTED-(?:account|account_state|control_account|credential|session_share|kv|env_secret|session|message|part)\b|PLANTED-"`)
	if s := strings.Join(got, "\n"); planted.MatchString(s) {
		t.Errorf("a planted secret came back:\n%s", s)
	}
}

// db opens another connection to the database at path, standing in for
// OpenCode's server.
func db(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

// OpenCode 1's database, or an unknown shape, fails the read with a clear
// error; a missing database is not a failure.
func TestReadOfAnotherShape(t *testing.T) {
	v1, _ := fixtureDB(t, "forbidden-2.1.0.sql")
	if _, err := (reader{path: v1}).read(t.Context(), nil); !errors.Is(err, ErrNotV2) || !strings.Contains(err.Error(), "no session_v2") {
		t.Errorf("OpenCode 1's: %v, want ErrNotV2", err)
	}
	short, db := fixtureDB(t, "schema-2.1.0.sql")
	if _, err := db.Exec("ALTER TABLE session_v2 DROP COLUMN idle_outcome"); err != nil {
		t.Fatal(err)
	}
	if _, err := (reader{path: short}).read(t.Context(), nil); !errors.Is(err, ErrNotV2) || !strings.Contains(err.Error(), "idle_outcome") {
		t.Errorf("one without a column: %v, want ErrNotV2 naming it", err)
	}
	if _, err := (reader{path: filepath.Join(t.TempDir(), "opencode.db")}).read(t.Context(), nil); !errors.Is(err, ErrNoDatabase) {
		t.Errorf("a missing one: %v, want ErrNoDatabase", err)
	}
}

// Reads during OpenCode's writes always see a whole session, never fail,
// and never block its checkpoints: afterwards a checkpoint takes the whole
// WAL, with no reader left in it.
func TestReadsUnderAWriter(t *testing.T) {
	path, db := openCodeDB(t)
	ctx, cancel := context.WithCancel(t.Context())
	var writes atomic.Int64
	done := make(chan error, 1)
	go func() {
		for i := int64(1); ctx.Err() == nil; i++ {
			if _, err := db.Exec("UPDATE session_v2 SET time_suspended = ?, time_idle = NULL WHERE id = 'ses_fakedone0002'", i); err != nil {
				done <- err
				return
			}
			if _, err := db.Exec("UPDATE session_v2 SET time_suspended = NULL, time_idle = ? WHERE id = 'ses_fakedone0002'", i); err != nil {
				done <- err
				return
			}
			writes.Add(1)
		}
		done <- nil
	}()
	for range 50 {
		got, err := reader{path: path}.read(t.Context(), []string{"ses_fakedone0002"})
		if err != nil {
			t.Fatalf("a read under the writer: %v", err)
		}
		if s := got.rows["ses_fakedone0002"]; s.Suspended.IsZero() == s.Idle.IsZero() {
			t.Fatalf("a read saw half a write: %+v", s)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if writes.Load() == 0 {
		t.Fatal("the writer never wrote")
	}
	var busy, logged, checkpointed int
	if err := db.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logged, &checkpointed); err != nil || busy != 0 {
		t.Errorf("checkpoint after the reads: busy %d, %d of %d pages, %v", busy, checkpointed, logged, err)
	}
}

// Message reads during OpenCode's writes always see whole messages, never
// fail, and block no checkpoint.
func TestTranscriptReadsUnderAWriter(t *testing.T) {
	path, db := messagesDB(t)
	a, _ := testAdapter(t, path, nil)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		for i := int64(1); ctx.Err() == nil; i++ {
			_, err := db.Exec(`UPDATE session_message SET time_updated = ?, data = json_set(data, '$.content[0].text', 'fake words ' || ?)
				WHERE session_id = 'ses_fakemsgs0011' AND seq = 22`, msgsBase+100000+i, i)
			if err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for range 30 {
		tr, err := a.Read(t.Context(), node.TranscriptQuery{SessionID: msgsSession, Limit: 3})
		if err != nil {
			t.Fatalf("a read under the writer: %v", err)
		}
		if len(tr.Records) != 3 || tr.Records[1].ID != "22.0" {
			t.Fatalf("a read saw half a write: %q", describeAll(tr.Records))
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var busy, logged, checkpointed int
	if err := db.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logged, &checkpointed); err != nil || busy != 0 {
		t.Errorf("checkpoint after the reads: busy %d, %d of %d pages, %v", busy, checkpointed, logged, err)
	}
}

// A database OpenCode holds locked fails the read as locked after the busy
// timeout, without retrying. An agent view's repeated reads log it once.
func TestALockedDatabaseGivesUp(t *testing.T) {
	path, db := openCodeDB(t)
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// In exclusive locking mode a connection keeps its lock after writing,
	// shutting every reader out.
	for _, q := range []string{"PRAGMA locking_mode=EXCLUSIVE", "UPDATE session_v2 SET time_updated = time_updated + 1"} {
		if _, err := conn.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	began := time.Now()
	_, err = reader{path: path, busy: 50 * time.Millisecond}.read(t.Context(), []string{"ses_fakeroot0001"})
	if !errors.Is(err, node.ErrLocked) || !strings.Contains(err.Error(), "SQLITE_BUSY") {
		t.Errorf("read of a locked database: %v, want it locked", err)
	}
	var logged bytes.Buffer
	a := New(Config{Database: path, Log: slog.New(slog.NewTextHandler(&logged, nil))})
	a.db.busy = 50 * time.Millisecond
	for range 2 {
		if _, err := a.Read(t.Context(), node.TranscriptQuery{SessionID: "ses_fakeroot0001"}); !errors.Is(err, node.ErrLocked) {
			t.Errorf("a transcript of a locked database: %v, want it locked", err)
		}
	}
	if _, err := a.Work(t.Context(), node.WorkQuery{SessionID: "ses_fakeroot0001"}); !errors.Is(err, node.ErrLocked) {
		t.Errorf("work of a locked database: %v, want it locked", err)
	}
	if _, err := a.Facts(t.Context(), node.FactsQuery{SessionID: "ses_fakeroot0001"}); !errors.Is(err, node.ErrLocked) {
		t.Errorf("facts of a locked database: %v, want it locked", err)
	}
	if n := strings.Count(logged.String(), "reads of its sessions fail until it frees"); n != 1 {
		t.Errorf("logged %d times, want once:\n%s", n, logged.String())
	}
	if waited := time.Since(began); waited > 5*time.Second {
		t.Errorf("waited %s", waited)
	}
}

// With no WAL (no OpenCode has the database open), a read creates no file
// beside the database.
func TestAReadMakesNoFileOfOpenCodes(t *testing.T) {
	path, db := openCodeDB(t)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before := names(t, filepath.Dir(path))
	if slices.Contains(before, "opencode.db-wal") {
		t.Fatalf("the log outlived OpenCode's connection: %v", before)
	}
	if _, err := (reader{path: path}).read(t.Context(), []string{"ses_fakeroot0001"}); err != nil {
		t.Fatal(err)
	}
	if after := names(t, filepath.Dir(path)); !slices.Equal(before, after) {
		t.Errorf("files %v became %v", before, after)
	}
}

// If OpenCode opens and writes the file during an immutable read, the read
// is redone as a normal one: it sees the write and leaves OpenCode's WAL
// alone.
func TestAReadAsOpenCodeOpensTheDatabase(t *testing.T) {
	path, db := openCodeDB(t)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	var opencode *sql.DB
	t.Cleanup(func() {
		if opencode != nil {
			opencode.Close()
		}
	})
	reads := 0
	r := reader{path: path, log: func(q string) {
		if q != querySessions {
			return
		}
		reads++
		if opencode != nil {
			return
		}
		var err error
		if opencode, err = sql.Open("sqlite", path+"?_pragma=journal_mode(wal)"); err != nil {
			t.Fatal(err)
		}
		if _, err := opencode.Exec("UPDATE session_v2 SET time_suspended = NULL, time_idle = 1792500300000, idle_outcome = 'succeeded' WHERE id = 'ses_fakeroot0001'"); err != nil {
			t.Fatal(err)
		}
	}}
	got, err := r.read(t.Context(), []string{"ses_fakeroot0001"})
	if err != nil {
		t.Fatal(err)
	}
	if reads != 2 || got.rows["ses_fakeroot0001"].Outcome != "succeeded" {
		t.Errorf("%d reads, the root %+v; want a second read, seeing the write", reads, got.rows["ses_fakeroot0001"])
	}
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// A model is providerID/id; one that doesn't decode is empty.
func TestModelOf(t *testing.T) {
	for raw, want := range map[string]string{
		`{"id":"fake-model","providerID":"opencode","variant":"x"}`: "opencode/fake-model",
		`{"id":"fake-model"}`:       "fake-model",
		`{"providerID":"opencode"}`: "",
		`not json`:                  "",
		``:                          "",
	} {
		if got := modelOf(raw); got != want {
			t.Errorf("modelOf(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestDBStampDetectsWALAndIdleWrites(t *testing.T) {
	path, conn := openCodeDB(t)
	r := reader{path: path}
	s1 := r.stamp()
	if !s1.valid || !s1.hasWAL {
		t.Fatalf("WAL stamp: %+v, want valid+hasWAL", s1)
	}
	if s1Again := r.stamp(); s1Again != s1 {
		t.Fatalf("unchanged WAL stamp changed")
	}
	if _, err := conn.Exec("UPDATE session_v2 SET title = 'changed-1' WHERE id = 'ses_fakedone0002'"); err != nil {
		t.Fatal(err)
	}
	s2 := r.stamp()
	if !s2.valid || s2 == s1 {
		t.Fatalf("stamp did not change after WAL write: s1=%+v s2=%+v", s1, s2)
	}
	// Checkpoint passively (WAL file remains, then next write reuses frames).
	if _, err := conn.Exec("PRAGMA wal_checkpoint(PASSIVE)"); err != nil {
		t.Fatal(err)
	}
	s3 := r.stamp()
	if !s3.valid || s3 == s2 {
		t.Fatalf("stamp did not change after passive checkpoint")
	}
	if _, err := conn.Exec("UPDATE session_v2 SET title = 'changed-2' WHERE id = 'ses_fakedone0002'"); err != nil {
		t.Fatal(err)
	}
	s4 := r.stamp()
	if !s4.valid || s4 == s3 {
		t.Fatalf("stamp did not change after post-checkpoint WAL write")
	}
	// Closing removes WAL; stamp transitions cleanly without creating files.
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	before := names(t, filepath.Dir(path))
	s5 := r.stamp()
	if !s5.valid || s5.hasWAL || s5 == s4 {
		t.Fatalf("idle stamp: %+v, want valid and !hasWAL", s5)
	}
	if after := names(t, filepath.Dir(path)); !slices.Equal(before, after) {
		t.Fatalf("stamp created files: %v -> %v", before, after)
	}
}
