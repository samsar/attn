package codex

import (
	"context"
	"errors"
	"io/fs"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// Search finds the records of thread q.SessionID, or of q.Item, one of its
// subagents or commands, that hold every word of q.Search. Codex writes an item
// once it is done, so that a search for what is written since reads that alone.
func (r *Reader) Search(ctx context.Context, q node.SearchQuery) (model.Matches, error) {
	return r.search(ctx, q, harness.SearchTime)
}

func (r *Reader) search(ctx context.Context, q node.SearchQuery, limit time.Duration) (model.Matches, error) {
	none := model.Matches{SessionID: q.SessionID, Item: q.Item, Matches: []model.Match{}}
	var from cursor
	if q.After != "" {
		var err error
		if from, err = parseCursor(q.After); err != nil {
			return none, err
		}
	}
	look := r.searchThread
	if isCommand(q.Item) {
		look = r.searchOutput
	}
	out := none
	err := look(ctx, q, from, limit, &out)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, errNoMeta):
		none.Missing = true
		return none, nil
	case err != nil:
		return none, pathless(err)
	}
	return out, nil
}

// searchThread goes through a thread's history from from on, or from its
// beginning where that is no place in it.
func (r *Reader) searchThread(ctx context.Context, q node.SearchQuery, from cursor, limit time.Duration, out *model.Matches) (err error) {
	h, err := r.opened(node.TranscriptQuery{SessionID: q.SessionID, Item: q.Item})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, h.close()) }()
	at, found := place{}, false
	if from != (cursor{}) {
		if at, found, err = h.find(from); err != nil {
			return err
		}
		out.Reset = !found
	}
	if !found {
		at = h.begin()
	}
	m := harness.NewMatcher(q.Search, limit)
	if !h.own().readable() {
		if !found {
			m.Look(oldFormatNotice(h.own()))
		}
		m.Into(out)
		out.End = h.cursor(h.newest()).String()
		return nil
	}
	for out.More = true; out.More; {
		at, out.More, err = h.forward(ctx, at, func(l line) bool {
			if l.long > 0 {
				out.TooLong++
			}
			records := recordsOf(l, h.own().meta.Cwd, true)
			for i, r := range records.records {
				m.Look(r, records.parts[i]...)
			}
			return !m.Late()
		})
		if err != nil {
			return err
		}
		if m.Late() {
			break
		}
	}
	m.Into(out)
	out.End = h.cursor(at).String()
	return nil
}

// searchOutput goes through what a command wrote, which nothing follows.
func (r *Reader) searchOutput(ctx context.Context, q node.SearchQuery, from cursor, limit time.Duration, out *model.Matches) error {
	lines, err := r.outputLines(ctx, q.SessionID, q.Item)
	if err != nil {
		return err
	}
	if from != (cursor{}) && (from.rollout != q.SessionID || from.offset > int64(len(lines))) {
		out.Reset, from = true, cursor{}
	}
	m := harness.NewMatcher(q.Search, limit)
	for i := boundedInt(from.offset, len(lines)); i < len(lines); i++ {
		record := outputRecord(i, lines[i])
		m.Look(record, allOf(lines[i], record.Text))
	}
	m.Into(out)
	out.End = cursor{q.SessionID, int64(len(lines))}.String()
	return nil
}
