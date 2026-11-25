package sqlite

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/migrations"
)

// proposalsVersion is the migration that adds the proposals table.
const proposalsVersion = 22

// The migration adds the proposals table to a database at the version
// before, and migrating down removes it alone.
func TestMigrateToProposals(t *testing.T) {
	d := openTest(t, upTo(t, proposalsVersion-1))
	putAgent(t, d.DB, agent("a-000000000001"))
	db, err := d.reopen(t, upTo(t, proposalsVersion), t0)
	if err != nil {
		t.Fatal(err)
	}
	if tables := tableNames(t, db); !slices.Contains(tables, "proposals") || !slices.Contains(tables, "agents") {
		t.Fatalf("tables after the migration: %v", tables)
	}
	if open, err := db.OpenProposals(t.Context()); err != nil || len(open) != 0 {
		t.Errorf("open proposals after the migration: %v, %v", open, err)
	}
	p, err := goose.NewProvider(goose.DialectSQLite3, db.db, upTo(t, proposalsVersion))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(t.Context(), proposalsVersion-1); err != nil {
		t.Fatal(err)
	}
	if tables := tableNames(t, db); slices.Contains(tables, "proposals") || !slices.Contains(tables, "agents") {
		t.Errorf("tables down again: %v", tables)
	}
}

// proposal is an open field proposal on agent made at at.
func proposal(id, agentID string, at time.Time) store.Proposal {
	return store.Proposal{
		ID: id, AgentID: agentID, Kind: model.ProposalField, Target: model.FieldTitle, Payload: `{"text":"a new title"}`,
		Hash: "hash-" + id, Why: "it reads better", Evidence: []int64{3, 7}, By: model.AuthorChief, Ref: "session#prompt",
		CardVersion: 4, Against: "field:title@2", State: model.ProposalOpen, Scrubbed: 1, MadeAt: at, ExpiresAt: at.Add(24 * time.Hour),
	}
}

func putProposals(t *testing.T, db *DB, ps ...store.Proposal) {
	t.Helper()
	err := db.Write(t.Context(), func(tx store.Tx) error {
		for _, p := range ps {
			if err := tx.PutProposal(p); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Each kind round-trips; a later write changes where it stands alone.
func TestProposalRoundTrip(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	putAgent(t, db, agent("a-000000000001"))
	field := proposal("p-000000000001", "a-000000000001", t0)
	status := proposal("p-000000000002", "a-000000000001", t0.Add(time.Second))
	status.Kind, status.Target, status.Payload, status.Evidence = model.ProposalStatus, "", `{"action":"done"}`, nil
	putProposals(t, db, field, status)
	ctx := t.Context()
	for _, want := range []store.Proposal{field, status} {
		got, err := db.Proposal(ctx, want.ID)
		if want.Evidence == nil {
			want.Evidence = []int64{}
		}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("proposal %s:\n%+v, %v\nwant %+v", want.ID, got, err, want)
		}
	}
	ended := field
	ended.State, ended.Detail, ended.EndedAt, ended.Why = model.ProposalSuperseded, "another took its place", t0.Add(time.Minute), "changed"
	ended.SupersededBy = "p-000000000003"
	putProposals(t, db, ended)
	got, err := db.Proposal(ctx, field.ID)
	if err != nil || got.State != model.ProposalSuperseded || got.SupersededBy != "p-000000000003" || got.Why != field.Why ||
		!got.EndedAt.Equal(ended.EndedAt) {
		t.Errorf("after ending it: %+v, %v", got, err)
	}
	if _, err := db.Proposal(ctx, "p-000000000009"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("an unknown proposal: %v", err)
	}
	// An open row has no end, and an ended one has one.
	bad := proposal("p-000000000004", "a-000000000001", t0)
	bad.EndedAt = t0
	if err := db.Write(ctx, func(tx store.Tx) error { return tx.PutProposal(bad) }); err == nil {
		t.Error("an open proposal with an end was kept")
	}
}

// Open proposals load oldest first; a listing pages newest first by state
// and agent; the open index serves an agent's open ones.
func TestProposalList(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	putAgent(t, db, agent("a-000000000001"))
	putAgent(t, db, agent("a-000000000002"))
	a := proposal("p-00000000000a", "a-000000000001", t0)
	b := proposal("p-00000000000b", "a-000000000002", t0.Add(time.Second))
	c := proposal("p-00000000000c", "a-000000000001", t0.Add(2*time.Second))
	c.State, c.EndedAt = model.ProposalDeclined, t0.Add(time.Minute)
	putProposals(t, db, a, b, c)
	ctx := t.Context()
	ids := func(ps []store.Proposal, err error) []string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, 0, len(ps))
		for _, p := range ps {
			out = append(out, p.ID)
		}
		return out
	}
	for _, tt := range []struct {
		state, agent, before string
		limit                int
		want                 []string
	}{
		{model.ProposalsOpen, "", "", 50, []string{b.ID, a.ID}},
		{model.ProposalsEnded, "", "", 50, []string{c.ID}},
		{model.ProposalsAll, "", "", 50, []string{c.ID, b.ID, a.ID}},
		{model.ProposalsAll, "a-000000000001", "", 50, []string{c.ID, a.ID}},
		{model.ProposalsAll, "", "", 2, []string{c.ID, b.ID}},
		{model.ProposalsAll, "", b.ID, 2, []string{a.ID}},
	} {
		if got := ids(db.ProposalList(ctx, tt.state, tt.agent, tt.before, tt.limit)); !slices.Equal(got, tt.want) {
			t.Errorf("ProposalList(%q, %q, %q, %d) = %v; want %v", tt.state, tt.agent, tt.before, tt.limit, got, tt.want)
		}
	}
	if _, err := db.ProposalList(ctx, model.ProposalsAll, "", "p-000000000099", 2); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a page after an unknown proposal: %v", err)
	}
	if got := ids(db.OpenProposals(ctx)); !slices.Equal(got, []string{a.ID, b.ID}) {
		t.Errorf("OpenProposals = %v", got)
	}
	plan := queryPlan(t, db, `SELECT id FROM proposals WHERE state = 'open' AND agent_id = ?`, "a-000000000001")
	if !strings.Contains(plan, "proposals_open") {
		t.Errorf("an agent's open proposals don't use proposals_open:\n%s", plan)
	}
}

// What was declined is known by its hash within the days asked; the made
// count and the tallies by kind and state read when each was made.
func TestProposalCounts(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	putAgent(t, db, agent("a-000000000001"))
	declined := proposal("p-000000000001", "a-000000000001", t0)
	declined.State, declined.EndedAt = model.ProposalDeclined, t0.Add(time.Hour)
	expired := proposal("p-000000000002", "a-000000000001", t0.Add(time.Minute))
	expired.Hash, expired.State, expired.EndedAt = declined.Hash, model.ProposalExpired, t0.Add(2*time.Hour)
	status := proposal("p-000000000003", "a-000000000001", t0.Add(2*time.Minute))
	status.Kind = model.ProposalStatus
	putProposals(t, db, declined, expired, status)
	ctx := t.Context()
	for _, tt := range []struct {
		since time.Time
		want  time.Time
	}{
		{t0, t0.Add(time.Hour)},
		{t0.Add(time.Hour), t0.Add(time.Hour)},
		{t0.Add(time.Hour + time.Millisecond), time.Time{}},
	} {
		if at, err := db.Declined(ctx, declined.Hash, tt.since); err != nil || !at.Equal(tt.want) {
			t.Errorf("Declined since %v = %v, %v; want %v", tt.since, at, err, tt.want)
		}
	}
	if n, err := db.ProposalsMade(ctx, t0.Add(time.Minute)); err != nil || n != 2 {
		t.Errorf("made since: %d, %v; want 2", n, err)
	}
	plan := queryPlan(t, db, `SELECT MAX(ended_at) FROM proposals WHERE hash = ? AND ended_at >= ? AND state = 'declined'`, "h", 0)
	if !strings.Contains(plan, "proposals_hash") {
		t.Errorf("the declined lookup doesn't use proposals_hash:\n%s", plan)
	}
	tallies, err := db.ProposalTallies(ctx, t0, t0.Add(time.Hour))
	want := []store.ProposalTally{
		{Kind: model.ProposalField, ByState: map[model.ProposalState]int{model.ProposalDeclined: 1, model.ProposalExpired: 1}},
		{Kind: model.ProposalStatus, ByState: map[model.ProposalState]int{model.ProposalOpen: 1}},
	}
	if err != nil || !reflect.DeepEqual(tallies, want) {
		t.Errorf("tallies %+v, %v; want %+v", tallies, err, want)
	}
}

// The prune drops ended proposals 30 days old, keeping open ones whatever
// their age; a merge moves an agent's proposals with it.
func TestPruneAndMergeProposals(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	putAgent(t, db, agent("a-000000000001"))
	putAgent(t, db, agent("a-000000000002"))
	old := proposal("p-000000000001", "a-000000000001", t0)
	old.State, old.EndedAt = model.ProposalExpired, t0.Add(time.Hour)
	recent := proposal("p-000000000002", "a-000000000001", t0.Add(20*24*time.Hour))
	recent.State, recent.EndedAt = model.ProposalAccepted, recent.MadeAt.Add(time.Hour)
	open := proposal("p-000000000003", "a-000000000001", t0)
	putProposals(t, db, old, recent, open)
	ctx := t.Context()
	if err := db.Prune(ctx, t0.Add(31*24*time.Hour+time.Hour), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Proposal(ctx, old.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("an ended proposal 30 days old: %v", err)
	}
	for _, id := range []string{recent.ID, open.ID} {
		if _, err := db.Proposal(ctx, id); err != nil {
			t.Errorf("proposal %s after the prune: %v", id, err)
		}
	}
	if err := db.Write(ctx, func(tx store.Tx) error { return tx.MergeAgent("a-000000000001", "a-000000000002") }); err != nil {
		t.Fatal(err)
	}
	if p, err := db.Proposal(ctx, open.ID); err != nil || p.AgentID != "a-000000000002" {
		t.Errorf("after a merge: %+v, %v", p, err)
	}
}

// The desk's card writes are the chief's card events marked desk; events
// load by seq, a missing one left out.
func TestDeskCardWritesAndEventsAt(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	putAgent(t, db, agent("a-000000000001"))
	payload := func(desk bool) json.RawMessage {
		if desk {
			return json.RawMessage(`{"version":2,"fields":["stands"],"desk":true}`)
		}
		return json.RawMessage(`{"version":1,"fields":["stands"],"errand":"e-1"}`)
	}
	var seqs []int64
	err := db.Write(t.Context(), func(tx store.Tx) error {
		for i, e := range []store.Event{
			{At: t0, Source: store.SourceChief, Type: store.EventCard, Payload: payload(false)},
			{At: t0.Add(time.Minute), Source: store.SourceChief, Type: store.EventCard, Payload: payload(true)},
			{At: t0.Add(2 * time.Minute), Source: store.SourceChief, Type: store.EventCard, Payload: payload(true)},
			{At: t0.Add(3 * time.Minute), Source: store.SourceYou, Type: store.EventCard, Payload: payload(true)},
		} {
			e.AgentID, e.SessionID = "a-000000000001", "s"
			seq, err := tx.Append(e)
			if err != nil {
				return err
			}
			if i%2 == 0 {
				seqs = append(seqs, seq)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if n, err := db.DeskCardWrites(ctx, t0); err != nil || n != 2 {
		t.Errorf("the desk's writes: %d, %v; want 2", n, err)
	}
	if n, err := db.DeskCardWrites(ctx, t0.Add(2*time.Minute)); err != nil || n != 1 {
		t.Errorf("the desk's writes since the second: %d, %v; want 1", n, err)
	}
	events, err := db.EventsAt(ctx, append(seqs, 999))
	if err != nil || len(events) != 2 || events[0].Seq != seqs[0] || events[1].Seq != seqs[1] {
		t.Errorf("EventsAt(%v) = %+v, %v", seqs, events, err)
	}
	if events, err := db.EventsAt(ctx, nil); err != nil || len(events) != 0 {
		t.Errorf("EventsAt of none: %v, %v", events, err)
	}
}

// CardFieldsOf reads several agents' cards at once, leaving out an agent
// whose card holds nothing.
func TestCardFieldsOf(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	for _, id := range []string{"a-000000000001", "a-000000000002"} {
		putAgent(t, db, agent(id))
	}
	written := []store.CardField{
		{Name: model.FieldStands, Value: "tests pass", By: model.AuthorYou, At: t0, Version: 1},
		{Name: model.FieldTitle, Value: "fix the race", By: model.AuthorYou, At: t0, Version: 2},
	}
	err := db.Write(t.Context(), func(tx store.Tx) error {
		for _, f := range written {
			if err := tx.PutCardField("a-000000000001", f); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.CardFieldsOf(t.Context(), []string{"a-000000000001", "a-000000000002", "a-000000000003"})
	if err != nil {
		t.Fatal(err)
	}
	fields := got["a-000000000001"]
	slices.SortFunc(fields, func(x, y store.CardField) int { return strings.Compare(x.Name, y.Name) })
	if len(got) != 1 || !reflect.DeepEqual(fields, written) {
		t.Errorf("CardFieldsOf = %+v; want the first agent's %+v alone", got, written)
	}
	if got, err := db.CardFieldsOf(t.Context(), nil); err != nil || len(got) != 0 {
		t.Errorf("CardFieldsOf of none: %v, %v", got, err)
	}
}
