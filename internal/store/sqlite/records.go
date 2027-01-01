package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

var _ store.Store = (*DB)(nil)

const (
	eventRetention   = store.EventRetention
	requestRetention = 24 * time.Hour
	// cardVersionsKept is how many of a card's latest writes are kept
	// past eventRetention.
	cardVersionsKept = 50
)

const agentColumns = `id, host, created_at, kind, cwd, title, title_source, session_id,
	intent, waiting_on, note, until_at, intent_at, intent_by, seen_through, attention_seq, due, exit, resume_failed, begun,
	card_seen, seen_at, harness`

// selectAgents selects agentColumns, then the card fields the board shows
// (empty where unwritten) and the card's version (its newest field's),
// from agents joined with their card fields.
const selectAgents = `SELECT agents.id, agents.host, agents.created_at, agents.kind, agents.cwd, agents.title,
	agents.title_source, agents.session_id, agents.intent, agents.waiting_on, agents.note, agents.until_at,
	agents.intent_at, agents.intent_by, agents.seen_through, agents.attention_seq, agents.due, agents.exit,
	agents.resume_failed, agents.begun, agents.card_seen, agents.seen_at, agents.harness,
	COALESCE(card_title.value, ''), CASE WHEN card_title.value <> '' THEN card_title.author ELSE '' END, COALESCE(card_goal.value, ''), COALESCE(card_done.value, ''),
	COALESCE((SELECT MAX(version) FROM card_fields WHERE card_fields.agent_id = agents.id), 0)`

const fromAgents = ` FROM agents
	LEFT JOIN card_fields card_title ON card_title.agent_id = agents.id AND card_title.field = 'title'
	LEFT JOIN card_fields card_goal ON card_goal.agent_id = agents.id AND card_goal.field = 'goal'
	LEFT JOIN card_fields card_done ON card_done.agent_id = agents.id AND card_done.field = 'done_when'`

// followed matches the agents the control plane follows from startup:
// those the user holds, those due, those that exited without the user
// ending them or failed to resume, and those with an unended run.
// Archived is every other agent.
const followed = `agents.intent IN ('waiting', 'paused') OR agents.due OR agents.exit != '' OR agents.resume_failed != ''
	OR agents.id IN (SELECT agent_id FROM runs WHERE ended_at IS NULL)`

// scanner is a *sql.Row or *sql.Rows.
type scanner interface {
	Scan(dest ...any) error
}

// scanAgent scans selectAgents' columns, then extra.
func scanAgent(s scanner, extra ...any) (store.Agent, error) {
	var (
		a                                 store.Agent
		created, intentAt                 int64
		until, seenAt                     sql.NullInt64
		titleSource, intent, on, by, exit string
		titleBy                           string
	)
	dest := append([]any{
		&a.ID, &a.Host, &created, &a.Kind, &a.Cwd, &a.Title, &titleSource, &a.SessionID,
		&intent, &on, &a.Intent.Note, &until, &intentAt, &by, &a.SeenThrough, &a.AttentionSeq, &a.Due, &exit,
		&a.ResumeFailed, &a.Begun, &a.CardSeen, &seenAt, &a.Harness, &a.Card.Title, &titleBy, &a.Card.Goal, &a.Card.DoneWhen, &a.Card.Version,
	}, extra...)
	if err := s.Scan(dest...); err != nil {
		return store.Agent{}, err
	}
	a.CreatedAt, a.Intent.At = fromMS(created), fromMS(intentAt)
	a.TitleSource, a.Card.TitleBy = model.TitleSource(titleSource), model.Author(titleBy)
	a.Intent.Kind, a.Intent.WaitingOn, a.Intent.By, a.Exit = model.Intent(intent), model.WaitingOn(on), store.Source(by), model.Exit(exit)
	if until.Valid {
		a.Intent.Until = fromMS(until.Int64)
	}
	if seenAt.Valid {
		a.SeenAt = fromMS(seenAt.Int64)
	}
	return a, nil
}

func (d *DB) Followed(ctx context.Context) ([]store.Followed, error) {
	rows, err := d.reader.QueryContext(ctx, selectAgents+`,
		COALESCE((SELECT key FROM runs WHERE agent_id = agents.id AND ended_at IS NULL ORDER BY started_at DESC LIMIT 1), '')`+
		fromAgents+` WHERE `+followed+` ORDER BY agents.id`)
	if err != nil {
		return nil, fmt.Errorf("load agents: %w", err)
	}
	defer rows.Close()
	var out []store.Followed
	for rows.Next() {
		var f store.Followed
		if f.Agent, err = scanAgent(rows, &f.RunKey); err != nil {
			return nil, fmt.Errorf("load agents: %w", err)
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load agents: %w", err)
	}
	return out, nil
}

// selectArchived selects every agent Followed omits, with when its last
// run ended, found through runs_agent.
const selectArchived = selectAgents + `, (SELECT MAX(ended_at) FROM runs WHERE agent_id = agents.id)` +
	fromAgents + ` WHERE NOT (` + followed + `) ORDER BY agents.id`

func (d *DB) Archived(ctx context.Context) ([]store.Archived, error) {
	rows, err := d.reader.QueryContext(ctx, selectArchived)
	if err != nil {
		return nil, fmt.Errorf("load the archived agents: %w", err)
	}
	defer rows.Close()
	var out []store.Archived
	for rows.Next() {
		var (
			a     store.Archived
			ended sql.NullInt64
		)
		if a.Agent, err = scanAgent(rows, &ended); err != nil {
			return nil, fmt.Errorf("load the archived agents: %w", err)
		}
		if ended.Valid {
			a.RunEnded = fromMS(ended.Int64)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load the archived agents: %w", err)
	}
	return out, nil
}

func (d *DB) RunEnded(ctx context.Context, id string) (time.Time, error) {
	var ended sql.NullInt64
	if err := d.reader.QueryRowContext(ctx, `SELECT MAX(ended_at) FROM runs WHERE agent_id = ?`, id).Scan(&ended); err != nil {
		return time.Time{}, fmt.Errorf("read when the last run of %s ended: %w", id, err)
	}
	if !ended.Valid {
		return time.Time{}, nil
	}
	return fromMS(ended.Int64), nil
}

func (d *DB) Agent(ctx context.Context, id string) (store.Agent, error) {
	a, err := scanAgent(d.reader.QueryRowContext(ctx, selectAgents+fromAgents+` WHERE agents.id = ?`, id))
	if err != nil {
		return store.Agent{}, notFound(err, "agent "+id)
	}
	return a, nil
}

func (d *DB) AgentForRun(ctx context.Context, key string) (string, error) {
	var id string
	if err := d.reader.QueryRowContext(ctx, `SELECT agent_id FROM runs WHERE key = ?`, key).Scan(&id); err != nil {
		return "", notFound(err, "run "+key)
	}
	return id, nil
}

func (d *DB) AgentForSession(ctx context.Context, sessionID string) (string, error) {
	var id string
	if err := d.reader.QueryRowContext(ctx, `SELECT agent_id FROM conversations WHERE session_id = ?`, sessionID).Scan(&id); err != nil {
		return "", notFound(err, "conversation "+sessionID)
	}
	return id, nil
}

// selectOpenRuns selects the keys of an agent's unended runs, through
// runs_agent.
const selectOpenRuns = `SELECT key FROM runs WHERE agent_id = ? AND ended_at IS NULL ORDER BY started_at, key`

func (d *DB) OpenRuns(ctx context.Context, agentID string) ([]string, error) {
	return d.keys(ctx, "load the open runs of "+agentID, selectOpenRuns, agentID)
}

func (d *DB) RunArgs(ctx context.Context, key string) (store.RunArgs, error) {
	return scanRunArgs(d.reader.QueryRowContext(ctx, `SELECT key, args, started_at FROM runs WHERE key = ? AND args IS NOT NULL`, key),
		"the arguments of run "+key)
}

func (d *DB) LastRunArgs(ctx context.Context, agentID string) (store.RunArgs, error) {
	return scanRunArgs(d.reader.QueryRowContext(ctx, `SELECT key, args, started_at FROM runs
		WHERE agent_id = ? AND args IS NOT NULL ORDER BY started_at DESC, key DESC LIMIT 1`, agentID),
		"the arguments of the runs of "+agentID)
}

func (d *DB) LastRun(ctx context.Context, agentID string) (store.Run, error) {
	var (
		r       = store.Run{AgentID: agentID}
		started int64
		ended   sql.NullInt64
	)
	if err := d.reader.QueryRowContext(ctx, `SELECT key, pid, started_at, ended_at FROM runs
		WHERE agent_id = ? ORDER BY started_at DESC, key DESC LIMIT 1`, agentID).Scan(&r.Key, &r.PID, &started, &ended); err != nil {
		return store.Run{}, notFound(err, "the runs of "+agentID)
	}
	r.StartedAt = fromMS(started)
	if ended.Valid {
		r.EndedAt = fromMS(ended.Int64)
	}
	return r, nil
}

// scanRunArgs scans a run's key, arguments and start; what names it.
func scanRunArgs(s scanner, what string) (store.RunArgs, error) {
	var (
		r       store.RunArgs
		args    string
		started int64
	)
	if err := s.Scan(&r.Key, &args, &started); err != nil {
		return store.RunArgs{}, notFound(err, what)
	}
	if err := json.Unmarshal([]byte(args), &r.Args); err != nil {
		return store.RunArgs{}, fmt.Errorf("%s: %w", what, err)
	}
	r.StartedAt = fromMS(started)
	return r, nil
}

func (d *DB) Conversations(ctx context.Context, agentID string) ([]store.Conversation, error) {
	what := "load the conversations of " + agentID
	rows, err := d.reader.QueryContext(ctx, `SELECT session_id, started_at FROM conversations WHERE agent_id = ? ORDER BY started_at, session_id`, agentID)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	var out []store.Conversation
	for rows.Next() {
		var (
			c       store.Conversation
			started int64
		)
		if err := rows.Scan(&c.SessionID, &started); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		c.StartedAt = fromMS(started)
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

// maxLifecycle caps the lifecycle events read for an agent; the most
// recent are what its conversations' ends need.
const maxLifecycle = 2000

// selectEvents selects an agent's events, newest first, through
// events_agent.
const selectEvents = `SELECT seq, at, source, type, agent_id, session_id, payload FROM events WHERE agent_id = ?`

func (d *DB) Events(ctx context.Context, agentID string, before int64, limit int) ([]store.Event, error) {
	if before <= 0 {
		before = math.MaxInt64
	}
	return d.events(ctx, "load the events of "+agentID, selectEvents+` AND seq < ? ORDER BY seq DESC LIMIT ?`, agentID, before, limit)
}

func (d *DB) Lifecycle(ctx context.Context, agentID string) ([]store.Event, error) {
	types := strings.TrimSuffix(strings.Repeat("?, ", len(store.LifecycleEvents)), ", ")
	args := make([]any, 0, 1+len(store.LifecycleEvents))
	args = append(args, agentID)
	for _, t := range store.LifecycleEvents {
		args = append(args, t)
	}
	events, err := d.events(ctx, "load the lifecycle of "+agentID,
		selectEvents+` AND type IN (`+types+`) ORDER BY seq DESC LIMIT `+strconv.Itoa(maxLifecycle), args...)
	slices.Reverse(events)
	return events, err
}

func (d *DB) EventsAfter(ctx context.Context, after int64, since time.Time, limit int) ([]store.Event, error) {
	return d.events(ctx, "load the events since", `SELECT seq, at, source, type, agent_id, session_id, payload FROM events
		WHERE seq > ? AND at >= ? ORDER BY seq LIMIT ?`, after, ms(since), limit)
}

func (d *DB) LastSeq(ctx context.Context) (int64, error) {
	var seq int64
	if err := d.reader.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&seq); err != nil {
		return 0, fmt.Errorf("read the newest event: %w", err)
	}
	return seq, nil
}

func (d *DB) CardFields(ctx context.Context, agentID string) ([]store.CardField, error) {
	what := "load the card of " + agentID
	rows, err := d.reader.QueryContext(ctx, `SELECT field, value, author, at, version FROM card_fields WHERE agent_id = ?`, agentID)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	var out []store.CardField
	for rows.Next() {
		var (
			f      store.CardField
			author string
			at     int64
		)
		if err := rows.Scan(&f.Name, &f.Value, &author, &at, &f.Version); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		f.By, f.At = model.Author(author), fromMS(at)
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

func (d *DB) CardVersions(ctx context.Context, agentID string, limit int) ([]store.CardVersion, error) {
	what := "load the versions of the card of " + agentID
	rows, err := d.reader.QueryContext(ctx, `SELECT version, author, at, fields FROM card_versions
		WHERE agent_id = ? ORDER BY version DESC LIMIT ?`, agentID, limit)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	var out []store.CardVersion
	for rows.Next() {
		var (
			v              store.CardVersion
			author, fields string
			at             int64
		)
		if err := rows.Scan(&v.Version, &author, &at, &fields); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		if err := json.Unmarshal([]byte(fields), &v.Fields); err != nil {
			return nil, fmt.Errorf("%s: version %d: %w", what, v.Version, err)
		}
		v.AgentID, v.By, v.At = agentID, model.Author(author), fromMS(at)
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

// selectLastActivities finds, through events_agent, the newest event of each
// agent with a live run that says what the run was doing.
const selectLastActivities = `SELECT seq, at, source, type, agent_id, session_id, payload FROM events WHERE seq IN (
	SELECT (SELECT e.seq FROM events e WHERE e.agent_id = r.agent_id AND e.type IN (?, ?, ?) ORDER BY e.seq DESC LIMIT 1)
	FROM runs r WHERE r.ended_at IS NULL)`

func (d *DB) LastActivities(ctx context.Context) (map[string]store.Event, error) {
	events, err := d.events(ctx, "load what the agents were last seen doing", selectLastActivities,
		store.EventAdopted, store.EventRunStarted, store.EventActivity)
	if err != nil {
		return nil, err
	}
	out := make(map[string]store.Event, len(events))
	for _, e := range events {
		out[e.AgentID] = e
	}
	return out, nil
}

// events runs query and scans its events; what names the read in errors.
func (d *DB) events(ctx context.Context, what, query string, args ...any) ([]store.Event, error) {
	rows, err := d.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	var out []store.Event
	for rows.Next() {
		var (
			e               store.Event
			at              int64
			source, payload string
		)
		if err := rows.Scan(&e.Seq, &at, &source, &e.Type, &e.AgentID, &e.SessionID, &payload); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		e.At, e.Source, e.Payload = fromMS(at), store.Source(source), json.RawMessage(payload)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

// keys runs query and returns its single text column; what names the read
// in errors.
func (d *DB) keys(ctx context.Context, what, query string, args ...any) ([]string, error) {
	rows, err := d.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		out = append(out, key)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

func (d *DB) Request(ctx context.Context, key string) (store.Request, error) {
	var (
		r        store.Request
		at       int64
		response string
	)
	err := d.reader.QueryRowContext(ctx, `SELECT key, agent_id, action, hash, response, at FROM action_requests WHERE key = ?`, key).
		Scan(&r.Key, &r.AgentID, &r.Action, &r.Hash, &response, &at)
	if err != nil {
		return store.Request{}, notFound(err, "request "+key)
	}
	r.Response, r.At = []byte(response), fromMS(at)
	return r, nil
}

const operationColumns = `id, key, kind, agent_id, run_key, run_id, hash, prompt_hash, command, fresh, save, version,
	from_host, from_runtime, to_host, to_runtime, state, detail, created_at, deadline, ended_at`

// scanOperation scans operationColumns.
func scanOperation(s scanner) (store.Operation, error) {
	var (
		o                 store.Operation
		state             string
		created           int64
		deadline, endedAt sql.NullInt64
	)
	err := s.Scan(&o.ID, &o.Key, &o.Kind, &o.AgentID, &o.RunKey, &o.RunID, &o.Hash, &o.PromptHash, &o.Command, &o.Fresh, &o.Save, &o.Version,
		&o.FromHost, &o.FromRuntime, &o.ToHost, &o.ToRuntime, &state, &o.Detail, &created, &deadline, &endedAt)
	if err != nil {
		return store.Operation{}, err
	}
	o.State, o.CreatedAt = model.OperationState(state), fromMS(created)
	if deadline.Valid {
		o.Deadline = fromMS(deadline.Int64)
	}
	if endedAt.Valid {
		o.EndedAt = fromMS(endedAt.Int64)
	}
	return o, nil
}

func (d *DB) Operation(ctx context.Context, id string) (store.Operation, error) {
	o, err := scanOperation(d.reader.QueryRowContext(ctx, `SELECT `+operationColumns+` FROM operations WHERE id = ?`, id))
	if err != nil {
		return store.Operation{}, notFound(err, "operation "+id)
	}
	return o, nil
}

func (d *DB) OperationByKey(ctx context.Context, key string) (store.Operation, error) {
	o, err := scanOperation(d.reader.QueryRowContext(ctx, `SELECT `+operationColumns+` FROM operations WHERE key = ?`, key))
	if err != nil {
		return store.Operation{}, notFound(err, "the operation of key "+key)
	}
	return o, nil
}

func (d *DB) OpenOperations(ctx context.Context) ([]store.Operation, error) {
	rows, err := d.reader.QueryContext(ctx, `SELECT `+operationColumns+` FROM operations
		WHERE state IN ('typing', 'sent', 'starting', 'waiting', 'saving', 'ending') ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("load the open operations: %w", err)
	}
	defer rows.Close()
	var out []store.Operation
	for rows.Next() {
		o, err := scanOperation(rows)
		if err != nil {
			return nil, fmt.Errorf("load the open operations: %w", err)
		}
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load the open operations: %w", err)
	}
	return out, nil
}

const hostedColumns = `run_id, agent_id, dir, args, server, state, turn, ending, created_at, ended_at, harness`

// scanHosted scans hostedColumns.
func scanHosted(s scanner) (store.Hosted, error) {
	var (
		h           store.Hosted
		args, state string
		created     int64
		ended       sql.NullInt64
	)
	if err := s.Scan(&h.RunID, &h.AgentID, &h.Dir, &args, &h.Server, &state, &h.Turn, &h.Ending, &created, &ended, &h.Harness); err != nil {
		return store.Hosted{}, err
	}
	if err := json.Unmarshal([]byte(args), &h.Args); err != nil {
		return store.Hosted{}, fmt.Errorf("the arguments of run %s: %w", h.RunID, err)
	}
	h.State, h.CreatedAt = store.HostedState(state), fromMS(created)
	if ended.Valid {
		h.EndedAt = fromMS(ended.Int64)
	}
	return h, nil
}

func (d *DB) LiveHosted(ctx context.Context) ([]store.Hosted, error) {
	return d.hosted(ctx, "load the live hosted runs", `SELECT `+hostedColumns+` FROM hosted WHERE state = 'live' ORDER BY created_at, run_id`)
}

func (d *DB) HostedIn(ctx context.Context, dir string) ([]store.Hosted, error) {
	return d.hosted(ctx, "load the hosted runs of a folder", `SELECT `+hostedColumns+` FROM hosted WHERE dir = ? ORDER BY created_at, run_id`, dir)
}

// hosted runs query and scans its hosted runs; what names the read.
func (d *DB) hosted(ctx context.Context, what, query string, args ...any) ([]store.Hosted, error) {
	rows, err := d.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	var out []store.Hosted
	for rows.Next() {
		h, err := scanHosted(rows)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

func (d *DB) LastHosted(ctx context.Context, agentID string) (store.Hosted, error) {
	h, err := scanHosted(d.reader.QueryRowContext(ctx, `SELECT `+hostedColumns+` FROM hosted
		WHERE agent_id = ? ORDER BY created_at DESC, run_id DESC LIMIT 1`, agentID))
	if err != nil {
		return store.Hosted{}, notFound(err, "the hosted runs of "+agentID)
	}
	return h, nil
}

func (d *DB) SkippedHosted(ctx context.Context) ([]string, error) {
	return d.keys(ctx, "load the live runs of skipped resumes", `SELECT h.run_id FROM hosted h
		JOIN operations o ON o.run_id = h.run_id AND o.kind = 'resume' AND o.state = 'skipped'
		WHERE h.state = 'live' ORDER BY h.created_at, h.run_id`)
}

func (d *DB) HostLogs(ctx context.Context) ([]store.HostLog, error) {
	rows, err := d.reader.QueryContext(ctx, `SELECT host, node, epoch, seq, at FROM host_logs ORDER BY host`)
	if err != nil {
		return nil, fmt.Errorf("read the hosts' logs: %w", err)
	}
	defer rows.Close()
	var out []store.HostLog
	for rows.Next() {
		var (
			l  store.HostLog
			at int64
		)
		if err := rows.Scan(&l.Host, &l.Node, &l.Epoch, &l.Seq, &at); err != nil {
			return nil, fmt.Errorf("read the hosts' logs: %w", err)
		}
		l.At = fromMS(at)
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the hosts' logs: %w", err)
	}
	return out, nil
}

// Write runs fn in one IMMEDIATE transaction, committing unless it fails.
func (d *DB) Write(ctx context.Context, fn func(store.Tx) error) error {
	return d.write(ctx, func(t txn) error { return fn(t) })
}

func (d *DB) write(ctx context.Context, fn func(txn) error) error {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin a write: %w", err)
	}
	if err := fn(txn{ctx: ctx, tx: tx}); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit a write: %w", err)
	}
	d.writeGen.Add(1)
	return nil
}

// Prune drops events and hosted runs that ended over 30 days ago, and the
// kept arguments of runs that ended as long ago, along with their hosted
// runs': they can hold option values (a system prompt, an MCP server's
// configuration), and resuming an agent ended a month ago doesn't need
// them. In keep, the chief of staff's home, each agent's newest hosted run
// stays however old, since only its folder marks an agent as the chief's.
// Card writes go once older than 30 days and not among the last 50. It also
// drops idempotency keys and operations that ended over a day ago, and the
// daily tables' rows for days older than 400 (pruneStats).
func (d *DB) Prune(ctx context.Context, now time.Time, keep string) error {
	return d.write(ctx, func(t txn) error {
		if err := t.pruneStats(now); err != nil {
			return err
		}
		if _, err := t.exec("prune events", `DELETE FROM events WHERE at < ?`, ms(now.Add(-eventRetention))); err != nil {
			return err
		}
		if _, err := t.exec("prune the versions of cards", `DELETE FROM card_versions WHERE at < ?
			AND version <= (SELECT MAX(kept.version) FROM card_versions kept WHERE kept.agent_id = card_versions.agent_id) - ?`,
			ms(now.Add(-eventRetention)), cardVersionsKept); err != nil {
			return err
		}
		if _, err := t.exec("prune hosted runs", `DELETE FROM hosted WHERE ended_at < ?
			AND NOT (dir = ? AND agent_id <> '' AND created_at = (SELECT MAX(kept.created_at) FROM hosted kept
				WHERE kept.agent_id = hosted.agent_id AND kept.dir = hosted.dir))`,
			ms(now.Add(-eventRetention)), keep); err != nil {
			return err
		}
		if _, err := t.exec("prune proposals", `DELETE FROM proposals WHERE ended_at < ?
			AND NOT (kind IN ('lesson', 'library') AND state IN ('accepted', 'declined'))`, ms(now.Add(-store.ProposalRetention))); err != nil {
			return err
		}
		if _, err := t.exec("prune what attn told the chief", `DELETE FROM chief_wakes WHERE over_at < ?`, ms(now.Add(-store.WakeRetention))); err != nil {
			return err
		}
		if _, err := t.exec("prune the arguments of runs", `UPDATE runs SET args = NULL WHERE args IS NOT NULL AND ended_at < ?`,
			ms(now.Add(-eventRetention))); err != nil {
			return err
		}
		if _, err := t.exec("prune requests", `DELETE FROM action_requests WHERE at < ?`, ms(now.Add(-requestRetention))); err != nil {
			return err
		}
		_, err := t.exec("prune operations", `DELETE FROM operations WHERE ended_at < ?`, ms(now.Add(-requestRetention)))
		return err
	})
}

// txn is a write transaction.
type txn struct {
	ctx context.Context
	tx  *sql.Tx
}

func (t txn) exec(what, query string, args ...any) (sql.Result, error) {
	res, err := t.tx.ExecContext(t.ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return res, nil
}

func (t txn) PutAgent(a store.Agent) error {
	_, err := t.exec("save agent "+a.ID, `INSERT INTO agents (`+agentColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET
			kind = excluded.kind, cwd = excluded.cwd, title = excluded.title, title_source = excluded.title_source,
			session_id = excluded.session_id, intent = excluded.intent, waiting_on = excluded.waiting_on,
			note = excluded.note, until_at = excluded.until_at, intent_at = excluded.intent_at, intent_by = excluded.intent_by,
			seen_through = excluded.seen_through, attention_seq = excluded.attention_seq, due = excluded.due,
			exit = excluded.exit, resume_failed = excluded.resume_failed, begun = excluded.begun,
			card_seen = excluded.card_seen, seen_at = excluded.seen_at`,
		a.ID, a.Host, ms(a.CreatedAt), a.Kind, a.Cwd, a.Title, string(a.TitleSource), a.SessionID,
		string(a.Intent.Kind), string(a.Intent.WaitingOn), a.Intent.Note, nullMS(a.Intent.Until), ms(a.Intent.At), string(a.Intent.By),
		a.SeenThrough, a.AttentionSeq, a.Due, string(a.Exit), a.ResumeFailed, a.Begun, a.CardSeen, nullMS(a.SeenAt), a.Harness)
	return err
}

// PutCardField stores f as agent id's card field f.Name, as last written.
func (t txn) PutCardField(id string, f store.CardField) error {
	_, err := t.exec("save the "+f.Name+" of the card of "+id, `INSERT INTO card_fields (agent_id, field, value, author, at, version)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (agent_id, field) DO UPDATE SET
			value = excluded.value, author = excluded.author, at = excluded.at, version = excluded.version`,
		id, f.Name, f.Value, string(f.By), ms(f.At), f.Version)
	return err
}

// PutCardVersion stores v, its fields as a JSON array.
func (t txn) PutCardVersion(v store.CardVersion) error {
	what := fmt.Sprintf("save version %d of the card of %s", v.Version, v.AgentID)
	fields, err := json.Marshal(v.Fields)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	_, err = t.exec(what, `INSERT INTO card_versions (agent_id, version, author, at, fields) VALUES (?, ?, ?, ?, ?)`,
		v.AgentID, v.Version, string(v.By), ms(v.At), string(fields))
	return err
}

// PutRun stores r, keeping a run that came back after ending as the same
// run with its original start, and assigns it to r.AgentID: a job a
// session parked belongs to the session's agent until unparked, then to
// itself.
func (t txn) PutRun(r store.Run) error {
	_, err := t.exec("save run "+r.Key, `INSERT INTO runs (key, agent_id, pid, started_at, ended_at) VALUES (?, ?, ?, ?, NULL)
		ON CONFLICT (key) DO UPDATE SET agent_id = excluded.agent_id, pid = excluded.pid, ended_at = NULL`,
		r.Key, r.AgentID, r.PID, ms(r.StartedAt))
	return err
}

func (t txn) EndRun(key string, at time.Time) error {
	_, err := t.exec("end run "+key, `UPDATE runs SET ended_at = ? WHERE key = ?`, ms(at), key)
	return err
}

// PutRunArgs stores args, as a JSON array, on run key, which this write or
// an earlier one recorded.
func (t txn) PutRunArgs(key string, args []string) error {
	if args == nil {
		args = []string{}
	}
	b, err := json.Marshal(args)
	if err != nil {
		return fmt.Errorf("save the arguments of run %s: %w", key, err)
	}
	_, err = t.exec("save the arguments of run "+key, `UPDATE runs SET args = ? WHERE key = ?`, string(b), key)
	return err
}

// MergeAgent moves everything of from's to into, including its card if
// into's was never written, then drops from and its leftovers. Events keep
// their seqs, times and sessions, so the log still says what happened,
// now attributed to the right agent.
func (t txn) MergeAgent(from, into string) error {
	what := "merge agent " + from + " into " + into
	if from == into {
		return fmt.Errorf("%s: an agent can't merge into itself", what)
	}
	for _, move := range []string{
		`UPDATE runs SET agent_id = ? WHERE agent_id = ?`,
		`UPDATE conversations SET agent_id = ? WHERE agent_id = ?`,
		`UPDATE events SET agent_id = ? WHERE agent_id = ?`,
		`UPDATE action_requests SET agent_id = ? WHERE agent_id = ?`,
		`UPDATE operations SET agent_id = ? WHERE agent_id = ?`,
		`UPDATE hosted SET agent_id = ? WHERE agent_id = ?`,
		`UPDATE chief_desks SET agent_id = ? WHERE agent_id = ?`,
		`UPDATE proposals SET agent_id = ? WHERE agent_id = ?`,
		`UPDATE tasks SET agent_id = ? WHERE agent_id = ?`,
		`UPDATE kept_transcripts SET agent_id = ? WHERE agent_id = ?`,
	} {
		if _, err := t.exec(what, move, into, from); err != nil {
			return err
		}
	}
	for _, move := range []string{
		`UPDATE card_fields SET agent_id = ? WHERE agent_id = ? AND NOT EXISTS (SELECT 1 FROM card_fields WHERE agent_id = ?)`,
		`UPDATE card_versions SET agent_id = ? WHERE agent_id = ? AND NOT EXISTS (SELECT 1 FROM card_versions WHERE agent_id = ?)`,
	} {
		if _, err := t.exec(what, move, into, from, into); err != nil {
			return err
		}
	}
	for _, drop := range []string{
		`DELETE FROM card_fields WHERE agent_id = ?`,
		`DELETE FROM card_versions WHERE agent_id = ?`,
		`DELETE FROM agents WHERE id = ?`,
	} {
		if _, err := t.exec(what, drop, from); err != nil {
			return err
		}
	}
	return nil
}

func (t txn) PutConversation(sessionID, agentID string, at time.Time) error {
	_, err := t.exec("save conversation "+sessionID, `INSERT INTO conversations (session_id, agent_id, started_at) VALUES (?, ?, ?)
		ON CONFLICT (session_id) DO NOTHING`, sessionID, agentID, ms(at))
	return err
}

func (t txn) Append(e store.Event) (int64, error) {
	res, err := t.exec("append event", `INSERT INTO events (at, source, type, v, agent_id, session_id, payload) VALUES (?, ?, ?, 1, ?, ?, ?)`,
		ms(e.At), string(e.Source), e.Type, e.AgentID, e.SessionID, string(e.Payload))
	if err != nil {
		return 0, err
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("append event: %w", err)
	}
	return seq, nil
}

func (t txn) PutRequest(r store.Request) error {
	_, err := t.exec("save request", `INSERT INTO action_requests (key, agent_id, action, hash, response, at) VALUES (?, ?, ?, ?, ?, ?)`,
		r.Key, r.AgentID, r.Action, r.Hash, string(r.Response), ms(r.At))
	return err
}

func (t txn) PutOperation(o store.Operation) error {
	_, err := t.exec("save operation "+o.ID, `INSERT INTO operations (`+operationColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET
			agent_id = excluded.agent_id, run_key = excluded.run_key, fresh = excluded.fresh, version = excluded.version,
			state = excluded.state, detail = excluded.detail, deadline = excluded.deadline, ended_at = excluded.ended_at`,
		o.ID, o.Key, o.Kind, o.AgentID, o.RunKey, o.RunID, o.Hash, o.PromptHash, o.Command, o.Fresh, o.Save, o.Version,
		o.FromHost, string(o.FromRuntime), o.ToHost, string(o.ToRuntime),
		string(o.State), o.Detail, ms(o.CreatedAt), nullMS(o.Deadline), nullMS(o.EndedAt))
	return err
}

// PutHosted stores h's current state: its agent once the poll finds it,
// its server once a listing shows it, its state, its turn, and whether
// attn is ending it. Its harness, folder and arguments come from its first
// write.
func (t txn) PutHosted(h store.Hosted) error {
	args, err := json.Marshal(h.Args)
	if err != nil {
		return fmt.Errorf("save hosted run %s: %w", h.RunID, err)
	}
	if h.Args == nil {
		args = []byte("[]")
	}
	_, err = t.exec("save hosted run "+h.RunID, `INSERT INTO hosted (`+hostedColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (run_id) DO UPDATE SET
			agent_id = excluded.agent_id, server = excluded.server, state = excluded.state,
			turn = excluded.turn, ending = excluded.ending, ended_at = excluded.ended_at`,
		h.RunID, h.AgentID, h.Dir, string(args), h.Server, string(h.State), h.Turn, h.Ending, ms(h.CreatedAt), nullMS(h.EndedAt), h.Harness)
	if err != nil || h.AgentID == "" {
		return err
	}
	_, err = t.exec("name a desk's agent", `UPDATE chief_desks SET agent_id = ? WHERE run_id = ? AND agent_id = ''`, h.AgentID, h.RunID)
	return err
}

func (t txn) PutHostLog(l store.HostLog) error {
	_, err := t.exec("save where attn stands in "+l.Host+"'s log", `INSERT INTO host_logs (host, node, epoch, seq, at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (host) DO UPDATE SET node = excluded.node, epoch = excluded.epoch, seq = excluded.seq, at = excluded.at`,
		l.Host, l.Node, l.Epoch, l.Seq, ms(l.At))
	return err
}

func (t txn) DropHostLog(host string) error {
	_, err := t.exec("forget where attn stands in "+host+"'s log", `DELETE FROM host_logs WHERE host = ?`, host)
	return err
}

// notFound turns sql.ErrNoRows into store.ErrNotFound naming what.
func notFound(err error, what string) error {
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%s: %w", what, store.ErrNotFound)
	}
	return fmt.Errorf("read %s: %w", what, err)
}

// Times are stored as Unix milliseconds and read back in local time
// without a monotonic reading, so a time round-tripped through the
// database compares equal to the original.
func ms(t time.Time) int64 { return t.UnixMilli() }

func fromMS(v int64) time.Time { return time.UnixMilli(v) }

func nullMS(t time.Time) sql.NullInt64 {
	if t.IsZero() {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: ms(t), Valid: true}
}
