package local

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
)

// spacer is a fetcher that spaces its fetches by itself: those of yours are in
// asked too.
type spacer struct {
	fetcher

	asked int
}

func (s *spacer) RefreshUsageNow(ctx context.Context) error {
	s.usageMu.Lock()
	s.asked++
	s.usageMu.Unlock()
	return s.RefreshUsage(ctx)
}

func (s *spacer) askedCount() int {
	s.usageMu.Lock()
	defer s.usageMu.Unlock()
	return s.asked
}

// brings has a fetch take a while and then end with err, bringing numbers for
// none.
func (s *spacer) brings(took time.Duration, err error) {
	s.usageMu.Lock()
	defer s.usageMu.Unlock()
	s.fetch = func(context.Context) error {
		time.Sleep(took)
		if err == nil {
			s.holds(fetchedNow(model.LimitWindow{Slot: "week", Minutes: 10080, UsedPercent: new(12.0)}))
		}
		return err
	}
}

// wantFetches checks what a refresh at your word came to, of Claude, whose
// fetch brings nothing new here, and of the plugin.
func wantFetches(t *testing.T, when string, got []model.UsageFetch, plugin model.UsageFetch) {
	t.Helper()
	plugin.Harness = pluginID
	if want := []model.UsageFetch{{Harness: "claude", Error: errNotRenewed.Error()}, plugin}; !reflect.DeepEqual(got, want) {
		t.Errorf("%s: %+v, want %+v", when, got, want)
	}
}

// At your word each harness fetches its usage at once, with no board open and
// however soon after the last time, and what came of it is known as it ends.
func TestRefreshUsageAtYourWord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &spacer{}
		s.brings(3*time.Second, nil)
		s.holds(harness.Usage{State: model.UsageNotCached})
		n := startBeside(t, &fakeObserver{}, s, Options{})
		began := time.Now()
		for i := range 2 {
			wantFetches(t, "it worked", n.RefreshUsage(t.Context()), model.UsageFetch{Fetched: true})
			if s.count() != i+1 || s.askedCount() != i+1 {
				t.Errorf("fetched %d times, %d of them yours", s.count(), s.askedCount())
			}
		}
		if took := time.Since(began); took < 6*time.Second || took > 7*time.Second {
			t.Errorf("two took %v", took)
		}
		if u, src := pluginUsage(t, n); len(u.Limits) != 1 || src.Cache != model.UsageCached || src.RefreshError != "" {
			t.Errorf("usage %+v, %+v", u, src)
		}

		s.brings(0, errors.New("no answer\nmore of it"))
		wantFetches(t, "it failed", n.RefreshUsage(t.Context()), model.UsageFetch{Error: "no answer"})
		if u, src := pluginUsage(t, n); len(u.Limits) != 1 || src.RefreshError != "no answer" {
			t.Errorf("usage %+v, %+v", u, src)
		}
		s.brings(0, harness.ErrNotFetched)
		wantFetches(t, "nothing to fetch", n.RefreshUsage(t.Context()), model.UsageFetch{})
		if s.count() != 4 {
			t.Errorf("fetched %d times", s.count())
		}
	})
}

// A harness is never asked twice at a time: whoever comes second waits for the
// answer the first gets, be the first the node itself.
func TestRefreshUsageOnceAtATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &spacer{}
		s.brings(10*time.Second, nil)
		n := startBeside(t, &fakeObserver{}, s, Options{})
		answers := make(chan []model.UsageFetch, 2)
		for range 2 {
			go func() { answers <- n.RefreshUsage(t.Context()) }()
			time.Sleep(4 * time.Second)
		}
		for range 2 {
			wantFetches(t, "two of yours", <-answers, model.UsageFetch{Fetched: true})
		}
		if s.count() != 1 {
			t.Errorf("fetched %d times for two", s.count())
		}

		time.Sleep(refreshEvery)
		watchBoard(t, n)
		time.Sleep(time.Second)
		if s.count() != 2 || s.askedCount() != 1 {
			t.Fatalf("fetched %d times, %d of them yours; want the node's own running", s.count(), s.askedCount())
		}
		wantFetches(t, "with the node's own", n.RefreshUsage(t.Context()), model.UsageFetch{Fetched: true})
		if s.count() != 2 {
			t.Errorf("fetched %d times", s.count())
		}
	})
}

// One of the node's own that asked nothing after all doesn't answer you.
func TestRefreshUsageAfterOneThatAskedNothing(t *testing.T) {
	for _, unasked := range []error{harness.ErrNotFetched, harness.UnaskedError{Why: errors.New("it stopped asking")}} {
		synctest.Test(t, func(t *testing.T) {
			s := &spacer{}
			s.fetch = func(context.Context) error {
				if s.askedCount() == 0 {
					time.Sleep(5 * time.Second)
					return unasked
				}
				s.holds(fetchedNow())
				return nil
			}
			n := startBeside(t, &fakeObserver{}, s, Options{})
			watchBoard(t, n)
			time.Sleep(time.Second)
			if s.count() != 1 {
				t.Fatalf("fetched %d times; want the node's own running", s.count())
			}
			wantFetches(t, unasked.Error(), n.RefreshUsage(t.Context()), model.UsageFetch{Fetched: true})
			if s.askedCount() != 1 {
				t.Errorf("%d of yours", s.askedCount())
			}
		})
	}
}

// A harness that was asked a moment ago says so, with what came of that, and the
// node's record of its last refresh stays.
func TestRefreshUsageTooSoon(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &spacer{}
		s.brings(0, errors.New("no answer"))
		n := startBeside(t, &fakeObserver{}, s, Options{})
		wantFetches(t, "it failed", n.RefreshUsage(t.Context()), model.UsageFetch{Error: "no answer"})
		_, before := pluginUsage(t, n)
		time.Sleep(time.Minute)
		s.brings(0, harness.TooSoonError{Err: errors.New("no answer")})
		wantFetches(t, "after a failure", n.RefreshUsage(t.Context()), model.UsageFetch{TooSoon: true, Error: "no answer"})
		s.brings(0, harness.TooSoonError{})
		wantFetches(t, "after an answer", n.RefreshUsage(t.Context()), model.UsageFetch{TooSoon: true})
		if _, src := pluginUsage(t, n); src != before {
			t.Errorf("source %+v, want %+v", src, before)
		}
	})
}

// notYet is why a harness can't be asked yet.
type notYet struct{}

func (notYet) Error() string { return "it is starting" }

func (notYet) Is(err error) bool { return err == harness.ErrNotFetched }

// A harness that can't be asked yet, and says why, says so to you alone: that puts off
// no fetch of the node's own, which is made at its next look. One with nothing to say
// is as ever.
func TestRefreshUsageNotYet(t *testing.T) {
	for _, tt := range []struct {
		err  error
		says string
	}{
		{harness.UnaskedError{Why: notYet{}}, "it is starting"},
		{harness.ErrNotFetched, ""},
	} {
		synctest.Test(t, func(t *testing.T) {
			s := &spacer{}
			s.brings(0, tt.err)
			s.holds(harness.Usage{State: model.UsageNotCached})
			n := startBeside(t, &fakeObserver{}, s, Options{})
			watchBoard(t, n)
			time.Sleep(time.Second)
			wantFetches(t, "not yet", n.RefreshUsage(t.Context()), model.UsageFetch{Error: tt.says})
			if _, src := pluginUsage(t, n); src.RefreshError != "" || !src.RefreshedAt.IsZero() {
				t.Errorf("it counts as a refresh: %+v", src)
			}
			s.brings(0, nil)
			time.Sleep(5 * time.Second)
			if u, _ := pluginUsage(t, n); len(u.Limits) != 1 {
				t.Errorf("soon after it can be: %+v", u)
			}
		})
	}
}

// Leaving before the answer ends the wait alone, and a harness that only reads
// its usage has no part in it.
func TestRefreshUsageLeftBehind(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &spacer{}
		s.brings(10*time.Second, nil)
		n := startBeside(t, &fakeObserver{}, s, Options{})
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		wantFetches(t, "left", n.RefreshUsage(ctx), model.UsageFetch{Error: context.DeadlineExceeded.Error()})
		time.Sleep(10 * time.Second)
		if u, _ := pluginUsage(t, n); s.count() != 1 || len(u.Limits) != 1 {
			t.Errorf("fetched %d times, %+v", s.count(), u)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		n := startBeside(t, &fakeObserver{}, &reader{}, Options{})
		if got := n.RefreshUsage(t.Context()); len(got) != 1 || got[0].Harness != "claude" {
			t.Errorf("fetches %+v", got)
		}
	})
}
