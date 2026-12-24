package codex

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// The names of a limit's one or two windows. Nothing else tells them apart,
// since both may be of one length.
const (
	slotPrimary   = "primary"
	slotSecondary = "secondary"
)

const (
	// mainLimit is the limit every plan has, and the id of one given without
	// any. The others are kept for some models.
	mainLimit = "codex"
	// usageRollouts is how many rollouts, the last written first, are read
	// for limits, and usageBytes how much of each one's end.
	usageRollouts = 20
	usageBytes    = 1 << 20
	// idleWithin is how far from a whole window away the reset of one that
	// isn't running may be.
	idleWithin = 2 * time.Minute
)

// UnmarshalJSON takes the limit only when all attn reads of it is of the form
// it knows, and else leaves l empty, which says nothing: a number attn can't
// read must never pass for 0%.
func (l *rolloutLimit) UnmarshalJSON(b []byte) error {
	type plain rolloutLimit
	var p plain
	if json.Unmarshal(b, &p) == nil && rolloutLimit(p).numbered() {
		*l = rolloutLimit(p)
	}
	return nil
}

// numbered reports whether each window l has says how much of it is used.
func (l rolloutLimit) numbered() bool {
	return (l.Primary == nil || l.Primary.Used != nil) && (l.Secondary == nil || l.Secondary.Used != nil)
}

// limit is l as read at at.
func (l rolloutLimit) limit(at time.Time) model.UsageLimit {
	out := model.UsageLimit{ID: cmp.Or(textutil.Clean(l.ID, maxIDRunes), mainLimit), Name: textutil.Clean(l.Name, nameRunes), ReportedAt: at}
	if l.Primary != nil {
		out.Windows = append(out.Windows, l.Primary.window(slotPrimary, at))
	}
	if l.Secondary != nil {
		out.Windows = append(out.Windows, l.Secondary.window(slotSecondary, at))
	}
	return out
}

// over reports whether l, in a line written at at, was read before one of its
// windows last reset. Such a line only repeats what its session was once told,
// at a time nothing says, so it mustn't pass for a reading of at.
func (l rolloutLimit) over(at time.Time) bool {
	return slices.ContainsFunc([]*rolloutWindow{l.Primary, l.Secondary}, func(w *rolloutWindow) bool {
		return w != nil && w.ResetsAt > 0 && !time.Unix(w.ResetsAt, 0).After(at)
	})
}

func (w rolloutWindow) window(slot string, at time.Time) model.LimitWindow {
	out := model.LimitWindow{Slot: slot, Minutes: evenMinutes(w.Minutes), UsedPercent: w.Used}
	if w.ResetsAt > 0 && !w.idle(at) {
		out.ResetsAt = time.Unix(w.ResetsAt, 0).UTC()
	}
	return out
}

// idle reports whether w, as read at at, isn't running: nothing of it is
// used, and its reset is a whole window away, as it is at every reading until
// the window begins.
func (w rolloutWindow) idle(at time.Time) bool {
	begins := time.Unix(w.ResetsAt, 0).Add(-time.Duration(w.Minutes) * time.Minute)
	return w.Minutes > 0 && w.Used != nil && *w.Used == 0 && begins.Sub(at).Abs() <= idleWithin
}

// commonMinutes are the lengths windows are meant to have: five hours, a
// day, a week, a month and a year.
var commonMinutes = []int64{5 * 60, 24 * 60, 7 * 24 * 60, 30 * 24 * 60, 365 * 24 * 60}

// evenMinutes is the common length n is within a twentieth of, as Codex
// words one, else n: the server may give one a minute or so off.
func evenMinutes(n int64) int {
	for _, even := range commonMinutes {
		if d := n - even; max(d, -d)*20 <= even {
			return int(even)
		}
	}
	return int(max(n, 0))
}

// newest returns each limit of lists once, as last read: the main one first,
// then the others by id. One without a window says nothing, and never stands
// for one that has them: a turn on an API key or another provider writes it,
// whatever is used of the account's plan. Nor does one of no known time.
func newest(lists ...[]model.UsageLimit) []model.UsageLimit {
	last := map[string]model.UsageLimit{}
	for _, l := range slices.Concat(lists...) {
		if len(l.Windows) == 0 || l.ReportedAt.IsZero() {
			continue
		}
		if known, ok := last[l.ID]; !ok || l.ReportedAt.After(known.ReportedAt) {
			last[l.ID] = l
		}
	}
	return slices.SortedFunc(maps.Values(last), func(a, b model.UsageLimit) int {
		switch {
		case a.ID == b.ID:
			return 0
		case a.ID == mainLimit:
			return -1
		case b.ID == mainLimit:
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
}

// writtenRollout is a rollout and its file as it was when looked at.
type writtenRollout struct {
	rolloutFile
	info fs.FileInfo
}

// lastWritten returns the n rollouts last written to, the last first. It
// leaves out those Codex has compressed: they were last written a week ago or
// more, and finding the end of one takes expanding it all.
func (all rollouts) lastWritten(n int) []writtenRollout {
	files := make([]writtenRollout, 0, len(all.byID))
	for _, f := range all.byID {
		if info, err := os.Stat(f.path); err == nil {
			files = append(files, writtenRollout{f, info})
		}
	}
	slices.SortFunc(files, func(a, b writtenRollout) int {
		return cmp.Or(b.info.ModTime().Compare(a.info.ModTime()), strings.Compare(b.id, a.id))
	})
	return files[:min(n, len(files))]
}

// readTo is how far a rollout was read, and its file as it was then.
type readTo struct {
	file fs.FileInfo
	end  int64
}

// limitsIn returns the limits that the end of rollout f names, past what was
// was read to, and where that end is. It passes over a limit that had reset
// before its line was written.
func limitsIn(ctx context.Context, f writtenRollout, was readTo) (limits []model.UsageLimit, end int64, err error) {
	p, err := openPart(f.rolloutFile)
	if err != nil {
		return nil, 0, err
	}
	defer func() { err = errors.Join(err, p.close()) }()
	from := p.end - usageBytes
	if was.file != nil && os.SameFile(was.file, f.info) && was.end <= p.end {
		from = max(from, was.end)
	}
	err = p.back(p.end, func(start, stop int64) (bool, error) {
		if stop <= from {
			return false, nil
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		l, ok, err := p.line(start, stop)
		if ok && l.kind == typeTokens && l.payload.Limits != nil && !l.payload.Limits.over(l.at) && p.theirs(l) {
			limits = append(limits, l.payload.Limits.limit(l.at))
		}
		return true, err
	})
	return newest(limits), p.end, err
}
