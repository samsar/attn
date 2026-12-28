package sqlite

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

// errandRetention is how long the chief's errands are kept: as long as
// events.
const errandRetention = eventRetention

const errandColumns = `id, agent_id, kind, why, tripwire, card_version, through, model, state, tokens_in, tokens_out, tokens_cached,
	cost_usd, turns, wrote, yours, scrubbed, made, verdict, detail, started_at, ended_at`

// errandCopyColumns are the errand columns the sql tool's copy keeps:
// all of them, since none holds text a model or the user wrote (wrote and
// yours are JSON arrays of field names, made a count, verdict is fine,
// watch or stuck, and detail is attn's words for why it failed, was stale
// or skipped).
var errandCopyColumns = []copyColumn{
	{"id", "TEXT"}, {"agent_id", "TEXT"}, {"kind", "TEXT"}, {"why", "TEXT"}, {"tripwire", "TEXT"}, {"card_version", "INTEGER"},
	{"through", "INTEGER"}, {"model", "TEXT"}, {"state", "TEXT"}, {"tokens_in", "INTEGER"}, {"tokens_out", "INTEGER"},
	{"tokens_cached", "INTEGER"}, {"cost_usd", "REAL"}, {"turns", "INTEGER"}, {"wrote", "TEXT"}, {"yours", "TEXT"},
	{"scrubbed", "INTEGER"}, {"made", "INTEGER"}, {"verdict", "TEXT"}, {"detail", "TEXT"}, {"started_at", "INTEGER"},
	{"ended_at", "INTEGER"},
}

// scanErrand scans errandColumns.
func scanErrand(s scanner) (model.Errand, error) {
	var (
		e              model.Errand
		kind, why      string
		state, verdict string
		wrote, yours   string
		started        int64
		ended          sql.NullInt64
	)
	if err := s.Scan(&e.ID, &e.Agent, &kind, &why, &e.Tripwire, &e.Version, &e.Through, &e.Model, &state, &e.TokensIn, &e.TokensOut,
		&e.TokensCached, &e.CostUSD, &e.Turns, &wrote, &yours, &e.Scrubbed, &e.Made, &verdict, &e.Detail, &started, &ended); err != nil {
		return model.Errand{}, err
	}
	if err := json.Unmarshal([]byte(wrote), &e.Wrote); err != nil {
		return model.Errand{}, fmt.Errorf("errand %s's fields written: %w", e.ID, err)
	}
	if err := json.Unmarshal([]byte(yours), &e.Yours); err != nil {
		return model.Errand{}, fmt.Errorf("errand %s's fields left as yours: %w", e.ID, err)
	}
	e.Kind, e.Why, e.State, e.Verdict, e.StartedAt = model.ErrandKind(kind), model.ErrandWhy(why), model.ErrandState(state),
		model.Verdict(verdict), fromMS(started)
	if ended.Valid {
		e.EndedAt = fromMS(ended.Int64)
	}
	return e, nil
}

// errands runs query and scans its errands; what names the read in
// errors.
func (d *DB) errands(ctx context.Context, what, query string, args ...any) ([]model.Errand, error) {
	rows, err := d.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	out := []model.Errand{}
	for rows.Next() {
		e, err := scanErrand(rows)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

func (d *DB) Errands(ctx context.Context, before string, since time.Time, limit int) ([]model.Errand, error) {
	const what = "load the chief's errands"
	if before == "" {
		return d.errands(ctx, what, `SELECT `+errandColumns+` FROM errands WHERE started_at >= ?
			ORDER BY started_at DESC, id DESC LIMIT ?`, ms(since), limit)
	}
	var at int64
	err := d.reader.QueryRowContext(ctx, `SELECT started_at FROM errands WHERE id = ?`, before).Scan(&at)
	if err != nil {
		return nil, notFound(err, "errand "+before)
	}
	return d.errands(ctx, what, `SELECT `+errandColumns+` FROM errands WHERE started_at >= ? AND (started_at, id) < (?, ?)
		ORDER BY started_at DESC, id DESC LIMIT ?`, ms(since), at, before, limit)
}

func (d *DB) ErrandsBegun(ctx context.Context, from, to time.Time) ([]model.Errand, error) {
	return d.errands(ctx, "load the errands begun", `SELECT `+errandColumns+` FROM errands
		WHERE started_at >= ? AND started_at < ? ORDER BY started_at, id`, ms(from), ms(to))
}

func (d *DB) LastErrands(ctx context.Context) ([]model.Errand, error) {
	return d.errands(ctx, "load each agent's last errand", `SELECT `+errandColumns+` FROM errands e
		WHERE id = (SELECT id FROM errands last WHERE last.agent_id = e.agent_id ORDER BY started_at DESC, id DESC LIMIT 1)
		ORDER BY agent_id`)
}

func (d *DB) RunningErrands(ctx context.Context) ([]model.Errand, error) {
	return d.errands(ctx, "load the errands running", `SELECT `+errandColumns+` FROM errands WHERE state = 'running'
		ORDER BY started_at, id`)
}

func (d *DB) ErrandsSince(ctx context.Context, since time.Time) (model.ErrandsDay, error) {
	var day model.ErrandsDay
	err := d.reader.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(*) FILTER (WHERE kind <> 'card'), COUNT(*) FILTER (WHERE kind = 'compact'),
		COALESCE(SUM(tokens_in), 0), COALESCE(SUM(tokens_out), 0), COALESCE(SUM(tokens_cached), 0), COALESCE(SUM(cost_usd), 0)
		FROM errands WHERE started_at >= ? AND NOT (state = 'skipped' AND model = '')`, ms(since)).
		Scan(&day.Count, &day.Memory, &day.Compactions, &day.TokensIn, &day.TokensOut, &day.TokensCached, &day.CostUSD)
	if err != nil {
		return model.ErrandsDay{}, fmt.Errorf("count the chief's errands: %w", err)
	}
	return day, nil
}

func (d *DB) CardFieldsNamed(ctx context.Context, name string) (map[string]store.CardField, error) {
	what := "load every card's " + name
	rows, err := d.reader.QueryContext(ctx, `SELECT agent_id, value, author, at, version FROM card_fields WHERE field = ?`, name)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	out := map[string]store.CardField{}
	for rows.Next() {
		var (
			id, author string
			at         int64
			f          = store.CardField{Name: name}
		)
		if err := rows.Scan(&id, &f.Value, &author, &at, &f.Version); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		f.By, f.At = model.Author(author), fromMS(at)
		out[id] = f
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

// PutErrand stores e's current state: the model that answered, its state,
// spend, writes and leftovers, what it made, secrets scrubbed from its
// packet, verdict, reason, and end. Its agent, kind, reason to run, what it
// read and its start come from its first write.
func (t txn) PutErrand(e model.Errand) error {
	wrote, err := json.Marshal(nonNil(e.Wrote))
	if err != nil {
		return fmt.Errorf("save errand %s: %w", e.ID, err)
	}
	yours, err := json.Marshal(nonNil(e.Yours))
	if err != nil {
		return fmt.Errorf("save errand %s: %w", e.ID, err)
	}
	kind := cmp.Or(e.Kind, model.ErrandCard)
	_, err = t.exec("save errand "+e.ID, `INSERT INTO errands (`+errandColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET
			model = excluded.model, state = excluded.state, tokens_in = excluded.tokens_in, tokens_out = excluded.tokens_out,
			tokens_cached = excluded.tokens_cached, cost_usd = excluded.cost_usd, turns = excluded.turns,
			wrote = excluded.wrote, yours = excluded.yours, scrubbed = excluded.scrubbed, made = excluded.made,
			verdict = excluded.verdict, detail = excluded.detail, ended_at = excluded.ended_at`,
		e.ID, e.Agent, string(kind), string(e.Why), e.Tripwire, e.Version, e.Through, e.Model, string(e.State), e.TokensIn, e.TokensOut,
		e.TokensCached, e.CostUSD, e.Turns, string(wrote), string(yours), e.Scrubbed, e.Made, string(e.Verdict), e.Detail,
		ms(e.StartedAt), nullMS(e.EndedAt))
	return err
}

// nonNil returns items, or an empty list for nil.
func nonNil(items []string) []string {
	if items == nil {
		return []string{}
	}
	return items
}
