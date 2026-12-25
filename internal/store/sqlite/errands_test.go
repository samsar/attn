package sqlite

import (
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/migrations"
)

// errand returns a running errand of agent's, begun at started.
func errand(id, agent string, started time.Time) model.Errand {
	return model.Errand{
		ID: id, Agent: agent, Kind: model.ErrandCard, Why: model.ErrandAfterTurn, Version: 3, Through: 42, Model: "sonnet",
		State: model.ErrandRunning, StartedAt: started,
	}
}

// Migration 16 rebuilds card_fields so its CHECK accepts health, keeping
// every row, and adds errands; migrating down removes the health lines
// and the writes only they made, freeing the next write's version.
func TestMigrateToErrands(t *testing.T) {
	d := openTest(t, upTo(t, 15))
	ctx := t.Context()
	if _, err := d.db.ExecContext(ctx, `INSERT INTO agents VALUES
		('a-000000000001', 'local', 0, 'interactive', '/p', 't', 'ai_title', 's-1', 'active', '', '', NULL, 0, 3, 5, 0, '', '', '', 1, 2, 9, 'claude');
		INSERT INTO card_fields VALUES
			('a-000000000001', 'goal', 'ship it', 'you', 100, 1),
			('a-000000000001', 'stands', 'tests pass', 'chief', 200, 2),
			('a-000000000001', 'decisions', '["sqlite"]', 'you', 300, 2);
		INSERT INTO card_versions VALUES
			('a-000000000001', 1, 'you', 100, '["goal"]'),
			('a-000000000001', 2, 'chief', 200, '["stands","decisions"]')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.db.ExecContext(ctx, `INSERT INTO card_fields VALUES ('a-000000000001', 'health', '{}', 'chief', 1, 1)`); err == nil {
		t.Fatal("version 15 took a health line")
	}
	db, err := d.reopen(t, upTo(t, 16), t0)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := db.CardFields(ctx, "a-000000000001")
	if err != nil || len(fields) != 3 {
		t.Fatalf("the card after the migration: %+v, %v; want its 3 fields", fields, err)
	}
	if a, err := db.Agent(ctx, "a-000000000001"); err != nil || a.Card.Goal != "ship it" || a.Card.Version != 2 {
		t.Errorf("the agent after the migration: %+v, %v", a.Card, err)
	}
	health := store.CardField{Name: model.FieldHealth, Value: `{"verdict":"stuck","why":"looping"}`, By: model.AuthorChief, At: t0, Version: 3}
	err = db.Write(ctx, func(tx store.Tx) error {
		return errors.Join(tx.PutCardField("a-000000000001", health),
			tx.PutCardVersion(store.CardVersion{AgentID: "a-000000000001", Version: 3, By: model.AuthorChief, At: t0, Fields: []string{model.FieldHealth}}))
	})
	if err == nil {
		// Version 16's errands, as its code wrote them.
		_, err = db.db.ExecContext(ctx, `INSERT INTO errands (id, agent_id, why, card_version, through, model, state, started_at)
			VALUES ('e-000000000001', 'a-000000000001', 'turn', 3, 42, 'sonnet', 'running', ?)`, ms(t0))
	}
	if err != nil {
		t.Fatalf("a health line and an errand at 16: %v", err)
	}
	if got, err := db.CardFieldsNamed(ctx, model.FieldHealth); err != nil || got["a-000000000001"] != health {
		t.Errorf("the health lines: %+v, %v", got, err)
	}
	if backups, err := filepath.Glob(filepath.Join(d.dir, "backups", "attn-*-before-v16.db")); err != nil || len(backups) != 1 {
		t.Errorf("backups %v, %v; want one copy before v16", backups, err)
	}

	p, err := goose.NewProvider(goose.DialectSQLite3, db.db, upTo(t, 16))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 15); err != nil {
		t.Fatal(err)
	}
	fields, err = db.CardFields(ctx, "a-000000000001")
	if err != nil || len(fields) != 3 || slices.ContainsFunc(fields, func(f store.CardField) bool { return f.Name == model.FieldHealth }) {
		t.Errorf("the card down again: %+v, %v; want its 3 fields, no health line", fields, err)
	}
	if v, err := db.CardVersions(ctx, "a-000000000001", 10); err != nil || len(v) != 2 || v[0].Version != 2 {
		t.Errorf("the card's versions down again: %+v, %v; want 2 and 1", v, err)
	}
	var n int
	if err := db.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE name = 'errands'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("errands down again: %d tables, %v", n, err)
	}
}

func TestErrandsRoundTrip(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	putAgent(t, db, agent("a-000000000001"))
	putAgent(t, db, agent("a-000000000002"))
	first := errand("e-000000000001", "a-000000000001", t0)
	second := errand("e-000000000002", "a-000000000002", t0.Add(time.Minute))
	third := errand("e-000000000003", "a-000000000001", t0.Add(2*time.Minute))
	third.Why, third.Tripwire = model.ErrandTripwire, model.TripRepeatedFailure
	if err := db.Write(ctx, func(tx store.Tx) error {
		return errors.Join(tx.PutErrand(first), tx.PutErrand(second), tx.PutErrand(third))
	}); err != nil {
		t.Fatal(err)
	}
	done := first
	done.State, done.TokensIn, done.TokensOut, done.TokensCached, done.CostUSD, done.Turns = model.ErrandDone, 9000, 800, 12000, 0.04, 2
	done.Wrote, done.Yours, done.Scrubbed, done.Verdict, done.EndedAt = []string{"stands", "health"}, []string{"needs"}, 2, model.VerdictFine, t0.Add(20*time.Second)
	// What it read and why it ran come from its first write.
	done.Why, done.Through = model.ErrandOpened, 99
	if err := db.Write(ctx, func(tx store.Tx) error { return tx.PutErrand(done) }); err != nil {
		t.Fatal(err)
	}
	done.Why, done.Through = model.ErrandAfterTurn, 42

	page, err := db.Errands(ctx, "", time.Time{}, 2)
	if err != nil || len(page) != 2 || page[0].ID != third.ID || page[1].ID != second.ID {
		t.Fatalf("the newest page: %+v, %v", page, err)
	}
	older, err := db.Errands(ctx, page[1].ID, time.Time{}, 2)
	if err != nil || len(older) != 1 || !equalErrand(older[0], done) {
		t.Errorf("the page before %s: %+v, %v; want %+v", page[1].ID, older, err, done)
	}
	if since, err := db.Errands(ctx, "", t0.Add(time.Minute), 10); err != nil || len(since) != 2 {
		t.Errorf("since the second: %+v, %v", since, err)
	}
	if _, err := db.Errands(ctx, "e-00000000000f", time.Time{}, 2); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a page before an errand the store doesn't keep: %v", err)
	}
	last, err := db.LastErrands(ctx)
	if err != nil || len(last) != 2 || last[0].ID != third.ID || last[1].ID != second.ID {
		t.Errorf("each agent's last: %+v, %v", last, err)
	}
	running, err := db.RunningErrands(ctx)
	if err != nil || len(running) != 2 || running[0].ID != second.ID {
		t.Errorf("running: %+v, %v", running, err)
	}
	day, err := db.ErrandsSince(ctx, t0)
	if err != nil || day != (model.ErrandsDay{Count: 3, TokensIn: 9000, TokensOut: 800, TokensCached: 12000, CostUSD: 0.04}) {
		t.Errorf("since t0: %+v, %v", day, err)
	}
	if day, err := db.ErrandsSince(ctx, t0.Add(time.Hour)); err != nil || day != (model.ErrandsDay{}) {
		t.Errorf("since an hour on: %+v, %v", day, err)
	}
}

// A refused errand is kept, and isn't among the day's.
func TestErrandRefused(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	putAgent(t, db, agent("a-000000000001"))
	refused := errand("e-000000000001", "a-000000000001", t0)
	refused.State, refused.Model, refused.Detail = model.ErrandSkipped, "", "codex is signed out: codex login signs in"
	if err := db.Write(ctx, func(tx store.Tx) error { return tx.PutErrand(refused) }); err != nil {
		t.Fatal(err)
	}
	if got, err := db.Errands(ctx, "", time.Time{}, 10); err != nil || len(got) != 1 || !got[0].Unsent() || got[0].Detail != refused.Detail {
		t.Errorf("kept: %+v, %v; want %+v", got, err, refused)
	}
	if day, err := db.ErrandsSince(ctx, t0); err != nil || day != (model.ErrandsDay{}) {
		t.Errorf("the day: %+v, %v; want none", day, err)
	}
	// One stopped as it ran on a model is counted.
	stopped := errand("e-000000000002", "a-000000000001", t0)
	stopped.State, stopped.Detail = model.ErrandSkipped, "chief: off stopped it"
	if err := db.Write(ctx, func(tx store.Tx) error { return tx.PutErrand(stopped) }); err != nil {
		t.Fatal(err)
	}
	if day, err := db.ErrandsSince(ctx, t0); err != nil || day.Count != 1 {
		t.Errorf("the day with one stopped: %+v, %v; want it counted", day, err)
	}
}

// equalErrand reports whether a and b match, comparing their times as
// times.
func equalErrand(a, b model.Errand) bool {
	same := a.StartedAt.Equal(b.StartedAt) && a.EndedAt.Equal(b.EndedAt)
	a.StartedAt, b.StartedAt, a.EndedAt, b.EndedAt = time.Time{}, time.Time{}, time.Time{}, time.Time{}
	return same && reflect.DeepEqual(a, b)
}

// Errands go once begun over 30 days ago; a merge moves an agent's errands
// to the agent it merges into.
func TestErrandsPrunedAndMerged(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	now := t0.Add(60 * 24 * time.Hour)
	putAgent(t, db, agent("a-000000000001"))
	putAgent(t, db, agent("a-000000000002"))
	if err := db.Write(ctx, func(tx store.Tx) error {
		return errors.Join(tx.PutErrand(errand("e-000000000001", "a-000000000001", now.Add(-31*24*time.Hour))),
			tx.PutErrand(errand("e-000000000002", "a-000000000002", now.Add(-29*24*time.Hour))))
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Prune(ctx, now, chiefsHome); err != nil {
		t.Fatal(err)
	}
	kept, err := db.Errands(ctx, "", time.Time{}, 10)
	if err != nil || len(kept) != 1 || kept[0].ID != "e-000000000002" {
		t.Fatalf("after pruning: %+v, %v", kept, err)
	}
	if err := db.Write(ctx, func(tx store.Tx) error { return tx.MergeAgent("a-000000000002", "a-000000000001") }); err != nil {
		t.Fatal(err)
	}
	if kept, err := db.Errands(ctx, "", time.Time{}, 10); err != nil || len(kept) != 1 || kept[0].Agent != "a-000000000001" {
		t.Errorf("after the merge: %+v, %v", kept, err)
	}
}
