package stats

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/samsar/attn/internal/model"
)

// stats_usage: the account's usage windows over time, from the samples the
// state keeps each time Claude fetches them.

var usageNotes = []string{
	"attn keeps a sample each time Claude fetches the numbers (every 10 minutes while a board is open or errands are due, and when the user runs /usage): none from before attn kept them, and none while nothing fetched them.",
	"One account: the Claude config directory attn follows.",
}

// samplesUpTo is the longest range whose answer lists its samples.
const samplesUpTo = 2

// Usage is each window's peak and last used percent per day, each window
// that reset in the range with its peak, and, for a range of samplesUpTo
// days or less, the samples themselves.
func (s *Service) Usage(ctx context.Context, sq model.StatsQuery) (model.UsageStats, error) {
	q, err := s.resolve(sq, model.StatsUsage)
	if err != nil {
		return model.UsageStats{}, err
	}
	samples, err := s.o.Store.UsageSamples(ctx, q.start, q.end)
	if err != nil {
		return model.UsageStats{}, err
	}
	type dayWindow struct{ day, window string }
	type reset struct {
		window string
		at     time.Time
	}
	days := map[dayWindow]*model.UsageDay{}
	resets := map[reset]*model.UsageReset{}
	held := map[string]bool{}
	out := model.UsageStats{Rows: []model.UsageDay{}, Resets: []model.UsageReset{}, Samples: []model.UsageSample{}}
	now := s.o.Now()
	for _, sm := range samples {
		day := sm.ReportedAt.In(s.o.Loc).Format(time.DateOnly)
		held[day] = true
		k := dayWindow{day, sm.Window}
		d := days[k]
		if d == nil {
			d = &model.UsageDay{Day: day, Window: sm.Window}
			days[k] = d
		}
		d.Peak, d.Last = max(d.Peak, sm.UsedPercent), sm.UsedPercent
		d.Samples++
		// Claude reports a reset to the microsecond, slightly differently on each
		// fetch, so a window is keyed by its reset rounded to the minute.
		at := sm.ResetsAt.Round(time.Minute)
		if !at.After(now) && !at.Before(q.start) && at.Before(q.end) {
			r := resets[reset{sm.Window, at}]
			if r == nil {
				r = &model.UsageReset{Window: sm.Window, ResetsAt: at.In(s.o.Loc)}
				resets[reset{sm.Window, at}] = r
			}
			r.Peak = max(r.Peak, sm.UsedPercent)
			r.Samples++
		}
		if len(q.days) <= samplesUpTo {
			out.Samples = append(out.Samples, model.UsageSample{
				At: sm.ReportedAt.In(s.o.Loc), Window: sm.Window, UsedPercent: sm.UsedPercent, ResetsAt: sm.ResetsAt.In(s.o.Loc),
			})
		}
	}
	for _, d := range days {
		out.Rows = append(out.Rows, *d)
	}
	slices.SortFunc(out.Rows, func(a, b model.UsageDay) int {
		return cmp.Or(cmp.Compare(a.Day, b.Day), cmp.Compare(a.Window, b.Window))
	})
	// The cap keeps the newest days: a window's last days show where it is
	// heading.
	more := max(0, len(out.Rows)-maxRows)
	out.Rows = out.Rows[more:]
	for _, r := range resets {
		out.Resets = append(out.Resets, *r)
	}
	slices.SortFunc(out.Resets, func(a, b model.UsageReset) int {
		return cmp.Or(a.ResetsAt.Compare(b.ResetsAt), cmp.Compare(a.Window, b.Window))
	})
	out.StatsHead = s.head(q, more, func(d string) bool { return held[d] }, usageNotes)
	return out, nil
}
