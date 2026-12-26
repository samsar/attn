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
	var from cursor
	var at int64
	var err error
	switch given := q.Before + q.After; {
	case given != "" && (q.At != "" || q.Before != "" && q.After != ""):
		err = fmt.Errorf("%w: more than one of before, after and at", node.ErrBadCursor)
	case given != "":
		from, err = parseCursor(given)
	case q.At != "":
		at, err = recordNumber(q.At)
	}
	if err != nil {
		return out, err
	}
	limit := q.Limit
	if limit <= 0 || limit > maxPage {
		limit = defaultPage
	}
	var got window
	switch {
	case isCommand(q.Item):
		got, err = r.output(ctx, q, from, at, limit)
	case q.At != "":
		got, err = r.around(ctx, q, at, limit)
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
	out.More = got.more
	return out, nil
}

// isCommand reports whether item, a piece of a thread's work, is a command, not
// a subagent.
func isCommand(item string) bool { return item != "" && !threadID.MatchString(item) }

// window is what a read found: records, oldest first, and the cursors
// around them; more says that others follow end already.
type window struct {
	records     []model.Record
	start, end  cursor
	more, reset bool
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

// around returns the records of the line named at, with as many before it as
// after it; the end, reset, when the history has no such line.
func (r *Reader) around(ctx context.Context, q node.TranscriptQuery, at int64, limit int) (_ window, err error) {
	h, err := r.opened(q)
	if err != nil {
		return window{}, err
	}
	defer func() { err = errors.Join(err, h.close()) }()
	if !h.own().readable() {
		return h.lastPage(ctx, limit)
	}
	p, ok, err := h.after(ctx, at)
	if err != nil {
		return window{}, err
	}
	if !ok {
		w, err := h.lastPage(ctx, limit)
		w.reset = true
		return w, err
	}
	w, err := h.pageBefore(ctx, p, max(limit/2, 1))
	if err != nil {
		return window{}, err
	}
	then, err := h.pageAfter(ctx, p, max(limit-len(w.records), 1))
	w.records, w.end, w.more = append(w.records, then.records...), then.end, then.more
	return w, err
}

func (h *history) lastPage(ctx context.Context, limit int) (window, error) {
	end := h.newest()
	w, err := h.pageBefore(ctx, end, limit)
	w.end = h.cursor(end)
	return w, err
}

func (h *history) pageBefore(ctx context.Context, at place, limit int) (window, error) {
	if own := h.own(); !own.readable() {
		return window{records: []model.Record{oldFormatNotice(own)}}, nil
	}
	var byLine [][]model.Record // the last line first
	count, budget := 0, pageBudget
	stopped, begun, err := h.back(ctx, at, func(l line) bool {
		records := recordsOf(l, h.own().meta.Cwd, false).records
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

// oldFormatNotice is what a transcript shows of a thread that p, its rollout,
// keeps in the older format.
func oldFormatNotice(p *part) model.Record {
	return model.Record{ID: "0.0", At: parseTime(p.meta.Began), Kind: model.RecordNotice, Notice: model.NoticeInfo, Text: oldFormat}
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
	path = h.own().file.path
	at, ok, err := h.find(from)
	if err != nil {
		return window{}, "", err
	}
	if !ok {
		w, err := h.lastPage(ctx, limit)
		w.reset = true
		return w, path, err
	}
	w, err := h.pageAfter(ctx, at, limit)
	return w, path, err
}

// pageAfter returns the records from at on: limit of them, or as many as
// pageBudget and scanBytes allow.
func (h *history) pageAfter(ctx context.Context, at place, limit int) (window, error) {
	budget, readable := pageBudget, h.own().readable()
	var w window
	stopped, more, err := h.forward(ctx, at, func(l line) bool {
		if readable {
			records := recordsOf(l, h.own().meta.Cwd, false).records
			w.records = append(w.records, records...)
			budget -= sizeOf(records)
		}
		return len(w.records) < limit && budget > 0
	})
	w.end, w.more = h.cursor(stopped), more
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
