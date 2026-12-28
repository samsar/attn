package codex

import (
	"context"
	"errors"
	"io/fs"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/textutil"
)

// Codex writes a command's output once the command has ended, all at once and
// at most 64 KiB of it. So a window on it is one of its lines, a cursor how
// many come before it, and nothing ever follows.

// output returns the window q asks for of the output of q.Item, a command that
// thread q.SessionID began; fs.ErrNotExist when there is none, or none yet.
// With q.At, it is the one around line at.
func (r *Reader) output(ctx context.Context, q node.TranscriptQuery, from cursor, at int64, limit int) (window, error) {
	lines, err := r.outputLines(ctx, q.SessionID, q.Item)
	if err != nil {
		return window{}, err
	}
	end := len(lines)
	begin := max(end-limit, 0)
	place := boundedInt(from.offset, end)
	var w window
	switch {
	case q.Before != "":
		begin, end = max(place-limit, 0), place
	case q.After != "":
		begin, end = place, min(place+limit, end)
	case q.At != "" && at < int64(end):
		begin = max(boundedInt(at, end)-limit/2, 0)
		end = min(begin+limit, end)
	case q.At != "":
		w.reset = true
	}
	if q.After != "" && begin == end {
		if err := r.idle(ctx, q.Wait); err != nil {
			return window{}, err
		}
	}
	w.end, w.more = cursor{q.SessionID, int64(end)}, q.Before == "" && end < len(lines)
	if begin > 0 {
		w.start = cursor{q.SessionID, int64(begin)}
	}
	for i := begin; i < end; i++ {
		w.records = append(w.records, outputRecord(i, lines[i]))
	}
	return w, nil
}

// boundedInt converts n to int clamped to [0, hi], checking math.MaxInt
// explicitly so narrowing from int64 cannot overflow on 32-bit targets.
func boundedInt(n int64, hi int) int {
	if n <= 0 || hi <= 0 {
		return 0
	}
	if n > math.MaxInt {
		return hi
	}
	v := int(n)
	if v > hi {
		return hi
	}
	return v
}

// outputRecord is line i of an output.
func outputRecord(i int, line string) model.Record {
	s, cut := textutil.Text(line, recordRunes)
	return model.Record{ID: strconv.Itoa(i) + ".0", Kind: model.RecordOutput, Text: s, Cut: cut}
}

// outputLines are the lines of what the command whose item is id wrote.
func (r *Reader) outputLines(ctx context.Context, thread, id string) ([]string, error) {
	text, err := r.outputOf(ctx, thread, id)
	if text = strings.TrimRight(text, "\r\n"); err != nil || text == "" {
		return nil, err
	}
	return strings.Split(text, "\n"), nil
}

// outputOf is what the command whose item is id wrote.
func (r *Reader) outputOf(ctx context.Context, thread, id string) (_ string, err error) {
	all, err := r.rollouts()
	if err != nil {
		return "", err
	}
	h, err := all.open(thread)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, h.close()) }()
	var found *item
	_, _, err = h.back(ctx, h.newest(), func(l line) bool {
		if it := l.payload.Item; l.kind == typeItem && it.Type == itemCommand && it.ID == id && !l.inherited {
			found = &it
		}
		return found == nil && !l.inherited
	})
	if err == nil && found == nil {
		err = fs.ErrNotExist
	}
	if err != nil {
		return "", err
	}
	return commandOutput(*found), nil
}

// idle waits out a read for more where none can come, so that a client that
// follows asks no sooner than of what may grow.
func (r *Reader) idle(ctx context.Context, wait time.Duration) error {
	deadline, done, err := r.await(wait)
	if err != nil {
		return err
	}
	defer done()
	t := time.NewTimer(time.Until(deadline))
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
