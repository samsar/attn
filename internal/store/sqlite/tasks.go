package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

var _ store.Tasks = (*DB)(nil)

const taskColumns = `id, request_id, position, title, goal, done_when, folder, harness, model, after_id, hash, run_id, session_id,
	agent_id, phase, ended, why, outcome, created_at, started_at, ended_at, told, told_at, quiet, yours_at,
	steps, steps_at, checked, unchecked`

// scanTask scans taskColumns.
func scanTask(s scanner) (store.Task, error) {
	var (
		t                store.Task
		agent            sql.NullString
		phase, ended     string
		created          int64
		started, endedAt sql.NullInt64
		toldAt, yoursAt  sql.NullInt64
		steps            string
		stepsAt          sql.NullInt64
	)
	if err := s.Scan(&t.ID, &t.RequestID, &t.Position, &t.Title, &t.Goal, &t.DoneWhen, &t.Folder, &t.Harness, &t.Model, &t.After,
		&t.Hash, &t.RunID, &t.SessionID, &agent, &phase, &ended, &t.Why, &t.Outcome, &created, &started, &endedAt, &t.Told, &toldAt, &t.Quiet, &yoursAt,
		&steps, &stepsAt, &t.Checked, &t.Unchecked); err != nil {
		return store.Task{}, err
	}
	t.AgentID, t.Phase, t.Ended, t.CreatedAt = agent.String, model.TaskPhase(phase), model.TaskEnd(ended), fromMS(created)
	if started.Valid {
		t.StartedAt = fromMS(started.Int64)
	}
	if endedAt.Valid {
		t.EndedAt = fromMS(endedAt.Int64)
	}
	if toldAt.Valid {
		t.ToldAt = fromMS(toldAt.Int64)
	}
	if yoursAt.Valid {
		t.YoursAt = fromMS(yoursAt.Int64)
	}
	if stepsAt.Valid {
		t.StepsAt = fromMS(stepsAt.Int64)
	}
	if err := fromList(steps, &t.Steps); err != nil {
		return store.Task{}, fmt.Errorf("the steps of task %s: %w", t.ID, err)
	}
	return t, nil
}

// tasks runs query and scans its tasks; what names the read in errors.
func (d *DB) tasks(ctx context.Context, what, query string, args ...any) ([]store.Task, error) {
	rows, err := d.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	var out []store.Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

func (d *DB) OpenTasks(ctx context.Context) ([]store.Task, error) {
	return d.tasks(ctx, "load the open tasks", `SELECT `+taskColumns+` FROM tasks WHERE phase <> 'ended' ORDER BY position`)
}

func (d *DB) TaskAgents(ctx context.Context) (map[string]string, error) {
	const what = "load the tasks' agents"
	rows, err := d.reader.QueryContext(ctx, `SELECT agent_id, id FROM tasks WHERE agent_id IS NOT NULL ORDER BY position`)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var agent, id string
		if err := rows.Scan(&agent, &id); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		out[agent] = id // the newest comes last
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

func (d *DB) Task(ctx context.Context, id string) (store.Task, error) {
	t, err := scanTask(d.reader.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE id = ?`, id))
	if err != nil {
		return store.Task{}, notFound(err, "task "+id)
	}
	return t, nil
}

func (d *DB) TaskOfRun(ctx context.Context, run string) (store.Task, error) {
	t, err := scanTask(d.reader.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE run_id = ?`, run))
	if err != nil {
		return store.Task{}, notFound(err, "the task of run "+run)
	}
	return t, nil
}

func (d *DB) TaskText(ctx context.Context, id string) (brief, prompt string, err error) {
	if err := d.reader.QueryRowContext(ctx, `SELECT brief, prompt FROM tasks WHERE id = ?`, id).Scan(&brief, &prompt); err != nil {
		return "", "", notFound(err, "task "+id)
	}
	return brief, prompt, nil
}

func (d *DB) TaskRequest(ctx context.Context, id string) (store.TaskRequest, error) {
	r, err := scanTaskRequest(d.reader.QueryRowContext(ctx, `SELECT id, ref, text, at FROM task_requests WHERE id = ?`, id))
	if err != nil {
		return store.TaskRequest{}, notFound(err, "task request "+id)
	}
	return r, nil
}

func scanTaskRequest(s scanner) (store.TaskRequest, error) {
	var (
		r  store.TaskRequest
		at int64
	)
	if err := s.Scan(&r.ID, &r.Ref, &r.Text, &at); err != nil {
		return store.TaskRequest{}, err
	}
	r.At = fromMS(at)
	return r, nil
}

func (d *DB) TaskRequests(ctx context.Context, most int) ([]store.TaskRequest, map[string][]store.Task, error) {
	const what = "load what you asked the chief for"
	rows, err := d.reader.QueryContext(ctx, `WITH open AS (SELECT DISTINCT request_id AS id FROM tasks WHERE phase <> 'ended'),
		rest AS (SELECT id FROM task_requests WHERE id NOT IN (SELECT id FROM open) ORDER BY at DESC, id DESC
			LIMIT MAX(0, ? - (SELECT COUNT(*) FROM open)))
		SELECT id, ref, text, at FROM task_requests WHERE id IN (SELECT id FROM open UNION ALL SELECT id FROM rest)
		ORDER BY at DESC, id DESC`, most)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	var (
		requests []store.TaskRequest
		ids      []string
	)
	for rows.Next() {
		r, err := scanTaskRequest(rows)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", what, err)
		}
		requests, ids = append(requests, r), append(ids, r.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", what, err)
	}
	of := map[string][]store.Task{}
	if len(ids) == 0 {
		return requests, of, nil
	}
	marks, args := inList(ids)
	tasks, err := d.tasks(ctx, "load the tasks of what you asked the chief for",
		`SELECT `+taskColumns+` FROM tasks WHERE request_id IN (`+marks+`) ORDER BY position`, args...)
	if err != nil {
		return nil, nil, err
	}
	for _, t := range tasks {
		of[t.RequestID] = append(of[t.RequestID], t)
	}
	return requests, of, nil
}

func (d *DB) TaskCounts(ctx context.Context, since time.Time) (given int, last int64, err error) {
	if err := d.reader.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM tasks WHERE created_at >= ?),
		(SELECT COALESCE(MAX(position), 0) FROM tasks)`, ms(since)).Scan(&given, &last); err != nil {
		return 0, 0, fmt.Errorf("count the tasks given: %w", err)
	}
	return given, last, nil
}

func (t txn) PutTaskRequest(r store.TaskRequest) error {
	_, err := t.exec("save task request "+r.ID, `INSERT INTO task_requests (id, ref, text, at) VALUES (?, ?, ?, ?)
		ON CONFLICT (id) DO NOTHING`, r.ID, r.Ref, r.Text, ms(r.At))
	return err
}

func (t txn) PutTask(k store.Task) error {
	agent := sql.NullString{String: k.AgentID, Valid: k.AgentID != ""}
	steps, err := toList(k.Steps)
	if err != nil {
		return fmt.Errorf("encode the steps of task %s: %w", k.ID, err)
	}
	_, err = t.exec("save task "+k.ID, `INSERT INTO tasks (`+taskColumns+`, brief, prompt)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET
			agent_id = excluded.agent_id, phase = excluded.phase, ended = excluded.ended, why = excluded.why, outcome = excluded.outcome,
			started_at = excluded.started_at, ended_at = excluded.ended_at,
			told = excluded.told, told_at = excluded.told_at, quiet = excluded.quiet, yours_at = excluded.yours_at,
			steps = excluded.steps, steps_at = excluded.steps_at, checked = excluded.checked, unchecked = excluded.unchecked`,
		k.ID, k.RequestID, k.Position, k.Title, k.Goal, k.DoneWhen, k.Folder, k.Harness, k.Model, k.After, k.Hash, k.RunID, k.SessionID,
		agent, string(k.Phase), string(k.Ended), k.Why, k.Outcome, ms(k.CreatedAt), nullMS(k.StartedAt), nullMS(k.EndedAt),
		k.Told, nullMS(k.ToldAt), k.Quiet, nullMS(k.YoursAt), steps, nullMS(k.StepsAt), k.Checked, k.Unchecked, k.Brief, k.Prompt)
	return err
}

// toList is list as a JSON array, "" for an empty one, and fromList what toList
// made of one.
func toList[T any](list []T) (string, error) {
	if len(list) == 0 {
		return "", nil
	}
	b, err := json.Marshal(list)
	return string(b), err
}

func fromList[T any](s string, list *[]T) error {
	if s == "" {
		return nil
	}
	return json.Unmarshal([]byte(s), list)
}
