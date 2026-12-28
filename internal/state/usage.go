package state

import (
	"cmp"
	"math"
	"slices"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

// Usage returns the usage limits of each account the agents draw on, as the
// node last read them.
func (s *State) Usage() model.Usage {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return model.Usage{Accounts: append([]model.AccountUsage{}, s.usage...)}
}

// takeUsage keeps a snapshot's accounts when their usage differs from what is
// kept, and reports whether it did. A window read anew becomes a sample, which
// the observation's write stores. Callers hold mu.
func (s *State) takeUsage(accounts []model.AccountUsage) bool {
	if slices.EqualFunc(s.usage, accounts, sameAccount) {
		return false
	}
	for _, a := range accounts {
		if a.ConfigDir == "" {
			s.noteHomeless(a.Harness)
			continue
		}
		s.sample(a)
	}
	s.usage = accounts
	return true
}

// noteHomeless logs once that harness names no config directory, so samples
// of its usage would mix with any other such account's. Callers hold mu.
func (s *State) noteHomeless(harness string) {
	if s.homeless[harness] {
		return
	}
	if s.homeless == nil {
		s.homeless = map[string]bool{}
	}
	s.homeless[harness] = true
	s.log.Warn("a harness that meters its use names no config directory: attn shows its usage and keeps no samples of it", "harness", harness)
}

// sampleEvery is the least time between two samples of a window whose numbers
// barely move. A harness's reading can be new at every look, and a sample
// for each would be thousands a day.
const sampleEvery = time.Minute

// usageWindow names a window of an account's limit, as its samples do.
type usageWindow struct{ host, harness, configDir, limit, window string }

// sample records each window of a that was read after its last sample and is
// worth another. Callers hold mu.
func (s *State) sample(a model.AccountUsage) {
	if s.sampled == nil {
		s.sampled = map[usageWindow]store.UsageSample{}
	}
	for _, l := range a.Limits {
		for _, w := range l.Windows {
			used, ok := w.Used()
			if !ok || l.ReportedAt.IsZero() {
				continue
			}
			sm := store.UsageSample{
				Host: cmp.Or(a.Host, model.HostLocal), Harness: a.Harness, ConfigDir: a.ConfigDir, Limit: l.ID, Window: w.Slot, Minutes: w.Minutes,
				ReportedAt: l.ReportedAt, UsedPercent: used, ResetsAt: w.ResetsAt,
			}
			key := usageWindow{sm.Host, sm.Harness, sm.ConfigDir, sm.Limit, sm.Window}
			last, sampled := s.sampled[key]
			switch {
			case sampled && sm.ReportedAt.Before(last.ReportedAt):
				// The clock went back: the readings after this one count from it.
				s.sampled[key] = sm
			case !sampled || worthSampling(last, sm):
				s.samples = append(s.samples, sm)
				s.sampled[key] = sm
			}
		}
	}
}

// worthSampling reports whether now, a window's reading, says more than last,
// its latest sample: a while later, or with a number, length or reset that
// moved by more than a harness's rounding.
func worthSampling(last, now store.UsageSample) bool {
	later := now.ReportedAt.Sub(last.ReportedAt)
	return later >= sampleEvery || later > 0 && (now.Minutes != last.Minutes ||
		math.Abs(now.UsedPercent-last.UsedPercent) >= 1 || now.ResetsAt.Sub(last.ResetsAt).Abs() >= time.Minute)
}

// sameAccount reports whether a and b are one account with the same numbers
// for the same windows, read at the same time. The same numbers read anew
// count as a change, since the age clients show starts over.
func sameAccount(a, b model.AccountUsage) bool {
	return a.Host == b.Host && a.Harness == b.Harness && a.ConfigDir == b.ConfigDir && slices.EqualFunc(a.Limits, b.Limits, func(a, b model.UsageLimit) bool {
		return a.ID == b.ID && a.Name == b.Name && a.ReportedAt.Equal(b.ReportedAt) && slices.EqualFunc(a.Windows, b.Windows, sameWindow)
	})
}

func sameWindow(a, b model.LimitWindow) bool {
	x, known := a.Used()
	y, too := b.Used()
	return x == y && known == too && a.Slot == b.Slot && a.Minutes == b.Minutes && a.ResetsAt.Equal(b.ResetsAt)
}
