package codex

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

const (
	// defaultPage is a page's size unless fewer are asked for; maxPage is the
	// most one may ask for.
	defaultPage = 100
	maxPage     = 500
	// pageBudget caps a page's text and result lines, well under the 4 MiB
	// the API client reads.
	pageBudget = 1 << 20
	// maxWait is the longest a read after a cursor waits for something new:
	// the API client gives up on an answer that takes 10 s to begin.
	maxWait = 5 * time.Second
	// waitStep is how often a waiting read looks whether the rollout grew.
	waitStep = 250 * time.Millisecond
	// maxWaiting caps the reads waiting at once; past it one is refused
	// (node.ErrBusy) rather than answered early, so that clients polling in a
	// loop neither pile up nor spin.
	maxWaiting = 64
	// busyWarnEvery limits how often the log says that reads were refused.
	busyWarnEvery = time.Minute
)

// oldFormat stands in a transcript for what a thread from before Codex 0.180
// says, which it kept in another form.
const oldFormat = "Codex keeps this conversation in its older format, which attn doesn't read: `codex migrate-rollouts --apply` converts it"

// Read returns the window q asks for of thread q.SessionID's transcript, or
// of that of q.Item, one of its subagents, or of the output of q.Item, one of
// its commands that went on behind its turn.
func (r *Reader) Read(ctx context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	out := model.Transcript{SessionID: q.SessionID, Item: q.Item, Records: []model.Record{}}
	if q.Before != "" && q.After != "" {
		return out, fmt.Errorf("%w: before and after both given", node.ErrBadCursor)
	}
	var from cursor
	if given := q.Before + q.After; given != "" {
		var err error
		if from, err = parseCursor(given); err != nil {
			return out, err
		}
	}
	limit := q.Limit
	if limit <= 0 || limit > maxPage {
		limit = defaultPage
	}
	var got window
	var err error
	switch {
	case q.Item != "" && !threadID.MatchString(q.Item):
		got, err = r.output(ctx, q, from, limit)
	case q.After != "":
		got, err = r.follow(ctx, q, from, limit)
	default:
		got, err = r.page(ctx, q, from, limit)
	}
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, errNoMeta):
		out.Missing = true
		return out, nil
	case err != nil:
		return out, pathless(err)
	}
	out.Records, out.Start, out.End, out.Reset = append(out.Records, got.records...), got.start.String(), got.end.String(), got.reset
	return out, nil
}

// window is what a read found: records, oldest first, and the cursors
// around them.
type window struct {
	records    []model.Record
	start, end cursor
	reset      bool
}

// opened opens the history q reads; fs.ErrNotExist when it has none, as for
// an item that isn't one of the thread's subagents.
func (r *Reader) opened(q node.TranscriptQuery) (*history, error) {
	all, err := r.rollouts()
	if err != nil {
		return nil, err
	}
	if q.Item == "" {
		return all.open(q.SessionID)
	}
	h, err := all.open(q.Item)
	if err != nil {
		return nil, err
	}
	if m := h.own().meta; m.Parent != q.SessionID && m.Session != q.SessionID {
		return nil, errors.Join(fs.ErrNotExist, h.close())
	}
	return h, nil
}

// page returns the records before from, or without a cursor the last ones:
// limit of them, or as many as pageBudget and scanBytes allow. A cursor the
// history no longer has is answered with its end, reset.
func (r *Reader) page(ctx context.Context, q node.TranscriptQuery, from cursor, limit int) (_ window, err error) {
	h, err := r.opened(q)
	if err != nil {
		return window{}, err
	}
	defer func() { err = errors.Join(err, h.close()) }()
	if from == (cursor{}) {
		return h.lastPage(ctx, limit)
	}
	at, ok, err := h.find(from)
	if err != nil {
		return window{}, err
	}
	if !ok {
		w, err := h.lastPage(ctx, limit)
		w.reset = true
		return w, err
	}
	return h.pageBefore(ctx, at, limit)
}

func (h *history) lastPage(ctx context.Context, limit int) (window, error) {
	end := h.newest()
	w, err := h.pageBefore(ctx, end, limit)
	w.end = h.cursor(end)
	return w, err
}

func (h *history) pageBefore(ctx context.Context, at place, limit int) (window, error) {
	if own := h.own(); !own.readable() {
		return window{records: []model.Record{{ID: "0.0", At: parseTime(own.meta.Began), Kind: model.RecordNotice, Notice: model.NoticeInfo, Text: oldFormat}}}, nil
	}
	var byLine [][]model.Record // the last line first
	count, budget := 0, pageBudget
	stopped, begun, err := h.back(ctx, at, func(l line) bool {
		records := recordsOf(l, h.own().meta.Cwd)
		byLine = append(byLine, records)
		count += len(records)
		budget -= sizeOf(records)
		return count < limit && budget > 0
	})
	if err != nil {
		return window{}, err
	}
	var w window
	for _, records := range slices.Backward(byLine) {
		w.records = append(w.records, records...)
	}
	if !begun {
		w.start = h.cursor(stopped)
	}
	return w, nil
}

// sizeOf is the text records hold, in bytes.
func sizeOf(records []model.Record) int {
	n := 0
	for _, r := range records {
		n += len(r.Text)
		if r.Tool != nil {
			n += len(r.Tool.Input)
			for _, l := range r.Tool.Result.Head {
				n += len(l)
			}
		}
	}
	return n
}

// follow returns the records after from, waiting up to q.Wait for any. A
// cursor the thread's rollout no longer has is answered with the end, reset.
func (r *Reader) follow(ctx context.Context, q node.TranscriptQuery, from cursor, limit int) (window, error) {
	deadline, done, err := r.await(q.Wait)
	if err != nil {
		return window{}, err
	}
	defer done()
	for {
		w, path, err := r.followOnce(ctx, q, from, limit)
		if err != nil || w.reset || w.end != from {
			return w, err
		}
		if grew, err := grows(ctx, path, from.offset, deadline); err != nil || !grew {
			return w, err
		}
	}
}

// await counts a read that waits for wait, until done, and says until when it
// may; node.ErrBusy when too many do.
func (r *Reader) await(wait time.Duration) (deadline time.Time, done func(), err error) {
	if wait = min(max(wait, 0), maxWait); wait == 0 {
		return time.Now(), func() {}, nil
	}
	if r.waiting.Add(1) > maxWaiting {
		r.waiting.Add(-1)
		r.warnBusy()
		return time.Time{}, nil, node.ErrBusy
	}
	return time.Now().Add(wait), func() { r.waiting.Add(-1) }, nil
}

// followOnce is follow without waiting; path is the rollout it read.
func (r *Reader) followOnce(ctx context.Context, q node.TranscriptQuery, from cursor, limit int) (_ window, path string, err error) {
	h, err := r.opened(q)
	if err != nil {
		return window{}, "", err
	}
	defer func() { err = errors.Join(err, h.close()) }()
	own := h.own()
	at, err := own.startsLine(from.offset)
	if err != nil {
		return window{}, "", err
	}
	if own.file.id != from.rollout || !at || from.offset > own.end {
		w, err := h.lastPage(ctx, limit)
		w.reset = true
		return w, own.file.path, err
	}
	w, err := h.pageAfter(ctx, from.offset, limit)
	return w, own.file.path, err
}

// pageAfter returns the records the thread's own rollout has from offset on.
func (h *history) pageAfter(ctx context.Context, offset int64, limit int) (window, error) {
	own, stopped, budget := h.own(), offset, pageBudget
	var w window
	err := own.forward(offset, func(start, stop int64) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		l, ok, err := own.line(start, stop)
		if err != nil {
			return false, err
		}
		stopped = stop
		if l.place.offset = start; ok && own.readable() && own.theirs(l) {
			records := recordsOf(l, own.meta.Cwd)
			w.records = append(w.records, records...)
			budget -= sizeOf(records)
		}
		return len(w.records) < limit && budget > 0 && stop-offset < scanBytes, nil
	})
	w.end = h.cursor(place{offset: stopped})
	return w, err
}

// grows waits until the rollout at path is longer than size or gone, or
// deadline (false).
func grows(ctx context.Context, path string, size int64, deadline time.Time) (bool, error) {
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return false, nil
		}
		step := time.NewTimer(min(waitStep, left))
		select {
		case <-ctx.Done():
			step.Stop()
			return false, ctx.Err()
		case <-step.C:
		}
		// A compressed rollout isn't at its path, and doesn't grow: Codex
		// expands one before it writes to it.
		info, err := os.Stat(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if _, err := os.Stat(path + packedExt); errors.Is(err, fs.ErrNotExist) {
				return true, nil
			}
		case err != nil:
			return false, err
		case info.Size() > size:
			return true, nil
		}
	}
}

// warnBusy logs a refused read, at most once every busyWarnEvery.
func (r *Reader) warnBusy() {
	now, last := time.Now().UnixNano(), r.warned.Load()
	if now-last >= int64(busyWarnEvery) && r.warned.CompareAndSwap(last, now) {
		r.log.Warn("Codex transcript reads refused: too many waiting", "max", maxWaiting)
	}
}
