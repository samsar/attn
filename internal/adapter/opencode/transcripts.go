package opencode

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/samsar/attn/internal/gitcommit"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/textutil"
)

// An OpenCode agent's view: its messages as records, paged and followed;
// its subagents' sessions as its background work; and its facts since you
// looked. Every read is one short read transaction (db.go); a follow that
// finds nothing new reads two integers.
const (
	// defaultPage is a page's size unless fewer are asked for; maxPage is
	// the most one may ask for.
	defaultPage = 100
	maxPage     = 500
	// maxWait is the longest a follow waits for something new, polling
	// every waitStep; the API client gives up on an answer that takes 10 s
	// to begin.
	maxWait  = 5 * time.Second
	waitStep = 500 * time.Millisecond
	// pageBudget caps a page's text and result lines, well under the 4 MiB
	// the API client reads.
	pageBudget = 1 << 20
	// maxWaiting caps concurrent waiting reads; past it, a read that would
	// wait gets node.ErrBusy.
	maxWaiting = 64
	// busyWarnEvery rate-limits the log's warnings.
	busyWarnEvery = time.Minute
	// messageBatch is how many messages one statement reads; scanMessages
	// caps the messages one page or follow goes through.
	messageBatch = 64
	scanMessages = 4096
	// factItems caps the (newest) names a fact lists.
	factItems = 5
	// wordsChars is how much of a reply is read, whose last paragraph counts.
	wordsChars = 64 << 10
	// maxFactsReads caps the cached facts reads, one per session.
	maxFactsReads = 64
)

// The statements that read a session's facts and work.
const (
	// queryFirstPrompt is a session's oldest non-blank prompt, and when.
	queryFirstPrompt = `SELECT substr(json_extract(data, '$.text'), 1, ?), time_created FROM session_message
		WHERE session_id = ? AND type = 'user' AND trim(coalesce(json_extract(data, '$.text'), '')) <> ''
		ORDER BY seq LIMIT 1`
	// queryLastPrompt is a session's newest non-blank prompt, and when.
	queryLastPrompt = `SELECT substr(json_extract(data, '$.text'), 1, ?), time_created FROM session_message
		WHERE session_id = ? AND type = 'user' AND trim(coalesce(json_extract(data, '$.text'), '')) <> ''
		ORDER BY seq DESC LIMIT 1`
	// queryLastWords is a session's last non-blank reply, and when its
	// response began.
	queryLastWords = `SELECT words, at FROM (
			SELECT m.time_created AS at, (SELECT substr(json_extract(p.value, '$.text'), 1, ?) FROM json_each(m.data, '$.content') p
				WHERE json_extract(p.value, '$.type') = 'text' AND trim(coalesce(json_extract(p.value, '$.text'), '')) <> ''
				ORDER BY p.key DESC LIMIT 1) AS words
			FROM session_message m WHERE m.session_id = ? AND m.type = 'assistant' ORDER BY m.seq DESC)
		WHERE words IS NOT NULL LIMIT 1`
	// queryCalls is a session's tool calls since a time, in order, with the
	// file of an edit or write and the command line of a shell call that
	// exited 0 and may commit.
	queryCalls = `SELECT m.seq, p.key, coalesce(json_extract(p.value, '$.time.created'), m.time_created),
			CASE WHEN json_extract(p.value, '$.name') IN ('edit', 'write') THEN
				coalesce(json_extract(p.value, '$.state.input.path'), json_extract(p.value, '$.state.input.filePath')) END,
			CASE WHEN json_extract(p.value, '$.name') IN ('shell', 'bash') AND json_extract(p.value, '$.state.status') = 'completed'
				AND json_extract(p.value, '$.state.metadata.exit') = 0
				AND instr(json_extract(p.value, '$.state.input.command'), 'commit') > 0
				THEN substr(json_extract(p.value, '$.state.input.command'), 1, ?) END
		FROM session_message m, json_each(m.data, '$.content') p
		WHERE m.session_id = ? AND m.type = 'assistant' AND m.time_updated >= ? AND json_extract(p.value, '$.type') = 'tool'
			AND json_extract(p.value, '$.state.status') <> 'streaming'
			AND coalesce(json_extract(p.value, '$.time.created'), m.time_created) >= ?
		ORDER BY m.seq, p.key`
	// queryFiles is the files changed since a time by patch calls and by
	// edits and writes nested in execute's code. A plugin's tool may reuse
	// those names with any metadata, so only JSON objects are read as files
	// or calls; anything else would fail the read.
	queryFiles = `SELECT m.seq, p.key, coalesce(json_extract(p.value, '$.time.created'), m.time_created),
			CASE WHEN f.type = 'object' THEN json_extract(f.value, '$.file') END
		FROM session_message m, json_each(m.data, '$.content') p, json_each(p.value, '$.state.metadata.files') f
		WHERE m.session_id = ? AND m.type = 'assistant' AND m.time_updated >= ? AND json_extract(p.value, '$.name') = 'patch'
			AND coalesce(json_extract(p.value, '$.time.created'), m.time_created) >= ?
		UNION ALL
		SELECT m.seq, p.key, coalesce(json_extract(p.value, '$.time.created'), m.time_created),
			coalesce(json_extract(c.value, '$.input.path'), json_extract(c.value, '$.input.filePath'))
		FROM session_message m, json_each(m.data, '$.content') p, json_each(p.value, '$.state.metadata.toolCalls') c
		WHERE m.session_id = ? AND m.type = 'assistant' AND m.time_updated >= ? AND json_extract(p.value, '$.name') = 'execute'
			AND CASE WHEN c.type = 'object' THEN json_extract(c.value, '$.tool') END IN ('edit', 'write')
			AND coalesce(json_extract(p.value, '$.time.created'), m.time_created) >= ?
		ORDER BY 1, 2`
	// queryLabels is each subagent call's description, by the session it
	// made.
	queryLabels = `SELECT json_extract(p.value, '$.state.metadata.sessionID'), substr(json_extract(p.value, '$.state.input.description'), 1, ?)
		FROM session_message m, json_each(m.data, '$.content') p
		WHERE m.session_id IN (SELECT value FROM json_each(?)) AND m.type = 'assistant' AND instr(m.data, '"subagent"') > 0
			AND json_extract(p.value, '$.name') = 'subagent' AND json_extract(p.value, '$.state.metadata.sessionID') IS NOT NULL`

	// The Split twins of the statements above (messages.go says why), each
	// taking its statement's arguments but queryFilesSplit, which takes the
	// first three of queryFiles'.

	// queryLastWordsSplit is queryLastWords. A response's inline parts
	// follow its rows, so its last reply is its inline one, else its rows'.
	queryLastWordsSplit = `SELECT words, at FROM (
			SELECT m.time_created AS at, coalesce(
				(SELECT substr(json_extract(c.value, '$.text'), 1, ?1) FROM json_each(m.data, '$.content') c
					WHERE json_extract(c.value, '$.type') = 'text' AND trim(coalesce(json_extract(c.value, '$.text'), '')) <> ''
					ORDER BY c.key DESC LIMIT 1),
				(SELECT substr(json_extract(p.data, '$.text'), 1, ?1) FROM session_part p
					WHERE p.message_id = m.id AND p.type = 'text' AND trim(coalesce(json_extract(p.data, '$.text'), '')) <> ''
					ORDER BY p.ordinal DESC LIMIT 1)) AS words
			FROM session_message m WHERE m.session_id = ?2 AND m.type = 'assistant' ORDER BY m.seq DESC)
		WHERE words IS NOT NULL LIMIT 1`
	// queryCallsSplit is queryCalls. A part row changes no earlier than its
	// part was made (both are its events' times), so its time_updated
	// narrows the rows read, as a message's does.
	queryCallsSplit = `WITH calls(seq, idx, at, body) AS (
			SELECT m.seq, p.ordinal, coalesce(json_extract(p.data, '$.time.created'), m.time_created), p.data
			FROM session_message m JOIN session_part p ON p.message_id = m.id
			WHERE m.session_id = ?2 AND m.type = 'assistant' AND p.type = 'tool' AND p.time_updated >= ?3
			UNION ALL
			SELECT m.seq, c.key + coalesce((SELECT max(q.ordinal) + 1 FROM session_part q WHERE q.message_id = m.id), 0),
				coalesce(json_extract(c.value, '$.time.created'), m.time_created), c.value
			FROM session_message m, json_each(m.data, '$.content') c
			WHERE m.session_id = ?2 AND m.type = 'assistant' AND m.time_updated >= ?3 AND json_extract(c.value, '$.type') = 'tool'
		)
		SELECT seq, idx, at,
			CASE WHEN json_extract(body, '$.name') IN ('edit', 'write') THEN
				coalesce(json_extract(body, '$.state.input.path'), json_extract(body, '$.state.input.filePath')) END,
			CASE WHEN json_extract(body, '$.name') IN ('shell', 'bash') AND json_extract(body, '$.state.status') = 'completed'
				AND json_extract(body, '$.state.metadata.exit') = 0
				AND instr(json_extract(body, '$.state.input.command'), 'commit') > 0
				THEN substr(json_extract(body, '$.state.input.command'), 1, ?1) END
		FROM calls WHERE json_extract(body, '$.state.status') <> 'streaming' AND at >= ?4
		ORDER BY seq, idx`
	// queryFilesSplit is queryFiles, taking the session, the time that
	// narrows the rows read, and the time since. NOT MATERIALIZED keeps
	// SQLite from copying each call whole into a table of its own.
	queryFilesSplit = `WITH tools(seq, idx, at, name, body) AS NOT MATERIALIZED (
			SELECT m.seq, p.ordinal, coalesce(json_extract(p.data, '$.time.created'), m.time_created), json_extract(p.data, '$.name'), p.data
			FROM session_message m JOIN session_part p ON p.message_id = m.id
			WHERE m.session_id = ?1 AND m.type = 'assistant' AND p.type = 'tool' AND p.time_updated >= ?2
			UNION ALL
			SELECT m.seq, c.key + coalesce((SELECT max(q.ordinal) + 1 FROM session_part q WHERE q.message_id = m.id), 0),
				coalesce(json_extract(c.value, '$.time.created'), m.time_created), json_extract(c.value, '$.name'), c.value
			FROM session_message m, json_each(m.data, '$.content') c
			WHERE m.session_id = ?1 AND m.type = 'assistant' AND m.time_updated >= ?2
		)
		SELECT t.seq, t.idx, t.at, CASE WHEN f.type = 'object' THEN json_extract(f.value, '$.file') END
		FROM tools t, json_each(t.body, '$.state.metadata.files') f
		WHERE t.name = 'patch' AND t.at >= ?3
		UNION ALL
		SELECT t.seq, t.idx, t.at, coalesce(json_extract(c.value, '$.input.path'), json_extract(c.value, '$.input.filePath'))
		FROM tools t, json_each(t.body, '$.state.metadata.toolCalls') c
		WHERE t.name = 'execute' AND CASE WHEN c.type = 'object' THEN json_extract(c.value, '$.tool') END IN ('edit', 'write') AND t.at >= ?3
		ORDER BY 1, 2`
	// queryLabelsSplit is queryLabels, then the subagent calls in part rows.
	queryLabelsSplit = queryLabels + `
		UNION ALL
		SELECT json_extract(p.data, '$.state.metadata.sessionID'), substr(json_extract(p.data, '$.state.input.description'), 1, ?1)
		FROM session_part p
		WHERE p.session_id IN (SELECT value FROM json_each(?2)) AND p.type = 'tool' AND instr(p.data, '"subagent"') > 0
			AND json_extract(p.data, '$.name') = 'subagent' AND json_extract(p.data, '$.state.metadata.sessionID') IS NOT NULL`
)

// statements is every statement a read may run of a database without
// session_part (OpenCode before 2.4), for the test that keeps them to
// OpenCode's session tables.
var statements = []string{
	queryColumns, querySessions, queryUnder, queryUsage, queryFailures,
	queryEnds, queryAfter, queryBefore, queryUpdated, queryParts, querySpoken,
	queryFirstPrompt, queryLastPrompt, queryLastWords, queryCalls, queryFiles, queryLabels,
}

// splitTwins maps each statement that reads responses' parts to the one a
// read runs in its place where the database has session_part.
var splitTwins = map[string]string{
	queryEnds: queryEndsSplit, queryUpdated: queryUpdatedSplit, queryParts: queryPartsSplit,
	queryLastWords: queryLastWordsSplit, queryCalls: queryCallsSplit, queryFiles: queryFilesSplit,
	queryLabels: queryLabelsSplit, querySpoken: querySpokenSplit,
}

// sessionShape is the shape of OpenCode's session ids; attn reads no other.
var sessionShape = regexp.MustCompile(`^ses_[A-Za-z0-9_]{1,100}$`)

// cursor is a place in a session's messages: after the first slot slots of
// message seq (-1 before the first), plus the newest change that read saw,
// from which a follow reads what changed since.
type cursor struct {
	seq     int64
	slot    int
	updated int64
}

func (c cursor) String() string {
	return strconv.FormatInt(c.seq, 10) + "." + strconv.Itoa(c.slot) + "." + strconv.FormatInt(c.updated, 10)
}

func parseCursor(s string) (cursor, error) {
	parts := strings.Split(s, ".")
	if len(parts) == 3 {
		seq, serr := strconv.ParseInt(parts[0], 10, 64)
		slot, perr := strconv.Atoi(parts[1])
		updated, uerr := strconv.ParseInt(parts[2], 10, 64)
		if serr == nil && perr == nil && uerr == nil && seq >= -1 && slot >= 0 && updated >= 0 {
			return cursor{seq: seq, slot: slot, updated: updated}, nil
		}
	}
	return cursor{}, fmt.Errorf("%w: %q", node.ErrBadCursor, s)
}

// reading is one read's result: records oldest first, updates to earlier
// records, the cursors around them, and whether others follow already (more),
// the cursor no longer fits the session (reset) or the session is unknown
// (missing).
type reading struct {
	records, updates     []model.Record
	start, end           string
	more, reset, missing bool
}

// budget is what is left of pageBudget.
type budget int

// spend charges r to b, reporting whether any is left.
func (b *budget) spend(r model.Record) bool {
	*b -= budget(len(r.Text))
	if r.Tool != nil {
		*b -= budget(len(r.Tool.Input))
		if r.Tool.Result != nil {
			for _, l := range r.Tool.Result.Head {
				*b -= budget(len(l))
			}
		}
	}
	return *b > 0
}

// Read is the window q asks for of q.SessionID's messages, or of q.Item's,
// a session under it.
func (a *Adapter) Read(ctx context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	out := model.Transcript{SessionID: q.SessionID, Item: q.Item, Records: []model.Record{}}
	var from cursor
	var err error
	switch given := []string{q.Before, q.After, q.At}; {
	case len(slices.DeleteFunc(given, func(s string) bool { return s == "" })) > 1:
		return out, fmt.Errorf("%w: only one of before, after and at may be given", node.ErrBadCursor)
	case q.Before != "":
		from, err = parseCursor(q.Before)
	case q.After != "":
		from, err = parseCursor(q.After)
	case q.At != "":
		from, err = recordPlace(q.At)
	}
	if err != nil {
		return out, err
	}
	limit := q.Limit
	if limit <= 0 || limit > maxPage {
		limit = defaultPage
	}
	if !sessionShape.MatchString(q.SessionID) || (q.Item != "" && !sessionShape.MatchString(q.Item)) {
		out.Missing = true
		return out, nil
	}
	var r reading
	switch {
	case q.After != "":
		wait := min(max(q.Wait, 0), maxWait)
		if wait > 0 {
			if a.waiting.Add(1) > maxWaiting {
				a.waiting.Add(-1)
				a.warnBusy()
				return out, node.ErrBusy
			}
			defer a.waiting.Add(-1)
		}
		r, err = a.follow(ctx, q.SessionID, q.Item, from, limit, wait)
	case q.Before != "":
		r, err = a.page(ctx, q.SessionID, q.Item, &from, limit)
	case q.At != "":
		r, err = a.around(ctx, q.SessionID, q.Item, from, limit)
	default:
		r, err = a.page(ctx, q.SessionID, q.Item, nil, limit)
	}
	switch {
	case errors.Is(err, ErrNoDatabase), err == nil && r.missing:
		out.Missing = true
		return out, nil
	case err != nil:
		return out, err
	}
	a.cfg.Log.Debug("read an OpenCode session", "kind", "transcript", "records", len(r.records), "updates", len(r.updates), "reset", r.reset)
	if r.records != nil {
		out.Records = r.records
	}
	out.Updates, out.Start, out.End, out.More, out.Reset = r.updates, r.start, r.end, r.more, r.reset
	return out, nil
}

// warnBusy logs a refused read, at most once per busyWarnEvery.
func (a *Adapter) warnBusy() {
	if due(&a.warned) {
		a.cfg.Log.Warn("OpenCode transcript reads refused: too many waiting", "max", maxWaiting)
	}
}

// within is the database's within for a view's read. A locked database is logged at
// most once per busyWarnEvery, since each open view retries until it frees;
// the poll reports it on its own.
func (a *Adapter) within(ctx context.Context, read func(*sql.Tx) error) error {
	err := a.database().within(ctx, read)
	if errors.Is(err, node.ErrLocked) && due(&a.lockWarned) {
		a.cfg.Log.Warn("OpenCode's database is locked: reads of its sessions fail until it frees", "err", err)
	}
	return err
}

// due reports whether a warning last logged at last (Unix nanoseconds) is
// due again, and if so claims it.
func due(last *atomic.Int64) bool {
	now, then := time.Now().UnixNano(), last.Load()
	return now-then >= int64(busyWarnEvery) && last.CompareAndSwap(then, now)
}

// look is one read transaction's view of a session: its folder and its
// newest seq and change (maxSeq invalid while it has no messages), and
// whether the database keeps responses' parts in session_part.
type look struct {
	r       reader
	ctx     context.Context
	tx      *sql.Tx
	id, cwd string
	maxSeq  sql.Null[int64]
	maxUpd  int64
	split   bool
}

// lookAt is the look at session id, or at item under it; false if the
// session is unknown or item isn't under id.
func (a *Adapter) lookAt(ctx context.Context, tx *sql.Tx, id, item string) (*look, bool, error) {
	split, err := a.db.splitParts(ctx, tx)
	if err != nil {
		return nil, false, err
	}
	l := &look{r: a.db, ctx: ctx, tx: tx, id: id, split: split}
	if item != "" {
		rows, under := map[string]session{}, map[string]string{}
		if err := a.db.readUnder(ctx, tx, []string{id}, rows, under); err != nil {
			return nil, false, err
		}
		if _, ok := under[item]; !ok {
			return nil, false, nil
		}
		l.id = item
	}
	found := false
	var cwd sql.Null[string]
	var maxUpd sql.Null[int64]
	err = a.db.each(ctx, tx, l.stmt(queryEnds), []any{l.id}, func(rows *sql.Rows) error {
		found = true
		return rows.Scan(&cwd, &l.maxSeq, &maxUpd)
	})
	l.cwd, l.maxUpd = cwd.V, maxUpd.V
	return l, found, err
}

// stmt is q, or its Split twin where the database has session_part.
func (l *look) stmt(q string) string {
	return splitStmt(q, l.split)
}

// splitStmt is q, or if split its Split twin.
func splitStmt(q string, split bool) string {
	if twin, ok := splitTwins[q]; ok && split {
		return twin
	}
	return q
}

// messages is up to n messages from seq on, oldest first, or, if back, up
// to seq, newest first, with their parts.
func (l *look) messages(seq int64, n int, back bool) ([]message, error) {
	q := queryAfter
	if back {
		q = queryBefore
	}
	return l.read(q, []any{l.id, seq, n}, takeShown)
}

// updated is the messages up to seq changed at or after since, oldest
// first, with their parts. It reads up to messageBatch+1, so getting that
// many means there are more than one read takes.
func (l *look) updated(seq, since int64) ([]message, error) {
	return l.read(l.stmt(queryUpdated), []any{l.id, seq, since, messageBatch + 1}, takeShown)
}

// read runs message statement q, then reads the parts of the responses it
// returned, each as far as e says.
func (l *look) read(q string, args []any, e extent) ([]message, error) {
	var out []message
	err := l.r.each(l.ctx, l.tx, q, append(messageArgs(e), args...), func(rows *sql.Rows) error {
		m, err := scanMessage(rows)
		if e != takeShown {
			m.cut()
		}
		out = append(out, m)
		return err
	})
	if err != nil || len(out) == 0 {
		return out, err
	}
	lo, hi := out[0].seq, out[len(out)-1].seq
	if lo > hi {
		lo, hi = hi, lo
	}
	at := map[int64]int{}
	for i, m := range out {
		at[m.seq] = i
	}
	err = l.r.each(l.ctx, l.tx, l.stmt(queryParts), append([]any{l.id, lo, hi}, partArgs(e)...), func(rows *sql.Rows) error {
		seq, p, err := scanPart(rows)
		if e != takeShown {
			p.cut()
		}
		if i, ok := at[seq]; ok && err == nil {
			out[i].parts = append(out[i].parts, p)
		}
		return err
	})
	return out, err
}

func (l *look) followed(m message) bool { return l.maxSeq.Valid && m.seq < l.maxSeq.V }

// page is up to limit records before c, or before the end without c,
// within the budget and scanMessages. A cursor whose message is gone gets
// the end, reset.
func (a *Adapter) page(ctx context.Context, session, item string, c *cursor, limit int) (reading, error) {
	var r reading
	err := a.within(ctx, func(tx *sql.Tx) error {
		r = reading{}
		l, found, err := a.lookAt(ctx, tx, session, item)
		if err != nil || !found {
			r.missing = !found
			return err
		}
		if c != nil {
			if ok, err := l.holds(*c); err != nil || ok {
				r, err = l.back(*c, limit, false)
				return err
			}
		}
		r, err = l.back(cursor{}, limit, true)
		r.reset = c != nil
		return err
	})
	return r, err
}

// recordPlace is the place before the record with this id (records.id).
func recordPlace(id string) (cursor, error) {
	seq, slot, ok := strings.Cut(id, ".")
	s, serr := strconv.ParseInt(seq, 10, 64)
	n, nerr := strconv.Atoi(slot)
	if !ok || serr != nil || nerr != nil || s < 0 || n < 0 {
		return cursor{}, fmt.Errorf("%w: %q is no record's id", node.ErrBadCursor, id)
	}
	return cursor{seq: s, slot: n}, nil
}

// around is up to limit records on both sides of the record at c, or the end's,
// reset, when the session has none there.
func (a *Adapter) around(ctx context.Context, session, item string, c cursor, limit int) (reading, error) {
	var r reading
	err := a.within(ctx, func(tx *sql.Tx) error {
		r = reading{}
		l, found, err := a.lookAt(ctx, tx, session, item)
		if err != nil || !found {
			r.missing = !found
			return err
		}
		next := cursor{seq: c.seq, slot: c.slot + 1}
		if ok, err := l.holds(next); err != nil || !ok {
			if err == nil {
				r, err = l.back(cursor{}, limit, true)
				r.reset = true
			}
			return err
		}
		before, err := l.back(c, max(limit/2, 1), false)
		if err != nil {
			return err
		}
		left := budget(pageBudget)
		err = l.onward(c, max(limit-len(before.records), 1), &r, &left)
		r.records, r.start = slices.Concat(before.records, r.records), before.start
		return err
	})
	return r, err
}

// holds reports whether c still fits the session: its message exists with
// at least c.slot slots.
func (l *look) holds(c cursor) (bool, error) {
	if c.seq < 0 {
		return c.slot == 0, nil
	}
	ms, err := l.messages(c.seq, 1, false)
	if err != nil || len(ms) == 0 || ms[0].seq != c.seq {
		return false, err
	}
	return c.slot <= len(ms[0].slots(l.cwd, l.followed(ms[0]))), nil
}

// back gathers the records before c or, fromEnd, before the session's end:
// its last message's first unsettled slot, else after its last slot.
func (l *look) back(c cursor, limit int, fromEnd bool) (reading, error) {
	var r reading
	left := budget(pageBudget)
	seq := c.seq
	if fromEnd {
		if !l.maxSeq.Valid {
			return reading{end: cursor{seq: -1, updated: l.maxUpd}.String()}, nil
		}
		seq = l.maxSeq.V
	}
	var gathered []model.Record // the newest first
	first := true
	for scanned := 0; scanned < scanMessages && seq >= 0; {
		batch, err := l.messages(seq, messageBatch, true)
		if err != nil {
			return reading{}, err
		}
		for _, m := range batch {
			slots := m.slots(l.cwd, l.followed(m))
			stop := len(slots)
			switch {
			case first && fromEnd:
				stop = settled(slots)
				r.end = cursor{seq: m.seq, slot: stop, updated: l.maxUpd}.String()
			case first && m.seq == c.seq:
				stop = min(c.slot, len(slots))
			}
			first = false
			for i := stop - 1; i >= 0; i-- {
				rec := slots[i].rec
				if rec == nil {
					continue
				}
				if len(gathered) >= limit || left <= 0 {
					r.start = cursor{seq: m.seq, slot: i + 1}.String()
					return r.finish(gathered), nil
				}
				left.spend(*rec)
				gathered = append(gathered, *rec)
			}
		}
		scanned += len(batch)
		if len(batch) < messageBatch {
			return r.finish(gathered), nil
		}
		seq = batch[len(batch)-1].seq - 1
	}
	if seq >= 0 {
		r.start = cursor{seq: seq + 1}.String()
	}
	return r.finish(gathered), nil
}

// finish sets r's records, gathered newest first, in oldest-first order.
func (r reading) finish(newestFirst []model.Record) reading {
	slices.Reverse(newestFirst)
	r.records = newestFirst
	return r
}

// settled counts the leading settled slots.
func settled(slots []slot) int {
	for i, s := range slots {
		if !s.settled {
			return i
		}
	}
	return len(slots)
}

// follow is what came after c: newly settled records, and earlier records
// whose messages changed, waiting up to wait for any. A cursor whose
// message is gone (a committed revert), past the end, or before more
// changes than one read takes gets the end, reset.
func (a *Adapter) follow(ctx context.Context, session, item string, c cursor, limit int, wait time.Duration) (reading, error) {
	deadline := time.Now().Add(wait)
	for {
		r, news, err := a.followOnce(ctx, session, item, c, limit)
		if err != nil || news || !time.Now().Before(deadline) {
			return r, err
		}
		if err := sleep(ctx, min(waitStep, time.Until(deadline))); err != nil {
			return reading{}, err
		}
	}
}

type followKey struct {
	session string
	item    string
}

type followEnd struct {
	stamp  dbStamp
	maxSeq int64
	maxUpd int64
}

const maxFollowEnds = 128

// followOnce is one try of follow; news says there was something to read
// or the cursor no longer fits.
func (a *Adapter) followOnce(ctx context.Context, session, item string, c cursor, limit int) (reading, bool, error) {
	db := a.database()
	var before dbStamp
	key := followKey{session: session, item: item}
	if db.log == nil {
		before = db.stamp()
		if before.valid {
			a.followMu.Lock()
			end, ok := a.followEnds[key]
			a.followMu.Unlock()
			if ok && end.stamp == before && c.seq == end.maxSeq && end.maxUpd <= c.updated {
				return reading{end: c.String()}, false, nil
			}
		}
	}
	var (
		r         reading
		news      bool
		sawFound  bool
		sawMaxSeq int64
		sawMaxUpd int64
	)
	err := a.within(ctx, func(tx *sql.Tx) error {
		r, news, sawFound = reading{}, false, false
		l, found, err := a.lookAt(ctx, tx, session, item)
		if err != nil || !found {
			r.missing, news = !found, true
			return err
		}
		last := int64(-1)
		if l.maxSeq.Valid {
			last = l.maxSeq.V
		}
		sawFound, sawMaxSeq, sawMaxUpd = true, last, l.maxUpd
		switch {
		case c.seq > last:
		case c.seq == last && l.maxUpd <= c.updated:
			r.end = c.String()
			return nil
		default:
			ok, err := l.holds(c)
			if err != nil {
				return err
			}
			if ok {
				var whole bool
				news = true
				if r, whole, err = l.forward(c, limit); err != nil || whole {
					return err
				}
			}
		}
		news = true
		r, err = l.back(cursor{}, limit, true)
		r.reset = true
		return err
	})
	if err == nil && sawFound && before.valid && db.stamp() == before {
		a.followMu.Lock()
		if a.followEnds == nil {
			a.followEnds = map[followKey]followEnd{}
		} else if len(a.followEnds) >= maxFollowEnds {
			clear(a.followEnds)
		}
		a.followEnds[key] = followEnd{stamp: before, maxSeq: sawMaxSeq, maxUpd: sawMaxUpd}
		a.followMu.Unlock()
	}
	return r, news, err
}

// forward gathers the updates before c, then the settled records after
// it, up to limit and the budget. whole is false, with no reading, when
// the changes exceed one read: a client missing some would show stale
// records, so the caller reads the end instead.
func (l *look) forward(c cursor, limit int) (_ reading, whole bool, _ error) {
	var r reading
	left := budget(pageBudget)
	if ok, err := l.changed(c, &r, &left); err != nil || !ok {
		return reading{}, false, err
	}
	err := l.onward(c, limit, &r, &left)
	return r, true, err
}

// onward adds to r the settled records after c, up to limit and the budget
// left, and the cursor after them.
func (l *look) onward(c cursor, limit int, r *reading, left *budget) error {
	at := c
	for seq, scanned := max(c.seq, 0), 0; scanned < scanMessages; {
		batch, err := l.messages(seq, messageBatch, false)
		if err != nil {
			return err
		}
		for _, m := range batch {
			slots := m.slots(l.cwd, l.followed(m))
			from := 0
			if m.seq == c.seq {
				from = c.slot
			}
			for i := from; i < len(slots); i++ {
				if !slots[i].settled || len(r.records) >= limit || *left <= 0 {
					end := cursor{seq: m.seq, slot: i, updated: l.maxUpd}
					if r.more = slots[i].settled; r.more {
						end.updated-- // or a follow in the last message would wait for a change
					}
					r.end = end.String()
					return nil
				}
				if rec := slots[i].rec; rec != nil {
					left.spend(*rec)
					r.records = append(r.records, *rec)
				}
			}
			at = cursor{seq: m.seq, slot: len(slots)}
		}
		scanned += len(batch)
		if len(batch) < messageBatch {
			break
		}
		seq = batch[len(batch)-1].seq + 1
	}
	at.updated = l.maxUpd
	r.end, r.more = at.String(), l.maxSeq.Valid && at.seq < l.maxSeq.V
	return nil
}

// changed adds to r.updates the records before c whose messages changed
// since c.updated; whole is false if they exceed messageBatch messages or
// the budget.
func (l *look) changed(c cursor, r *reading, left *budget) (whole bool, _ error) {
	if c.seq < 0 {
		return true, nil
	}
	ms, err := l.updated(c.seq, c.updated)
	if err != nil || len(ms) > messageBatch {
		return false, err
	}
	for _, m := range ms {
		slots := m.slots(l.cwd, l.followed(m))
		if m.seq == c.seq {
			slots = slots[:min(c.slot, len(slots))]
		}
		for _, s := range slots {
			if s.rec == nil {
				continue
			}
			if !left.spend(*s.rec) {
				return false, nil
			}
			r.updates = append(r.updates, *s.rec)
		}
	}
	return true, nil
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Running counts the claimed sessions under q.SessionID as of the last
// observation; OpenCode's agents start no jobs.
func (a *Adapter) Running(q node.WorkQuery) (model.WorkCounts, []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.work[q.SessionID], nil
}

// KeepWork does nothing: each observation rereads the sessions under its
// runs.
func (*Adapter) KeepWork(int) {}

// Work lists the subagent sessions under q.SessionID, newest first, down to
// maxDepth. Each is labelled by its subagent call's description, else its
// title, and is readable.
func (a *Adapter) Work(ctx context.Context, q node.WorkQuery) (model.Work, error) {
	out := model.Work{SessionID: q.SessionID, Items: []model.WorkItem{}}
	if !sessionShape.MatchString(q.SessionID) {
		out.Missing = true
		return out, nil
	}
	var (
		rows   map[string]session
		labels map[string]string
	)
	err := a.within(ctx, func(tx *sql.Tx) error {
		rows, labels = map[string]session{}, map[string]string{}
		if err := a.db.readRows(ctx, tx, []string{q.SessionID}, rows); err != nil || len(rows) == 0 {
			return err
		}
		if err := a.db.readUnder(ctx, tx, []string{q.SessionID}, rows, map[string]string{}); err != nil {
			return err
		}
		var parents []string
		for _, s := range rows {
			if s.Parent != "" && !slices.Contains(parents, s.Parent) {
				parents = append(parents, s.Parent)
			}
		}
		slices.Sort(parents)
		if len(parents) == 0 {
			return nil
		}
		split, err := a.db.splitParts(ctx, tx)
		if err != nil {
			return err
		}
		return a.db.each(ctx, tx, splitStmt(queryLabels, split), []any{inputChars, jsonList(parents)}, func(res *sql.Rows) error {
			var child, label sql.Null[string]
			if err := res.Scan(&child, &label); err != nil {
				return err
			}
			labels[child.V] = label.V
			return nil
		})
	})
	switch {
	case errors.Is(err, ErrNoDatabase), err == nil && len(rows) == 0:
		out.Missing = true
		return out, nil
	case err != nil:
		return out, err
	}
	served := a.served()
	for id, s := range rows {
		if id == q.SessionID {
			continue
		}
		it := model.WorkItem{
			ID: id, Kind: model.WorkSubagent, Type: textutil.Clean(s.Agent, maxKindRunes), Status: workStatus(s, served),
			Label:     textutil.Clean(cmp.Or(oneLine(labels[id]), titleOf(s), "subagent"), inputRunes),
			StartedAt: s.Created, Readable: true,
		}
		if s.Parent != q.SessionID {
			it.Parent = s.Parent
		}
		if it.Status.Ended() {
			it.EndedAt = s.Idle
		}
		out.Items = append(out.Items, it)
	}
	slices.SortFunc(out.Items, func(x, y model.WorkItem) int {
		return cmp.Or(y.StartedAt.Compare(x.StartedAt), cmp.Compare(x.ID, y.ID))
	})
	out.Running = model.CountRunning(out.Items)
	a.cfg.Log.Debug("read an OpenCode session", "kind", "work", "items", len(out.Items))
	return out, nil
}

// workStatus is how subagent session s is doing; a claimed session is
// unknown while no server runs to hold the claim.
func workStatus(s session, served bool) model.WorkStatus {
	switch {
	case !s.Suspended.IsZero() && served:
		return model.WorkRunning
	case !s.Suspended.IsZero():
		return model.WorkUnknown
	}
	switch s.Outcome {
	case "succeeded":
		return model.WorkFinished
	case "failed":
		return model.WorkFailed
	case "interrupted":
		return model.WorkStopped
	}
	return model.WorkUnknown
}

// served reports whether a server was running at the last observation.
func (a *Adapter) served() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.servers) > 0
}

// factsRead is a cached facts read, valid while the session's ends and
// since are unchanged.
type factsRead struct {
	maxSeq, maxUpd int64
	since          time.Time
	facts          model.Facts
}

// Facts is what q.SessionID's own messages (never a subagent's) say: the
// last prompt and reply, and since q.Since its tool calls, edited files
// and commits (from shell commands that exit 0). OpenCode records no recap
// or pull requests. A read is cached while the session's newest message
// and change stay the same.
func (a *Adapter) Facts(ctx context.Context, q node.FactsQuery) (model.Facts, error) {
	none := model.Facts{
		SessionID: q.SessionID, Since: q.Since,
		ToolCalls: model.Fact{From: model.FromTranscript}, Files: model.Fact{From: model.FromTranscript},
		Commits: model.Fact{From: model.FromTranscript},
	}
	if !sessionShape.MatchString(q.SessionID) {
		none.Missing = true
		return none, nil
	}
	var (
		out         model.Facts
		found, kept bool
		ends        factsRead
	)
	err := a.within(ctx, func(tx *sql.Tx) error {
		// Reset on retry, since l.facts adds to out.
		out, found, kept = none, false, false
		l, ok, err := a.lookAt(ctx, tx, q.SessionID, "")
		if err != nil || !ok {
			return err
		}
		found = true
		ends = factsRead{maxSeq: l.maxSeq.V, maxUpd: l.maxUpd, since: q.Since}
		if k, ok := a.keptFacts(q.SessionID, ends); ok {
			out, kept = k, true
			return nil
		}
		return l.facts(q.Since, &out)
	})
	switch {
	case errors.Is(err, ErrNoDatabase), err == nil && !found:
		none.Missing = true
		return none, nil
	case err != nil:
		return none, err
	}
	if !kept {
		ends.facts = out
		a.keepFacts(q.SessionID, ends)
		a.cfg.Log.Debug("read an OpenCode session", "kind", "facts", "calls", out.ToolCalls.Count, "files", out.Files.Count, "commits", out.Commits.Count)
	}
	return copyFacts(out), nil
}

// keptFacts is a copy of the cached facts, if they match ends.
func (a *Adapter) keptFacts(session string, ends factsRead) (model.Facts, bool) {
	a.factsMu.Lock()
	defer a.factsMu.Unlock()
	r, ok := a.facts[session]
	if !ok || r.maxSeq != ends.maxSeq || r.maxUpd != ends.maxUpd || !r.since.Equal(ends.since) {
		return model.Facts{}, false
	}
	return copyFacts(r.facts), true
}

func (a *Adapter) keepFacts(session string, r factsRead) {
	a.factsMu.Lock()
	defer a.factsMu.Unlock()
	if _, ok := a.facts[session]; !ok && len(a.facts) >= maxFactsReads {
		clear(a.facts)
	}
	a.facts[session] = r
}

// copyFacts deep-copies f, since cached facts go to callers that may
// change them.
func copyFacts(f model.Facts) model.Facts {
	for _, p := range []**model.Fact{&f.First, &f.Prompt, &f.Words} {
		if *p != nil {
			c := **p
			*p = &c
		}
	}
	for _, fact := range []*model.Fact{&f.ToolCalls, &f.Files, &f.Commits} {
		fact.Items = slices.Clone(fact.Items)
	}
	return f
}

func (l *look) facts(since time.Time, out *model.Facts) error {
	said := func(q string, chars int, of func(string, time.Time) *model.Fact) (*model.Fact, error) {
		var fact *model.Fact
		err := l.r.each(l.ctx, l.tx, q, []any{chars, l.id}, func(rows *sql.Rows) error {
			var (
				text string
				at   int64
			)
			if err := rows.Scan(&text, &at); err != nil {
				return err
			}
			if f := of(text, time.UnixMilli(at)); f.Text != "" {
				fact = f
			}
			return nil
		})
		return fact, err
	}
	var err error
	if out.First, err = said(queryFirstPrompt, textChars, harness.PromptFact); err != nil {
		return err
	}
	if out.Prompt, err = said(queryLastPrompt, textChars, harness.PromptFact); err != nil {
		return err
	}
	if out.Words, err = said(l.stmt(queryLastWords), wordsChars, harness.WordsFact); err != nil {
		return err
	}
	ms := since.UnixMilli()
	var files, commits []dated
	err = l.r.each(l.ctx, l.tx, l.stmt(queryCalls), []any{commandChars, l.id, ms, ms}, func(rows *sql.Rows) error {
		var (
			d             dated
			file, command sql.Null[string]
		)
		if err := rows.Scan(&d.seq, &d.idx, &d.at, &file, &command); err != nil {
			return err
		}
		out.ToolCalls.Count++
		out.ToolCalls.At = later(out.ToolCalls.At, time.UnixMilli(d.at))
		if file.V != "" {
			d.name = file.V
			files = append(files, d)
		}
		if msg, ok := gitcommit.Message(command.V); ok {
			d.name = cmp.Or(msg, "(no message on its command line)")
			commits = append(commits, d)
		}
		return nil
	})
	if err != nil {
		return err
	}
	filesArgs := []any{l.id, ms, ms, l.id, ms, ms}
	if l.split {
		filesArgs = filesArgs[:3]
	}
	err = l.r.each(l.ctx, l.tx, l.stmt(queryFiles), filesArgs, func(rows *sql.Rows) error {
		var (
			d    dated
			file sql.Null[string]
		)
		if err := rows.Scan(&d.seq, &d.idx, &d.at, &file); err != nil {
			return err
		}
		if file.V != "" {
			d.name = file.V
			files = append(files, d)
		}
		return nil
	})
	if err != nil {
		return err
	}
	out.Files = namesOf(files, l.cwd, true)
	out.Commits = namesOf(commits, "", false)
	return nil
}

// dated is a name a fact counts (a file or a commit message), with its
// call's position and time in milliseconds.
type dated struct {
	seq, idx, at int64
	name         string
}

// namesOf is the fact counting names, newest first, deduplicated if once,
// made relative to cwd where inside it, listing at most factItems.
func namesOf(names []dated, cwd string, once bool) model.Fact {
	slices.SortStableFunc(names, func(x, y dated) int { return cmp.Or(cmp.Compare(y.seq, x.seq), cmp.Compare(y.idx, x.idx)) })
	f := model.Fact{From: model.FromTranscript}
	var seen []string
	for _, d := range names {
		name := d.name
		if cwd != "" && filepath.IsAbs(name) {
			if rel, err := filepath.Rel(cwd, name); err == nil && !strings.HasPrefix(rel, "..") {
				name = rel
			}
		}
		name = textutil.Clean(name, inputRunes)
		if once && slices.Contains(seen, name) {
			continue
		}
		seen = append(seen, name)
		f.Count++
		f.At = later(f.At, time.UnixMilli(d.at))
		if len(f.Items) < factItems {
			f.Items = append(f.Items, name)
		}
	}
	return f
}
