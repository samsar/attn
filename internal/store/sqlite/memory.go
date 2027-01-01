package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

// The chief's memory: notes appended at their scope's next place, recall
// through the FTS5 index the triggers of migration 19 keep, and forgets that
// leave a note's words in no row, index segment or free page (with
// secure_delete on for every connection, and Checkpoint emptying the
// write-ahead log after).

// repeatWindow is how many of a scope's newest notes a note is compared
// with before it is added again: a client may retry a call.
const repeatWindow = 10

const noteColumns = `id, scope, pos, at, source, text, ref, forgotten_at`

func scanNote(s scanner) (store.MemoryNote, error) {
	var (
		n             store.MemoryNote
		scope, source string
		at            int64
		forgotten     sql.NullInt64
	)
	if err := s.Scan(&n.ID, &scope, &n.Pos, &at, &source, &n.Text, &n.Ref, &forgotten); err != nil {
		return store.MemoryNote{}, err
	}
	n.Scope, n.Source, n.At, n.Forgotten = memory.Scope(scope), memory.Source(source), fromMS(at), forgotten.Valid
	return n, nil
}

// notes runs query and scans its notes; what names the read in errors.
func (d *DB) notes(ctx context.Context, what, query string, args ...any) ([]store.MemoryNote, error) {
	rows, err := d.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	out := []store.MemoryNote{}
	for rows.Next() {
		n, err := scanNote(rows)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

func (d *DB) AddNote(ctx context.Context, n store.NewNote) (kept store.MemoryNote, repeat bool, err error) {
	err = d.write(ctx, func(t txn) (err error) {
		kept, repeat, err = t.addNote(n)
		return err
	})
	if err != nil {
		return store.MemoryNote{}, false, err
	}
	return kept, repeat, nil
}

// addNote appends n at its scope's next place, unless one of the scope's
// last repeatWindow says the same.
func (t txn) addNote(n store.NewNote) (store.MemoryNote, bool, error) {
	const what = "add a note"
	rows, err := t.tx.QueryContext(t.ctx, `SELECT `+noteColumns+` FROM memory_notes WHERE scope = ? ORDER BY pos DESC LIMIT ?`,
		string(n.Scope), repeatWindow)
	if err != nil {
		return store.MemoryNote{}, false, fmt.Errorf("%s: %w", what, err)
	}
	next := 0
	var same *store.MemoryNote
	for i := 0; rows.Next(); i++ {
		k, err := scanNote(rows)
		if err != nil {
			return store.MemoryNote{}, false, errors.Join(fmt.Errorf("%s: %w", what, err), rows.Close())
		}
		if i == 0 {
			next = k.Pos + 1
		}
		if same == nil && !k.Forgotten && k.Text == n.Text {
			same = &k
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return store.MemoryNote{}, false, fmt.Errorf("%s: %w", what, err)
	}
	if same != nil {
		if n.Source == memory.SourceYou && same.Source != n.Source { // you say so too: it is yours from now
			if _, err := t.exec(what, `UPDATE memory_notes SET source = ? WHERE id = ?`, string(n.Source), same.ID); err != nil {
				return store.MemoryNote{}, false, err
			}
			same.Source = n.Source
		}
		return *same, true, nil
	}
	res, err := t.exec(what, `INSERT INTO memory_notes (scope, pos, at, text, source, ref) VALUES (?, ?, ?, ?, ?, ?)`,
		string(n.Scope), next, ms(n.At), n.Text, string(n.Source), n.Ref)
	if err != nil {
		return store.MemoryNote{}, false, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return store.MemoryNote{}, false, fmt.Errorf("%s: %w", what, err)
	}
	note := store.MemoryNote{ID: id, Scope: n.Scope, Ref: n.Ref}
	note.Pos, note.At, note.Source, note.Text = next, fromMS(ms(n.At)), n.Source, n.Text
	return note, false, nil
}

func (d *DB) NoteCounts(ctx context.Context, since time.Time) (store.NoteCounts, error) {
	const what = "count the notes"
	c := store.NoteCounts{BySource: map[memory.Source]int{}}
	rows, err := d.reader.QueryContext(ctx, `SELECT source, COUNT(*) FROM memory_notes WHERE at >= ? GROUP BY source`, ms(since))
	if err != nil {
		return store.NoteCounts{}, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			source string
			n      int
		)
		if err := rows.Scan(&source, &n); err != nil {
			return store.NoteCounts{}, fmt.Errorf("%s: %w", what, err)
		}
		c.BySource[memory.Source(source)], c.Since = n, c.Since+n
	}
	if err := rows.Err(); err != nil {
		return store.NoteCounts{}, fmt.Errorf("%s: %w", what, err)
	}
	if err := d.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM memory_notes WHERE forgotten_at IS NULL`).Scan(&c.Kept); err != nil {
		return store.NoteCounts{}, fmt.Errorf("%s: %w", what, err)
	}
	return c, nil
}

func (d *DB) Notes(ctx context.Context, scope memory.Scope, before int64, limit int) ([]store.MemoryNote, error) {
	var (
		where []string
		args  []any
	)
	if scope != "" {
		where, args = append(where, `scope = ?`), append(args, string(scope))
	}
	if before != 0 {
		where, args = append(where, `id < ?`), append(args, before)
	}
	query := `SELECT ` + noteColumns + ` FROM memory_notes`
	if len(where) > 0 {
		query += ` WHERE ` + strings.Join(where, ` AND `)
	}
	return d.notes(ctx, "list the notes", query+` ORDER BY id DESC LIMIT ?`, append(args, limit)...)
}

func (d *DB) Recall(ctx context.Context, match string, scope memory.Scope, before int64, limit int) ([]store.MemoryNote, error) {
	if match == "" {
		return []store.MemoryNote{}, nil
	}
	where := []string{`memory_fts MATCH ?`}
	args := []any{match}
	if scope != "" {
		where, args = append(where, `n.scope = ?`), append(args, string(scope))
	}
	if before != 0 {
		where, args = append(where, `n.id < ?`), append(args, before)
	}
	return d.notes(ctx, "recall the notes", `SELECT n.id, n.scope, n.pos, n.at, n.source, n.text, n.ref, n.forgotten_at
		FROM memory_fts f JOIN memory_notes n ON n.id = f.rowid
		WHERE `+strings.Join(where, ` AND `)+` ORDER BY n.id DESC LIMIT ?`, append(args, limit)...)
}

func (d *DB) NewestNotes(ctx context.Context, scope memory.Scope, through, limit int) (notes []store.MemoryNote, older int, err error) {
	const what = "read a scope's newest notes"
	if through < 0 {
		through = math.MaxInt
	}
	const kept = ` FROM memory_notes WHERE scope = ? AND pos < ? AND forgotten_at IS NULL`
	notes, err = d.notes(ctx, what, `SELECT `+noteColumns+kept+` ORDER BY pos DESC LIMIT ?`, string(scope), through, limit)
	if err != nil || len(notes) < limit {
		return notes, 0, err
	}
	if len(notes) > 0 {
		through = notes[len(notes)-1].Pos
	}
	if err := d.reader.QueryRowContext(ctx, `SELECT COUNT(*)`+kept, string(scope), through).Scan(&older); err != nil {
		return nil, 0, fmt.Errorf("%s: %w", what, err)
	}
	return notes, older, nil
}

func (d *DB) NoteScopes(ctx context.Context) ([]store.ScopeCount, error) {
	const what = "count each scope's notes"
	rows, err := d.reader.QueryContext(ctx, `SELECT scope, COUNT(*), COUNT(forgotten_at) FROM memory_notes GROUP BY scope ORDER BY scope`)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	var out []store.ScopeCount
	for rows.Next() {
		var (
			c     store.ScopeCount
			scope string
		)
		if err := rows.Scan(&scope, &c.Notes, &c.Forgotten); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		c.Scope = memory.Scope(scope)
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

func (d *DB) Forget(ctx context.Context, scope memory.Scope, pos int, at time.Time) (bool, error) {
	forgot := false
	err := d.write(ctx, func(t txn) error {
		forgot = false
		var (
			id        int64
			forgotten sql.NullInt64
		)
		err := t.tx.QueryRowContext(t.ctx, `SELECT id, forgotten_at FROM memory_notes WHERE scope = ? AND pos = ?`,
			string(scope), pos).Scan(&id, &forgotten)
		switch {
		case err != nil:
			return notFound(err, fmt.Sprintf("note %s #%d", scope, pos))
		case forgotten.Valid:
			return nil
		}
		if _, err := t.exec("forget a note", `UPDATE memory_notes SET text = '', forgotten_at = ? WHERE id = ?`, ms(at), id); err != nil {
			return err
		}
		forgot = true
		return t.optimizeIndex()
	})
	return forgot, err
}

// forgetLessons takes the words out of the lessons you answered where cond
// holds (one you kept has none since): what is left says that one was, so that it
// isn't proposed again.
func (t txn) forgetLessons(cond string, args ...any) error {
	_, err := t.exec("forget lessons", `UPDATE proposals SET payload = '{}', why = '' WHERE kind = 'lesson' AND state <> 'open' AND `+cond, args...)
	return err
}

// PutNote keeps n.
func (t txn) PutNote(n store.NewNote) error {
	_, _, err := t.addNote(n)
	return err
}

// PutInstructions records v.
func (t txn) PutInstructions(v store.InstructionsVersion) error {
	_, err := t.exec("record the chief's instructions", `INSERT INTO chief_instructions (version, at, text, by, why) VALUES (?, ?, ?, ?, ?)`,
		v.Version, ms(v.At), v.Text, string(v.By), v.Why)
	return err
}

func (d *DB) NewestInstructions(ctx context.Context, most int) ([]store.InstructionsVersion, error) {
	const what = "read the chief's instructions"
	rows, err := d.reader.QueryContext(ctx, `SELECT version, at, text, by, why FROM chief_instructions ORDER BY version DESC LIMIT ?`, most)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	var out []store.InstructionsVersion
	for rows.Next() {
		var (
			v  store.InstructionsVersion
			at int64
			by string
		)
		if err := rows.Scan(&v.Version, &at, &v.Text, &by, &v.Why); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		v.At, v.By = fromMS(at), model.Author(by)
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

func (d *DB) TasksUnder(ctx context.Context, from, to time.Time) (store.TaskTally, error) {
	until := int64(math.MaxInt64)
	if !to.IsZero() {
		until = ms(to)
	}
	var n store.TaskTally
	if err := d.reader.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(yours_at), COALESCE(SUM(ended = 'dropped'), 0) FROM tasks
		WHERE created_at >= ? AND created_at < ? AND phase = 'ended' AND ended IN ('done', 'dropped')`, ms(from), until).Scan(&n.Ended, &n.Needed, &n.Dropped); err != nil {
		return store.TaskTally{}, fmt.Errorf("count the tasks under the chief's instructions: %w", err)
	}
	return n, nil
}

// optimizeIndex merges the index's segments into one, so a deleted note's
// words stay in no older segment.
func (t txn) optimizeIndex() error {
	_, err := t.exec("optimize memory's index", `INSERT INTO memory_fts (memory_fts) VALUES ('optimize')`)
	return err
}

func (d *DB) ForgetScope(ctx context.Context, scope memory.Scope) (int, error) {
	return d.forgetWhere(ctx, "forget a scope", `scope = ?`, `against = ?`, string(scope))
}

func (d *DB) ForgetAll(ctx context.Context) (int, error) {
	return d.forgetWhere(ctx, "forget every note", `1`, `1`)
}

// forgetWhere deletes the notes where cond holds, and their words from the
// index, and takes the words out of the lessons where lessons holds, on the same
// args. It returns the notes it took that were still kept:
// a note forgotten before keeps its row, but was counted by its own forget.
func (d *DB) forgetWhere(ctx context.Context, what, cond, lessons string, args ...any) (int, error) {
	took := 0
	err := d.write(ctx, func(t txn) error {
		took = 0
		if err := t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM memory_notes WHERE forgotten_at IS NULL AND (`+cond+`)`,
			args...).Scan(&took); err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		if _, err := t.exec(what, `DELETE FROM memory_notes WHERE `+cond, args...); err != nil {
			return err
		}
		if err := t.forgetLessons(lessons, args...); err != nil {
			return err
		}
		return t.optimizeIndex()
	})
	return took, err
}

// Checkpoint answers ErrCheckpointBusy at once while a reader holds the
// log: TRUNCATE waits out the busy timeout on the daemon's only
// connection, holding every write behind it.
func (d *DB) Checkpoint(ctx context.Context) (err error) {
	conn, err := d.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("checkpoint attn.db: %w", err)
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	if _, err := conn.ExecContext(ctx, `PRAGMA busy_timeout = 0`); err != nil {
		return fmt.Errorf("checkpoint attn.db: %w", err)
	}
	defer func() {
		if _, again := conn.ExecContext(context.WithoutCancel(ctx), `PRAGMA busy_timeout = `+busyTimeout); again != nil {
			// The pool drops a connection that would no longer wait, and opens
			// another with options.
			err = errors.Join(err, fmt.Errorf("checkpoint attn.db: %w", again), conn.Raw(func(any) error { return driver.ErrBadConn }))
		}
	}()
	var busy, log, done int
	if err := conn.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &log, &done); err != nil {
		return fmt.Errorf("checkpoint attn.db: %w", err)
	}
	if busy != 0 {
		return store.ErrCheckpointBusy
	}
	return nil
}

const deskColumns = `run_id, agent_id, began_at, wake_through, ended_at`

func (d *DB) ChiefDesks(ctx context.Context) ([]store.ChiefDesk, error) {
	const what = "read the chief's desks"
	rows, err := d.reader.QueryContext(ctx, `SELECT `+deskColumns+` FROM chief_desks ORDER BY began_at DESC, run_id DESC`)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	var out []store.ChiefDesk
	for rows.Next() {
		var (
			c     store.ChiefDesk
			began int64
			ended sql.NullInt64
		)
		if err := rows.Scan(&c.Run, &c.Agent, &began, &c.WakeThrough, &ended); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		c.BeganAt = fromMS(began)
		if ended.Valid {
			c.EndedAt = fromMS(ended.Int64)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

func (d *DB) EndChiefDesk(ctx context.Context, agent string, at time.Time) error {
	return d.write(ctx, func(t txn) error {
		_, err := t.exec("end a desk", `UPDATE chief_desks SET ended_at = ? WHERE agent_id = ? AND ended_at IS NULL`, ms(at), agent)
		return err
	})
}

func (d *DB) ResumeChiefDesk(ctx context.Context, agent string, at time.Time) error {
	return d.write(ctx, func(t txn) error {
		_, err := t.exec("resume a desk", `UPDATE chief_desks SET began_at = ?, ended_at = NULL WHERE agent_id = ?`, ms(at), agent)
		return err
	})
}

// PutChiefDesk records a desk conversation as it begins; one recorded
// already is left as it is.
func (t txn) PutChiefDesk(c store.ChiefDesk) error {
	_, err := t.exec("record a desk", `INSERT INTO chief_desks (`+deskColumns+`) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (run_id) DO NOTHING`, c.Run, c.Agent, ms(c.BeganAt), c.WakeThrough, nullMS(c.EndedAt))
	return err
}
