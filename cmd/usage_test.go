package cmd

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

func TestUsage(t *testing.T) {
	const file = "/Users/test/.claude.json"
	five := &model.UsageWindow{UsedPercent: 61.4, ResetsAt: cliNow.Add(2 * time.Hour), ReportedAt: cliNow.Add(-2 * time.Minute)}
	seven := &model.UsageWindow{UsedPercent: 34, ResetsAt: cliNow.Add(6 * 24 * time.Hour), ReportedAt: cliNow.Add(-2 * time.Minute)}
	cached := model.UsageSource{File: file, Cache: model.UsageCached, FetchedAt: cliNow.Add(-2 * time.Minute)}
	const none = "claude  /Users/test/.claude\n5h      –\n7d      –\n"
	const fetches = "as /usage in a session does, and as attn has it do every 10 minutes while a board is open"
	tests := []struct {
		name        string
		five, seven *model.UsageWindow
		src         model.UsageSource
		want        string
	}{
		{"both", five, seven, cached,
			"claude  /Users/test/.claude\n" +
				"5h      61% used · resets 14:00\n" +
				"7d      34% used · resets Oct 8 12:00\n" +
				"as of   2m ago\n"},
		{"both, a refresh failing", five, seven, model.UsageSource{File: file, Cache: model.UsageCached, FetchedAt: cliNow.Add(-2 * time.Minute),
			RefreshedAt: cliNow.Add(-time.Minute), RefreshError: "claude -p /usage left the usage cache as it was"},
			"claude   /Users/test/.claude\n" +
				"5h       61% used · resets 14:00\n" +
				"7d       34% used · resets Oct 8 12:00\n" +
				"as of    2m ago\n" +
				"refresh  failed 1m ago: claude -p /usage left the usage cache as it was\n"},
		{"one reset since", nil, seven, cached,
			"claude  /Users/test/.claude\n5h      –\n7d      34% used · resets Oct 8 12:00\nas of   2m ago\n" +
				"Claude fetched these 2m ago: a window that has reset since, or that it didn't report, has none until it fetches them again, " +
				fetches + "\n"},
		{"none cached", nil, nil, model.UsageSource{File: file, Cache: model.UsageNotCached},
			none + "Claude Code has cached no usage in " + file + " yet: it does each time it fetches it, " + fetches + "\n"},
		{"a refresh failing", nil, nil, model.UsageSource{File: file, Cache: model.UsageNotCached, RefreshedAt: cliNow.Add(-3 * time.Minute), RefreshError: "claude -p /usage exited with status 1"},
			none + "Claude Code has cached no usage in " + file + " yet: it does each time it fetches it, " + fetches +
				"; attn's last refresh, 3m ago, failed: claude -p /usage exited with status 1\n"},
		{"another account's", nil, nil, model.UsageSource{File: file, Cache: model.UsageOtherAccount},
			none + "the usage cached in " + file + " is another account's: Claude caches yours the next time it fetches it, " + fetches + "\n"},
		{"no account", nil, nil, model.UsageSource{File: file, Cache: model.UsageNoAccount},
			none + "Claude Code isn't signed in to a Claude account (" + file + " names none): usage limits come with a Pro or Max plan, and an API key has none\n"},
		{"unreadable", nil, nil, model.UsageSource{File: file, Error: "permission denied"},
			none + "can't read " + file + ": permission denied\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := startAPI(t, nil, healthy)
			h := withClaude(healthy, func(c *node.HarnessHealth) { c.Usage = tt.src })
			s.Node.Set(node.Snapshot{Health: h, Usage: []model.AccountUsage{{Harness: "claude", FiveHour: tt.five, SevenDay: tt.seven}}})
			c := &testCLI{t: t}
			if code := c.run("usage"); code != 0 || c.stdout.String() != tt.want {
				t.Errorf("exit %d:\n%s\nwant\n%s", code, c.stdout.String(), tt.want)
			}
		})
	}
}

func TestUsageJSON(t *testing.T) {
	s := startAPI(t, nil, healthy)
	five := &model.UsageWindow{UsedPercent: 61.4, ResetsAt: cliNow.Add(2 * time.Hour), ReportedAt: cliNow}
	s.Node.Set(node.Snapshot{Health: healthy, Usage: []model.AccountUsage{{Harness: "claude", FiveHour: five}}})
	c := &testCLI{t: t}
	if code := c.run("usage", "--json"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	var u model.Usage
	if err := json.Unmarshal(c.stdout.Bytes(), &u); err != nil || len(u.Accounts) != 1 || u.Accounts[0].FiveHour == nil || u.Accounts[0].FiveHour.UsedPercent != 61.4 {
		t.Errorf("%v: %s", err, c.stdout.String())
	}
	if strings.Contains(c.stdout.String(), "seven_day") {
		t.Errorf("a window attn has no number for is in the JSON: %s", c.stdout.String())
	}
}

func TestUsageLine(t *testing.T) {
	const file = "/Users/test/.claude.json"
	tests := []struct {
		src  model.UsageSource
		want string
	}{
		{model.UsageSource{File: file, Cache: model.UsageCached, FetchedAt: cliNow.Add(-3 * time.Minute)}, "cached in " + file + ", fetched 3m ago"},
		{model.UsageSource{File: file, Cache: model.UsageNotCached}, "none cached in " + file + " yet"},
		{model.UsageSource{File: file, Cache: model.UsageOtherAccount}, file + " caches another account's"},
		{model.UsageSource{File: file, Cache: model.UsageNoAccount}, "no Claude account signed in (" + file + ")"},
		{model.UsageSource{File: file, Error: "no such file or directory"}, "can't read " + file + ": no such file or directory"},
		{model.UsageSource{File: file, Cache: model.UsageCached, FetchedAt: cliNow.Add(-time.Hour), Error: "not JSON: unexpected end of JSON input"},
			"cached in " + file + ", fetched 1h ago · last read failed (not JSON: unexpected end of JSON input)"},
		{model.UsageSource{File: file, Cache: model.UsageCached, FetchedAt: cliNow.Add(-time.Minute), RefreshedAt: cliNow.Add(-time.Minute)},
			"cached in " + file + ", fetched 1m ago · refreshed 1m ago"},
		{model.UsageSource{File: file, Cache: model.UsageNotCached, RefreshedAt: cliNow.Add(-2 * time.Minute), RefreshError: "claude -p /usage left the usage cache as it was"},
			"none cached in " + file + " yet · refresh failed 2m ago (claude -p /usage left the usage cache as it was)"},
		{model.UsageSource{}, "not read yet"},
	}
	for _, tt := range tests {
		if got := usageLine(tt.src, cliNow); got != tt.want {
			t.Errorf("usageLine(%+v) = %q, want %q", tt.src, got, tt.want)
		}
	}
}
