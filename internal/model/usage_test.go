package model

import (
	"math"
	"reflect"
	"testing"
	"time"
)

func TestWindowLabel(t *testing.T) {
	for minutes, want := range map[int]string{
		300: "5h", 10080: "7d", 43200: "30d", 1440: "1d", 60: "1h", 90: "90m", 2160: "36h", 1450: "1450m", 1: "1m", 0: "limit", -300: "limit",
	} {
		if got := WindowLabel(minutes); got != want {
			t.Errorf("WindowLabel(%d) = %q, want %q", minutes, got, want)
		}
	}
}

// A window has a number only when it is one a use can be; it may pass 100,
// and 0 is one.
func TestLimitWindowPercent(t *testing.T) {
	for _, tt := range []struct {
		used *float64
		want int
		ok   bool
	}{
		{nil, 0, false},
		{new(0.0), 0, true},
		{new(61.5), 62, true},
		{new(104.5), 105, true},
		{new(1e300), math.MaxInt32, true},
		{new(-0.5), 0, false},
		{new(math.NaN()), 0, false},
		{new(math.Inf(1)), 0, false},
	} {
		if got, ok := (LimitWindow{UsedPercent: tt.used}).Percent(); got != tt.want || ok != tt.ok {
			t.Errorf("%v: %d, %v; want %d, %v", tt.used, got, ok, tt.want, tt.ok)
		}
	}
}

// As time passes a window loses its number: at its reset, or, when it
// doesn't say when that is, once the reading is older than the window is
// long. One that says neither keeps it. The account itself isn't changed.
func TestAccountUsageAt(t *testing.T) {
	read := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	account := AccountUsage{Harness: "other", ConfigDir: "/c", Limits: []UsageLimit{
		{ID: "main", ReportedAt: read, Windows: []LimitWindow{
			{Slot: "resets", Minutes: 10080, UsedPercent: new(1.0), ResetsAt: read.Add(time.Hour)},
			{Slot: "long", Minutes: 120, UsedPercent: new(2.0)},
			{Slot: "neither", UsedPercent: new(3.0)},
		}},
		{ID: "undated", Windows: []LimitWindow{{Slot: "long", Minutes: 120, UsedPercent: new(4.0)}}},
		{ID: "empty"},
	}}
	has := func(a AccountUsage) []bool {
		var out []bool
		for _, l := range a.Limits {
			for _, w := range l.Windows {
				out = append(out, w.UsedPercent != nil)
			}
		}
		return out
	}
	for _, tt := range []struct {
		after time.Duration
		want  []bool
	}{
		{time.Hour - time.Second, []bool{true, true, true, true}},
		{time.Hour, []bool{false, true, true, true}},
		{2 * time.Hour, []bool{false, true, true, true}},
		{2*time.Hour + time.Second, []bool{false, false, true, true}},
	} {
		got := account.At(read.Add(tt.after))
		if !reflect.DeepEqual(has(got), tt.want) {
			t.Errorf("%s on: numbers %v, want %v", tt.after, has(got), tt.want)
		}
		if got.Limits[0].Windows[0].ResetsAt.IsZero() == tt.want[0] {
			t.Errorf("%s on: resets at %s", tt.after, got.Limits[0].Windows[0].ResetsAt)
		}
		if got.Limits[2].Windows == nil {
			t.Errorf("%s on: a limit without windows would be null in JSON", tt.after)
		}
	}
	if !reflect.DeepEqual(has(account), []bool{true, true, true, true}) {
		t.Errorf("the account itself changed: %+v", account)
	}
	if got := (AccountUsage{}).At(read); got.Limits == nil {
		t.Error("an account without limits would be null in JSON")
	}
	if l := account.At(read.Add(24 * time.Hour)).Limits[0]; !l.AsOf().Equal(read) {
		t.Errorf("as of %s with one number left, want %s", l.AsOf(), read)
	}
	if l := (UsageLimit{ReportedAt: read, Windows: []LimitWindow{{Slot: "a"}}}); !l.AsOf().IsZero() {
		t.Errorf("as of %s without a number", l.AsOf())
	}
}

// FiveHour and SevenDay repeat the first limit's windows of those lengths,
// whatever they are called, each only with a number and a reset time.
func TestAccountUsageRepeats(t *testing.T) {
	read := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	resets := read.Add(time.Hour)
	at := func(limits ...UsageLimit) AccountUsage { return AccountUsage{Limits: limits}.At(read) }
	of := func(windows ...LimitWindow) UsageLimit { return UsageLimit{ReportedAt: read, Windows: windows} }
	week := LimitWindow{Slot: "secondary", Minutes: 10080, UsedPercent: new(30.0), ResetsAt: resets}

	a := at(of(LimitWindow{Slot: "primary", Minutes: 300, UsedPercent: new(12.5), ResetsAt: resets}, week))
	if want := (UsageWindow{UsedPercent: 12.5, ResetsAt: resets, ReportedAt: read}); a.FiveHour == nil || *a.FiveHour != want {
		t.Errorf("five_hour %+v, want %+v", a.FiveHour, want)
	}
	if want := (UsageWindow{UsedPercent: 30, ResetsAt: resets, ReportedAt: read}); a.SevenDay == nil || *a.SevenDay != want {
		t.Errorf("seven_day %+v, want %+v", a.SevenDay, want)
	}
	for name, a := range map[string]AccountUsage{
		"another length":     at(of(LimitWindow{Minutes: 299, UsedPercent: new(1.0), ResetsAt: resets})),
		"no number":          at(of(LimitWindow{Minutes: 300, ResetsAt: resets})),
		"no reset time":      at(of(LimitWindow{Minutes: 300, UsedPercent: new(1.0)})),
		"the second limit's": at(of(), of(LimitWindow{Minutes: 300, UsedPercent: new(1.0), ResetsAt: resets})),
		"no limits":          at(),
	} {
		if a.FiveHour != nil || a.SevenDay != nil {
			t.Errorf("%s: %+v, %+v; want neither", name, a.FiveHour, a.SevenDay)
		}
	}
	// Two windows of one length: the first with a number.
	two := at(of(LimitWindow{Slot: "a", Minutes: 300}, LimitWindow{Slot: "b", Minutes: 300, UsedPercent: new(7.0), ResetsAt: resets}))
	if two.FiveHour == nil || two.FiveHour.UsedPercent != 7 {
		t.Errorf("two windows of one length: %+v", two.FiveHour)
	}
}
