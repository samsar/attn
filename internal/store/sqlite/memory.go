package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

// The chief's memory: notes appended at their scope's next place, the
// summaries they complete made due in the same write, recall through the
// FTS5 index the triggers of migration 19 keep, and forgets that leave a
// note's words in no row, summary, index segment or free page (with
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

func (d *DB) AddNotes(ctx context.Context, notes []store.NewNote, handed *store.Handed) ([]store.MemoryNote, []bool, error) {
	kept := make([]store.MemoryNote, 0, len(notes))
	repeat := make([]bool, 0, len(notes))
	err := d.write(ctx, func(t txn) error {
		kept, repeat = kept[:0], repeat[:0]
		for _, n := range notes {
			k, again, err := t.addNote(n)
			if err != nil {
				return err
			}
			kept, repeat = append(kept, k), append(repeat, again)
		}
		if handed == nil {
			return nil
		}
		_, err := t.exec("move the desk's handoff on", `UPDATE chief_desks SET handed_at = ?, handed_id = ? WHERE run_id = ?`,
			ms(handed.At), handed.ID, handed.Run)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	return kept, repeat, nil
}

// addNote appends n at its scope's next place, unless one of the scope's
// last repeatWindow says the same, and makes due the summaries it
// completes.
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
	for _, node := range memory.Due(next) {
		if _, err := t.exec(what, `INSERT INTO memory_nodes (scope, level, idx, due_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (scope, level, idx) DO UPDATE SET text = '', stale = 1, gen = gen + 1, due_at = excluded.due_at, refused = 0`,
			string(n.Scope), node.Level, node.Idx, ms(n.At)); err != nil {
			return store.MemoryNote{}, false, err
		}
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

func (d *DB) Log(ctx context.Context, scope memory.Scope) (memory.Log, error) {
	const what = "read a scope's memory"
	notes, err := d.notes(ctx, what, `SELECT `+noteColumns+` FROM memory_notes WHERE scope = ? ORDER BY pos`, string(scope))
	if err != nil {
		return memory.Log{}, err
	}
	l := memory.Log{Scope: scope, Notes: make([]memory.Note, 0, len(notes)), Nodes: map[memory.Node]memory.Summary{}}
	for _, n := range notes {
		l.Notes = append(l.Notes, n.Note)
	}
	rows, err := d.reader.QueryContext(ctx, `SELECT level, idx, text, stale FROM memory_nodes WHERE scope = ?`, string(scope))
	if err != nil {
		return memory.Log{}, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			node  memory.Node
			text  string
			stale bool
		)
		if err := rows.Scan(&node.Level, &node.Idx, &text, &stale); err != nil {
			return memory.Log{}, fmt.Errorf("%s: %w", what, err)
		}
		l.Nodes[node] = memory.Summary{Text: text, Merged: !stale}
	}
	if err := rows.Err(); err != nil {
		return memory.Log{}, fmt.Errorf("%s: %w", what, err)
	}
	return l, nil
}

func (d *DB) WakeLines(ctx context.Context, scope memory.Scope, through, budget int) ([]memory.Line, error) {
	const what = "read memory's wake view"
	if budget <= 0 {
		return nil, nil
	}
	tx, err := d.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer tx.Rollback() //nolint:errcheck // it only read: there is nothing to undo

	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(pos) + 1, 0) FROM memory_notes WHERE scope = ?`, string(scope)).Scan(&n); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	if through >= 0 && through < n {
		n = through
	}
	if n <= 0 {
		return nil, nil
	}
	predicted := memory.PredictNodes(n, budget)
	prefetched := make(map[memory.Node]memory.Summary, len(predicted))
	prefetchedSet := make(map[memory.Node]bool, len(predicted))
	if len(predicted) > 0 {
		var qb strings.Builder
		qb.WriteString(`WITH want(l, i) AS (VALUES `)
		for i, nd := range predicted {
			prefetchedSet[nd] = true
			if i > 0 {
				qb.WriteByte(',')
			}
			fmt.Fprintf(&qb, "(%d,%d)", nd.Level, nd.Idx)
		}
		qb.WriteString(`) SELECT n.level, n.idx, n.text, n.stale FROM want w JOIN memory_nodes n ON n.scope = ? AND n.level = w.l AND n.idx = w.i`)
		rows, err := tx.QueryContext(ctx, qb.String(), string(scope))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		for rows.Next() {
			var (
				nd    memory.Node
				text  string
				stale bool
			)
			if err := rows.Scan(&nd.Level, &nd.Idx, &text, &stale); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("%s: %w", what, err)
			}
			prefetched[nd] = memory.Summary{Text: text, Merged: !stale}
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
	}

	var nodeStmt *sql.Stmt
	defer func() {
		if nodeStmt != nil {
			_ = nodeStmt.Close()
		}
	}()

	fetchSummary := func(node memory.Node) (memory.Summary, error) {
		if prefetchedSet[node] {
			return prefetched[node], nil
		}
		if nodeStmt == nil {
			var err error
			nodeStmt, err = tx.PrepareContext(ctx, `SELECT text, stale FROM memory_nodes WHERE scope = ? AND level = ? AND idx = ?`)
			if err != nil {
				return memory.Summary{}, fmt.Errorf("%s: %w", what, err)
			}
		}
		var (
			text  string
			stale bool
		)
		err := nodeStmt.QueryRowContext(ctx, string(scope), node.Level, node.Idx).Scan(&text, &stale)
		if errors.Is(err, sql.ErrNoRows) {
			return memory.Summary{}, nil
		}
		if err != nil {
			return memory.Summary{}, fmt.Errorf("%s: %w", what, err)
		}
		return memory.Summary{Text: text, Merged: !stale}, nil
	}
	fetchNotes := func(positions []int) (map[int]memory.Note, error) {
		return fetchNotesByPos(ctx, tx, what, scope, positions)
	}
	return memory.BuildView(n, budget, fetchSummary, fetchNotes)
}

func (d *DB) ZoomLines(ctx context.Context, scope memory.Scope, node memory.Node) ([]memory.Line, error) {
	const what = "zoom a memory summary"
	if node.Level < 1 || node.Idx < 0 {
		return nil, fmt.Errorf("%w: %s holds no summary %s", store.ErrNotFound, scope, node)
	}
	tx, err := d.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer tx.Rollback() //nolint:errcheck // it only read: there is nothing to undo

	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(pos) + 1, 0) FROM memory_notes WHERE scope = ?`, string(scope)).Scan(&n); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	if _, hi := node.Span(); hi > n {
		return nil, fmt.Errorf("%w: %s holds no summary %s", store.ErrNotFound, scope, node)
	}
	a, b := node.Children()
	children := []memory.Node{a, b}
	var positions []int
	for _, c := range children {
		lo, hi := c.Span()
		positions = append(positions, lo)
		if hi-1 != lo {
			positions = append(positions, hi-1)
		}
	}
	slices.Sort(positions)
	positions = slices.Compact(positions)
	notes, err := fetchNotesByPos(ctx, tx, what, scope, positions)
	if err != nil {
		return nil, err
	}
	out := make([]memory.Line, 2)
	for i, c := range children {
		var sum memory.Summary
		if c.Level > 0 {
			var (
				text  string
				stale bool
			)
			err := tx.QueryRowContext(ctx, `SELECT text, stale FROM memory_nodes WHERE scope = ? AND level = ? AND idx = ?`,
				string(scope), c.Level, c.Idx).Scan(&text, &stale)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, fmt.Errorf("%s: %w", what, err)
			}
			if err == nil {
				sum = memory.Summary{Text: text, Merged: !stale}
			}
		}
		lo, hi := c.Span()
		out[i] = memory.LineFrom(c, notes[lo], notes[hi-1], sum)
	}
	return out, nil
}

func fetchNotesByPos(ctx context.Context, tx *sql.Tx, what string, scope memory.Scope, positions []int) (map[int]memory.Note, error) {
	if len(positions) == 0 {
		return map[int]memory.Note{}, nil
	}
	raw, err := json.Marshal(positions)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT pos, at, source, text, forgotten_at FROM memory_notes
		WHERE scope = ? AND pos IN (SELECT value FROM json_each(?))`, string(scope), string(raw))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	out := make(map[int]memory.Note, len(positions))
	for rows.Next() {
		var (
			n         memory.Note
			at        int64
			source    string
			forgotten sql.NullInt64
		)
		if err := rows.Scan(&n.Pos, &at, &source, &n.Text, &forgotten); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		n.At, n.Source, n.Forgotten = fromMS(at), memory.Source(source), forgotten.Valid
		out[n.Pos] = n
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

func (d *DB) MemoryStats(ctx context.Context) (store.MemoryStats, error) {
	const what = "read memory's numbers"
	var st store.MemoryStats
	rows, err := d.reader.QueryContext(ctx, `SELECT scope, COUNT(*), COUNT(forgotten_at) FROM memory_notes GROUP BY scope ORDER BY scope`)
	if err != nil {
		return store.MemoryStats{}, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			c     store.ScopeCount
			scope string
		)
		if err := rows.Scan(&scope, &c.Notes, &c.Forgotten); err != nil {
			return store.MemoryStats{}, fmt.Errorf("%s: %w", what, err)
		}
		c.Scope = memory.Scope(scope)
		st.Scopes = append(st.Scopes, c)
	}
	if err := rows.Err(); err != nil {
		return store.MemoryStats{}, fmt.Errorf("%s: %w", what, err)
	}
	var oldest, merged sql.NullInt64
	if err := d.reader.QueryRowContext(ctx, `SELECT COUNT(*), MIN(due_at) FROM memory_nodes WHERE stale = 1`).Scan(&st.Due, &oldest); err != nil {
		return store.MemoryStats{}, fmt.Errorf("%s: %w", what, err)
	}
	if err := d.reader.QueryRowContext(ctx, `SELECT MAX(made_at) FROM memory_nodes WHERE model <> ''`).Scan(&merged); err != nil {
		return store.MemoryStats{}, fmt.Errorf("%s: %w", what, err)
	}
	if oldest.Valid {
		st.OldestDue = fromMS(oldest.Int64)
	}
	if merged.Valid {
		st.MergedAt = fromMS(merged.Int64)
	}
	return st, nil
}

func (d *DB) DueNodes(ctx context.Context, limit int) ([]store.DueNode, error) {
	const what = "read the summaries due"
	rows, err := d.reader.QueryContext(ctx, `SELECT scope, level, idx, gen, due_at, refused FROM memory_nodes WHERE stale = 1
		ORDER BY level, due_at, scope, idx LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	var out []store.DueNode
	for rows.Next() {
		var (
			n     store.DueNode
			scope string
			due   int64
		)
		if err := rows.Scan(&scope, &n.Node.Level, &n.Node.Idx, &n.Gen, &due, &n.Refused); err != nil {
			return nil, errors.Join(fmt.Errorf("%s: %w", what, err), rows.Close())
		}
		n.Scope, n.DueAt = memory.Scope(scope), fromMS(due)
		out = append(out, n)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	for i := range out {
		a, b := out[i].Node.Children()
		for j, c := range []memory.Node{a, b} {
			child, err := d.child(ctx, out[i].Scope, c)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", what, err)
			}
			out[i].Children[j] = child
		}
	}
	return out, nil
}

// child reads a due summary's half: a note at level 0, else a summary.
func (d *DB) child(ctx context.Context, scope memory.Scope, n memory.Node) (store.Child, error) {
	c := store.Child{Node: n}
	if n.Level == 0 {
		var forgotten sql.NullInt64
		err := d.reader.QueryRowContext(ctx, `SELECT text, forgotten_at FROM memory_notes WHERE scope = ? AND pos = ?`,
			string(scope), n.Idx).Scan(&c.Text, &forgotten)
		c.Merged, c.Forgotten = true, forgotten.Valid
		return c, err
	}
	var stale bool
	err := d.reader.QueryRowContext(ctx, `SELECT text, stale FROM memory_nodes WHERE scope = ? AND level = ? AND idx = ?`,
		string(scope), n.Level, n.Idx).Scan(&c.Text, &stale)
	c.Merged = !stale
	c.Forgotten = c.Merged && c.Text == memory.Forgotten
	return c, err
}

func (d *DB) Merge(ctx context.Context, merges, refused []store.Merge) (int, error) {
	landed := 0
	err := d.write(ctx, func(t txn) error {
		landed = 0
		for _, m := range merges {
			res, err := t.exec("merge a summary", `UPDATE memory_nodes SET text = ?, model = ?, made_at = ?, stale = 0, refused = 0
				WHERE scope = ? AND level = ? AND idx = ? AND gen = ? AND stale = 1`,
				m.Text, m.Model, ms(m.At), string(m.Scope), m.Node.Level, m.Node.Idx, m.Gen)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err == nil {
				landed += int(n)
			}
		}
		for _, m := range refused {
			if _, err := t.exec("count a refused summary", `UPDATE memory_nodes SET refused = refused + 1
				WHERE scope = ? AND level = ? AND idx = ? AND gen = ? AND stale = 1`,
				string(m.Scope), m.Node.Level, m.Node.Idx, m.Gen); err != nil {
				return err
			}
		}
		return nil
	})
	return landed, err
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
		var n int
		if err := t.tx.QueryRowContext(t.ctx, `SELECT MAX(pos) + 1 FROM memory_notes WHERE scope = ?`, string(scope)).Scan(&n); err != nil {
			return fmt.Errorf("forget a note: %w", err)
		}
		for _, node := range memory.Above(pos, n) {
			if err := t.unmerge(scope, node, at); err != nil {
				return err
			}
		}
		forgot = true
		return t.optimizeIndex()
	})
	return forgot, err
}

// unmerge makes node due again, its line emptied so no word of a forgotten
// note stays in it, or writes it forgotten where both its halves are.
func (t txn) unmerge(scope memory.Scope, node memory.Node, at time.Time) error {
	const what = "forget a note's summaries"
	a, b := node.Children()
	var both int
	var err error
	if node.Level == 1 {
		err = t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM memory_notes WHERE scope = ? AND pos IN (?, ?) AND forgotten_at IS NOT NULL`,
			string(scope), a.Idx, b.Idx).Scan(&both)
	} else {
		err = t.tx.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM memory_nodes WHERE scope = ? AND level = ? AND idx IN (?, ?)
			AND stale = 0 AND text = ?`, string(scope), a.Level, a.Idx, b.Idx, memory.Forgotten).Scan(&both)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if both == 2 {
		_, err := t.exec(what, `UPDATE memory_nodes SET text = ?, model = '', made_at = ?, stale = 0, gen = gen + 1, refused = 0
			WHERE scope = ? AND level = ? AND idx = ?`, memory.Forgotten, ms(at), string(scope), node.Level, node.Idx)
		return err
	}
	_, err = t.exec(what, `UPDATE memory_nodes SET text = '', stale = 1, gen = gen + 1, due_at = ?, refused = 0
		WHERE scope = ? AND level = ? AND idx = ?`, ms(at), string(scope), node.Level, node.Idx)
	return err
}

// optimizeIndex merges the index's segments into one, so a deleted note's
// words stay in no older segment.
func (t txn) optimizeIndex() error {
	_, err := t.exec("optimize memory's index", `INSERT INTO memory_fts (memory_fts) VALUES ('optimize')`)
	return err
}

func (d *DB) ForgetScope(ctx context.Context, scope memory.Scope) (int, error) {
	return d.forgetWhere(ctx, "forget a scope", `scope = ?`, string(scope))
}

func (d *DB) ForgetAll(ctx context.Context) (int, error) {
	return d.forgetWhere(ctx, "forget every note", `1`)
}

// forgetWhere deletes the notes and summaries where cond holds, and their
// words from the index. It returns the notes it took that were still kept:
// a note forgotten before keeps its row, but was counted by its own forget.
func (d *DB) forgetWhere(ctx context.Context, what, cond string, args ...any) (int, error) {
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
		if _, err := t.exec(what, `DELETE FROM memory_nodes WHERE `+cond, args...); err != nil {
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

const deskColumns = `run_id, agent_id, began_at, began_why, wake_through, handed_at, handed_id, handoff, handoff_why, before_memory, ended_at`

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
			c                  store.ChiefDesk
			began              int64
			why, handoff       string
			handed, ended      sql.NullInt64
			beforeMemoryNumber bool
		)
		if err := rows.Scan(&c.Run, &c.Agent, &began, &why, &c.WakeThrough, &handed, &c.HandedID, &handoff, &c.HandoffWhy,
			&beforeMemoryNumber, &ended); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		c.BeganAt, c.BeganWhy, c.Handoff, c.BeforeMemory = fromMS(began), model.BeganWhy(why), model.Handoff(handoff), beforeMemoryNumber
		if handed.Valid {
			c.HandedAt = fromMS(handed.Int64)
		}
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

func (d *DB) HandOff(ctx context.Context, run string, h model.Handoff, why string) error {
	return d.write(ctx, func(t txn) error {
		_, err := t.exec("record a desk's handoff", `UPDATE chief_desks SET handoff = ?, handoff_why = ? WHERE run_id = ?`, string(h), why, run)
		return err
	})
}

func (d *DB) ResumeChiefDesk(ctx context.Context, agent string, at time.Time) error {
	return d.write(ctx, func(t txn) error {
		_, err := t.exec("resume a desk", `UPDATE chief_desks SET began_at = ?, began_why = 'asked', ended_at = NULL WHERE agent_id = ?`,
			ms(at), agent)
		return err
	})
}

func (d *DB) HandoffLines(ctx context.Context) (map[string]int, error) {
	const what = "count the handoffs' notes"
	rows, err := d.reader.QueryContext(ctx, `SELECT substr(ref, 1, instr(ref, '#') - 1), COUNT(*) FROM memory_notes
		WHERE source = 'handoff' AND instr(ref, '#') > 1 GROUP BY 1`)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var (
			session string
			n       int
		)
		if err := rows.Scan(&session, &n); err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		out[session] = n
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return out, nil
}

func (d *DB) Looks(ctx context.Context) (store.Looks, error) {
	var (
		at   int64
		away sql.NullInt64
	)
	err := d.reader.QueryRowContext(ctx, `SELECT at, away_at FROM looks WHERE id = 1`).Scan(&at, &away)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return store.Looks{}, nil
	case err != nil:
		return store.Looks{}, fmt.Errorf("read your looks: %w", err)
	}
	l := store.Looks{At: fromMS(at)}
	if away.Valid {
		l.Away = fromMS(away.Int64)
	}
	return l, nil
}

// PutChiefDesk records a desk conversation as it begins; one recorded
// already is left as it is.
func (t txn) PutChiefDesk(c store.ChiefDesk) error {
	_, err := t.exec("record a desk", `INSERT INTO chief_desks (`+deskColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (run_id) DO NOTHING`,
		c.Run, c.Agent, ms(c.BeganAt), string(c.BeganWhy), c.WakeThrough, nullMS(c.HandedAt), c.HandedID, string(c.Handoff), c.HandoffWhy,
		c.BeforeMemory, nullMS(c.EndedAt))
	return err
}

// PutLooks stores your looks.
func (t txn) PutLooks(l store.Looks) error {
	_, err := t.exec("record your looks", `INSERT INTO looks (id, at, away_at) VALUES (1, ?, ?)
		ON CONFLICT (id) DO UPDATE SET at = excluded.at, away_at = excluded.away_at`, ms(l.At), nullMS(l.Away))
	return err
}
