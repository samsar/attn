package antigravity

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/textutil"
)

// agy writes what a command says in the background to a file of its own as the
// command says it, so its last line may have no end yet: it is shown as it is,
// and what comes after it is a line of its own.

func (t *transcripts) outputPath(conversation, task string) string {
	return filepath.Join(t.brain, conversation, generatedDir, tasksDir, task+taskEnd)
}

// hasOutput reports whether the command whose id is given has a file.
func (t *transcripts) hasOutput(ctx context.Context, id string) bool {
	m := taskID.FindStringSubmatch(id)
	if m == nil {
		return false
	}
	info, err := ask(ctx, t, m[1], func(context.Context) (fs.FileInfo, error) { return t.stat(t.outputPath(m[1], m[2])) })
	return err == nil && info.Mode().IsRegular()
}

// openOutput opens what a command wrote whose id is item, of conversation session or
// one of its subagents.
func (t *transcripts) openOutput(ctx context.Context, session, item string) (*source, error) {
	m := taskID.FindStringSubmatch(item)
	if m == nil {
		return nil, fs.ErrNotExist
	}
	if m[1] != session {
		if err := t.descends(ctx, m[1], session); err != nil {
			return nil, err
		}
	}
	return t.open(t.outputPath(m[1], m[2]), true)
}

// output returns the window q asks for of what q.Item, a command, wrote.
func (t *transcripts) output(ctx context.Context, q node.TranscriptQuery, from cursor, limit int) (_ window, err error) {
	s, err := t.openOutput(ctx, q.SessionID, q.Item)
	if err != nil {
		return window{}, err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	end := cursor{file: s.inode, offset: s.end, floor: noFloor}
	w := window{size: s.size}
	if q.At != "" {
		from.file = s.inode // a record's id names none
		if at, err := s.startsLine(from.offset); err != nil {
			return window{}, err
		} else if !at || from.offset == s.end {
			from.offset = s.end + 1 // it has no such line
		}
	}
	if from != (cursor{}) && (from.file != s.inode || from.offset > s.end) {
		w.reset, from = true, cursor{}
	}
	at, budget, around := from, pageBudget, q.At != "" && !w.reset
	take := func(sp span) (bool, error) {
		r, err := s.said(sp)
		if err != nil {
			return false, err
		}
		w.records = append(w.records, r)
		budget -= len(r.Text)
		return len(w.records) < limit && budget > 0, nil
	}
	forward := func() error {
		return s.forward(ctx, from.offset, func(sp span) (bool, error) {
			w.end.offset = sp.stop
			return take(sp)
		})
	}
	if q.After != "" && !w.reset {
		w.end = at
		err = forward()
		w.more = w.end.offset < s.end
		return w, err
	}
	if at == (cursor{}) {
		at, w.end = end, end
	}
	if around {
		limit = max(limit/2, 1)
	}
	err = s.back(ctx, at.offset, func(sp span) (bool, error) {
		w.start = cursor{file: s.inode, offset: sp.start, floor: noFloor}
		return take(sp)
	})
	slices.Reverse(w.records)
	if w.start.offset == 0 {
		w.start = cursor{}
	}
	if err == nil && around {
		w.end, limit, budget = at, limit+len(w.records), pageBudget
		err = forward()
		w.more = w.end.offset < s.end
	}
	return w, err
}

// said is the record of a line of a command's output.
func (s *source) said(sp span) (model.Record, error) {
	b, err := s.read(sp.start, min(sp.size(), recordRunes*utf8.UTFMax))
	if err != nil {
		return model.Record{}, err
	}
	text, cut := textutil.Text(strings.TrimRight(string(b), "\r\n"), recordRunes)
	return model.Record{
		ID: recordID(sp.start, 1), Kind: model.RecordOutput,
		Text: text, Cut: cut || int64(len(b)) < sp.size(),
	}, nil
}
