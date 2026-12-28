package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/samsar/attn/internal/store"
)

var _ store.Asks = (*DB)(nil)

// countAgents counts the agents outside a folder of hosted runs, stopping at
// a limit: a scan of agents' keys, each looked up in hosted_agent, which the
// limit ends early (TestCountAgents pins the plan).
const countAgents = `SELECT COUNT(*) FROM (SELECT 1 FROM agents a
	WHERE NOT EXISTS (SELECT 1 FROM hosted h WHERE h.agent_id = a.id AND h.dir = ?) LIMIT ?)`

// Asked returns when ask name was first made, zero if never.
func (d *DB) Asked(ctx context.Context, name string) (time.Time, error) {
	var at int64
	err := d.reader.QueryRowContext(ctx, `SELECT asked_at FROM asks WHERE name = ?`, name).Scan(&at)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return time.Time{}, nil
	case err != nil:
		return time.Time{}, fmt.Errorf("read the ask %s: %w", name, err)
	}
	return fromMS(at), nil
}

// MarkAsked records ask name as made at at, and returns when it was first
// made: an ask made already keeps its time, which the statement returns.
func (d *DB) MarkAsked(ctx context.Context, name string, at time.Time) (time.Time, error) {
	var first int64
	err := d.write(ctx, func(t txn) error {
		return t.tx.QueryRowContext(t.ctx, `INSERT INTO asks (name, asked_at) VALUES (?, ?)
			ON CONFLICT (name) DO UPDATE SET asked_at = asks.asked_at RETURNING asked_at`, name, ms(at)).Scan(&first)
	})
	if err != nil {
		return time.Time{}, fmt.Errorf("record the ask %s: %w", name, err)
	}
	return fromMS(first), nil
}

// CountAgents counts the agents attn keeps but those it hosted in dir, up to
// most. Merged agents are gone and none other is ever removed, so the count
// is every agent attn has known; the chief's desks keep their newest hosted
// run in its home whatever its age (Prune), so they stay left out.
func (d *DB) CountAgents(ctx context.Context, dir string, most int) (int, error) {
	var n int
	if err := d.reader.QueryRowContext(ctx, countAgents, dir, most).Scan(&n); err != nil {
		return 0, fmt.Errorf("count the agents: %w", err)
	}
	return n, nil
}
