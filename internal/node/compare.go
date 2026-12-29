package node

import (
	"maps"
	"slices"

	"github.com/samsar/attn/internal/model"
)

// SameSnapshot reports whether a and b carry the same semantic node state,
// ignoring per-poll timestamps (LastAttempt, LastSuccess value once non-zero,
// and LastDuration) on HarnessHealth so idle no-op polls do not look like
// changes.
func SameSnapshot(a, b Snapshot) bool {
	if a.Log != b.Log || !sameHealth(a.Health, b.Health) {
		return false
	}
	if !slices.EqualFunc(a.Runs, b.Runs, SameRun) {
		return false
	}
	if !maps.Equal(a.Exits, b.Exits) {
		return false
	}
	if !samePrompts(a.Prompts, b.Prompts) || !sameReplies(a.Replies, b.Replies) {
		return false
	}
	if !slices.EqualFunc(a.Usage, b.Usage, sameAccountUsage) {
		return false
	}
	if !slices.Equal(a.Unseen, b.Unseen) {
		return false
	}
	return true
}

// SameRun reports whether a and b are identical in every field.
func SameRun(a, b Run) bool {
	if a.Key != b.Key || a.Harness != b.Harness || a.PID != b.PID || !a.StartedAt.Equal(b.StartedAt) ||
		a.Kind != b.Kind || a.Cwd != b.Cwd || a.Name != b.Name ||
		a.TTY != b.TTY || a.Terminal != b.Terminal || a.TerminalID != b.TerminalID ||
		a.RunID != b.RunID || a.Attached != b.Attached || a.AttachedIn != b.AttachedIn ||
		a.Pane != b.Pane || !sameTab(a.Tab, b.Tab) || !sameConversation(a.Conversation, b.Conversation) ||
		a.Opening != b.Opening || a.Activity != b.Activity || a.Because != b.Because ||
		a.Detail != b.Detail || !a.ChangedAt.Equal(b.ChangedAt) || !a.TurnAt.Equal(b.TurnAt) || a.By != b.By ||
		a.Background != b.Background || a.Work != b.Work || a.ShellLeft != b.ShellLeft ||
		a.Unsure != b.Unsure || a.Version != b.Version || a.ArgsRead != b.ArgsRead ||
		a.CantMove != b.CantMove || a.StartedBy != b.StartedBy || a.Pending != b.Pending ||
		!a.HeardAt.Equal(b.HeardAt) || a.Host != b.Host {
		return false
	}
	return slices.Equal(a.Args, b.Args)
}

func sameTab(a, b *model.Tab) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func sameConversation(a, b Conversation) bool {
	if a.SessionID != b.SessionID || a.Title != b.Title ||
		a.Model != b.Model || a.Context != b.Context {
		return false
	}
	if a.Spent == nil || b.Spent == nil {
		return a.Spent == b.Spent
	}
	return *a.Spent == *b.Spent
}

func sameHealth(a, b Health) bool {
	if a.Interval != b.Interval {
		return false
	}
	return slices.EqualFunc(a.Harnesses, b.Harnesses, sameHarnessHealth)
}

func sameHarnessHealth(a, b HarnessHealth) bool {
	return a.Harness == b.Harness && a.Stale == b.Stale && a.Warming == b.Warming &&
		a.WarmingUntil.Equal(b.WarmingUntil) && a.LastSuccess.IsZero() == b.LastSuccess.IsZero() &&
		a.ConsecutiveFailures == b.ConsecutiveFailures && a.FailingSince.Equal(b.FailingSince) &&
		a.LastError == b.LastError && a.Skipped == b.Skipped && a.Ignored == b.Ignored &&
		a.Path == b.Path && a.Version == b.Version && a.ServerVersion == b.ServerVersion &&
		a.Unseen == b.Unseen && a.Method == b.Method && sameHooks(a.Hooks, b.Hooks) &&
		sameUsageSource(a.Usage, b.Usage) && sameBoolPtr(a.SignedIn, b.SignedIn) &&
		sameAccounts(a.Accounts, b.Accounts)
}

func sameHooks(a, b model.Hooks) bool {
	if a.Installed != b.Installed || a.Waiting != b.Waiting || a.Unsure != b.Unsure ||
		!a.LastEventAt.Equal(b.LastEventAt) || a.Events != b.Events ||
		a.FromSpool != b.FromSpool || a.Unreadable != b.Unreadable ||
		a.Quiet != b.Quiet || a.Unmatched != b.Unmatched {
		return false
	}
	if a.Reporting == nil || b.Reporting == nil {
		return a.Reporting == b.Reporting
	}
	return *a.Reporting == *b.Reporting
}

func sameUsageSource(a, b model.UsageSource) bool {
	return a.File == b.File && a.Cache == b.Cache && a.FetchedAt.Equal(b.FetchedAt) &&
		a.Error == b.Error && a.RefreshedAt.Equal(b.RefreshedAt) && a.RefreshError == b.RefreshError
}

func sameBoolPtr(a, b *bool) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func sameFloatPtr(a, b *float64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func sameAccounts(a, b *model.HostAccounts) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Count == b.Count && slices.Equal(a.To, b.To)
}

func samePrompts(a, b map[string][]Prompt) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		vb, ok := b[k]
		if !ok || !slices.EqualFunc(va, vb, func(x, y Prompt) bool {
			return x.Hash == y.Hash && x.At.Equal(y.At)
		}) {
			return false
		}
	}
	return true
}

func sameReplies(a, b map[string][]ReplyEnd) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		vb, ok := b[k]
		if !ok || !slices.EqualFunc(va, vb, func(x, y ReplyEnd) bool {
			return x.ID == y.ID && x.How == y.How && x.TakenAt.Equal(y.TakenAt)
		}) {
			return false
		}
	}
	return true
}

func sameUsageWindowPtr(a, b *model.UsageWindow) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.UsedPercent == b.UsedPercent && a.ResetsAt.Equal(b.ResetsAt) && a.ReportedAt.Equal(b.ReportedAt)
}

func sameAccountUsage(a, b model.AccountUsage) bool {
	if a.Harness != b.Harness || a.ConfigDir != b.ConfigDir || a.Host != b.Host ||
		!sameUsageWindowPtr(a.FiveHour, b.FiveHour) || !sameUsageWindowPtr(a.SevenDay, b.SevenDay) {
		return false
	}
	return slices.EqualFunc(a.Limits, b.Limits, func(x, y model.UsageLimit) bool {
		return x.ID == y.ID && x.Name == y.Name && x.ReportedAt.Equal(y.ReportedAt) &&
			slices.EqualFunc(x.Windows, y.Windows, func(wx, wy model.LimitWindow) bool {
				return wx.Slot == wy.Slot && wx.Minutes == wy.Minutes &&
					sameFloatPtr(wx.UsedPercent, wy.UsedPercent) && wx.ResetsAt.Equal(wy.ResetsAt)
			})
	})
}
