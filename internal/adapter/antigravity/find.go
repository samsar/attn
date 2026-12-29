package antigravity

import (
	"context"
	"errors"
	"io/fs"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// A rewind can take back any of a transcript, so a search reads all of it, first
// back from its end for the lines that count, and again once more is written: what
// it answers then takes the place of what it said before (Reset). Of a command's
// output, which only grows, it reads what is new.

// searchFor is how long a search reads before it answers with what it has, where it
// can go on from there: in time for that answer to be out within readLimit.
const searchFor = readLimit * 2 / 3

// searchWhole is how long one may take where it can't: a longer one is refused, before
// it would pass for agy's files not answering.
const searchWhole = readLimit * 9 / 10

// Search finds the records of q's conversation, or of q.Item, a piece of its work,
// that hold every word of q.Search.
func (a *Adapter) Search(ctx context.Context, q node.SearchQuery) (model.Matches, error) {
	return a.transcripts.Search(ctx, q)
}

func (t *transcripts) Search(ctx context.Context, q node.SearchQuery) (model.Matches, error) {
	none := model.Matches{SessionID: q.SessionID, Item: q.Item, Matches: []model.Match{}}
	var from cursor
	if q.After != "" {
		var err error
		if from, err = parseCursor(q.After); err != nil {
			return none, err
		}
	}
	id, search := q.SessionID, t.search
	if q.Item != "" {
		id = q.Item
	}
	if m := taskID.FindStringSubmatch(q.Item); m != nil {
		id, search = m[1], t.searchOutput
	}
	out, err := ask(ctx, t, id, func(ctx context.Context) (model.Matches, error) {
		out, m := none, harness.NewMatcher(q.Search, searchFor)
		if err := search(ctx, q, from, m, &out); err != nil {
			return none, err
		}
		m.Into(&out)
		return out, nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		none.Missing = true
		return none, nil
	}
	if err != nil {
		return none, err
	}
	return out, nil
}

// search has m look at the records of q's transcript, unless nothing has come after
// from; or it is node.ErrTooLong.
func (t *transcripts) search(ctx context.Context, q node.SearchQuery, from cursor, m *harness.Matcher, out *model.Matches) error {
	within, cancel := context.WithTimeout(ctx, searchWhole)
	defer cancel()
	err := t.searchAll(within, q, from, m, out)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return node.ErrTooLong
	}
	return err
}

func (t *transcripts) searchAll(ctx context.Context, q node.SearchQuery, from cursor, m *harness.Matcher, out *model.Matches) (err error) {
	p, err := t.pages(ctx, q.SessionID, q.Item, q.Cwd)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, p.Close()) }()
	end := p.cursor(p.end, noFloor)
	if out.End = end.String(); from == end {
		return nil
	}
	out.Reset = from != (cursor{})
	lines, _, err := p.since(ctx, 0)
	if err != nil {
		return err
	}
	o := p.wholes()
	look := func() {
		for i, r := range o.records {
			m.Look(r, o.parts[i]...)
		}
	}
	for _, sp := range lines {
		if err := ctx.Err(); err != nil {
			return err
		}
		l, _, err := p.line(sp)
		if err != nil {
			return err
		}
		if l.long && (l.begins() || l.Kind == lineResult) {
			out.TooLong++
		}
		if l.goesOn() { // what the last such line called has its results
			o.settle()
			look()
			o = p.wholes()
		}
		o.take(l)
	}
	look()
	return nil
}

// wholes is a recorder that keeps whole texts.
func (p pager) wholes() *recorder {
	o := p.recorder()
	o.whole = true
	return o
}

// searchOutput has m look at what q.Item, a command, wrote from from on, or at all
// of it where that is no place in it.
func (t *transcripts) searchOutput(ctx context.Context, q node.SearchQuery, from cursor, m *harness.Matcher, out *model.Matches) (err error) {
	s, err := t.openOutput(ctx, q.SessionID, q.Item)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	begun, err := s.startsLine(from.offset)
	if err != nil {
		return err
	}
	if from != (cursor{}) && (from.file != s.inode || !begun) {
		out.Reset, from = true, cursor{}
	}
	end := cursor{file: s.inode, offset: from.offset, floor: noFloor}
	err = s.forward(ctx, from.offset, func(sp span) (bool, error) {
		r, err := s.said(sp)
		if err != nil {
			return false, err
		}
		b, err := s.read(sp.start, min(sp.size(), maxLine))
		if err != nil {
			return false, err
		}
		if sp.size() > maxLine {
			out.TooLong++
		}
		m.Look(r, allOf(string(b), r.Text))
		if b[len(b)-1] == '\n' || sp.size() > maxLine {
			end.offset = sp.stop // else its last line has no end yet, and is read again
		}
		out.More = m.Late() && sp.stop < s.end
		return !out.More, nil
	})
	out.End = end.String()
	return err
}
