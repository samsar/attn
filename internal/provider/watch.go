package provider

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/model"
)

// The watcher's cadence: a provider is listed every minute while one of
// its hosts is connecting, or offline with its machine running, or
// unknown while lists name it; else every five; after a failure, after 1,
// 2, 4, then 8 minutes, or the provider's retry-after where longer, an
// hour at most; every 15 minutes while its breaker is open, or its
// retry-after where longer; and every 10 s through a look's burst. Each
// wait but the burst's moves by up to ±20%.
const (
	listSoon      = time.Minute
	listLater     = 5 * time.Minute
	probeEvery    = 15 * time.Minute
	maxRetryAfter = time.Hour
	burstEvery    = 10 * time.Second
	burstFor      = 2 * time.Minute
	// lookCoalesce is how close two looks are taken as one; dropEvery how
	// often a host leaving connected may list its provider.
	lookCoalesce = 10 * time.Second
	dropEvery    = time.Minute
	// breakAfter is how many failures in a row open the breaker.
	breakAfter = 5
	// markEvery is how often each provider's mark is looked for, which asks
	// the provider nothing.
	markEvery = time.Minute
	// missingAfter is how many good lists must lack a machine, the first
	// and the last at least missingOver apart, before it is missing.
	missingAfter = 3
	missingOver  = 10 * time.Minute
)

// backoff is the wait after each failure in a row, the last for every
// failure after it.
var backoff = []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute}

// WatchOptions are what a Watcher is made with.
type WatchOptions struct {
	// Machines is where it puts what it hears of each host's machine.
	Machines *Machines
	// Connection is a host's connection as the daemon holds it now.
	Connection func(host string) model.HostState
	// Marks say which providers attn made a machine with. One no host names
	// is asked anything only while it has a mark; with Marks nil, never.
	Marks Marks
	// Kept, where set, is told a provider's machines that this attn made
	// and no host of the set names, by id, as a good list changes them.
	Kept func(provider string, machines []Machine)
	Log  *slog.Logger
	// Every, where set, is how often each provider is listed while all is
	// well, and its mark looked for, in place of a minute or five and a
	// look's 10 s.
	Every time.Duration
	// Jitter moves a wait by up to ±20%; nil moves it at random.
	Jitter func(time.Duration) time.Duration
}

// Watcher lists each provider a host of the set names, but static and any
// this build lacks, at the cadence its hosts call for, and puts what each
// answer says of each host's machine into Machines; and each other one
// built in, every five minutes, while attn's mark says it may have a
// machine attn made. One goroutine lists each provider, so one that hangs
// stalls no other. By itself it only reads: a provider's Info once, its
// List, and the Reach of a machine it lists.
type Watcher struct {
	o         WatchOptions
	providers []*watched
	mu        sync.Mutex // protects byHost and pending edits during a list
	byHost    map[string]*watched
}

// watched is one provider as the watcher lists it: its calls, the hosts
// it holds, and what asks for a list now.
type watched struct {
	name    string
	calls   *Calls
	hosts   []binding
	names   []string          // the hosts' names, as bound
	pending map[string]string // host to machine, empty removes the binding
	edited  chan struct{}
	looks   chan string
	left    chan struct{}
	// holds is false once the provider's Info says a dial doesn't wake its
	// machines; until then a failing provider's hosts are held.
	holds atomic.Bool
	// markWhy is why its mark couldn't be read, while it can't.
	markWhy string
}

// Watcher is the set's watcher, made with o.
func (s *Set) Watcher(o WatchOptions) *Watcher {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Jitter == nil {
		o.Jitter = jitter
	}
	w := &Watcher{o: o, byHost: map[string]*watched{}}
	byName := map[string]*watched{}
	for _, c := range s.BuiltIn() {
		p := &watched{pending: map[string]string{}, edited: make(chan struct{}, 1), name: c.Name(), calls: c, looks: make(chan string, 1), left: make(chan struct{}, 1)}
		p.holds.Store(true)
		byName[p.name] = p
		w.providers = append(w.providers, p)
	}
	for _, host := range slices.Sorted(maps.Keys(s.hosts)) {
		b := s.hosts[host]
		if p := byName[b.provider]; p != nil {
			p.hosts, p.names = append(p.hosts, b), append(p.names, host)
			w.byHost[host] = p
		}
	}
	return w
}

// jitter is d moved at random by up to ±20%.
func jitter(d time.Duration) time.Duration {
	return d - d/5 + rand.N(2*d/5+1) //nolint:gosec // G404: a wait's jitter, not a secret
}

func (w *Watcher) watching(host string) *watched {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.byHost[host]
}

// Bind changes a single host without waiting for provider I/O. A host
// with just a name releases its machine. Ignore any result still in
// flight for the old binding, including a move within the same provider.
func (w *Watcher) Bind(h config.Host) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if old := w.byHost[h.Name]; old != nil {
		old.queue(h.Name, "")
		delete(w.byHost, h.Name)
	}
	w.o.Machines.forget(h.Name)
	for _, p := range w.providers {
		if p.name == h.Provider {
			w.byHost[h.Name] = p
			p.queue(h.Name, h.Machine)
			break
		}
	}
}

func (p *watched) queue(host, machine string) {
	p.pending[host] = machine
	select {
	case p.edited <- struct{}{}:
	default:
	}
}

// apply runs on the provider's own goroutine, between lists.
func (w *Watcher) apply(p *watched, r *round) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for host, machine := range p.pending {
		if i := slices.Index(p.names, host); i >= 0 {
			p.names = slices.Delete(p.names, i, i+1)
			p.hosts = slices.Delete(p.hosts, i, i+1)
		}
		if r != nil {
			delete(r.absent, host)
			delete(r.reach, host)
			if r.burstHost == host {
				r.burstHost = ""
			}
		}
		if machine != "" {
			p.names = append(p.names, host)
			p.hosts = append(p.hosts, binding{provider: p.name, machine: machine, calls: p.calls})
		}
	}
	clear(p.pending)
}

// Watches reports whether the watcher lists host's provider.
func (w *Watcher) Watches(host string) bool { return w.watching(host) != nil }

// Look asks for host's provider to be listed now, then every 10 s for two
// minutes at most while its machine is starting or missing. Looks within
// 10 s of each other are one. It reports false for a host it doesn't
// watch.
func (w *Watcher) Look(host string) bool {
	p := w.watching(host)
	if p == nil {
		return false
	}
	select {
	case p.looks <- host:
	default:
	}
	return true
}

// Left tells the watcher host left connected, which lists its provider
// within seconds, or, within a minute of the last drop's list, once that
// minute is up.
func (w *Watcher) Left(host string) {
	if p := w.watching(host); p != nil {
		select {
		case p.left <- struct{}{}:
		default:
		}
	}
}

// Holds reports whether host is held while its provider fails, the last
// state it gave running or not: a provider whose dial may wake a machine,
// or whose Info hasn't said yet.
func (w *Watcher) Holds(host string) bool {
	p := w.watching(host)
	return p == nil || p.holds.Load()
}

// Run lists every provider until ctx ends, each in a goroutine of its
// own.
func (w *Watcher) Run(ctx context.Context) {
	done := make(chan struct{}, len(w.providers))
	for _, p := range w.providers {
		go func() {
			defer func() { done <- struct{}{} }()
			w.watch(ctx, p)
		}()
	}
	for range w.providers {
		<-done
	}
}

// round is what the watcher keeps of a provider between lists.
type round struct {
	asked    time.Time // when the last list was asked
	failures int
	failing  string // the breaker's why while it is open
	// kept is the machines Kept was last told.
	kept []Machine
	// listed is every machine a list of this account has named; absent
	// each host's machine good lists have lacked; reach each host's last
	// reach.
	listed map[string]bool
	absent map[string]*absence
	reach  map[string]*Reach
	// lastLook and lastDrop are the last look and drop that listed, and
	// failingLook the last look that listed while the breaker was open;
	// dropDue is set while a drop waits for a list; burst the look's burst
	// under way, on burstHost, until burstEnds.
	lastLook, lastDrop, failingLook time.Time
	dropDue                         bool
	burstHost                       string
	burstEnds                       time.Time
}

// absence is good lists lacking a host's machine: how many, since the
// first, and whether it is declared missing.
type absence struct {
	lists    int
	first    time.Time
	declared bool
}

// watch follows p until ctx ends: where a host names it, at once; else
// only while attn has a mark of it, looking for one meanwhile.
func (w *Watcher) watch(ctx context.Context, p *watched) {
	looks := time.NewTicker(w.markLook())
	defer looks.Stop()
	for ctx.Err() == nil {
		if _, marked := w.marked(p); marked || len(p.names) > 0 {
			w.follow(ctx, p, looks.C)
			continue
		}
		select {
		case <-ctx.Done():
		case <-looks.C:
		case <-p.edited:
			w.apply(p, nil)
		}
	}
}

// markLook is how often a provider's mark is looked for.
func (w *Watcher) markLook() time.Duration { return cmp.Or(w.o.Every, markEvery) }

// marked is attn's mark of p, where it has one. Why it can't be read is
// logged once.
func (w *Watcher) marked(p *watched) (at time.Time, ok bool) {
	if w.o.Marks == nil {
		return time.Time{}, false
	}
	at, ok, err := w.o.Marks.At(p.name)
	why := ""
	if err != nil {
		why = err.Error()
	}
	if why != "" && why != p.markWhy {
		w.o.Log.Warn("can't tell whether attn made a machine with a provider", "provider", p.name, "err", err)
	}
	p.markWhy = why
	return at, ok
}

// follow lists p at once, then as its round says, until ctx ends or, where
// no host names p, until attn's mark of it is gone. A drop lists at once,
// or, within dropEvery of the last drop's list, once that is up, never
// later: the gate holds a host that left connected until a list asked
// since says how its machine is. While the breaker is open a drop lists
// nothing; the gate holds the host on the failure instead. A mark made
// since the last list, found at one of looks, lists at once too, unless
// that list failed.
func (w *Watcher) follow(ctx context.Context, p *watched, looks <-chan time.Time) {
	if info, err := p.calls.Info(ctx); err == nil {
		p.holds.Store(info.Facts.WakesOnDial)
	}
	r := &round{listed: map[string]bool{}, absent: map[string]*absence{}, reach: map[string]*Reach{}}
	timer := time.NewTimer(0)
	defer timer.Stop()
	next := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-p.edited:
			w.apply(p, r)
		case host := <-p.looks:
			if !r.look(host, time.Now()) {
				continue
			}
		case <-p.left:
			if r.failing != "" {
				continue
			}
			r.dropDue = true
			if due, now := r.lastDrop.Add(dropEvery), time.Now(); due.After(now) {
				if due.Before(next) {
					timer.Reset(due.Sub(now))
					next = due
				}
				continue
			}
		case <-looks:
			if at, marked := w.marked(p); !marked || !at.After(r.asked) || r.failures > 0 {
				continue
			}
		}
		if r.dropDue {
			r.lastDrop, r.dropDue = time.Now(), false
		}
		wait := w.list(ctx, p, r)
		if ctx.Err() != nil {
			return
		}
		if _, marked := w.marked(p); !marked && len(p.names) == 0 {
			w.keep(p, r, nil)
			return
		}
		timer.Reset(wait)
		next = time.Now().Add(wait)
	}
}

// look takes a look at host, unless one came within lookCoalesce, or,
// while the breaker is open, within probeEvery of one that listed then (a
// refused login is what fail2ban counts): it starts a burst on host,
// where none is under way.
func (r *round) look(host string, now time.Time) bool {
	switch {
	case !r.lastLook.IsZero() && now.Sub(r.lastLook) < lookCoalesce:
		return false
	case r.failing != "" && !r.failingLook.IsZero() && now.Sub(r.failingLook) < probeEvery:
		return false
	case r.failing != "":
		r.failingLook = now
	}
	r.lastLook = now
	if r.burstHost == "" || !now.Before(r.burstEnds) {
		r.burstHost, r.burstEnds = host, now.Add(burstFor)
	}
	return true
}

// list lists p once, puts what it says, and returns the wait before the
// next.
func (w *Watcher) list(ctx context.Context, p *watched, r *round) time.Duration {
	asked := time.Now()
	r.asked = asked
	machines, err := p.calls.List(ctx)
	switch {
	case ctx.Err() != nil:
		return 0
	case errors.Is(err, ErrNoSlot):
		w.o.Log.Info("provider list skipped: no slot within its time", "provider", p.name)
		wait := w.wellEvery(p, r)
		w.postponed(p, wait)
		return wait
	case err != nil:
		return w.failed(p, r, err)
	}
	if r.failing != "" {
		w.o.Log.Info("provider answering again", "provider", p.name)
	}
	r.failures, r.failing, r.failingLook = 0, "", time.Time{}
	w.heard(ctx, p, r, machines, asked)
	w.keep(p, r, p.unheld(machines))
	w.unmark(ctx, p, machines, asked)
	return w.wellEvery(p, r)
}

// unheld is the machines this attn made that no host names.
func (p *watched) unheld(machines []Machine) []Machine {
	var out []Machine
	for _, m := range machines {
		if m.Ours && !slices.ContainsFunc(p.hosts, func(b binding) bool { return b.machine == m.ID }) {
			out = append(out, m)
		}
	}
	return out
}

// unmark takes away attn's mark of p once machines, a good list asked at
// asked, came late enough to show what the mark was made for, and shows no
// machine of attn's.
func (w *Watcher) unmark(ctx context.Context, p *watched, machines []Machine, asked time.Time) {
	at, marked := w.marked(p)
	if !marked || asked.Sub(at) <= markKept || slices.ContainsFunc(machines, func(m Machine) bool { return m.Ours }) {
		return
	}
	if err := w.o.Marks.Clear(ctx, p.name, at); err != nil {
		w.o.Log.Warn("can't take away the mark of a provider attn has no machine with; the next list tries again", "provider", p.name, "err", err)
	}
}

// keep tells Kept of p's machines that no host names, where they changed
// in anything but how long they have been as they are.
func (w *Watcher) keep(p *watched, r *round, kept []Machine) {
	slices.SortFunc(kept, func(a, b Machine) int { return cmp.Compare(a.ID, b.ID) })
	if slices.EqualFunc(kept, r.kept, func(a, b Machine) bool {
		return a.ID == b.ID && a.State == b.State && a.Location == b.Location && a.Kind == b.Kind
	}) {
		return
	}
	r.kept = kept
	w.o.Log.Info("machines attn made that no host holds", "provider", p.name, "machines", len(kept))
	if w.o.Kept != nil {
		w.o.Kept(p.name, slices.Clone(kept))
	}
}

// failed counts a failed list, opens the breaker after breakAfter in a
// row or at once where it needs you, and returns the wait before the next
// list: the backoff, or a probe's while the breaker is open, or the
// provider's retry-after where longer. Each host's Seen says the provider
// is failing, or, before that, why its last list failed and when it is
// listed again, so a host held for a list says why it waits. A failure
// never changes a machine's state.
func (w *Watcher) failed(p *watched, r *round, err error) time.Duration {
	r.failures++
	if r.failing == "" && (r.failures >= breakAfter || TypeOf(err) == NeedsYou) {
		r.failing = err.Error()
		w.o.Log.Warn("provider failing; its hosts are held until it answers", "provider", p.name, "failures", r.failures,
			"error_type", string(TypeOf(err)), "why", r.failing)
	}
	wait := w.o.Jitter(backoff[min(r.failures, len(backoff))-1])
	if r.failing != "" {
		r.failing = err.Error()
		wait = w.o.Jitter(probeEvery)
	}
	if e, ok := errors.AsType[*Error](err); ok && e.RetryAfter > wait {
		wait = min(e.RetryAfter, maxRetryAfter)
	}
	for _, host := range p.names {
		seen, known := w.o.Machines.Get(host)
		switch {
		case r.failing != "":
			if !known {
				seen.State = model.MachineUnknown
			}
			seen.Failing, seen.ListFailed, seen.NextList = r.failing, "", time.Time{}
		case known:
			seen.ListFailed, seen.NextList = err.Error(), time.Now().Add(wait)
		default:
			continue
		}
		w.put(p, host, seen)
	}
	return wait
}

// postponed tells each host waiting on a failed list that the next is
// wait from now: a list skipped for want of a slot asked nothing, so the
// failure stands, but not its time.
func (w *Watcher) postponed(p *watched, wait time.Duration) {
	for _, host := range p.names {
		if seen, _ := w.o.Machines.Get(host); seen.ListFailed != "" {
			seen.NextList = time.Now().Add(wait)
			w.put(p, host, seen)
		}
	}
}

// heard puts what a good list, asked at asked, says of each host's
// machine: as listed, asking its reach where it runs or none is known;
// else as it was, until enough good lists of the same account have lacked
// it to call it missing. A list is dated by when it was asked, so one
// asked before a host dropped never says how its machine is since.
func (w *Watcher) heard(ctx context.Context, p *watched, r *round, machines []Machine, asked time.Time) {
	byID := make(map[string]Machine, len(machines))
	for _, m := range machines {
		byID[m.ID] = m
	}
	sameAccount := r.sameAccount(p, machines, byID)
	for i, host := range p.names {
		b := p.hosts[i]
		m, ok := byID[b.machine]
		if !ok {
			w.lacked(p, r, host, b.machine, sameAccount, asked)
			continue
		}
		delete(r.absent, host)
		if was, _ := w.o.Machines.Get(host); was.Unlisted {
			w.o.Log.Info("machine listed again", "host", host, "provider", p.name, "machine", b.machine)
		}
		if m.State == model.MachineRunning || r.reach[host] == nil {
			if reach, err := p.calls.Reach(ctx, host, b.machine); err == nil {
				r.reach[host] = &reach
			}
		}
		w.put(p, host, Seen{State: m.State, At: asked, Location: m.Location, Kind: m.Kind, Why: m.Why, Ours: m.Ours, Left: m.Left,
			Reach: r.reach[host]})
	}
}

// sameAccount reports whether machines, a good list, is of the account
// p's hosts are on: it names a host's machine, or one this attn made, or
// one such a list named before. Such a list's machines are kept as the
// account's; any other's never are, so lists through another account's key
// count for nothing however many come.
func (r *round) sameAccount(p *watched, machines []Machine, byID map[string]Machine) bool {
	const maxListedMachines = 512
	held := slices.ContainsFunc(p.hosts, func(b binding) bool {
		_, ok := byID[b.machine]
		return ok
	})
	anchored := held || slices.ContainsFunc(machines, func(m Machine) bool { return m.Ours || r.listed[m.ID] })
	if anchored {
		if len(r.listed)+len(machines) > maxListedMachines {
			rebuilt := make(map[string]bool, len(machines)+len(p.hosts))
			for _, b := range p.hosts {
				if r.listed[b.machine] {
					rebuilt[b.machine] = true
				}
			}
			r.listed = rebuilt
		}
		for _, m := range machines {
			if len(r.listed) >= maxListedMachines {
				break
			}
			r.listed[m.ID] = true
		}
	}
	return anchored
}

// lacked counts a good list lacking host's machine, where it is of the
// same account, and calls it missing once missingAfter such lists over
// missingOver have lacked it. Meanwhile it is as it was: unknown where
// never listed, and unlisted while unknown, which the log says once, as
// it slows the provider's cadence.
func (w *Watcher) lacked(p *watched, r *round, host, machine string, sameAccount bool, now time.Time) {
	seen, known := w.o.Machines.Get(host)
	if !known {
		seen = Seen{State: model.MachineUnknown}
	}
	wasUnlisted := seen.Unlisted
	seen.At, seen.Failing, seen.ListFailed, seen.NextList = now, "", "", time.Time{}
	a := r.absent[host]
	if sameAccount {
		if a == nil {
			a = &absence{first: now}
			r.absent[host] = a
		}
		a.lists++
	}
	if a != nil && (a.declared || a.lists >= missingAfter && now.Sub(a.first) >= missingOver) {
		if !a.declared {
			w.o.Log.Warn("machine missing", "host", host, "provider", p.name, "machine", machine, "lists", a.lists,
				"over", now.Sub(a.first).Round(time.Second).String())
		}
		a.declared = true
		seen.State, seen.Why = model.MachineMissing, ""
	}
	seen.Unlisted = seen.State == model.MachineUnknown
	if seen.Unlisted && !wasUnlisted {
		w.o.Log.Info("machine unlisted", "host", host, "provider", p.name, "machine", machine)
	}
	w.put(p, host, seen)
}

// put puts seen as host's, logging a change of its machine's state.
func (w *Watcher) put(p *watched, host string, seen Seen) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, stale := p.pending[host]; stale || w.byHost[host] != p {
		return
	}
	was, known := w.o.Machines.Get(host)
	if !known || was.State != seen.State {
		w.o.Log.Info("machine state", "host", host, "provider", p.name, "from", string(was.State), "to", string(seen.State))
	}
	w.o.Machines.Put(host, seen)
}

// wellEvery is the wait after a good list: through a look's burst while
// its machine is starting or missing, 10 s; with a host connecting, or
// offline with its machine running, or unknown while lists name it, a
// minute; else five, as asleep, stopped and missing change only when
// someone acts, an unlisted machine won't come back by listing sooner, and
// a machine no host holds only waits for you.
// Every replaces each where set.
func (w *Watcher) wellEvery(p *watched, r *round) time.Duration {
	if r.burstHost != "" {
		seen, _ := w.o.Machines.Get(r.burstHost)
		if time.Now().Before(r.burstEnds) && (seen.State == model.MachineStarting || seen.State == model.MachineMissing) {
			return cmp.Or(w.o.Every, burstEvery)
		}
		r.burstHost = ""
	}
	if w.o.Every > 0 {
		return w.o.Every
	}
	for _, host := range p.names {
		seen, _ := w.o.Machines.Get(host)
		switch w.o.Connection(host) {
		case model.HostConnecting:
			return w.o.Jitter(listSoon)
		case model.HostOffline:
			if seen.State == model.MachineRunning || (seen.State == model.MachineUnknown || seen.State == "") && !seen.Unlisted {
				return w.o.Jitter(listSoon)
			}
		case model.HostConnected, model.HostRefused, model.HostUpgrading:
		}
	}
	return w.o.Jitter(listLater)
}
