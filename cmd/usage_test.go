package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/api"
	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/model/modeltest"
	"github.com/samsar/attn/internal/node"
)

// claudeUsage is Claude's account as fetched 2 minutes before cliNow, its two
// windows used so much, nil for a window without a number.
func claudeUsage(five, seven *float64) model.AccountUsage {
	window := func(slot string, minutes int, used *float64, resetsIn time.Duration) model.LimitWindow {
		w := model.LimitWindow{Slot: slot, Minutes: minutes, UsedPercent: used}
		if used != nil {
			w.ResetsAt = cliNow.Add(resetsIn)
		}
		return w
	}
	return model.AccountUsage{Harness: "claude", ConfigDir: "/Users/test/.claude", Limits: []model.UsageLimit{{
		ID: "claude", ReportedAt: cliNow.Add(-2 * time.Minute), Windows: []model.LimitWindow{
			window("five_hour", 300, five, 2*time.Hour), window("seven_day", 10080, seven, 6*24*time.Hour),
		},
	}}}.At(cliNow)
}

// Claude's usage reads as it always has, whatever it can't say.
func TestUsage(t *testing.T) {
	const file = "/Users/test/.claude.json"
	five, seven := new(61.4), new(34.0)
	cached := model.UsageSource{File: file, Cache: model.UsageCached, FetchedAt: cliNow.Add(-2 * time.Minute)}
	const none = "claude  /Users/test/.claude\n5h      –\n7d      –\n"
	const fetches = "as /usage in a session does, and as attn has it do every 10 minutes while a board is open"
	tests := []struct {
		name        string
		five, seven *float64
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
			s.Node.Set(node.Snapshot{Health: h, Usage: []model.AccountUsage{claudeUsage(tt.five, tt.seven)}})
			c := &testCLI{t: t}
			if code := c.run("usage"); code != 0 || c.stdout.String() != tt.want {
				t.Errorf("exit %d:\n%s\nwant\n%s", code, c.stdout.String(), tt.want)
			}
		})
	}
}

// Any harness's limits read as Claude's do: a line a window, called by its
// length alone, two of one length apart; a limit named where there are
// several; and why a number is missing from the harness's own entry in the
// status, whatever Claude's source says.
func TestUsageOfAnyHarness(t *testing.T) {
	ago := func(d time.Duration) time.Time { return cliNow.Add(-d) }
	claudes := model.UsageSource{File: "/Users/test/.claude.json", Cache: model.UsageCached, FetchedAt: ago(2 * time.Minute)}
	one := func(windows ...model.LimitWindow) []model.UsageLimit {
		return []model.UsageLimit{{ID: "main", Name: "Main models", ReportedAt: ago(5 * time.Minute), Windows: windows}}
	}
	const reset = "other's numbers are from 5m ago: a window without one has reset since, or wasn't among them\n"
	tests := []struct {
		name   string
		limits []model.UsageLimit
		src    model.UsageSource
		want   string
	}{
		{"past 100%, no reset said", one(model.LimitWindow{Slot: "primary", Minutes: 300, UsedPercent: new(104.5)}), model.UsageSource{Cache: model.UsageCached},
			"other  /o\n5h     105% used\nas of  5m ago\n"},
		{"two windows of one length", one(
			model.LimitWindow{Slot: "primary", Minutes: 10080, UsedPercent: new(12.0), ResetsAt: cliNow.Add(2 * time.Hour)},
			model.LimitWindow{Slot: "secondary", Minutes: 10080, UsedPercent: new(80.0), ResetsAt: cliNow.Add(3 * time.Hour)}), model.UsageSource{Cache: model.UsageCached},
			"other  /o\n7d     12% used · resets 14:00\n7d     80% used · resets 15:00\nas of  5m ago\n"},
		{"of odd lengths and none", one(
			model.LimitWindow{Slot: "a", Minutes: 90, UsedPercent: new(1.0)}, model.LimitWindow{Slot: "b", Minutes: 43200, UsedPercent: new(2.0)}, model.LimitWindow{Slot: "c", UsedPercent: new(0.0)}), model.UsageSource{Cache: model.UsageCached},
			"other  /o\n90m    1% used\n30d    2% used\nlimit  0% used\nas of  5m ago\n"},
		{"several limits", []model.UsageLimit{
			one(model.LimitWindow{Slot: "primary", Minutes: 300, UsedPercent: new(12.0)})[0],
			{ID: "extra", ReportedAt: ago(time.Hour), Windows: []model.LimitWindow{{Slot: "primary", Minutes: 60, UsedPercent: new(3.0)}}},
		}, model.UsageSource{Cache: model.UsageCached, RefreshedAt: ago(time.Minute), RefreshError: "offline"},
			"other  /o\nMain models\n5h     12% used\nas of  5m ago\nextra\n1h       3% used\nas of    1h ago\nrefresh  failed 1m ago: offline\n"},
		{"several limits, the first without a number", []model.UsageLimit{
			one(model.LimitWindow{Slot: "primary", Minutes: 300})[0],
			{ID: "extra", ReportedAt: ago(5 * time.Minute), Windows: []model.LimitWindow{{Slot: "primary", Minutes: 60, UsedPercent: new(3.0)}}},
		}, model.UsageSource{Cache: model.UsageCached, FetchedAt: ago(5 * time.Minute)},
			"other  /o\nMain models\n5h  –\nextra\n1h     3% used\nas of  5m ago\n" + reset},
		{"one without a number", one(model.LimitWindow{Slot: "primary", Minutes: 300}, model.LimitWindow{Slot: "secondary", Minutes: 10080, UsedPercent: new(3.0)}), model.UsageSource{Cache: model.UsageCached, FetchedAt: ago(5 * time.Minute)},
			"other  /o\n5h     –\n7d     3% used\nas of  5m ago\n" + reset},
		{"a limit of no windows", one(), model.UsageSource{Cache: model.UsageCached, FetchedAt: ago(5 * time.Minute)}, "other  /o\nlimit  –\n" + reset},
		{"no limits, a refresh failing", nil, model.UsageSource{Cache: model.UsageNotCached, RefreshedAt: ago(time.Minute), RefreshError: "offline"},
			"other  /o\nlimit  –\nother has reported no usage yet; attn's last refresh, 1m ago, failed: offline\n"},
		{"another account's", nil, model.UsageSource{Cache: model.UsageOtherAccount}, "other  /o\nlimit  –\nthe usage other holds is another account's\n"},
		{"no account", nil, model.UsageSource{Cache: model.UsageNoAccount}, "other  /o\nlimit  –\nother has no account with usage limits signed in\n"},
		{"no account, a refresh from before having failed", nil, model.UsageSource{Cache: model.UsageNoAccount, RefreshedAt: cliNow.Add(-time.Minute), RefreshError: "no answer"},
			"other  /o\nlimit  –\nother has no account with usage limits signed in\n"},
		{"no account, as it answered", nil, model.UsageSource{Cache: model.UsageNoAccount, FetchedAt: cliNow.Add(-time.Minute), RefreshedAt: cliNow.Add(-time.Minute), RefreshError: "nobody is signed in, so attn stopped asking until noon"},
			"other  /o\nlimit  –\nother has no account with usage limits signed in; attn's last refresh, 1m ago, failed: nobody is signed in, so attn stopped asking until noon\n"},
		{"unreadable", nil, model.UsageSource{Error: "permission denied"}, "other  /o\nlimit  –\ncan't read other's usage: permission denied\n"},
		{"not read yet", nil, model.UsageSource{}, "other  /o\nlimit  –\nthe daemon hasn't read other's usage yet\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := model.Status{Usage: claudes, Harnesses: []model.HarnessStatus{{ID: "claude", Name: "Claude Code"}, {ID: "other", Name: "Other CLI", Usage: &tt.src}}}
			var out strings.Builder
			u := model.Usage{Accounts: []model.AccountUsage{claudeUsage(new(61.4), nil), {Harness: "other", ConfigDir: "/o", Limits: tt.limits}}}
			if err := printUsage(&out, u, st, cliNow); err != nil {
				t.Fatal(err)
			}
			claude, other, ok := strings.Cut(out.String(), "\n\n")
			if !ok || !strings.HasPrefix(claude, "claude  /Users/test/.claude\n5h      61% used · resets 14:00\n7d      –\nas of   2m ago\nClaude fetched these 2m ago: ") {
				t.Errorf("Claude's:\n%s", claude)
			}
			if other != tt.want {
				t.Errorf("got\n%s\nwant\n%s", other, tt.want)
			}
		})
	}
}

// A harness goes by its word in the table, not by the node's name for it. One
// the status says nothing of, as when the daemon was replaced between the two
// answers, never gets Claude's reasons.
func TestUsageInTheHarnesssOwnWords(t *testing.T) {
	st := model.Status{Usage: model.UsageSource{File: "/Users/test/.claude.json", Cache: model.UsageNoAccount, RefreshError: "offline"}}
	u := model.Usage{Accounts: []model.AccountUsage{{Harness: modeltest.Meridian, ConfigDir: "/m"}}}
	for _, tt := range []struct {
		harnesses []model.HarnessStatus
		want      string
	}{
		{[]model.HarnessStatus{{ID: modeltest.Meridian, Name: modeltest.MeridianName, Usage: &model.UsageSource{Cache: model.UsageNotCached}}}, "Meridian has reported no usage yet"},
		{[]model.HarnessStatus{{ID: modeltest.Meridian, Name: modeltest.MeridianName}}, "the daemon hasn't read Meridian's usage yet"},
		{nil, "the daemon hasn't read Meridian's usage yet"},
	} {
		st.Harnesses = tt.harnesses
		var out strings.Builder
		if err := printUsage(&out, u, st, cliNow); err != nil {
			t.Fatal(err)
		}
		if want := "meridian  /m\nlimit     –\n" + tt.want + "\n"; out.String() != want {
			t.Errorf("got\n%s\nwant\n%s", out.String(), want)
		}
	}
}

// Claude's account is keyed by the folder its samples have always carried:
// the one the daemon's options name, set in the environment or not.
func TestClaudesAccount(t *testing.T) {
	for dir, want := range map[string]string{"": "/Users/test/.claude", "/Users/test/elsewhere": "/Users/test/elsewhere"} {
		getenv := func(name string) string {
			if name == "CLAUDE_CONFIG_DIR" {
				return dir
			}
			return ""
		}
		h, ok := daemonHarnesses(config.Harnesses{}, getenv, home.Home{Path: t.TempDir()}, "/Users/test", slog.New(slog.DiscardHandler)).Get("claude")
		if !ok {
			t.Fatal("the daemon runs no Claude")
		}
		if got := h.(harness.Homed).ConfigDir(); got != want {
			t.Errorf("CLAUDE_CONFIG_DIR=%q: %q, want %q", dir, got, want)
		}
	}
}

// Codex's is keyed by its home, as its hooks and sessions are found by.
func TestCodexsAccount(t *testing.T) {
	cfg := config.Harnesses{Set: map[string]config.HarnessSetting{model.HarnessCodex: {Enabled: true}}}
	for dir, want := range map[string]string{"": "/Users/test/.codex", "/Users/test/elsewhere": "/Users/test/elsewhere"} {
		getenv := func(name string) string {
			if name == config.CodexHomeEnv {
				return dir
			}
			return ""
		}
		h, ok := daemonHarnesses(cfg, getenv, home.Home{Path: t.TempDir()}, "/Users/test", slog.New(slog.DiscardHandler)).Get(model.HarnessCodex)
		if !ok {
			t.Fatal("the daemon runs no Codex")
		}
		if got := h.(harness.Homed).ConfigDir(); got != want {
			t.Errorf("CODEX_HOME=%q: %q, want %q", dir, got, want)
		}
	}
}

func TestUsageJSON(t *testing.T) {
	s := startAPI(t, nil, healthy)
	s.Node.Set(node.Snapshot{Health: healthy, Usage: []model.AccountUsage{claudeUsage(new(61.4), nil)}})
	c := &testCLI{t: t}
	if code := c.run("usage", "--json"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	var u model.Usage
	if err := json.Unmarshal(c.stdout.Bytes(), &u); err != nil || len(u.Accounts) != 1 || u.Accounts[0].FiveHour == nil || u.Accounts[0].FiveHour.UsedPercent != 61.4 {
		t.Errorf("%v: %s", err, c.stdout.String())
	}
	if u.Accounts[0].SevenDay != nil || strings.Contains(c.stdout.String(), `"seven_day":`) {
		t.Errorf("a window attn has no number for is in the JSON: %s", c.stdout.String())
	}
	if l := u.Accounts[0].Limits; len(l) != 1 || len(l[0].Windows) != 2 || l[0].Windows[1].Slot != "seven_day" || l[0].Windows[1].UsedPercent != nil {
		t.Errorf("its limits: %s", c.stdout.String())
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

// usageRefresher is a node whose refresh of the usage came to these.
type usageRefresher struct {
	asked   int
	fetches []model.UsageFetch
}

func (r *usageRefresher) RefreshUsage(context.Context) []model.UsageFetch {
	r.asked++
	return r.fetches
}

// attn usage has nothing fetched but with --refresh, which shows the usage as
// ever, and on stderr what wasn't fetched and why; a failure is its exit status.
func TestUsageRefresh(t *testing.T) {
	const shown = "claude  /Users/test/.claude\n5h      61% used · resets 14:00\n7d      34% used · resets Oct 8 12:00\nas of   2m ago\n"
	r := &usageRefresher{}
	n := apitest.NewNode(node.Snapshot{Health: healthy, Usage: []model.AccountUsage{claudeUsage(new(61.4), new(34.0))}})
	s := apitest.Start(t, n, apitest.Options{Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow }, API: func(o *api.Options) { o.Usage = r }})
	t.Setenv("ATTN_HOME", s.Home)
	for _, tt := range []struct {
		name    string
		args    []string
		fetches []model.UsageFetch
		code    int
		stderr  string
	}{
		{"not asked to", []string{"usage"}, []model.UsageFetch{{Harness: "claude", Error: "no answer"}}, 0, ""},
		{"fetched", []string{"usage", "--refresh"}, []model.UsageFetch{{Harness: "claude", Fetched: true}}, 0, ""},
		{"some not", []string{"usage", "--refresh"}, []model.UsageFetch{{Harness: "claude", Error: "no answer"}, {Harness: "codex"}, {Harness: "opencode", Fetched: true}}, exitFailure,
			"attn: Claude's limits weren't fetched: no answer\n" +
				"attn: Codex wasn't asked for its limits: it has none to fetch, or was asked in the last 10 minutes\n"},
		{"asked a moment ago", []string{"usage", "--refresh"}, []model.UsageFetch{{Harness: "claude", TooSoon: true}}, 0,
			"attn: Claude was asked for its limits a moment ago, and isn't again within 30 s: this is what came of that\n"},
		{"asked in vain a moment ago", []string{"usage", "--refresh"}, []model.UsageFetch{{Harness: "claude", TooSoon: true, Error: "no answer"}}, exitFailure,
			"attn: Claude was asked for its limits a moment ago, and isn't again within 30 s: this is what came of that\n" +
				"attn: Claude's limits weren't fetched: no answer\n"},
	} {
		r.fetches = tt.fetches
		c := &testCLI{t: t}
		if code := c.run(tt.args...); code != tt.code || c.stdout.String() != shown || c.stderr.String() != tt.stderr {
			t.Errorf("%s: exit %d, stderr %q, stdout\n%s", tt.name, code, c.stderr.String(), c.stdout.String())
		}
		c = &testCLI{t: t}
		if code := c.run(append(tt.args, "--json")...); code != tt.code || !json.Valid(c.stdout.Bytes()) || c.stderr.String() != tt.stderr {
			t.Errorf("%s, as JSON: exit %d, stderr %q", tt.name, code, c.stderr.String())
		}
	}
	if r.asked != 8 {
		t.Errorf("asked %d times", r.asked)
	}
}

func TestUsageRefreshOfAnOlderDaemon(t *testing.T) {
	old := &client.APIError{Status: 404, Problem: model.Problem{Detail: "no route for /v1/usage/refresh"}}
	if got := refreshError(old).Error(); !strings.Contains(got, "attn daemon restart") {
		t.Errorf("it says %q", got)
	}
	if other := errors.New("no answer"); !errors.Is(refreshError(other), other) {
		t.Error("another error is lost")
	}
}
