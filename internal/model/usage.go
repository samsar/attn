package model

import (
	"math"
	"time"
)

// UsageWindow is one usage limit's window. ReportedAt is when Claude
// fetched it from the API, which says how stale it is.
type UsageWindow struct {
	UsedPercent float64   `json:"used_percent"`
	ResetsAt    time.Time `json:"resets_at"`
	ReportedAt  time.Time `json:"reported_at,omitzero"`
}

// Percent is w's use as a whole percent.
func (w UsageWindow) Percent() int { return int(math.Round(w.UsedPercent)) }

// UsageRefreshEvery is how often the node has Claude refetch usage while a
// board is open.
const UsageRefreshEvery = 10 * time.Minute

// Usage is GET /v1/usage.
type Usage struct {
	Accounts []AccountUsage `json:"accounts"`
}

// AccountUsage is one account's usage windows (an account being a
// harness's config directory). A window is absent while attn has no
// number for it.
type AccountUsage struct {
	Harness   string       `json:"harness"`
	ConfigDir string       `json:"config_dir"`
	FiveHour  *UsageWindow `json:"five_hour,omitempty"`
	SevenDay  *UsageWindow `json:"seven_day,omitempty"`
}

// ReportedAt is when the older of a's windows was fetched; zero without
// any.
func (a AccountUsage) ReportedAt() time.Time {
	var at time.Time
	for _, w := range []*UsageWindow{a.FiveHour, a.SevenDay} {
		if w != nil && (at.IsZero() || w.ReportedAt.Before(at)) {
			at = w.ReportedAt
		}
	}
	return at
}

// UsageCacheState says what Claude's global config holds of the signed-in
// account's usage.
type UsageCacheState string

const (
	UsageCached UsageCacheState = "cached"
	// UsageNotCached: an account is signed in but none of its usage is
	// cached.
	UsageNotCached UsageCacheState = "none"
	// UsageOtherAccount: the cache is another account's, which Claude
	// itself ignores.
	UsageOtherAccount UsageCacheState = "other_account"
	// UsageNoAccount: no Claude account is signed in. Usage limits come
	// with a Claude plan; an API key has none.
	UsageNoAccount UsageCacheState = "no_account"
)

// UsageSource is where usage numbers come from: Claude Code's own usage
// cache in its global config, which attn has Claude refresh while a board
// is open.
type UsageSource struct {
	File string `json:"file"`
	// Cache is what File held at the last successful read.
	Cache UsageCacheState `json:"cache,omitempty"`
	// FetchedAt is when Claude fetched the cached usage, even if its
	// windows have reset since; absent unless Cache is cached.
	FetchedAt time.Time `json:"fetched_at,omitzero"`
	// Error is why the last read of File failed; Cache and FetchedAt are
	// then from the read before.
	Error string `json:"error,omitempty"`
	// RefreshedAt is when attn last had Claude refetch usage (claude -p
	// /usage); RefreshError is why that didn't renew the cache.
	RefreshedAt  time.Time `json:"refreshed_at,omitzero"`
	RefreshError string    `json:"refresh_error,omitempty"`
}
