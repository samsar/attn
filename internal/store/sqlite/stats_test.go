package sqlite

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

// tableNames returns db's tables.
func tableNames(t *testing.T, db *DB) []string {
	t.Helper()
	names, err := db.keys(t.Context(), "tables", `SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	return names
}

var statsTables = []string{"agent_days", "claude_totals", "rolled_days", "tokens", "transcript_reads", "usage_samples"}

// Migration 017 applies to a version 16 database, keeping the chief's
// errands, and migrating down removes only its own tables.
func TestMigrateToStats(t *testing.T) {
	d := openTest(t, upTo(t, 16))
	ctx := t.Context()
	if _, err := d.db.ExecContext(ctx, `INSERT INTO agents (id, host, created_at, kind, cwd, title, title_source, session_id, intent,
		waiting_on, note, intent_at, seen_through, attention_seq) VALUES ('a-000000000001', 'local', 0, 'interactive', '/p', 't', 'ai_title', 's-1',
		'active', '', '', 0, 0, 0);
		INSERT INTO errands (id, agent_id, why, card_version, through, model, state, started_at) VALUES
		('e-1', 'a-000000000001', 'turn', 1, 5, 'sonnet', 'done', 0)`); err != nil {
		t.Fatal(err)
	}
	db, err := d.reopen(t, upTo(t, 17), t0)
	if err != nil {
		t.Fatal(err)
	}
	if v := version(t, db); v != 17 {
		t.Fatalf("schema version %d, want 17", v)
	}
	tables := tableNames(t, db)
	for _, want := range append([]string{"errands"}, statsTables...) {
		if !slices.Contains(tables, want) {
			t.Errorf("no table %s after the migration: %v", want, tables)
		}
	}
	var kept int
	if err := db.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM errands`).Scan(&kept); err != nil || kept != 1 {
		t.Errorf("the errands after the migration: %d, %v; want the one kept", kept, err)
	}
	p, err := goose.NewProvider(goose.DialectSQLite3, db.db, upTo(t, 17))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 16); err != nil {
		t.Fatal(err)
	}
	tables = tableNames(t, db)
	for _, gone := range statsTables {
		if slices.Contains(tables, gone) {
			t.Errorf("down again, %s is still there", gone)
		}
	}
	if !slices.Contains(tables, "errands") {
		t.Error("down again, the errands went too")
	}
}

// A usage sample is stored once per window and fetch time; storing it
// again leaves it as it was.
func TestUsageSamples(t *testing.T) {
	db := openTest(t, upTo(t, latest(t))).DB
	ctx := t.Context()
	sample := func(window string, at time.Time, used float64) store.UsageSample {
		return store.UsageSample{
			Host: "local", Harness: "claude", ConfigDir: "/Users/test/.claude", Limit: "claude", Window: window, Minutes: 300,
			ReportedAt: at, UsedPercent: used, ResetsAt: at.Add(time.Hour),
		}
	}
	write := func(samples ...store.UsageSample) {
		t.Helper()
		err := db.Write(ctx, func(tx store.Tx) error {
			for _, s := range samples {
				if err := tx.PutUsageSample(s); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	first := sample("five_hour", t0, 10)
	write(first, sample("seven_day", t0, 40))
	write(sample("five_hour", t0, 99), sample("five_hour", t0.Add(10*time.Minute), 12))
	got, err := db.UsageSamples(ctx, t0, t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	used := make([]float64, 0, len(got))
	for _, s := range got {
		used = append(used, s.UsedPercent)
	}
	if want := []float64{10, 40, 12}; !slices.Equal(used, want) {
		t.Errorf("samples %v, want %v", used, want)
	}
	if got[0] != first {
		t.Errorf("a sample read back: %+v, want %+v", got[0], first)
	}
	if early, err := db.UsageSamples(ctx, t0.Add(time.Minute), t0.Add(time.Hour)); err != nil || len(early) != 1 {
		t.Errorf("samples from a minute on: %+v, %v; want the one after", early, err)
	}
}

// Samples are kept apart by host, harness, account, limit and window, and
// one whose harness gave no length or reset time reads back without it,
// failing nothing written with it.
func TestUsageSamplesOfAnyHarness(t *testing.T) {
	db := openTest(t, upTo(t, latest(t))).DB
	ctx := t.Context()
	claude := store.UsageSample{
		Host: "local", Harness: "claude", ConfigDir: "/c", Limit: "claude", Window: "five_hour", Minutes: 300, ReportedAt: t0, UsedPercent: 1, ResetsAt: t0.Add(time.Hour),
	}
	want := []store.UsageSample{claude}
	for i, change := range []func(*store.UsageSample){
		func(s *store.UsageSample) { s.Host = "box" },
		func(s *store.UsageSample) { s.Harness = "other" },
		func(s *store.UsageSample) { s.ConfigDir = "/d" },
		func(s *store.UsageSample) { s.Limit = "extra" },
		func(s *store.UsageSample) { s.Window = "primary" },
		func(s *store.UsageSample) { s.Window, s.Minutes = "of no length", 0 },
		func(s *store.UsageSample) { s.Window, s.ResetsAt = "of no reset", time.Time{} },
	} {
		s := claude
		s.UsedPercent = float64(i + 2)
		change(&s)
		want = append(want, s)
	}
	negative := claude
	negative.Window, negative.Minutes, negative.UsedPercent = "of a negative length", -5, 104.5
	err := db.Write(ctx, func(tx store.Tx) error {
		for _, s := range append(slices.Clone(want), negative) {
			if err := tx.PutUsageSample(s); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	negative.Minutes = 0
	want = append(want, negative)
	got, err := db.UsageSamples(ctx, t0, t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(got, func(a, b store.UsageSample) int { return cmp.Compare(a.UsedPercent, b.UsedPercent) })
	if !slices.Equal(got, want) {
		t.Errorf("samples read back:\n%+v\nwant\n%+v", got, want)
	}
}

// Migration 024 keeps every sample of Claude's windows with its values, now
// with its limit and length; migrating down puts back those the old table
// can hold, and no other harness's.
func TestMigrateToUsageLimits(t *testing.T) {
	d := openTest(t, upTo(t, 23))
	ctx := t.Context()
	if _, err := d.db.ExecContext(ctx, `INSERT INTO usage_samples VALUES
		('claude', '/c', 'five_hour', 1000, 12.5, 9000), ('claude', '/c', 'seven_day', 1000, 81, 90000),
		('claude', '/c', 'five_hour', 2000, 13, 9000), ('claude', '/d', 'five_hour', 1000, 0, 9000)`); err != nil {
		t.Fatal(err)
	}
	const old = `SELECT harness || ' ' || config_dir || ' ' || window || ' ' || reported_at || ' ' || used_percent || ' ' || resets_at
		FROM usage_samples ORDER BY config_dir, window, reported_at`
	before := column(t, d.DB, old)
	db, err := d.reopen(t, upTo(t, 24), t0)
	if err != nil {
		t.Fatal(err)
	}
	if after := column(t, db, old); version(t, db) != 24 || len(after) != 4 || !slices.Equal(after, before) {
		t.Errorf("version %d, samples %q; want 24 and %q", version(t, db), after, before)
	}
	added := column(t, db, `SELECT DISTINCT host || ' ' || limit_id || ' ' || window || ' ' || minutes FROM usage_samples ORDER BY window`)
	if want := []string{"local claude five_hour 300", "local claude seven_day 10080"}; !slices.Equal(added, want) {
		t.Errorf("what the samples gained: %q, want %q", added, want)
	}

	if _, err := db.db.ExecContext(ctx, `INSERT INTO usage_samples VALUES
		('local', 'other', '/c', 'other', 'five_hour', 300, 3000, 50, 9000), ('local', 'claude', '/c', 'extra', 'five_hour', 300, 3000, 50, 9000),
		('box', 'claude', '/c', 'claude', 'five_hour', 300, 3000, 50, 9000), ('local', 'claude', '/c', 'claude', 'monthly', NULL, 3000, 50, 9000),
		('local', 'claude', '/c', 'claude', 'seven_day', 10080, 3000, 50, NULL)`); err != nil {
		t.Fatal(err)
	}
	p, err := goose.NewProvider(goose.DialectSQLite3, db.db, upTo(t, 24))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 23); err != nil {
		t.Fatal(err)
	}
	if back := column(t, db, old); !slices.Equal(back, before) {
		t.Errorf("migrated down: %q, want %q", back, before)
	}
}

// A migration 024 that fails once it has dropped the old table leaves that
// table, and the version, as they were.
func TestMigrateToUsageLimitsFailing(t *testing.T) {
	d := openTest(t, upTo(t, 23))
	if _, err := d.db.ExecContext(t.Context(), `INSERT INTO usage_samples VALUES ('claude', '/c', 'five_hour', 1000, 12.5, 9000)`); err != nil {
		t.Fatal(err)
	}
	const name, dropped = "024_usage_limits.sql", "DROP TABLE usage_samples;\n"
	broken := upTo(t, 24)
	up := string(broken[name].Data)
	if !strings.Contains(up, dropped) {
		t.Fatalf("%s doesn't drop the old table where this test breaks it", name)
	}
	broken[name] = &fstest.MapFile{Data: []byte(strings.Replace(up, dropped, dropped+"INSERT INTO no_such_table VALUES (1);\n", 1))}
	if _, err := d.reopen(t, broken, t0); err == nil || !strings.Contains(err.Error(), "no_such_table") {
		t.Fatalf("the broken migration: %v", err)
	}
	db, err := d.reopen(t, upTo(t, 23), t0)
	if err != nil {
		t.Fatal(err)
	}
	if got := column(t, db, `SELECT window || ' ' || used_percent FROM usage_samples`); version(t, db) != 23 || !slices.Equal(got, []string{"five_hour 12.5"}) {
		t.Errorf("version %d, samples %q; want 23 and the one there was", version(t, db), got)
	}
	if slices.Contains(tableNames(t, db), "usage_samples_new") {
		t.Error("the failed migration left its new table")
	}
}

// column returns the text of a query's one column, row by row.
func column(t *testing.T, db *DB, query string) []string {
	t.Helper()
	rows, err := db.db.QueryContext(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// A file's tokens and the reader's position in it are stored in one write,
// so a failed write keeps neither. Tokens add up; dropping a conversation
// forgets its tokens, totals and positions, and no other's.
func TestTokens(t *testing.T) {
	db := openTest(t, upTo(t, latest(t))).DB
	ctx := t.Context()
	day := store.Tokens{SessionID: "s-1", Day: "2026-10-03", Model: "claude-opus-5-5", Responses: 2, Input: 3, CacheWrite: 5, CacheRead: 7, Output: 11}
	place := store.TranscriptRead{Path: "/t/s-1.jsonl", SessionID: "s-1", Device: 1, Inode: 1 << 40, Offset: 900, LastResponse: "msg_1", LastOutput: 11, SkippedLines: 1}
	total := store.ClaudeTotal{SessionID: "s-1", Process: 1000, CostUSD: 1.5, Input: 30, Output: 110, LinesAdded: 4, APIMS: 9, DurationMS: 99, ReadAt: t0}
	keep := func(tk store.Tokens, r store.TranscriptRead, c store.ClaudeTotal) error {
		return db.Write(ctx, func(tx store.Tx) error {
			if err := tx.AddTokens(tk); err != nil {
				return err
			}
			if err := tx.PutClaudeTotal(c); err != nil {
				return err
			}
			return tx.PutTranscriptRead(r)
		})
	}
	if err := keep(day, place, total); err != nil {
		t.Fatal(err)
	}
	place.Offset, total.CostUSD = 1200, 2.5
	if err := keep(day, place, total); err != nil {
		t.Fatal(err)
	}
	broken := place
	broken.Subagents, broken.Offset = true, 5000
	if err := db.Write(ctx, func(tx store.Tx) error {
		if err := tx.AddTokens(day); err != nil {
			return err
		}
		if err := tx.PutTranscriptRead(broken); err != nil {
			return err
		}
		return tx.PutUsageSample(store.UsageSample{UsedPercent: math.NaN()})
	}); err == nil {
		t.Fatal("a write with a bad sample worked")
	}
	other := store.Tokens{SessionID: "s-2", Day: "2026-10-04", Model: "claude-haiku-4-5", Subagents: true, Responses: 1, Output: 1}
	if err := keep(other, store.TranscriptRead{Path: "/t/s-2.jsonl", SessionID: "s-2"}, store.ClaudeTotal{SessionID: "s-2", Process: 1, ReadAt: t0}); err != nil {
		t.Fatal(err)
	}
	got, err := db.Tokens(ctx, "2026-10-03", "2026-10-04")
	if err != nil {
		t.Fatal(err)
	}
	want := day
	want.Responses, want.Input, want.CacheWrite, want.CacheRead, want.Output = 4, 6, 10, 14, 22
	if len(got) != 2 || got[0] != want || got[1] != other {
		t.Errorf("tokens %+v, want %+v and %+v", got, want, other)
	}
	reads, err := db.TranscriptReads(ctx)
	if err != nil || len(reads) != 2 || reads[0] != place {
		t.Errorf("places %+v, %v; want %+v first", reads, err, place)
	}
	if sessions, err := db.TokenSessions(ctx); err != nil || !slices.Equal(sessions, []string{"s-1", "s-2"}) {
		t.Errorf("sessions with tokens %v, %v; want s-1 and s-2", sessions, err)
	}
	totals, err := db.ClaudeTotals(ctx, []string{"s-1"})
	if want := total; err != nil || len(totals) != 1 || totals[0] != want {
		t.Errorf("totals %+v, %v; want %+v", totals, err, want)
	}
	if err := db.Write(ctx, func(tx store.Tx) error { return tx.DropTokens("s-1") }); err != nil {
		t.Fatal(err)
	}
	got, _ = db.Tokens(ctx, "2026-10-01", "2026-10-31")
	reads, _ = db.TranscriptReads(ctx)
	totals, _ = db.ClaudeTotals(ctx, []string{"s-1", "s-2"})
	if len(got) != 1 || len(reads) != 1 || len(totals) != 1 || got[0].SessionID != "s-2" {
		t.Errorf("after dropping s-1: tokens %+v, places %+v, totals %+v; want s-2's alone", got, reads, totals)
	}
	if err := db.Write(ctx, func(tx store.Tx) error { return tx.DropTranscriptRead("/t/s-2.jsonl") }); err != nil {
		t.Fatal(err)
	}
	if reads, _ = db.TranscriptReads(ctx); len(reads) != 0 {
		t.Errorf("places after dropping the last: %+v", reads)
	}
	if sessions, err := db.TokenSessions(ctx); err != nil || !slices.Equal(sessions, []string{"s-2"}) {
		t.Errorf("sessions with tokens after the drops %v, %v; want s-2's, its file gone", sessions, err)
	}
}

// ClaudeTotals accepts any number of conversations, beyond SQLite's limit
// on statement parameters.
func TestClaudeTotalsOfManyConversations(t *testing.T) {
	db := openTest(t, upTo(t, latest(t))).DB
	ctx := t.Context()
	var sessions []string
	err := db.Write(ctx, func(tx store.Tx) error {
		for i := range 1200 {
			s := fmt.Sprintf("s-%04d", i)
			sessions = append(sessions, s)
			if err := tx.PutClaudeTotal(store.ClaudeTotal{SessionID: s, Process: 1, ReadAt: t0}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := db.ClaudeTotals(ctx, sessions); err != nil || len(got) != len(sessions) {
		t.Errorf("%d totals, %v; want %d", len(got), err, len(sessions))
	}
}

// A rolled-up day keeps its numbers and is marked; rolled up again, it
// keeps only the new ones. A number for another day is refused.
func TestRollUp(t *testing.T) {
	db := openTest(t, upTo(t, latest(t))).DB
	ctx := t.Context()
	rows := []store.AgentDay{
		{Day: "2026-10-02", AgentID: "a-1", Metric: "running_s", Value: 60},
		{Day: "2026-10-02", AgentID: "a-2", Metric: "waits", Value: 2},
	}
	if err := db.RollUp(ctx, "2026-10-02", rows, t0); err != nil {
		t.Fatal(err)
	}
	if err := db.RollUp(ctx, "2026-10-01", nil, t0); err != nil {
		t.Fatal(err)
	}
	if err := db.RollUp(ctx, "2026-10-02", rows[:1], t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, err := db.AgentDays(ctx, "2026-10-01", "2026-10-02")
	if err != nil || !slices.Equal(got, rows[:1]) {
		t.Errorf("days %+v, %v; want %+v", got, err, rows[:1])
	}
	if days, err := db.RolledDays(ctx, "2026-10-01", "2026-10-03"); err != nil || !slices.Equal(days, []string{"2026-10-01", "2026-10-02"}) {
		t.Errorf("rolled days %v, %v", days, err)
	}
	if err := db.RollUp(ctx, "2026-10-03", rows, t0); err == nil {
		t.Error("a day rolled up with another day's numbers")
	}
	if days, _ := db.RolledDays(ctx, "2026-10-03", "2026-10-03"); len(days) != 0 {
		t.Errorf("a roll-up that failed marked its day: %v", days)
	}
}

// Prune keeps the daily tables 400 days, enough to compare this month
// with the same month last year.
func TestPruneKeepsStats400Days(t *testing.T) {
	db := openTest(t, upTo(t, latest(t))).DB
	ctx := t.Context()
	now := t0
	old, kept := now.Add(-401*24*time.Hour), now.Add(-399*24*time.Hour)
	err := db.Write(ctx, func(tx store.Tx) error {
		for _, at := range []time.Time{old, kept} {
			day := at.Format(time.DateOnly)
			if err := tx.AddTokens(store.Tokens{SessionID: "s-" + day, Day: day, Model: "m"}); err != nil {
				return err
			}
			if err := tx.PutClaudeTotal(store.ClaudeTotal{SessionID: "s-" + day, Process: 1, ReadAt: at}); err != nil {
				return err
			}
			if err := tx.PutUsageSample(store.UsageSample{Window: "five_hour", ReportedAt: at, ResetsAt: at}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{old, kept} {
		day := at.Format(time.DateOnly)
		if err := db.RollUp(ctx, day, []store.AgentDay{{Day: day, AgentID: "a-1", Metric: "turns", Value: 1}}, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Prune(ctx, now, ""); err != nil {
		t.Fatal(err)
	}
	from, to := old.Format(time.DateOnly), now.Format(time.DateOnly)
	days, _ := db.AgentDays(ctx, from, to)
	rolled, _ := db.RolledDays(ctx, from, to)
	tokens, _ := db.Tokens(ctx, from, to)
	totals, _ := db.ClaudeTotals(ctx, []string{"s-" + from, "s-" + kept.Format(time.DateOnly)})
	samples, _ := db.UsageSamples(ctx, old.Add(-time.Hour), now)
	if len(days) != 1 || len(rolled) != 1 || len(tokens) != 1 || len(totals) != 1 || len(samples) != 1 {
		t.Errorf("after the prune: %d numbers, %d days, %d tokens, %d totals, %d samples; want 1 of each, the 399-day-old",
			len(days), len(rolled), len(tokens), len(totals), len(samples))
	}
	if len(tokens) == 1 && tokens[0].Day != kept.Format(time.DateOnly) {
		t.Errorf("the prune kept %s's tokens", tokens[0].Day)
	}
}

// The errands the stats count are those begun in [from, to), oldest first,
// with the fields each wrote and left as the user's.
func TestErrandsBegun(t *testing.T) {
	db := openTest(t, upTo(t, latest(t))).DB
	ctx := t.Context()
	putAgent(t, db, agent("a-000000000001"))
	if _, err := db.db.ExecContext(ctx, `INSERT INTO errands (id, agent_id, why, tripwire, card_version, through, model, state,
		tokens_in, tokens_out, tokens_cached, cost_usd, wrote, yours, verdict, started_at) VALUES
		('e-1', 'a-000000000001', 'tripwire', 'repeated_failure', 1, 5, 'sonnet', 'done', 900, 80, 4000, 0.0125, '["stands","next_step"]', '["goal"]', 'watch', ?),
		('e-0', 'a-000000000001', 'turn', '', 1, 3, 'sonnet', 'stale', 0, 0, 0, 0, '[]', '[]', '', ?),
		('e-2', 'a-000000000001', 'turn', '', 2, 9, 'sonnet', 'failed', 0, 0, 0, 0, '[]', '[]', '', ?)`,
		ms(t0.Add(time.Minute)), ms(t0), ms(t0.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	got, err := db.ErrandsBegun(ctx, t0, t0.Add(time.Hour))
	if err != nil || len(got) != 2 || got[0].ID != "e-0" || got[1].ID != "e-1" {
		t.Fatalf("errands %+v, %v; want e-0 and e-1, the oldest first", got, err)
	}
	e := got[1]
	if e.Agent != "a-000000000001" || e.Why != model.ErrandTripwire || e.State != model.ErrandDone || e.TokensIn != 900 ||
		e.TokensOut != 80 || e.TokensCached != 4000 || e.CostUSD != 0.0125 || !slices.Equal(e.Wrote, []string{model.FieldStands, model.FieldNextStep}) ||
		!slices.Equal(e.Yours, []string{model.FieldGoal}) || e.Verdict != model.VerdictWatch || !e.StartedAt.Equal(t0.Add(time.Minute)) {
		t.Errorf("errand %+v", e)
	}
}

// The token reader reads the conversations of agents on the host asked
// for, with their agents' harnesses and folders; every conversation's
// agent is found by its session.
func TestTokenConversations(t *testing.T) {
	db := openTest(t, upTo(t, latest(t))).DB
	ctx := t.Context()
	here, there := agent("a-000000000001"), agent("a-000000000002")
	there.Host = "box"
	putAgent(t, db, here)
	putAgent(t, db, there)
	if err := db.Write(ctx, func(tx store.Tx) error {
		for _, c := range []struct{ session, agent string }{{"s-1", here.ID}, {"s-2", here.ID}, {"s-3", there.ID}} {
			if err := tx.PutConversation(c.session, c.agent, t0); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got, err := db.TokenConversations(ctx, model.HostLocal)
	want := []store.TokenConversation{{SessionID: "s-1", AgentID: here.ID, Harness: "claude", Cwd: here.Cwd}, {SessionID: "s-2", AgentID: here.ID, Harness: "claude", Cwd: here.Cwd}}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("conversations %+v, %v; want %+v", got, err, want)
	}
	owners, err := db.ConversationAgents(ctx)
	if err != nil || len(owners) != 3 || owners["s-3"] != there.ID {
		t.Errorf("owners %v, %v", owners, err)
	}
}

// EventsSince returns every agent's events from a time, oldest first.
func TestEventsSince(t *testing.T) {
	db := openTest(t, upTo(t, latest(t))).DB
	ctx := t.Context()
	putAgent(t, db, agent("a-000000000001"))
	if err := db.Write(ctx, func(tx store.Tx) error {
		for i := range 3 {
			if _, err := tx.Append(store.Event{At: t0.Add(time.Duration(i) * time.Hour), Source: store.SourcePoll, Type: store.EventActivity,
				AgentID: "a-000000000001", Payload: []byte(`{}`)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got, err := db.EventsSince(ctx, t0.Add(time.Hour))
	if err != nil || len(got) != 2 || !got[0].At.Equal(t0.Add(time.Hour)) || got[0].Seq >= got[1].Seq {
		t.Errorf("events since %+v, %v", got, err)
	}
}
