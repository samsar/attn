package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/samsar/attn/internal/store"
)

// The copy the sql tool reads: $ATTN_HOME/stats/stats.db, holding only
// attn.db's views as tables of the same names. With no authorizer in the
// driver, a statement can name any table in its file, and sqlite_dbpage
// reads raw pages, so the copy holds only what the views show: no attn.db
// table, no column a view omits, no page that ever held one. It is built
// fresh in a new file, never in place, and renamed over the old one
// whole.

const (
	// copyName is the copy's file name, and copyTemp the copy being built,
	// renamed to copyName once whole.
	copyName = "stats.db"
	copyTemp = ".stats.db.tmp"
	// copyEvents is how far back the copy's events go: as far as attn.db
	// keeps them.
	copyEvents = eventRetention
)

// copyColumn is a copy table's column: its name and type.
type copyColumn struct{ name, typ string }

// copyTable is one of the copy's tables, a view of attn.db: its name,
// columns, and the SELECT filling it from attn.db (attached as src),
// which yields exactly its columns, in order. Its arguments name the
// chief's home (chief) and the events' horizon (since).
type copyTable struct {
	name    string
	columns []copyColumn
	fill    string
}

// projectOf is an agent's project as SQL: its folder, with a Claude Code
// worktree (<folder>/.claude/worktrees/<name>) counted as its folder's,
// as in internal/stats's Project.
const projectOf = `CASE WHEN instr(a.cwd, '/.claude/worktrees/') > 0
	THEN substr(a.cwd, 1, instr(a.cwd, '/.claude/worktrees/') - 1) ELSE a.cwd END`

// copyTables are the copy's tables, each a view of attn.db. Omitted
// entirely: operations (events record every reply, resume, restart and
// move; operations hold reply hashes and idempotency keys),
// action_requests (idempotency answers), transcript_reads (transcript
// paths), kept_transcripts (folder names), task_requests, tasks and
// task_messages (what you asked and what each agent was told, whole),
// chief_wakes and chief_says (what attn told the desk, and the desk you),
// rolled_days and goose's table.
// Omitted from the rest: run and hosted-run arguments, which can contain a
// prompt or settings string, a hosted run's server and turn, and, from the
// event of your archiving an agent, the process attn ended (intentPayload in
// internal/state): which to end by hand is yours to decide, not a model's.
var copyTables = []copyTable{
	{
		name: "agents",
		columns: []copyColumn{
			{"id", "TEXT"}, {"harness", "TEXT"}, {"host", "TEXT"}, {"kind", "TEXT"}, {"folder", "TEXT"}, {"project", "TEXT"},
			{"title", "TEXT"}, {"created_at", "INTEGER"}, {"intent", "TEXT"}, {"intent_by", "TEXT"}, {"intent_at", "INTEGER"},
			{"waiting_on", "TEXT"}, {"note", "TEXT"}, {"until_at", "INTEGER"}, {"exit", "TEXT"}, {"resume_failed", "TEXT"},
			{"seen_at", "INTEGER"}, {"chief", "INTEGER"},
		},
		fill: `SELECT a.id, a.harness, a.host, a.kind, a.cwd, ` + projectOf + `,
			COALESCE(NULLIF(t.value, ''), a.title), a.created_at, a.intent, a.intent_by, a.intent_at,
			a.waiting_on, a.note, a.until_at, a.exit, a.resume_failed, a.seen_at,
			EXISTS (SELECT 1 FROM src.hosted h WHERE h.agent_id = a.id AND h.dir = :chief)
			FROM src.agents a LEFT JOIN src.card_fields t ON t.agent_id = a.id AND t.field = 'title'`,
	},
	{
		name:    "conversations",
		columns: []copyColumn{{"session_id", "TEXT"}, {"agent_id", "TEXT"}, {"started_at", "INTEGER"}},
		fill:    `SELECT session_id, agent_id, started_at FROM src.conversations`,
	},
	{
		name:    "runs",
		columns: []copyColumn{{"key", "TEXT"}, {"agent_id", "TEXT"}, {"pid", "INTEGER"}, {"started_at", "INTEGER"}, {"ended_at", "INTEGER"}},
		fill:    `SELECT key, agent_id, pid, started_at, ended_at FROM src.runs`,
	},
	{
		name: "hosted",
		columns: []copyColumn{
			{"run_id", "TEXT"}, {"agent_id", "TEXT"}, {"harness", "TEXT"}, {"folder", "TEXT"}, {"state", "TEXT"},
			{"created_at", "INTEGER"}, {"ended_at", "INTEGER"},
		},
		fill: `SELECT run_id, agent_id, harness, dir, state, created_at, ended_at FROM src.hosted`,
	},
	{
		name: "events",
		columns: []copyColumn{
			{"seq", "INTEGER"}, {"at", "INTEGER"}, {"source", "TEXT"}, {"type", "TEXT"}, {"agent_id", "TEXT"},
			{"session_id", "TEXT"}, {"payload", "TEXT"},
		},
		fill: `SELECT seq, at, source, type, agent_id, session_id,
			CASE WHEN type = '` + store.EventIntent + `' AND json_valid(payload) THEN json_remove(payload, '$.process') ELSE payload END
			FROM src.events WHERE at >= :since`,
	},
	{
		name: "cards",
		columns: []copyColumn{
			{"agent_id", "TEXT"}, {"field", "TEXT"}, {"value", "TEXT"}, {"author", "TEXT"}, {"at", "INTEGER"}, {"version", "INTEGER"},
		},
		fill: `SELECT agent_id, field, value, author, at, version FROM src.card_fields`,
	},
	{
		name:    "card_writes",
		columns: []copyColumn{{"agent_id", "TEXT"}, {"version", "INTEGER"}, {"author", "TEXT"}, {"at", "INTEGER"}, {"fields", "TEXT"}},
		fill:    `SELECT agent_id, version, author, at, fields FROM src.card_versions`,
	},
	{
		name:    "agent_days",
		columns: []copyColumn{{"day", "TEXT"}, {"agent_id", "TEXT"}, {"metric", "TEXT"}, {"value", "INTEGER"}},
		fill:    `SELECT day, agent_id, metric, value FROM src.agent_days`,
	},
	{
		name: "tokens",
		columns: []copyColumn{
			{"session_id", "TEXT"}, {"agent_id", "TEXT"}, {"day", "TEXT"}, {"model", "TEXT"}, {"subagents", "INTEGER"},
			{"responses", "INTEGER"}, {"input", "INTEGER"}, {"cache_write", "INTEGER"}, {"cache_read", "INTEGER"}, {"output", "INTEGER"},
		},
		fill: `SELECT t.session_id, COALESCE(c.agent_id, ''), t.day, t.model, t.subagents, t.responses, t.input,
			t.cache_write, t.cache_read, t.output
			FROM src.tokens t LEFT JOIN src.conversations c ON c.session_id = t.session_id`,
	},
	{
		name: "claude_totals",
		columns: []copyColumn{
			{"session_id", "TEXT"}, {"agent_id", "TEXT"}, {"process", "INTEGER"}, {"cost_usd", "REAL"}, {"input", "INTEGER"},
			{"cache_write", "INTEGER"}, {"cache_read", "INTEGER"}, {"output", "INTEGER"}, {"lines_added", "INTEGER"},
			{"lines_removed", "INTEGER"}, {"api_ms", "INTEGER"}, {"duration_ms", "INTEGER"}, {"read_at", "INTEGER"},
		},
		fill: `SELECT t.session_id, COALESCE(c.agent_id, ''), t.process, t.cost_usd, t.input, t.cache_write, t.cache_read,
			t.output, t.lines_added, t.lines_removed, t.api_ms, t.duration_ms, t.read_at
			FROM src.claude_totals t LEFT JOIN src.conversations c ON c.session_id = t.session_id`,
	},
	{
		name: "usage_samples",
		columns: []copyColumn{
			{"harness", "TEXT"}, {"config_dir", "TEXT"}, {"window", "TEXT"}, {"reported_at", "INTEGER"},
			{"used_percent", "REAL"}, {"resets_at", "INTEGER"}, {"host", "TEXT"}, {"limit_id", "TEXT"}, {"minutes", "INTEGER"},
		},
		fill: `SELECT harness, config_dir, window, reported_at, used_percent, resets_at, host, limit_id, minutes FROM src.usage_samples`,
	},
}

// copyIndexes are the indexes the queries need.
var copyIndexes = []string{
	`CREATE INDEX events_agent ON events (agent_id, seq)`,
	`CREATE INDEX events_at ON events (at)`,
	`CREATE INDEX agent_days_day ON agent_days (day, agent_id)`,
	`CREATE INDEX tokens_day ON tokens (day)`,
	`CREATE INDEX tokens_agent ON tokens (agent_id)`,
}

func columnNames(cols []copyColumn) string {
	names := make([]string, len(cols))
	for i, c := range cols {
		names[i] = c.name
	}
	return strings.Join(names, ", ")
}

func (t copyTable) create() string {
	defs := make([]string, len(t.columns))
	for i, c := range t.columns {
		defs[i] = c.name + " " + c.typ
	}
	return "CREATE TABLE " + t.name + " (" + strings.Join(defs, ", ") + ")"
}

// fileURI returns path as a file: URI with query, escaped so a folder
// with ?, #, % or a space opens as itself: the driver passes a file:
// URI's options to SQLite, but strips those of a plain path before SQLite
// sees them.
func fileURI(path, query string) string {
	return (&url.URL{Scheme: "file", Path: path, RawQuery: query}).String()
}

// buildCopy builds the copy of d's attn.db as dir's copyName, the desk's
// agents identified by chiefHome. It writes a new file through its own
// connection, which attaches attn.db read-only and fills every table in
// one transaction (one snapshot, which the state's writer never waits
// on), then renames it into place. A failed build leaves the previous
// copy and no file of its own.
func (d *DB) buildCopy(ctx context.Context, dir, chiefHome string, now time.Time) (err error) {
	tmp := filepath.Join(dir, copyTemp)
	defer func() {
		if err != nil {
			err = errors.Join(err, removeIfThere(tmp))
		}
	}()
	if err := removeIfThere(tmp); err != nil {
		return err
	}
	// SQLite would create the file 0644.
	if err := os.WriteFile(tmp, nil, 0o600); err != nil {
		return fmt.Errorf("start the copy: %w", err)
	}
	// A scratch file, renamed once whole, needs no journal and no sync but
	// the one before its rename.
	db, err := sql.Open("sqlite", fileURI(tmp, "_journal_mode=OFF&_synchronous=OFF"))
	if err != nil {
		return fmt.Errorf("open the copy: %w", err)
	}
	db.SetMaxOpenConns(1)
	if err := d.fillCopy(ctx, db, chiefHome, now); err != nil {
		return errors.Join(err, db.Close())
	}
	if err := db.Close(); err != nil {
		return fmt.Errorf("close the copy: %w", err)
	}
	if err := syncFile(tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, copyName)); err != nil {
		return fmt.Errorf("place the copy: %w", err)
	}
	return nil
}

// fillCopy attaches attn.db to db read-only and fills the copy's tables
// from it in one transaction.
func (d *DB) fillCopy(ctx context.Context, db *sql.DB, chiefHome string, now time.Time) (err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("open the copy: %w", err)
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	if _, err := conn.ExecContext(ctx, `ATTACH DATABASE ? AS src`, fileURI(d.path, "mode=ro")); err != nil {
		return fmt.Errorf("attach attn.db to the copy: %w", err)
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin the copy: %w", err)
	}
	if err := fillTables(ctx, tx, chiefHome, now); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit the copy: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `DETACH DATABASE src`); err != nil {
		return fmt.Errorf("detach attn.db from the copy: %w", err)
	}
	return nil
}

func fillTables(ctx context.Context, tx *sql.Tx, chiefHome string, now time.Time) error {
	args := []any{sql.Named("chief", chiefHome), sql.Named("since", ms(now.Add(-copyEvents)))}
	for _, t := range copyTables {
		if _, err := tx.ExecContext(ctx, t.create()); err != nil {
			return fmt.Errorf("make the copy's %s: %w", t.name, err)
		}
		fill := `INSERT INTO ` + t.name + ` (` + columnNames(t.columns) + `) ` + t.fill //nolint:gosec // G202: the copy's own tables and columns, from code
		if _, err := tx.ExecContext(ctx, fill, usedArgs(t.fill, args)...); err != nil {
			return fmt.Errorf("fill the copy's %s: %w", t.name, err)
		}
	}
	for _, index := range copyIndexes {
		if _, err := tx.ExecContext(ctx, index); err != nil {
			return fmt.Errorf("index the copy: %w", err)
		}
	}
	return nil
}

// usedArgs returns the named arguments in args that query uses; SQLite
// refuses ones a statement doesn't have.
func usedArgs(query string, args []any) []any {
	var used []any
	for _, a := range args {
		if n, ok := a.(sql.NamedArg); ok && strings.Contains(query, ":"+n.Name) {
			used = append(used, a)
		}
	}
	return used
}

// syncFile makes what was written to path durable.
func syncFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("sync the copy: %w", err)
	}
	defer f.Close()
	if err := f.Sync(); err != nil {
		return fmt.Errorf("sync the copy: %w", err)
	}
	return nil
}

// removeCopies removes the copy and any half-built copy a daemon left.
func removeCopies(dir string) error {
	errs := make([]error, 0, 2)
	for _, name := range []string{copyName, copyTemp} {
		errs = append(errs, removeIfThere(filepath.Join(dir, name)))
	}
	return errors.Join(errs...)
}
