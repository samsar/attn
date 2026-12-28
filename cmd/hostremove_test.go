package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samsar/attn/internal/api"
	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/hostinstall"
	"github.com/samsar/attn/internal/state"
)

// attn host remove's question says of each agent there what is true of it: one
// runs on without attn only where its session does, and one that has ended counts
// only while it is on the board. attn's tmux there holds none by then, so one it
// held, which you just ended, has, though the host still showed it a moment ago.
func TestHostRemoveSaysWhatRunsOn(t *testing.T) {
	const (
		kept     = iota // in a terminal of yours there
		held            // in attn's tmux there
		done            // archived, its session left running, in a terminal of yours
		ending          // archived, attn ending its session
		gone            // archived, attn having ended its session
		parked          // paused, its session ended since
		exited          // on the board: its process went unasked
		finished        // off the board: ended by itself
	)
	const none = "No agent there is on the board."
	for _, tt := range []struct {
		agents []int
		want   string
	}{
		{nil, none},
		{[]int{kept}, "1 agent there runs on without attn."},
		{[]int{kept, kept}, "2 agents there run on without attn."},
		{[]int{ending}, none},
		{[]int{gone}, none},
		{[]int{finished}, none},
		{[]int{done}, "1 archived agent there runs on without attn."},
		{[]int{done, done}, "2 archived agents there run on without attn."},
		{[]int{kept, done, ending}, "2 agents there run on without attn, 1 of them archived."},
		{[]int{held}, "1 agent on the board has ended there already."},
		{[]int{parked, exited}, "2 agents on the board have ended there already."},
		{[]int{kept, parked, gone, finished}, "1 agent there runs on without attn. 1 agent on the board has ended there already."},
	} {
		runOn := func(host string, pid int, hosted bool) node.Run {
			r := node.Run{Key: node.OnHost(host, node.ProcessKey(pid, time.UnixMicro(int64(pid)))), Harness: model.HarnessClaude, PID: pid, StartedAt: time.UnixMicro(int64(pid)),
				Host: host, Kind: model.KindInteractive, Cwd: "/home/dev/keep", Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone}
			if hosted {
				r.RunID = fmt.Sprintf("%s/r-%012x", host, pid)
			}
			return r
		}
		look := func(exits map[string]model.Exit, runs ...node.Run) node.Snapshot {
			return node.Snapshot{Health: healthy, Runs: append(runs, runOn("box", 99, false)), Exits: exits, Hosts: []node.Host{
				{Name: "vm", Answering: true, Harnesses: []string{model.HarnessClaude}}, {Name: "box", Answering: true, Harnesses: []string{model.HarnessClaude}},
			}}
		}
		var runs, live []node.Run
		exits := map[string]model.Exit{}
		for i, is := range tt.agents {
			r := runOn("vm", i+1, is == held || is == ending || is == gone)
			runs = append(runs, r)
			switch is {
			case kept, held, done, ending:
				live = append(live, r)
			case exited:
				exits[r.Key] = model.ExitVanished
			case finished:
				exits[r.Key] = model.ExitOnPurpose
			}
		}
		n := apitest.NewNode(look(nil, runs...))
		s := apitest.Start(t, n, apitest.Options{Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow }, Hosts: true})
		for i, is := range tt.agents {
			action, req := model.ActionDone, model.ActionRequest{}
			switch is {
			case ending, gone:
				req.Process = model.ProcessEnd
			case parked:
				action = model.ActionPark
			case done:
			default:
				continue
			}
			if _, err := s.State.Act(state.AgentID("vm", runs[i].Key), action, req, "k-"+strconv.Itoa(i), cliNow); err != nil {
				t.Fatal(err)
			}
		}
		n.Set(look(exits, live...))
		s.API.Sync()
		if got := removeQuestion(t.Context(), s.Client, config.Harnesses{}, "vm", hostinstall.Probe{}); !strings.Contains(got, "journal. "+tt.want+" Remove vm?") {
			t.Errorf("%v: %q, want %q", tt.agents, got, tt.want)
		}
	}
}

// One you archived whose process attn ended, and that hasn't exited in time, runs
// on without attn too, though its session is gone. But not where systemd keeps the
// node: the removal stops the scope that it runs in.
func TestHostRemoveSaysWhatOutlivesItsEnding(t *testing.T) {
	const run = "r-000000000001"
	for kept, want := range map[string]string{
		model.KeptDetached:  "1 archived agent there runs on without attn.",
		model.KeptBySystemd: "No agent there is on the board.",
	} {
		start := time.UnixMicro(1)
		r := node.Run{Key: node.OnHost("vm", node.ProcessKey(1, start)), Harness: model.HarnessClaude, PID: 1, StartedAt: start, RunID: node.OnHost("vm", run),
			Host: "vm", Kind: model.KindInteractive, Cwd: "/home/dev/keep", Terminal: model.TerminalTmux, Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone}
		snap := node.Snapshot{Health: healthy, Runs: []node.Run{r}, Hosts: []node.Host{{Name: "vm", Answering: true, Harnesses: []string{model.HarnessClaude}}}}
		n := apitest.NewNode(snap)
		hosting := node.Hosting{Server: node.ServerName(7, start)}
		n.SetHosting(func(context.Context) (node.Hosting, error) { return hosting, nil })
		var since atomic.Int64
		now := func() time.Time { return cliNow.Add(time.Duration(since.Load())) }
		s := apitest.Start(t, n, apitest.Options{Start: cliNow.Add(-time.Hour), Now: now, Hosts: true,
			API: func(o *api.Options) { o.Hosts = keptVM{outlives{n}, kept} }})
		if err := s.State.BeginHosted(node.RunSpec{ID: r.RunID, Harness: r.Harness, Dir: r.Cwd}, cliNow); err != nil {
			t.Fatal(err)
		}
		listed := node.Hosting{Server: hosting.Server, Runs: []string{r.RunID}}
		s.State.JudgeHosting("vm", listed, outlives{n}.ServerGone, cliNow)
		if _, err := s.State.Act(state.AgentID("vm", r.Key), model.ActionDone, model.ActionRequest{Process: model.ProcessEnd}, "k-1", cliNow); err != nil {
			t.Fatal(err)
		}
		for at := time.Second; at < 2*time.Minute; at += 15 * time.Second { // as the daemon looks
			since.Store(int64(at))
			s.API.Sync()
			s.State.JudgeHosting("vm", hosting, outlives{n}.ServerGone, now())
		}
		if got := removeQuestion(t.Context(), s.Client, config.Harnesses{}, "vm", hostinstall.Probe{}); !strings.Contains(got, "journal. "+want+" Remove vm?") {
			t.Errorf("its node kept by %s: %q, want %q", kept, got, want)
		}
	}
}

// outlives is a node on which each process that attn asks after runs still.
type outlives struct{ *apitest.Node }

func (outlives) ServerGone(string) (bool, error) { return false, nil }

// keptVM is a daemon's hosts, this Mac and vm, whose node is kept so.
type keptVM struct {
	node node.Node
	kept string
}

func (h keptVM) For(string) (node.Node, bool) { return h.node, true }

func (h keptVM) Hosts() []model.Host {
	return []model.Host{
		{Name: model.HostLocal, Kind: model.HostKindLocal, State: model.HostConnected},
		{Name: "vm", Kind: model.HostKindSSH, State: model.HostConnected, Kept: &model.HostKept{By: h.kept}},
	}
}

// Whose files a removal leaves: of each harness attn may have had there, not of
// one that is off here.
func TestWhoseFilesARemovalLeaves(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	for _, tt := range []struct{ on, want string }{
		{"  codex: {enabled: true}\n  antigravity: {enabled: true}\n", "Claude's, OpenCode's, Codex's and Antigravity's"},
		{"  codex: {enabled: true}\n  antigravity: {enabled: false}\n", "Claude's, OpenCode's and Codex's"},
	} {
		if err := os.WriteFile(path, []byte("harnesses:\n"+tt.on), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, ok := config.HarnessesIn(path)
		if !ok || !cfg.Runs(model.HarnessCodex) {
			t.Fatalf("%+v, %v", cfg, ok)
		}
		if got := whoseFiles(cfg, nil); got != tt.want {
			t.Errorf("%q, want %q", got, tt.want)
		}
	}
}

// attn host remove right after an ending waits for the sessions that attn is
// ending there, and for no other: a Codex takes a few seconds to quit. One of
// yours there refuses it at once, also once the session of the one that attn ends
// has gone and its process hasn't; one that takes too long does in the end, by the
// clock, however long each look at the host takes.
func TestHostRemoveWaitsForAnEnding(t *testing.T) {
	const run, held, ending = "r-000000000001", "attn's tmux on vm holds 1 session: end them there", "attn is ending 1 agent in its tmux on vm still: try again in a moment"
	for _, tt := range []struct {
		name     string
		archived bool
		sessions int
		runs     []string // those of the sessions that are of attn's runs
		gone     int      // after so many pauses; never where 0
		looks    time.Duration
		pauses   int
		says     string // on stderr; "" where it is removed
	}{
		{"quits", true, 1, []string{run}, 3, 0, 3, ""},
		{"takes too long", true, 1, []string{run}, 0, 0, int(endingWithin / endingPace), ending},
		{"takes too long, on a slow host", true, 1, []string{run}, 0, 4 * time.Second, 3, ending},
		{"attn ends none", false, 1, []string{run}, 0, 0, 0, held},
		{"another beside it", true, 2, []string{run, "r-000000000002"}, 0, 0, 0, "attn's tmux on vm holds 2 sessions: end them there"},
		{"yours beside it", true, 2, []string{run}, 0, 0, 0, "attn's tmux on vm holds 2 sessions: end them there"},
		{"its session gone, another there", true, 1, []string{"r-000000000002"}, 0, 0, 0, held},
		{"its session gone, yours there", true, 1, nil, 0, 0, 0, held},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := node.Run{Key: node.OnHost("vm", node.ProcessKey(1, time.UnixMicro(1))), Harness: model.HarnessClaude, PID: 1, StartedAt: time.UnixMicro(1), RunID: "vm/r-000000000001",
				Host: "vm", Kind: model.KindInteractive, Cwd: "/home/dev/keep", Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone}
			look := func(runs ...node.Run) node.Snapshot {
				return node.Snapshot{Health: healthy, Runs: runs, Hosts: []node.Host{{Name: "vm", Answering: true, Harnesses: []string{model.HarnessClaude}}}}
			}
			n := apitest.NewNode(look(r))
			s := apitest.Start(t, n, apitest.Options{Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow }, Hosts: true})
			if tt.archived {
				if _, err := s.State.Act(state.AgentID("vm", r.Key), model.ActionDone, model.ActionRequest{Process: model.ProcessEnd}, "k-1", cliNow); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("ATTN_HOME", s.Home)
			if err := os.WriteFile(filepath.Join(s.Home, "config.yaml"), []byte("hosts:\n  vm:\n    ssh: dev@vm.example\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			side := newFakeSide()
			side.probe.Attn, side.probe.Sessions, side.probe.Runs = hostinstall.HomeAttn, tt.sessions, tt.runs
			side.removed = hostinstall.Removed{Gone: true, Stopped: true}
			c := &testCLI{t: t, side: side}
			c.onPause = func() {
				c.elapsed += c.paused[len(c.paused)-1]
				if len(c.paused) == tt.gone {
					side.probe.Sessions, side.probe.Runs = 0, nil
				}
			}
			side.onProbe = func() { c.elapsed += tt.looks }
			code := c.run("host", "remove", "vm", "--yes")
			removed := slices.Contains(side.steps, "remove")
			if (code == 0) != (tt.says == "") || removed != (tt.says == "") || !strings.Contains(c.stderr.String(), tt.says) || len(c.paused) != tt.pauses {
				t.Errorf("exit %d, removed %v, after %d pauses\n%s%s", code, removed, len(c.paused), c.stdout.String(), c.stderr.String())
			}
			if waits := strings.Contains(c.stdout.String(), "vm: waiting for 1 agent that attn is ending there\n"); waits != (tt.pauses > 0) {
				t.Errorf("says that it waits: %v\n%s", waits, c.stdout.String())
			}
			if waited := c.elapsed - tt.looks; waited > endingWithin {
				t.Errorf("waited %s, want %s at most", waited, endingWithin)
			}
		})
	}
}
