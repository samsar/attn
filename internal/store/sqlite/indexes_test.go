package sqlite

import (
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/migrations"
)

func TestIndexesAndPragmas(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()

	// Unused agents_held index was dropped in migration 025.
	var held int
	if err := db.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'agents_held'`).Scan(&held); err != nil || held != 0 {
		t.Fatalf("agents_held count = %d, %v; want 0", held, err)
	}

	// Verify tuning pragmas on writer and reader.
	var cacheSize, tempStore int
	if err := db.db.QueryRowContext(ctx, `PRAGMA cache_size`).Scan(&cacheSize); err != nil || cacheSize != -16000 {
		t.Errorf("writer cache_size = %d, %v; want -16000", cacheSize, err)
	}
	if err := db.reader.QueryRowContext(ctx, `PRAGMA cache_size`).Scan(&cacheSize); err != nil || cacheSize != -8000 {
		t.Errorf("reader cache_size = %d, %v; want -8000", cacheSize, err)
	}
	if err := db.reader.QueryRowContext(ctx, `PRAGMA temp_store`).Scan(&tempStore); err != nil || tempStore != 2 {
		t.Errorf("reader temp_store = %d, %v; want 2 (MEMORY)", tempStore, err)
	}
	var queryOnly int
	if err := db.reader.QueryRowContext(ctx, `PRAGMA query_only`).Scan(&queryOnly); err != nil || queryOnly != 1 {
		t.Errorf("reader query_only = %d, %v; want 1", queryOnly, err)
	}

	// Verify EXPLAIN QUERY PLAN uses the new indexes.
	for _, tc := range []struct {
		name  string
		query string
		args  []any
		want  string
	}{
		{
			name:  "conversations_agent",
			query: `SELECT session_id, started_at FROM conversations WHERE agent_id = ? ORDER BY started_at, session_id`,
			args:  []any{"a-000000000001"},
			want:  "conversations_agent",
		},
		{
			name:  "hosted_dir",
			query: `SELECT ` + hostedColumns + ` FROM hosted WHERE dir = ? ORDER BY created_at, run_id`,
			args:  []any{"/chief"},
			want:  "hosted_dir",
		},
		{
			name:  "hosted_ended",
			query: `DELETE FROM hosted WHERE ended_at < ?`,
			args:  []any{ms(t0)},
			want:  "hosted_ended",
		},
		{
			name:  "runs_args_ended",
			query: `UPDATE runs SET args = NULL WHERE args IS NOT NULL AND ended_at < ?`,
			args:  []any{ms(t0)},
			want:  "runs_args_ended",
		},
		{
			name:  "card_fields_field",
			query: `SELECT agent_id, value, author, at, version FROM card_fields WHERE field = ?`,
			args:  []any{model.FieldHealth},
			want:  "card_fields_field",
		},
		{
			name:  "card_versions_at",
			query: `DELETE FROM card_versions WHERE at < ?`,
			args:  []any{ms(t0)},
			want:  "card_versions_at",
		},
		{
			name:  "proposals_agent_made",
			query: `SELECT ` + proposalColumns + ` FROM proposals WHERE state <> 'open' AND agent_id = ? ORDER BY made_at DESC, id DESC LIMIT ?`,
			args:  []any{"a-000000000001", 20},
			want:  "proposals_agent_made",
		},
		{
			name:  "memory_notes_scope_id",
			query: `SELECT ` + noteColumns + ` FROM memory_notes WHERE scope = ? AND id < ? ORDER BY id DESC LIMIT ?`,
			args:  []any{string(memory.You), 100, 20},
			want:  "memory_notes_scope_id",
		},
		{
			name:  "memory_notes_scope_forgotten",
			query: `SELECT scope, COUNT(*), COUNT(forgotten_at) FROM memory_notes GROUP BY scope ORDER BY scope`,
			want:  "memory_notes_scope_forgotten",
		},
		{
			name:  "memory_notes_handoff",
			query: `SELECT substr(ref, 1, instr(ref, '#') - 1), COUNT(*) FROM memory_notes WHERE source = 'handoff' AND instr(ref, '#') > 1 GROUP BY 1`,
			want:  "memory_notes_handoff",
		},
		{
			name:  "memory_nodes_due_order",
			query: `SELECT scope, level, idx, gen, due_at, refused FROM memory_nodes WHERE stale = 1 ORDER BY level, due_at, scope, idx LIMIT ?`,
			args:  []any{16},
			want:  "memory_nodes_due_order",
		},
		{
			name:  "memory_nodes_made",
			query: `SELECT MAX(made_at) FROM memory_nodes WHERE model <> ''`,
			want:  "memory_nodes_made",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := queryPlan(t, db, tc.query, tc.args...)
			if !strings.Contains(plan, tc.want) {
				t.Errorf("plan for %s does not use %s:\n%s", tc.name, tc.want, plan)
			}
		})
	}
}

// Readers in WAL mode do not block while the single writer holds a write
// transaction open.
func TestReaderDoesNotBlockDuringWriteTransaction(t *testing.T) {
	db := openTest(t, migrations.FS).DB
	ctx := t.Context()
	if err := db.Write(ctx, func(tx store.Tx) error {
		return tx.PutAgent(agent("a-000000000001"))
	}); err != nil {
		t.Fatal(err)
	}

	inTx := make(chan struct{})
	releaseTx := make(chan struct{})
	writeErr := make(chan error, 1)
	go func() {
		writeErr <- db.Write(ctx, func(tx store.Tx) error {
			if err := tx.PutAgent(agent("a-000000000002")); err != nil {
				return err
			}
			close(inTx)
			<-releaseTx
			return nil
		})
	}()

	<-inTx
	// A read must complete immediately while the write tx is still open.
	done := make(chan error, 1)
	go func() {
		_, err := db.Agent(ctx, "a-000000000001")
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("read during open write tx failed: %v", err)
		}
	case <-time.After(time.Second):
		close(releaseTx)
		t.Fatal("read blocked on open write transaction")
	}

	close(releaseTx)
	if err := <-writeErr; err != nil {
		t.Fatalf("write tx failed: %v", err)
	}
	// After commit, the reader immediately sees the newly committed row.
	if _, err := db.Agent(ctx, "a-000000000002"); err != nil {
		t.Fatalf("read after commit failed: %v", err)
	}
}
