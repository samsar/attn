package stats

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/samsar/attn/internal/store"
)

// RollUp writes each closed local day attn holds whole (heldWhole) and has
// not yet rolled up to agent_days, one write per day, so its numbers survive
// the prune; the daemon's maintenance runs it before pruning. A day not held
// whole is never rolled up and stays missing. It returns the days it rolled up.
func (s *Service) RollUp(ctx context.Context) ([]string, error) {
	now := s.o.Now()
	today := s.midnight(now)
	first := s.wholeFrom(now)
	if !first.Before(today) {
		return nil, nil
	}
	rolled, err := s.o.Store.RolledDays(ctx, first.Format(time.DateOnly), today.AddDate(0, 0, -1).Format(time.DateOnly))
	if err != nil {
		return nil, err
	}
	var open []time.Time
	for d := first; d.Before(today); d = d.AddDate(0, 0, 1) {
		if !slices.Contains(rolled, d.Format(time.DateOnly)) {
			open = append(open, d)
		}
	}
	if len(open) == 0 {
		return nil, nil
	}
	events, _, err := s.o.Store.EventsForWindow(ctx, open[0])
	if err != nil {
		return nil, err
	}
	errands, err := s.o.Store.ErrandsBegun(ctx, open[0], today)
	if err != nil {
		return nil, err
	}
	recorded := s.recorded(events, errands)
	due := slices.DeleteFunc(open, func(d time.Time) bool { return !heldWhole(d, first, recorded) })
	if len(due) == 0 {
		return nil, nil
	}
	agents, _, err := s.agents(ctx)
	if err != nil {
		return nil, err
	}
	numbers := Count(events, errands, Span{Loc: s.o.Loc, From: due[0], Until: today, Intents: intentsOf(agents)})
	var done []string
	for _, d := range due {
		day := d.Format(time.DateOnly)
		if err := s.o.Store.RollUp(ctx, day, dayRows(numbers, day), now); err != nil {
			return done, err
		}
		done = append(done, day)
	}
	return done, nil
}

// dayRows is numbers' rows for day, a row per number, in a stable order.
func dayRows(numbers map[DayAgent]Numbers, day string) []store.AgentDay {
	var out []store.AgentDay
	for k, n := range numbers {
		if k.Day != day {
			continue
		}
		for metric, v := range n {
			out = append(out, store.AgentDay{Day: day, AgentID: k.Agent, Metric: metric, Value: v})
		}
	}
	slices.SortFunc(out, func(a, b store.AgentDay) int {
		return cmp.Or(cmp.Compare(a.AgentID, b.AgentID), cmp.Compare(a.Metric, b.Metric))
	})
	return out
}
