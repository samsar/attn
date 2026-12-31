package local

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// fakeRuntime is attn's tmux as the test sets it up. listDelay and
// clientsDelay are how long each listing takes, unless its context ends
// first.
type fakeRuntime struct {
	mu           sync.Mutex
	sessions     []tmux.Session
	viewers      []tmux.Viewer
	client       tmux.Client
	listErr      error
	clientsErr   error
	listDelay    time.Duration
	clientsDelay time.Duration
	createErr    error
	created      []tmux.Spec
	respawnErr   error
	respawned    []tmux.Spec
	hasErr       error
	lists        int
	sweeps       int
	clientLists  int
	sendErr      error
	sent         []string
	took         []string // runs, once for each Took
	killErr      error
	killed       []string
	// quits are the runs whose program quits on ctrl+c, by how many it takes:
	// none is enough for 0. pressed is when each got one, as "id pid". endingErr
	// and interruptErr fail Ending and Interrupt.
	quits        map[string]int
	endingErr    error
	pressed      map[string][]time.Time
	interruptErr error
	// pressTakes is how long each ctrl+c takes tmux; with dials, one that the limit
	// cuts short is told as a dial is, which finds no server. killing is called as a
	// run is hung up, and hungUp once that has gone well.
	pressTakes      time.Duration
	dials           bool
	killing, hungUp func()
	// hinted records each SetHints call.
	hinted   []map[string]string
	hintErr  error
	sweepErr error
	// lines records each SetStatusLines setting.
	lines    []model.StatusLine
	linesErr error
	// idle says EndIdle ends the server, which it then lists as none.
	idle bool
	// answering is the server Has reports, when not fakeServer.
	answering tmux.Host
	// notes records each SetNote call as "id note".
	lastKey    time.Time
	lastKeyErr error
	notes      []string
	noteErr    error
	// rests records what AtRest and SendAtRest were asked, each failing with
	// restErr.
	rests   []string
	restErr error
}

// The node sweeps abandoned run files through the runtime's optional
// sweeper at startup and every launchSweepEvery, and a failing sweep is a
// warning, not the end of the loop.
func TestNodeSweepsLaunches(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{}
		rt := &fakeRuntime{}
		var logs syncBuffer
		n := newNode(obs, Options{Runtime: rt, Log: slog.New(slog.NewJSONHandler(&logs, nil))})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			n.Run(ctx)
		}()
		synctest.Wait()
		if got := rt.swept(); got != 1 {
			t.Fatalf("sweeps at startup = %d, want 1", got)
		}
		rt.mu.Lock()
		rt.sweepErr = errors.New("boom")
		rt.mu.Unlock()
		time.Sleep(launchSweepEvery + 30*time.Second)
		synctest.Wait()
		if got := rt.swept(); got < 2 {
			t.Fatalf("sweeps after %s = %d, want at least 2", launchSweepEvery, got)
		}
		if !strings.Contains(logs.String(), "sweep abandoned run files") {
			t.Errorf("no sweep warning in:\n%s", logs.String())
		}
		cancel()
		<-done
	})
}

// fakeServer is the server fakeRuntime's runs are on.
var fakeServer = tmux.Host{PID: 7, Started: time.Unix(1791858682, 0)}

func (r *fakeRuntime) Create(_ context.Context, spec tmux.Spec) (tmux.Host, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.created = append(r.created, spec)
	if r.createErr != nil {
		return tmux.Host{}, r.createErr
	}
	return fakeServer, nil
}

// Respawn records spec and leaves the session as it is, for the test to
// give it a new process.
func (r *fakeRuntime) Respawn(_ context.Context, spec tmux.Spec) (tmux.Host, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.respawned = append(r.respawned, spec)
	if r.respawnErr != nil {
		return tmux.Host{}, r.respawnErr
	}
	return fakeServer, nil
}

func (r *fakeRuntime) Has(_ context.Context, id string) (tmux.Host, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hasErr != nil {
		return tmux.Host{}, false, r.hasErr
	}
	return cmp.Or(r.answering, fakeServer), slices.ContainsFunc(r.sessions, func(s tmux.Session) bool { return s.ID == id }), nil
}

// SweepLaunches records a sweep of abandoned run files.
func (r *fakeRuntime) SweepLaunches() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sweeps++
	return r.sweepErr
}

// swept returns how many sweeps ran.
func (r *fakeRuntime) swept() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sweeps
}

func (r *fakeRuntime) List(ctx context.Context) (tmux.Listing, error) {
	r.mu.Lock()
	r.lists++
	delay, err := r.listDelay, r.listErr
	l := tmux.Listing{Host: fakeServer, Version: "3.8", Client: r.client, Sessions: slices.Clone(r.sessions)}
	r.mu.Unlock()
	if werr := answer(ctx, delay); werr != nil {
		return tmux.Listing{}, fmt.Errorf("list attn's tmux: interrupted: %w", werr)
	}
	if err != nil {
		return tmux.Listing{}, err
	}
	return l, nil
}

func (r *fakeRuntime) Clients(ctx context.Context) ([]tmux.Viewer, error) {
	r.mu.Lock()
	r.clientLists++
	delay, err, viewers := r.clientsDelay, r.clientsErr, slices.Clone(r.viewers)
	r.mu.Unlock()
	if werr := answer(ctx, delay); werr != nil {
		return nil, fmt.Errorf("list the terminals showing attn's tmux: interrupted: %w", werr)
	}
	if err != nil {
		return nil, err
	}
	return viewers, nil
}

// answer waits delay, like a slow tmux, or until ctx ends.
func answer(ctx context.Context, delay time.Duration) error {
	if delay == 0 {
		return nil
	}
	t := time.NewTimer(delay)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (r *fakeRuntime) Send(_ context.Context, id, text string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, id+" "+text)
	return r.sendErr
}

func (r *fakeRuntime) SendGuarded(ctx context.Context, id, text string, look func(context.Context, bool) error) error {
	if err := look(ctx, false); err != nil {
		return err
	}
	if err := look(ctx, true); err != nil {
		return fmt.Errorf("%w: %w", tmux.ErrNoEnter, err)
	}
	return r.Send(ctx, id, text)
}

func (r *fakeRuntime) Took(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.took = append(r.took, id)
	return nil
}

func (r *fakeRuntime) Kill(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.killed = append(r.killed, id)
	if r.killing != nil {
		r.killing()
	}
	if r.killErr != nil {
		return r.killErr
	}
	r.sessions = slices.DeleteFunc(r.sessions, func(s tmux.Session) bool { return s.ID == id })
	if r.hungUp != nil {
		r.hungUp()
	}
	return nil
}

func (r *fakeRuntime) Ending(_ context.Context, id string) (tmux.Ending, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	i := slices.IndexFunc(r.sessions, func(s tmux.Session) bool { return s.ID == id })
	if i < 0 || r.endingErr != nil {
		return tmux.Ending{}, cmp.Or(r.endingErr, tmux.ErrNoSession)
	}
	_, quits := r.quits[id]
	return tmux.Ending{Host: fakeServer, PID: r.sessions[i].PID, Quits: quits}, nil
}

// Interrupt ends a run that quits with the last ctrl+c it takes; one that is
// restarted has its next process at once.
func (r *fakeRuntime) Interrupt(ctx context.Context, id string, pid int) error {
	if by, ok := ctx.Deadline(); ok && r.dials && time.Until(by) < r.pressTakes {
		time.Sleep(time.Until(by))
		return tmux.ErrNoServer
	}
	if err := answer(ctx, r.pressTakes); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	i := slices.IndexFunc(r.sessions, func(s tmux.Session) bool { return s.ID == id })
	switch {
	case r.interruptErr != nil:
		return r.interruptErr
	case i < 0:
		return tmux.ErrNoSession
	case pid != 0 && r.sessions[i].PID != pid:
		return tmux.ErrReplaced
	}
	if r.pressed == nil {
		r.pressed = map[string][]time.Time{}
	}
	key := fmt.Sprintf("%s %d", id, pid)
	r.pressed[key] = append(r.pressed[key], time.Now())
	if n := r.quits[id]; n == 0 || len(r.pressed[key]) != n {
		return nil
	}
	r.replaced(i, pid)
	return nil
}

func (r *fakeRuntime) HangUp(_ context.Context, id string, pid int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.killed = append(r.killed, fmt.Sprintf("%s %d", id, pid))
	i := slices.IndexFunc(r.sessions, func(s tmux.Session) bool { return s.ID == id && s.PID == pid })
	switch {
	case r.killErr != nil:
		return r.killErr
	case i < 0:
		return tmux.ErrReplaced
	}
	r.replaced(i, pid)
	if r.hungUp != nil {
		r.hungUp()
	}
	return nil
}

// replaced ends the process of session i: the run with it, unless it was
// asked of pid alone, whose place the next process takes. Callers hold mu.
func (r *fakeRuntime) replaced(i, pid int) {
	if pid == 0 {
		r.sessions = slices.Delete(slices.Clone(r.sessions), i, i+1)
		return
	}
	r.sessions = slices.Clone(r.sessions)
	r.sessions[i].PID = pid + 1
}

// presses is how long after since each ctrl+c came that key ("id pid") got.
func (r *fakeRuntime) presses(key string, since time.Time) []time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]time.Duration, 0, len(r.pressed[key]))
	for _, at := range r.pressed[key] {
		out = append(out, at.Sub(since))
	}
	return out
}

// hangups are the runs that got a hangup, and the processes, as "id pid".
func (r *fakeRuntime) hangups() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.killed)
}

func (r *fakeRuntime) SetHints(_ context.Context, hints map[string]string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hinted = append(r.hinted, maps.Clone(hints))
	return r.hintErr
}

func (r *fakeRuntime) SetStatusLines(_ context.Context, setting model.StatusLine, _ model.View) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, setting)
	return r.linesErr
}

func (r *fakeRuntime) LastKey(context.Context, string) (time.Time, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lastKey, r.lastKeyErr
}

func (r *fakeRuntime) SetNote(_ context.Context, id, note string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notes = append(r.notes, id+" "+note)
	return r.noteErr
}

func (r *fakeRuntime) AtRest(_ context.Context, id string, rest tmux.Rest) error {
	return r.SendAtRest(context.Background(), id, "", rest)
}

func (r *fakeRuntime) SendAtRest(_ context.Context, id, text string, rest tmux.Rest) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rests = append(r.rests, strings.TrimSpace(fmt.Sprint(id, " ", rest.Quiet, " ", text)))
	return r.restErr
}

func (*fakeRuntime) Empty(context.Context, string, time.Time, time.Time) (bool, error) {
	return true, nil
}

func (*fakeRuntime) Answered(context.Context, string, time.Time) error { return nil }

func (r *fakeRuntime) EndIdle(context.Context) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.idle || len(r.sessions) > 0 {
		return false, nil
	}
	r.listErr = tmux.ErrNoServer
	return true, nil
}

func (r *fakeRuntime) host(s ...tmux.Session) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sessions = s
}

func (r *fakeRuntime) show(v ...tmux.Viewer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.viewers = v
}

func (r *fakeRuntime) listCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lists
}

func (r *fakeRuntime) clientsCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.clientLists
}

func inTmux(key string, pid int) node.Run {
	return node.Run{Key: key, PID: pid, Kind: model.KindInteractive, Terminal: model.TerminalTmux, Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone}
}

func runIDs(n *Node) map[string]string {
	ids := map[string]string{}
	for _, r := range n.Snapshot().Runs {
		ids[r.Key] = r.RunID
	}
	return ids
}

// Each run is placed once; the runtime is listed again for an unplaced
// run in tmux and at each poll while a hosted run lives, and a failed
// listing places nothing. A run in your own tmux costs one listing.
func TestHost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := &fakeRuntime{}
		rt.host(tmux.Session{ID: "r-1", PID: 42})
		job := inTmux("bg:7c0ffee1", 42)
		job.Kind = model.KindBackground
		iterm := inTmux("pid:44:1", 44)
		iterm.Terminal = model.TerminalITerm2
		obs := &fakeObserver{runs: []node.Run{inTmux("pid:42:1", 42), inTmux("pid:43:1", 43), iterm, job}}
		n := startWith(t, obs, Options{Runtime: rt, Log: slog.New(slog.DiscardHandler)})
		want := map[string]string{"pid:42:1": "r-1", "pid:43:1": "", "pid:44:1": "", "bg:7c0ffee1": ""}
		if got := runIDs(n); !maps.Equal(got, want) || rt.listCount() != 1 {
			t.Errorf("run ids %v after %d listings, want %v after one", got, rt.listCount(), want)
		}

		n.SetWatched(true)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if got := runIDs(n); !maps.Equal(got, want) || rt.listCount() != 2 {
			t.Errorf("a poll later: %v after %d listings, want %v after 2: it hosts a run", got, rt.listCount(), want)
		}

		// A new run is placed at the poll that sees it; a failed listing
		// is retried at the next.
		rt.mu.Lock()
		rt.listErr = errors.New("tmux: exit status 1")
		rt.mu.Unlock()
		obs.setRuns(inTmux("pid:42:1", 42), inTmux("pid:45:1", 45))
		rt.host(tmux.Session{ID: "r-1", PID: 42}, tmux.Session{ID: "r-2", PID: 45})
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if got := runIDs(n); !maps.Equal(got, map[string]string{"pid:42:1": "r-1", "pid:45:1": ""}) {
			t.Errorf("with the listing failing: %v", got)
		}
		rt.mu.Lock()
		rt.listErr = nil
		rt.mu.Unlock()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if got := runIDs(n); !maps.Equal(got, map[string]string{"pid:42:1": "r-1", "pid:45:1": "r-2"}) || rt.listCount() != 4 {
			t.Errorf("listed again: %v after %d listings, want both placed after 4", got, rt.listCount())
		}

		// No server: no run in tmux is attn's.
		rt.mu.Lock()
		rt.listErr = tmux.ErrNoServer
		rt.mu.Unlock()
		obs.setRuns(inTmux("pid:46:1", 46))
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if got := runIDs(n); !maps.Equal(got, map[string]string{"pid:46:1": ""}) {
			t.Errorf("no server: %v", got)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if rt.listCount() != 5 {
			t.Errorf("%d listings, want 5: a run placed as none of attn's isn't asked about again", rt.listCount())
		}
	})
}

// A run that a pane's process launched is that pane's, as an npm install's codex
// launches the real one, through a shell or not; one of a pane that is a run
// already isn't, nor what a run launched, nor one of your own tmux. A look that can't list the processes leaves it for the next.
func TestHostPlacesALaunchedRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := &fakeRuntime{}
		rt.host(tmux.Session{ID: "r-1", PID: 42}, tmux.Session{ID: "r-2", PID: 60}, tmux.Session{ID: "r-3", PID: 50})
		procs := &fakeProcesses{
			procs: []platform.Proc{
				{PID: 42, PPID: 7}, {PID: 43, PPID: 42}, {PID: 44, PPID: 43}, {PID: 45, PPID: 44},
				{PID: 50, PPID: 7}, {PID: 51, PPID: 50}, {PID: 52, PPID: 51}, {PID: 53, PPID: 52},
				{PID: 60, PPID: 7}, {PID: 61, PPID: 60}, {PID: 71, PPID: 70}, {PID: 80, PPID: 81}, {PID: 81, PPID: 80},
			},
			listErr: errors.New("no"),
		}
		obs := &fakeObserver{runs: []node.Run{
			inTmux("pid:43:1", 43), inTmux("pid:45:1", 45), inTmux("pid:53:1", 53),
			inTmux("pid:60:1", 60), inTmux("pid:61:1", 61), inTmux("pid:71:1", 71), inTmux("pid:80:1", 80),
		}}
		n := startWith(t, obs, Options{Runtime: rt, Processes: procs})
		want := map[string]string{"pid:43:1": "", "pid:45:1": "", "pid:53:1": "", "pid:60:1": "r-2", "pid:61:1": "", "pid:71:1": "", "pid:80:1": ""}
		if got := runIDs(n); !maps.Equal(got, want) {
			t.Errorf("with no list of processes: %v, want %v", got, want)
		}
		procs.fail(nil)
		n.SetWatched(true)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		want["pid:43:1"], want["pid:53:1"] = "r-1", "r-3"
		if got := runIDs(n); !maps.Equal(got, want) {
			t.Errorf("with one: %v, want %v", got, want)
		}
	})
}

// A process that attn replaced in its pane stays that run's until it has exited, beside
// the new one.
func TestHostKeepsAReplacedProcessInItsRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt, obs := &fakeRuntime{}, &fakeObserver{runs: []node.Run{inTmux("pid:42:1", 42)}}
		rt.host(tmux.Session{ID: "r-1", PID: 42})
		n := startWith(t, obs, Options{Runtime: rt})
		rt.host(tmux.Session{ID: "r-1", PID: 43})
		obs.setRuns(inTmux("pid:42:1", 42), inTmux("pid:43:1", 43))
		poll(t, n)
		if got, want := runIDs(n), map[string]string{"pid:42:1": "r-1", "pid:43:1": "r-1"}; !maps.Equal(got, want) {
			t.Errorf("as it exits: %v, want %v", got, want)
		}
	})
}

// A run that has no conversation yet, as it asks you something first, is shown
// where attn hosts it alone.
func TestHostShowsTheOpeningItHosts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := &fakeRuntime{}
		rt.host(tmux.Session{ID: "r-1", PID: 42})
		hosted, inYourTmux, inATerminal := inTmux("pid:42:1", 42), inTmux("pid:43:1", 43), inTmux("pid:44:1", 44)
		inATerminal.Terminal = model.TerminalGhostty
		hosted.Opening, inYourTmux.Opening, inATerminal.Opening = true, true, true
		n := startWith(t, &fakeObserver{runs: []node.Run{inYourTmux, hosted, inATerminal, inTmux("pid:45:1", 45)}}, Options{Runtime: rt})
		if got, want := runIDs(n), map[string]string{"pid:42:1": "r-1", "pid:45:1": ""}; !maps.Equal(got, want) {
			t.Errorf("shown %v, want %v", got, want)
		}
	})
}

// parkedIn is background job job, parked by session pid (paneKey) in
// terminal.
func parkedIn(job, paneKey string, pid int, terminal model.Terminal) node.Run {
	return node.Run{
		Key: job, PID: 7000, Kind: model.KindBackground, Terminal: terminal, Activity: model.ActivityRunning,
		Pane: node.Pane{Key: paneKey, PID: pid, SessionID: "session-" + paneKey},
	}
}

// panes is the pane of each of the node's runs that has one, by run key.
func panes(n *Node) map[string]node.Pane {
	out := map[string]node.Pane{}
	for _, r := range n.Snapshot().Runs {
		if r.Pane.Key != "" {
			out[r.Key] = node.Pane{RunID: r.Pane.RunID, Attached: r.Pane.Attached, AttachedIn: r.Pane.AttachedIn}
		}
	}
	return out
}

// A job's pane in attn's tmux carries its run id and terminal, as a hosted
// run does, while the job itself has none (its process is Claude's). A
// pane in your own tmux or a terminal app is not attn's. The pane is found
// once and ends with its job, after which the runtime isn't listed for it.
func TestHostPlacesAJobsPane(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := &fakeRuntime{}
		rt.host(tmux.Session{ID: "r-1", PID: 42, Attached: true}, tmux.Session{ID: "r-2", PID: 43})
		rt.show(tmux.Viewer{TTY: "/dev/ttys004", PID: 900, Run: "r-1"})
		var log bytes.Buffer
		obs := &fakeObserver{runs: []node.Run{inTmux("pid:42:1", 42)}}
		n := startWith(t, obs, Options{Runtime: rt, Log: slog.New(slog.NewTextHandler(&log, nil))})
		n.SetWatched(true)
		poll := func() {
			time.Sleep(2 * time.Second)
			synctest.Wait()
		}
		if ids := runIDs(n); ids["pid:42:1"] != "r-1" {
			t.Fatalf("run ids %v; want the session hosted before it parks", ids)
		}

		obs.setRuns(
			parkedIn("bg:0a1b2c3d", "pid:42:1", 42, model.TerminalTmux),
			parkedIn("bg:1a1b2c3d", "pid:44:1", 44, model.TerminalTmux),
			parkedIn("bg:2a1b2c3d", "pid:45:1", 45, model.TerminalITerm2),
		)
		poll()
		want := map[string]node.Pane{
			"bg:0a1b2c3d": {RunID: "r-1", Attached: true, AttachedIn: model.PlaceTab},
			"bg:1a1b2c3d": {},
			"bg:2a1b2c3d": {},
		}
		if got := panes(n); !maps.Equal(got, want) {
			t.Errorf("panes %+v, want %+v", got, want)
		}
		if ids := runIDs(n); !maps.Equal(ids, map[string]string{"bg:0a1b2c3d": "", "bg:1a1b2c3d": "", "bg:2a1b2c3d": ""}) {
			t.Errorf("run ids %v; want none: a job's process is Claude's", ids)
		}

		// The terminal detaches from the pane's run.
		rt.host(tmux.Session{ID: "r-1", PID: 42}, tmux.Session{ID: "r-2", PID: 43})
		rt.show()
		poll()
		want["bg:0a1b2c3d"] = node.Pane{RunID: "r-1"}
		if got := panes(n); !maps.Equal(got, want) {
			t.Errorf("detached: panes %+v, want %+v", got, want)
		}
		found, ended := `msg="found a run attn hosts" run=r-1 pid=42`, `msg="a run attn hosts ended" run=r-1`
		if strings.Count(log.String(), found) != 1 || strings.Contains(log.String(), ended) {
			t.Errorf("the session that parked the job was found again, or ended:\n%s", log.String())
		}

		// The job ends, and its pane with it.
		obs.setRuns(parkedIn("bg:2a1b2c3d", "pid:45:1", 45, model.TerminalITerm2))
		poll()
		listed := rt.listCount()
		poll()
		if rt.listCount() != listed || strings.Count(log.String(), ended) != 1 {
			t.Errorf("%d listings, then %d; want none for the ended job's pane, which ended once:\n%s", listed, rt.listCount(), log.String())
		}
	})
}

// somewhere is what attached reports for a run shown in no known place.
const somewhere model.Place = "(attached)"

// attached maps each run key to where a terminal shows it: "" for none,
// somewhere when unknown. A place set on an unattached run fails the test.
func attached(t *testing.T, n *Node) map[string]model.Place {
	t.Helper()
	shown := map[string]model.Place{}
	for _, r := range n.Snapshot().Runs {
		switch {
		case r.AttachedIn != "" && !r.Attached:
			t.Errorf("%s in a %s, but not attached", r.Key, r.AttachedIn)
		case r.Attached && r.AttachedIn == "":
			shown[r.Key] = somewhere
		default:
			shown[r.Key] = r.AttachedIn
		}
	}
	return shown
}

// A hosted run reports a board's split, a board's own tab, or a tab for
// any other terminal; an adopted run never does. A failed listing keeps
// what the last good one saw. Terminals are listed only while one shows a
// run.
func TestHostSaysWhereATerminalShowsARun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := &fakeRuntime{}
		rt.host(tmux.Session{ID: "r-1", PID: 42, Attached: true}, tmux.Session{ID: "r-2", PID: 43})
		rt.show(tmux.Viewer{TTY: "/dev/ttys004", PID: 900, Run: "r-1"})
		iterm := inTmux("pid:44:1", 44)
		iterm.Terminal = model.TerminalITerm2
		obs := &fakeObserver{runs: []node.Run{inTmux("pid:42:1", 42), inTmux("pid:43:1", 43), iterm}}
		n := startWith(t, obs, Options{Runtime: rt, Log: slog.New(slog.DiscardHandler)})
		n.SetWatched(true)
		poll := func() {
			time.Sleep(2 * time.Second)
			synctest.Wait()
		}
		if got, want := attached(t, n), map[string]model.Place{"pid:42:1": model.PlaceTab, "pid:43:1": "", "pid:44:1": ""}; !maps.Equal(got, want) {
			t.Errorf("attached %v, want %v", got, want)
		}

		// A terminal moves to the other run, as b moves the board's split.
		rt.host(tmux.Session{ID: "r-1", PID: 42}, tmux.Session{ID: "r-2", PID: 43, Attached: true})
		rt.show(tmux.Viewer{TTY: "/dev/ttys004", PID: 900, Run: "r-2", Beside: "/dev/ttys001"})
		poll()
		if got, want := attached(t, n), map[string]model.Place{"pid:42:1": "", "pid:43:1": model.PlaceSplit, "pid:44:1": ""}; !maps.Equal(got, want) {
			t.Errorf("a poll later: attached %v, want %v", got, want)
		}

		// The board shows the other run in its own tab; the split still
		// shows this one.
		rt.host(tmux.Session{ID: "r-1", PID: 42, Attached: true}, tmux.Session{ID: "r-2", PID: 43, Attached: true})
		rt.show(tmux.Viewer{TTY: "/dev/ttys001", PID: 901, Run: "r-1", Beside: "/dev/ttys001"},
			tmux.Viewer{TTY: "/dev/ttys004", PID: 900, Run: "r-2", Beside: "/dev/ttys001"})
		poll()
		if got, want := attached(t, n), map[string]model.Place{"pid:42:1": model.PlaceBoard, "pid:43:1": model.PlaceSplit, "pid:44:1": ""}; !maps.Equal(got, want) {
			t.Errorf("in the board's own tab: attached %v, want %v", got, want)
		}
		rt.host(tmux.Session{ID: "r-1", PID: 42}, tmux.Session{ID: "r-2", PID: 43, Attached: true})
		rt.show(tmux.Viewer{TTY: "/dev/ttys004", PID: 900, Run: "r-2", Beside: "/dev/ttys001"})
		poll()

		rt.mu.Lock()
		rt.listErr = errors.New("tmux: exit status 1")
		rt.mu.Unlock()
		poll()
		if got, want := attached(t, n), map[string]model.Place{"pid:42:1": "", "pid:43:1": model.PlaceSplit, "pid:44:1": ""}; !maps.Equal(got, want) {
			t.Errorf("with the listing failing: attached %v, want %v, as last seen", got, want)
		}
		if got := runIDs(n); got["pid:43:1"] != "r-2" {
			t.Errorf("with the listing failing: run ids %v, want r-2 kept", got)
		}

		rt.mu.Lock()
		rt.listErr = nil
		rt.mu.Unlock()
		rt.host(tmux.Session{ID: "r-1", PID: 42}, tmux.Session{ID: "r-2", PID: 43})
		rt.show()
		poll()
		clients := rt.clientsCount()
		poll()
		if got := attached(t, n); got["pid:42:1"] != "" || got["pid:43:1"] != "" || rt.clientsCount() != clients {
			t.Errorf("none shown: attached %v, the terminals listed %d times more, want none", got, rt.clientsCount()-clients)
		}
	})
}

// A failed terminals listing loses only where runs show: runs are still
// placed, and attached ones say so without a place. A stuck one times out
// at listTimeout and pauses listing for stuckPause, as a stuck runs
// listing does. Each failure, and the recovery, is logged once.
func TestHostWhenTheTerminalsDontList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := &fakeRuntime{clientsErr: errors.New("list the terminals showing attn's tmux: exit status 1: lost server")}
		rt.host(tmux.Session{ID: "r-1", PID: 42, Attached: true})
		rt.show(tmux.Viewer{TTY: "/dev/ttys004", PID: 900, Run: "r-1", Beside: "/dev/ttys001"})
		var log bytes.Buffer
		obs := &fakeObserver{runs: []node.Run{inTmux("pid:42:1", 42)}}
		n := startWith(t, obs, Options{Runtime: rt, Log: slog.New(slog.NewTextHandler(&log, nil))})
		n.SetWatched(true)
		poll := func() {
			time.Sleep(2 * time.Second)
			synctest.Wait()
		}
		obs.setRuns(inTmux("pid:42:1", 42), inTmux("pid:43:1", 43))
		rt.host(tmux.Session{ID: "r-1", PID: 42, Attached: true}, tmux.Session{ID: "r-2", PID: 43, Attached: true})
		poll()
		poll()
		if got, want := runIDs(n), map[string]string{"pid:42:1": "r-1", "pid:43:1": "r-2"}; !maps.Equal(got, want) {
			t.Errorf("run ids %v, want %v: both placed", got, want)
		}
		if got, want := attached(t, n), map[string]model.Place{"pid:42:1": somewhere, "pid:43:1": somewhere}; !maps.Equal(got, want) {
			t.Errorf("attached %v, want %v: attached, where unknown", got, want)
		}

		rt.mu.Lock()
		rt.clientsErr = nil
		rt.mu.Unlock()
		poll()
		if got, want := attached(t, n), map[string]model.Place{"pid:42:1": model.PlaceSplit, "pid:43:1": model.PlaceTab}; !maps.Equal(got, want) {
			t.Errorf("listed again: attached %v, want %v", got, want)
		}

		rt.mu.Lock()
		rt.clientsDelay = time.Hour
		rt.mu.Unlock()
		lists := rt.listCount()
		time.Sleep(3 * time.Second) // the next poll's listing times out
		synctest.Wait()
		for range 15 {
			began := time.Now()
			if err := n.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			if waited := time.Since(began); waited > listTimeout {
				t.Errorf("a read waited %s, want at most %s", waited, listTimeout)
			}
			if got, want := attached(t, n), map[string]model.Place{"pid:42:1": somewhere, "pid:43:1": somewhere}; !maps.Equal(got, want) {
				t.Errorf("stuck: attached %v, want %v", got, want)
			}
			time.Sleep(time.Second)
			synctest.Wait()
		}
		if got := rt.listCount() - lists; got != 2 {
			t.Errorf("listed %d times over 15 s with the terminals stuck, want 2: once, then once %s on", got, stuckPause)
		}
		for want, times := range map[string]int{
			`level=WARN msg="can't list attn's tmux; the agents a terminal shows say so, not where, until it can"`: 2,
			`lost server"`:                                1,
			`context deadline exceeded" pause=10s`:        1,
			`level=INFO msg="can list attn's tmux again"`: 1,
		} {
			if got := strings.Count(log.String(), want); got != times {
				t.Errorf("%s said %d times, want %d:\n%s", want, got, times, log.String())
			}
		}
	})
}

// Slow runs and terminals listings, each within its own listTimeout, are
// not a stuck tmux: the node lists at every poll and logs nothing.
func TestHostWhenTmuxIsSlow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		slow := 700 * time.Millisecond
		rt := &fakeRuntime{listDelay: slow, clientsDelay: slow}
		rt.host(tmux.Session{ID: "r-1", PID: 42, Attached: true})
		rt.show(tmux.Viewer{TTY: "/dev/ttys004", PID: 900, Run: "r-1", Beside: "/dev/ttys001"})
		var log bytes.Buffer
		obs := &fakeObserver{runs: []node.Run{inTmux("pid:42:1", 42)}}
		n := startWith(t, obs, Options{Runtime: rt, Log: slog.New(slog.NewTextHandler(&log, nil))})
		n.SetWatched(true)
		calls, lists, clients := obs.callCount(), rt.listCount(), rt.clientsCount()
		time.Sleep(20 * time.Second)
		synctest.Wait()
		polls := obs.callCount() - calls
		if polls < 5 || rt.listCount()-lists != polls || rt.clientsCount()-clients != polls {
			t.Errorf("%d polls listed the runs %d times and the terminals %d, want each at every poll",
				polls, rt.listCount()-lists, rt.clientsCount()-clients)
		}
		if got := attached(t, n); got["pid:42:1"] != model.PlaceSplit {
			t.Errorf("attached %v, want in the split", got)
		}
		if strings.Contains(log.String(), "can't list") {
			t.Errorf("the log says tmux is stuck:\n%s", log.String())
		}
	})
}

// A stuck listing times out at listTimeout and pauses listing for
// stuckPause, so a stuck tmux slows one observation per pause and no agent
// goes unknown. Runs keep their run ids and last terminals. Once tmux
// answers, it is listed at each poll again; stuck and recovered are each
// logged once.
func TestHostWhenTmuxIsStuck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := &fakeRuntime{}
		rt.host(tmux.Session{ID: "r-1", PID: 42, Attached: true})
		obs := &fakeObserver{runs: []node.Run{inTmux("pid:42:1", 42), idleRun}}
		var log bytes.Buffer
		n := startWith(t, obs, Options{Runtime: rt, Log: slog.New(slog.NewTextHandler(&log, nil))})
		n.SetWatched(true)
		rt.mu.Lock()
		rt.listDelay = time.Hour
		rt.mu.Unlock()

		for range 30 {
			began := time.Now()
			if err := n.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			if waited := time.Since(began); waited > listTimeout {
				t.Errorf("a read waited %s, want at most %s", waited, listTimeout)
			}
			snap := n.Snapshot()
			if snap.Health.Harness("claude").Stale {
				t.Fatalf("stale at %s", time.Since(began))
			}
			for _, r := range snap.Runs {
				if r.Activity == model.ActivityUnknown {
					t.Errorf("%s unknown", r.Key)
				}
			}
			if ids, shown := runIDs(n), attached(t, n); ids["pid:42:1"] != "r-1" || shown["pid:42:1"] != model.PlaceTab {
				t.Errorf("run ids %v, attached %v; want r-1's kept, attached as last seen", ids, shown)
			}
			time.Sleep(time.Second)
			synctest.Wait()
		}
		if got := rt.listCount(); got != 4 {
			t.Errorf("listed %d times over 30 s stuck, want 4: once at the start, then once every %s", got, stuckPause)
		}

		rt.mu.Lock()
		rt.listDelay = 0
		rt.mu.Unlock()
		rt.host(tmux.Session{ID: "r-1", PID: 42})
		time.Sleep(stuckPause)
		synctest.Wait()
		if shown := attached(t, n); shown["pid:42:1"] != "" {
			t.Errorf("attached %v once tmux answers, want none", shown)
		}
		lists := rt.listCount()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if rt.listCount() != lists+1 {
			t.Errorf("%d listings at the next poll, want one", rt.listCount()-lists)
		}
		for _, want := range []string{
			`level=WARN msg="can't list attn's tmux; the agents it hosts keep the terminals last seen on them until it can"`,
			`level=INFO msg="can list attn's tmux again"`,
		} {
			if got := strings.Count(log.String(), want); got != 1 {
				t.Errorf("%s said %d times, want once:\n%s", want, got, log.String())
			}
		}
		if !strings.Contains(log.String(), "context deadline exceeded\" pause=10s") {
			t.Errorf("the warning doesn't say it is stuck, or for how long it waits:\n%s", log.String())
		}
	})
}

// A tmux binary that started attn's server and has since gone is logged
// once.
func TestHostSaysTheServersTmuxIsGone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := &fakeRuntime{client: tmux.Client{Path: "/opt/homebrew/Cellar/tmux/3.9/bin/tmux", Gone: "/opt/homebrew/Cellar/tmux/3.8/bin/tmux"}}
		var log bytes.Buffer
		obs := &fakeObserver{runs: []node.Run{inTmux("pid:42:1", 42)}}
		n := startWith(t, obs, Options{Runtime: rt, Log: slog.New(slog.NewTextHandler(&log, nil))})
		n.SetWatched(true)
		obs.setRuns(inTmux("pid:42:1", 42), inTmux("pid:43:1", 43))
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if got := strings.Count(log.String(), "the tmux that started attn's tmux server can't be used"); got != 1 || rt.listCount() != 2 {
			t.Errorf("said %d times over %d listings, want once over 2:\n%s", got, rt.listCount(), log.String())
		}
	})
}

// Each distinct listing failure is logged once at Warn; the server, and
// each hosted run found and ended, at Info, by run id and pid only.
func TestHostLogs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := &fakeRuntime{listErr: errors.New("exit status 1: protocol version mismatch")}
		var log bytes.Buffer
		obs := &fakeObserver{runs: []node.Run{inTmux("pid:42:1", 42)}}
		n := startWith(t, obs, Options{Runtime: rt, Log: slog.New(slog.NewTextHandler(&log, nil))})
		n.SetWatched(true)
		poll := func() {
			time.Sleep(2 * time.Second)
			synctest.Wait()
		}
		poll()
		if got := strings.Count(log.String(), "level=WARN msg=\"can't list attn's tmux"); got != 1 || rt.listCount() != 2 {
			t.Errorf("said %d times over %d listings, want once over 2:\n%s", got, rt.listCount(), log.String())
		}
		rt.mu.Lock()
		rt.listErr = errors.New("exit status 1: no server running")
		rt.mu.Unlock()
		poll()
		if got := strings.Count(log.String(), "can't list attn's tmux"); got != 2 {
			t.Errorf("said %d times, want twice: a new way to fail is said\n%s", got, log.String())
		}

		rt.mu.Lock()
		rt.listErr = nil
		rt.mu.Unlock()
		rt.host(tmux.Session{ID: "r-1", PID: 42})
		poll()
		obs.setRuns()
		poll()
		for _, want := range []string{
			`level=INFO msg="attn's tmux server" pid=7 tmux=3.8 runs=1`,
			`level=INFO msg="found a run attn hosts" run=r-1 pid=42`,
			`level=INFO msg="a run attn hosts ended" run=r-1`,
		} {
			if !strings.Contains(log.String(), want) {
				t.Errorf("no %s in:\n%s", want, log.String())
			}
		}
	})
}

// Start creates the run without a Claude session's own environment
// variables and waits for it to show. A run that ends first is ErrExited;
// one that outlasts ctx is returned still running.
func TestStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := &fakeRuntime{}
		obs := &fakeObserver{runs: []node.Run{idleRun}}
		var log bytes.Buffer
		n := startWith(t, obs, Options{Runtime: rt, Log: slog.New(slog.NewTextHandler(&log, nil))})
		spec := node.RunSpec{ID: "r-1", Harness: "claude", Dir: "/Users/test/projects/attn", Args: []string{"--model", "opus"},
			Env: []string{"HOME=/Users/test", "CLAUDECODE=1", "CLAUDE_CODE_SESSION_ID=x", "CLAUDE_CODE_OAUTH_CLIENT_ID=y"}}

		// Claude lists the session one poll after it starts.
		rt.host(tmux.Session{ID: "r-1", PID: 42})
		started := make(chan node.Started, 1)
		go func() {
			s, err := n.Start(t.Context(), spec)
			if err != nil {
				t.Error(err)
			}
			started <- s
		}()
		synctest.Wait()
		obs.setRuns(idleRun, inTmux("pid:42:1", 42))
		if s := <-started; s != (node.Started{ID: "r-1", Key: "pid:42:1", Server: "7@1791858682"}) {
			t.Errorf("Start = %+v, want the run seen", s)
		}
		want := tmux.Spec{ID: "r-1", Dir: spec.Dir, Argv: []string{"/opt/test/claude", "--model", "opus"},
			Env: []string{"HOME=/Users/test", "CLAUDE_CODE_OAUTH_CLIENT_ID=y"}}
		if len(rt.created) != 1 || !sameTmuxSpec(rt.created[0], want) {
			t.Errorf("created %+v, want %+v", rt.created, want)
		}
		if !strings.Contains(log.String(), `level=INFO msg="started a run in attn's tmux" run=r-1`) || strings.Contains(log.String(), "opus") {
			t.Errorf("the log, which names the run by its id alone:\n%s", log.String())
		}

		// A run that ends before Claude lists it.
		if _, err := n.Start(t.Context(), node.RunSpec{ID: "r-2", Harness: "claude", Dir: spec.Dir}); !errors.Is(err, node.ErrExited) {
			t.Errorf("a run that ended at once: %v, want ErrExited", err)
		}

		// A run still unseen when the wait ends, whose harness has a word for its card.
		obs.says = "check its model"
		rt.host(tmux.Session{ID: "r-1", PID: 42}, tmux.Session{ID: "r-3", PID: 43})
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()
		if s, err := n.Start(ctx, node.RunSpec{ID: "r-3", Harness: "claude", Dir: spec.Dir}); err != nil || s != (node.Started{ID: "r-3", Server: "7@1791858682", Says: "check its model"}) {
			t.Errorf("a run not seen within the wait: %+v, %v; want it without a key, with its card's word", s, err)
		}
	})
}

// A server that doesn't answer, errors, or was replaced on the socket
// says nothing of the run: Start keeps waiting and never returns
// ErrExited.
func TestStartWhenTmuxDoesntAnswer(t *testing.T) {
	for _, tt := range []struct {
		name      string
		err       error
		answering tmux.Host
	}{
		{name: "no server answers", err: tmux.ErrNoServer},
		{name: "tmux fails", err: errors.New("look for run r-1 in attn's tmux: signal: killed")},
		{name: "another server answers, without it", answering: tmux.Host{PID: 8, Started: fakeServer.Started.Add(time.Hour)}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rt := &fakeRuntime{hasErr: tt.err, answering: tt.answering}
				obs := &fakeObserver{}
				n := startWith(t, obs, Options{Runtime: rt, Log: slog.New(slog.DiscardHandler)})
				ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
				defer cancel()
				if s, err := n.Start(ctx, node.RunSpec{ID: "r-1", Harness: "claude", Dir: "/Users/test/projects/attn"}); err != nil || s != (node.Started{ID: "r-1", Server: "7@1791858682"}) {
					t.Errorf("unanswered for the whole wait: %+v, %v; want the run, unseen", s, err)
				}

				started := make(chan node.Started, 1)
				go func() {
					s, err := n.Start(t.Context(), node.RunSpec{ID: "r-2", Harness: "claude", Dir: "/Users/test/projects/attn"})
					if err != nil {
						t.Error(err)
					}
					started <- s
				}()
				synctest.Wait()
				rt.mu.Lock()
				rt.hasErr, rt.answering = nil, tmux.Host{}
				rt.mu.Unlock()
				rt.host(tmux.Session{ID: "r-2", PID: 42})
				obs.setRuns(inTmux("pid:42:1", 42))
				if s := <-started; s != (node.Started{ID: "r-2", Key: "pid:42:1", Server: "7@1791858682"}) {
					t.Errorf("answering again, Claude listing it: %+v, want the run seen", s)
				}
			})
		})
	}
}

// A resume runs claude --resume <session> plus the run's original
// arguments, minus its prompt and any other conversation's; a conversation
// that never began uses --session-id instead. The log never names the
// session.
func TestStartResume(t *testing.T) {
	const session = "0b4f5c3e-1111-4222-8333-944455556666"
	for _, tt := range []struct {
		name, resume, begin string
		argv                []string
		says                string
	}{
		{"resume", session, "", []string{"--resume", session, "--model", "opus"}, "resume=true afresh=false"},
		{"afresh", "", session, []string{"--session-id", session, "--model", "opus"}, "resume=false afresh=true"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rt := &fakeRuntime{}
				var log bytes.Buffer
				n := startWith(t, &fakeObserver{}, Options{Runtime: rt, Log: slog.New(slog.NewTextHandler(&log, nil))})
				spec := node.RunSpec{ID: "r-1", Harness: "claude", Dir: "/Users/test/projects/attn", Resume: tt.resume, Begin: tt.begin,
					Args: []string{"--model", "opus", "--session-id", "aaaaaaaa-1111-4222-8333-944455556666", "--continue", "fix the parser"},
					Env:  []string{"HOME=/Users/test"}}
				if _, err := n.Start(t.Context(), spec); !errors.Is(err, node.ErrExited) {
					t.Fatalf("Start = %v, want ErrExited (the fake hosts nothing)", err)
				}
				want := tmux.Spec{ID: "r-1", Dir: spec.Dir, Argv: append([]string{"/opt/test/claude"}, tt.argv...), Env: spec.Env}
				if len(rt.created) != 1 || !sameTmuxSpec(rt.created[0], want) {
					t.Errorf("created %+v, want %+v", rt.created, want)
				}
				if !strings.Contains(log.String(), "run=r-1 harness=claude "+tt.says) || strings.Contains(log.String(), session) {
					t.Errorf("the log doesn't say %q, or names the session:\n%s", tt.says, log.String())
				}
			})
		})
	}
}

// Restart waits for the new process, not the replaced one the poll may
// still show. A run the runtime doesn't host, or whose pane runs another
// process, is ErrNoRun; a key naming no process starts nothing; a run
// that ends first is ErrExited.
func TestRestart(t *testing.T) {
	const session = "0b4f5c3e-1111-4222-8333-944455556666"
	synctest.Test(t, func(t *testing.T) {
		rt := &fakeRuntime{}
		rt.host(tmux.Session{ID: "r-1", PID: 42})
		old := inTmux("pid:42:1000001", 42)
		obs := &fakeObserver{runs: []node.Run{old}}
		var log bytes.Buffer
		n := startWith(t, obs, Options{Runtime: rt, Log: slog.New(slog.NewTextHandler(&log, nil))})
		spec := node.RestartSpec{
			ID: "r-1", Harness: "claude", Dir: "/Users/test/projects/attn", Resume: session,
			Args: []string{"--model", "opus", "fix the parser"}, Env: []string{"HOME=/Users/test"},
			Replace: old.Key, Note: "attn restarted the desk onto build v2 (attn's build changed); your conversation continues",
		}
		restarted := make(chan node.Started, 1)
		go func() {
			s, err := n.Restart(t.Context(), spec)
			if err != nil {
				t.Error(err)
			}
			restarted <- s
		}()
		// The poll shows the old process first, then the new one.
		time.Sleep(time.Second)
		synctest.Wait()
		select {
		case s := <-restarted:
			t.Fatalf("Restart returned %+v while only the process it replaces showed", s)
		default:
		}
		rt.host(tmux.Session{ID: "r-1", PID: 43})
		obs.setRuns(inTmux("pid:43:2000002", 43))
		if s := <-restarted; s != (node.Started{ID: "r-1", Key: "pid:43:2000002", Server: "7@1791858682"}) {
			t.Errorf("Restart = %+v, want the new process seen", s)
		}
		want := tmux.Spec{ID: "r-1", Dir: spec.Dir, Argv: []string{"/opt/test/claude", "--resume", session, "--model", "opus"},
			Env: spec.Env, Replaces: tmux.Process{PID: 42, Start: time.UnixMicro(1000001)}, Note: spec.Note}
		if len(rt.respawned) != 1 || !sameTmuxSpec(rt.respawned[0], want) || rt.respawned[0].Replaces != want.Replaces || rt.respawned[0].Note != want.Note {
			t.Errorf("respawned %+v, want %+v", rt.respawned, want)
		}
		if len(rt.created) != 0 {
			t.Errorf("created %+v, want none: the run is the same", rt.created)
		}
		if !strings.Contains(log.String(), `msg="started a run again in its own pane in attn's tmux" run=r-1 replaced=42`) ||
			strings.Contains(log.String(), session) {
			t.Errorf("the log, which names the run and the process it replaced alone:\n%s", log.String())
		}

		// The runtime's refusals, and a run that ends before Claude lists
		// it.
		for _, tt := range []struct {
			name    string
			err     error
			replace string
			want    error
		}{
			{"no such run", fmt.Errorf("%w: r-1", tmux.ErrNoSession), "pid:43:2000002", node.ErrNoRun},
			{"another process", fmt.Errorf("%w: run r-1", tmux.ErrReplaced), "pid:43:2000002", node.ErrNoRun},
			{"no process named", nil, "bg:7c0ffee1", node.ErrNoRun},
			{"tmux missing", tmux.ErrNotInstalled, "pid:43:2000002", node.ErrCantStart},
			{"ended first", nil, "pid:43:2000002", node.ErrExited},
		} {
			rt.mu.Lock()
			rt.respawnErr, rt.respawned = tt.err, nil
			rt.mu.Unlock()
			if tt.name == "ended first" {
				rt.host()
			}
			spec.Replace = tt.replace
			if _, err := n.Restart(t.Context(), spec); !errors.Is(err, tt.want) {
				t.Errorf("%s: Restart = %v, want %v", tt.name, err, tt.want)
			}
			if tt.name == "no process named" && len(rt.respawned) != 0 {
				t.Errorf("%s: respawned %+v, want nothing", tt.name, rt.respawned)
			}
		}
	})
}

// Hosting is empty with no server and errors on a failed listing; a node
// without a runtime can't start runs. EndIdle ends only an idle server.
func TestHosting(t *testing.T) {
	rt := &fakeRuntime{idle: true}
	rt.host(tmux.Session{ID: "r-1", PID: 42}, tmux.Session{ID: "r-2", PID: 43})
	var log bytes.Buffer
	n := newNode(&fakeObserver{}, Options{Runtime: rt, Log: slog.New(slog.NewTextHandler(&log, nil))})
	h, err := n.Hosting(t.Context())
	if want := (node.Hosting{Server: "7@1791858682", Runs: []string{"r-1", "r-2"}}); err != nil || h.Server != want.Server || !slices.Equal(h.Runs, want.Runs) {
		t.Errorf("Hosting = %+v, %v; want %+v", h, err, want)
	}
	if ended, err := n.EndIdle(t.Context()); err != nil || ended {
		t.Errorf("EndIdle with runs = %v, %v", ended, err)
	}
	rt.host()
	if ended, err := n.EndIdle(t.Context()); err != nil || !ended || !strings.Contains(log.String(), "ended attn's tmux server: it hosts nothing") {
		t.Errorf("EndIdle with none = %v, %v; log:\n%s", ended, err, log.String())
	}
	if h, err := n.Hosting(t.Context()); err != nil || h.Server != "" || len(h.Runs) != 0 {
		t.Errorf("no server: %+v, %v", h, err)
	}
	refused := errors.New("exit status 1: protocol version mismatch")
	rt.mu.Lock()
	rt.listErr = refused
	rt.mu.Unlock()
	if _, err := n.Hosting(t.Context()); !errors.Is(err, refused) {
		t.Errorf("a listing refused: %v", err)
	}
	if _, err := newNode(&fakeObserver{}, Options{}).Hosting(t.Context()); !errors.Is(err, node.ErrCantStart) {
		t.Errorf("no runtime: %v, want ErrCantStart", err)
	}
	if ended, err := newNode(&fakeObserver{}, Options{}).EndIdle(t.Context()); err != nil || ended {
		t.Errorf("no runtime: EndIdle = %v, %v", ended, err)
	}
}

// A server is gone when no process has its pid, or the pid's process is dead
// or began later than the server's noted start. tmux notes its start after its
// process begins, sometimes well after on a busy Mac. A foreign name is
// gone; an unreadable process is not.
func TestServerGone(t *testing.T) {
	began := time.Unix(1791858682, 731000000)
	procs := &fakeProcesses{
		procs: []platform.Proc{{PID: 7, Start: began}, {PID: 8, Start: began.Add(-time.Second)}, {PID: 9, Start: began.Add(time.Hour)}, {PID: 12, Start: began, Dead: true}},
		errs:  map[int]error{10: errors.New("sysctl: operation not permitted")},
	}
	n := newNode(&fakeObserver{}, Options{Runtime: &fakeRuntime{}, Processes: procs, Log: slog.New(slog.DiscardHandler)})
	for _, tt := range []struct {
		server string
		gone   bool
	}{
		{"7@1791858682", false},
		{"8@1791858682", false},
		{"7@1791858683", false},
		{"7@1791858712", false},
		{"7@1791858681", true},
		{"9@1791858682", true},
		{"11@1791858682", true},
		{"12@1791858682", true},
		{"", true},
		{"7", true},
		{"x@1791858682", true},
		{"7@soon", true},
		{"-7@1791858682", true},
	} {
		if gone, err := n.ServerGone(tt.server); err != nil || gone != tt.gone {
			t.Errorf("ServerGone(%q) = %v, %v; want %v", tt.server, gone, err, tt.gone)
		}
	}
	// Any process is asked after by its pid and start alike (node.ServerName).
	for _, tt := range []struct {
		pid   int
		start time.Time
		gone  bool
	}{{7, began, false}, {7, began.Add(200 * time.Millisecond), false}, {9, began, true}, {11, began, true}, {12, began, true}} {
		if gone, err := n.ServerGone(node.ServerName(tt.pid, tt.start)); err != nil || gone != tt.gone {
			t.Errorf("ServerGone of process %d begun at %s: %v, %v; want %v", tt.pid, tt.start, gone, err, tt.gone)
		}
	}
	if gone, err := n.ServerGone("10@1791858682"); err == nil || gone {
		t.Errorf("a process that can't be read: %v, %v; want an error, not gone", gone, err)
	}
}

func TestStop(t *testing.T) {
	rt := &fakeRuntime{}
	rt.host(tmux.Session{ID: "r-1", PID: 42}, tmux.Session{ID: "r-2", PID: 43})
	n := newNode(&fakeObserver{}, Options{Runtime: rt, Log: slog.New(slog.DiscardHandler)})
	if err := n.Stop(t.Context(), "r-1"); err != nil {
		t.Fatal(err)
	}
	if h, err := n.Hosting(t.Context()); err != nil || !slices.Equal(h.Runs, []string{"r-2"}) {
		t.Errorf("after Stop: %+v, %v; want the other run alone", h, err)
	}
	refused := errors.New("exit status 1: lost server")
	rt.mu.Lock()
	rt.killErr = refused
	rt.mu.Unlock()
	if err := n.Stop(t.Context(), "r-2"); !errors.Is(err, refused) {
		t.Errorf("a kill refused: %v", err)
	}
	if err := newNode(&fakeObserver{}, Options{}).Stop(t.Context(), "r-1"); err != nil {
		t.Errorf("no runtime: Stop = %v", err)
	}
}

// hearing is a harness told of the processes attn ends.
type hearing struct {
	*fakeObserver
	hears func(pids ...int)
}

func (h hearing) Ends(pids ...int) { h.hears(pids...) }

// A harness that wants to is told of a run that attn ends, by its pane's process, before
// it is hung up.
func TestStopTellsTheHarness(t *testing.T) {
	rt := &fakeRuntime{}
	rt.host(tmux.Session{ID: "r-1", PID: 42}, tmux.Session{ID: "r-2", PID: 43})
	var ended []int
	var before []string
	h := hearing{&fakeObserver{}, func(pids ...int) {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		ended, before = append(ended, pids...), slices.Clone(rt.killed)
	}}
	n := New(harness.NewRegistry(h), Options{Runtime: rt, Log: slog.New(slog.DiscardHandler)})
	for _, run := range []string{"r-2", "gone"} {
		if err := n.Stop(t.Context(), run); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(ended, []int{43}) || len(before) != 0 || !slices.Equal(rt.killed, []string{"r-2"}) {
		t.Errorf("told of %v once %v were hung up, of %v", ended, before, rt.killed)
	}
}

// replacing is a harness told of the processes attn ends and asked before a run of its is
// started again.
type replacing struct {
	hearing
	free func(spec node.RunSpec, pid int) error
}

func (r replacing) Replace(_ context.Context, spec node.RunSpec, pid int) error {
	return r.free(spec, pid)
}

// A restart asks the run's harness whether the new process can start, while the old one
// runs yet. Refused, it ends nothing; else it tells the harness of the one it ends, just
// before it does, and passes on what the start couldn't give the run.
func TestRestartAsksItsHarnessFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := &fakeRuntime{}
		rt.host(tmux.Session{ID: "r-1", PID: 42})
		obs := &fakeObserver{runs: []node.Run{inTmux("pid:42:1000001", 42)}, says: "check its model"}
		var asked, told []int
		var refuses error
		note := func(to *[]int, pids ...int) {
			rt.mu.Lock()
			defer rt.mu.Unlock()
			if *to = append(*to, pids...); len(rt.respawned) != 0 {
				t.Errorf("of %v only once the old process was hung up", pids)
			}
		}
		h := replacing{hearing{obs, func(pids ...int) { note(&told, pids...) }}, func(spec node.RunSpec, pid int) error {
			if spec.ID != "r-1" || spec.Resume != "s-1" {
				t.Errorf("asked of %+v", spec)
			}
			note(&asked, pid)
			return refuses
		}}
		n := New(harness.NewRegistry(h), Options{Runtime: rt, Log: slog.New(slog.DiscardHandler)})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = n.Run(ctx) // it ends with ctx
		}()
		defer func() { cancel(); <-done }()
		synctest.Wait()
		spec := node.RestartSpec{ID: "r-1", Harness: "claude", Dir: "/Users/test/projects/attn", Resume: "s-1", Env: []string{"HOME=/Users/test"}, Replace: "pid:42:1000001"}

		refuses = fmt.Errorf("%w: in Ghostty", node.ErrInUse)
		if _, err := n.Restart(t.Context(), spec); !errors.Is(err, node.ErrInUse) || !slices.Equal(asked, []int{42}) || len(told) != 0 || len(rt.respawned) != 0 {
			t.Errorf("refused: %v, asked of %v, told of %v, respawned %+v; want nothing ended", err, asked, told, rt.respawned)
		}

		refuses = nil
		go func() {
			time.Sleep(time.Second)
			rt.host(tmux.Session{ID: "r-1", PID: 43})
			obs.setRuns(inTmux("pid:43:2000002", 43))
		}()
		s, err := n.Restart(t.Context(), spec)
		if err != nil || s.Key != "pid:43:2000002" || s.Says != "check its model" || !slices.Equal(told, []int{42}) || len(rt.respawned) != 1 {
			t.Errorf("restarted: %+v, %v, told of %v, respawned %d times", s, err, told, len(rt.respawned))
		}
	})
}

// A restart of an OpenCode run readies its server while the old TUI yet runs, and is
// done once another TUI shows the session, whose run is the same all along.
func TestRestartOfASessionsTUI(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		shows := func(pid int) node.Run {
			r := inTmux("opencode:ses_a", 0)
			r.Pane = node.Pane{Key: fmt.Sprintf("pid:%d:1000001", pid), PID: pid, Screen: true}
			return r
		}
		rt := &fakeRuntime{}
		rt.host(tmux.Session{ID: "r-1", PID: 42})
		obs := &fakeObserver{runs: []node.Run{shows(42)}}
		refuses := fmt.Errorf("%w: no server", node.ErrCantStart)
		var readied []string
		n := shared{fakeObserver: obs, ready: func(spec node.RunSpec) error {
			rt.mu.Lock()
			defer rt.mu.Unlock()
			if readied = append(readied, spec.Resume); len(rt.respawned) != 0 {
				t.Error("readied only once the old TUI was hung up")
			}
			return refuses
		}}.run(t, Options{Runtime: rt})
		spec := node.RestartSpec{ID: "r-1", Harness: model.HarnessOpenCode, Dir: "/Users/test/projects/attn", Resume: "ses_a", Replace: "pid:42:1000001"}
		if _, err := n.Restart(t.Context(), spec); !errors.Is(err, node.ErrCantStart) || len(rt.respawned) != 0 {
			t.Errorf("with no server: %v, respawned %+v; want nothing ended", err, rt.respawned)
		}

		refuses = nil
		restarted := make(chan node.Started, 1)
		go func() {
			s, err := n.Restart(t.Context(), spec)
			if err != nil {
				t.Error(err)
			}
			restarted <- s
		}()
		time.Sleep(time.Second)
		synctest.Wait()
		select {
		case s := <-restarted:
			t.Fatalf("Restart returned %+v while only the TUI it replaces showed", s)
		default:
		}
		rt.host(tmux.Session{ID: "r-1", PID: 43})
		obs.setRuns(shows(43))
		if s := <-restarted; s.Key != "opencode:ses_a" || !slices.Equal(readied, []string{"ses_a", "ses_a"}) || len(rt.respawned) != 1 {
			t.Errorf("Restart = %+v, readied for %q, respawned %+v", s, readied, rt.respawned)
		}
	})
}

// A harness that hangs or panics as it is told keeps no run from being ended, however
// many there are: hanging costs it a moment, and nothing once too many calls hang.
func TestStopWhereAHarnessCantBeTold(t *testing.T) {
	for _, tt := range []struct {
		name  string
		hears func(hang <-chan struct{})
		most  time.Duration
	}{
		{"it hangs", func(hang <-chan struct{}) { <-hang }, tellWithin},
		{"it panics", func(<-chan struct{}) { panic("no such luck") }, 0},
	} {
		synctest.Test(t, func(t *testing.T) {
			hang := make(chan struct{})
			defer close(hang)
			rt := &fakeRuntime{}
			runs := make([]string, maxTells+2)
			sessions := make([]tmux.Session, len(runs))
			for i := range runs {
				runs[i] = fmt.Sprintf("r-%d", i)
				sessions[i] = tmux.Session{ID: runs[i], PID: 40 + i}
			}
			rt.host(sessions...)
			var log bytes.Buffer
			n := New(harness.NewRegistry(hearing{&fakeObserver{}, func(...int) { tt.hears(hang) }}),
				Options{Runtime: rt, Log: slog.New(slog.NewTextHandler(&log, nil))})
			for _, run := range runs {
				began := time.Now()
				if err := n.Stop(t.Context(), run); err != nil {
					t.Fatalf("%s: %v", tt.name, err)
				}
				if took := time.Since(began); took > tt.most {
					t.Errorf("%s: ending %s took %s, want %s at most", tt.name, run, took, tt.most)
				}
			}
			if !slices.Equal(rt.killed, runs) {
				t.Errorf("%s: hung up %q, want %q", tt.name, rt.killed, runs)
			}
			if !strings.Contains(log.String(), "couldn't tell a harness that attn ends a run of its") {
				t.Errorf("%s: the log doesn't say so:\n%s", tt.name, log.String())
			}
		})
	}
}

// No server is no error for Hint, but any other failure is.
func TestHint(t *testing.T) {
	rt := &fakeRuntime{}
	n := newNode(&fakeObserver{}, Options{Runtime: rt, Log: slog.New(slog.DiscardHandler)})
	hints := map[string]string{"r-1": "◆ 1 other needs you", "r-2": ""}
	if err := n.Hint(t.Context(), hints); err != nil {
		t.Fatal(err)
	}
	refused := errors.New("exit status 1: can't find session: r-2")
	for _, tt := range []struct {
		err, want error
	}{{tmux.ErrNoServer, nil}, {refused, refused}} {
		rt.mu.Lock()
		rt.hintErr = tt.err
		rt.mu.Unlock()
		if err := n.Hint(t.Context(), hints); !errors.Is(err, tt.want) || (tt.want == nil && err != nil) {
			t.Errorf("the runtime failing with %v: %v, want %v", tt.err, err, tt.want)
		}
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if len(rt.hinted) != 3 || !maps.Equal(rt.hinted[0], hints) {
		t.Errorf("told the runtime %v, want the hints, three times", rt.hinted)
	}
	if err := newNode(&fakeObserver{}, Options{}).Hint(t.Context(), hints); err != nil {
		t.Errorf("no runtime: Hint = %v", err)
	}
}

// No server is no error for StatusLines, but any other failure is.
func TestStatusLines(t *testing.T) {
	rt := &fakeRuntime{}
	n := newNode(&fakeObserver{}, Options{Runtime: rt, Log: slog.New(slog.DiscardHandler)})
	if err := n.StatusLines(t.Context(), model.StatusLineBoard, model.ViewZen); err != nil {
		t.Fatal(err)
	}
	refused := errors.New("exit status 1: can't find session: r-2")
	for _, tt := range []struct {
		err, want error
	}{{tmux.ErrNoServer, nil}, {refused, refused}} {
		rt.mu.Lock()
		rt.linesErr = tt.err
		rt.mu.Unlock()
		if err := n.StatusLines(t.Context(), model.StatusLineOff, model.ViewZen); !errors.Is(err, tt.want) || (tt.want == nil && err != nil) {
			t.Errorf("the runtime failing with %v: %v, want %v", tt.err, err, tt.want)
		}
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if want := []model.StatusLine{model.StatusLineBoard, model.StatusLineOff, model.StatusLineOff}; !slices.Equal(rt.lines, want) {
		t.Errorf("told the runtime %v, want %v", rt.lines, want)
	}
	if err := newNode(&fakeObserver{}, Options{}).StatusLines(t.Context(), model.StatusLineOn, model.ViewZen); err != nil {
		t.Errorf("no runtime: StatusLines = %v", err)
	}
}

func sameTmuxSpec(a, b tmux.Spec) bool {
	return a.ID == b.ID && a.Dir == b.Dir && slices.Equal(a.Argv, b.Argv) && slices.Equal(a.Env, b.Env)
}

// A node that can't start runs says why, and how to fix it.
func TestStartCantStart(t *testing.T) {
	notInstalled := fmt.Errorf("%w: install it with brew install tmux", tmux.ErrNotInstalled)
	for _, tt := range []struct {
		name string
		rt   Runtime
		obs  *fakeObserver
		says string
	}{
		{"no runtime", nil, &fakeObserver{}, "no runtime"},
		{"no tmux", &fakeRuntime{createErr: notInstalled}, &fakeObserver{}, "brew install tmux"},
		{"tmux too old", &fakeRuntime{createErr: fmt.Errorf("%w: brew upgrade tmux", tmux.ErrTooOld)}, &fakeObserver{}, "brew upgrade tmux"},
		{"no claude", &fakeRuntime{}, &fakeObserver{noClaude: true}, "claude not found"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			n := newNode(tt.obs, Options{Runtime: tt.rt, Log: slog.New(slog.DiscardHandler)})
			_, err := n.Start(t.Context(), node.RunSpec{ID: "r-1", Harness: "claude", Dir: "/tmp"})
			if !errors.Is(err, node.ErrCantStart) || !strings.Contains(err.Error(), tt.says) {
				t.Errorf("Start = %v, want ErrCantStart saying %q", err, tt.says)
			}
		})
	}
}

// Info lists "start" only with a runtime.
func TestInfoWithARuntime(t *testing.T) {
	if caps := newNode(&fakeObserver{}, Options{Runtime: &fakeRuntime{}}).Info().Capabilities; !slices.Contains(caps, "start") {
		t.Errorf("capabilities %v, want start", caps)
	}
}

// Send maps each runtime refusal to the node contract's error.
func TestSend(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want error
	}{
		{"typed", nil, nil},
		{"no server", tmux.ErrNoServer, node.ErrNoRun},
		{"no session", fmt.Errorf("%w: r-1", tmux.ErrNoSession), node.ErrNoRun},
		{"attached", fmt.Errorf("%w: run r-1", tmux.ErrAttached), node.ErrAttached},
		{"not taking a paste", fmt.Errorf("%w: run r-1", tmux.ErrNotReady), node.ErrNotReady},
		{"cut short", fmt.Errorf("%w: paste: timed out", tmux.ErrMaybeTyped), node.ErrMaybeTyped},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rt := &fakeRuntime{sendErr: tt.err}
			n := newNode(&fakeObserver{}, Options{Runtime: rt, Log: slog.New(slog.DiscardHandler)})
			err := n.Send(t.Context(), "r-1", node.Reply{Text: "yes"})
			if tt.want == nil && err != nil || tt.want != nil && !errors.Is(err, tt.want) {
				t.Errorf("Send = %v, want %v", err, tt.want)
			}
			if !slices.Equal(rt.sent, []string{"r-1 yes"}) {
				t.Errorf("sent %q", rt.sent)
			}
		})
	}
	if err := newNode(&fakeObserver{}, Options{}).Send(t.Context(), "r-1", node.Reply{Text: "yes"}); !errors.Is(err, node.ErrNoRun) {
		t.Errorf("no runtime: Send = %v, want ErrNoRun", err)
	}
}

// The runtime is asked whether a run's prompt is at rest, and types there; why it
// isn't is in the contract's errors.
func TestAtRest(t *testing.T) {
	rest := node.Rest{Prompted: time.Now(), Quiet: 2 * time.Minute}
	for _, tt := range []struct{ err, want error }{
		{nil, nil},
		{tmux.ErrTyped, node.ErrTyped},
		{tmux.ErrAttached, node.ErrAttached},
		{tmux.ErrNotReady, node.ErrNotReady},
		{tmux.ErrNoSession, node.ErrNoRun},
		{fmt.Errorf("%w: %w", tmux.ErrNoEnter, tmux.ErrTyped), node.ErrNoEnter},
	} {
		rt := &fakeRuntime{restErr: tt.err}
		n := newNode(&fakeObserver{}, Options{Runtime: rt})
		for _, err := range []error{n.AtRest(t.Context(), "r-1", rest), n.SendAtRest(t.Context(), "r-1", "news", rest)} {
			if !errors.Is(err, tt.want) || tt.want == nil && err != nil {
				t.Errorf("%v: %v, want %v", tt.err, err, tt.want)
			}
		}
		if want := []string{"r-1 2m0s", "r-1 2m0s news"}; !slices.Equal(rt.rests, want) {
			t.Errorf("asked %q, want %q", rt.rests, want)
		}
	}
	if err := newNode(&fakeObserver{}, Options{}).AtRest(t.Context(), "r-1", rest); !errors.Is(err, node.ErrNoRun) {
		t.Errorf("with no runtime: %v", err)
	}
}

// LastKey is zero with no server or no such run, and returns other
// failures; Note with no server is no error.
func TestTerminals(t *testing.T) {
	at := time.Unix(1791858700, 0)
	for _, tt := range []struct {
		name string
		err  error
		want time.Time
		fail bool
	}{
		{"a key", nil, at, false},
		{"no server", tmux.ErrNoServer, time.Time{}, false},
		{"no such run", fmt.Errorf("%w: r-1", tmux.ErrNoSession), time.Time{}, false},
		{"tmux failing", errors.New("tmux broke"), time.Time{}, true},
	} {
		rt := &fakeRuntime{lastKey: at, lastKeyErr: tt.err}
		n := newNode(&fakeObserver{}, Options{Runtime: rt})
		got, err := n.LastKey(t.Context(), "r-1")
		if (err != nil) != tt.fail || (!tt.fail && !got.Equal(tt.want)) {
			t.Errorf("%s: LastKey = %v, %v; want %v, failing %v", tt.name, got, err, tt.want, tt.fail)
		}
	}
	rt := &fakeRuntime{}
	n := newNode(&fakeObserver{}, Options{Runtime: rt})
	if err := n.Note(t.Context(), "r-1", "attn restarts the desk once you leave it"); err != nil || !slices.Equal(rt.notes, []string{"r-1 attn restarts the desk once you leave it"}) {
		t.Errorf("Note = %v, told %q", err, rt.notes)
	}
	rt.noteErr = tmux.ErrNoServer
	if err := n.Note(t.Context(), "r-1", ""); err != nil {
		t.Errorf("a note with no server: %v, want nothing to tell", err)
	}
	if err := newNode(&fakeObserver{}, Options{}).Note(t.Context(), "r-1", "x"); err != nil {
		t.Errorf("a note on a node without a runtime: %v", err)
	}
}
