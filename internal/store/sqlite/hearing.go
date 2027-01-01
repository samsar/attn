package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/samsar/attn/internal/store"
)

var _ store.Hearing = (*DB)(nil)

func (d *DB) UntoldTasks(ctx context.Context) ([]store.Task, error) {
	return d.tasks(ctx, "load the tasks whose end the chief wasn't told", `SELECT `+taskColumns+` FROM tasks
		WHERE phase = 'ended' AND told <> ended AND quiet = 0 ORDER BY position`)
}

func (d *DB) OpenWakes(ctx context.Context) ([]store.Wake, error) {
	const what = "load what attn is telling the chief"
	rows, err := d.reader.QueryContext(ctx, `SELECT id, at, text, hash, news, unread, taken_at FROM chief_wakes WHERE over_at IS NULL ORDER BY at, id`)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	var out []store.Wake
	for rows.Next() {
		var (
			w     store.Wake
			at    int64
			news  []byte
			taken sql.NullInt64
		)
		if err := rows.Scan(&w.ID, &at, &w.Text, &w.Hash, &news, &w.Unread, &taken); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		if err := json.Unmarshal(news, &w.News); err != nil {
			return nil, fmt.Errorf("%s: what wake %s told: %w", what, w.ID, err)
		}
		w.At = fromMS(at)
		if taken.Valid {
			w.TakenAt = fromMS(taken.Int64)
		}
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

func (d *DB) WakeWith(ctx context.Context, text string) (store.Wake, error) {
	w := store.Wake{Text: text}
	var (
		at   int64
		news []byte
	)
	if err := d.reader.QueryRowContext(ctx, `SELECT id, at, news FROM chief_wakes WHERE text = ? ORDER BY at DESC LIMIT 1`, text).Scan(&w.ID, &at, &news); err != nil {
		return store.Wake{}, notFound(err, "a wake of that text")
	}
	if err := json.Unmarshal(news, &w.News); err != nil {
		return store.Wake{}, fmt.Errorf("read what wake %s told: %w", w.ID, err)
	}
	w.At = fromMS(at)
	return w, nil
}

func (d *DB) DeskPrompt(ctx context.Context) (store.DeskPrompt, error) {
	var (
		p     store.DeskPrompt
		at    int64
		yours sql.NullInt64
	)
	if err := d.reader.QueryRowContext(ctx, `SELECT run, at, yours_at FROM desk_prompt`).Scan(&p.Run, &at, &yours); err != nil {
		return store.DeskPrompt{}, notFound(err, "a prompt the desk took")
	}
	p.At = fromMS(at)
	if yours.Valid {
		p.Yours = fromMS(yours.Int64)
	}
	return p, nil
}

func (d *DB) TaskMessages(ctx context.Context, id string) ([]store.TaskMessage, error) {
	what := "load what the chief told the agent of task " + id
	rows, err := d.reader.QueryContext(ctx, `SELECT id, task_id, at, text, hash, failed FROM task_messages WHERE task_id = ? ORDER BY at, rowid`, id)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	var out []store.TaskMessage
	for rows.Next() {
		var (
			m  store.TaskMessage
			at int64
		)
		if err := rows.Scan(&m.ID, &m.TaskID, &at, &m.Text, &m.Hash, &m.Failed); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		m.At = fromMS(at)
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

func (d *DB) MessagesSince(ctx context.Context, id string, since time.Time) (int, error) {
	var n int
	if err := d.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_messages WHERE task_id = ? AND at > ?`, id, ms(since)).Scan(&n); err != nil {
		return 0, fmt.Errorf("count what the chief told the agent of task %s: %w", id, err)
	}
	return n, nil
}

func (d *DB) AttnTyped(ctx context.Context, hash string) (bool, error) {
	var typed bool
	if err := d.reader.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM chief_wakes WHERE hash = ?)
		OR EXISTS (SELECT 1 FROM task_messages WHERE hash = ?)`, hash, hash).Scan(&typed); err != nil {
		return false, fmt.Errorf("look whether attn typed a prompt: %w", err)
	}
	return typed, nil
}

const sayColumns = `id, at, text, task_id, why, choices, suggest, seen_at, answer, answered_at, heard_at`

// scanSay scans sayColumns.
func scanSay(s scanner) (store.ChiefSay, error) {
	var (
		c                     store.ChiefSay
		at                    int64
		choices               string
		seen, answered, heard sql.NullInt64
	)
	if err := s.Scan(&c.ID, &at, &c.Text, &c.Task, &c.Why, &choices, &c.Suggest, &seen, &c.Answer, &answered, &heard); err != nil {
		return store.ChiefSay{}, err
	}
	if err := fromList(choices, &c.Choices); err != nil {
		return store.ChiefSay{}, fmt.Errorf("the answers line %d offers: %w", c.ID, err)
	}
	c.At = fromMS(at)
	for _, t := range []struct {
		from sql.NullInt64
		to   *time.Time
	}{{seen, &c.SeenAt}, {answered, &c.AnsweredAt}, {heard, &c.HeardAt}} {
		if t.from.Valid {
			*t.to = fromMS(t.from.Int64)
		}
	}
	return c, nil
}

func (d *DB) OpenSays(ctx context.Context) ([]store.ChiefSay, error) {
	return d.says(ctx, "load the lines the chief has for you", `seen_at IS NULL OR (answered_at IS NOT NULL AND heard_at IS NULL)`)
}

func (d *DB) SaysAnswered(ctx context.Context, task string) ([]store.ChiefSay, error) {
	return d.says(ctx, "load your answers about task "+task, `task_id = ? AND answered_at IS NOT NULL`, task)
}

// says is the lines the chief had for you where cond holds, oldest first; what names
// the read in errors.
func (d *DB) says(ctx context.Context, what, cond string, args ...any) ([]store.ChiefSay, error) {
	rows, err := d.reader.QueryContext(ctx, `SELECT `+sayColumns+` FROM chief_says WHERE `+cond+` ORDER BY id`, args...) //nolint:gosec // G202: cond is this file's own, its values arguments
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	var out []store.ChiefSay
	for rows.Next() {
		c, err := scanSay(rows)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

func (d *DB) Say(ctx context.Context, id int64) (store.ChiefSay, error) {
	c, err := scanSay(d.reader.QueryRowContext(ctx, `SELECT `+sayColumns+` FROM chief_says WHERE id = ?`, id))
	if err != nil {
		return store.ChiefSay{}, notFound(err, fmt.Sprintf("line %d of the chief's", id))
	}
	return c, nil
}

func (d *DB) LastSay(ctx context.Context) (int64, error) {
	var id int64
	if err := d.reader.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM chief_says`).Scan(&id); err != nil {
		return 0, fmt.Errorf("find the newest line the chief had for you: %w", err)
	}
	return id, nil
}

func (d *DB) SaysSince(ctx context.Context, since time.Time) (int, error) {
	var n int
	if err := d.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM chief_says WHERE at >= ?`, ms(since)).Scan(&n); err != nil {
		return 0, fmt.Errorf("count the lines the chief had for you: %w", err)
	}
	return n, nil
}

func (t txn) PutWake(w store.Wake) error {
	news, err := json.Marshal(w.News)
	if err != nil {
		return fmt.Errorf("encode what wake %s tells: %w", w.ID, err)
	}
	_, err = t.exec("save wake "+w.ID, `INSERT INTO chief_wakes (id, at, text, hash, news, unread, taken_at, over_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET taken_at = excluded.taken_at, over_at = excluded.over_at`,
		w.ID, ms(w.At), w.Text, w.Hash, string(news), w.Unread, nullMS(w.TakenAt), nullMS(w.OverAt))
	return err
}

func (t txn) PutDeskPrompt(p store.DeskPrompt) error {
	_, err := t.exec("save when the desk took a prompt", `INSERT INTO desk_prompt (one, run, at, yours_at) VALUES (1, ?, ?, ?)
		ON CONFLICT (one) DO UPDATE SET run = excluded.run, at = excluded.at, yours_at = excluded.yours_at`, p.Run, ms(p.At), nullMS(p.Yours))
	return err
}

func (d *DB) ReviewedAt(ctx context.Context) (time.Time, error) {
	var at int64
	switch err := d.reader.QueryRowContext(ctx, `SELECT at FROM sessions_review`).Scan(&at); {
	case errors.Is(err, sql.ErrNoRows):
		return time.Time{}, nil
	case err != nil:
		return time.Time{}, fmt.Errorf("read when the chief last went through your sessions: %w", err)
	}
	return fromMS(at), nil
}

func (t txn) PutReviewed(at time.Time) error {
	_, err := t.exec("save when the chief went through your sessions", `INSERT INTO sessions_review (one, at) VALUES (1, ?)
		ON CONFLICT (one) DO UPDATE SET at = excluded.at`, ms(at))
	return err
}

func (t txn) PutTaskMessage(m store.TaskMessage) error {
	_, err := t.exec("save message "+m.ID, `INSERT INTO task_messages (id, task_id, at, text, hash, failed) VALUES (?, ?, ?, ?, ?, ?)`,
		m.ID, m.TaskID, ms(m.At), m.Text, m.Hash, m.Failed)
	return err
}

func (t txn) FailTaskMessage(id, why string) error {
	_, err := t.exec("record why message "+id+" didn't arrive", `UPDATE task_messages SET failed = ? WHERE id = ?`, why, id)
	return err
}

func (t txn) PutChiefSay(c store.ChiefSay) error {
	choices, err := toList(c.Choices)
	if err != nil {
		return fmt.Errorf("encode the answers the chief offers: %w", err)
	}
	_, err = t.exec("save a line the chief has for you", `INSERT INTO chief_says (`+sayColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET seen_at = excluded.seen_at, answer = excluded.answer, answered_at = excluded.answered_at, heard_at = excluded.heard_at`,
		c.ID, ms(c.At), c.Text, c.Task, c.Why, choices, c.Suggest, nullMS(c.SeenAt), c.Answer, nullMS(c.AnsweredAt), nullMS(c.HeardAt))
	return err
}
