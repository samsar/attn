package local

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/hookfile"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// cachedUsage is a Claude global config with the signed-in account's usage
// fetched at fetched. Every id is made up.
func cachedUsage(fetched, fiveResets, sevenResets time.Time, five, seven float64) string {
	return fmt.Sprintf(`{
  "numStartups": 3,
  "oauthAccount": {"accountUuid": "00000000-0000-4000-8000-000000000001", "emailAddress": "someone@example.invalid"},
  "cachedUsageUtilization": {
    "fetchedAtMs": %d,
    "accountUuid": "00000000-0000-4000-8000-000000000001",
    "utilization": {
      "five_hour": {"utilization": %g, "resets_at": %q},
      "seven_day": {"utilization": %g, "resets_at": %q},
      "seven_day_opus": null
    }
  }
}
`, fetched.UnixMilli(), five, fiveResets.Format(time.RFC3339Nano), seven, sevenResets.Format(time.RFC3339Nano))
}

func writeConfig(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// startOnUsage starts a node whose Claude global config is text, and
// returns it with the config's path.
func startOnUsage(t *testing.T, text string) (*Node, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), ".claude.json")
	writeConfig(t, path, text)
	return startWith(t, &fakeObserver{usageFile: path}, Options{}), path
}

// The node serves Claude's cached usage, dated by Claude's fetch, and
// rereads it when Claude rewrites the file.
func TestUsageFromClaudesCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		fetched := now.Add(-3 * time.Minute)
		n, path := startOnUsage(t, cachedUsage(fetched, now.Add(2*time.Hour), now.Add(80*time.Hour), 12, 81))
		u, src := usageOf(t, n)
		want := model.AccountUsage{
			FiveHour: &model.UsageWindow{UsedPercent: 12, ResetsAt: now.Add(2 * time.Hour).UTC(), ReportedAt: fetched.Truncate(time.Millisecond).UTC()},
			SevenDay: &model.UsageWindow{UsedPercent: 81, ResetsAt: now.Add(80 * time.Hour).UTC(), ReportedAt: fetched.Truncate(time.Millisecond).UTC()},
		}
		if !sameUsage(u, want) {
			t.Fatalf("usage %+v, want %+v", u, want)
		}
		if l := u.Limits; len(l) != 1 || l[0].ID != "claude" || !l[0].ReportedAt.Equal(want.FiveHour.ReportedAt) || len(l[0].Windows) != 2 ||
			*l[0].Windows[0].UsedPercent != 12 || *l[0].Windows[1].UsedPercent != 81 {
			t.Errorf("limits %+v", l)
		}
		if src.File != path || src.Cache != model.UsageCached || !src.FetchedAt.Equal(fetched.Truncate(time.Millisecond)) || src.Error != "" {
			t.Errorf("source %+v", src)
		}

		refetched := now.Add(time.Minute)
		writeConfig(t, path, cachedUsage(refetched, now.Add(2*time.Hour), now.Add(80*time.Hour), 14.5, 81))
		poll(t, n)
		if u := claudeUsage(t, n.Snapshot()); u.FiveHour == nil || u.FiveHour.UsedPercent != 14.5 || !u.FiveHour.ReportedAt.Equal(refetched.Truncate(time.Millisecond)) {
			t.Errorf("after Claude fetched anew: %+v", u.FiveHour)
		}
	})
}

func claudeUsage(t *testing.T, s node.Snapshot) model.AccountUsage {
	t.Helper()
	if len(s.Usage) != 1 || s.Usage[0].Harness != "claude" {
		t.Fatalf("usage %+v, want Claude's account alone", s.Usage)
	}
	return s.Usage[0]
}

func usageOf(t *testing.T, n *Node) (model.AccountUsage, model.UsageSource) {
	t.Helper()
	s := n.Snapshot()
	return claudeUsage(t, s), s.Health.Harness("claude").Usage
}

func sameUsage(a, b model.AccountUsage) bool {
	same := func(x, y *model.UsageWindow) bool {
		if x == nil || y == nil {
			return x == y
		}
		return x.UsedPercent == y.UsedPercent && x.ResetsAt.Equal(y.ResetsAt) && x.ReportedAt.Equal(y.ReportedAt)
	}
	return same(a.FiveHour, b.FiveHour) && same(a.SevenDay, b.SevenDay)
}

// The node rereads the file only when its size or time changed: Claude
// rewrites it often, and it is a few hundred KiB.
func TestUsageReadOnlyWhenTheFileChanged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		resets := now.Add(time.Hour)
		n, path := startOnUsage(t, cachedUsage(now, resets, resets, 10, 20))
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		writeConfig(t, path, cachedUsage(now, resets, resets, 30, 40)) // the same size
		if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
		poll(t, n)
		if u := claudeUsage(t, n.Snapshot()); u.FiveHour.UsedPercent != 10 {
			t.Errorf("read again though unchanged: %+v", u.FiveHour)
		}
		if err := os.Chtimes(path, info.ModTime().Add(time.Second), info.ModTime().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		poll(t, n)
		if u := claudeUsage(t, n.Snapshot()); u.FiveHour.UsedPercent != 30 {
			t.Errorf("not read again once changed: %+v", u.FiveHour)
		}
	})
}

// A read of a file caught mid-write keeps the last numbers, reports the
// error, and retries at the next poll even if size and time look the same,
// since Claude may finish the write within them.
func TestUsageReadFailing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		first := cachedUsage(now, now.Add(time.Hour), now.Add(time.Hour), 10, 20)
		n, path := startOnUsage(t, first)
		next := cachedUsage(now, now.Add(time.Hour), now.Add(time.Hour), 30, 20)
		writeConfig(t, path, next[:len(next)-3]+"   ") // caught mid-write: its size, and no end
		poll(t, n)
		u, src := usageOf(t, n)
		if u.FiveHour == nil || u.FiveHour.UsedPercent != 10 || src.Cache != model.UsageCached {
			t.Errorf("after a failed read: %+v, %+v", u.FiveHour, src)
		}
		if src.Error != "not JSON: unexpected end of JSON input" {
			t.Errorf("error %q", src.Error)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		writeConfig(t, path, next)
		if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
		poll(t, n)
		u, src = usageOf(t, n)
		if src.Error != "" || u.FiveHour == nil || u.FiveHour.UsedPercent != 30 {
			t.Errorf("once it reads again: %+v, %+v", u.FiveHour, src)
		}
	})
}

// A first read caught mid-write still says which windows Claude has.
func TestUsageFirstReadFailing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, _ := startOnUsage(t, `{"oauthAccount": {`)
		u, src := usageOf(t, n)
		if len(u.Limits) != 1 || len(u.Limits[0].Windows) != 2 || u.Limits[0].Windows[0].Minutes != 300 || u.Limits[0].Windows[1].Minutes != 10080 {
			t.Errorf("limits %+v, want Claude's two windows without a number", u.Limits)
		}
		if u.FiveHour != nil || u.SevenDay != nil || src.Cache != "" || src.Error == "" {
			t.Errorf("usage %+v, source %+v", u, src)
		}
	})
}

// No number shows for a window already reset, for usage not cached, or
// for another account's cache.
func TestUsageWithoutNumbers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		n, path := startOnUsage(t, cachedUsage(now, now.Add(time.Minute), now.Add(time.Hour), 10, 20))
		time.Sleep(2 * time.Minute)
		if u := claudeUsage(t, n.Snapshot()); u.FiveHour != nil || u.SevenDay == nil {
			t.Errorf("once the 5-hour window reset: %+v", u)
		}

		writeConfig(t, path, `{"oauthAccount": {"accountUuid": "00000000-0000-4000-8000-000000000002"}, `+
			`"cachedUsageUtilization": {"fetchedAtMs": 1790000000000, "accountUuid": "00000000-0000-4000-8000-000000000001", "utilization": {}}}`)
		poll(t, n)
		u, src := usageOf(t, n)
		if u.FiveHour != nil || u.SevenDay != nil || src.Cache != model.UsageOtherAccount || !src.FetchedAt.IsZero() {
			t.Errorf("another account's: %+v, %+v", u, src)
		}
	})
}

// startRefreshing is startOnUsage with an observer whose refreshes run
// refresh.
func startRefreshing(t *testing.T, text string, refresh func(ctx context.Context) error) (*Node, *fakeObserver, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), ".claude.json")
	writeConfig(t, path, text)
	obs := &fakeObserver{refresh: refresh, usageFile: path}
	return startWith(t, obs, Options{}), obs, path
}

// watchBoard has a board watch n and waits for the next observation and
// what it starts.
func watchBoard(t *testing.T, n *Node) {
	t.Helper()
	n.SetWatched(true)
	poll(t, n)
}

// While a board is open, a cache over refreshEvery old is refreshed and
// reread at once, and no more often than refreshEvery.
func TestUsageRefreshWhileWatched(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		resets := now.Add(5 * time.Hour)
		var path string
		fetch := func(context.Context) error {
			writeConfig(t, path, cachedUsage(time.Now(), resets, resets, 20, 30))
			return nil
		}
		var n *Node
		var obs *fakeObserver
		n, obs, path = startRefreshing(t, cachedUsage(now.Add(-11*time.Minute), resets, resets, 10, 30), fetch)
		poll(t, n)
		if got := obs.refreshCount(); got != 0 {
			t.Fatalf("%d refreshes with no board open", got)
		}

		watchBoard(t, n)
		u, src := usageOf(t, n)
		if obs.refreshCount() != 1 || u.FiveHour == nil || u.FiveHour.UsedPercent != 20 {
			t.Fatalf("%d refreshes, usage %+v", obs.refreshCount(), u.FiveHour)
		}
		if !src.RefreshedAt.Equal(time.Now()) || src.RefreshError != "" || !src.FetchedAt.Equal(time.Now().Truncate(time.Millisecond)) {
			t.Errorf("source %+v", src)
		}
		for range 9 {
			time.Sleep(time.Minute)
			poll(t, n)
		}
		if got := obs.refreshCount(); got != 1 {
			t.Errorf("%d refreshes within %s", got, refreshEvery)
		}
		time.Sleep(time.Minute)
		poll(t, n)
		if got := obs.refreshCount(); got != 2 {
			t.Errorf("%d refreshes once the cache was %s old", got, refreshEvery)
		}
	})
}

// A harness config.yaml doesn't name is had fetch its usage once attn's hooks are
// in it, or as you ask, and not before.
func TestUsageOfAnUnnamedHarness(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now, dir := time.Now(), t.TempDir()
		obs := &fakeObserver{refresh: func(context.Context) error { return nil }, usageFile: filepath.Join(dir, ".claude.json"), settings: filepath.Join(dir, "settings.json")}
		writeConfig(t, obs.usageFile, cachedUsage(now.Add(-11*time.Minute), now.Add(time.Hour), now.Add(time.Hour), 10, 30))
		n := startWith(t, obs, Options{Unnamed: func(string) bool { return true }})
		watchBoard(t, n)
		if got := obs.refreshCount(); got != 0 {
			t.Fatalf("%d refreshes without attn's hooks", got)
		}
		n.RefreshUsage(t.Context())
		if got := obs.refreshCount(); got != 1 {
			t.Fatalf("%d refreshes once asked for", got)
		}
		hooks, err := hookfile.AddHooks([]byte("{}"), claude.SettingsHooks("/opt/test/attn"))
		if err != nil {
			t.Fatal(err)
		}
		writeConfig(t, obs.settings, string(hooks))
		time.Sleep(refreshEvery)
		poll(t, n)
		poll(t, n)
		if got := obs.refreshCount(); got != 2 {
			t.Errorf("%d refreshes once attn's hooks are in it, want 2", got)
		}
	})
}

// A refresh is due only for a cache it can renew: one older than
// refreshEvery, or not the signed-in account's.
func TestUsageRefreshDue(t *testing.T) {
	const other = `{"oauthAccount": {"accountUuid": "00000000-0000-4000-8000-000000000002"}, ` +
		`"cachedUsageUtilization": {"fetchedAtMs": 1, "accountUuid": "00000000-0000-4000-8000-000000000001", "utilization": {}}}`
	tests := []struct {
		name   string
		config func(now time.Time) string
		due    bool
	}{
		{"a fresh cache", func(now time.Time) string {
			return cachedUsage(now.Add(-9*time.Minute), now.Add(time.Hour), now.Add(time.Hour), 1, 2)
		}, false},
		{"an old cache", func(now time.Time) string {
			return cachedUsage(now.Add(-10*time.Minute), now.Add(time.Hour), now.Add(time.Hour), 1, 2)
		}, true},
		{"none cached", func(time.Time) string {
			return `{"oauthAccount": {"accountUuid": "00000000-0000-4000-8000-000000000001"}}`
		}, true},
		{"another account's", func(time.Time) string { return other }, true},
		{"no account signed in", func(time.Time) string { return `{"numStartups": 3}` }, false},
		{"a file attn can't read", func(time.Time) string { return `{"oauthAccount": ` }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n, obs, _ := startRefreshing(t, tt.config(time.Now()), nil)
				watchBoard(t, n)
				if got := obs.refreshCount(); got != map[bool]int{false: 0, true: 1}[tt.due] {
					t.Errorf("%d refreshes", got)
				}
			})
		})
	}
}

// A refresh that fails or leaves the cache unchanged reports it, and the
// next comes refreshEvery after it began.
func TestUsageRefreshFailing(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"claude fails", errors.New("claude -p /usage exited with status 1"), "claude -p /usage exited with status 1"},
		{"the cache stays as it was", nil, errNotRenewed.Error()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				now := time.Now()
				old := cachedUsage(now.Add(-time.Hour), now.Add(2*time.Hour), now.Add(2*time.Hour), 10, 20)
				n, obs, _ := startRefreshing(t, old, func(context.Context) error { return tt.err })
				watchBoard(t, n)
				if _, src := usageOf(t, n); src.RefreshError != tt.want || !src.RefreshedAt.Equal(time.Now()) {
					t.Errorf("source %+v", src)
				}
				time.Sleep(refreshEvery - freshFor - time.Second)
				poll(t, n)
				if got := obs.refreshCount(); got != 1 {
					t.Errorf("%d refreshes before %s passed", got, refreshEvery)
				}
				poll(t, n)
				if got := obs.refreshCount(); got != 2 {
					t.Errorf("%d refreshes once %s passed", got, refreshEvery)
				}
			})
		})
	}
}

// Stopping the node cuts a refresh short, and Run returns only once it
// has ended, so a stopped daemon leaves no claude running.
func TestUsageRefreshEndsWithTheNode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		path := filepath.Join(t.TempDir(), ".claude.json")
		writeConfig(t, path, cachedUsage(now.Add(-time.Hour), now.Add(time.Hour), now.Add(time.Hour), 1, 2))
		ended := make(chan struct{})
		obs := &fakeObserver{usageFile: path, refresh: func(ctx context.Context) error {
			<-ctx.Done()
			time.Sleep(time.Second) // the claude killed, and waited for
			close(ended)
			return ctx.Err()
		}}
		n := newNode(obs, Options{Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error)
		go func() { done <- n.Run(ctx) }()
		synctest.Wait()
		n.SetWatched(true)
		time.Sleep(freshFor)
		synctest.Wait()
		if obs.refreshCount() != 1 {
			t.Fatalf("%d refreshes", obs.refreshCount())
		}
		cancel()
		<-done
		select {
		case <-ended:
		default:
			t.Error("Run returned while the refresh it began still ran")
		}
	})
}

// A window reset since the last refresh makes one refresh due at once,
// however recent the last was, but only one, and not within a minute of
// Claude's last fetch, which Claude would answer from its cache.
func TestUsageRefreshAfterAReset(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		resets := now.Add(3 * time.Minute)
		var path string
		fetch := func(context.Context) error {
			writeConfig(t, path, cachedUsage(time.Now(), time.Now().Add(5*time.Hour), now.Add(80*time.Hour), 1, 30))
			return nil
		}
		var n *Node
		var obs *fakeObserver
		n, obs, path = startRefreshing(t, cachedUsage(now.Add(-11*time.Minute), resets, now.Add(80*time.Hour), 70, 30), fetch)
		watchBoard(t, n)
		if got := obs.refreshCount(); got != 1 {
			t.Fatalf("%d refreshes of an old cache", got)
		}
		// The refresh brought the same window back: Claude's API hadn't
		// moved on yet.
		writeConfig(t, path, cachedUsage(time.Now(), resets, now.Add(80*time.Hour), 70, 30))
		poll(t, n)
		time.Sleep(4 * time.Minute)
		poll(t, n)
		if got := obs.refreshCount(); got != 2 {
			t.Fatalf("%d refreshes once the 5-hour window reset", got)
		}
		if u := claudeUsage(t, n.Snapshot()); u.FiveHour == nil || u.FiveHour.UsedPercent != 1 {
			t.Errorf("after the refresh: %+v", u.FiveHour)
		}
		for range 3 {
			time.Sleep(time.Minute)
			poll(t, n)
		}
		if got := obs.refreshCount(); got != 2 {
			t.Errorf("%d refreshes after one for the reset", got)
		}
	})
}

// A reset within a minute of Claude's last fetch waits out that minute,
// since Claude answers /usage from its cache until then.
func TestUsageRefreshAfterAResetWaitsForClaude(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		n, obs, _ := startRefreshing(t, cachedUsage(now, now.Add(time.Second), now.Add(80*time.Hour), 70, 30), nil)
		time.Sleep(2 * time.Second)
		watchBoard(t, n)
		if got := obs.refreshCount(); got != 0 {
			t.Fatalf("%d refreshes within a minute of Claude's fetch", got)
		}
		time.Sleep(time.Minute)
		poll(t, n)
		if got := obs.refreshCount(); got != 1 {
			t.Errorf("%d refreshes a minute on", got)
		}
	})
}

// A deleted global config clears the numbers and reports why, where any
// other failed read keeps them. They are back once the file is, though it
// says what it did.
func TestUsageFileGone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		text := cachedUsage(now, now.Add(time.Hour), now.Add(time.Hour), 10, 20)
		n, path := startOnUsage(t, text)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		poll(t, n)
		u, src := usageOf(t, n)
		if u.FiveHour != nil || u.SevenDay != nil {
			t.Errorf("numbers of a file that is gone: %+v", u)
		}
		if src.Cache != "" || !src.FetchedAt.IsZero() || src.Error != "no such file or directory" {
			t.Errorf("source %+v", src)
		}
		writeConfig(t, path, text)
		poll(t, n)
		if u, src := usageOf(t, n); u.FiveHour == nil || u.FiveHour.UsedPercent != 10 || src.Cache != model.UsageCached || src.Error != "" {
			t.Errorf("once it is back: %+v, %+v", u.FiveHour, src)
		}
	})
}
