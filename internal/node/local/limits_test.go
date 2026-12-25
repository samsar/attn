package local

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
)

// reader is a harness whose usage lives in its own memory. file, "" for none,
// is the file it says holds it.
type reader struct {
	plugin

	file    string
	usageMu sync.Mutex
	usage   harness.Usage
	fresh   bool
	readErr error
}

func (*reader) ConfigDir() string { return "/Users/test/.plugin" }

func (r *reader) UsageFile() string { return r.file }

func (r *reader) ReadUsage() (harness.Usage, bool, error) {
	r.usageMu.Lock()
	defer r.usageMu.Unlock()
	if r.readErr != nil {
		r.fresh = true
		return harness.Usage{}, false, r.readErr
	}
	if !r.fresh {
		return harness.Usage{}, false, nil
	}
	r.fresh = false
	return r.usage, true, nil
}

func (r *reader) holds(u harness.Usage) {
	r.usageMu.Lock()
	defer r.usageMu.Unlock()
	r.usage, r.fresh = u, true
}

// fails has reads fail with err, none with nil.
func (r *reader) fails(err error) {
	r.usageMu.Lock()
	defer r.usageMu.Unlock()
	r.readErr = err
}

// fetcher is a reader that also fetches its usage, with fetch.
type fetcher struct {
	reader

	fetch     func(ctx context.Context) error
	refetches time.Duration
	fetches   []time.Time
}

func (f *fetcher) RefetchesAfter() time.Duration { return f.refetches }

func (f *fetcher) RefreshUsage(ctx context.Context) error {
	f.usageMu.Lock()
	f.fetches = append(f.fetches, time.Now())
	fetch := f.fetch
	f.usageMu.Unlock()
	return fetch(ctx)
}

func (f *fetcher) count() int {
	f.usageMu.Lock()
	defer f.usageMu.Unlock()
	return len(f.fetches)
}

// fetchedNow is usage fetched now, with one limit of windows.
func fetchedNow(windows ...model.LimitWindow) harness.Usage {
	return harness.Usage{State: model.UsageCached, FetchedAt: time.Now(), Limits: []model.UsageLimit{{ID: "main", ReportedAt: time.Now(), Windows: windows}}}
}

// pluginUsage is the second harness's account and where its usage is from.
func pluginUsage(t *testing.T, n *Node) (model.AccountUsage, model.UsageSource) {
	t.Helper()
	s := n.Snapshot()
	if len(s.Usage) != 2 || s.Usage[0].Harness != "claude" || s.Usage[1].Harness != pluginID {
		t.Fatalf("accounts %+v, want Claude's and then the plugin's", s.Usage)
	}
	return s.Usage[1], s.Health.Harness(pluginID).Usage
}

// Each metered harness has its own account in the snapshot, whether or not
// a file holds its usage, with its limits in its order.
func TestUsageOfTwoHarnesses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		path := filepath.Join(t.TempDir(), ".claude.json")
		writeConfig(t, path, cachedUsage(now, now.Add(time.Hour), now.Add(80*time.Hour), 12, 81))
		r := &reader{}
		n := startBeside(t, &fakeObserver{usageFile: path}, r, Options{})
		u, src := pluginUsage(t, n)
		if u.ConfigDir != "/Users/test/.plugin" || u.Limits == nil || len(u.Limits) != 0 || src != (model.UsageSource{}) {
			t.Errorf("before it has any usage: %+v, %+v", u, src)
		}

		// A window called as Claude's is, of the other harness's account.
		r.holds(harness.Usage{State: model.UsageCached, FetchedAt: now, Limits: []model.UsageLimit{
			{ID: "main", ReportedAt: now, Windows: []model.LimitWindow{{Slot: "five_hour", Minutes: 300, UsedPercent: new(50.0), ResetsAt: now.Add(time.Hour)}}},
			{ID: "extra", Name: "Extra models", ReportedAt: now, Windows: nil},
		}})
		poll(t, n)
		u, src = pluginUsage(t, n)
		if len(u.Limits) != 2 || u.Limits[0].ID != "main" || u.Limits[1].Name != "Extra models" || u.Limits[1].Windows == nil ||
			u.FiveHour == nil || u.FiveHour.UsedPercent != 50 || u.SevenDay != nil {
			t.Errorf("usage %+v", u)
		}
		if src.File != "" || src.Cache != model.UsageCached || !src.FetchedAt.Equal(now) {
			t.Errorf("source %+v", src)
		}
		if c := n.Snapshot().Usage[0]; c.FiveHour == nil || c.FiveHour.UsedPercent != 12 {
			t.Errorf("Claude's own five_hour window: %+v", c.FiveHour)
		}
	})
}

// What a harness writes is made fit to serve: names that can't draw on a
// terminal, a bounded number of limits and windows, windows shortest first
// and of unknown length last, no number that is no percentage, and no time
// JSON can't carry.
func TestUsageTidied(t *testing.T) {
	far := time.Date(58000, 1, 1, 0, 0, 0, 0, time.UTC)
	read := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	limits := tidyLimits([]model.UsageLimit{
		{ID: "a\x1b[31m", Name: "Models\n" + strings.Repeat("x", 100), ReportedAt: far, Windows: []model.LimitWindow{
			{Slot: "unknown"},
			{Slot: "week", Minutes: 10080, UsedPercent: new(104.5), ResetsAt: far},
			{Slot: "day", Minutes: 1440, UsedPercent: new(math.NaN())},
			{Slot: "negative", Minutes: -5, UsedPercent: new(-1.0)},
			{Slot: "one too many", Minutes: 1},
		}},
		{ID: "b", ReportedAt: read, Windows: []model.LimitWindow{
			{Slot: "second", Minutes: 300, UsedPercent: new(math.Inf(1)), ResetsAt: read},
			{Slot: "first", Minutes: 60, UsedPercent: new(0.0)},
			{Slot: "same length", Minutes: 300, UsedPercent: new(7.0)},
		}},
	})
	want := []model.UsageLimit{
		{ID: "a[31m", Name: "Models " + strings.Repeat("x", maxLimitNameRunes-len("Models ")-1) + "…", Windows: []model.LimitWindow{
			{Slot: "day", Minutes: 1440}, {Slot: "week", Minutes: 10080, UsedPercent: new(104.5)}, {Slot: "unknown"}, {Slot: "negative"},
		}},
		{ID: "b", ReportedAt: read, Windows: []model.LimitWindow{
			{Slot: "first", Minutes: 60, UsedPercent: new(0.0)}, {Slot: "second", Minutes: 300, ResetsAt: read}, {Slot: "same length", Minutes: 300, UsedPercent: new(7.0)},
		}},
	}
	if !reflect.DeepEqual(limits, want) {
		t.Errorf("got  %+v\nwant %+v", limits, want)
	}
	if _, err := json.Marshal(limits); err != nil {
		t.Error(err)
	}
	many := make([]model.UsageLimit, maxLimits+1)
	many[maxLimits-1].ID = "the last kept"
	if got := tidyLimits(many); len(got) != maxLimits || got[maxLimits-1].ID != "the last kept" {
		t.Errorf("%d limits kept, want the first %d", len(got), maxLimits)
	}
}

// Two harnesses fetch at once, each its own turn. One that fails keeps its
// last reading and says why in its own health alone, and in the log once.
func TestUsageRefreshPerHarness(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		path := filepath.Join(t.TempDir(), ".claude.json")
		writeConfig(t, path, cachedUsage(now.Add(-time.Hour), now.Add(time.Hour), now.Add(80*time.Hour), 12, 81))
		obs := &fakeObserver{usageFile: path, refresh: func(context.Context) error {
			time.Sleep(10 * time.Second)
			writeConfig(t, path, cachedUsage(time.Now(), now.Add(time.Hour), now.Add(80*time.Hour), 13, 81))
			return nil
		}}
		f := &fetcher{}
		f.holds(fetchedNow(model.LimitWindow{Slot: "primary", UsedPercent: new(40.0)}))
		f.usage.FetchedAt = now.Add(-time.Hour)
		f.fetch = func(context.Context) error {
			time.Sleep(10 * time.Second)
			return errors.New("offline\nand more")
		}
		var logs bytes.Buffer
		n := startBeside(t, obs, f, Options{Log: slog.New(slog.NewTextHandler(&logs, nil))})
		watchBoard(t, n)
		if obs.refreshCount() != 1 || f.count() != 1 {
			t.Fatalf("%d fetches of Claude's and %d of the plugin's at once, want 1 of each", obs.refreshCount(), f.count())
		}
		poll(t, n)
		if obs.refreshCount() != 1 || f.count() != 1 {
			t.Fatalf("while they run: %d and %d fetches", obs.refreshCount(), f.count())
		}
		time.Sleep(10 * time.Second)
		synctest.Wait()

		u, src := pluginUsage(t, n)
		if src.RefreshError != "offline" || !src.RefreshedAt.Equal(now.Add(freshFor+10*time.Second)) || src.Error != "" {
			t.Errorf("the plugin's source %+v", src)
		}
		if w := u.Limits[0].Windows[0]; w.UsedPercent == nil || *w.UsedPercent != 40 || !u.Limits[0].ReportedAt.Equal(now) {
			t.Errorf("after a failed fetch: %+v, want the last reading and its time", u.Limits)
		}
		s := n.Snapshot()
		if c := s.Health.Harness("claude").Usage; c.RefreshError != "" || c.RefreshedAt.IsZero() || s.Usage[0].FiveHour.UsedPercent != 13 {
			t.Errorf("Claude's: %+v, %+v", c, s.Usage[0].FiveHour)
		}
		time.Sleep(2 * refreshEvery)
		if f.count() < 2 {
			t.Fatalf("%d fetches of the plugin's", f.count())
		}
		if got := strings.Count(logs.String(), "level=WARN"); got != 1 || !strings.Contains(logs.String(), "harness="+pluginID) {
			t.Errorf("%d warnings, want one naming the plugin:\n%s", got, logs.String())
		}
	})
}

// A fetch that never ends, even canceled, is given up on and said to have
// failed, so its harness fetches again when next due, the other harness
// never waits for it, and neither does the node as it stops.
func TestUsageRefreshNeverEnding(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		path := filepath.Join(t.TempDir(), ".claude.json")
		writeConfig(t, path, cachedUsage(now, now.Add(time.Hour), now.Add(80*time.Hour), 12, 81))
		release := make(chan struct{})
		t.Cleanup(func() { close(release) }) // runs last, once the node has stopped
		f := &fetcher{fetch: func(context.Context) error {
			<-release
			return nil
		}}
		f.holds(harness.Usage{State: model.UsageNotCached})
		obs := &fakeObserver{usageFile: path}
		n := startBeside(t, obs, f, Options{})
		watchBoard(t, n)
		time.Sleep(refreshTimeout + refreshGrace - time.Second)
		if _, src := pluginUsage(t, n); f.count() != 1 || !src.RefreshedAt.IsZero() {
			t.Fatalf("%d fetches, source %+v while it may still end", f.count(), src)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if _, src := pluginUsage(t, n); src.RefreshError != "the fetch is still running after 1m0s" {
			t.Errorf("source %+v", src)
		}
		time.Sleep(refreshEvery)
		poll(t, n)
		if f.count() != 2 || obs.refreshCount() != 1 {
			t.Errorf("%d fetches of the plugin's and %d of Claude's, want its second and Claude's first", f.count(), obs.refreshCount())
		}
	})
}

// A window that doesn't say when it resets is no reason to fetch, however
// old the harness's window is: only age is.
func TestNoRefreshForAWindowWithoutAReset(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fetcher{file: "usage.json", fetch: func(context.Context) error { return errors.New("unwanted") }}
		// The reading is older than its window, so its number is over as well.
		f.holds(fetchedNow(model.LimitWindow{Slot: "primary", Minutes: 1, UsedPercent: new(40.0)}, model.LimitWindow{Slot: "secondary"}))
		n := startBeside(t, &fakeObserver{}, f, Options{})
		watchBoard(t, n)
		for range 4 {
			time.Sleep(2 * time.Minute)
			poll(t, n)
		}
		if u, _ := pluginUsage(t, n); u.Limits[0].Windows[0].UsedPercent != nil {
			t.Errorf("a number older than its window is long: %+v", u.Limits[0].Windows[0])
		}
		if f.count() != 0 {
			t.Errorf("%d fetches within %s", f.count(), refreshEvery)
		}
		time.Sleep(2 * time.Minute)
		poll(t, n)
		if f.count() != 1 {
			t.Errorf("%d fetches once the reading was %s old, want 1", f.count(), refreshEvery)
		}
	})
}

// A failed read keeps the last reading of a harness that holds no numbers
// too: what it says of the account, its time, and so when a fetch is due.
func TestUsageReadFailingWithoutLimits(t *testing.T) {
	for _, state := range []model.UsageCacheState{model.UsageCached, model.UsageNotCached, model.UsageNoAccount, model.UsageOtherAccount} {
		synctest.Test(t, func(t *testing.T) {
			f := &fetcher{fetch: func(context.Context) error { return errors.New("offline") }}
			held := harness.Usage{State: state, FetchedAt: time.Now()}
			f.holds(held)
			n := startBeside(t, &fakeObserver{}, f, Options{})
			f.fails(errors.New("busy"))
			poll(t, n)
			if _, src := pluginUsage(t, n); src.Cache != state || !src.FetchedAt.Equal(held.FetchedAt) || src.Error != "busy" {
				t.Errorf("%s: after a failed read: %+v", state, src)
			}
			n.SetWatched(true)
			time.Sleep(refreshEvery + freshFor)
			poll(t, n)
			if f.count() == 0 {
				t.Errorf("%s: no fetch in %s of failing reads", state, refreshEvery)
			}
			f.fails(nil)
			poll(t, n)
			if _, src := pluginUsage(t, n); src.Cache != state || src.Error != "" {
				t.Errorf("%s: once it reads again: %+v", state, src)
			}
		})
	}
}

// With nothing read yet, or no account signed in, a harness that learns
// better only by fetching is asked as its usage ages, and that it has no
// account is an answer, no failure. One whose file will show it is left alone.
func TestRefreshWithoutAFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), ".claude.json")
		writeConfig(t, path, `{"numStartups": 3}`)
		obs := &fakeObserver{usageFile: path}
		f := &fetcher{}
		f.fetch = func(context.Context) error {
			if f.count() == 1 {
				f.holds(harness.Usage{State: model.UsageNoAccount})
			} else {
				f.holds(fetchedNow(model.LimitWindow{Slot: "primary", UsedPercent: new(4.0)}))
			}
			return nil
		}
		n := startBeside(t, obs, f, Options{})
		if _, src := pluginUsage(t, n); f.count() != 0 || src != (model.UsageSource{}) {
			t.Fatalf("with no board open: %d fetches, source %+v", f.count(), src)
		}
		watchBoard(t, n)
		if _, src := pluginUsage(t, n); f.count() != 1 || src.Cache != model.UsageNoAccount || src.RefreshedAt.IsZero() || src.RefreshError != "" {
			t.Fatalf("%d fetches, source %+v", f.count(), src)
		}
		time.Sleep(refreshEvery / 2)
		poll(t, n)
		if f.count() != 1 {
			t.Errorf("%d fetches within %s", f.count(), refreshEvery)
		}
		time.Sleep(refreshEvery / 2)
		poll(t, n)
		if u, src := pluginUsage(t, n); f.count() != 2 || src.Cache != model.UsageCached || len(u.Limits) != 1 {
			t.Errorf("once signed in: %d fetches, source %+v, usage %+v", f.count(), src, u)
		}
		if got := obs.refreshCount(); got != 0 {
			t.Errorf("%d fetches of Claude's, which has no account either", got)
		}
	})
}

// Numbers that no one file holds may be of one limit alone, so however new they
// are, all are fetched every refreshEvery, while a board is open.
func TestRefreshBesideNewNumbers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := func() harness.Usage { return fetchedNow(model.LimitWindow{Slot: "primary", UsedPercent: new(4.0)}) }
		f := &fetcher{refetches: refreshEvery}
		f.fetch = func(context.Context) error {
			f.holds(now())
			return nil
		}
		f.holds(now())
		n := startBeside(t, &fakeObserver{}, f, Options{})
		uses := func(length time.Duration) {
			for range length / time.Minute {
				time.Sleep(time.Minute)
				f.holds(now())
				poll(t, n)
			}
		}
		uses(3 * refreshEvery)
		if f.count() != 0 {
			t.Fatalf("%d fetches with no board open", f.count())
		}
		watchBoard(t, n)
		uses(3*refreshEvery - 5*time.Minute)
		if f.count() != 3 {
			t.Fatalf("%d fetches, want one at once and one each %s", f.count(), refreshEvery)
		}
		for i := 1; i < len(f.fetches); i++ {
			if gap := f.fetches[i].Sub(f.fetches[i-1]); gap < refreshEvery || gap > refreshEvery+time.Minute {
				t.Errorf("%s between two fetches, want %s", gap, refreshEvery)
			}
		}
	})
}

// A refresh that tried no fetch is none: what the last one said stays, with its
// time, and the harness is asked again at the next look, not at once.
func TestRefreshThatTriedNoFetch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var tried atomic.Int32
		var answer atomic.Pointer[error]
		answers := func(err error) { answer.Store(&err) }
		answers(harness.ErrNotFetched)
		f := &fetcher{fetch: func(context.Context) error {
			err := *answer.Load()
			if !errors.Is(err, harness.ErrNotFetched) {
				tried.Add(1)
			}
			return err
		}}
		f.holds(harness.Usage{State: model.UsageNoAccount})
		var logs bytes.Buffer
		n := startBeside(t, &fakeObserver{}, f, Options{Log: slog.New(slog.NewTextHandler(&logs, nil))})
		watchBoard(t, n)
		time.Sleep(time.Minute)
		synctest.Wait()
		if _, src := pluginUsage(t, n); !src.RefreshedAt.IsZero() || src.RefreshError != "" {
			t.Errorf("before a sign-in: %+v", src)
		}
		if got := f.count(); got < 2 || got > 60 {
			t.Errorf("asked %d times in a minute, want once each look", got)
		}

		f.holds(harness.Usage{State: model.UsageNotCached})
		answers(errors.New("offline"))
		poll(t, n)
		_, failed := pluginUsage(t, n)
		if tried.Load() != 1 || failed.RefreshError != "offline" || failed.RefreshedAt.IsZero() {
			t.Fatalf("at the look after a sign-in: %d fetches, %+v", tried.Load(), failed)
		}

		answers(fmt.Errorf("too soon: %w", harness.ErrNotFetched))
		time.Sleep(refreshEvery + time.Minute)
		poll(t, n)
		if _, src := pluginUsage(t, n); src != failed {
			t.Errorf("once it tried no fetch: %+v, want as before: %+v", src, failed)
		}
		answers(errors.New("offline"))
		poll(t, n)
		if _, src := pluginUsage(t, n); tried.Load() != 2 || !src.RefreshedAt.After(failed.RefreshedAt) {
			t.Errorf("once it fetches again: %d fetches, %+v", tried.Load(), src)
		}
		if got := strings.Count(logs.String(), "usage failed\" harness="+pluginID); got != 1 || strings.Contains(logs.String(), "works again") {
			t.Errorf("%d warnings of one failure that goes on:\n%s", got, logs.String())
		}
	})
}

// A harness whose every reading says its window resets a moment later is
// fetched no more often than resetEvery, whenever it dates its readings.
func TestRefreshForResetsAtEveryFetch(t *testing.T) {
	for _, age := range []time.Duration{0, 2 * time.Minute} {
		synctest.Test(t, func(t *testing.T) {
			f := &fetcher{}
			reading := func() harness.Usage {
				u := fetchedNow(model.LimitWindow{Slot: "primary", Minutes: 300, UsedPercent: new(0.0), ResetsAt: time.Now().Add(time.Second)})
				u.FetchedAt = u.FetchedAt.Add(-age)
				return u
			}
			f.fetch = func(context.Context) error {
				f.holds(reading())
				return nil
			}
			f.holds(reading())
			n := startBeside(t, &fakeObserver{}, f, Options{})
			n.SetWatched(true)
			time.Sleep(5 * resetEvery)
			synctest.Wait()
			if got := f.count(); got < 4 || got > 6 {
				t.Errorf("readings dated %s back: %d fetches in %s, want one each %s", age, got, 5*resetEvery, resetEvery)
			}
		})
	}
}

func TestRefreshDueByReset(t *testing.T) {
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name    string
		resets  time.Time
		started time.Time
		running bool
		// refetches is when the harness fetches anew; its usage is 3 minutes old.
		refetches time.Duration
		due       bool
	}{
		{"no reset time", time.Time{}, time.Time{}, false, 0, false},
		{"yet to reset", now.Add(time.Second), time.Time{}, false, 0, false},
		{"reset", now, time.Time{}, false, 0, true},
		{"reset since the last refresh", now.Add(-time.Minute), now.Add(-2 * time.Minute), false, 0, true},
		{"reset since a refresh still running", now.Add(-time.Minute), now.Add(-2 * time.Minute), true, 0, false},
		{"reset within a minute of the last refresh", now, now.Add(-resetEvery + time.Second), false, 0, false},
		{"reset a minute after the last refresh", now, now.Add(-resetEvery), false, 0, true},
		{"reset before the last refresh", now.Add(-2 * time.Minute), now.Add(-time.Minute), false, 0, false},
		{"reset, the harness still answering from its record", now, time.Time{}, false, 4 * time.Minute, false},
		{"reset, the harness past that", now, time.Time{}, false, 3 * time.Minute, true},
	} {
		m := &meter{refreshes: &fetcher{refetches: tt.refetches}, source: model.UsageSource{File: "usage.json"}, refreshStarted: tt.started, usage: harness.Usage{
			State: model.UsageCached, FetchedAt: now.Add(-3 * time.Minute),
			Limits: []model.UsageLimit{{Windows: []model.LimitWindow{{Slot: "a"}}}, {Windows: []model.LimitWindow{{Slot: "b", Minutes: 300, ResetsAt: tt.resets}}}},
		}}
		if tt.running {
			m.refreshing = &refresh{}
		}
		if got := m.refreshDue(now); got != tt.due {
			t.Errorf("%s: due %v, want %v", tt.name, got, tt.due)
		}
	}
}

// A harness that only reads its usage is never asked to fetch, and one a
// host's node serves isn't either.
func TestNoRefreshWithoutAFetch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &reader{}
		r.holds(harness.Usage{State: model.UsageNotCached})
		n := startBeside(t, &fakeObserver{}, r, Options{})
		watchBoard(t, n)
		time.Sleep(2 * refreshEvery)
		if _, src := pluginUsage(t, n); src.Cache != model.UsageNotCached || !src.RefreshedAt.IsZero() {
			t.Errorf("source %+v", src)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		f := &fetcher{fetch: func(context.Context) error { return nil }}
		f.holds(harness.Usage{State: model.UsageNotCached})
		obs := &fakeObserver{auths: []harness.Auth{{SignedIn: true}}}
		n := startBeside(t, obs, f, Options{Served: &Served{LoginEnv: func(context.Context) ([]string, error) { return nil, nil }}})
		watchBoard(t, n)
		time.Sleep(2 * refreshEvery)
		if f.count() != 0 {
			t.Errorf("%d fetches on a host", f.count())
		}
	})
}

var (
	_ harness.Metered   = (*reader)(nil)
	_ harness.Refreshes = (*fetcher)(nil)
	_ harness.Homed     = (*fetcher)(nil)
)
