package state

import (
	"slices"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

// Usage returns the usage limits of the account the agents draw on, as Claude
// last fetched them, for the Claude config directory the daemon follows.
func (s *State) Usage() model.Usage {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.usage
	u.Harness, u.ConfigDir = HarnessClaude, s.opts.ClaudeConfigDir
	return model.Usage{Accounts: []model.AccountUsage{u}}
}

// takeUsage keeps the usage windows of Claude's account from a snapshot's
// accounts (none when it has no Claude account) when they differ from those
// kept, and reports whether they did. A window Claude fetched anew becomes a
// sample, which the observation's write stores. Callers hold mu.
func (s *State) takeUsage(accounts []model.AccountUsage) bool {
	var u model.AccountUsage
	if i := slices.IndexFunc(accounts, func(a model.AccountUsage) bool { return a.Harness == HarnessClaude }); i >= 0 {
		u = accounts[i]
	}
	if sameWindow(s.usage.FiveHour, u.FiveHour) && sameWindow(s.usage.SevenDay, u.SevenDay) {
		return false
	}
	s.sample(store.WindowFiveHour, s.usage.FiveHour, u.FiveHour)
	s.sample(store.WindowSevenDay, s.usage.SevenDay, u.SevenDay)
	s.usage = model.AccountUsage{FiveHour: u.FiveHour, SevenDay: u.SevenDay}
	return true
}

// sample records window as Claude fetched it when it was fetched after was,
// the window last kept. Callers hold mu.
func (s *State) sample(window string, was, now *model.UsageWindow) {
	if now == nil || now.ReportedAt.IsZero() || was != nil && !now.ReportedAt.After(was.ReportedAt) {
		return
	}
	s.samples = append(s.samples, store.UsageSample{
		Harness: HarnessClaude, ConfigDir: s.opts.ClaudeConfigDir, Window: window,
		ReportedAt: now.ReportedAt, UsedPercent: now.UsedPercent, ResetsAt: now.ResetsAt,
	})
}

// sameWindow reports whether a and b carry the same number for the same
// window, fetched at the same time. The same number fetched anew counts as a
// change, since the age clients show starts over.
func sameWindow(a, b *model.UsageWindow) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.UsedPercent == b.UsedPercent && a.ResetsAt.Equal(b.ResetsAt) && a.ReportedAt.Equal(b.ReportedAt)
}
