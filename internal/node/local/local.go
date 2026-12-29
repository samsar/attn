// Package local is the node for this machine. It polls each harness
// through its adapter (internal/harness), faster while someone watches,
// merges what hooks report, reads the account's usage, and tracks the
// health of each, including when its view has gone stale.
package local

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/hook"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/textutil"
)

const (
	// watchedInterval paces observations while a client watches the board.
	watchedInterval = 2 * time.Second
	// recordLag is how long after the hooks of a turn's end its harness may
	// take to record it.
	recordLag = time.Second
	// idleInterval paces them otherwise: about 0.6% of a core.
	idleInterval = 15 * time.Second
	// launchSweepEvery is how often the node sweeps run files a pane never
	// read, besides at startup: an environment in one shouldn't stay on
	// disk until the next run.
	launchSweepEvery = 10 * time.Minute
	// freshFor is how recent an observation must be for Refresh to skip
	// making another.
	freshFor = 2 * time.Second
	// maxErrorRunes caps the error Health reports.
	maxErrorRunes = 200
)

// staleAfter is how long a successful poll's runs still count at a given
// cadence: three missed observations, never less than 10s.
func staleAfter(interval time.Duration) time.Duration {
	return max(3*interval, 10*time.Second)
}

// Options configure a Node beyond its harnesses.
type Options struct {
	Host string
	Log  *slog.Logger
	// Spool is the hook spool drained at every observation; empty for none.
	Spool string
	// Replies is the file that notes the replies the node put on a harness's
	// queue (queue.go), never what they say; empty notes them in memory alone.
	Replies string
	// Hangups is the file that notes what the runs being hung up have begun
	// (leftover.go); empty notes it in memory alone.
	Hangups string
	// Shares reports whether argv is the command line of a server that sessions
	// share, of any harness attn knows, which the node ends with no run that it was
	// begun in (harness.Kind's); nil for none.
	Shares func(argv []string) bool
	// Processes reads the machine's processes; nil for this machine's.
	Processes Processes
	// Runtime hosts the runs the node starts (attn new); nil starts none.
	Runtime Runtime
	// Served, set for the node attn node serve serves, makes it a host's
	// (served.go); nil for this Mac's.
	Served *Served
	// Unnamed reports whether config.yaml doesn't name harness, which attn runs as
	// it was found: its usage is fetched, which has it contact its provider, only
	// once attn's hooks are in it, or as you ask. nil names every one.
	Unnamed func(harness string) bool
	// Complete returns env, the environment a command of harness would have,
	// with what it needs beside it, for one whose adapter has no say in it
	// (harness.Completes); nil for harnesses that need nothing.
	Complete func(harness string, env []string) []string
}

// Node is the local node. Run owns the observation loop; every other
// method is safe to call from any goroutine.
type Node struct {
	// watches holds the node's view of each harness, in registry order.
	harnesses *harness.Registry
	watches   []*watch

	info  node.Info
	log   *slog.Logger
	spool hook.Spool

	changed chan struct{} // cap 1, signalled after every attempt
	kick    chan struct{} // cap 1: observe now
	wake    chan struct{} // cap 1: the cadence changed, reschedule

	mu       sync.Mutex
	watched  bool
	inFlight bool
	lastEnd  time.Time
	// lookAt and dueAt are when an observation is due whatever the cadence, zero
	// for none: by a hook (lookIn), and by the harnesses (Observation.Due). One
	// begun before then may miss what it is for, so neither stands for the other.
	lookAt, dueAt time.Time
	done          chan struct{} // closed when the attempt in flight (or the next) completes
	// staleAfter is how long after a harness's last success its runs still
	// count. It follows the slowest cadence since the last attempt ended,
	// so a node that just sped up isn't judged by a pace it hasn't had a
	// chance to keep.
	staleAfter time.Duration

	// seen holds the ids of hook events taken, oldest first in seenOrder,
	// so an event delivered both directly and via the spool is taken once.
	seen         map[string]struct{}
	seenOrder    []string
	spoolFailing bool
	// clockMoved is how far the wall clock had moved from boot time when
	// last logged (watchClock). Only the observation loop touches it.
	clockMoved time.Duration

	// refreshes are the usage refreshes running (usage.go), which Run waits
	// for before returning.
	refreshes sync.WaitGroup

	// samples holds, by process key, the last read of each process tree,
	// which the next read measures CPU against. reads dedupes concurrent
	// reads by run key.
	procs     Processes
	samplesMu sync.Mutex
	samples   map[string]sample
	reads     singleflight.Group
	// searches counts the searches of transcripts under way.
	searches atomic.Int32
	// spoken is what there is to index of each harness's conversations (said.go).
	spoken map[string]*spokenList

	replies *replyQueue // those on a harness's queue (queue.go)
	quits   *quits      // the hosted runs quitting (quit.go)
	typed   chan typed  // the replies to look for in their harness's record (guarded.go)
	hangups *hangups    // those being hung up (leftover.go)
	tells   *tells      // what a harness is told of an end (tellEnds)
	// emptied is the server that attn ended last, as it hosted nothing (EndIdle).
	emptied atomic.Value

	runtime  Runtime
	served   *Served                                     // Options.Served
	complete func(harness string, env []string) []string // Options.Complete
	shares   func(argv []string) bool                    // Options.Shares
	// loginRead says a served node has read the login shell's environment, and
	// told the harnesses.
	loginRead atomic.Bool
	told      atomic.Bool // SetTakes was called
	// Only the observation loop touches the fields below (host.go).
	// hosted maps run key to the runtime's run id, "" for runs it doesn't
	// host; shown maps run id to where a terminal showed it at the last
	// listing that answered. listAfter is when listing may resume after a
	// timeout; goneTmux, listErr and tmuxPID keep repeated log lines quiet.
	hosted map[string]string
	shown  map[string]model.Place
	// args holds what a resume carries of each unhosted interactive run's
	// arguments, by run key, read when first seen or soon after (move.go).
	args      map[string]runArgs
	listAfter time.Time
	goneTmux  string
	listErr   string
	tmuxPID   int
}

// watch is the node's view of one harness. The optional interfaces are
// nil where the adapter lacks them, except transcripts, which falls back
// to reading none. The node's mu guards the fields; the adapter's
// methods are safe to call from any goroutine.
type watch struct {
	h           harness.Harness
	hooked      harness.Hooked
	reported    harness.Listens
	served      harness.Served
	versioned   harness.Versioned
	authed      harness.Authed
	connected   harness.Connected
	transcripts harness.Transcripts
	meter       *meter // nil for a harness that meters nothing
	rules       harness.Rules
	log         *slog.Logger
	// signIn asks a served node to read the harness's sign-in again, and
	// taken says the Mac following it takes the harness (SetTakes).
	// signInEnded says one there ended since it was last read, and cutCheck
	// cuts the reading under way short (LookAtSignIn). signInAsks, under the
	// node's mu, are closed as a reading begun after them ends (AskSignIn).
	signIn      chan struct{}
	taken       atomic.Bool
	looked      bool // the look under way takes the harness in; the observation loop's alone
	signInEnded atomic.Bool
	cutCheck    atomic.Pointer[context.CancelFunc]
	signInAsks  []chan struct{}

	// health excludes staleness and hook health, which Snapshot judges.
	health node.HarnessHealth
	runs   []node.Run // from the last successful attempt

	// heard is what hooks said, by process key.
	heard map[string]*heard
	hooks model.Hooks
	// byProcess maps process key to run key for every known run, live or
	// held; bySession maps a conversation's session to its process key,
	// "" when two runs carry the same session.
	byProcess map[string]string
	bySession map[string]string
	// panes is the job each parked session shows, by the session's
	// process key (claims.go).
	panes map[string]node.Run
	// ending holds runs the poll stopped showing, kept for their exit, by
	// run key; ended holds runs that ended within forgetHeardAfter, by
	// process key; unclaimed holds hook events for no known run, oldest
	// first (claims.go).
	ending    map[string]ending
	ended     map[string]ended
	unclaimed []unclaimed
	// said is how vanished runs ended per the harness (Observation's
	// Exits), by run key, kept as long as heard is for ended runs.
	said map[string]saidExit
	// polled is what the last success saw each run doing, by run key;
	// polledAt is when that poll began.
	polled   map[string]doing
	polledAt time.Time
	// installed says the harness runs attn's hooks, as last seen.
	installed bool
	// waiting is what you do before the harness runs those that are in it, as
	// last seen; "" for one that waits for nothing. unsure is why nothing tells
	// that it runs them; "" where something does.
	waiting, unsure string
}

// saidExit is how a run ended per its harness, and when the node heard it.
type saidExit struct {
	exit model.Exit
	at   time.Time
}

func newWatch(h harness.Harness, log *slog.Logger) *watch {
	w := &watch{
		h:         h,
		log:       log,
		health:    node.HarnessHealth{Harness: h.ID()},
		heard:     map[string]*heard{},
		byProcess: map[string]string{},
		bySession: map[string]string{},
		panes:     map[string]node.Run{},
		ending:    map[string]ending{},
		ended:     map[string]ended{},
		said:      map[string]saidExit{},
		signIn:    make(chan struct{}, 1),
	}
	w.hooked, _ = h.(harness.Hooked)
	w.reported, _ = h.(harness.Listens)
	w.served, _ = h.(harness.Served)
	w.versioned, _ = h.(harness.Versioned)
	w.authed, _ = h.(harness.Authed)
	w.connected, _ = h.(harness.Connected)
	w.meter = newMeter(h)
	if w.hooked != nil {
		w.rules = w.hooked.Rules()
	}
	var ok bool
	if w.transcripts, ok = h.(harness.Transcripts); !ok {
		w.transcripts = noTranscripts{}
	}
	return w
}

// New returns the local node. Each harness has its own health, so one
// failing leaves the others' runs alone.
func New(harnesses *harness.Registry, opts Options) *Node {
	if opts.Processes == nil {
		opts.Processes = machine{}
	}
	if opts.Complete == nil {
		opts.Complete = func(_ string, env []string) []string { return env }
	}
	capabilities := []string{"runs", "conversations", "titles", "hooks", "usage", "processes", "transcripts"}
	if opts.Runtime != nil {
		capabilities = append(capabilities, "start")
	}
	// Off macOS there is no terminal app to focus a tab in, and no launchd.
	if platform.TerminalApps {
		capabilities = append(capabilities, "focus")
	}
	if platform.Launchd {
		capabilities = append(capabilities, "launchd")
	}
	spoken := spokenLists(harnesses.All())
	if len(spoken) > 0 {
		capabilities = append(capabilities, model.CapSaid)
	}
	n := &Node{
		harnesses: harnesses,
		spoken:    spoken,
		info: node.Info{
			ID:           "local",
			Host:         opts.Host,
			Harnesses:    harnesses.Info(),
			Capabilities: capabilities,
		},
		log:        opts.Log,
		spool:      hook.Spool{Path: opts.Spool},
		changed:    make(chan struct{}, 1),
		kick:       make(chan struct{}, 1),
		wake:       make(chan struct{}, 1),
		done:       make(chan struct{}),
		staleAfter: staleAfter(idleInterval),
		seen:       map[string]struct{}{},
		procs:      opts.Processes,
		samples:    map[string]sample{},
		replies:    newReplyQueue(opts.Replies, opts.Log),
		quits:      newQuits(),
		typed:      make(chan typed, 16),
		hangups:    newHangups(opts.Hangups, opts.Log),
		tells:      newTells(opts.Log),
		runtime:    opts.Runtime,
		served:     opts.Served,
		complete:   opts.Complete,
		shares:     opts.Shares,
		hosted:     map[string]string{},
		args:       map[string]runArgs{},
	}
	for _, h := range harnesses.All() {
		w := newWatch(h, opts.Log)
		if w.meter != nil && opts.Unnamed != nil {
			w.meter.unnamed = opts.Unnamed(h.ID())
		}
		n.watches = append(n.watches, w)
	}
	return n
}

// watchOf returns the watch of harness id, or nil.
func (n *Node) watchOf(id string) *watch {
	for _, w := range n.watches {
		if w.h.ID() == id {
			return w
		}
	}
	return nil
}

// runs is the runs of every harness's last success. Callers hold mu.
func (n *Node) runs() []node.Run {
	var out []node.Run
	for _, w := range n.watches {
		out = append(out, w.runs...)
	}
	return out
}

func (n *Node) Info() node.Info { return n.info }

// Harnesses gives the daemon what the node contract doesn't carry, such
// as the chief of staff's recipe (internal/chief), which runs only locally.
func (n *Node) Harnesses() *harness.Registry { return n.harnesses }

func (n *Node) Changed() <-chan struct{} { return n.changed }

// SetWatched sets the cadence. Starting to watch a node whose last
// observation is older than the watched interval observes at once. The
// change is signalled so readers see the new interval right away.
func (n *Node) SetWatched(watched bool) {
	n.mu.Lock()
	changed := n.watched != watched
	n.watched = watched
	n.staleAfter = max(n.staleAfter, staleAfter(n.interval()))
	n.mu.Unlock()
	if changed {
		signal(n.wake)
		signal(n.changed)
	}
}

// Refresh returns nil at once if an attempt ended within freshFor;
// otherwise it waits for the attempt in flight, or asks for one and waits
// for it.
func (n *Node) Refresh(ctx context.Context) error {
	n.mu.Lock()
	if !n.lastEnd.IsZero() && time.Since(n.lastEnd) < freshFor {
		n.mu.Unlock()
		return nil
	}
	done, inFlight := n.done, n.inFlight
	n.mu.Unlock()
	if !inFlight {
		signal(n.kick)
	}
	return closed(ctx, done)
}

// Look waits for an observation that began after the call, however recent the
// last one, and returns why the harness id couldn't be observed in it.
func (n *Node) Look(ctx context.Context, id string) error {
	w := n.watchOf(id)
	if w == nil {
		return fmt.Errorf("%w: %q", node.ErrNoHarness, id)
	}
	h, relists := w.h.(harness.Relists)
	if relists {
		h.Relist()
	}
	n.mu.Lock()
	done, inFlight := n.done, n.inFlight
	n.mu.Unlock()
	if inFlight {
		if err := closed(ctx, done); err != nil {
			return err
		}
		if relists {
			h.Relist() // for the next: this one may have been told before it came to the harness
		}
		n.mu.Lock()
		done = n.done
		n.mu.Unlock()
	}
	signal(n.kick)
	if err := closed(ctx, done); err != nil {
		return err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if w.health.LastError != "" {
		return fmt.Errorf("observe %s: %s", id, w.health.LastError)
	}
	return nil
}

// closed waits until done is closed, or ctx ends.
func closed(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Run observes until ctx ends: at once, then one interval after each
// attempt ends. Attempts never overlap; a kick or a cadence change
// reschedules the next one. It returns only after any usage refresh it
// began has ended, and leaves the requests still open, and the replies on a
// harness's queue, for the next node.
func (n *Node) Run(ctx context.Context) error {
	defer n.refreshes.Wait()
	defer n.leaveRequests()
	var following sync.WaitGroup
	defer following.Wait()
	n.mu.Lock()
	observed := n.done // closed as the first attempt ends
	n.mu.Unlock()
	following.Go(func() { n.followReplies(ctx, observed) })
	following.Go(func() { n.followQuits(ctx) })
	following.Go(func() { n.followTyped(ctx) })
	following.Go(func() {
		if closed(ctx, observed) == nil {
			n.followHangups(ctx)
		}
	})
	if n.served != nil {
		var signIns sync.WaitGroup
		defer signIns.Wait()
		signIns.Go(func() { n.watchSignIns(ctx) })
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	n.sweepLaunches()
	lastSweep := time.Now()
	for {
		n.mu.Lock()
		due := n.lastEnd.Add(n.interval())
		for _, at := range []time.Time{n.lookAt, n.dueAt} {
			if !at.IsZero() && at.Before(due) {
				due = at
			}
		}
		n.mu.Unlock()
		timer.Reset(max(time.Until(due), 0))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-n.wake:
			continue
		case <-n.kick:
		case <-timer.C:
		}
		n.attempt(ctx)
		if time.Since(lastSweep) >= launchSweepEvery {
			n.sweepLaunches()
			lastSweep = time.Now()
		}
	}
}

// sweepLaunches removes run files a pane never read, when the runtime
// keeps them.
func (n *Node) sweepLaunches() {
	s, ok := n.runtime.(interface{ SweepLaunches() error })
	if !ok {
		return
	}
	if err := s.SweepLaunches(); err != nil {
		n.log.Warn("sweep abandoned run files", "err", err)
	}
}

// interval is the current cadence. Callers hold mu.
func (n *Node) interval() time.Duration {
	if n.watched {
		return watchedInterval
	}
	return idleInterval
}

// attempt drains the hook spool, checks the clock, hooks and usage, then
// observes each harness once and records the outcomes. An attempt cut
// short by shutdown records nothing.
func (n *Node) attempt(ctx context.Context) {
	n.mu.Lock()
	n.inFlight = true
	now := time.Now()
	if !now.Before(n.lookAt) {
		n.lookAt = time.Time{}
	}
	if !now.Before(n.dueAt) {
		n.dueAt = time.Time{}
	}
	n.mu.Unlock()
	// This attempt answers any pending kick; its sender waits on done.
	select {
	case <-n.kick:
	default:
	}

	n.drainSpool()
	n.watchClock()
	n.watchHooks()
	n.watchUsage()
	n.refreshUsageIfDue(ctx)
	looks := make([]look, len(n.watches))
	var releaseProcs func()
	if len(n.watches) > 1 {
		releaseProcs = platform.ShareProcesses()
	}
	for i, w := range n.watches {
		if w.looked { // as this look began, whatever a Mac has told since
			looks[i] = w.observe(ctx)
		} else {
			n.letGo(w)
		}
	}
	if releaseProcs != nil {
		releaseProcs()
	}
	if ctx.Err() != nil {
		return
	}
	n.placeRuns(ctx, looks)

	n.mu.Lock()
	end := now
	for i, w := range n.watches {
		if looks[i].start.IsZero() { // not looked at
			continue
		}
		w.take(looks[i])
		if at := w.nextLook(looks[i]); !at.IsZero() && (n.dueAt.IsZero() || at.Before(n.dueAt)) {
			n.dueAt = at
		}
		if looks[i].end.After(end) {
			end = looks[i].end
		}
	}
	// The cadence runs from the end of the observations, not of placing,
	// which waits on tmux.
	n.inFlight, n.lastEnd = false, end
	n.staleAfter = staleAfter(n.interval())
	close(n.done)
	n.done = make(chan struct{})
	n.mu.Unlock()
	n.forgetSamples(end)
	// After every poll, one that changed nothing too: the control plane looks at
	// what time alone changes as it hears this, such as the chief's desk
	// (api.Server.Follow). A host's log keeps such polls off the wire (nodelog).
	signal(n.changed)
}

// nextLook includes a single follow-up when SessionEnd triggered a poll
// before the process left the harness's list. Keep showing it until the
// list confirms the exit. Ignore future hook timestamps.
func (w *watch) nextLook(l look) time.Time {
	due := l.obs.Due
	for _, r := range l.obs.Runs {
		g := w.heard[processKey(r)]
		if g == nil || g.exitAt.IsZero() || g.exitAt.After(l.end) {
			continue
		}
		at := g.exitAt.Add(recordLag)
		if at.After(l.start) && (due.IsZero() || at.Before(due)) {
			due = at
		}
	}
	return due
}

// look is one observation of a harness.
type look struct {
	obs        harness.Observation
	version    string
	err        error
	start, end time.Time
}

// observe polls w's harness once, with its installed version and its
// runs' background work. It runs commands and reads files, so callers
// must not hold mu.
func (w *watch) observe(ctx context.Context) look {
	l := look{start: time.Now()}
	l.obs, l.err = w.h.Observe(ctx)
	if l.err == nil && w.versioned != nil {
		l.version = w.versioned.InstalledVersion(l.obs.Path)
	}
	l.end = time.Now()
	if l.err == nil {
		// Copy, so the node owns the runs whatever the observer keeps.
		l.obs.Runs = slices.Clone(l.obs.Runs)
		w.readWork(l.obs.Runs)
	}
	return l
}

// placeRuns fills in hosting and resume arguments for the runs of every
// successful look, and takes out the Opening ones the node doesn't host. A
// failed harness's last runs are placed alongside, so their hosting and
// arguments aren't forgotten while it can't answer. Only the observation loop
// calls it.
func (n *Node) placeRuns(ctx context.Context, looks []look) {
	var all, kept []node.Run
	ok := false
	n.mu.Lock()
	for i, l := range looks {
		if l.err != nil {
			kept = append(kept, n.watches[i].runs...)
			continue
		}
		ok = true
		all = append(all, l.obs.Runs...)
	}
	n.mu.Unlock()
	if !ok {
		return
	}
	all = append(all, kept...)
	n.host(ctx, all)
	n.readArgs(all)
	for i := range looks {
		if looks[i].err == nil {
			all = all[copy(looks[i].obs.Runs, all):]
			looks[i].obs.Runs = slices.DeleteFunc(looks[i].obs.Runs, func(r node.Run) bool { return r.Opening && r.RunID == "" })
		}
	}
}

// take records l. A harness.NotYet is neither success nor failure: w
// keeps no runs until one succeeds, and its health says why. Callers
// hold mu.
func (w *watch) take(l look) {
	h := &w.health
	h.LastAttempt, h.LastDuration = l.end, l.end.Sub(l.start)
	if notYet, ok := errors.AsType[*harness.NotYet](l.err); ok {
		// Shown in the status, though no failure is counted.
		h.LastError, h.WarmingUntil = firstLine(notYet.Why), notYet.Until
		w.log.Debug("not observed yet", "harness", w.h.ID(), "why", notYet.Why)
		return
	}
	h.WarmingUntil = time.Time{}
	wasFailing := h.ConsecutiveFailures > 0
	if l.err == nil {
		if h.Missing() && l.obs.Path != "" {
			signal(w.signIn) // installed since it was last asked
		}
		if now := l.obs.Path; now != h.Path && !h.LastSuccess.IsZero() {
			w.log.Info("harness's CLI", "harness", w.h.ID(), "path", now, "was", h.Path)
		}
		h.LastSuccess, h.ConsecutiveFailures, h.FailingSince, h.LastError = l.end, 0, time.Time{}, ""
		h.Skipped, h.Ignored, h.Path, h.Version, h.ServerVersion = l.obs.Skipped, l.obs.Ignored, l.obs.Path, l.version, l.obs.ServerVersion
		h.Unseen = l.obs.Unseen
		w.follow(l.obs.Runs, l.start)
		w.hearExits(l.obs.Exits, l.start)
		w.hearStopped(l.obs.Stopped)
		w.expectHooks(l.obs.Runs, l.start, l.end)
		w.supersede(l.obs.Runs, l.start)
		w.recheckCompactions(l.obs.Runs)
		w.forgetHeard(l.end)
	} else {
		if h.ConsecutiveFailures == 0 {
			h.FailingSince = l.end
		}
		h.ConsecutiveFailures++
		h.LastError = firstLine(procutil.ExitCause(l.err))
	}
	switch {
	case l.err != nil && !wasFailing:
		w.log.Warn("poll failing", "harness", w.h.ID(), "err", procutil.ExitCause(l.err))
	case l.err == nil && wasFailing:
		w.log.Info("poll recovered", "harness", w.h.ID())
	default:
		w.log.Debug("observed", "harness", w.h.ID(), "runs", len(l.obs.Runs), "duration", l.end.Sub(l.start), "failures", h.ConsecutiveFailures)
	}
}

// hearExits records how the harness says vanished runs ended. Callers
// hold mu.
func (w *watch) hearExits(exits map[string]model.Exit, polled time.Time) {
	for key, exit := range exits {
		w.said[key] = saidExit{exit: exit, at: polled}
	}
}

// Snapshot returns each harness's runs, merged with hook reports, its
// health, and its account's usage. When a harness's last success is older
// than staleAfter, or every attempt has failed, its runs are unknown
// whatever hooks say: a quiet harness must never pass for a calm one, and
// only the poll says which runs are alive. Ended runs stay ended. Each
// harness is judged alone.
func (n *Node) Snapshot() node.Snapshot {
	// Before mu, since a reply's end is written to disk under the queue's own.
	replies := map[string][]node.ReplyEnd{}
	n.replies.ends(replies)
	n.mu.Lock()
	defer n.mu.Unlock()
	now := time.Now()
	snap := node.Snapshot{Exits: map[string]model.Exit{}, Usage: n.usageAt(now), Prompts: map[string][]node.Prompt{}, Replies: replies}
	for _, w := range n.watches {
		if n.off(w) { // whether or not the loop has let go of it yet
			snap.Health.Harnesses = append(snap.Health.Harnesses, node.HarnessHealth{Harness: w.h.ID()})
			continue
		}
		runs, h := w.snapshot(now, n.staleAfter)
		if w.meter != nil {
			h.Usage = w.meter.source
		}
		snap.Runs = append(snap.Runs, runs...)
		snap.Health.Harnesses = append(snap.Health.Harnesses, h)
		w.exits(snap.Exits)
		w.prompts(runs, snap.Prompts)
	}
	if snap.Runs == nil {
		snap.Runs = []node.Run{}
	}
	snap.Health.Interval = n.interval()
	return snap
}

// snapshot is w's runs and health at now. Callers hold mu.
func (w *watch) snapshot(now time.Time, staleAfter time.Duration) ([]node.Run, node.HarnessHealth) {
	h := w.health
	runs := make([]node.Run, 0, len(w.runs)+len(w.ending))
	runs = append(append(runs, w.runs...), w.held()...)
	h.Hooks = w.hooks
	h.Hooks.Installed, h.Hooks.Waiting, h.Hooks.Unsure = w.installed, w.waiting, w.unsure
	if r, ok := w.h.(harness.Reported); ok {
		reporting := r.Reporting()
		h.Hooks.Reporting = &reporting
	}

	h.Stale = (h.LastSuccess.IsZero() && h.ConsecutiveFailures > 0) ||
		(!h.LastSuccess.IsZero() && now.Sub(h.LastSuccess) > staleAfter)
	h.Warming = h.LastAttempt.Before(h.WarmingUntil) && now.Before(h.WarmingUntil.Add(staleAfter))
	if !h.Stale {
		h.Hooks.Quiet = w.mergeHooks(runs, now)
		for i := range runs {
			wordBackground(&runs[i])
		}
	} else {
		detail := "unknown: no poll result since " + h.LastSuccess.Local().Format(time.TimeOnly)
		if h.LastError != "" {
			detail = textutil.Clean("unknown: "+h.LastError, maxErrorRunes)
		}
		for i := range runs {
			if runs[i].Activity == model.ActivityEnded {
				continue
			}
			runs[i].Activity, runs[i].Because, runs[i].ChangedAt, runs[i].Detail, runs[i].Background, runs[i].ShellLeft = model.ActivityUnknown, "", time.Time{}, detail, false, false
		}
	}
	// Hooks' tab and submitted prompt apply even when the poll is stale.
	w.placeTabs(runs)
	return runs, h
}

// signal wakes whoever waits on ch without blocking; ch has room for one
// signal, and a pending one already says everything.
func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return textutil.Clean(line, maxErrorRunes)
}
