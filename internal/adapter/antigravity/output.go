package antigravity

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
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

// output returns the window q asks for of what a command wrote: task of
// conversation, which is q.SessionID or one of its subagents.
func (t *transcripts) output(ctx context.Context, q node.TranscriptQuery, conversation, task string, from cursor, limit int) (_ window, err error) {
	if conversation != q.SessionID {
		if err := t.descends(ctx, conversation, q.SessionID); err != nil {
			return window{}, err
		}
	}
	s, err := t.open(t.outputPath(conversation, task), true)
	if err != nil {
		return window{}, err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	end := cursor{file: s.inode, offset: s.end, floor: noFloor}
	w := window{size: s.size}
	if from != (cursor{}) && (from.file != s.inode || from.offset > s.end) {
		w.reset, from = true, cursor{}
	}
	at, budget := from, pageBudget
	take := func(sp span) (bool, error) {
		r, err := s.said(sp)
		if err != nil {
			return false, err
		}
		w.records = append(w.records, r)
		budget -= len(r.Text)
		return len(w.records) < limit && budget > 0, nil
	}
	if q.After != "" && !w.reset {
		w.end = at
		err = s.forward(ctx, from.offset, func(sp span) (bool, error) {
			w.end.offset = sp.stop
			return take(sp)
		})
		return w, err
	}
	if at == (cursor{}) {
		at, w.end = end, end
	}
	err = s.back(ctx, at.offset, func(sp span) (bool, error) {
		w.start = cursor{file: s.inode, offset: sp.start, floor: noFloor}
		return take(sp)
	})
	slices.Reverse(w.records)
	if w.start.offset == 0 {
		w.start = cursor{}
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
		ID: strconv.FormatInt(sp.start, cursorBase) + ".0", Kind: model.RecordOutput,
		Text: text, Cut: cut || int64(len(b)) < sp.size(),
	}, nil
}
