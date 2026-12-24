package stats

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

// stats_usage: the accounts' usage windows over time, from the samples the
// state keeps each time it reads new numbers.

// anyUsageNotes are the notes of an answer for several accounts, or for one
// whose harness has none of its own (model.HarnessWords.UsageNotes).
var anyUsageNotes = []string{
	"attn keeps a sample each time it reads new numbers from a harness (one a minute at most while they barely move), which has them when it fetches them, on its own or for attn (at most every 10 minutes while a board is open or errands are due): none from before attn kept them, and none while nothing fetched them.",
	"An account is a harness and its config directory. A window is one of a limit's, and minutes says how long it is.",
}

const (
	// samplesUpTo is the longest range whose answer lists its samples.
	samplesUpTo = 2
	// maxListed caps the samples and the resets an answer lists (newest): a
	// year of 5-hour windows' resets fits.
	maxListed = 2000
)

// usageSeries is one window's samples while its length stays the same: a
// harness can change a window's length under the same name, and a peak over
// 5 hours says nothing of one over 7 days.
type usageSeries struct {
	keys model.UsageKeys
	n    int // its place among the series, in order of their first sample
}

// usageSeriesOf is, for each of samples in order, the series it belongs to.
func usageSeriesOf(samples []store.UsageSample) []*usageSeries {
	out := make([]*usageSeries, len(samples))
	latest := map[model.UsageKeys]*usageSeries{} // by keys without a length
	for i, sm := range samples {
		k := model.UsageKeys{Harness: sm.Harness, ConfigDir: sm.ConfigDir, Limit: sm.Limit, Window: sm.Window}
		if sm.Host != model.HostLocal {
			k.Host = sm.Host
		}
		sr := latest[k]
		// A sample that doesn't say how long the window is changes nothing.
		if sr == nil || (sm.Minutes > 0 && sr.keys.Minutes > 0 && sm.Minutes != sr.keys.Minutes) {
			sr = &usageSeries{keys: k, n: i}
			latest[k] = sr
		}
		if sm.Minutes > 0 {
			sr.keys.Minutes = sm.Minutes
		}
		out[i] = sr
	}
	return out
}

// compare orders series by account (this machine's first), limit, window and
// time.
func (a *usageSeries) compare(b *usageSeries) int {
	x, y := a.keys, b.keys
	return cmp.Or(cmp.Compare(x.Host, y.Host), cmp.Compare(x.Harness, y.Harness), cmp.Compare(x.ConfigDir, y.ConfigDir),
		cmp.Compare(x.Limit, y.Limit), cmp.Compare(x.Window, y.Window), cmp.Compare(a.n, b.n))
}

// usageDay is a day of a series, and usageReset a reset of one.
type (
	usageDay struct {
		series *usageSeries
		model.UsageDay
	}
	usageReset struct {
		series *usageSeries
		model.UsageReset
	}
)

// Usage is each window's peak and last used percent per day, each window
// that reset in the range with its peak, and, for a range of samplesUpTo
// days or less, the samples themselves; of resets and samples, each window's
// newest.
func (s *Service) Usage(ctx context.Context, sq model.StatsQuery) (model.UsageStats, error) {
	q, err := s.resolve(sq, model.StatsUsage)
	if err != nil {
		return model.UsageStats{}, err
	}
	samples, err := s.o.Store.UsageSamples(ctx, q.start, q.end)
	if err != nil {
		return model.UsageStats{}, err
	}
	type dayKey struct {
		series *usageSeries
		day    string
	}
	type resetKey struct {
		series *usageSeries
		at     time.Time
	}
	days := map[dayKey]*usageDay{}
	resets := map[resetKey]*usageReset{}
	held := map[string]bool{}
	out := model.UsageStats{Rows: []model.UsageDay{}, Resets: []model.UsageReset{}, Samples: []model.UsageSample{}}
	now := s.o.Now()
	series := usageSeriesOf(samples)
	for i, sm := range samples {
		sr, day := series[i], sm.ReportedAt.In(s.o.Loc).Format(time.DateOnly)
		held[day] = true
		d := days[dayKey{sr, day}]
		if d == nil {
			d = &usageDay{sr, model.UsageDay{Day: day, UsageKeys: sr.keys}}
			days[dayKey{sr, day}] = d
		}
		d.Peak, d.Last = max(d.Peak, sm.UsedPercent), sm.UsedPercent
		d.Samples++
		// Claude reports a reset to the microsecond, slightly differently on each
		// fetch, so a window is keyed by its reset rounded to the minute.
		at := sm.ResetsAt.Round(time.Minute)
		if !sm.ResetsAt.IsZero() && !at.After(now) && !at.Before(q.start) && at.Before(q.end) {
			r := resets[resetKey{sr, at}]
			if r == nil {
				r = &usageReset{sr, model.UsageReset{UsageKeys: sr.keys, ResetsAt: at.In(s.o.Loc)}}
				resets[resetKey{sr, at}] = r
			}
			r.Peak = max(r.Peak, sm.UsedPercent)
			r.Samples++
		}
		if len(q.days) <= samplesUpTo {
			row := model.UsageSample{At: sm.ReportedAt.In(s.o.Loc), UsageKeys: sr.keys, UsedPercent: sm.UsedPercent}
			if !sm.ResetsAt.IsZero() {
				row.ResetsAt = sm.ResetsAt.In(s.o.Loc)
			}
			out.Samples = append(out.Samples, row)
		}
	}
	// The cap keeps the newest days: a window's last days show where it is
	// heading.
	rows := slices.SortedFunc(maps.Values(days), func(a, b *usageDay) int {
		return cmp.Or(cmp.Compare(a.Day, b.Day), a.series.compare(b.series))
	})
	more := max(0, len(rows)-maxRows)
	for _, d := range rows[more:] {
		out.Rows = append(out.Rows, d.UsageDay)
	}
	for _, r := range slices.SortedFunc(maps.Values(resets), func(a, b *usageReset) int {
		return cmp.Or(a.ResetsAt.Compare(b.ResetsAt), a.series.compare(b.series))
	}) {
		out.Resets = append(out.Resets, r.UsageReset)
	}
	notes := slices.Clone(notesFor(series))
	var each, older int
	if out.Resets, each, older = newest(out.Resets, func(r model.UsageReset) model.UsageKeys { return r.UsageKeys }); older > 0 {
		notes = append(notes, fmt.Sprintf("resets holds each window's newest %d: the %d before them are left out.", each, older))
	}
	if out.Samples, each, older = newest(out.Samples, func(sm model.UsageSample) model.UsageKeys { return sm.UsageKeys }); older > 0 {
		notes = append(notes, fmt.Sprintf("samples holds each window's newest %d: the %d before them are in the rows' numbers alone.", each, older))
	}
	out.StatsHead = s.head(q, more, func(d string) bool { return held[d] }, notes)
	return out, nil
}

// newest cuts list, oldest first, to maxListed by keeping each window's
// newest, and returns how many each may keep and how many went. Windows with
// few leave their share to the others, so a busy one pushes out no other's.
func newest[T any](list []T, keys func(T) model.UsageKeys) (kept []T, each, older int) {
	if len(list) <= maxListed {
		return list, len(list), 0
	}
	window := func(v T) model.UsageKeys {
		k := keys(v)
		k.Minutes = 0
		return k
	}
	counts := map[model.UsageKeys]int{}
	for _, v := range list {
		counts[window(v)]++
	}
	left := maxListed
	for i, n := range slices.Sorted(maps.Values(counts)) {
		if each = left / (len(counts) - i); n > each {
			break
		}
		left -= n
	}
	kept = make([]T, 0, maxListed)
	for _, v := range list {
		w := window(v)
		if counts[w] <= each {
			kept = append(kept, v)
		}
		counts[w]--
	}
	return kept, each, len(list) - len(kept)
}

// notesFor are an answer's notes: the harness's own where every sample is of
// one account, else any harness's.
func notesFor(series []*usageSeries) []string {
	for _, sr := range series {
		a, b := sr.keys, series[0].keys
		if a.Host != b.Host || a.Harness != b.Harness || a.ConfigDir != b.ConfigDir {
			return anyUsageNotes
		}
	}
	if len(series) > 0 {
		if own := model.HarnessWordsOf(series[0].keys.Harness).UsageNotes; own != nil {
			return own
		}
	}
	return anyUsageNotes
}
