package opencode

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"io"
	"os"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/textutil"
)

// What was said in OpenCode's sessions, for attn's index of it: your prompts and
// its replies, and of a subagent its last reply alone, its report. Nothing in the
// database tells opencode run's sessions from those you talk in, so they are
// indexed too.
//
// The database is every session's one file, so a session's Size is a mark of it:
// the sum of when it and each of its messages and parts last changed, which any
// change moves. An offset is the seq after the last message read, and a revert
// deletes that message, or a later one. A message still being written isn't read
// until it is done.

const (
	// saidRunes caps a message, as Claude's are.
	saidRunes = 64 << 10
	// partBytes is about how much is said in a part.
	partBytes = 256 << 10
)

const (
	// querySpoken is each session that has messages: its parent, its newest change
	// and its mark.
	querySpoken = `SELECT s.id, s.parent_id, max(m.time_updated), s.time_updated + sum(m.time_updated)
		FROM session_v2 s JOIN session_message m ON m.session_id = s.id GROUP BY s.id`
	// querySpokenSplit is querySpoken, a message changing with its parts.
	querySpokenSplit = `WITH parts(id, newest, mark) AS (
			SELECT session_id, max(time_updated), sum(time_updated) FROM session_part GROUP BY session_id
		)
		SELECT s.id, s.parent_id, max(max(m.time_updated), coalesce(p.newest, 0)), s.time_updated + sum(m.time_updated) + coalesce(p.mark, 0)
		FROM session_v2 s JOIN session_message m ON m.session_id = s.id LEFT JOIN parts p ON p.id = s.id GROUP BY s.id`
)

// spokenSessions is what there was to index as it was last listed, when the
// database was as stamp says: the sessions you talk in, and by those their
// subagents'.
type spokenSessions struct {
	stamp     dbStamp
	roots     []harness.Spoken
	subagents map[string][]harness.Spoken
}

// Conversations lists the sessions you talk in that say anything. One locked past
// the wait is as it was last listed.
func (a *Adapter) Conversations() ([]harness.Spoken, error) {
	db := a.database()
	stamp := db.stamp()
	a.spokenMu.Lock()
	last := a.spokenLast
	a.spokenMu.Unlock()
	if last.roots != nil && stamp.valid && stamp == last.stamp {
		return last.roots, nil
	}
	now, err := a.listSpoken(db, stamp)
	switch {
	case errors.Is(err, ErrNoDatabase), errors.Is(err, ErrNotV2):
		return nil, harness.ErrNoTranscripts
	case errors.Is(err, node.ErrLocked) && last.roots != nil:
		return last.roots, nil
	case err != nil:
		return nil, err
	case len(now.roots) == 0:
		return nil, harness.ErrNoTranscripts
	}
	a.spokenMu.Lock()
	a.spokenLast = now
	a.spokenMu.Unlock()
	return now.roots, nil
}

// Subagents lists the sessions under c that there were as Conversations listed c.
func (a *Adapter) Subagents(c harness.Spoken) ([]harness.Spoken, error) {
	a.spokenMu.Lock()
	defer a.spokenMu.Unlock()
	return a.spokenLast.subagents[c.Session], nil
}

// DeletedByYou says that OpenCode deletes a session only when you do.
func (*Adapter) DeletedByYou() bool { return true }

// ReadSaidCopy fails: attn keeps no copies of OpenCode's sessions, as OpenCode
// deletes one only when you do.
func (*Adapter) ReadSaidCopy(context.Context, io.Reader, int64, func(harness.SaidPart) error) error {
	return errors.New("attn keeps no copies of OpenCode's sessions")
}

func (a *Adapter) listSpoken(db reader, stamp dbStamp) (spokenSessions, error) {
	now := spokenSessions{stamp: stamp, subagents: map[string][]harness.Spoken{}}
	info, err := os.Stat(db.path)
	if err != nil {
		return now, ErrNoDatabase
	}
	device, inode, _ := platform.FileID(info)
	var all []harness.Spoken
	parents := map[string]string{}
	err = a.within(context.Background(), func(tx *sql.Tx) error {
		all, parents = nil, map[string]string{}
		split, err := db.splitParts(context.Background(), tx)
		if err != nil {
			return err
		}
		return db.each(context.Background(), tx, splitStmt(querySpoken, split), nil, func(rows *sql.Rows) error {
			s := harness.Spoken{Path: db.path, Device: device, Inode: inode}
			var parent sql.Null[string]
			var changed sql.Null[int64]
			if err := rows.Scan(&s.Session, &parent, &changed, &s.Size); err != nil {
				return err
			}
			if sessionShape.MatchString(s.Session) {
				s.ModTime, parents[s.Session] = millis(changed), parent.V
				all = append(all, s)
			}
			return nil
		})
	})
	if err != nil {
		return now, err
	}
	for _, s := range all {
		root, ok := rootOf(s.Session, parents)
		switch {
		case !ok:
		case root == s.Session:
			now.roots = append(now.roots, s)
		default:
			s.Session, s.Item = root, s.Session
			now.subagents[root] = append(now.subagents[root], s)
		}
	}
	return now, nil
}

// rootOf is the session that id is under, itself for one that is under none; false
// when it isn't among those parents has.
func rootOf(id string, parents map[string]string) (string, bool) {
	for range maxDepth {
		parent, there := parents[id]
		switch {
		case !there:
			return "", false
		case parent == "":
			return id, true
		}
		id = parent
	}
	return "", false
}

// ReadSaid reads messageBatch messages at a time, each batch in a short
// transaction of its own.
func (a *Adapter) ReadSaid(ctx context.Context, s harness.Spoken, from int64, take func(harness.SaidPart) error) error {
	if s.Item != "" {
		return a.readReport(ctx, s, take)
	}
	for begun, more := false, true; more; begun = true {
		var part harness.SaidPart
		err := a.speaking(ctx, s, func(l *look, of session) error {
			part = harness.SaidPart{Named: titleOf(of), Folder: textutil.OneLine(of.Directory), Offset: from}
			if from > 0 {
				ok, err := l.holds(cursor{seq: from - 1})
				if err != nil {
					return err
				}
				if !ok && !begun {
					return harness.ErrTakenBack
				}
				if !ok {
					return harness.ErrPlaceNotOfFile // since the read began: the next is told so
				}
			}
			batch, err := l.read(queryAfter, []any{l.id, from, messageBatch}, takeSaid)
			if err != nil {
				return err
			}
			more = len(batch) == messageBatch
			bytes := 0
			for i, m := range batch {
				if m.typ == "assistant" && m.completed.IsZero() && !l.followed(m) {
					more = false
					break
				}
				for _, said := range m.said(l.cwd) {
					part.Said, bytes = append(part.Said, said), bytes+len(said.Text)
				}
				part.Offset = m.seq + 1
				if bytes >= partBytes && i < len(batch)-1 {
					more = true
					break
				}
			}
			part.End = !more
			return nil
		})
		if err != nil {
			return err
		}
		if err := take(part); err != nil {
			return err
		}
		from = part.Offset
	}
	return nil
}

// readReport gives take the last reply of the subagent s is of.
func (a *Adapter) readReport(ctx context.Context, s harness.Spoken, take func(harness.SaidPart) error) error {
	const near = 8 // it is among the last few messages
	part := harness.SaidPart{End: true}
	err := a.speaking(ctx, s, func(l *look, _ session) error {
		part.Said = nil
		for seq := l.maxSeq.V; ; {
			batch, err := l.read(queryBefore, []any{l.id, seq, near}, takeSaid)
			if err != nil {
				return err
			}
			for _, m := range batch {
				for _, said := range m.said(l.cwd) {
					if said.Kind == model.RecordText {
						part.Said = []harness.Said{said}
					}
				}
				if part.Said != nil {
					return nil
				}
				seq = m.seq - 1
			}
			if len(batch) < near {
				return nil
			}
		}
	})
	if err != nil {
		return err
	}
	return take(part)
}

// speaking runs fn on the session s is of, in one short transaction.
func (a *Adapter) speaking(ctx context.Context, s harness.Spoken, fn func(l *look, of session) error) error {
	return a.within(ctx, func(tx *sql.Tx) error {
		l, found, err := a.lookAt(ctx, tx, s.Session, s.Item)
		if err != nil {
			return err
		}
		if !found {
			return harness.ErrPlaceNotOfFile
		}
		rows := map[string]session{}
		if err := l.r.readRows(ctx, tx, []string{cmp.Or(s.Item, s.Session)}, rows); err != nil {
			return err
		}
		return fn(l, rows[l.id])
	})
}

// said is what m says, whole: a prompt of yours or replies.
func (m message) said(cwd string) []harness.Said {
	var out []harness.Said
	for _, slot := range m.slots(cwd, true) {
		if slot.rec == nil || slot.rec.Kind != model.RecordPrompt && slot.rec.Kind != model.RecordText {
			continue
		}
		text := slot.rec.Text
		if len(slot.parts) > 0 {
			text = slot.parts[0].Text
		}
		text, _ = textutil.Text(text, saidRunes)
		out = append(out, harness.Said{Record: slot.rec.ID, Kind: slot.rec.Kind, At: slot.rec.At, Text: text})
	}
	return out
}
