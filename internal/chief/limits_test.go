package chief

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/awake/awaketest"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

// choosingHarness is a harness beside errandHarness's Claude that names no
// model before a run has chosen one, and says since when its account is signed
// in.
type choosingHarness struct {
	*errandHarness
	signedIn atomic.Pointer[time.Time]
	setUps   atomic.Int64
}

func (h *choosingHarness) SetUp() string { return strconv.FormatInt(h.setUps.Load(), 10) }

func (*choosingHarness) ID() string                            { return "codex" }
func (*choosingHarness) Name() string                          { return "Codex" }
func (*choosingHarness) ErrandModel(harness.ErrandSize) string { return "" }

func (h *choosingHarness) SignedInSince() time.Time {
	if at := h.signedIn.Load(); at != nil {
		return *at
	}
	return time.Time{}
}

// startOnTwo starts a runner whose desk runs on the harness on names: claude or
// codex.
func startOnTwo(t *testing.T, agents *fakeAgents, claude *errandHarness, codex *choosingHarness, on *atomic.Value) *Errands {
	t.Helper()
	return startSetting(t, agents, claude, codex, func() model.ChiefSetting {
		return model.ChiefSetting{Harness: on.Load().(string), Errands: model.ErrandKinds{Cards: true}}
	})
}

// startSetting is startOnTwo with the chief's whole setting.
func startSetting(t *testing.T, agents *fakeAgents, claude *errandHarness, codex *choosingHarness, setting func() model.ChiefSetting) *Errands {
	t.Helper()
	d := New(Options{
		Home: homeIn(t), Attn: "/opt/attn/bin/attn",
		Harness: func(id string) (harness.Harness, bool) {
			switch id {
			case "claude":
				return claude, true
			case "codex":
				return codex, true
			}
			return nil, false
		},
		Setting: setting,
	})
	e := NewErrands(ErrandsOptions{Desk: d, Agents: agents, Log: slog.New(slog.DiscardHandler)})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	// Its first look is over: agents set later are seen at the next, up to a
	// minute on.
	synctest.Wait()
	return e
}

// An errand that runs into its account's usage limit pauses that harness's
// errands, saying until when, and no other's; its own agent's runs once the
// limit resets, though nothing new came.
func TestErrandsWaitForALimit(t *testing.T) {
	const year = 365 * 24 * time.Hour
	for _, tt := range []struct {
		name string
		// resets is how long after the errand the limit does, as Codex says, 0
		// where it doesn't.
		resets time.Duration
		// waits is how long the errands do.
		waits time.Duration
		// until and again: the words say when it resets, and when attn tries
		// again.
		until, again bool
	}{
		{"until it resets", 3 * time.Hour, 3 * time.Hour, true, false},
		{"an hour where nothing says", 0, time.Hour, false, true},
		{"ten minutes at least", time.Second, 10 * time.Minute, true, true},
		{"six hours at most", 7 * 24 * time.Hour, 6 * time.Hour, true, true},
		{"a reset a year off is misread", year, time.Hour, false, true},
		{"and so is one that has passed", -time.Hour, time.Hour, false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				agents, claude, codex := newFakeAgents(), newErrandHarness(), &choosingHarness{errandHarness: newErrandHarness()}
				codex.answer = func(n int) (harness.ErrandResult, error) {
					if n > 1 {
						r := answered(errandAnswer)
						r.Model = "gpt-6-luna"
						return r, nil
					}
					r := harness.ErrandResult{Model: "gpt-6-luna", TokensIn: 12, Limited: true}
					if tt.resets != 0 {
						r.Resets = time.Now().Add(tt.resets)
					}
					return r, errors.New("Codex's usage limit is reached")
				}
				agents.set(agent("a-1", model.ActivityNeedsYou, 1))
				var on atomic.Value
				on.Store("codex")
				r := startOnTwo(t, agents, claude, codex, &on)
				look := func(d time.Duration) {
					time.Sleep(d)
					r.Kick()
					synctest.Wait()
				}
				look(errandQuiet)
				ran := time.Now()
				e := agents.only(t)
				if e.State != model.ErrandFailed || e.Detail != "Codex's usage limit is reached" || e.Model != "gpt-6-luna" || e.TokensIn != 12 {
					t.Fatalf("the errand that ran into it: %+v", e)
				}
				want := "Codex's usage limit is reached"
				if tt.until {
					want += ", until " + model.FormatUntil(ran.Add(tt.resets), ran)
				}
				if tt.again {
					want += "; attn tries again at " + model.FormatUntil(ran.Add(tt.waits), ran)
				}
				if got := r.Paused(); got != want {
					t.Errorf("paused %q, want %q", got, want)
				}
				if got := r.ShiftWaits(); !strings.HasSuffix(got, want) {
					t.Errorf("a shift change waits for %q, want %q", got, want)
				}

				// Claude's run meanwhile.
				on.Store("claude")
				look(time.Second)
				if claude.ran() != 1 || r.Paused() != "" {
					t.Errorf("%d of Claude's errands ran, want 1; paused %q", claude.ran(), r.Paused())
				}

				on.Store("codex")
				agents.set(agent("a-2", model.ActivityNeedsYou, 1))
				look(tt.waits - 2*time.Second)
				if codex.ran() != 1 || r.Paused() != want {
					t.Errorf("before it resets: %d of Codex's ran, paused %q", codex.ran(), r.Paused())
				}
				look(errandQuiet)
				if codex.ran() != 2 || r.Paused() != "" {
					t.Errorf("once it reset: %d of Codex's ran, paused %q", codex.ran(), r.Paused())
				}
			})
		})
	}
}

// The limits that hold the errands are those of the harness they run on.
func TestErrandsGoByTheirHarnesssLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents, claude, codex := newFakeAgents(), newErrandHarness(), &choosingHarness{errandHarness: newErrandHarness()}
		agents.usage = model.Usage{Accounts: []model.AccountUsage{
			{Harness: "claude", Limits: limits(99, 0)}, {Harness: "codex", Limits: limits(10, 0)},
		}}
		agents.set(agent("a-1", model.ActivityNeedsYou, 1))
		var on atomic.Value
		on.Store("claude")
		r := startOnTwo(t, agents, claude, codex, &on)
		time.Sleep(errandQuiet)
		r.Kick()
		synctest.Wait()
		if claude.ran() != 0 || r.Paused() != "5h at 99%" {
			t.Errorf("on Claude: %d ran, paused %q", claude.ran(), r.Paused())
		}
		on.Store("codex")
		r.Kick()
		synctest.Wait()
		if codex.ran() != 1 || r.Paused() != "" {
			t.Errorf("on Codex: %d ran, paused %q", codex.ran(), r.Paused())
		}
	})
}

// The wait is the wall clock's: a Mac that slept through it doesn't wait again,
// and a clock set back doesn't make it longer.
func TestALimitsWaitIsTheClocks(t *testing.T) {
	for _, tt := range []struct {
		name string
		then func(now time.Time) time.Time
		over bool
	}{
		{"an hour less a second on", func(now time.Time) time.Time { return now.Add(limitWait - time.Second) }, false},
		{"an hour on", func(now time.Time) time.Time { return now.Add(limitWait) }, true},
		{"slept through most of it", func(now time.Time) time.Time { return awaketest.Slept(now, limitWait-time.Second) }, false},
		{"slept through it", func(now time.Time) time.Time { return awaketest.Slept(now, limitWait) }, true},
		{"the clock set back", func(now time.Time) time.Time { return now.Round(0).Add(-time.Second) }, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			now := time.Now()
			codex := &choosingHarness{errandHarness: newErrandHarness()}
			e := NewErrands(ErrandsOptions{
				Desk: New(Options{Harness: func(string) (harness.Harness, bool) { return codex, true }}), Agents: newFakeAgents(),
				Now: func() time.Time { return now }, Log: slog.New(slog.DiscardHandler),
			})
			e.note(codex, harness.ErrandResult{Limited: true}, now, "the limit is reached")
			if !e.heldNow(codex) {
				t.Fatal("the limit doesn't hold as it is found")
			}
			now = tt.then(now)
			if got := e.heldNow(codex); got == tt.over {
				t.Errorf("the limit holds: %v, want %v", got, !tt.over)
			}
		})
	}
}

// Once the wait is over one errand tries alone, and the others go on once one
// has answered; signing in to another account ends the wait at once.
func TestOneErrandTriesAfterALimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents, codex := newFakeAgents(), &choosingHarness{errandHarness: newErrandHarness()}
		var limited atomic.Bool
		limited.Store(true)
		codex.answer = func(int) (harness.ErrandResult, error) {
			time.Sleep(time.Minute)
			if limited.Load() {
				return harness.ErrandResult{Limited: true, Resets: time.Now().Add(7 * 24 * time.Hour)}, errors.New("the limit is reached")
			}
			return answered(errandAnswer), nil
		}
		var on atomic.Value
		on.Store("codex")
		agents.set(agent("a-1", model.ActivityNeedsYou, 1))
		r := startOnTwo(t, agents, newErrandHarness(), codex, &on)
		look := func(d time.Duration, want int, when string) {
			t.Helper()
			time.Sleep(d)
			r.Kick()
			synctest.Wait()
			if got := codex.ran(); got != want {
				t.Fatalf("%s: %d errands ran, want %d", when, got, want)
			}
		}
		look(errandQuiet, 1, "at first")
		before := time.Now()
		codex.signedIn.Store(&before)
		look(2*time.Minute, 1, "at the limit, signed in before it")
		agents.set(agent("a-1", model.ActivityNeedsYou, 1), agent("a-2", model.ActivityNeedsYou, 1), agent("a-3", model.ActivityNeedsYou, 1))
		look(errandEvery, 1, "more due")

		since := time.Now()
		codex.signedIn.Store(&since)
		look(time.Second, 2, "signed in to another")
		look(2*time.Minute, 2, "at its limit too")
		limited.Store(false)
		look(limitWaitMost-30*time.Second, 3, "six hours later")
		look(time.Minute+time.Second, 5, "once it answered")
	})
}

// refusedOf is an errand refused for how its harness is set up, its packet sent
// or not.
func refusedOf(sent bool) (harness.ErrandResult, error) {
	return harness.ErrandResult{Refused: true, Unsent: !sent}, errors.New("codex is signed out: codex login signs in")
}

// An errand refused for how its harness is set up or signed in has the others
// wait, saying why, and counts for nothing where no packet was sent. One tries
// again alone, each time later, and its agent's runs once one can, with nothing
// new.
func TestErrandsWaitOnceRefused(t *testing.T) {
	for _, sent := range []bool{false, true} {
		t.Run(fmt.Sprintf("sent %v", sent), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const why = "codex is signed out: codex login signs in"
				agents, codex := newFakeAgents(), &choosingHarness{errandHarness: newErrandHarness()}
				var in atomic.Bool
				codex.answer = func(int) (harness.ErrandResult, error) {
					if in.Load() {
						return answered(errandAnswer), nil
					}
					return refusedOf(sent)
				}
				var on atomic.Value
				on.Store("codex")
				agents.set(agent("a-1", model.ActivityNeedsYou, 1))
				r := startOnTwo(t, agents, newErrandHarness(), codex, &on)
				look := func(d time.Duration, want int, when string) {
					t.Helper()
					time.Sleep(d)
					r.Kick()
					synctest.Wait()
					if got := codex.ran(); got != want {
						t.Fatalf("%s: %d errands ran, want %d", when, got, want)
					}
				}
				look(errandQuiet, 1, "at first")
				ran := time.Now()
				counted := 0
				if sent {
					counted = 1
				}
				if e := agents.only(t); e.Unsent() == sent || sent && e.State != model.ErrandFailed || e.Detail != why {
					t.Errorf("the errand refused: %+v", e)
				}
				if want := why + "; attn tries again at " + model.FormatUntil(ran.Add(refusedWait), ran); r.Paused() != want || r.Refused() != why {
					t.Errorf("paused %q, refused %q; want %q", r.Paused(), r.Refused(), want)
				}
				count := func() int {
					r.mu.Lock()
					defer r.mu.Unlock()
					return r.count
				}
				if got := count(); got != counted {
					t.Errorf("%d counted, want %d", got, counted)
				}
				agents.set(agent("a-1", model.ActivityNeedsYou, 1), agent("a-2", model.ActivityNeedsYou, 1), agent("a-3", model.ActivityNeedsYou, 1))
				look(refusedWait-time.Second, 1, "more due, in the wait")
				look(time.Second, 2, "ten minutes later")
				look(2*refusedWait-time.Second, 2, "refused again")
				look(time.Second, 3, "twenty minutes later")
				look(4*refusedWait, 4, "forty later")
				look(refusedWaitMost-time.Second, 4, "refused once more")
				look(time.Second, 5, "an hour later")
				if got := count(); got != 5*counted {
					t.Errorf("%d counted of 5 refused, want %d", got, 5*counted)
				}
				in.Store(true)
				look(refusedWaitMost, 8, "one that can, and the others after it")
				if r.Paused() != "" || r.Refused() != "" {
					t.Errorf("paused %q, refused %q still", r.Paused(), r.Refused())
				}
				if got := count(); got != 5*counted+3 {
					t.Errorf("%d counted, want %d", got, 5*counted+3)
				}
			})
		})
	}
}

// Errands that ran side by side met the same thing at once: the second adds
// nothing to the wait that the first began, and only one that tried after it
// makes the next longer.
func TestTwoAtOnceWaitAsOne(t *testing.T) {
	const signedOut = "codex is signed out: codex login signs in"
	refused := harness.ErrandResult{Refused: true, Unsent: true}
	limited := func(in time.Duration) harness.ErrandResult {
		r := harness.ErrandResult{Limited: true}
		if in > 0 {
			r.Resets = time.Now().Add(in)
		}
		return r
	}
	for _, tt := range []struct {
		name          string
		first, second harness.ErrandResult
		later         time.Duration // the second's, after the first
		slept         bool          // the Mac, in between
		want          time.Duration // the wait's end, after the first
	}{
		{"two refused", refused, refused, 5 * time.Second, false, refusedWait},
		{"the second after a sleep", refused, refused, time.Hour, true, time.Hour + refusedWait},
		{"two at a limit", limited(3 * time.Hour), limited(3 * time.Hour), 5 * time.Second, false, 3 * time.Hour},
		{"the second told no reset", limited(3 * time.Hour), limited(0), 5 * time.Second, false, 3 * time.Hour},
		{"the first told none", limited(0), limited(3 * time.Hour), 5 * time.Second, false, 3 * time.Hour},
		{"a limit, then a refusal", limited(3 * time.Hour), refused, 5 * time.Second, false, 3 * time.Hour},
		{"a refusal, then a limit", refused, limited(3 * time.Hour), 5 * time.Second, false, 3 * time.Hour},
	} {
		t.Run(tt.name, func(t *testing.T) {
			start := time.Now()
			now := start
			codex := &choosingHarness{errandHarness: newErrandHarness()}
			e := NewErrands(ErrandsOptions{
				Desk: New(Options{Harness: func(string) (harness.Harness, bool) { return codex, true }}), Agents: newFakeAgents(),
				Now: func() time.Time { return now }, Log: slog.New(slog.DiscardHandler),
			})
			began := now.Add(-time.Second)
			e.note(codex, tt.first, began, signedOut)
			now = now.Add(tt.later)
			if tt.slept {
				now = awaketest.Slept(start, tt.later)
			}
			e.note(codex, tt.second, began, signedOut)
			if got := e.holds["codex"].until.Sub(start.Round(0)); (got - tt.want).Abs() > time.Second {
				t.Errorf("they wait for %v, want %v", got, tt.want)
			}
			if !tt.first.Refused || !tt.second.Refused {
				return
			}
			now = e.holds["codex"].until
			e.note(codex, refused, now, signedOut) // the one that tries alone
			if got := e.holds["codex"].until.Sub(now); got != 2*refusedWait {
				t.Errorf("after one that tried they wait for %v, want %v", got, 2*refusedWait)
			}
		})
	}
}

// Two of the runner's own refused at once: both agents' run ten minutes later,
// one after the other.
func TestErrandsRefusedAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		h.answer = func(n int) (harness.ErrandResult, error) {
			time.Sleep(time.Duration(n) * time.Second)
			if n <= 2 {
				return refusedOf(false)
			}
			return answered(errandAnswer), nil
		}
		agents.set(agent("a-1", model.ActivityNeedsYou, 1), agent("a-2", model.ActivityNeedsYou, 1))
		r := startRunner(t, agents, h)
		after(r, errandQuiet)
		after(r, 2*time.Second)
		if h.ran() != 2 || r.Refused() == "" {
			t.Fatalf("%d errands ran, refused %q; want two refused", h.ran(), r.Refused())
		}
		after(r, refusedWait-2*time.Second)
		if h.ran() != 2 {
			t.Errorf("%d errands ran in the wait, want 2", h.ran())
		}
		after(r, time.Second)
		if h.ran() != 3 {
			t.Errorf("%d errands ran after ten minutes, want one more", h.ran())
		}
		after(r, time.Minute)
		if h.ran() != 4 || r.Paused() != "" {
			t.Errorf("%d errands ran once one answered, paused %q; want both agents'", h.ran(), r.Paused())
		}
	})
}

// Its wait ends at once as the harness is set up otherwise or signed in again,
// or the chief's setting changes; once it is over with nothing due, the refusal
// is still said.
func TestARefusalLifts(t *testing.T) {
	for _, tt := range []struct {
		name  string
		lift  func(codex *choosingHarness, remembers *atomic.Bool)
		lifts bool
	}{
		{"nothing changed", func(*choosingHarness, *atomic.Bool) {}, false},
		{"set up otherwise", func(codex *choosingHarness, _ *atomic.Bool) { codex.setUps.Add(1) }, true},
		{"signed in", func(codex *choosingHarness, _ *atomic.Bool) { codex.signedIn.Store(new(time.Now())) }, true},
		{"config.yaml's chief", func(_ *choosingHarness, remembers *atomic.Bool) { remembers.Store(true) }, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				agents, codex := newFakeAgents(), &choosingHarness{errandHarness: newErrandHarness()}
				codex.answer = func(int) (harness.ErrandResult, error) {
					codex.setUps.Add(1) // as it writes a file of its own in each run
					return refusedOf(false)
				}
				var remembers atomic.Bool
				agents.set(agent("a-1", model.ActivityNeedsYou, 1))
				r := startSetting(t, agents, newErrandHarness(), codex, func() model.ChiefSetting {
					return model.ChiefSetting{Harness: "codex", Errands: model.ErrandKinds{Cards: true, Memory: remembers.Load()}}
				})
				look := func(d time.Duration, want int, when string) {
					t.Helper()
					time.Sleep(d)
					r.Kick()
					synctest.Wait()
					if got := codex.ran(); got != want {
						t.Fatalf("%s: %d errands ran, want %d", when, got, want)
					}
				}
				look(errandQuiet, 1, "at first")
				look(time.Second, 1, "a second later")
				tt.lift(codex, &remembers)
				want := 1
				if tt.lifts {
					want = 2
				}
				look(time.Second, want, "then")

				agents.set()
				look(refusedWaitMost, want, "with nothing due")
				if r.Paused() != "" || r.Refused() == "" {
					t.Errorf("the wait over: paused %q, refused %q", r.Paused(), r.Refused())
				}
				tt.lift(codex, &remembers)
				if changed := r.Refused() == ""; changed != (tt.lifts && tt.name != "config.yaml's chief") {
					t.Errorf("refused %q", r.Refused())
				}
			})
		})
	}
}

// A refused errand of memory's counts for nothing either, and is due again as
// the others are; a daemon that starts has a refused one's agent due too.
func TestMemorysErrandRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		h.answer = func(int) (harness.ErrandResult, error) { return refusedOf(false) }
		start := time.Now()
		deskIn(agents, true, start, model.Record{ID: "r1", At: start, Kind: model.RecordPrompt, Text: "hello"})
		r := startMemoryRunner(t, agents, h)
		after(r.runner, handoffQuiet)
		if e := agents.only(t); e.Kind != model.ErrandHandoff || !e.Unsent() {
			t.Fatalf("the handoff refused: %+v", e)
		}
		r.mu.Lock()
		if r.count != 0 || r.memCount != 0 || !r.lastHandoff.IsZero() {
			t.Errorf("%d counted, %d of them memory's, the last handoff at %v", r.count, r.memCount, r.lastHandoff)
		}
		r.mu.Unlock()
		if got, _, err := r.HandOff(t.Context()); got != "" || !errors.Is(err, ErrHandoffWaits) {
			t.Errorf("a shift change meanwhile: %q, %v", got, err)
		}
		after(r.runner, refusedWait)
		if h.ran() != 2 {
			t.Errorf("%d handoffs ran, want another once the wait is over", h.ran())
		}

		if _, _, err := r.db.AddNotes(t.Context(), []store.NewNote{
			{Scope: memory.You, At: time.Now(), Text: "alpha", Source: memory.SourceYou},
			{Scope: memory.You, At: time.Now(), Text: "beta", Source: memory.SourceYou},
		}, nil); err != nil {
			t.Fatal(err)
		}
		deskIn(agents, false, time.Now())
		after(r.runner, 2*refusedWait)
		r.mu.Lock()
		defer r.mu.Unlock()
		if agents.ofKind(model.ErrandCompact) != 1 || r.count != 0 || r.memCount != 0 || r.compactions != 0 || !r.compactAfter.IsZero() {
			t.Errorf("%d compactions, %d counted, %d of them memory's and %d compactions, the next after %v",
				agents.ofKind(model.ErrandCompact), r.count, r.memCount, r.compactions, r.compactAfter)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		agents.last = []model.Errand{{Agent: "a-1", Through: 1, StartedAt: time.Now(), State: model.ErrandSkipped}}
		agents.set(agent("a-1", model.ActivityNeedsYou, 1))
		r := startRunner(t, agents, h)
		after(r, errandQuiet)
		if h.ran() != 1 {
			t.Errorf("%d errands ran for the agent of a refused one, want 1", h.ran())
		}
	})
}

// A handoff refused where something changed meanwhile, so that nothing waits, is
// one of handoffEvery's all the same: it mustn't run again and again.
func TestARefusedHandoffWithNoWait(t *testing.T) {
	now := time.Now()
	for _, lifted := range []bool{false, true} {
		codex := &choosingHarness{errandHarness: newErrandHarness()}
		if lifted {
			codex.signedIn.Store(new(now.Add(time.Minute)))
		}
		e := NewErrands(ErrandsOptions{
			Desk: New(Options{Harness: func(string) (harness.Harness, bool) { return codex, true }}), Agents: newFakeAgents(),
			Now: func() time.Time { return now }, Log: slog.New(slog.DiscardHandler),
		})
		before := now.Add(-time.Hour)
		e.day, e.count, e.memCount, e.lastHandoff, e.mem = midnight(now), 1, 1, now, &memRun{lastHandoff: before}
		rec := model.Errand{Kind: model.ErrandHandoff, State: model.ErrandRunning, StartedAt: now}
		res, err := refusedOf(false)
		if e.took(t.Context(), codex, &rec, res, err) || !rec.Unsent() || e.count != 0 || e.memCount != 0 {
			t.Errorf("lifted %v: %+v; %d counted, %d of them memory's", lifted, rec, e.count, e.memCount)
		}
		if want := map[bool]time.Time{false: before, true: now}[lifted]; !e.lastHandoff.Equal(want) {
			t.Errorf("lifted %v: the last handoff at %v, want %v", lifted, e.lastHandoff, want)
		}
	}
}

// How each errand ended is logged with the harness and the model it ran on, a
// failure and a refusal with attn's words too.
func TestErrandsLogged(t *testing.T) {
	for _, tt := range []struct {
		name, want string
		answer     func() (harness.ErrandResult, error)
	}{
		{"an answer", `msg="an errand ended" .* state=done harness=claude model=gpt-6-luna `, func() (harness.ErrandResult, error) {
			r := answered(errandAnswer)
			r.Model = "gpt-6-luna"
			return r, nil
		}},
		{"a failure", `level=WARN msg="an errand failed" .* state=failed harness=claude model=sonnet .* detail="codex app-server ended before it answered: exit status 3"`,
			func() (harness.ErrandResult, error) {
				return harness.ErrandResult{}, errors.New("codex app-server ended before it answered: exit status 3")
			}},
		{"a refusal", `level=WARN msg="an errand wasn't sent" .* state=skipped harness=claude model="" .* detail="codex is signed out: codex login signs in"`,
			func() (harness.ErrandResult, error) { return refusedOf(false) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				agents, h := newFakeAgents(), newErrandHarness()
				h.answer = func(int) (harness.ErrandResult, error) { return tt.answer() }
				agents.set(agent("a-1", model.ActivityNeedsYou, 1))
				r := startRunner(t, agents, h)
				after(r, errandQuiet)
				if logs := r.logs.String(); !regexp.MustCompile(tt.want).MatchString(logs) {
					t.Errorf("the log lacks %s:\n%s", tt.want, logs)
				}
			})
			if tt.name == "an answer" {
				return // of memory's, as TestCompactorAfterTenMinutes has it
			}
			synctest.Test(t, func(t *testing.T) {
				agents, h := newFakeAgents(), newErrandHarness()
				h.answer = func(int) (harness.ErrandResult, error) { return tt.answer() }
				deskIn(agents, true, time.Now(), model.Record{ID: "r1", At: time.Now(), Kind: model.RecordPrompt, Text: "hello"})
				r := startMemoryRunner(t, agents, h)
				after(r.runner, handoffQuiet)
				want := strings.Replace(tt.want, "an errand", "one of memory's errands", 1)
				if logs := r.logs.String(); !regexp.MustCompile(want).MatchString(logs) {
					t.Errorf("the log lacks %s:\n%s", want, logs)
				}
			})
		})
	}
}

// A tripwire's errand that is refused, runs into a limit or is stopped by chief:
// off runs once errands do again, once, where the turn still goes on; so does
// that of an agent you opened in its turn.
func TestATripsErrandRunsOnceTheyDo(t *testing.T) {
	failed := model.Record{Kind: model.RecordTool, At: time.Now(), Tool: &model.ToolCall{Name: "Bash", Input: "go test ./sync",
		Result: &model.ToolResult{Error: true, Lines: 1}}}
	limited := func() (harness.ErrandResult, error) {
		return harness.ErrandResult{Limited: true}, errors.New("the limit is reached")
	}
	for _, tt := range []struct {
		name   string
		found  func() (harness.ErrandResult, error) // nil for one chief: off stops
		opened bool
		ends   string // when its turn does: as it runs, or in the wait
		want   int
	}{
		{name: "refused", found: func() (harness.ErrandResult, error) { return refusedOf(false) }, want: 2},
		{name: "refused, its packet sent", found: func() (harness.ErrandResult, error) { return refusedOf(true) }, want: 2},
		{name: "a limit", found: limited, want: 2},
		{name: "chief: off", want: 2},
		{name: "refused, and its turn ends", found: func() (harness.ErrandResult, error) { return refusedOf(false) }, ends: "in the wait", want: 1},
		{name: "refused, its turn over by then", found: func() (harness.ErrandResult, error) {
			time.Sleep(time.Minute)
			return refusedOf(false)
		}, ends: "as it runs", want: 1},
		{name: "opened, and refused", found: func() (harness.ErrandResult, error) { return refusedOf(false) }, opened: true, want: 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				agents, h := newFakeAgents(), newErrandHarness()
				h.hold = tt.found == nil
				h.answer = func(n int) (harness.ErrandResult, error) {
					if n == 1 && tt.found != nil {
						return tt.found()
					}
					return answered(errandAnswer), nil
				}
				a, why, rule := agent("a-1", model.ActivityRunning, 3), model.ErrandTripwire, model.TripRepeatedFailure
				if tt.opened {
					why, rule = model.ErrandOpened, ""
				} else {
					agents.records["a-1"] = []model.Record{failed, failed, failed}
				}
				agents.set(a)
				r := startRunner(t, agents, h)
				if tt.opened {
					r.Opened("a-1")
				}
				after(r, time.Second)
				if e := agents.only(t); e.Why != why || h.ran() != 1 {
					t.Fatalf("at first: %d ran, %+v", h.ran(), e)
				}
				ends := func(when string) { // and another begins, in which nothing trips
					if tt.ends != when {
						return
					}
					a.Agent.Since = time.Now()
					agents.mu.Lock()
					agents.records["a-1"] = nil
					agents.mu.Unlock()
					agents.set(a)
				}
				ends("as it runs")
				if tt.found == nil {
					r.off.Store(true)
					after(r, time.Second)
					close(h.release)
					r.off.Store(false)
				} else {
					after(r, time.Second)
					after(r, refusedWait-3*time.Second)
					if h.ran() != 1 || r.Paused() == "" {
						t.Fatalf("in the wait: %d ran, paused %q", h.ran(), r.Paused())
					}
				}
				ends("in the wait")
				after(r, limitWait)
				after(r, limitWait)
				agents.mu.Lock()
				defer agents.mu.Unlock()
				ran := 0
				for _, e := range agents.errands {
					if e.Why == why && e.Tripwire == rule { // not the long turn's, which this becomes
						ran++
					}
				}
				if ran != tt.want {
					t.Errorf("%d of these errands ran, want %d", ran, tt.want)
				}
			})
		})
	}
}

// An errand that ran already as another found the limit, or was refused, doesn't
// end the others' wait by its answer.
func TestAnAnswerInTheWaitDoesntEndIt(t *testing.T) {
	for _, tt := range []struct {
		name  string
		found harness.ErrandResult
	}{
		{"a limit", harness.ErrandResult{Limited: true}},
		{"a refusal", harness.ErrandResult{Refused: true, Unsent: true}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				agents, h := newFakeAgents(), newErrandHarness()
				h.answer = func(n int) (harness.ErrandResult, error) {
					switch n {
					case 1: // it runs on past the other's end
						time.Sleep(time.Minute)
						return answered(errandAnswer), nil
					case 2:
						time.Sleep(time.Second)
						return tt.found, errors.New("no more")
					}
					return answered(errandAnswer), nil
				}
				agents.set(agent("a-1", model.ActivityNeedsYou, 1), agent("a-2", model.ActivityNeedsYou, 1))
				r := startRunner(t, agents, h)
				after(r, errandQuiet)
				after(r, 2*time.Second)
				paused := r.Paused()
				if h.ran() != 2 || paused == "" {
					t.Fatalf("%d errands ran, paused %q; want 2, and the others waiting", h.ran(), paused)
				}
				agents.set(agent("a-1", model.ActivityNeedsYou, 1), agent("a-2", model.ActivityNeedsYou, 1), agent("a-3", model.ActivityNeedsYou, 1))
				after(r, time.Minute)
				if done := agents.ended()[model.ErrandDone]; done != 1 || r.Paused() != paused {
					t.Errorf("%d answered; then paused %q, want still %q", done, r.Paused(), paused)
				}
				after(r, errandQuiet)
				if h.ran() != 2 {
					t.Errorf("%d errands ran in the wait, want 2", h.ran())
				}
			})
		})
	}
}

// One errand alone tries after the wait, whichever kind it is: while a card's
// does, memory's wait, and a shift change's handoff.
func TestMemorysErrandsWaitForTheOneThatTries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		h.answer = func(n int) (harness.ErrandResult, error) {
			switch n {
			case 1:
				return harness.ErrandResult{Limited: true}, errors.New("the limit is reached")
			case 2:
				time.Sleep(time.Minute)
				return answered(errandAnswer), nil
			}
			return answered(`{"notes":[]}`), nil
		}
		deskIn(agents, true, time.Now())
		agents.set(agent("a-1", model.ActivityNeedsYou, 1))
		r := startKinds(t, agents, h, model.AllErrands)
		after(r.runner, errandQuiet)
		deskIn(agents, true, time.Now(), model.Record{ID: "r1", At: time.Now(), Kind: model.RecordPrompt, Text: "hello"})
		if h.ran() != 1 || r.Paused() == "" {
			t.Fatalf("%d errands ran, paused %q; want 1, and the others waiting", h.ran(), r.Paused())
		}
		after(r.runner, limitWait)
		if h.ran() != 2 || agents.ofKind(model.ErrandHandoff) != 0 {
			t.Fatalf("after the wait %d errands ran, %d of them handoffs; want a card's alone", h.ran()-1, agents.ofKind(model.ErrandHandoff))
		}
		if got, _, err := r.HandOff(t.Context()); !errors.Is(err, ErrHandoffBusy) {
			t.Errorf("a shift change's handoff beside it: %q, %v; want it to wait", got, err)
		}
		after(r.runner, time.Second)
		if h.ran() != 2 {
			t.Errorf("%d errands ran beside the one that tries", h.ran()-2)
		}
		after(r.runner, time.Minute)
		if agents.ofKind(model.ErrandHandoff) != 1 {
			t.Errorf("%d handoffs once it answered, want 1", agents.ofKind(model.ErrandHandoff))
		}
	})
}

// The agent whose errand ran into the limit has it run again once the limit
// resets, with nothing new; one that fails for another reason doesn't.
func TestErrandRunsAgainAfterALimit(t *testing.T) {
	for _, tt := range []struct {
		name    string
		limited bool
		want    int
	}{{"a limit", true, 2}, {"any other failure", false, 1}} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				agents, h := newFakeAgents(), newErrandHarness()
				h.answer = func(n int) (harness.ErrandResult, error) {
					if n > 1 {
						return answered(errandAnswer), nil
					}
					return harness.ErrandResult{Limited: tt.limited}, errors.New("no answer")
				}
				agents.set(agent("a-1", model.ActivityNeedsYou, 1))
				r := startRunner(t, agents, h)
				after(r, errandQuiet)
				after(r, 2*limitWait)
				if h.ran() != tt.want {
					t.Errorf("%d errands ran, want %d", h.ran(), tt.want)
				}
			})
		})
	}
}

// A handoff that ran into the limit isn't tried again at once.
func TestShiftHandoffAtALimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		deskIn(agents, true, time.Now(), model.Record{ID: "r1", At: time.Now(), Kind: model.RecordPrompt, Text: "hello"})
		h.answer = func(int) (harness.ErrandResult, error) {
			return harness.ErrandResult{Limited: true}, errors.New("the limit is reached")
		}
		r := startMemoryRunner(t, agents, h)
		if got, why, err := r.HandOff(t.Context()); err != nil || got != model.HandoffFailed || why != "the limit is reached" || h.ran() != 1 {
			t.Errorf("HandOff = %q, %q, %v after %d runs; want failed after 1", got, why, err, h.ran())
		}
	})
}

// Where the harness names no model, before the run or after it, a compaction's
// summaries still count as merged by one.
func TestCompactorWithNoModelNamed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		h.unnamed = true
		h.answer = func(int) (harness.ErrandResult, error) {
			return answered(`{"lines":[{"id":"n1","text":"alpha and beta"}]}`), nil
		}
		deskIn(agents, false, time.Now())
		r := startMemoryRunner(t, agents, h)
		if _, _, err := r.db.AddNotes(t.Context(), []store.NewNote{
			{Scope: memory.You, At: time.Now(), Text: "alpha", Source: memory.SourceYou},
			{Scope: memory.You, At: time.Now(), Text: "beta", Source: memory.SourceYou},
		}, nil); err != nil {
			t.Fatal(err)
		}
		after(r.runner, compactWait+time.Minute)
		e := agents.only(t)
		if e.State != model.ErrandDone || e.Made != 1 || e.Model != "" {
			t.Errorf("the errand: %+v", e)
		}
		if st, err := r.mem.Stats(t.Context()); err != nil || st.Due != 0 || st.MergedAt.IsZero() {
			t.Errorf("memory after it: %+v, %v", st, err)
		}
	})
}
