package provider_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/provider"
	"github.com/samsar/attn/internal/provider/providertest"
)

// logBuffer is a log safe for the watcher's goroutines.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// connections is each host's connection as a test sets it, connected
// unless set.
type connections struct {
	mu sync.Mutex
	by map[string]model.HostState
}

func (c *connections) set(host string, s model.HostState) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.by == nil {
		c.by = map[string]model.HostState{}
	}
	c.by[host] = s
}

func (c *connections) of(host string) model.HostState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return cmpOr(c.by[host], model.HostConnected)
}

func cmpOr(s, or model.HostState) model.HostState {
	if s == "" {
		return or
	}
	return s
}

// watching is a watcher of hosts over providers, waits unjittered, its
// log to logs; run runs it until the test's bubble ends.
type watching struct {
	w        *provider.Watcher
	machines *provider.Machines
	conns    *connections
	logs     *logBuffer
	marks    *fakeMarks
	// kept is what the watcher last told of each provider's machines no
	// host holds, and told how often it did.
	mu   sync.Mutex
	kept map[string][]provider.Machine
	told int
}

// keep takes in what the watcher tells Kept.
func (w *watching) keep(name string, machines []provider.Machine) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.kept[name] = machines
	w.told++
}

// tells is how often the watcher told Kept.
func (w *watching) tells() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.told
}

// keeps is provider name's machines no host holds, as last told: sb3-3fa9c2 asleep.
func (w *watching) keeps(name string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	ids := make([]string, 0, len(w.kept[name]))
	for _, m := range w.kept[name] {
		ids = append(ids, m.ID+" "+string(m.State))
	}
	return ids
}

// fakeMarks is attn's marks as a test sets them, failing with err, and
// clearing with clearErr.
type fakeMarks struct {
	mu            sync.Mutex
	at            map[string]time.Time
	err, clearErr error
	cleared       int
}

func (f *fakeMarks) mark(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.at[name] = time.Now()
}

func (f *fakeMarks) fail(err, clearErr error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err, f.clearErr = err, clearErr
}

// tries is how often a mark was to be taken away.
func (f *fakeMarks) tries() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cleared
}

func (f *fakeMarks) At(name string) (time.Time, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	at, ok := f.at[name]
	return at, ok && f.err == nil, f.err
}

func (f *fakeMarks) Clear(_ context.Context, name string, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cleared++
	if f.clearErr == nil && f.at[name].Equal(at) {
		delete(f.at, name)
	}
	return f.clearErr
}

func newWatching(hosts []config.Host, providers provider.Registry, every time.Duration) *watching {
	logs := &logBuffer{}
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	set := provider.ForHosts(hosts, config.Providers{HandsOff: true}, providers, log)
	w := &watching{machines: provider.NewMachines(), conns: &connections{}, logs: logs, marks: &fakeMarks{at: map[string]time.Time{}},
		kept: map[string][]provider.Machine{}}
	w.w = set.Watcher(provider.WatchOptions{Machines: w.machines, Connection: w.conns.of, Marks: w.marks, Kept: w.keep, Log: log, Every: every,
		Jitter: func(d time.Duration) time.Duration { return d }})
	return w
}

func (w *watching) run(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.w.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	synctest.Wait()
}

// state is host's machine state as last put, "" for none.
func (w *watching) state(host string) model.MachineState {
	s, _ := w.machines.Get(host)
	return s.State
}

// lists is how many times f was asked to list.
func lists(f *providertest.Fake) int {
	n := 0
	for _, v := range f.Asked() {
		if v == provider.VerbList {
			n++
		}
	}
	return n
}

// after sleeps d, then waits for the bubble to settle.
func after(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

var (
	sb1     = config.Host{Name: "sb1", Provider: "fake", Machine: "m1"}
	running = provider.Machine{ID: "m1", Name: "m1", State: model.MachineRunning, Location: "m1 (lon)"}
	reachM1 = map[string]provider.Reach{"m1": {SSH: &provider.SSHReach{Destination: "vm+m1@vm.example"}}}
)

func fakeWith(machines ...provider.Machine) *providertest.Fake {
	return &providertest.Fake{About: provider.Info{Name: "fake", Facts: provider.Facts{WakesOnDial: true}}, Machines: machines, Reaches: reachM1}
}

// A provider is listed at once, then every minute while a host is
// connecting, or offline with its machine running or unknown, and every
// five otherwise; a host leaving connected lists it at once, or, within a
// minute of the last drop's list, once that minute is up; a look lists it
// at once, then every 10 s while the machine is starting, two minutes at
// most; looks within 10 s are one. Each wait moves by up to ±20%.
func TestCadence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := fakeWith(running)
		w := newWatching([]config.Host{sb1, {Name: "box", SSH: "dev@box"}}, provider.Registry{"fake": fake}, 0)
		w.conns.set("sb1", model.HostConnecting)
		w.run(t)
		if lists(fake) != 1 || w.state("sb1") != model.MachineRunning || !w.w.Watches("sb1") || w.w.Watches("box") {
			t.Fatalf("at once: %d lists, %s", lists(fake), w.state("sb1"))
		}
		if s, _ := w.machines.Get("sb1"); s.Reach == nil || s.Reach.SSH.Destination != "vm+m1@vm.example" || s.Location != "m1 (lon)" {
			t.Errorf("seen %+v", s)
		}
		after(59 * time.Second)
		if lists(fake) != 1 {
			t.Errorf("connecting, before a minute: %d lists", lists(fake))
		}
		after(time.Second)
		if lists(fake) != 2 {
			t.Errorf("connecting, at a minute: %d lists", lists(fake))
		}
		w.conns.set("sb1", model.HostOffline)
		after(time.Minute)
		if lists(fake) != 3 {
			t.Errorf("offline, running: %d lists", lists(fake))
		}
		w.conns.set("sb1", model.HostConnected)
		after(time.Minute)
		if lists(fake) != 4 {
			t.Errorf("the list after offline: %d lists", lists(fake))
		}
		after(4*time.Minute + 59*time.Second)
		if lists(fake) != 4 {
			t.Errorf("connected, before five minutes: %d lists", lists(fake))
		}
		after(time.Second)
		if lists(fake) != 5 {
			t.Errorf("connected, at five minutes: %d lists", lists(fake))
		}

		asleep := running
		asleep.State = model.MachineAsleep
		fake.Set([]provider.Machine{asleep}, nil)
		w.w.Left("sb1")
		synctest.Wait()
		if lists(fake) != 6 || w.state("sb1") != model.MachineAsleep {
			t.Errorf("a drop: %d lists, %s", lists(fake), w.state("sb1"))
		}
		w.conns.set("sb1", model.HostOffline)
		after(30 * time.Second)
		w.w.Left("sb1")
		synctest.Wait()
		after(29 * time.Second)
		if lists(fake) != 6 {
			t.Errorf("a second drop within a minute listed before the minute was up: %d lists", lists(fake))
		}
		after(time.Second)
		if lists(fake) != 7 {
			t.Errorf("a second drop within a minute, once the minute is up: %d lists", lists(fake))
		}
		w.w.Left("sb1")
		synctest.Wait()
		after(59 * time.Second)
		if lists(fake) != 7 {
			t.Errorf("a drop within a minute of a deferred drop's list listed before the minute was up: %d lists", lists(fake))
		}
		after(time.Second)
		if lists(fake) != 8 {
			t.Errorf("a drop within a minute of a deferred drop's list, once the minute is up: %d lists", lists(fake))
		}
		after(4*time.Minute + 59*time.Second)
		if lists(fake) != 8 {
			t.Errorf("offline, asleep, before five minutes: %d lists", lists(fake))
		}
		after(time.Second)
		if lists(fake) != 9 {
			t.Errorf("offline, asleep, at five minutes: %d lists", lists(fake))
		}

		starting := running
		starting.State = model.MachineStarting
		fake.Set([]provider.Machine{starting}, nil)
		if !w.w.Look("sb1") || w.w.Look("box") {
			t.Error("look answers for a host it doesn't watch, or not for one it does")
		}
		synctest.Wait()
		w.w.Look("sb1")
		synctest.Wait()
		if lists(fake) != 10 {
			t.Errorf("a look, and another within 10 s: %d lists", lists(fake))
		}
		after(10 * time.Second)
		after(10 * time.Second)
		if lists(fake) != 12 {
			t.Errorf("the burst: %d lists", lists(fake))
		}
		fake.Set([]provider.Machine{running}, nil)
		after(10 * time.Second)
		w.conns.set("sb1", model.HostConnected)
		after(10 * time.Second)
		if lists(fake) != 13 || w.state("sb1") != model.MachineRunning {
			t.Errorf("the burst once running: %d lists, %s", lists(fake), w.state("sb1"))
		}

		fake.Set([]provider.Machine{starting}, nil)
		after(5 * time.Minute)
		w.w.Look("sb1")
		synctest.Wait()
		before := lists(fake)
		after(2*time.Minute + 10*time.Second)
		if n := lists(fake) - before; n != 12 {
			t.Errorf("a burst on a machine that stays starting: %d lists, want one each 10 s for two minutes", n)
		}
	})
}

// The default jitter moves a wait by at most ±20%, and does move it.
func TestJitter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		waits := make([]time.Duration, 0, 40)
		fake := fakeWith(running)
		fake.Faults = map[provider.Verb]providertest.Fault{provider.VerbList: {Err: &provider.Error{Type: provider.Transient}}}
		set := provider.ForHosts([]config.Host{sb1}, config.Providers{}, provider.Registry{"fake": fake}, slog.New(slog.DiscardHandler))
		machines := provider.NewMachines()
		w := set.Watcher(provider.WatchOptions{Machines: machines, Connection: func(string) model.HostState { return model.HostConnected }})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go w.Run(ctx)
		synctest.Wait()
		last := time.Now()
		for range 40 {
			n := lists(fake)
			for lists(fake) == n {
				time.Sleep(time.Second)
				synctest.Wait()
			}
			waits = append(waits, time.Since(last))
			last = time.Now()
		}
		cancel()
		minutes := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute}
		distinct := map[time.Duration]bool{}
		for i, wait := range waits {
			base := minutes[min(i, 3)]
			if i >= 4 {
				base = 15 * time.Minute
			}
			if wait < base*4/5 || wait > base*6/5+time.Second {
				t.Errorf("wait %d: %s, want %s ±20%%", i, wait, base)
			}
			distinct[wait] = true
		}
		if len(distinct) < 10 {
			t.Errorf("the waits hardly move: %v", waits)
		}
	})
}

// Failures back off 1, 2, 4, then 8 minutes, or the provider's
// retry-after where longer, an hour at most; five in a row, or one that
// needs you, open the breaker: every host's machine says the provider is
// failing, it is probed every 15 minutes, or at its retry-after where
// longer, a look lists it at most once a probe's wait, and the first
// success closes it, each logged once. A failure never changes a
// machine's state.
func TestBackoffAndBreaker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := fakeWith(running)
		w := newWatching([]config.Host{sb1}, provider.Registry{"fake": fake}, 0)
		w.run(t)
		down := map[provider.Verb]providertest.Fault{provider.VerbList: {Err: &provider.Error{Type: provider.Transient, Why: "exe.dev unreachable"}}}
		good, _ := w.machines.Get("sb1")
		fake.Set([]provider.Machine{running}, down)
		after(5 * time.Minute)
		if s, _ := w.machines.Get("sb1"); s.ListFailed != "exe.dev unreachable" || !s.NextList.Equal(time.Now().Add(time.Minute)) ||
			!s.At.Equal(good.At) || s.State != model.MachineRunning || s.Failing != "" {
			t.Errorf("after a failure: %+v", s)
		}
		at := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute}
		for i, wait := range at {
			before := lists(fake)
			after(wait - time.Second)
			if lists(fake) != before {
				t.Errorf("failure %d: listed before %s", i+1, wait)
			}
			after(time.Second)
			if lists(fake) != before+1 {
				t.Errorf("failure %d: not listed at %s", i+1, wait)
			}
		}
		if s, _ := w.machines.Get("sb1"); s.Failing != "exe.dev unreachable" || s.State != model.MachineRunning || s.ListFailed != "" || !s.NextList.IsZero() {
			t.Errorf("after five failures: %+v", s)
		}
		before := lists(fake)
		after(15*time.Minute - time.Second)
		if lists(fake) != before {
			t.Error("probed within 15 minutes")
		}
		after(time.Second)
		if lists(fake) != before+1 {
			t.Error("not probed at 15 minutes")
		}
		w.w.Left("sb1")
		synctest.Wait()
		if lists(fake) != before+1 {
			t.Error("a drop listed a failing provider")
		}
		fake.Set([]provider.Machine{running}, nil)
		after(15 * time.Minute)
		if s, _ := w.machines.Get("sb1"); s.Failing != "" || s.State != model.MachineRunning || s.ListFailed != "" || !s.NextList.IsZero() {
			t.Errorf("after a success: %+v", s)
		}
		if n := strings.Count(w.logs.String(), "provider failing"); n != 1 {
			t.Errorf("the breaker's opening logged %d times:\n%s", n, w.logs)
		}
		if n := strings.Count(w.logs.String(), "provider answering again"); n != 1 {
			t.Errorf("its closing logged %d times", n)
		}

		limited := map[provider.Verb]providertest.Fault{provider.VerbList: {Err: &provider.Error{Type: provider.Limit, Why: "429", RetryAfter: 3 * time.Minute}}}
		fake.Set([]provider.Machine{running}, limited)
		after(5 * time.Minute)
		before = lists(fake)
		after(3*time.Minute - time.Second)
		if lists(fake) != before {
			t.Error("listed before the retry-after")
		}
		after(time.Second)
		if lists(fake) != before+1 {
			t.Error("not listed at the retry-after")
		}
		hours := map[provider.Verb]providertest.Fault{provider.VerbList: {Err: &provider.Error{Type: provider.Limit, RetryAfter: 5 * time.Hour}}}
		fake.Set([]provider.Machine{running}, hours)
		after(4 * time.Minute)
		before = lists(fake)
		after(time.Hour)
		if lists(fake) != before+1 {
			t.Error("a retry-after past an hour isn't cut to one")
		}
	})
	synctest.Test(t, func(t *testing.T) {
		fake := fakeWith(running)
		fake.Faults = map[provider.Verb]providertest.Fault{provider.VerbList: {Err: &provider.Error{Type: provider.NeedsYou, Why: "ssh exe.dev refuses attn's login"}}}
		w := newWatching([]config.Host{sb1}, provider.Registry{"fake": fake}, 0)
		w.run(t)
		if s, _ := w.machines.Get("sb1"); s.Failing != "ssh exe.dev refuses attn's login" || s.State != model.MachineUnknown {
			t.Errorf("needs you, at once: %+v", s)
		}
		after(15*time.Minute - time.Second)
		if lists(fake) != 1 {
			t.Errorf("needs you: listed %d times before the probe", lists(fake))
		}
	})
	synctest.Test(t, func(t *testing.T) {
		fake := fakeWith(running)
		fake.Faults = map[provider.Verb]providertest.Fault{provider.VerbList: {Err: &provider.Error{Type: provider.NeedsYou, Why: "refused"}}}
		w := newWatching([]config.Host{sb1}, provider.Registry{"fake": fake}, 0)
		w.run(t)
		for range 4 {
			w.w.Look("sb1")
			after(20 * time.Second)
		}
		if lists(fake) != 2 {
			t.Errorf("looks while the breaker is open listed %d times", lists(fake)-1)
		}
		after(15 * time.Minute)
		w.w.Look("sb1")
		synctest.Wait()
		if lists(fake) != 4 {
			t.Errorf("a probe and a look 15 minutes on: %d lists", lists(fake))
		}
	})
	synctest.Test(t, func(t *testing.T) {
		fake := fakeWith(running)
		fake.Faults = map[provider.Verb]providertest.Fault{provider.VerbList: {Err: &provider.Error{Type: provider.NeedsYou, Why: "refused", RetryAfter: 40 * time.Minute}}}
		w := newWatching([]config.Host{sb1}, provider.Registry{"fake": fake}, 0)
		w.run(t)
		after(40*time.Minute - time.Second)
		if lists(fake) != 1 {
			t.Error("probed before a retry-after longer than the probe's wait")
		}
		after(time.Second)
		if lists(fake) != 2 {
			t.Error("not probed at the retry-after")
		}
	})
}

// A host's machine is missing once three good lists over ten minutes have
// lacked it, each of its account: naming a host's machine, one attn made,
// or one such a list named before. Two in ten minutes don't, lists
// through another account count for nothing however many come, and a list
// naming it again starts over. Lists that flap never make it missing.
func TestMissing(t *testing.T) {
	other := provider.Machine{ID: "m2", State: model.MachineRunning}
	stranger := provider.Machine{ID: "x9", State: model.MachineRunning}
	synctest.Test(t, func(t *testing.T) {
		fake := fakeWith(running, other)
		w := newWatching([]config.Host{sb1}, provider.Registry{"fake": fake}, 0)
		w.run(t)
		fake.Set([]provider.Machine{other}, nil)
		after(5 * time.Minute)
		after(5 * time.Minute)
		if w.state("sb1") != model.MachineRunning {
			t.Errorf("two lists lacking it: %s", w.state("sb1"))
		}
		fake.Set([]provider.Machine{stranger}, nil)
		after(5 * time.Minute)
		if w.state("sb1") != model.MachineRunning {
			t.Errorf("a list of another account: %s", w.state("sb1"))
		}
		fake.Set([]provider.Machine{other}, nil)
		after(5 * time.Minute)
		if w.state("sb1") != model.MachineMissing {
			t.Errorf("three lists over 15 minutes: %s", w.state("sb1"))
		}
		if n := strings.Count(w.logs.String(), `msg="machine missing"`); n != 1 {
			t.Errorf("missing logged %d times", n)
		}
		fake.Set([]provider.Machine{running, other}, nil)
		after(5 * time.Minute)
		if w.state("sb1") != model.MachineRunning {
			t.Errorf("listed again: %s", w.state("sb1"))
		}
	})
	synctest.Test(t, func(t *testing.T) {
		fake := fakeWith(running, other)
		w := newWatching([]config.Host{sb1}, provider.Registry{"fake": fake}, 0)
		w.conns.set("sb1", model.HostConnecting)
		w.run(t)
		fake.Set([]provider.Machine{other}, nil)
		after(time.Minute)
		after(time.Minute)
		after(time.Minute)
		if w.state("sb1") != model.MachineRunning {
			t.Errorf("three lists within ten minutes: %s", w.state("sb1"))
		}
		for range 20 {
			fake.Set([]provider.Machine{running, other}, nil)
			after(time.Minute)
			fake.Set([]provider.Machine{other}, nil)
			after(time.Minute)
		}
		if w.state("sb1") == model.MachineMissing {
			t.Error("a machine that flaps in and out is missing")
		}
	})
	synctest.Test(t, func(t *testing.T) {
		fake := fakeWith(running, other)
		w := newWatching([]config.Host{sb1}, provider.Registry{"fake": fake}, 0)
		w.run(t)
		fake.Set([]provider.Machine{stranger, {ID: "x8", State: model.MachineRunning}}, nil)
		after(30 * time.Minute)
		if lists(fake) < 6 || w.state("sb1") != model.MachineRunning {
			t.Errorf("%d lists of another account: %s", lists(fake), w.state("sb1"))
		}
	})
	synctest.Test(t, func(t *testing.T) {
		fake := fakeWith(other)
		w := newWatching([]config.Host{sb1}, provider.Registry{"fake": fake}, 0)
		w.run(t)
		if s, ok := w.machines.Get("sb1"); !ok || s.State != model.MachineUnknown || s.Reach != nil {
			t.Errorf("never listed: %+v, %t", s, ok)
		}
		after(30 * time.Minute)
		if w.state("sb1") != model.MachineUnknown {
			t.Errorf("lists naming no machine of its account: %s", w.state("sb1"))
		}
	})
	synctest.Test(t, func(t *testing.T) {
		fake := fakeWith(provider.Machine{ID: "m2", State: model.MachineRunning, Ours: true})
		w := newWatching([]config.Host{sb1}, provider.Registry{"fake": fake}, 0)
		w.run(t)
		after(10 * time.Minute)
		if w.state("sb1") != model.MachineMissing {
			t.Errorf("three lists naming a machine attn made: %s", w.state("sb1"))
		}
	})
}

// A machine good lists lack while attn doesn't know its state is unlisted,
// and listed every five minutes as one at rest, though its host is
// offline: listing sooner won't bring it. A list that names it ends that;
// a machine named before keeps its state when lists lack it, and one
// listed in a word attn doesn't know isn't unlisted. The log says each
// change once.
func TestUnlisted(t *testing.T) {
	stranger := provider.Machine{ID: "x9", State: model.MachineRunning}
	unlisted := func(w *watching) bool {
		s, _ := w.machines.Get("sb1")
		return s.Unlisted
	}
	synctest.Test(t, func(t *testing.T) {
		fake := fakeWith(stranger)
		w := newWatching([]config.Host{sb1}, provider.Registry{"fake": fake}, 0)
		w.conns.set("sb1", model.HostOffline)
		w.run(t)
		if w.state("sb1") != model.MachineUnknown || !unlisted(w) {
			t.Fatalf("lacked by the first list: %s, unlisted %t", w.state("sb1"), unlisted(w))
		}
		after(4*time.Minute + 59*time.Second)
		if lists(fake) != 1 {
			t.Errorf("offline, unlisted, before five minutes: %d lists", lists(fake))
		}
		after(time.Second)
		if lists(fake) != 2 || !unlisted(w) {
			t.Errorf("offline, unlisted, at five minutes: %d lists, unlisted %t", lists(fake), unlisted(w))
		}
		if n := strings.Count(w.logs.String(), `msg="machine unlisted" host=sb1 provider=fake machine=m1`); n != 1 {
			t.Errorf("logged unlisted %d times, want once:\n%s", n, w.logs)
		}
		fake.Set([]provider.Machine{running, stranger}, nil)
		after(5 * time.Minute)
		if w.state("sb1") != model.MachineRunning || unlisted(w) {
			t.Errorf("named: %s, unlisted %t", w.state("sb1"), unlisted(w))
		}
		if n := strings.Count(w.logs.String(), `msg="machine listed again" host=sb1 provider=fake machine=m1`); n != 1 {
			t.Errorf("logged listed again %d times, want once:\n%s", n, w.logs)
		}
		fake.Set([]provider.Machine{stranger}, nil)
		after(time.Minute)
		if lists(fake) != 4 || w.state("sb1") != model.MachineRunning || unlisted(w) {
			t.Errorf("offline, running, lacked: %d lists, %s, unlisted %t", lists(fake), w.state("sb1"), unlisted(w))
		}
	})
	synctest.Test(t, func(t *testing.T) {
		hibernating := running
		hibernating.State, hibernating.Why = model.MachineUnknown, "hibernating"
		fake := fakeWith(hibernating)
		w := newWatching([]config.Host{sb1}, provider.Registry{"fake": fake}, 0)
		w.conns.set("sb1", model.HostOffline)
		w.run(t)
		after(time.Minute)
		if lists(fake) != 2 || unlisted(w) {
			t.Errorf("offline, in a word attn doesn't know: %d lists, unlisted %t", lists(fake), unlisted(w))
		}
	})
}

// One provider's list hanging delays no other's.
func TestProvidersAreIsolated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stuck := fakeWith(running)
		stuck.Faults = map[provider.Verb]providertest.Fault{provider.VerbList: {Hang: true}}
		well := fakeWith(running)
		w := newWatching([]config.Host{sb1, {Name: "sb2", Provider: "well", Machine: "m1"}},
			provider.Registry{"fake": stuck, "well": well}, 0)
		w.conns.set("sb2", model.HostConnecting)
		w.run(t)
		after(10 * time.Minute)
		if lists(well) != 11 || w.state("sb2") != model.MachineRunning {
			t.Errorf("beside a hung provider: %d lists, %s", lists(well), w.state("sb2"))
		}
		if lists(stuck) == 0 || w.state("sb1") != "" {
			t.Errorf("the hung one: %d lists, %s", lists(stuck), w.state("sb1"))
		}
	})
}

// slotted is a provider whose list holds one of the shared slots while it
// runs, as a built-in's process does, for hold.
type slotted struct {
	*providertest.Fake
	slots          *provider.Slots
	hold           time.Duration
	inFlight, most *atomic.Int32
}

func (s slotted) List(ctx context.Context) ([]provider.Machine, error) {
	release, err := s.slots.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", provider.ErrNoSlot, err)
	}
	defer release()
	n := s.inFlight.Add(1)
	defer s.inFlight.Add(-1)
	for {
		most := s.most.Load()
		if n <= most || s.most.CompareAndSwap(most, n) {
			break
		}
	}
	time.Sleep(s.hold)
	return s.Fake.List(ctx)
}

// Five providers listing at once run four at a time; a list that gets no
// slot within its time is skipped and logged, never counted a failure.
func TestTheCap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		slots := provider.NewSlots(4)
		var inFlight, most atomic.Int32
		registry := provider.Registry{}
		hosts := make([]config.Host, 0, 5)
		for i := range 5 {
			name := fmt.Sprintf("p%d", i)
			registry[name] = slotted{Fake: fakeWith(running), slots: slots, hold: 10 * time.Second, inFlight: &inFlight, most: &most}
			hosts = append(hosts, config.Host{Name: "h" + name, Provider: name, Machine: "m1"})
		}
		w := newWatching(hosts, registry, 0)
		w.run(t)
		after(30 * time.Second)
		if most.Load() != 4 {
			t.Errorf("at most %d at once, want 4", most.Load())
		}
		for _, h := range hosts {
			if w.state(h.Name) != model.MachineRunning {
				t.Errorf("%s: %s", h.Name, w.state(h.Name))
			}
		}
	})
	synctest.Test(t, func(t *testing.T) {
		slots := provider.NewSlots(4)
		for range 4 {
			if _, err := slots.Take(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		var inFlight, most atomic.Int32
		fake := fakeWith(running)
		w := newWatching([]config.Host{sb1}, provider.Registry{"fake": slotted{Fake: fake, slots: slots, inFlight: &inFlight, most: &most}}, 0)
		w.run(t)
		after(3 * time.Hour)
		if s, _ := w.machines.Get("sb1"); s.Failing != "" || strings.Contains(w.logs.String(), "provider failing") {
			t.Errorf("a list with no slot counted as a failure: %+v", s)
		}
		if !strings.Contains(w.logs.String(), "provider list skipped: no slot within its time") || inFlight.Load() != 0 {
			t.Errorf("log %s", w.logs)
		}
	})
}

// A list skipped for want of a slot after one that failed leaves the
// failure as it was, and says when the next list comes.
func TestNoSlotAfterAFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := fakeWith(running)
		w := newWatching([]config.Host{sb1}, provider.Registry{"fake": fake}, 0)
		w.run(t)
		fake.Set([]provider.Machine{running}, map[provider.Verb]providertest.Fault{provider.VerbList: {Err: &provider.Error{Type: provider.Transient, Why: "exe.dev unreachable"}}})
		after(5 * time.Minute)
		fake.Set([]provider.Machine{running}, map[provider.Verb]providertest.Fault{provider.VerbList: {Err: fmt.Errorf("%w: four lists under way", provider.ErrNoSlot)}})
		after(time.Minute)
		if s, _ := w.machines.Get("sb1"); s.ListFailed != "exe.dev unreachable" || !s.NextList.Equal(time.Now().Add(5*time.Minute)) || s.Failing != "" {
			t.Errorf("after a list with no slot: %+v", s)
		}
	})
}

// Across an hour of lists, drops, looks and failures, the watcher asks a
// provider only its info, a list and a reach.
func TestOnlyReadsByItself(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := fakeWith(running)
		w := newWatching([]config.Host{sb1}, provider.Registry{"fake": fake}, 0)
		w.conns.set("sb1", model.HostConnecting)
		w.run(t)
		states := []model.MachineState{model.MachineAsleep, model.MachineStarting, model.MachineRunning, model.MachineStopped, model.MachineError}
		for i := range 60 {
			m := running
			m.State = states[i%len(states)]
			var faults map[provider.Verb]providertest.Fault
			if i%7 == 0 {
				faults = map[provider.Verb]providertest.Fault{provider.VerbList: {Err: &provider.Error{Type: provider.NotFound}}}
			}
			fake.Set([]provider.Machine{m}, faults)
			w.w.Left("sb1")
			w.w.Look("sb1")
			after(time.Minute)
		}
		for _, v := range fake.Asked() {
			if !slices.Contains([]provider.Verb{provider.VerbInfo, provider.VerbList, provider.VerbReach}, v) {
				t.Errorf("asked %s by itself", v)
			}
		}
		if lists(fake) < 60 {
			t.Errorf("only %d lists", lists(fake))
		}
	})
}

// The watcher reads from a provider's Info whether a failing provider
// holds its hosts: held until it says, and after, as it says.
func TestHolds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := fakeWith(running)
		fake.About.Facts.WakesOnDial = false
		w := newWatching([]config.Host{sb1}, provider.Registry{"fake": fake}, 0)
		if !w.w.Holds("sb1") {
			t.Error("held before its provider said")
		}
		w.run(t)
		if w.w.Holds("sb1") {
			t.Error("held where a dial doesn't wake its machine")
		}
	})
}

// Every replaces the cadence while all is well, so the end-to-end tests
// list every second.
func TestEvery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := fakeWith(running)
		w := newWatching([]config.Host{sb1}, provider.Registry{"fake": fake}, time.Second)
		w.run(t)
		after(10 * time.Second)
		if lists(fake) != 11 {
			t.Errorf("%d lists in 10 s", lists(fake))
		}
	})
}

// slow lists after a wait, as a provider whose CLI takes its time does.
type slow struct {
	*providertest.Fake
	wait time.Duration
}

func (s slow) List(ctx context.Context) ([]provider.Machine, error) {
	time.Sleep(s.wait)
	return s.Fake.List(ctx)
}

// A list is dated by when it was asked, not answered, so one asked before
// a host dropped never says how its machine is since; its machine's Since
// is that time too.
func TestAListIsDatedByItsAsking(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		asked := time.Now()
		w := newWatching([]config.Host{sb1}, provider.Registry{"fake": slow{fakeWith(running), 3 * time.Second}}, 0)
		w.run(t)
		after(3 * time.Second)
		if s, ok := w.machines.Get("sb1"); !ok || !s.At.Equal(asked) || !s.Since.Equal(asked) {
			t.Errorf("seen %+v, want at and since %s, when it was asked", s, asked)
		}
	})
}

func TestReleasedMachineBecomesUnheld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		machine := running
		machine.Ours = true
		w := newWatching([]config.Host{sb1}, provider.Registry{"fake": fakeWith(machine)}, 0)
		w.marks.mark("fake")
		w.run(t)
		if len(w.keeps("fake")) != 0 {
			t.Fatal("machine still held")
		}
		w.w.Bind(config.Host{Name: sb1.Name})
		synctest.Wait()
		if got := w.keeps("fake"); !slices.Equal(got, []string{"m1 running"}) {
			t.Fatalf("unheld machines: %v", got)
		}
	})
}

func TestBindDuringList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		other := provider.Machine{ID: "m2", State: model.MachineAsleep}
		fake := fakeWith(running, other)
		w := newWatching(nil, provider.Registry{"fake": slow{fake, 3 * time.Second}}, 0)
		w.run(t)
		w.w.Bind(sb1)
		synctest.Wait()
		after(3 * time.Second)
		if s, ok := w.machines.Get(sb1.Name); !ok || s.Reach == nil {
			t.Fatalf("first binding: %+v", s)
		}
		w.w.Look(sb1.Name)
		synctest.Wait()
		moved := sb1
		moved.Machine = other.ID
		w.w.Bind(moved)
		after(3 * time.Second)
		if s, ok := w.machines.Get(sb1.Name); ok {
			t.Fatalf("old list reached the new host: %+v", s)
		}
		after(3 * time.Second)
		if s, ok := w.machines.Get(sb1.Name); !ok || s.State != model.MachineAsleep || s.Reach != nil {
			t.Fatalf("moved binding: %+v", s)
		}
	})
}
