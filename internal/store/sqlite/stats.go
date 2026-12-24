package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/samsar/attn/internal/store"
)

// What the stats tools read, and what the token reader and the roll-up
// store.

// statsRetention is how long the daily tables are kept: enough to compare
// this month with the same month last year.
const statsRetention = 400 * 24 * time.Hour

func (d *DB) EventsSince(ctx context.Context, since time.Time) ([]store.Event, error) {
	return d.events(ctx, "load the events to count", `SELECT seq, at, source, type, agent_id, session_id, payload FROM events
		WHERE at >= ? ORDER BY seq`, ms(since))
}

func (d *DB) AgentDays(ctx context.Context, from, to string) ([]store.AgentDay, error) {
	const what = "load the days rolled up"
	rows, err := d.db.QueryContext(ctx, `SELECT day, agent_id, metric, value FROM agent_days
		WHERE day BETWEEN ? AND ? ORDER BY day, agent_id, metric`, from, to)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	var out []store.AgentDay
	for rows.Next() {
		var a store.AgentDay
		if err := rows.Scan(&a.Day, &a.AgentID, &a.Metric, &a.Value); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

func (d *DB) RolledDays(ctx context.Context, from, to string) ([]string, error) {
	return d.keys(ctx, "load which days are rolled up", `SELECT day FROM rolled_days WHERE day BETWEEN ? AND ? ORDER BY day`, from, to)
}

// RollUp replaces day's rows with rows, and marks it rolled up, in one
// write.
func (d *DB) RollUp(ctx context.Context, day string, rows []store.AgentDay, at time.Time) error {
	return d.write(ctx, func(t txn) error {
		what := "roll up " + day
		if _, err := t.exec(what, `DELETE FROM agent_days WHERE day = ?`, day); err != nil {
			return err
		}
		for _, r := range rows {
			if r.Day != day {
				return fmt.Errorf("%s: a number of %s", what, r.Day)
			}
			if _, err := t.exec(what, `INSERT INTO agent_days (day, agent_id, metric, value) VALUES (?, ?, ?, ?)`,
				r.Day, r.AgentID, r.Metric, r.Value); err != nil {
				return err
			}
		}
		_, err := t.exec(what, `INSERT INTO rolled_days (day, at) VALUES (?, ?) ON CONFLICT (day) DO UPDATE SET at = excluded.at`, day, ms(at))
		return err
	})
}

func (d *DB) Tokens(ctx context.Context, from, to string) ([]store.Tokens, error) {
	const what = "load the tokens"
	rows, err := d.db.QueryContext(ctx, `SELECT session_id, day, model, subagents, responses, input, cache_write, cache_read, output
		FROM tokens WHERE day BETWEEN ? AND ? ORDER BY day, session_id, model, subagents`, from, to)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	var out []store.Tokens
	for rows.Next() {
		var tk store.Tokens
		if err := rows.Scan(&tk.SessionID, &tk.Day, &tk.Model, &tk.Subagents, &tk.Responses, &tk.Input, &tk.CacheWrite, &tk.CacheRead, &tk.Output); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		out = append(out, tk)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

func (d *DB) ClaudeTotals(ctx context.Context, sessions []string) ([]store.ClaudeTotal, error) {
	const what = "load Claude's totals"
	ids, err := json.Marshal(sessions)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	rows, err := d.db.QueryContext(ctx, `SELECT session_id, process, cost_usd, input, cache_write, cache_read, output,
		lines_added, lines_removed, api_ms, duration_ms, read_at FROM claude_totals
		WHERE session_id IN (SELECT value FROM json_each(?)) ORDER BY session_id, process`, string(ids))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	var out []store.ClaudeTotal
	for rows.Next() {
		var (
			c    store.ClaudeTotal
			read int64
		)
		if err := rows.Scan(&c.SessionID, &c.Process, &c.CostUSD, &c.Input, &c.CacheWrite, &c.CacheRead, &c.Output,
			&c.LinesAdded, &c.LinesRemoved, &c.APIMS, &c.DurationMS, &read); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		c.ReadAt = fromMS(read)
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

func (d *DB) UsageSamples(ctx context.Context, from, to time.Time) ([]store.UsageSample, error) {
	const what = "load the usage samples"
	rows, err := d.db.QueryContext(ctx, `SELECT host, harness, config_dir, limit_id, window, minutes, reported_at, used_percent, resets_at
		FROM usage_samples WHERE reported_at >= ? AND reported_at < ? ORDER BY reported_at, window, host, harness, config_dir, limit_id`, ms(from), ms(to))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	var out []store.UsageSample
	for rows.Next() {
		var (
			s                 store.UsageSample
			reported          int64
			minutes, resetsAt sql.NullInt64
		)
		if err := rows.Scan(&s.Host, &s.Harness, &s.ConfigDir, &s.Limit, &s.Window, &minutes, &reported, &s.UsedPercent, &resetsAt); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		s.Minutes, s.ReportedAt = int(minutes.Int64), fromMS(reported)
		if resetsAt.Valid {
			s.ResetsAt = fromMS(resetsAt.Int64)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

func (d *DB) ConversationAgents(ctx context.Context) (map[string]string, error) {
	const what = "load the conversations' agents"
	rows, err := d.db.QueryContext(ctx, `SELECT session_id, agent_id FROM conversations`)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var session, agent string
		if err := rows.Scan(&session, &agent); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		out[session] = agent
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

func (d *DB) TokenConversations(ctx context.Context, host string) ([]store.TokenConversation, error) {
	const what = "load the conversations to read tokens of"
	rows, err := d.db.QueryContext(ctx, `SELECT c.session_id, a.id, a.harness, a.cwd FROM conversations c
		JOIN agents a ON a.id = c.agent_id WHERE a.host = ? ORDER BY c.started_at, c.session_id`, host)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	var out []store.TokenConversation
	for rows.Next() {
		var c store.TokenConversation
		if err := rows.Scan(&c.SessionID, &c.AgentID, &c.Harness, &c.Cwd); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

func (d *DB) TokenSessions(ctx context.Context) ([]string, error) {
	const what = "load the conversations whose tokens attn keeps"
	rows, err := d.db.QueryContext(ctx, `SELECT DISTINCT session_id FROM tokens ORDER BY session_id`)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

func (d *DB) TranscriptReads(ctx context.Context) ([]store.TranscriptRead, error) {
	const what = "load where the token reader is"
	rows, err := d.db.QueryContext(ctx, `SELECT path, session_id, subagents, device, inode, offset, last_response, last_output, skipped_lines
		FROM transcript_reads ORDER BY session_id, path`)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	var out []store.TranscriptRead
	for rows.Next() {
		var r store.TranscriptRead
		if err := rows.Scan(&r.Path, &r.SessionID, &r.Subagents, &r.Device, &r.Inode, &r.Offset, &r.LastResponse, &r.LastOutput, &r.SkippedLines); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

// PutUsageSample stores s unless a sample of its window read at the same
// time is already stored.
func (t txn) PutUsageSample(s store.UsageSample) error {
	minutes := sql.NullInt64{Int64: int64(s.Minutes), Valid: s.Minutes > 0}
	_, err := t.exec("save a usage sample", `INSERT INTO usage_samples
		(host, harness, config_dir, limit_id, window, minutes, reported_at, used_percent, resets_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		s.Host, s.Harness, s.ConfigDir, s.Limit, s.Window, minutes, ms(s.ReportedAt), s.UsedPercent, nullMS(s.ResetsAt))
	return err
}

// AddTokens adds tk to its row.
func (t txn) AddTokens(tk store.Tokens) error {
	_, err := t.exec("save tokens of "+tk.SessionID, `INSERT INTO tokens
		(session_id, day, model, subagents, responses, input, cache_write, cache_read, output) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (session_id, day, model, subagents) DO UPDATE SET
			responses = responses + excluded.responses, input = input + excluded.input,
			cache_write = cache_write + excluded.cache_write, cache_read = cache_read + excluded.cache_read,
			output = output + excluded.output`,
		tk.SessionID, tk.Day, tk.Model, tk.Subagents, tk.Responses, tk.Input, tk.CacheWrite, tk.CacheRead, tk.Output)
	return err
}

func (t txn) PutClaudeTotal(c store.ClaudeTotal) error {
	_, err := t.exec("save Claude's totals of "+c.SessionID, `INSERT INTO claude_totals
		(session_id, process, cost_usd, input, cache_write, cache_read, output, lines_added, lines_removed, api_ms, duration_ms, read_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (session_id, process) DO UPDATE SET
			cost_usd = excluded.cost_usd, input = excluded.input, cache_write = excluded.cache_write, cache_read = excluded.cache_read,
			output = excluded.output, lines_added = excluded.lines_added, lines_removed = excluded.lines_removed,
			api_ms = excluded.api_ms, duration_ms = excluded.duration_ms, read_at = excluded.read_at`,
		c.SessionID, c.Process, c.CostUSD, c.Input, c.CacheWrite, c.CacheRead, c.Output, c.LinesAdded, c.LinesRemoved,
		c.APIMS, c.DurationMS, ms(c.ReadAt))
	return err
}

func (t txn) PutTranscriptRead(r store.TranscriptRead) error {
	_, err := t.exec("save where the token reader is in a file of "+r.SessionID, `INSERT INTO transcript_reads
		(path, session_id, subagents, device, inode, offset, last_response, last_output, skipped_lines) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (path) DO UPDATE SET
			session_id = excluded.session_id, subagents = excluded.subagents, device = excluded.device, inode = excluded.inode,
			offset = excluded.offset, last_response = excluded.last_response, last_output = excluded.last_output,
			skipped_lines = excluded.skipped_lines`,
		r.Path, r.SessionID, r.Subagents, r.Device, r.Inode, r.Offset, r.LastResponse, r.LastOutput, r.SkippedLines)
	return err
}

func (t txn) DropTranscriptRead(path string) error {
	_, err := t.exec("forget a file the token reader read", `DELETE FROM transcript_reads WHERE path = ?`, path)
	return err
}

func (t txn) DropTokens(sessionID string) error {
	for _, drop := range []string{
		`DELETE FROM tokens WHERE session_id = ?`,
		`DELETE FROM claude_totals WHERE session_id = ?`,
		`DELETE FROM transcript_reads WHERE session_id = ?`,
	} {
		if _, err := t.exec("forget the tokens of "+sessionID, drop, sessionID); err != nil {
			return err
		}
	}
	return nil
}

// pruneStats drops the daily tables' rows for days older than
// statsRetention.
func (t txn) pruneStats(now time.Time) error {
	horizon := now.Add(-statsRetention)
	day := horizon.Format(time.DateOnly)
	for _, prune := range []struct {
		what, query string
		arg         any
	}{
		{"prune the days rolled up", `DELETE FROM agent_days WHERE day < ?`, day},
		{"prune the days rolled up", `DELETE FROM rolled_days WHERE day < ?`, day},
		{"prune the tokens", `DELETE FROM tokens WHERE day < ?`, day},
		{"prune Claude's totals", `DELETE FROM claude_totals WHERE read_at < ?`, ms(horizon)},
		{"prune the usage samples", `DELETE FROM usage_samples WHERE reported_at < ?`, ms(horizon)},
	} {
		if _, err := t.exec(prune.what, prune.query, prune.arg); err != nil {
			return err
		}
	}
	return nil
}
