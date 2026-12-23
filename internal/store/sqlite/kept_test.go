package sqlite

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/migrations"
)

// keptVersion is the migration that adds the kept_transcripts table.
const keptVersion = 23

// The migration adds the kept_transcripts table to a database at the version
// before, and migrating down removes it alone.
func TestMigrateToKeptTranscripts(t *testing.T) {
	d := openTest(t, upTo(t, keptVersion-1))
	putAgent(t, d.DB, agent("a-000000000001"))
	db, err := d.reopen(t, upTo(t, keptVersion), t0)
	if err != nil {
		t.Fatal(err)
	}
	if tables := tableNames(t, db); !slices.Contains(tables, "kept_transcripts") || !slices.Contains(tables, "agents") {
		t.Fatalf("tables after the migration: %v", tables)
	}
	if kept, err := db.Kept(t.Context()); err != nil || len(kept) != 0 {
		t.Errorf("kept after the migration: %v, %v", kept, err)
	}
	p, err := goose.NewProvider(goose.DialectSQLite3, db.db, upTo(t, keptVersion))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(t.Context(), keptVersion-1); err != nil {
		t.Fatal(err)
	}
	if tables := tableNames(t, db); slices.Contains(tables, "kept_transcripts") || !slices.Contains(tables, "agents") {
		t.Errorf("tables down again: %v", tables)
	}
}

// keptOf is a copy of session's transcript, agentID's, whose source changed
// at a time milliseconds would cut.
func keptOf(session, agentID string) store.KeptTranscript {
	return store.KeptTranscript{
		SessionID: session, AgentID: agentID, Dir: "-Users-test-app", Bytes: 4000, StoredBytes: 1000, SHA256: "abc",
		SourceTime: time.Unix(1_790_000_000, 123_456_789), KeptAt: t0,
	}
}

// A copy reads back as stored, its source's time to the nanosecond, and as it
// changes: Claude's gone, a resume put it back, copied afresh, forgotten.
func TestKeptTranscripts(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	a := agent("a-000000000001")
	first, second := keptOf("s-1", a.ID), keptOf("s-2", a.ID)
	write := func(fn func(store.Tx) error) {
		t.Helper()
		if err := db.Write(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}
	write(func(tx store.Tx) error {
		return errors.Join(tx.PutAgent(a), tx.PutKeptTranscript(second), tx.PutKeptTranscript(first))
	})
	same := func(got, want store.KeptTranscript) bool {
		return got.SourceTime.Equal(want.SourceTime) && got.KeptAt.Equal(want.KeptAt) && got.GoneAt.Equal(want.GoneAt) &&
			got.RestoredAt.Equal(want.RestoredAt) && reflect.DeepEqual(timeless(got), timeless(want))
	}
	got, err := db.Kept(ctx)
	if err != nil || len(got) != 2 || !same(got[0], first) || !same(got[1], second) {
		t.Fatalf("kept %+v, %v", got, err)
	}

	first.GoneAt, first.RestoredAt = t0.Add(time.Hour), t0.Add(2*time.Hour)
	first.Bytes, first.StoredBytes, first.SHA256, first.Dir = 5000, 1200, "def", "-Users-test-other"
	write(func(tx store.Tx) error { return errors.Join(tx.PutKeptTranscript(first), tx.DropKeptTranscript("s-2")) })
	if k, err := db.KeptOf(ctx, "s-1"); err != nil || !same(k, first) {
		t.Errorf("changed: %+v, %v; want %+v", k, err, first)
	}
	if _, err := db.KeptOf(ctx, "s-2"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the forgotten one: %v", err)
	}

	// A folder that isn't one name is refused: a restore writes under it.
	bad := keptOf("s-3", a.ID)
	bad.Dir = "../elsewhere"
	if err := db.Write(ctx, func(tx store.Tx) error { return tx.PutKeptTranscript(bad) }); err == nil {
		t.Error("a folder with a slash was kept")
	}
}

// timeless is k without its times, which compare by Equal.
func timeless(k store.KeptTranscript) store.KeptTranscript {
	k.SourceTime, k.KeptAt, k.GoneAt, k.RestoredAt = time.Time{}, time.Time{}, time.Time{}, time.Time{}
	return k
}
