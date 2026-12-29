package opencode

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// Search finds the records of q.SessionID's messages, or of q.Item's, that hold
// every word of q.Search. It reads messageBatch of them at a time, each in a
// short transaction of its own.
func (a *Adapter) Search(ctx context.Context, q node.SearchQuery) (model.Matches, error) {
	return a.search(ctx, q, harness.SearchTime)
}

func (a *Adapter) search(ctx context.Context, q node.SearchQuery, limit time.Duration) (model.Matches, error) {
	out := model.Matches{SessionID: q.SessionID, Item: q.Item, Matches: []model.Match{}}
	from := cursor{seq: -1}
	if q.After != "" {
		var err error
		if from, err = parseCursor(q.After); err != nil {
			return out, err
		}
	}
	if !sessionShape.MatchString(q.SessionID) || (q.Item != "" && !sessionShape.MatchString(q.Item)) {
		out.Missing = true
		return out, nil
	}
	s := searching{m: harness.NewMatcher(q.Search, limit), next: from.seq}
	for first := true; !s.done && !out.More; first = false {
		var batch []message
		var l *look
		err := a.within(ctx, func(tx *sql.Tx) (err error) {
			var found bool
			if l, found, err = a.lookAt(ctx, tx, q.SessionID, q.Item); err != nil || !found {
				out.Missing = !found
				return err
			}
			if first {
				ok, err := l.holds(from)
				if err != nil {
					return err
				}
				if out.Reset = !ok; !ok {
					s.next = -1
				}
			}
			batch, err = l.read(queryAfter, []any{l.id, max(s.next, 0), messageBatch}, takeWhole)
			return err
		})
		switch {
		case errors.Is(err, ErrNoDatabase), err == nil && out.Missing:
			return model.Matches{SessionID: q.SessionID, Item: q.Item, Matches: []model.Match{}, Missing: true}, nil
		case err != nil:
			return out, err
		}
		for _, m := range batch {
			if m.tooLong() {
				out.TooLong++
			}
		}
		s.look(l, batch)
		out.More = !s.done && s.m.Late()
	}
	s.m.Into(&out)
	out.End = s.end(out.More).String()
	return out, nil
}

// tooLong reports whether a text of m, read for a search, goes on past what was
// read of it.
func (m message) tooLong() bool {
	cut := func(s string) bool { return len(s) >= wholeChars && utf8.RuneCountInString(s) == wholeChars }
	long := func(u uncut) bool { return cut(u.text) || cut(u.input) || cut(u.output) || cut(u.given) }
	return long(m.uncut) || slices.ContainsFunc(m.parts, func(p part) bool { return long(p.uncut) })
}

// searching has a Matcher look at a session's messages in their order.
type searching struct {
	m    *harness.Matcher
	next int64 // the seq to read on from
	done bool  // the last message is read
	// last is the last message read, and open those near it that aren't
	// finished, their seqs in order: a search for what is written since reads
	// them again.
	last int64
	open []openMessage
	read int // how many messages were
}

// openMessage is a message that isn't finished, the nth read.
type openMessage struct {
	seq int64
	n   int
}

func (s *searching) look(l *look, batch []message) {
	for _, m := range batch {
		s.read++
		slots := m.slots(l.cwd, l.followed(m))
		shown := settled(slots)
		for _, slot := range slots[:shown] {
			if slot.rec != nil {
				s.m.Look(*slot.rec, slot.parts...)
			}
		}
		if shown < len(slots) || slices.ContainsFunc(slots, func(s slot) bool {
			return s.rec != nil && s.rec.Tool != nil && s.rec.Tool.Result == nil
		}) {
			s.open = append(s.open, openMessage{seq: m.seq, n: s.read})
		}
		s.last, s.next = m.seq, m.seq+1
	}
	s.done = len(batch) < messageBatch
}

// end is where a search for what is written since goes on from: the last
// message, which may grow yet, or an unfinished one up to messageBatch before
// it; one further back is taken to have been left so. more says the search
// didn't come to the last.
func (s *searching) end(more bool) cursor {
	switch {
	case s.read == 0:
		return cursor{seq: -1}
	case more:
		return cursor{seq: s.last}
	}
	for _, o := range s.open {
		if s.read-o.n < messageBatch {
			return cursor{seq: o.seq}
		}
	}
	return cursor{seq: s.last}
}
