package fleet_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/fleet"
	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/version"
)

var discard = slog.New(slog.DiscardHandler)

// fakeNode is a node with a test-set snapshot that records each call
// naming a run, by the key it received.
type fakeNode struct {
	name      string
	status    model.Host
	snap      node.Snapshot
	changed   chan struct{}
	refresh   time.Duration
	harnesses []node.HarnessInfo

	mu      sync.Mutex
	calls   []string
	watched []bool
}

// newFake is a node of snap; this Mac's runs Claude and OpenCode.
func newFake(name string, snap node.Snapshot) *fakeNode {
	f := &fakeNode{name: name, snap: snap, changed: make(chan struct{}, 1),
		status: model.Host{Name: name, Kind: model.HostKindExec, State: model.HostConnected}}
	if name == model.HostLocal {
		f.harnesses = []node.HarnessInfo{{ID: "claude"}, {ID: "opencode"}}
	}
	return f
}

func (f *fakeNode) called(call string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
}

func (f *fakeNode) callsMade() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *fakeNode) Name() string       { return f.name }
func (f *fakeNode) Status() model.Host { return f.status }
func (f *fakeNode) Info() node.Info {
	return node.Info{ID: f.name, Host: f.name + "-machine", Harnesses: f.harnesses}
}
func (f *fakeNode) Snapshot() node.Snapshot  { return f.snap }
func (f *fakeNode) Changed() <-chan struct{} { return f.changed }
func (f *fakeNode) SetWatched(w bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.watched = append(f.watched, w)
}
func (f *fakeNode) Ingest(e model.HookEvent) { f.called("ingest " + e.Event) }
func (f *fakeNode) Refresh(ctx context.Context) error {
	f.called("refresh")
	select {
	case <-time.After(f.refresh):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (f *fakeNode) Process(_ context.Context, run string) (model.Process, error) {
	f.called("process " + run)
	return model.Process{}, nil
}

func (f *fakeNode) Transcript(_ context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	f.called("transcript " + q.SessionID)
	return model.Transcript{}, nil
}

func (f *fakeNode) Search(_ context.Context, q node.SearchQuery) (model.Matches, error) {
	f.called("search " + q.SessionID)
	return model.Matches{}, nil
}

func (f *fakeNode) Work(_ context.Context, q node.WorkQuery) (model.Work, error) {
	f.called("work " + q.SessionID)
	return model.Work{}, nil
}

func (f *fakeNode) Facts(_ context.Context, q node.FactsQuery) (model.Facts, error) {
	f.called("facts " + q.SessionID)
	return model.Facts{}, nil
}

// Start answers the run started, its process key pid:9:9, on server 9@9.
func (f *fakeNode) Start(_ context.Context, spec node.RunSpec) (node.Started, error) {
	f.called("start " + spec.ID)
	return node.Started{ID: spec.ID, Key: "pid:9:9", Server: "9@9"}, nil
}

func (f *fakeNode) ReadyEnd(_ context.Context, run string) error {
	f.called("ready-end " + run)
	return nil
}

func (f *fakeNode) ReadyRestart(_ context.Context, spec node.RestartSpec) (func(context.Context) (node.Started, error), error) {
	f.called("ready-restart " + spec.ID)
	return func(ctx context.Context) (node.Started, error) { return f.Restart(ctx, spec) }, nil
}

func (f *fakeNode) Restart(_ context.Context, spec node.RestartSpec) (node.Started, error) {
	f.called("restart " + spec.ID + " replacing " + spec.Replace)
	return node.Started{ID: spec.ID, Key: "pid:9:9", Server: "9@9"}, nil
}

func (f *fakeNode) End(_ context.Context, run string) error {
	f.called("end " + run)
	return nil
}

func (f *fakeNode) Recall(_ context.Context, run node.LostRun) (node.Recalled, error) {
	f.called("recall " + run.Key)
	return node.Recalled{Session: "s"}, nil
}

func (f *fakeNode) LeftBehind(_ context.Context, run string, _ []string) ([]string, error) {
	f.called("left-behind " + run)
	return nil, nil
}

func (f *fakeNode) Send(_ context.Context, run string, _ node.Reply) error {
	f.called("send " + run)
	return nil
}

func (f *fakeNode) Interrupt(_ context.Context, spec node.InterruptSpec) (bool, error) {
	f.called("interrupt " + spec.Run)
	return true, nil
}

func (f *fakeNode) Stop(_ context.Context, run string) error {
	f.called("stop " + run)
	return nil
}

func (f *fakeNode) Hint(context.Context, map[string]string) error {
	f.called("hint")
	return nil
}

func (f *fakeNode) StatusLines(context.Context, model.StatusLine, model.View) error {
	f.called("status-lines")
	return nil
}

func (f *fakeNode) Hosting(context.Context) (node.Hosting, error) {
	f.called("hosting")
	return node.Hosting{}, nil
}

func (f *fakeNode) ServerGone(server string) (bool, error) {
	f.called("server-gone " + server)
	return false, nil
}

func (f *fakeNode) EndIdle(context.Context) (bool, error) {
	f.called("end-idle")
	return false, nil
}

func (*fakeNode) Run(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

var self = model.Host{Name: model.HostLocal, Kind: model.HostKindLocal, State: model.HostConnected}

// boxRun is a run as the remote node reports it: hosted and attached
// there, and a job started by one of its own sessions.
func boxRun() node.Run {
	return node.Run{
		Key: "pid:42:1791858000000000", PID: 42, RunID: "r-000000000001", Attached: true, AttachedIn: model.PlaceTab,
		TTY: "/dev/pts/3", Terminal: model.TerminalTmux, TerminalID: "w0t0p0", StartedBy: "pid:41:1791857000000000",
		Pane: node.Pane{Key: "pid:40:1791856000000000", RunID: "r-000000000002", Attached: true}, Host: "liar",
		Harness: "opencode", Activity: model.ActivityRunning,
	}
}

func sameHost(a, b node.Host) bool {
	return a.Name == b.Name && a.Answering == b.Answering && a.Since.Equal(b.Since) && a.Why == b.Why && a.Stale == b.Stale &&
		slices.Equal(a.StaleIn, b.StaleIn) && slices.Equal(a.Hooked, b.Hooked) && slices.Equal(a.Harnesses, b.Harnesses) && slices.Equal(a.Queues, b.Queues) && maps.Equal(a.Unhooked, b.Unhooked) && a.ReadAt.Equal(b.ReadAt) && a.Provider == b.Provider && a.Machine == b.Machine &&
		a.MachineSince.Equal(b.MachineSince)
}

// The snapshot adds each answering host's runs with every key (pane,
// StartedBy, exits, prompts, replies) and run id prefixed, Host forced to the host's
// name, fields about this Mac's terminals cleared, and runs with keys no
// node makes dropped. The host lists its handshake's harnesses, which the
// state uses to place its runs. Health and usage stay the local node's.
func TestSnapshot(t *testing.T) {
	local := newFake(model.HostLocal, node.Snapshot{
		Runs:   []node.Run{{Key: "pid:7:1", RunID: "r-00000000000a", Activity: model.ActivityRunning}},
		Health: node.Health{Interval: 2 * time.Second}, Usage: []model.AccountUsage{{Harness: "claude"}},
		Exits: map[string]model.Exit{"pid:6:1": model.ExitOnPurpose},
	})
	box := newFake("box", node.Snapshot{
		Runs:    []node.Run{boxRun(), {Key: "box/pid:1:1"}, {Key: "pid:x"}},
		Health:  node.Health{Interval: 15 * time.Second, Harnesses: []node.HarnessHealth{{Harness: "claude", Stale: true}}},
		Exits:   map[string]model.Exit{"pid:42:1791858000000000": model.ExitClosed, "../etc": model.ExitClosed},
		Prompts: map[string][]node.Prompt{"pid:42:1791858000000000": {{Hash: "h1"}}},
		Replies: map[string][]node.ReplyEnd{"pid:42:1791858000000000": {{ID: "o-1", How: node.ReplyTaken}}, "../etc": {{How: node.ReplyTaken}}},
	})
	box.harnesses = []node.HarnessInfo{{ID: "claude"}, {ID: "opencode"}}
	f := fleet.New(local, self, discard)
	f.Hold(box)
	snap := f.Snapshot()
	if len(snap.Runs) != 2 || snap.Runs[0].Key != "pid:7:1" || snap.Runs[0].RunID != "r-00000000000a" || snap.Runs[0].Host != "" {
		t.Fatalf("runs %+v", snap.Runs)
	}
	got := snap.Runs[1]
	want := node.Run{
		Key: "box/pid:42:1791858000000000", PID: 42, RunID: "box/r-000000000001", Attached: true, AttachedIn: model.PlaceTab,
		StartedBy: "box/pid:41:1791857000000000", Pane: node.Pane{Key: "box/pid:40:1791856000000000", RunID: "box/r-000000000002", Attached: true},
		Host: "box", Harness: "opencode", Activity: model.ActivityRunning,
	}
	if got.Key != want.Key || got.PID != want.PID || got.StartedBy != want.StartedBy || got.Pane != want.Pane || got.Host != want.Host ||
		got.Harness != want.Harness || got.RunID != want.RunID || got.Attached != want.Attached || got.AttachedIn != want.AttachedIn ||
		got.TTY != "" || got.Terminal != "" || got.TerminalID != "" {
		t.Errorf("the box's run = %+v, want %+v", got, want)
	}
	if len(snap.Exits) != 2 || snap.Exits["pid:6:1"] != model.ExitOnPurpose || snap.Exits["box/pid:42:1791858000000000"] != model.ExitClosed {
		t.Errorf("exits %v", snap.Exits)
	}
	if p := snap.Prompts["box/pid:42:1791858000000000"]; len(snap.Prompts) != 1 || len(p) != 1 || p[0].Hash != "h1" {
		t.Errorf("prompts %v", snap.Prompts)
	}
	if r := snap.Replies["box/pid:42:1791858000000000"]; len(snap.Replies) != 1 || len(r) != 1 || r[0] != (node.ReplyEnd{ID: "o-1", How: node.ReplyTaken}) {
		t.Errorf("replies %v", snap.Replies)
	}
	if snap.Health.Interval != 2*time.Second || len(snap.Usage) != 1 {
		t.Errorf("health %+v, usage %+v: want the local node's", snap.Health, snap.Usage)
	}
	if len(snap.Hosts) != 1 || !sameHost(snap.Hosts[0], node.Host{Name: "box", Answering: true, Stale: true, StaleIn: []string{"claude"}, Harnesses: []string{"claude", "opencode"}}) {
		t.Errorf("hosts %+v", snap.Hosts)
	}
	if _, ok := local.snap.Exits["box/pid:42:1791858000000000"]; ok {
		t.Error("the fleet wrote into the local node's exits")
	}
}

// An OpenCode session on a host is taken by its key, and while the host's
// view of one harness is stale only that one is said to be. Of a harness this
// Mac's node doesn't run, switched off in config.yaml, attn takes nothing
// from any host: no run, sign of it, or record.
func TestAHostsHarnesses(t *testing.T) {
	looked := time.Unix(1791858000, 0)
	runs := []node.Run{{Key: "pid:1:1", Harness: "claude"}, {Key: "opencode:ses_0a1B_x", Harness: "opencode"}, {Key: "opencode:ses_../x", Harness: "opencode"}}
	health := node.Health{Harnesses: []node.HarnessHealth{
		{Harness: "claude", LastSuccess: looked, Hooks: model.Hooks{Installed: true}},
		{Harness: "opencode", Hooks: model.Hooks{Installed: true}},
	}}
	both := []node.HarnessInfo{{ID: "claude"}, {ID: "opencode"}}
	tests := []struct {
		name string
		here []node.HarnessInfo
		runs []string
		want node.Host
	}{
		{"both", both, []string{"box/pid:1:1", "box/opencode:ses_0a1B_x"},
			node.Host{Name: "box", Answering: true, StaleIn: []string{"opencode"}, Harnesses: []string{"claude", "opencode"}, Hooked: []string{"claude", "opencode"}}},
		{"OpenCode off here", both[:1], []string{"box/pid:1:1"},
			node.Host{Name: "box", Answering: true, Harnesses: []string{"claude"}, Hooked: []string{"claude"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			keys := func(runs []node.Run) (keys []string) {
				for _, r := range runs {
					keys = append(keys, r.Key)
				}
				return keys
			}
			local := newFake(model.HostLocal, node.Snapshot{})
			local.harnesses = tt.here
			box := &logging{fakeNode: newFake("box", node.Snapshot{Runs: runs, Health: health})}
			box.harnesses = both
			box.status.Harnesses = []model.HostHarness{{ID: "claude"}, {ID: "opencode"}}
			box.shownAs = node.Host{Name: "box", Answering: true, StaleIn: node.StaleIn(health), Harnesses: []string{"claude", "opencode"}, Hooked: []string{"claude", "opencode"}}
			box.shownSnap = box.snap
			box.held = []node.HostRecord{{Runs: runs, StaleIn: node.StaleIn(health)}}
			f := fleet.New(local, self, discard)
			f.Hold(box)
			snap := f.Snapshot()
			if got := keys(snap.Runs); !slices.Equal(got, tt.runs) || !sameHost(snap.Hosts[0], tt.want) {
				t.Errorf("runs %q of %+v, want %q of %+v", got, snap.Hosts[0], tt.runs, tt.want)
			}
			rec := f.Pending()[0]
			if got := keys(rec.Runs); !slices.Equal(got, tt.runs) || !slices.Equal(rec.Harnesses, tt.want.Harnesses) || !slices.Equal(rec.Hooked, tt.want.Hooked) || !slices.Equal(rec.StaleIn, tt.want.StaleIn) {
				t.Errorf("record %+v, want the runs %q", rec, tt.runs)
			}
			if shown := f.Hosts()[1].Harnesses; len(shown) != len(tt.here) {
				t.Errorf("the host shows %+v, want %d harnesses", shown, len(tt.here))
			}

			plain := newFake("box", box.snap)
			plain.harnesses = both
			f = fleet.New(local, self, discard)
			f.Hold(plain)
			if snap := f.Snapshot(); !slices.Equal(keys(snap.Runs), tt.runs) || !sameHost(snap.Hosts[0], tt.want) {
				t.Errorf("a host without a log: %+v, want %+v", snap.Hosts[0], tt.want)
			}
		})
	}
}

// Which of a host's harnesses keep a queue, and how attn's hooks stand in those
// that don't run them, are its own, in clean words, for the harnesses attn takes
// from it: with a log reader, and without one.
func TestAHostsQueues(t *testing.T) {
	health := node.Health{Harnesses: []node.HarnessHealth{
		{Harness: "claude", Hooks: model.Hooks{Installed: true}},
		{Harness: "codex", Hooks: model.Hooks{Waiting: "trust\x1b[31m them"}},
		{Harness: "opencode", Hooks: model.Hooks{Unsure: "why"}},
	}}
	theirs := []node.HarnessInfo{{ID: "claude", Capabilities: []string{model.CapReply}}, {ID: "codex", Capabilities: []string{model.CapQueue}}, {ID: "opencode", Capabilities: []string{model.CapQueue}}}
	both := &logging{fakeNode: newFake("box", node.Snapshot{Health: health})}
	both.shownAs = node.Host{Name: "box", Answering: true, Harnesses: []string{"claude", "codex", "opencode"}, Queues: []string{"codex", "opencode"}, Replying: []string{"claude"}, Hooked: []string{"claude"}, Unhooked: health.Unhooked()}
	both.shownSnap = both.snap
	plain := newFake("box", both.snap)
	for name, box := range map[string]fleet.Member{"with a log reader": both, "without": plain} {
		both.harnesses, plain.harnesses = theirs, theirs
		local := newFake(model.HostLocal, node.Snapshot{})
		local.harnesses = theirs[:2] // OpenCode is off here
		f := fleet.New(local, self, discard)
		f.Hold(box)
		got := f.Snapshot().Hosts[0]
		if !slices.Equal(got.Queues, []string{"codex"}) || len(got.Unhooked) != 1 || got.Unhooked["codex"].Waiting == "" || strings.Contains(got.Unhooked["codex"].Waiting, "\x1b") {
			t.Errorf("%s: queues %q, unhooked %+v", name, got.Queues, got.Unhooked)
		}
	}
}

// A host that doesn't answer adds no runs; the snapshot says since when
// and why.
func TestAHostNotAnswering(t *testing.T) {
	since := time.Unix(1791858000, 0)
	box := newFake("box", node.Snapshot{Runs: []node.Run{boxRun()}})
	box.status = model.Host{Name: "box", State: model.HostOffline, Since: since, Why: "exit status 1: no such container"}
	f := fleet.New(newFake(model.HostLocal, node.Snapshot{}), self, discard)
	f.Hold(box)
	snap := f.Snapshot()
	if len(snap.Runs) != 0 || len(snap.Hosts) != 1 ||
		!sameHost(snap.Hosts[0], node.Host{Name: "box", Since: since, Why: "exit status 1: no such container"}) {
		t.Errorf("snapshot %+v", snap)
	}
}

// A provider host's provider, its machine, and since when, come from its
// status, for a host with a log reader too, whose own view doesn't know
// them, though when that view was read is the reader's: asleep and offline,
// or running and answering. Any other host's are empty.
func TestAHostsMachine(t *testing.T) {
	since, asleepAt, read := time.Unix(1791858000, 0), time.Unix(1791858600, 0), time.Unix(1791858300, 0)
	box := newFake("box", node.Snapshot{Runs: []node.Run{boxRun()}})
	box.status = model.Host{Name: "box", State: model.HostOffline, Since: since, Why: "box is asleep", Provider: "exe", Machine: "box",
		MachineState: model.MachineAsleep, MachineSince: asleepAt}
	lab := &logging{fakeNode: newFake("lab", node.Snapshot{})}
	lab.status = model.Host{Name: "lab", State: model.HostConnected, Since: since, Provider: "exe", Machine: "lab", MachineState: model.MachineRunning,
		MachineSince: since}
	lab.shownAs = node.Host{Name: "lab", Answering: true, Since: since, Harnesses: []string{"claude"}, ReadAt: read}
	vm := newFake("vm", node.Snapshot{})
	vm.status = model.Host{Name: "vm", State: model.HostOffline, Since: since, Why: "no route to vm"}
	f := fleet.New(newFake(model.HostLocal, node.Snapshot{}), self, discard)
	f.Hold(box)
	f.Hold(lab)
	f.Hold(vm)
	snap := f.Snapshot()
	want := []node.Host{
		{Name: "box", Since: since, Why: "box is asleep", Provider: "exe", Machine: model.MachineAsleep, MachineSince: asleepAt},
		{Name: "lab", Answering: true, Since: since, Harnesses: []string{"claude"}, ReadAt: read, Provider: "exe", Machine: model.MachineRunning,
			MachineSince: since},
		{Name: "vm", Since: since, Why: "no route to vm"},
	}
	if len(snap.Runs) != 0 || !slices.EqualFunc(snap.Hosts, want, sameHost) {
		t.Errorf("hosts %+v, runs %+v; want %+v and no runs", snap.Hosts, snap.Runs, want)
	}
}

// A call naming a prefixed run goes to that host with the prefix removed;
// any other goes to the local node. An unknown host is refused as no such
// run, except Stop, which is a no-op.
func TestRouting(t *testing.T) {
	ctx := t.Context()
	local, box := newFake(model.HostLocal, node.Snapshot{}), newFake("box", node.Snapshot{})
	f := fleet.New(local, self, discard)
	f.Hold(box)
	_, _ = f.Process(ctx, "box/pid:1:2")
	_ = f.End(ctx, "box/pid:1:2")
	_, _ = f.LeftBehind(ctx, "box/pid:1:2", nil)
	_ = f.Send(ctx, "box/r-1", node.Reply{Text: "hi"})
	_ = f.Stop(ctx, "box/r-1")
	_, _ = f.Process(ctx, "pid:3:4")
	_ = f.Send(ctx, "r-2", node.Reply{Text: "hi"})
	_, _ = f.Transcript(ctx, node.TranscriptQuery{SessionID: "s"})
	_, _ = f.Search(ctx, node.SearchQuery{SessionID: "s"})
	_, _ = f.Work(ctx, node.WorkQuery{SessionID: "s"})
	_, _ = f.Facts(ctx, node.FactsQuery{SessionID: "s"})
	_, _ = f.Recall(ctx, node.LostRun{Key: "pid:6:6"})
	_, _ = f.Start(ctx, node.RunSpec{ID: "r-3"})
	_, _ = f.Restart(ctx, node.RestartSpec{ID: "r-3", Replace: "pid:5:5"})
	_ = f.ReadyEnd(ctx, "pid:3:4")
	_, _ = f.ReadyRestart(ctx, node.RestartSpec{ID: "r-3"})
	_ = f.Hint(ctx, nil)
	_ = f.StatusLines(ctx, model.StatusLineOn, model.ViewZen)
	_, _ = f.Hosting(ctx)
	_, _ = f.ServerGone("7@1")
	_, _ = f.EndIdle(ctx)
	f.Ingest(model.HookEvent{Event: "Stop"})
	if got, want := box.callsMade(), []string{"process pid:1:2", "end pid:1:2", "left-behind pid:1:2", "send r-1", "stop r-1"}; !slices.Equal(got, want) {
		t.Errorf("the box was asked %q, want %q", got, want)
	}
	want := []string{"process pid:3:4", "send r-2", "transcript s", "search s", "work s", "facts s", "recall pid:6:6", "start r-3", "restart r-3 replacing pid:5:5", "ready-end pid:3:4", "ready-restart r-3", "hint",
		"status-lines", "hosting", "server-gone 7@1", "end-idle", "ingest Stop"}
	if got := local.callsMade(); !slices.Equal(got, want) {
		t.Errorf("the local node was asked %q, want %q", got, want)
	}
	for call, err := range map[string]error{
		"Process":    func() error { _, err := f.Process(ctx, "gone/pid:1:2"); return err }(),
		"End":        f.End(ctx, "gone/pid:1:2"),
		"LeftBehind": func() error { _, err := f.LeftBehind(ctx, "gone/pid:1:2", nil); return err }(),
		"Send":       f.Send(ctx, "gone/r-1", node.Reply{Text: "hi"}),
	} {
		if err == nil || !strings.Contains(err.Error(), "no host holds gone/") {
			t.Errorf("%s on a host the fleet doesn't hold: %v", call, err)
		}
	}
	if err := f.Stop(ctx, "gone/r-1"); err != nil {
		t.Errorf("Stop on a host the fleet doesn't hold: %v", err)
	}
	if n, ok := f.For("box"); !ok || n != box {
		t.Errorf("For(box) = %v, %v", n, ok)
	}
	if n, ok := f.For(model.HostLocal); !ok || n != local {
		t.Errorf("For(local) = %v, %v", n, ok)
	}
	if _, ok := f.For("gone"); ok {
		t.Error("For(gone) found a node")
	}
	if hosts := f.Hosts(); len(hosts) != 2 || hosts[0].Name != model.HostLocal || hosts[1].Name != "box" {
		t.Errorf("hosts %+v", hosts)
	}
}

// A host's hosted runs keep their run ids, named with the host as their
// keys are, and where a terminal there shows them; a run id attn doesn't
// make is dropped, as an odd key is, logged once, and the run shown as
// one attn doesn't host.
func TestAHostsHostedRunsKeepTheirIDs(t *testing.T) {
	odd := boxRun()
	odd.RunID, odd.AttachedIn, odd.Pane = "../r-1", model.PlaceSplit, node.Pane{}
	strange := boxRun()
	strange.Key, strange.AttachedIn, strange.Pane = "pid:43:1791858000000000", "elsewhere", node.Pane{}
	box := newFake("box", node.Snapshot{Runs: []node.Run{odd, strange}})
	var logs strings.Builder
	f := fleet.New(newFake(model.HostLocal, node.Snapshot{}), self, slog.New(slog.NewTextHandler(&logs, nil)))
	f.Hold(box)
	for range 2 {
		runs := f.Snapshot().Runs
		if len(runs) != 2 || runs[0].RunID != "" || runs[0].Attached || runs[0].AttachedIn != "" ||
			runs[1].RunID != "box/r-000000000001" || !runs[1].Attached || runs[1].AttachedIn != "" {
			t.Errorf("runs %+v", runs)
		}
	}
	if n := strings.Count(logs.String(), "left out a run id attn doesn't make"); n != 1 {
		t.Errorf("logged %d times:\n%s", n, logs.String())
	}
}

// Start and Restart go to the host their run id names, the prefix removed,
// with the process a restart replaces that host's; the run started is
// named as the snapshot names it. A host the fleet doesn't hold, or a
// replaced process of another host, starts nothing.
func TestStartAndRestartRouteByPrefix(t *testing.T) {
	ctx := t.Context()
	local, box := newFake(model.HostLocal, node.Snapshot{}), newFake("box", node.Snapshot{})
	f := fleet.New(local, self, discard)
	f.Hold(box)
	started, err := f.Start(ctx, node.RunSpec{ID: "box/r-000000000001"})
	if err != nil || started != (node.Started{ID: "box/r-000000000001", Key: "box/pid:9:9", Server: "9@9"}) {
		t.Errorf("Start on box = %+v, %v", started, err)
	}
	restarted, err := f.Restart(ctx, node.RestartSpec{ID: "box/r-000000000001", Replace: "box/pid:7:7"})
	if err != nil || restarted.ID != "box/r-000000000001" || restarted.Key != "box/pid:9:9" {
		t.Errorf("Restart on box = %+v, %v", restarted, err)
	}
	if started, err := f.Start(ctx, node.RunSpec{ID: "r-000000000002"}); err != nil || started != (node.Started{ID: "r-000000000002", Key: "pid:9:9", Server: "9@9"}) {
		t.Errorf("Start here = %+v, %v", started, err)
	}
	if _, err := f.Start(ctx, node.RunSpec{ID: "gone/r-000000000003"}); !errors.Is(err, node.ErrNotAnswering) {
		t.Errorf("Start on a host the fleet doesn't hold: %v", err)
	}
	if _, err := f.Restart(ctx, node.RestartSpec{ID: "box/r-000000000001", Replace: "pid:7:7"}); !errors.Is(err, node.ErrNoRun) {
		t.Errorf("Restart replacing this machine's process on box: %v", err)
	}
	if got, want := box.callsMade(), []string{"start r-000000000001", "restart r-000000000001 replacing pid:7:7"}; !slices.Equal(got, want) {
		t.Errorf("the box was asked %q, want %q", got, want)
	}
	if got, want := local.callsMade(), []string{"start r-000000000002"}; !slices.Equal(got, want) {
		t.Errorf("this machine's node was asked %q, want %q", got, want)
	}
}

// Refresh waits on each answering host at most hostRefreshWait and never
// on one that doesn't; SetWatched reaches every node; Changed fires when
// any node's does.
func TestRefreshWatchedAndChanged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		local, slow, down := newFake(model.HostLocal, node.Snapshot{}), newFake("slow", node.Snapshot{}), newFake("down", node.Snapshot{})
		slow.refresh = 3 * time.Second
		down.status.State, down.refresh = model.HostOffline, time.Hour
		f := fleet.New(local, self, discard)
		f.Hold(slow)
		f.Hold(down)
		for _, c := range []struct{ local, want time.Duration }{{0, 500 * time.Millisecond}, {2 * time.Second, 2 * time.Second}} {
			local.refresh = c.local
			began := time.Now()
			if err := f.Refresh(t.Context()); err != nil || time.Since(began) != c.want {
				t.Errorf("Refresh, the local node taking %v: %v after %v, want %v", c.local, err, time.Since(began), c.want)
			}
		}
		if calls := down.callsMade(); len(calls) != 0 {
			t.Errorf("a host that doesn't answer was asked %q", calls)
		}
		f.SetWatched(true)
		for _, n := range []*fakeNode{local, slow, down} {
			if !slices.Equal(n.watched, []bool{true}) {
				t.Errorf("%s was told %v", n.name, n.watched)
			}
		}
		ctx, cancel := context.WithCancel(t.Context())
		ran := make(chan struct{})
		go func() {
			defer close(ran)
			_ = f.Run(ctx)
		}()
		down.changed <- struct{}{}
		select {
		case <-f.Changed():
		case <-time.After(time.Second):
			t.Error("no Changed after a host's")
		}
		cancel()
		<-ran
	})
}

// When two hosts reach one node, the second is refused, naming the first,
// until the first releases it.
func TestTwoHostsReachingOneNode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFake("theirs", node.Snapshot{})
		info := node.Info{ID: "n-0123456789ab", Host: "box-machine"}
		srv := wire.NewServer(n, wire.Self(info, "0123abcd"), discard)
		ln := newPipeListener()
		ctx, cancel := context.WithCancel(t.Context())
		var running sync.WaitGroup
		running.Go(func() { _ = srv.Serve(ctx, ln) })
		f := fleet.New(newFake(model.HostLocal, node.Snapshot{}), self, discard)
		remote := func(name string) *wire.Remote {
			return wire.NewRemote(wire.RemoteOptions{Name: name, Kind: model.HostKindExec, Conn: ln,
				Version: version.Version, Commit: version.Commit, Claims: f, Log: discard})
		}
		first, second := remote("box"), remote("box2")
		f.Hold(first)
		f.Hold(second)
		running.Go(func() { _ = first.Run(ctx) })
		await(t, first, model.HostConnected)
		running.Go(func() { _ = second.Run(ctx) })
		h := await(t, second, model.HostRefused)
		if want := "refused: box reaches the node n-0123456789ab already, which box2 reaches too: a node is one host's"; h.Why != want {
			t.Errorf("why %q, want %q", h.Why, want)
		}
		cancel()
		running.Wait()
	})
}

// Of two names for one node, the one attn.db reads its log through keeps
// it, even when the other answers first; a host attn.db knows that is no
// longer held claims nothing.
func TestTwoNamesForOneNode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFake("theirs", node.Snapshot{})
		srv := wire.NewServer(n, wire.Self(node.Info{ID: "n-0123456789ab", Host: "box-machine"}, "0123abcd"), discard)
		ln := newPipeListener()
		ctx, cancel := context.WithCancel(t.Context())
		var running sync.WaitGroup
		running.Go(func() { _ = srv.Serve(ctx, ln) })
		f := fleet.New(newFake(model.HostLocal, node.Snapshot{}), self, discard)
		f.Know("box", "n-0123456789ab")
		f.Know("gone", "n-ba9876543210")
		remote := func(name string) *wire.Remote {
			return wire.NewRemote(wire.RemoteOptions{Name: name, Kind: model.HostKindSSH, Conn: ln,
				Version: version.Version, Commit: version.Commit, Claims: f, Log: discard})
		}
		alias, known := remote("alias"), remote("box")
		f.Hold(alias)
		f.Hold(known)
		running.Go(func() { _ = alias.Run(ctx) })
		h := await(t, alias, model.HostRefused)
		if want := "refused: box reaches the node n-0123456789ab, which alias reaches too: a node is one host's, and attn follows it as box"; h.Why != want {
			t.Errorf("why %q, want %q", h.Why, want)
		}
		running.Go(func() { _ = known.Run(ctx) })
		await(t, known, model.HostConnected)
		if err := f.Claim("other", "n-ba9876543210"); err != nil {
			t.Errorf("a node attn.db knows by a host no longer held: %v", err)
		}
		cancel()
		running.Wait()
	})
}

func await(t *testing.T, r *wire.Remote, state model.HostState) model.Host {
	t.Helper()
	for range 6000 {
		if h := r.Status(); h.State == state {
			return h
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s: %+v, not %s", r.Name(), r.Status(), state)
	return model.Host{}
}

type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (*pipeListener) Addr() net.Addr { return &net.UnixAddr{Name: "pipe", Net: "unix"} }

func (l *pipeListener) Dial(ctx context.Context) (io.ReadWriteCloser, error) {
	client, server := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-l.closed:
		return nil, errors.New("closed")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// A host is stale while its node is, including before the node's first
// observation, since a just-started node answers at once with no runs.
func TestAHostsViewIsStaleUntilItsNodeLooks(t *testing.T) {
	looked := node.HarnessHealth{Harness: "claude", LastSuccess: time.Unix(1791858000, 0)}
	for _, c := range []struct {
		name   string
		health node.Health
		stale  bool
	}{
		{"looked", node.Health{Harnesses: []node.HarnessHealth{looked}}, false},
		{"not yet", node.Health{Harnesses: []node.HarnessHealth{{Harness: "claude"}}}, true},
		{"stale", node.Health{Harnesses: []node.HarnessHealth{{Harness: "claude", LastSuccess: looked.LastSuccess, Stale: true}}}, true},
		{"no harness", node.Health{}, true},
	} {
		f := fleet.New(newFake(model.HostLocal, node.Snapshot{}), self, discard)
		f.Hold(newFake("box", node.Snapshot{Health: c.health}))
		if got := f.Snapshot().Hosts[0].Stale; got != c.stale {
			t.Errorf("%s: stale %v, want %v", c.name, got, c.stale)
		}
	}
}

// logging is a host whose node keeps a log; it records what the fleet
// tells it.
type logging struct {
	*fakeNode
	shownAs   node.Host
	shownSnap node.Snapshot
	held      []node.HostRecord
	told      []string
}

func (l *logging) Shown() (node.Host, node.Snapshot) { return l.shownAs, l.shownSnap }
func (l *logging) Pending() []node.HostRecord        { return l.held }
func (l *logging) Took(seq uint64)                   { l.told = append(l.told, fmt.Sprintf("took %d", seq)) }
func (l *logging) Refused(seq uint64, err error) {
	l.told = append(l.told, fmt.Sprintf("refused %d: %v", seq, err))
}
func (l *logging) Committed(pos node.Position) {
	l.told = append(l.told, fmt.Sprintf("committed %d", pos.Seq))
}

// A logging host shows as its reader says: offline while catching up,
// then its runs, named for it. Its pending records are named the same way
// with its harnesses, and Took, Refused and Committed reach it.
func TestAHostsLog(t *testing.T) {
	box := &logging{fakeNode: newFake("box", node.Snapshot{})}
	box.harnesses = []node.HarnessInfo{{ID: "claude"}}
	since := time.Unix(1791858000, 0)
	box.shownAs = node.Host{Name: "box", Since: since, Why: "catching up on what its node logged meanwhile"}
	f := fleet.New(newFake(model.HostLocal, node.Snapshot{}), self, discard)
	f.Hold(box)
	if snap := f.Snapshot(); len(snap.Runs) != 0 || !sameHost(snap.Hosts[0], box.shownAs) {
		t.Errorf("catching up: %+v", snap)
	}
	at := node.Position{Node: "n-0123456789ab", Epoch: "0a1b2c3d", Seq: 7}
	box.held = []node.HostRecord{{Position: at, Runs: []node.Run{boxRun(), {Key: "box/x"}}, Exits: map[string]model.Exit{"pid:42:1791858000000000": model.ExitClosed}}}
	recs := f.Pending()
	if len(recs) != 1 || recs[0].Host != "box" || !slices.Equal(recs[0].Harnesses, []string{"claude"}) || len(recs[0].Runs) != 1 ||
		recs[0].Runs[0].Key != "box/pid:42:1791858000000000" || recs[0].Runs[0].Host != "box" || recs[0].Runs[0].RunID != "box/r-000000000001" ||
		recs[0].Exits["box/pid:42:1791858000000000"] != model.ExitClosed || recs[0].Position != at {
		t.Errorf("the box's records: %+v", recs)
	}
	f.Took("box", 7)
	f.Refused("box", 8, errors.New("disk full"))
	f.Took("gone", 9)
	f.Committed(map[string]node.Position{"box": at, "gone": at})
	if want := []string{"took 7", "refused 8: disk full", "committed 7"}; !slices.Equal(box.told, want) {
		t.Errorf("the box was told %q, want %q", box.told, want)
	}
	box.shownAs = node.Host{Name: "box", Answering: true, Since: since, Harnesses: []string{"claude"}, Log: at}
	box.shownSnap = node.Snapshot{Runs: []node.Run{boxRun()}, Log: at}
	snap := f.Snapshot()
	if len(snap.Runs) != 1 || snap.Runs[0].Key != "box/pid:42:1791858000000000" || snap.Hosts[0].Log != at || !snap.Hosts[0].Answering {
		t.Errorf("caught up: %+v", snap)
	}
}

// A thread that Codex's server runs on a host is taken by its key wherever one
// is named: its runs, their exits and prompts, its log's records, and the runs
// its node hasn't seen since it began. A key of any other shape is taken
// nowhere.
func TestAHostsCodexThreads(t *testing.T) {
	const good = "codex:019a0000-0000-7000-8000-000000000001"
	looked := time.Unix(1791858000, 0)
	snap := node.Snapshot{
		Exits: map[string]model.Exit{good: model.ExitClosed}, Prompts: map[string][]node.Prompt{good: {{Hash: "h1"}}}, Unseen: []string{good},
		Runs:   []node.Run{{Key: good, Harness: "codex"}},
		Health: node.Health{Harnesses: []node.HarnessHealth{{Harness: "codex", LastSuccess: looked}}},
	}
	for _, odd := range []string{"codex:", "codex:../etc/passwd", good + "0", "codex:019A0000-0000-7000-8000-000000000001", "codex:019a0000-0000-7000-8000-00000000000\n"} {
		snap.Runs = append(snap.Runs, node.Run{Key: odd, Harness: "codex"})
		snap.Exits[odd], snap.Prompts[odd], snap.Unseen = model.ExitClosed, []node.Prompt{{Hash: "h2"}}, append(snap.Unseen, odd)
	}
	its := []node.HarnessInfo{{ID: "codex"}}
	local := newFake(model.HostLocal, node.Snapshot{})
	local.harnesses = its
	plain := newFake("box", snap)
	plain.harnesses = its
	logs := &logging{fakeNode: plain, shownAs: node.Host{Name: "box", Answering: true, Harnesses: []string{"codex"}}, shownSnap: snap,
		held: []node.HostRecord{{Runs: snap.Runs, Exits: snap.Exits}}}
	const want = "box/" + good
	for name, m := range map[string]fleet.Member{"without a log": plain, "with one": logs} {
		f := fleet.New(local, self, discard)
		f.Hold(m)
		got := f.Snapshot()
		if len(got.Runs) != 1 || got.Runs[0].Key != want || len(got.Exits) != 1 || got.Exits[want] != model.ExitClosed || len(got.Prompts) != 1 || len(got.Prompts[want]) != 1 ||
			!slices.Equal(got.Hosts[0].Unseen, []string{want}) {
			t.Errorf("%s: %+v", name, got)
		}
		if recs := f.Pending(); len(recs) == 1 && (len(recs[0].Runs) != 1 || recs[0].Runs[0].Key != want || len(recs[0].Exits) != 1) {
			t.Errorf("%s, its record: %+v", name, recs[0])
		}
	}
}

func TestUnholdOneHost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f := fleet.New(newFake(model.HostLocal, node.Snapshot{}), self, slog.Default())
		for _, n := range []string{"box", "other"} {
			f.Hold(newFake(n, node.Snapshot{}))
		}
		go func() { _ = f.Run(ctx) }()
		synctest.Wait()
		for range 2 {
			if err := f.Unhold(ctx, "box"); err != nil {
				t.Fatal(err)
			}
		}
		if _, ok := f.For("box"); ok || len(f.Hosts()) != 2 || len(f.Snapshot().Hosts) != 1 {
			t.Fatalf("hosts: %+v", f.Hosts())
		}
		<-f.Changed()
		n, ok := f.For("other")
		if !ok {
			t.Fatal("lost other host")
		}
		n.(*fakeNode).changed <- struct{}{}
		<-f.Changed()
	})
}

func TestReplaceOneHost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f := fleet.New(newFake(model.HostLocal, node.Snapshot{}), self, slog.Default())
		go func() { _ = f.Run(ctx) }()
		synctest.Wait()
		f.SetWatched(true)
		other := newFake("other", node.Snapshot{})
		f.Replace("other", func() fleet.Member { return other })
		first := newFake("box", node.Snapshot{})
		f.Replace("box", func() fleet.Member { return first })
		synctest.Wait()
		<-f.Changed()
		next := newFake("box", node.Snapshot{})
		f.Replace("box", func() fleet.Member {
			if n, _ := f.For("box"); n != first {
				t.Fatal("host disappeared during move")
			}
			return next
		})
		synctest.Wait()
		<-f.Changed()
		if n, _ := f.For("box"); n != next || len(f.Hosts()) != 3 || !slices.Equal(next.watched, []bool{true}) {
			t.Fatal("new host not watched or routed")
		}
		first.changed <- struct{}{}
		synctest.Wait()
		select {
		case <-f.Changed():
			t.Fatal("old connection still forwarding")
		default:
		}
		for _, m := range []*fakeNode{other, next} {
			m.changed <- struct{}{}
			<-f.Changed()
		}
	})
}

type countingLogger struct {
	*logging
	snapCalls int
}

func (c *countingLogger) Snapshot() node.Snapshot {
	c.snapCalls++
	return c.logging.Snapshot()
}

// Pending must not clone a member's Snapshot when that member has no pending
// log records.
func TestPendingSkipsSnapshotWhenEmpty(t *testing.T) {
	f := fleet.New(newFake(model.HostLocal, node.Snapshot{}), self, slog.Default())
	cl := &countingLogger{logging: &logging{fakeNode: newFake("box", node.Snapshot{})}}
	f.Hold(cl)
	if got := f.Pending(); len(got) != 0 {
		t.Fatalf("Pending = %v, want empty", got)
	}
	if cl.snapCalls != 0 {
		t.Errorf("Snapshot called %d times on empty Pending, want 0", cl.snapCalls)
	}
}
