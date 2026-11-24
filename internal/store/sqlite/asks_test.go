package sqlite

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/migrations"
)

// asksVersion is the migration that adds the asks table.
const asksVersion = 21

// The migration adds the asks table to a database at the version before,
// and migrating down removes it alone.
func TestMigrateToAsks(t *testing.T) {
	d := openTest(t, upTo(t, asksVersion-1))
	putAgent(t, d.DB, agent("a-000000000001"))
	db, err := d.reopen(t, upTo(t, asksVersion), t0)
	if err != nil {
		t.Fatal(err)
	}
	if tables := tableNames(t, db); !slices.Contains(tables, "asks") || !slices.Contains(tables, "agents") {
		t.Fatalf("tables after the migration: %v", tables)
	}
	if at, err := db.Asked(t.Context(), "star"); err != nil || !at.IsZero() {
		t.Errorf("an ask after the migration: %v, %v", at, err)
	}
	p, err := goose.NewProvider(goose.DialectSQLite3, db.db, upTo(t, asksVersion))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(t.Context(), asksVersion-1); err != nil {
		t.Fatal(err)
	}
	if tables := tableNames(t, db); slices.Contains(tables, "asks") || !slices.Contains(tables, "agents") {
		t.Errorf("tables down again: %v", tables)
	}
}

// An ask is made once: a second mark keeps the first time.
func TestMarkAsked(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	if at, err := db.Asked(ctx, "star"); err != nil || !at.IsZero() {
		t.Fatalf("before any: %v, %v", at, err)
	}
	if at, err := db.MarkAsked(ctx, "star", t0); err != nil || !at.Equal(t0) {
		t.Fatalf("the first mark: %v, %v", at, err)
	}
	if at, err := db.MarkAsked(ctx, "star", t0.Add(time.Hour)); err != nil || !at.Equal(t0) {
		t.Errorf("a second mark: %v, %v; want the first time", at, err)
	}
	if at, err := db.Asked(ctx, "star"); err != nil || !at.Equal(t0) {
		t.Errorf("asked: %v, %v", at, err)
	}
	if at, err := db.Asked(ctx, "another"); err != nil || !at.IsZero() {
		t.Errorf("another ask: %v, %v", at, err)
	}
}

// The count is every agent but the chief's desks, by their hosted runs in
// its home, up to the number asked for, through hosted_agent.
func TestCountAgents(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	const chief = "/Users/test/.attn/chief"
	hosted := func(run, id, dir string) store.Hosted {
		return store.Hosted{RunID: run, AgentID: id, Harness: "claude", Dir: dir, State: store.HostedEnded, CreatedAt: t0, EndedAt: t0}
	}
	err := db.Write(ctx, func(tx store.Tx) error {
		errs := make([]error, 0, 9)
		for i := range 4 {
			errs = append(errs, tx.PutAgent(agent(fmt.Sprintf("a-00000000000%d", i+1))))
		}
		// Two desks, and an agent attn hosted elsewhere, which counts.
		errs = append(errs, tx.PutAgent(agent("a-0000000000c1")), tx.PutAgent(agent("a-0000000000c2")),
			tx.PutHosted(hosted("r-0000000000c1", "a-0000000000c1", chief)), tx.PutHosted(hosted("r-0000000000c2", "a-0000000000c2", chief)),
			tx.PutHosted(hosted("r-000000000001", "a-000000000001", "/Users/test/p")))
		return errors.Join(errs...)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		dir        string
		most, want int
	}{
		{chief, 5, 4},
		{chief, 3, 3},
		{"", 10, 6},
	} {
		if n, err := db.CountAgents(ctx, tt.dir, tt.most); err != nil || n != tt.want {
			t.Errorf("CountAgents(%q, %d) = %d, %v; want %d", tt.dir, tt.most, n, err, tt.want)
		}
	}
	if plan := queryPlan(t, db, countAgents, chief, 5); !strings.Contains(plan, "hosted_agent") {
		t.Errorf("the count's plan doesn't use hosted_agent:\n%s", plan)
	}
}
