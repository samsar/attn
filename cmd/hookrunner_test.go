package cmd

import (
	"context"
	"errors"
	"log/slog"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/local"
	"github.com/samsar/attn/internal/platform"
)

// alone is a harness whose agents can start others of its processes that run
// hooks, a server or a headless one, so an event goes by the process that ran
// the hook and nothing else.
type alone struct{ run node.Run }

const (
	aloneID   = "alone"
	aloneLong = "alone-by-a-name-the-kernel-cuts"
)

// aloneIntake takes alone's hooks, which it runs under either of its names.
var aloneIntake = hookIntake{
	read: func(_ context.Context, _ deps, args []string, at time.Time) (model.HookEvent, bool) {
		return model.HookEvent{V: model.HookEventVersion, Harness: aloneID, Event: args[0], At: at, SessionID: "s1"}, true
	},
	reply: "{}", budget: 250 * time.Millisecond, ranBy: isAlone,
}

func isAlone(name string) bool {
	return name == aloneID || len(name) >= 15 && strings.HasPrefix(aloneLong, name)
}

func (*alone) ID() string   { return aloneID }
func (*alone) Name() string { return "Alone" }

func (a *alone) Observe(context.Context) (harness.Observation, error) {
	return harness.Observation{Runs: []node.Run{a.run}, Path: "/opt/test/alone"}, nil
}

func (*alone) Launch(node.RunSpec) (harness.Command, error) {
	return harness.Command{}, node.ErrCantStart
}
func (*alone) Matches([]string) bool { return false }

func (*alone) Interpret(model.HookEvent) harness.Signal {
	return harness.Signal{Event: harness.EventTurnEnd, Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone, Detail: "turn done"}
}

func (*alone) HooksInstalled() bool { return true }
func (*alone) Recheck(string)       {}
func (*alone) Rules() harness.Rules {
	return harness.Rules{ByProcess: true, NeverBySession: true, RecordsWaits: true}
}

// An event goes to the agent whose own process ran the hook, directly or
// through a shell, and to nobody where another did: one the agent started, on
// the agent's own conversation even, whatever it is called and whether or not
// it is still there. The hook and what is above it are real processes, and the
// node takes what the hook handed on.
func TestAHookIsTheAgentsThatRanIt(t *testing.T) {
	const nobody = -1
	for _, tt := range []struct {
		name  string
		links []string
		// names is which named process of links, from 0, the event names, and
		// alone. The first is the agent, so an event that names it is its.
		names int
	}{
		{"the agent", []string{aloneID, chainHook}, 0},
		{"the agent, through a shell", []string{aloneID, "sh", chainHook}, 0},
		{"the agent, by a name cut short", []string{aloneLong, "sh", chainHook}, 0},
		{"the agent, under another name", []string{"other", "sh", chainHook}, nobody},
		{"the agent, two shells down", []string{aloneID, "sh", "sh", chainHook}, nobody},
		{"the agent, gone since", []string{aloneID, chainLeaves, chainHook}, nobody},
		{"the agent, gone since, its shell left", []string{aloneID, chainLeaves, "sh", chainHook}, nobody},
		{"one it started", []string{aloneID, aloneID, chainHook}, 1},
		{"one it started, through a shell", []string{aloneID, aloneID, "sh", chainHook}, 1},
		{"one its shell started", []string{aloneID, "sh", aloneID, chainHook}, 1},
		{"one its shell started, through a shell", []string{aloneID, "sh", aloneID, "sh", chainHook}, 1},
		{"one it started, by a name cut short", []string{aloneID, aloneLong, chainHook}, 1},
		{"one it started, under another name", []string{aloneID, "other", chainHook}, nobody},
		{"one it started, under another name, through a shell", []string{aloneID, "other", "sh", chainHook}, nobody},
		{"one it started, gone since", []string{aloneID, aloneID, chainLeaves, chainHook}, nobody},
		{"one it started, gone since, its shell left", []string{aloneID, aloneID, chainLeaves, "sh", chainHook}, nobody},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e, keys := runChain(t, "", []string{aloneID, "done"}, tt.links...)
			var want []string
			if tt.names != nobody {
				want = keys[tt.names : tt.names+1]
			}
			if !slices.Equal(pidsOf(t, e.Ancestry), pidsOf(t, want)) {
				t.Errorf("the event names %v, want %v of %v", e.Ancestry, want, keys)
			}
			if took := agentTakes(t, keys[0], e); took != (tt.names == 0) {
				t.Errorf("the agent took it: %v", took)
			}
		})
	}
}

// A shell a harness runs hooks through is passed over by any name it goes by.
func TestAHookThroughEachShell(t *testing.T) {
	for _, shell := range chainShells {
		t.Run(shell, func(t *testing.T) {
			if _, err := exec.LookPath(shell); err != nil {
				t.Skip(err)
			}
			if e, keys := runChain(t, "", []string{aloneID, "done"}, aloneID, shell, chainHook); !slices.Equal(pidsOf(t, e.Ancestry), pidsOf(t, keys)) {
				t.Errorf("the event names %v, want %v", e.Ancestry, keys)
			}
		})
	}
}

// agentTakes reports whether a node that sees the agent with run key key, on
// the conversation of e, gives it e.
func agentTakes(t *testing.T, key string, e model.HookEvent) bool {
	t.Helper()
	pid, start, ok := node.ParseProcessKey(key)
	if !ok {
		t.Fatalf("no process: %s", key)
	}
	h := &alone{node.Run{
		Key: key, Harness: aloneID, PID: pid, StartedAt: start, Kind: model.KindInteractive,
		Conversation: node.Conversation{SessionID: e.SessionID}, Activity: model.ActivityRunning, Detail: "busy", By: node.ByPoll,
	}}
	n := local.New(harness.NewRegistry(h), local.Options{Host: "test-mac", Log: slog.New(slog.DiscardHandler)})
	ctx, cancel := context.WithCancel(t.Context())
	ran := make(chan error, 1)
	go func() { ran <- n.Run(ctx) }()
	defer func() {
		cancel()
		<-ran
	}()
	if err := n.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	n.Ingest(e)
	runs := n.Snapshot().Runs
	if len(runs) != 1 {
		t.Fatalf("runs %+v", runs)
	}
	return !runs[0].HeardAt.IsZero() || runs[0].Because != ""
}

// A process above the hook that can't be looked at, or that nothing says is the
// harness's, ends the search there: the event names nobody, not the next one up.
func TestWhoRanTheHook(t *testing.T) {
	errRefused := errors.New("refused")
	named := func(names ...string) map[int]platform.Proc {
		procs := map[int]platform.Proc{}
		for i, name := range names {
			procs[100+i] = platform.Proc{PID: 100 + i, PPID: 101 + i, Comm: name, Start: time.UnixMicro(int64(i))}
		}
		return procs
	}
	const parent, above = "pid:100:0", "pid:101:1"
	for _, tt := range []struct {
		name  string
		procs map[int]platform.Proc
		want  []string
	}{
		{"the parent", named(aloneID, "zsh"), []string{parent}},
		{"the parent, below another", named(aloneID, aloneID), []string{parent}},
		{"above a shell", named("sh", aloneID), []string{above}},
		{"above macOS's sh, bash", named("bash", aloneID), []string{above}},
		{"above macOS's sh, dash", named("dash", aloneID), []string{above}},
		{"above macOS's sh, zsh", named("zsh", aloneID), []string{above}},
		{"a name cut to 15 bytes", named("sh", aloneLong[:15]), []string{above}},
		{"a name cut to 16 bytes", named("sh", aloneLong[:16]), []string{above}},
		{"above another program", named("other", aloneID), nil},
		{"above two shells", named("sh", "sh", aloneID), nil},
		{"another program above a shell", named("sh", "other", aloneID), nil},
		{"a shell whose parent can't be looked at", named("sh"), nil},
		{"a shell whose parent has exited", map[int]platform.Proc{100: {PID: 100, PPID: 1, Comm: "sh"}, 1: {PID: 1, Comm: aloneID}}, nil},
		{"a parent that can't be looked at", map[int]platform.Proc{101: {PID: 101, PPID: 1, Comm: aloneID}}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			walk := hookWalk(100, func(pid int) (platform.Proc, error) {
				if p, ok := tt.procs[pid]; ok {
					return p, nil
				}
				return platform.Proc{}, errRefused
			})
			if got := hookRunner(walk, isAlone); !slices.Equal(got, tt.want) {
				t.Errorf("named %v, want %v", got, tt.want)
			}
		})
	}
}

// A hook that names only the process that ran it belongs with a node that goes
// by nothing else: either without the other gives an agent another's events.
func TestHooksAndRulesGoTogether(t *testing.T) {
	cfg := config.Harnesses{Set: map[string]config.HarnessSetting{}}
	for _, id := range config.KnownHarnesses() {
		cfg.Set[id] = config.HarnessSetting{Enabled: true}
	}
	reg := daemonHarnesses(cfg, func(string) string { return "" }, home.Home{Path: t.TempDir()}, t.TempDir(), slog.New(slog.DiscardHandler))
	for _, id := range config.KnownHarnesses() {
		h, ok := reg.Get(id)
		if !ok {
			t.Errorf("the daemon doesn't run %s", id)
			continue
		}
		hooked, ok := h.(harness.Hooked)
		if alone := hookIntakes[id].ranBy != nil; ok && hooked.Rules().NeverBySession != alone {
			t.Errorf("%s: its hooks name the process that ran them alone: %v; its events go by that alone: %v", id, alone, hooked.Rules().NeverBySession)
		}
	}
}
