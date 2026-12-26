package codex

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"strconv"
	"strings"

	"github.com/samsar/attn/internal/node"
)

const (
	// scanBytes caps how much of a thread's history one read goes through.
	scanBytes = 8 << 20
	// maxParts caps the rollouts a history is followed through, a fork of a
	// fork and so on.
	maxParts = 16
)

// history is what a thread says from its beginning: its own rollout and,
// for a fork, the parent's up to where it was forked, or for a thread
// reverted its earlier one's up to there, and so on back. Each is opened as
// a read reaches it.
type history struct {
	all   rollouts
	parts []*part // the thread's own first
	// cut reports that the history goes further back than can be read: a
	// parent is gone or damaged, or there are more than maxParts.
	cut bool
}

// part is one rollout of a history.
type part struct {
	*source
	file rolloutFile
	meta sessionMeta
	// end is where the thread's lines end in it, and beyond the first ordinal
	// that isn't the thread's.
	end    int64
	beyond int64
}

// place is a line's place in a history: its part, and where it starts or,
// for a place to read on from, where the lines before it end.
type place struct {
	part   int
	offset int64
}

// open opens thread's history; fs.ErrNotExist when it has no rollout.
func (all rollouts) open(thread string) (*history, error) {
	f, ok := all.byThread[thread]
	if !ok {
		return nil, fs.ErrNotExist
	}
	p, err := openPart(f)
	if err != nil {
		return nil, err
	}
	return &history{all: all, parts: []*part{p}}, nil
}

// errNoMeta means a rollout doesn't begin with a session_meta: Codex is
// still writing it, or it isn't one.
var errNoMeta = errors.New("a Codex rollout without its first line")

func openPart(f rolloutFile) (*part, error) { return openPartWithin(context.Background(), f) }

// openPartWithin opens f, giving up on unpacking a compressed one once ctx is
// over.
func openPartWithin(ctx context.Context, f rolloutFile) (*part, error) {
	s, err := openRollout(ctx, f.path)
	if err != nil {
		return nil, err
	}
	p := &part{source: s, file: f, beyond: math.MaxInt64}
	var ok bool
	if p.meta, ok = parseMeta(s.first); !ok {
		return nil, errors.Join(errNoMeta, s.close())
	}
	if p.end, err = s.complete(); err != nil {
		return nil, errors.Join(err, s.close())
	}
	return p, nil
}

func (h *history) close() error {
	errs := make([]error, 0, len(h.parts))
	for _, p := range h.parts {
		errs = append(errs, p.close())
	}
	return errors.Join(errs...)
}

// own is the thread's own rollout.
func (h *history) own() *part { return h.parts[0] }

// reach opens parts until there is an i-th, reporting whether there is. A
// parent that can't be opened cuts the history there: what the thread says
// itself is still readable. So does a part whose own beginning can't be read,
// or its parent would seem to come right before the rest of it.
func (h *history) reach(i int) bool {
	for len(h.parts) <= i {
		last := h.parts[len(h.parts)-1]
		if last.base > 0 {
			h.cut = true
			return false
		}
		base := last.meta.Base
		if base == nil || last.meta.OwnFrom > 0 || h.cut {
			return false
		}
		f, ok := h.all.byID[base.Rollout]
		if !ok || len(h.parts) >= maxParts {
			h.cut = true
			return false
		}
		p, err := openPart(f)
		if err != nil {
			h.cut = true
			return false
		}
		h.parts = append(h.parts, p)
		p.beyond = min(base.Ordinal, last.beyond)
		// The ordinal decides what is the thread's; the offset, where it can be
		// checked, spares reading what the parent wrote since.
		if at, err := p.startsLine(base.Offset); err == nil && at && base.Offset > 0 {
			p.end = min(p.end, base.Offset)
		} else if end, ok, err := p.endBefore(p.beyond); err == nil && ok {
			p.end = end
		}
	}
	return true
}

// endBefore is where the last line with an ordinal below beyond ends; false when
// none is known to have one.
func (p *part) endBefore(beyond int64) (end int64, found bool, err error) {
	err = p.back(p.end, func(start, stop int64) (bool, error) {
		n, ok, err := p.ordinal(start, stop)
		if found = ok && n > 0 && n < beyond; found {
			end = stop
		}
		return !found, err
	})
	return end, found, err
}

// missedOwn reports whether a read that ended as back says left out some of
// what the thread said itself: it stopped before coming to a parent, or what
// was cut is the thread's own, the beginning of a compressed rollout or what
// came before a revert. A fork whose parent is gone has all of its own.
func (h *history) missedOwn(stopped place, begun bool) bool {
	p := h.parts[stopped.part]
	if p.file.thread != h.own().file.thread {
		return false
	}
	return !begun || h.cut && (p.base > 0 || p.file.id != p.file.thread)
}

// readable reports whether it is in the form attn reads a transcript from.
func (p *part) readable() bool { return p.meta.History == historyPaginated }

// theirs reports whether l is the thread's: not what a fork's parent went on
// to say, nor what a subagent was given to begin with.
func (p *part) theirs(l line) bool { return l.ordinal < p.beyond && l.ordinal >= p.meta.OwnFrom }

// newest is the place at the history's end.
func (h *history) newest() place { return place{offset: h.own().end} }

// back visits the lines attn reads before from, the last first, and on into
// the rollouts the thread goes on from, until visit says to stop, scanBytes
// are read, or nothing is left before stopped (begun).
func (h *history) back(ctx context.Context, from place, visit func(line) bool) (stopped place, begun bool, err error) {
	stopped = from
	left := int64(scanBytes)
	for {
		p, more := h.parts[stopped.part], true
		err := p.back(stopped.offset, func(start, stop int64) (bool, error) {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			l, ok, err := p.line(start, stop)
			if err != nil {
				return false, err
			}
			stopped.offset, left = start, left-(stop-start)
			if ok && p.theirs(l) {
				l.place, l.inherited = stopped, p.file.thread != h.own().file.thread
				more = visit(l)
			}
			more = more && left > 0
			return more, nil
		})
		switch {
		case err != nil:
			return stopped, false, err
		case !more && stopped.offset > 0:
			return stopped, false, nil
		case p.base > 0:
			h.cut = true
			return stopped, true, nil
		}
		next := stopped.part + 1
		if !h.reach(next) {
			return stopped, true, nil
		}
		stopped = place{next, h.parts[next].end}
		if !more {
			return stopped, false, nil
		}
	}
}

// forward visits the lines attn reads from from on, the first first, through the
// rollouts the thread went on in, until visit says to stop, scanBytes are read,
// or, with nothing left after stopped, more is false. Its parts are reached.
func (h *history) forward(ctx context.Context, from place, visit func(line) bool) (stopped place, more bool, err error) {
	stopped = from
	left := int64(scanBytes)
	for {
		p, on := h.parts[stopped.part], true
		err := p.forward(stopped.offset, func(start, stop int64) (bool, error) {
			if err := ctx.Err(); err != nil || stop > p.end {
				return false, err
			}
			l, ok, err := p.line(start, stop)
			if err != nil {
				return false, err
			}
			stopped.offset, left = stop, left-(stop-start)
			// Past base the first line held may have lost its beginning.
			if whole := start > p.base || p.base == 0; ok && whole && p.theirs(l) {
				l.place, l.inherited = place{stopped.part, start}, p.file.thread != h.own().file.thread
				on = visit(l)
			}
			on = on && left > 0
			return on, nil
		})
		switch {
		case err != nil:
			return stopped, false, err
		case !on:
			return stopped, stopped.part > 0 || stopped.offset < p.end, nil
		case stopped.part == 0:
			return stopped, false, nil
		}
		next := stopped.part - 1
		stopped = place{next, h.parts[next].base}
	}
}

// begin is the place where the history begins, as far back as it can be read.
func (h *history) begin() place {
	last := 0
	for h.reach(last + 1) {
		last++
	}
	return place{last, h.parts[last].base}
}

// after is the place after the line whose records' ids begin with number; false
// when there is none.
func (h *history) after(ctx context.Context, number int64) (at place, found bool, err error) {
	for i := 0; !found && h.reach(i); i++ {
		p := h.parts[i]
		err := p.back(p.end, func(start, stop int64) (bool, error) {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			ordinal, ok, err := p.ordinal(start, stop)
			if err != nil || !ok {
				return true, err
			}
			l := line{place: place{i, start}, ordinal: ordinal}
			if l.number() == number && p.theirs(l) {
				at, found = place{i, stop}, true
			}
			return l.number() > number, nil
		})
		if err != nil {
			return place{}, false, err
		}
	}
	return at, found, nil
}

// cursor names p to a client: its rollout's id and the offset. Rollouts are
// only appended to, so it holds as long as they do.
func (h *history) cursor(p place) cursor {
	return cursor{rollout: h.parts[p.part].file.id, offset: p.offset}
}

// cursor is a place as a client holds it. The zero cursor is none.
type cursor struct {
	rollout string
	offset  int64
}

func (c cursor) String() string {
	if c == (cursor{}) {
		return ""
	}
	return c.rollout + "." + strconv.FormatInt(c.offset, 10)
}

func parseCursor(s string) (cursor, error) {
	id, offset, _ := strings.Cut(s, ".")
	n, err := strconv.ParseInt(offset, 10, 64)
	if err != nil || n < 0 || !threadID.MatchString(id) {
		return cursor{}, fmt.Errorf("%w: %q", node.ErrBadCursor, s)
	}
	return cursor{rollout: id, offset: n}, nil
}

// find returns c's place; false when it isn't one in this history, whose
// thread was reverted or whose parent has gone since.
func (h *history) find(c cursor) (place, bool, error) {
	for i := 0; h.reach(i); i++ {
		p := h.parts[i]
		if p.file.id != c.rollout {
			continue
		}
		at, err := p.startsLine(c.offset)
		return place{i, c.offset}, at && c.offset <= p.end, err
	}
	return place{}, false, nil
}

// id names the n-th record of l in its transcript.
func (l line) id(n int) string {
	return strconv.FormatInt(l.number(), 10) + "." + strconv.Itoa(n)
}

// number is what l's records are named by: its ordinal, which a fork's go on from
// its parent's, or without one its place.
func (l line) number() int64 { return cmp.Or(l.ordinal, l.place.offset) }

// recordNumber is the number in a record's id.
func recordNumber(id string) (int64, error) {
	number, nth, ok := strings.Cut(id, ".")
	n, err := strconv.ParseInt(number, 10, 64)
	_, nerr := strconv.ParseUint(nth, 10, 32)
	if !ok || err != nil || nerr != nil || n < 0 {
		return 0, fmt.Errorf("%w: %q is no record's id", node.ErrBadCursor, id)
	}
	return n, nil
}
