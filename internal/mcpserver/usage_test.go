package mcpserver

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
)

// The usage tool's text has every limit of every account, named where an
// account has several: windows by their length, two of one length apart, one
// past 100%, one that says no reset, one without a number, none at all.
func TestUsageTextOfAnyHarness(t *testing.T) {
	now := time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)
	tl := tools{now: func() time.Time { return now }}
	limits := tl.limits([]model.UsageLimit{
		{ID: "main", Name: "Main models", ReportedAt: now.Add(-5 * time.Minute), Windows: []model.LimitWindow{
			{Slot: "primary", Minutes: 10080, UsedPercent: new(12.0), ResetsAt: now.Add(2 * time.Hour)},
			{Slot: "secondary", Minutes: 10080, UsedPercent: new(80.0)},
			{Slot: "tertiary", UsedPercent: new(104.5)},
		}},
		{ID: "extra", ReportedAt: now.Add(-time.Hour), Windows: []model.LimitWindow{{Slot: "primary", Minutes: 90}}},
		{ID: "empty"},
	})
	got := tl.usageText(usageOut{Accounts: []accountOut{
		{Harness: "other", ConfigDir: "/o", Limits: limits},
		{Harness: "other", ConfigDir: "/o", Host: "box", Limits: limits[1:2]},
		{Harness: "bare", ConfigDir: "/b", Limits: []limitOut{}},
	}})
	const want = `other, /o:
Main models:
- 7d: 12% used, resets in 2h
- 7d: 80% used
- limit: 105% used
as of 5m ago
extra:
- 90m: no number yet
empty:
- limit: no number yet
other on box, /o:
- 90m: no number yet
bare, /b:
- limit: no number yet
`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if w := limits[0].Windows; w[1].ResetsIn != "" || !w[1].ResetsAt.IsZero() || limits[1].Windows[0].UsedPercent != nil {
		t.Errorf("windows %+v", limits)
	}
}

// stats_usage names a window in its text by its length alone while there is
// one limit, else by whose and which limit it is, never by the harness's own
// name for it. Several of one length on one day are told apart by number,
// the same on every line and whichever comes first; a window that only took
// the length over from another has none.
func TestWindowNamer(t *testing.T) {
	key := func(host, harness, dir, limit, window string, minutes int) model.UsageKeys {
		return model.UsageKeys{Host: host, Harness: harness, ConfigDir: dir, Limit: limit, Window: window, Minutes: minutes}
	}
	main := func(window string, minutes int) model.UsageKeys {
		return key("", "other", "/o", "main", window, minutes)
	}
	for _, tt := range []struct {
		name string
		days [][]model.UsageKeys
		want []string // of each day's rows
	}{
		{"Claude's", [][]model.UsageKeys{{key("", "claude", "/c", "claude", "five_hour", 300), key("", "claude", "/c", "claude", "seven_day", 10080)}},
			[]string{"five_hour", "seven_day"}},
		{"two of one length in one limit", [][]model.UsageKeys{
			{main("primary", 10080), main("primary", 300), main("secondary", 10080), main("tertiary", 0)}, {main("secondary", 10080)}},
			[]string{"seven_day", "five_hour", "seven_day #2", "limit", "seven_day #2"}},
		{"and the second named on a line before the first", [][]model.UsageKeys{{main("secondary", 10080)}, {main("primary", 10080), main("secondary", 10080)}},
			[]string{"seven_day #2", "seven_day", "seven_day #2"}},
		{"a length that moved to another window from one day to the next", [][]model.UsageKeys{
			{main("primary", 300), main("secondary", 10080)}, {main("primary", 10080)}, {main("primary", 300), main("secondary", 10080)}},
			[]string{"five_hour", "seven_day", "seven_day", "five_hour", "seven_day"}},
		{"and within a day", [][]model.UsageKeys{{main("primary", 300), main("primary", 10080), main("secondary", 10080)}},
			[]string{"five_hour", "seven_day", "seven_day #2"}},
		{"an older daemon's", [][]model.UsageKeys{{key("", "", "", "", "five_hour", 0), key("", "", "", "", "seven_day", 0)}},
			[]string{"five_hour", "seven_day"}},
		{"two limits", [][]model.UsageKeys{{main("primary", 300), key("", "other", "/o", "extra", "primary", 300)}},
			[]string{"other, limit main, 5h", "other, limit extra, 5h"}},
		{"two harnesses", [][]model.UsageKeys{{key("", "claude", "/c", "claude", "five_hour", 300), main("a", 43200), main("b", 43200)}},
			[]string{"claude, limit claude, 5h", "other, limit main, 30d", "other, limit main, 30d #2"}},
		{"two homes of one harness, and a host's", [][]model.UsageKeys{{main("primary", 300), key("", "other", "/o2", "main", "primary", 300), key("box", "other", "/o", "main", "primary", 300)}},
			[]string{"other (/o), limit main, 5h", "other (/o2), limit main, 5h", "other on box, limit main, 5h"}},
	} {
		var out model.UsageStats
		for i, day := range tt.days {
			for _, k := range day {
				out.Rows = append(out.Rows, model.UsageDay{Day: fmt.Sprintf("2026-10-%02d", i+1), UsageKeys: k})
			}
		}
		name := windowNamer(&out)
		got := make([]string, len(out.Rows))
		for i, r := range out.Rows {
			got[i] = name(r.UsageKeys)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s:\n%s\nwant\n%s", tt.name, strings.Join(got, "\n"), strings.Join(tt.want, "\n"))
		}
	}
}
