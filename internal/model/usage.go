package model

import (
	"math"
	"strconv"
	"time"
)

// LimitWindow is one window of a usage limit.
type LimitWindow struct {
	// Slot is the harness's stable name for this window within its limit
	// (five_hour, primary, gemini-5h). It identifies, and is never shown.
	Slot string `json:"slot"`
	// Minutes is the window's length, 0 where the harness doesn't say.
	// Labels come from it alone.
	Minutes int `json:"minutes,omitempty"`
	// UsedPercent is nil while there is no number for the window. It can
	// pass 100. Used reads it.
	UsedPercent *float64  `json:"used_percent,omitempty"`
	ResetsAt    time.Time `json:"resets_at,omitzero"`
}

// The lengths of a 5-hour and a 7-day window.
const (
	FiveHourMinutes = 5 * 60
	SevenDayMinutes = 7 * minutesADay
)

const minutesADay = 24 * 60

// Label is what w is called wherever it is shown: 7d, 5h, 90m, or limit
// for a window of no known length.
func (w LimitWindow) Label() string { return WindowLabel(w.Minutes) }

// WindowLabel names a window by its length: in days or hours where they are
// whole, else in minutes; "limit" where the length isn't known.
func WindowLabel(minutes int) string {
	switch {
	case minutes <= 0:
		return "limit"
	case minutes%minutesADay == 0:
		return strconv.Itoa(minutes/minutesADay) + "d"
	case minutes%60 == 0:
		return strconv.Itoa(minutes/60) + "h"
	}
	return strconv.Itoa(minutes) + "m"
}

// Used is w's use in percent; ok is false without a number, or with one no
// use can be: negative, or not finite.
func (w LimitWindow) Used() (percent float64, ok bool) {
	if w.UsedPercent == nil || *w.UsedPercent < 0 || math.IsNaN(*w.UsedPercent) || math.IsInf(*w.UsedPercent, 0) {
		return 0, false
	}
	return *w.UsedPercent, true
}

// Percent is Used as a whole percent.
func (w LimitWindow) Percent() (pct int, ok bool) {
	used, ok := w.Used()
	// A harness's number has no upper bound, an int does.
	return int(math.Round(min(used, math.MaxInt32))), ok
}

// at is w at now, as read at reportedAt. Its number is over once it reset,
// or, when it doesn't say when it does, once the reading is older than the
// window is long.
func (w LimitWindow) at(now, reportedAt time.Time) LimitWindow {
	var over bool
	switch {
	case !w.ResetsAt.IsZero():
		over = !now.Before(w.ResetsAt)
	case w.Minutes > 0 && !reportedAt.IsZero():
		over = now.Sub(reportedAt).Minutes() > float64(w.Minutes)
	}
	if over {
		w.UsedPercent, w.ResetsAt = nil, time.Time{}
	}
	return w
}

// UsageLimit is one of an account's limits and its windows, none to two
// today. ReportedAt is when its numbers were read at the source, or the
// latest they can be from.
type UsageLimit struct {
	ID         string        `json:"id"`
	Name       string        `json:"name,omitempty"`
	ReportedAt time.Time     `json:"reported_at,omitzero"`
	Windows    []LimitWindow `json:"windows"`
}

// AsOf is when l's numbers were read, zero while it has none.
func (l UsageLimit) AsOf() time.Time {
	for _, w := range l.Windows {
		if _, ok := w.Used(); ok {
			return l.ReportedAt
		}
	}
	return time.Time{}
}

// UsageWindow is a window of an account's first limit, as FiveHour and
// SevenDay repeat it.
type UsageWindow struct {
	UsedPercent float64   `json:"used_percent"`
	ResetsAt    time.Time `json:"resets_at"`
	ReportedAt  time.Time `json:"reported_at,omitzero"`
}

// UsageRefreshEvery is how often the node has a harness refetch usage while
// a board is open.
const UsageRefreshEvery = 10 * time.Minute

// UsageAgainAfter is the least time between a harness's last fetch and one at the
// user's word, for a harness that says TooSoon.
const UsageAgainAfter = 30 * time.Second

// Usage is GET /v1/usage.
type Usage struct {
	Accounts []AccountUsage `json:"accounts"`
}

// UsageRefresh is POST /v1/usage/refresh: what came of having each harness that
// can fetch its usage do so.
type UsageRefresh struct {
	Harnesses []UsageFetch `json:"harnesses"`
}

// UsageFetch is one harness's part in a UsageRefresh. One that neither fetched
// nor failed had nothing to fetch, or spaces its fetches by itself. TooSoon says
// that it was asked a moment ago, and not again: Error is what came of that.
type UsageFetch struct {
	Harness string `json:"harness"`
	Fetched bool   `json:"fetched"`
	TooSoon bool   `json:"too_soon,omitempty"`
	Error   string `json:"error,omitempty"`
}

// AccountUsage is one account's usage limits (an account being a harness's
// config directory), its main one first.
type AccountUsage struct {
	Harness   string `json:"harness"`
	ConfigDir string `json:"config_dir"`
	// Host is set for an account on a host; nothing fills it yet.
	Host   string       `json:"host,omitempty"`
	Limits []UsageLimit `json:"limits"`
	// FiveHour and SevenDay repeat the first limit's 300 and 10080 minute
	// windows, for clients that read those. One is absent without a number
	// or a reset time.
	FiveHour *UsageWindow `json:"five_hour,omitempty"`
	SevenDay *UsageWindow `json:"seven_day,omitempty"`
}

// At is a as it stands at now, a itself left as it is: a window whose number
// is over has none, and FiveHour and SevenDay follow the first limit.
func (a AccountUsage) At(now time.Time) AccountUsage {
	limits := make([]UsageLimit, len(a.Limits))
	for i, l := range a.Limits {
		windows := make([]LimitWindow, len(l.Windows))
		for j, w := range l.Windows {
			windows[j] = w.at(now, l.ReportedAt)
		}
		l.Windows = windows
		limits[i] = l
	}
	a.Limits = limits
	a.FiveHour, a.SevenDay = a.first(FiveHourMinutes), a.first(SevenDayMinutes)
	return a
}

// first is the first limit's window of that length with a number and a
// reset time, or nil.
func (a AccountUsage) first(minutes int) *UsageWindow {
	if len(a.Limits) == 0 {
		return nil
	}
	l := a.Limits[0]
	for _, w := range l.Windows {
		if used, ok := w.Used(); ok && w.Minutes == minutes && !w.ResetsAt.IsZero() {
			return &UsageWindow{UsedPercent: used, ResetsAt: w.ResetsAt, ReportedAt: l.ReportedAt}
		}
	}
	return nil
}

// UsageCacheState says what a harness holds of the signed-in account's usage,
// in its own record or since attn last fetched it.
type UsageCacheState string

const (
	UsageCached UsageCacheState = "cached"
	// UsageNotCached: an account is signed in but none of its usage is
	// held yet.
	UsageNotCached UsageCacheState = "none"
	// UsageOtherAccount: the usage held is another account's.
	UsageOtherAccount UsageCacheState = "other_account"
	// UsageNoAccount: no account with usage limits is signed in. Claude's
	// come with a Claude plan; an API key has none.
	UsageNoAccount UsageCacheState = "no_account"
)

// UsageSource is where a harness's usage numbers come from: a record of its
// own (Claude Code's is the usage cache in its global config), a fetch, or
// both. attn has the harness fetch while a board is open.
type UsageSource struct {
	// File is that record, "" when no one file holds it.
	File string `json:"file"`
	// Cache is what the harness held at the last successful read.
	Cache UsageCacheState `json:"cache,omitempty"`
	// FetchedAt is when the harness fetched the usage held, even if its
	// windows have reset since, or was told that no account is signed in; absent
	// unless Cache is cached, or no_account by such an answer.
	FetchedAt time.Time `json:"fetched_at,omitzero"`
	// Error is why the last read failed; Cache and FetchedAt are then from
	// the read before.
	Error string `json:"error,omitempty"`
	// RefreshedAt is when attn last had the harness refetch usage (Claude's
	// claude -p /usage); RefreshError is why that didn't renew it.
	RefreshedAt  time.Time `json:"refreshed_at,omitzero"`
	RefreshError string    `json:"refresh_error,omitempty"`
}
