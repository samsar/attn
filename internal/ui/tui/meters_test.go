package tui

import (
	"image/color"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// usageLine is the app bar's second line, the usage, unstyled.
func usageLine(m Model) string {
	return strings.Replace(strings.Split(ansi.Strip(m.View().Content), "\n")[1], logoRows[1], strings.Repeat(" ", ansi.StringWidth(logoRows[1])), 1)
}

func withUsage(t *testing.T, five, seven *model.UsageWindow) fixture {
	t.Helper()
	a := account("claude", five, seven)
	a.ConfigDir = "/Users/test/.claude"
	return withAccounts(t, a)
}

// account is a harness's with one limit of a 5-hour and a 7-day window, nil
// for one without a number, dated by the older of the two. FiveHour and
// SevenDay are left out, which the board doesn't read.
func account(harness string, five, seven *model.UsageWindow) model.AccountUsage {
	l := model.UsageLimit{ID: harness, Windows: []model.LimitWindow{{Slot: "five_hour", Minutes: 300}, {Slot: "seven_day", Minutes: 10080}}}
	for i, w := range []*model.UsageWindow{five, seven} {
		if w == nil {
			continue
		}
		l.Windows[i].UsedPercent, l.Windows[i].ResetsAt = &w.UsedPercent, w.ResetsAt
		if l.ReportedAt.IsZero() || w.ReportedAt.Before(l.ReportedAt) {
			l.ReportedAt = w.ReportedAt
		}
	}
	return model.AccountUsage{Harness: harness, Limits: []model.UsageLimit{l}}
}

func withAccounts(t *testing.T, accounts ...model.AccountUsage) fixture {
	t.Helper()
	f := loadFixture(t, "mixed")
	f.Usage = model.Usage{Accounts: accounts}
	return f
}

func window(used float64, resets time.Time) *model.UsageWindow {
	return &model.UsageWindow{UsedPercent: used, ResetsAt: resets, ReportedAt: testNow.Add(-2 * time.Minute)}
}

// reported is w as fetched ago.
func reported(w *model.UsageWindow, ago time.Duration) *model.UsageWindow {
	w.ReportedAt = testNow.Add(-ago)
	return w
}

// The top is two lines: the logo on the left, one row each; on the right,
// off the board, the counts in their colors without words, and the usage
// right-aligned below. The board's column headers label the counts.
func TestAppBar(t *testing.T) {
	m := boardModel(t, withUsage(t, window(12, testNow.Add(2*time.Hour)), window(9, testNow.Add(5*24*time.Hour))), 120, 32)
	lines := strings.Split(ansi.Strip(m.View().Content), "\n")
	if want := " " + logoRows[0]; strings.TrimRight(lines[0], " ") != want {
		t.Errorf("line 1: %q, want %q", lines[0], want)
	}
	if got, want := strings.TrimRight(ansi.Strip(inArchived(m).appBar()[0]), " "), " "+logoRows[0]+strings.Repeat(" ", 94)+"◆ 5  ● 3  ◌ 2  ‖ 2"; got != want {
		t.Errorf("line 1 in Archived: %q, want %q", got, want)
	}
	if want := " " + logoRows[1] + strings.Repeat(" ", 80) + "claude 5h ▰▱▱▱▱ 12%  7d ▰▱▱▱▱ 9%"; strings.TrimRight(lines[1], " ") != want {
		t.Errorf("line 2: %q, want %q", lines[1], want)
	}
	for i, l := range lines[:2] {
		if ansi.StringWidth(l) != 120 {
			t.Errorf("line %d is %d cells", i+1, ansi.StringWidth(l))
		}
	}
}

// A window shows its reset time once past 60%; an account shows its
// numbers' age once stale (older than twice the open board's refresh
// interval).
func TestUsageResetsAndAge(t *testing.T) {
	tests := []struct {
		name        string
		five, seven *model.UsageWindow
		want        string
	}{
		{"calm", window(12, testNow.Add(2*time.Hour)), window(9, testNow.Add(5*24*time.Hour)), "claude 5h ▰▱▱▱▱ 12%  7d ▰▱▱▱▱ 9%"},
		{"nothing used", window(0, testNow.Add(2*time.Hour)), window(0.4, testNow.Add(5*24*time.Hour)), "claude 5h ▱▱▱▱▱ 0%  7d ▱▱▱▱▱ 0%"},
		{"5h past 60%", window(61.4, testNow.Add(3*time.Hour+10*time.Minute)), window(34, testNow.Add(5*24*time.Hour)),
			"claude 5h ▰▰▰▱▱ 61% resets in 3 hrs  7d ▰▰▱▱▱ 34%"},
		{"both past 60%", window(72, testNow.Add(25*time.Minute)), window(88, testNow.Add(4*24*time.Hour-time.Hour)),
			"claude 5h ▰▰▰▰▱ 72% resets in 25 min  7d ▰▰▰▰▱ 88% resets in 4 days"},
		{"full", window(100, testNow.Add(40*time.Second)), window(90, testNow.Add(23*time.Hour+40*time.Minute)),
			"claude 5h ▰▰▰▰▰ 100% resets in 1 min  7d ▰▰▰▰▰ 90% resets in 1 day"},
		{"twenty minutes old", reported(window(12, testNow.Add(2*time.Hour)), 20*time.Minute), reported(window(9, testNow.Add(5*24*time.Hour)), 20*time.Minute),
			"claude 5h ▰▱▱▱▱ 12%  7d ▰▱▱▱▱ 9%"},
		{"stale", reported(window(12, testNow.Add(2*time.Hour)), 21*time.Minute), window(9, testNow.Add(5*24*time.Hour)),
			"claude 5h ▰▱▱▱▱ 12%  7d ▰▱▱▱▱ 9%  as of 21m ago"},
		{"none reported", nil, nil, "claude 5h –  7d –"},
		{"5h reset since", window(97, testNow.Add(-time.Minute)), window(34, testNow.Add(24*time.Hour)), "claude 5h –  7d ▰▰▱▱▱ 34%"},
	}
	for _, tt := range tests {
		if got := strings.TrimSpace(usageLine(boardModel(t, withUsage(t, tt.five, tt.seven), 120, 32))); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}

// Usage takes the widest form that fits: in full; without meters; without
// resets; the fullest window alone, named; the age of stale numbers goes
// last, then nothing. The line's room is the width less the logo, a gap and
// the margins, and on a narrow board the width less the margins.
func TestUsageFitsTheLine(t *testing.T) {
	stale := func(used float64, resets time.Duration) *model.UsageWindow {
		return reported(window(used, testNow.Add(resets)), time.Hour)
	}
	both := withUsage(t, stale(61.4, 3*time.Hour), stale(85, 5*24*time.Hour))
	oneStale := withUsage(t, stale(61.4, 3*time.Hour), stale(34, 5*24*time.Hour))
	oneFresh := withUsage(t, window(61.4, testNow.Add(3*time.Hour)), window(34, testNow.Add(5*24*time.Hour)))
	calm := withUsage(t, window(8, testNow.Add(3*time.Hour)), window(11, testNow.Add(5*24*time.Hour)))
	tests := []struct {
		name  string
		f     fixture
		width int
		want  string
	}{
		{"both past 60%, stale", both, 120, "claude 5h ▰▰▰▱▱ 61% resets in 3 hrs  7d ▰▰▰▰▱ 85% resets in 5 days  as of 1h ago"},
		{"both past 60%, stale", both, 89, "claude 5h ▰▰▰▱▱ 61% resets in 3 hrs  7d ▰▰▰▰▱ 85% resets in 5 days  as of 1h ago"},
		{"both past 60%, stale", both, 88, "claude 5h 61% resets in 3 hrs  7d 85% resets in 5 days  as of 1h ago"},
		{"both past 60%, stale", both, 77, "claude 5h 61% resets in 3 hrs  7d 85% resets in 5 days  as of 1h ago"},
		{"both past 60%, stale", both, 76, "claude 5h 61%  7d 85%  as of 1h ago"},
		{"both past 60%, stale", both, 75, "claude 5h 61%  7d 85%  as of 1h ago"},
		{"both past 60%, stale", both, 60, "claude 5h 61%  7d 85%  as of 1h ago"},
		{"both past 60%, stale", both, 40, "claude 5h 61%  7d 85%  as of 1h ago"}, // a line of its own on a narrow board
		{"one past 60%, stale", oneStale, 75, "claude 5h ▰▰▰▱▱ 61% resets in 3 hrs  7d ▰▰▱▱▱ 34%  as of 1h ago"},
		{"one past 60%, stale", oneStale, 60, "claude 5h 61% resets in 3 hrs  7d 34%  as of 1h ago"},
		{"one past 60%, stale", oneStale, 59, "claude 5h 61% resets in 3 hrs  7d 34%  as of 1h ago"},
		{"one past 60%", oneFresh, 75, "claude 5h ▰▰▰▱▱ 61% resets in 3 hrs  7d ▰▰▱▱▱ 34%"},
		{"one past 60%", oneFresh, 60, "claude 5h ▰▰▰▱▱ 61% resets in 3 hrs  7d ▰▰▱▱▱ 34%"},
		{"one past 60%", oneFresh, 48, "claude 5h 61% resets in 3 hrs  7d 34%"},
		{"calm", calm, 55, "claude 5h ▰▱▱▱▱ 8%  7d ▰▱▱▱▱ 11%"},
		{"calm", calm, 41, "claude 5h ▰▱▱▱▱ 8%  7d ▰▱▱▱▱ 11%"},
	}
	for _, tt := range tests {
		got := usageLine(boardModel(t, tt.f, tt.width, 24))
		if strings.TrimSpace(got) != tt.want || ansi.StringWidth(got) != tt.width {
			t.Errorf("%s, %d cells: %q, want %q", tt.name, tt.width, got, tt.want)
		}
	}
	m := boardModel(t, both, 120, 32)
	for room, want := range map[int]string{27: "claude 7d 85%  as of 1h ago", 26: "claude 7d 85%", 13: "claude 7d 85%", 12: ""} {
		if got := ansi.Strip(m.usageLine(room)); got != want {
			t.Errorf("in %d cells: %q, want %q", room, got, want)
		}
	}
}

// Every account is there as fully as all of them fit, or the tightest (the one
// with the fullest window) is with a count of the rest. Its numbers' age, once
// stale, outlasts the count.
func TestUsageForSeveralAccounts(t *testing.T) {
	f := withAccounts(t,
		account("claude", window(12, testNow.Add(2*time.Hour)), window(9, testNow.Add(5*24*time.Hour))),
		account("claude·work", window(72, testNow.Add(3*time.Hour)), window(41, testNow.Add(5*24*time.Hour))),
		account("codex", window(33, testNow.Add(2*time.Hour)), window(88, testNow.Add(4*24*time.Hour))),
	)
	m := boardModel(t, f, 120, 32)
	tests := []struct {
		room int
		want string
	}{
		{145, "claude 5h ▰▱▱▱▱ 12%  7d ▰▱▱▱▱ 9%     claude·work 5h ▰▰▰▰▱ 72% resets in 3 hrs  7d ▰▰▱▱▱ 41%     codex 5h ▰▰▱▱▱ 33%  7d ▰▰▰▰▱ 88% resets in 4 days"},
		{144, "claude 5h 12%  7d 9%     claude·work 5h 72% resets in 3 hrs  7d 41%     codex 5h 33%  7d 88% resets in 4 days"},
		{109, "claude 5h 12%  7d 9%     claude·work 5h 72% resets in 3 hrs  7d 41%     codex 5h 33%  7d 88% resets in 4 days"},
		{108, "claude 5h 12%  7d 9%     claude·work 5h 72%  7d 41%     codex 5h 33%  7d 88%"},
		{76, "claude 5h 12%  7d 9%     claude·work 5h 72%  7d 41%     codex 5h 33%  7d 88%"},
		{75, "claude 5h 12%     claude·work 5h 72%     codex 7d 88%"},
		{53, "claude 5h 12%     claude·work 5h 72%     codex 7d 88%"},
		{52, "codex 5h 33%  7d 88% resets in 4 days   +2 accounts"},
		{50, "codex 5h 33%  7d 88%   +2 accounts"},
		{30, "codex 7d 88%   +2 accounts"},
		{25, "codex 7d 88%"},
		{11, ""},
	}
	for _, tt := range tests {
		if got := ansi.Strip(m.usageLine(tt.room)); got != tt.want {
			t.Errorf("in %d cells: %q, want %q", tt.room, got, tt.want)
		}
	}
	f.Usage.Accounts[2].Limits[0].ReportedAt = testNow.Add(-time.Hour)
	stale := boardModel(t, f, 120, 32)
	for room, want := range map[int]string{
		67: "claude 5h 12%     claude·work 5h 72%     codex 7d 88%  as of 1h ago",
		66: "codex 5h 33%  7d 88% resets in 4 days  as of 1h ago   +2 accounts",
		48: "codex 5h 33%  7d 88%  as of 1h ago   +2 accounts",
		47: "codex 7d 88%  as of 1h ago   +2 accounts",
		39: "codex 7d 88%  as of 1h ago",
		25: "codex 7d 88%",
	} {
		if got := ansi.Strip(stale.usageLine(room)); got != want {
			t.Errorf("the tightest stale, in %d cells: %q, want %q", room, got, want)
		}
	}
	two := boardModel(t, withAccounts(t, f.Usage.Accounts[0], model.AccountUsage{Harness: "codex"}), 120, 32)
	if got := ansi.Strip(two.usageLine(90)); got != "claude 5h ▰▱▱▱▱ 12%  7d ▰▱▱▱▱ 9%" {
		t.Errorf("an account without limits and one with: %q", got)
	}
}

// Claude's account and Codex's are both there on a screen of 80 columns,
// whatever they have to say, and with their meters while there is room.
func TestUsageForClaudeAndCodex(t *testing.T) {
	left := testNow.Add
	const day = 24 * time.Hour
	calm := []model.AccountUsage{
		account("claude", window(12, left(2*time.Hour)), window(34, left(5*day))), account("codex", window(18, left(time.Hour)), window(41, left(4*day))),
	}
	tight := []model.AccountUsage{
		account("claude", window(61, left(3*time.Hour)), window(85, left(5*day))), account("codex", window(100, left(25*time.Minute)), window(88, left(4*day))),
	}
	stale := []model.AccountUsage{
		account("claude", reported(window(61, left(3*time.Hour)), time.Hour), reported(window(85, left(5*day)), time.Hour)),
		account("codex", reported(window(100, left(25*time.Minute)), 2*time.Hour), reported(window(88, left(4*day)), 2*time.Hour)),
	}
	weekly := []model.AccountUsage{calm[0], account("codex", nil, window(41, left(4*day)))}
	weekly[1].Limits[0].Windows = weekly[1].Limits[0].Windows[1:]
	three := []model.AccountUsage{calm[0], calm[1], account("antigravity", window(7, left(time.Hour)), window(22, left(4*day)))}
	for _, tt := range []struct {
		name     string
		accounts []model.AccountUsage
		width    int
		want     string
	}{
		{"calm", calm, 80, "claude 5h ▰▱▱▱▱ 12%  7d ▰▰▱▱▱ 34%     codex 5h ▰▱▱▱▱ 18%  7d ▰▰▱▱▱ 41%"},
		{"calm", calm, 60, "claude 5h 12%  7d 34%     codex 5h 18%  7d 41%"},
		{"near their limits", tight, 124, "claude 5h 61% resets in 3 hrs  7d 85% resets in 5 days     codex 5h 100% resets in 25 min  7d 88% resets in 4 days"},
		{"near their limits", tight, 80, "claude 5h 61%  7d 85%     codex 5h 100%  7d 88%"},
		{"stale", stale, 120, "claude 5h 61%  7d 85%  as of 1h ago     codex 5h 100%  7d 88%  as of 2h ago"},
		{"stale", stale, 80, "claude 7d 85%  as of 1h ago     codex 5h 100%  as of 2h ago"},
		{"Codex's week alone", weekly, 80, "claude 5h ▰▱▱▱▱ 12%  7d ▰▰▱▱▱ 34%     codex 7d ▰▰▱▱▱ 41%"},
		{"Antigravity by its command", three, 124, "claude 5h ▰▱▱▱▱ 12%  7d ▰▰▱▱▱ 34%     codex 5h ▰▱▱▱▱ 18%  7d ▰▰▱▱▱ 41%     agy 5h ▰▱▱▱▱ 7%  7d ▰▱▱▱▱ 22%"},
	} {
		if got := strings.TrimSpace(usageLine(boardModel(t, withAccounts(t, tt.accounts...), tt.width, 24))); got != tt.want {
			t.Errorf("%s, on %d columns: %q, want %q", tt.name, tt.width, got, tt.want)
		}
	}
}

// An account shows its first limit alone, a window called by its length and
// never by its harness's word for it: two of one length apart, one past 100%
// with a full bar, one that says no reset without one, a dash for no number,
// one dash for no windows, and nothing for no limit.
func TestUsageOfAnyHarness(t *testing.T) {
	limit := func(windows ...model.LimitWindow) model.UsageLimit {
		return model.UsageLimit{ID: "main", Name: "Main models", ReportedAt: testNow.Add(-2 * time.Minute), Windows: windows}
	}
	soon := testNow.Add(2 * time.Hour)
	tests := []struct {
		name   string
		limits []model.UsageLimit
		room   int
		want   string
	}{
		{"two of one length", []model.UsageLimit{limit(
			model.LimitWindow{Slot: "primary", Minutes: 10080, UsedPercent: new(12.0), ResetsAt: soon},
			model.LimitWindow{Slot: "secondary", Minutes: 10080, UsedPercent: new(80.0), ResetsAt: soon})}, 90,
			"other 7d ▰▱▱▱▱ 12%  7d ▰▰▰▰▱ 80% resets in 2 hrs"},
		{"two of one length, narrow", []model.UsageLimit{limit(
			model.LimitWindow{Slot: "primary", Minutes: 10080, UsedPercent: new(12.0), ResetsAt: soon},
			model.LimitWindow{Slot: "secondary", Minutes: 10080, UsedPercent: new(80.0), ResetsAt: soon})}, 12,
			"other 7d 80%"},
		{"past 100%, no length, no reset", []model.UsageLimit{limit(model.LimitWindow{Slot: "primary", UsedPercent: new(104.5)})}, 90, "other limit ▰▰▰▰▰ 105%"},
		{"other lengths", []model.UsageLimit{limit(model.LimitWindow{Slot: "a", Minutes: 90, UsedPercent: new(20.0)}, model.LimitWindow{Slot: "b", Minutes: 43200})}, 90, "other 90m ▰▱▱▱▱ 20%  30d –"},
		{"over since, with no reset", []model.UsageLimit{limit(model.LimitWindow{Slot: "a", Minutes: 1, UsedPercent: new(20.0)})}, 90, "other 1m –"},
		{"the first limit alone", []model.UsageLimit{
			limit(model.LimitWindow{Slot: "primary", Minutes: 300, UsedPercent: new(12.0)}),
			limit(model.LimitWindow{Slot: "primary", Minutes: 60, UsedPercent: new(99.0)}),
		}, 90, "other 5h ▰▱▱▱▱ 12%"},
		{"no windows", []model.UsageLimit{limit()}, 90, "other –"},
		{"no limits", nil, 90, ""},
	}
	for _, tt := range tests {
		f := withAccounts(t, model.AccountUsage{Harness: "other", ConfigDir: "/o", Limits: tt.limits})
		if got := ansi.Strip(boardModel(t, f, 120, 32).usageLine(tt.room)); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}

// A daemon that serves no usage shows none and otherwise works. Usage that
// can't be fetched once leaves what was shown.
func TestUsageThatCantBeFetched(t *testing.T) {
	m, api := apiModel(t, withUsage(t, window(61, testNow.Add(time.Hour)), nil), 120, 32)
	api.noUsage = true
	m = run(t, m, m.fetchCmd())
	if got := usageLine(m); !strings.Contains(got, "claude 5h ▰▰▰▱▱ 61%") {
		t.Errorf("after a fetch without usage: %q", got)
	}

	old := newModel(t.Context(), api, apps(&fakeTerminal{}), &fakeOpener{app: model.TerminalITerm2}, func() time.Time { return testNow })
	old = send(t, old, tea.WindowSizeMsg{Width: 120, Height: 32})
	old = run(t, old, old.fetchCmd())
	if got := usageLine(old); strings.TrimSpace(got) != "" {
		t.Errorf("from an older daemon: %q", got)
	}
}

func TestTimeLeft(t *testing.T) {
	for d, want := range map[time.Duration]string{
		10 * time.Second:                "1 min",
		25 * time.Minute:                "25 min",
		59*time.Minute + 29*time.Second: "59 min",
		59*time.Minute + 31*time.Second: "1 hr",
		time.Hour + 29*time.Minute:      "1 hr",
		time.Hour + 31*time.Minute:      "2 hrs",
		23*time.Hour + 29*time.Minute:   "23 hrs",
		23*time.Hour + 31*time.Minute:   "1 day",
		36 * time.Hour:                  "2 days",
		4*24*time.Hour - time.Hour:      "4 days",
	} {
		if got := timeLeft(d); got != want {
			t.Errorf("%s: %q, want %q", d, got, want)
		}
	}
}

func TestMeterLevels(t *testing.T) {
	m := boardModel(t, loadFixture(t, "mixed"), 120, 32)
	tests := []struct {
		pct  int
		want color.Color
	}{
		{0, m.pal.text}, {59, m.pal.text}, {60, m.pal.turn}, {84, m.pal.turn}, {85, m.pal.errored}, {100, m.pal.errored},
	}
	for _, tt := range tests {
		if got := m.level(tt.pct).GetForeground(); got != tt.want {
			t.Errorf("%d%%: %v, want %v", tt.pct, got, tt.want)
		}
	}
	for pct, want := range map[int]int{0: 0, 12: 0, 13: 1, 50: 2, 63: 3, 87: 3, 88: 4, 100: 4, 140: 4} {
		if got := filled(pct, 4); got != want {
			t.Errorf("%d%% fills %d of 4 cells, want %d", pct, got, want)
		}
		if got := ansi.Strip(m.gauge(pct, 4)); got != "━━━━" {
			t.Errorf("%d%%: gauge %q", pct, got)
		}
	}
	for pct, want := range map[int]string{0: "▱▱▱▱▱", 1: "▰▱▱▱▱", 9: "▰▱▱▱▱", 30: "▰▰▱▱▱", 61: "▰▰▰▱▱", 89: "▰▰▰▰▱", 90: "▰▰▰▰▰", 100: "▰▰▰▰▰"} {
		if got := ansi.Strip(m.segments(pct)); got != want {
			t.Errorf("%d%%: meter %q, want %q", pct, got, want)
		}
	}
	for pct, want := range map[int]color.Color{0: m.pal.subtle, 59: m.pal.subtle, 60: m.pal.turn, 85: m.pal.errored} {
		if got := m.fill(pct); got != want {
			t.Errorf("%d%% is filled in %v, want %v", pct, got, want)
		}
	}
}

// A card's context takes the first form that keeps its line's text whole,
// in a slot as wide as its widest number, padded only as far as that keeps
// the text whole; else the last form, which cuts the text. A dash when attn
// can't tell; nothing without forms.
func TestContextMeter(t *testing.T) {
	m := boardModel(t, loadFixture(t, "mixed"), 120, 32)
	c := &model.Context{UsedTokens: 126000, WindowTokens: 200000, UsedPercent: 63}
	full := &model.Context{UsedPercent: 100}
	tests := []struct {
		ctx   *model.Context
		forms []meterForm
		room  int
		want  string
	}{
		{c, cardMeters, 20, " ctx ━━━━ 63%"},
		{c, cardMeters, 13, " ctx ━━━━ 63%"},
		{c, cardMeters, 12, " ━━━━ 63%"}, // the label goes first
		{c, cardMeters, 8, " ━━━ 63%"},   // then the gauge shortens
		{c, cardMeters, 7, " ━━ 63%"},
		{c, cardMeters, 6, " 63%"}, // then goes
		{c, cardMeters, 3, "63%"},  // padded only as far as keeps the text whole
		{c, cardMeters, 0, " 63%"}, // the text is cut
		{full, cardMeters, 9, "━━━━ 100%"},
		{c, cardMeters[1:], 20, " ━━━━ 63%"}, // a card too narrow for the label never has it
		{nil, cardMeters, 20, "        ctx –"},
		{nil, cardMeters[1:], 20, "        –"}, // a dash is labeled only where its form is
		{nil, cardMeters[3:], 20, "      –"},
		{nil, cardMeters[4:], 20, "   –"},
		{c, labeledMeters, 20, " ctx ━━━━ 63%"},
		{c, labeledMeters, 12, " ctx 63%"},
		{c, labeledMeters, 7, "ctx 63%"},
		{c, labeledMeters, 4, " ctx 63%"},
		{full, labeledMeters, 8, "ctx 100%"},
		{nil, labeledMeters, 6, " ctx –"},
		{c, cardMeters[4:], 20, " 63%"},
		{full, cardMeters[4:], 0, "100%"},
		{nil, cardMeters[4:], 20, "   –"},
		{c, nil, 20, ""},
	}
	for _, tt := range tests {
		if got := ansi.Strip(m.contextMeter(tt.ctx, tt.forms, tt.room)); got != tt.want {
			t.Errorf("%v in %v, %d cells: %q, want %q", tt.ctx, tt.forms, tt.room, got, tt.want)
		}
	}
}

// The forms depend only on the card text's width. A card's widest leaves
// its state minState cells: labeled from 27 cells (124 columns, four
// columns), the four-cell gauge at 23 to 26 (108 to 123), three cells at 22
// (104), two at 21 (100), the bare number at 18 to 20 (88 to 99), none
// under 18 (80). A one-line card's leave its title minTitle cells: labeled
// from 30, none below, since a bare number would lack a label.
func TestContextForms(t *testing.T) {
	for _, tt := range []struct {
		columns, w int
		want       []meterForm
	}{
		{80, 16, nil},
		{84, 17, nil},
		{88, 18, cardMeters[4:]},
		{96, 20, cardMeters[4:]},
		{100, 21, cardMeters[3:]},
		{104, 22, cardMeters[2:]},
		{108, 23, cardMeters[1:]},
		{120, 26, cardMeters[1:]},
		{124, 27, cardMeters},
		{200, 46, cardMeters},
	} {
		if got := cardMetersAt(tt.w); !slices.Equal(got, tt.want) {
			t.Errorf("a card %d wide (%d columns): %v, want %v", tt.w, tt.columns, got, tt.want)
		}
	}
	for w, want := range map[int][]meterForm{17: nil, 25: nil, 26: nil, 29: nil, 30: labeledMeters, 37: labeledMeters} {
		if got := lineMetersAt(w); !slices.Equal(got, want) {
			t.Errorf("a one-line card %d wide: %v, want %v", w, got, want)
		}
	}
}

// Every card wide enough shows its context fill at the right of its state:
// the label goes first, then the gauge shrinks, then goes, before the state
// is cut; on a one-line card's title line, never cutting the title below
// minTitle: labeled if there's room, else none. Whether it shows depends on
// neither the number nor the state; a dash (attn can't tell) takes the form
// a number would, labeled only where the width labels one.
func TestCardContext(t *testing.T) {
	m := boardModel(t, loadFixture(t, "mixed"), 120, 32)
	long := model.Agent{
		Title: "refactor the ingest pipeline's retry budget", Folder: "a-folder-with-a-long-name", Detail: "permission prompt: Bash",
		Activity: model.ActivityNeedsYou, Display: model.DisplayFor(model.StateNeedsYou, model.BecauseTurnDone), Since: testNow.Add(-14 * time.Minute),
		Context: &model.Context{UsedPercent: 41},
	}
	full := long
	full.Context = &model.Context{UsedPercent: 100}
	short := long
	short.Title, short.Folder, short.Detail = "M5 digest", "curio", "turn done"
	busy := short
	busy.Detail = "busy"
	asks := short
	asks.Detail = "asks: which first?"
	ended := long
	ended.Activity = model.ActivityEnded
	unknown := short
	unknown.Context = nil
	card := func(a model.Agent, w int, selected bool) string { return m.card(a, w, framedCards, selected) }
	tests := []struct {
		name string
		draw func(model.Agent, int, bool) string
		a    model.Agent
		w    int
		want string
	}{
		{"one line, too narrow for ctx", m.lineCard, long, 28, "▏ ◆ refactor the inges… 14m "},
		{"one line, wider", m.lineCard, long, 38, "▏ ◆ refactor the inges…  ctx 41%  14m "},
		{"one line, too narrow", m.lineCard, long, 24, "▏ ◆ refactor the i… 14m "},
		{"160 columns", card, short, 38, "▕   turn done           ctx ━━━━ 41% ▏"},
		{"160, busy", card, busy, 38, "▕   busy                ctx ━━━━ 41% ▏"},
		{"160, a longer state", card, asks, 38, "▕   asks: which first?  ctx ━━━━ 41% ▏"},
		{"160, a long state", card, long, 38, "▕   permission prompt: Bash  ━━━ 41% ▏"},
		{"120 columns", card, short, 28, "▕   turn done     ━━━━ 41% ▏"},
		{"120, busy", card, busy, 28, "▕   busy          ━━━━ 41% ▏"},
		{"120, a longer state", card, asks, 28, "▕   asks: which first? 41% ▏"},
		{"120, a long state", card, long, 28, "▕   permission promp…  41% ▏"},
		{"120, full", card, full, 28, "▕   permission promp… 100% ▏"},
		{"100 columns", card, short, 23, "▕   turn done  ━━ 41% ▏"},
		{"96 columns", card, short, 22, "▕   turn done    41% ▏"},
		{"96, busy", card, busy, 22, "▕   busy         41% ▏"},
		{"96, a long state", card, long, 22, "▕   permission…  41% ▏"},
		{"88 columns", card, short, 20, "▕   turn done  41% ▏"},
		{"88, full", card, full, 20, "▕   permissi… 100% ▏"},
		{"84 columns", card, short, 19, "▕   turn done     ▏"},
		{"80 columns", card, short, 18, "▕   turn done    ▏"},
		{"ended", card, ended, 38, "▕   permission prompt: Bash          ▏"},
		{"160, no number", card, unknown, 38, "▕   turn done                  ctx – ▏"},
		{"120, no number", card, unknown, 28, "▕   turn done            – ▏"},
		{"100, no number", card, unknown, 23, "▕   turn done       – ▏"},
		{"88, no number", card, unknown, 20, "▕   turn done    – ▏"},
		{"one line, no number", m.lineCard, unknown, 38, "▏ ◆ M5 digest              ctx –  14m "},
	}
	for _, tt := range tests {
		got := ansi.Strip(tt.draw(tt.a, tt.w, false))
		if !strings.Contains(got, tt.want) {
			t.Errorf("%s: %q, want a line %q", tt.name, got, tt.want)
		}
	}
}

// A column header is its label and count, then the rule, at every density,
// with nothing between; a one-line card too narrow for its context label
// shows no context.
func TestColumnHeader(t *testing.T) {
	m := boardModel(t, tenAgents(t), 120, 32)
	c := m.board.Columns[0]
	for _, d := range []density{framedCards, zenCards, lineCards} {
		for _, w := range []int{28, 38} {
			lines := strings.Split(ansi.Strip(m.column(1, c, w, d, 23)), "\n")
			if !strings.Contains(lines[0], "NEEDS YOU") || lines[1] != strings.Repeat("━", w) {
				t.Errorf("density %d, %d wide: header %q, %q, want the label and count, then the rule", d, w, lines[0], lines[1])
			}
		}
	}
	if got := ansi.Strip(m.lineCard(c.Rows[0], 28, false)); strings.Contains(got, "%") || strings.Contains(got, "–") {
		t.Errorf("a one-line card 28 wide: %q, want no context", got)
	}
}
