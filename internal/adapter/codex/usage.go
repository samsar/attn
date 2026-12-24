package codex

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/textutil"
)

// Usage is how much of an account's limits is used, by limit, sorted by id.
type Usage struct {
	Limits []Limit
}

// Limit is one of an account's limits: "codex", which most plans have
// alone, or one kept for some models.
type Limit struct {
	ID string
	// Name is what OpenAI calls it; "" when it has no name.
	Name    string
	Windows []Window
	// ReadAt is when it was read: when Codex wrote it down, or was asked.
	ReadAt time.Time
}

// Window is one of a limit's one or two windows. Its slot names it, since
// both may be of one length; the rest may be unknown.
type Window struct {
	Slot        Slot
	Minutes     int      // 0 when unknown
	UsedPercent *float64 // may be over 100
	ResetsAt    time.Time
}

// Slot is a window's place in its limit.
type Slot string

const (
	SlotPrimary   Slot = "primary"
	SlotSecondary Slot = "secondary"
)

const (
	// mainLimit is the id of a limit given without one.
	mainLimit = "codex"
	// usageRollouts is how many rollouts, the last written first, are read
	// for limits, and usageBytes how much of each one's end.
	usageRollouts = 20
	usageBytes    = 1 << 20
)

// limit is l as read at at.
func (l rolloutLimit) limit(at time.Time) Limit {
	out := Limit{ID: cmp.Or(textutil.Clean(l.ID, maxIDRunes), mainLimit), Name: textutil.Clean(l.Name, nameRunes), ReadAt: at}
	if l.Primary != nil {
		out.Windows = append(out.Windows, l.Primary.window(SlotPrimary))
	}
	if l.Secondary != nil {
		out.Windows = append(out.Windows, l.Secondary.window(SlotSecondary))
	}
	return out
}

func (w rolloutWindow) window(slot Slot) Window {
	out := Window{Slot: slot, Minutes: evenMinutes(w.Minutes), UsedPercent: w.Used}
	if w.ResetsAt > 0 {
		out.ResetsAt = time.Unix(w.ResetsAt, 0).UTC()
	}
	return out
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

// Usage returns the limits as Codex last wrote them down, a limit's as of
// the last answer from a model it covers: none when no rollout has any.
func (r *Reader) Usage(ctx context.Context) (Usage, error) {
	all, err := r.rollouts()
	if err != nil {
		return Usage{}, err
	}
	var out Usage
	for _, f := range all.lastWritten(usageRollouts) {
		got, err := limitsIn(ctx, f)
		if ctx.Err() != nil {
			return Usage{}, ctx.Err()
		}
		if err != nil {
			// The others still say what they know.
			r.log.Debug("no usage from a Codex rollout", "err", pathless(err))
			continue
		}
		out = out.Merge(got)
	}
	return out, nil
}

// Merge returns the limits of u and v, of one in both the one read last. One
// without a window says nothing, and never stands for one that has them: a
// turn on an API key or another provider writes it, whatever is used of the
// account's plan.
func (u Usage) Merge(v Usage) Usage {
	newest := map[string]Limit{}
	for _, l := range slices.Concat(u.Limits, v.Limits) {
		if known, ok := newest[l.ID]; len(l.Windows) > 0 && (!ok || l.ReadAt.After(known.ReadAt)) {
			newest[l.ID] = l
		}
	}
	return Usage{Limits: slices.SortedFunc(maps.Values(newest), func(a, b Limit) int { return strings.Compare(a.ID, b.ID) })}
}

// lastWritten returns the n rollouts last written to, the last first.
func (all rollouts) lastWritten(n int) []rolloutFile {
	type written struct {
		rolloutFile
		at time.Time
	}
	files := make([]written, 0, len(all.byID))
	for _, f := range all.byID {
		info, err := os.Stat(f.path)
		if err != nil {
			info, err = os.Stat(f.path + packedExt)
		}
		if err != nil {
			continue // gone since it was listed, or as good as
		}
		files = append(files, written{f, info.ModTime()})
	}
	slices.SortFunc(files, func(a, b written) int { return cmp.Or(b.at.Compare(a.at), strings.Compare(b.id, a.id)) })
	out := make([]rolloutFile, 0, n)
	for _, f := range files[:min(n, len(files))] {
		out = append(out, f.rolloutFile)
	}
	return out
}

// limitsIn returns the limits the end of rollout f names.
func limitsIn(ctx context.Context, f rolloutFile) (_ Usage, err error) {
	p, err := openPart(f)
	if err != nil {
		return Usage{}, err
	}
	defer func() { err = errors.Join(err, p.close()) }()
	var out Usage
	err = p.back(p.end, func(start, stop int64) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		l, ok, err := p.line(start, stop)
		if ok && l.kind == typeTokens && l.payload.Limits != nil {
			out = out.Merge(Usage{Limits: []Limit{l.payload.Limits.limit(l.at)}})
		}
		return p.end-start < usageBytes, err
	})
	return out, err
}
