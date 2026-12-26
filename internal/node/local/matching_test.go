package local

import (
	"context"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/adapter/codex"
	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// Whose event it is, by each walk a hook can name (its parent, then its
// grandparent) and each conversation it can carry, for the harnesses attn
// runs. Claude's go by the process, then by the session where the walk stopped
// short, as it does once the Claude that ran the hook has exited; OpenCode's and
// Codex's go by the session alone, whatever the walk.
func TestWhoseEventItIs(t *testing.T) {
	const (
		one, two, twin = "pid:101:1000000", "pid:102:1000000", "pid:103:1000000"
		pane, gone     = "pid:104:1000000", "pid:105:1000000"
		shell, server  = "pid:201:1000000", "pid:202:1000000"
	)
	started := time.UnixMicro(1000000)
	run := func(key string, pid int, session string) node.Run {
		return node.Run{Key: key, PID: pid, StartedAt: started, Kind: model.KindInteractive, Conversation: node.Conversation{SessionID: session}}
	}
	job := node.Run{Key: "bg:job1", Kind: model.KindBackground, Pane: node.Pane{Key: pane, PID: 104, StartedAt: started, SessionID: "parked"}}
	live := []node.Run{run(one, 101, "s1"), run(two, 102, "both"), run(twin, 103, "both"), job}

	type claimed struct {
		key string
		c   claim
	}
	none, ended, parked := claimed{c: claimNone}, claimed{c: claimEnded}, claimed{c: claimPane}
	of := func(key string) claimed { return claimed{key, claimRun} }
	tests := []struct {
		name     string
		walk     []string
		session  string
		claude   claimed
		opencode claimed
	}{
		{"its process above the hook", []string{one, shell}, "s1", of(one), of(one)},
		{"its process above the shell", []string{shell, one}, "s1", of(one), of(one)},
		{"its process alone", []string{one}, "s1", of(one), of(one)},
		{"its process, on a new conversation", []string{shell, one}, "new", of(one), none},
		{"its process, naming no conversation", []string{shell, one}, "", of(one), none},
		{"a conversation two show, by process", []string{shell, twin}, "both", of(twin), none},
		{"a conversation two show, its process gone", []string{shell}, "both", none, none},
		{"its process exited, the shell left", []string{shell}, "s1", of(one), of(one)},
		{"its process exited, nothing left", nil, "s1", of(one), of(one)},
		{"a full walk of strangers", []string{shell, server}, "s1", none, of(one)},
		{"its process a third step up", []string{shell, server, one}, "print", none, none},
		{"an unknown conversation, the shell left", []string{shell}, "new", none, none},
		{"nothing at all", nil, "", none, none},
		{"a pane showing a job", []string{shell, pane}, "parked", parked, parked},
		{"a pane showing a job, exited", []string{shell}, "parked", parked, parked},
		{"an ended run's process", []string{shell, gone}, "old", ended, ended},
		{"an ended run, its process exited", []string{shell}, "old", ended, ended},
	}
	harnesses := []struct {
		h    harness.Harness
		want func(i int) claimed
	}{
		{claude.New(claude.Config{}), func(i int) claimed { return tests[i].claude }},
		{opencode.New(opencode.Config{}), func(i int) claimed { return tests[i].opencode }},
		{codex.New(codex.Config{}), func(i int) claimed { return tests[i].opencode }},
	}
	for _, by := range harnesses {
		w := newWatch(by.h, slog.New(slog.DiscardHandler))
		w.follow(append([]node.Run{run(gone, 105, "old")}, live...), time.UnixMicro(2000000))
		w.follow(live, time.UnixMicro(3000000))
		for i, tt := range tests {
			t.Run(by.h.ID()+"/"+tt.name, func(t *testing.T) {
				key, c := w.claimOf(model.HookEvent{SessionID: tt.session, Ancestry: tt.walk}, harness.Signal{})
				if got := (claimed{key, c}); got != by.want(i) {
					t.Errorf("claimed %+v, want %+v", got, by.want(i))
				}
			})
		}
	}
}

// alone is a harness whose hooks run in its runs' own processes, or in a
// server that several share, so an event is matched by its process and never
// by its session (Rules.NeverBySession).
type alone struct {
	mu   sync.Mutex
	runs []node.Run
	work bool // Rules.RecordsWork
}

const aloneID = "alone"

func (*alone) ID() string   { return aloneID }
func (*alone) Name() string { return "Alone" }

func (a *alone) Observe(context.Context) (harness.Observation, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return harness.Observation{Runs: slices.Clone(a.runs), Path: "/opt/test/alone"}, nil
}

func (a *alone) set(runs ...node.Run) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.runs = runs
}

func (*alone) Launch(node.RunSpec) (harness.Command, error) {
	return harness.Command{}, node.ErrCantStart
}
func (*alone) Matches([]string) bool { return false }

func (*alone) Interpret(e model.HookEvent) harness.Signal {
	if e.Event == "other" {
		return harness.Signal{}
	}
	if e.Event == "stop" {
		return harness.Signal{Event: harness.EventTurnEnd, Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone, Detail: "turn done"}
	}
	return harness.Signal{Event: harness.EventPrompt, Activity: model.ActivityRunning, Detail: "busy", Conversation: true}
}

func (*alone) HooksInstalled() bool { return true }
func (*alone) Recheck(string)       {}
func (a *alone) Rules() harness.Rules {
	return harness.Rules{ByProcess: true, NeverBySession: true, RecordsWaits: true, RecordsWork: a.work}
}

// The processes a hook of such a harness can name, and the terminal each
// event's environment says it is in.
const (
	aloneAgent, aloneSecond = "pid:101:1000000", "pid:102:1000000"
	aloneShell, aloneServer = "pid:201:1000000", "pid:202:1000000"
	alonePrint              = "pid:203:1000000"
	itsTerminal             = "0D5F2A6E-1111-4222-8333-944455556666"
	anotherTerminal         = "7F1A9C2E-0B44-4D0B-9E55-0C1D2E3F4A5B"
)

func aloneRun(key string, pid int) node.Run {
	return node.Run{
		Key: key, Harness: aloneID, PID: pid, StartedAt: time.UnixMicro(1000000), Kind: model.KindInteractive, Cwd: "/Users/test/projects/proj-1",
		Terminal: model.TerminalITerm2, TTY: "/dev/ttys003", Conversation: node.Conversation{SessionID: "s1", Title: "proj-1 task"},
		Activity: model.ActivityRunning, Detail: "busy", By: node.ByPoll,
	}
}

func aloneEvent(id, event, terminal string, walk ...string) model.HookEvent {
	return model.HookEvent{
		V: 1, ID: id, At: time.Now(), Event: event, SessionID: "s1", Harness: aloneID, Ancestry: walk,
		TerminalID: terminal, PromptHash: model.PromptHash(id),
	}
}

// For such a harness, only a walk that names a run's process gives the run an
// event. Any other changes nothing on an agent that shows the event's own
// conversation, neither what it does, when it was last heard, its prompts nor
// its terminal: as the event comes, at each look while it waits, when another
// agent on that conversation shows up meanwhile, and once it is lost.
//
// attn's hook names the process that ran it alone, or nobody, for a harness
// like this one: not the agent above a headless one or a server that the agent
// started (cmd's TestAHookIsTheAgentsThatRanIt, over real processes). The node
// takes any walk with no run in it the same.
func TestAnEventNoRunMatchesChangesNothing(t *testing.T) {
	for _, tt := range []struct {
		name string
		walk []string
	}{
		{"a shared server, whoever started it", []string{aloneServer}},
		{"a shell, then a shared server", []string{aloneShell, aloneServer}},
		{"a shell alone", []string{aloneShell}},
		{"nothing, its process unknown to the hook", nil},
		{"a headless one the agent ran", []string{alonePrint}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := &alone{runs: []node.Run{aloneRun(aloneAgent, 101)}}
				n := startBeside(t, &fakeObserver{}, h, Options{})
				n.Ingest(aloneEvent("e1", "prompt", itsTerminal, aloneAgent))
				seen := func() (node.Run, []node.Prompt) {
					s := n.Snapshot()
					return runOf(t, s, aloneAgent), s.Prompts[aloneAgent]
				}
				run, prompts := seen()
				if run.TerminalID != itsTerminal || run.HeardAt.IsZero() || len(prompts) != 1 {
					t.Fatalf("its own event wasn't taken: %+v, prompts %v", run, prompts)
				}
				unchanged := func(when string) {
					t.Helper()
					r, p := seen()
					// When it was last heard and its terminal are part of the run.
					if !reflect.DeepEqual(r, run) || !slices.Equal(p, prompts) {
						t.Errorf("%s: %+v, prompts %v\nwas %+v, prompts %v", when, r, p, run, prompts)
					}
				}

				time.Sleep(time.Second)
				n.Ingest(aloneEvent("e2", "stop", anotherTerminal, tt.walk...))
				n.Ingest(aloneEvent("e3", "prompt", anotherTerminal, tt.walk...))
				unchanged("as it came")
				poll(t, n)
				unchanged("while it waits")
				h.set(aloneRun(aloneAgent, 101), aloneRun(aloneSecond, 102))
				poll(t, n)
				unchanged("another agent on its conversation showing up")
				if r := runOf(t, n.Snapshot(), aloneSecond); !r.HeardAt.IsZero() || r.TerminalID != "" {
					t.Errorf("the agent that showed up took it: %+v", r)
				}
				time.Sleep(claimWithin)
				poll(t, n)
				unchanged("once it is lost")
				// Its session is on the board, so it isn't lost for want of that.
				lost := model.UnmatchedHooks{NoProcess: 2}
				if u := n.Snapshot().Health.Harness(aloneID).Hooks.Unmatched; u != lost {
					t.Errorf("lost: %+v, want %+v", u, lost)
				}
			})
		})
	}
}

// Such an event that names no process at all can never be matched, so it is
// lost as it comes rather than kept waiting, and the log says why.
func TestAnEventNamingNoProcessIsLostAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var log syncBuffer
		n := startBeside(t, &fakeObserver{}, &alone{runs: []node.Run{aloneRun(aloneAgent, 101)}}, Options{Log: slog.New(slog.NewJSONHandler(&log, nil))})
		n.Ingest(aloneEvent("e1", "stop", anotherTerminal))
		if u := n.Snapshot().Health.Harness(aloneID).Hooks.Unmatched; u != (model.UnmatchedHooks{NoProcess: 1}) || u.Total() != 1 {
			t.Errorf("lost: %+v, want it", u)
		}
		if want := `"msg":"hook event lost","harness":"alone","event":"stop","why":"not from a session's own process"`; !strings.Contains(log.String(), want) {
			t.Errorf("log:\n%s\nwant %s", log.String(), want)
		}
	})
}

// One of Claude's that names no process goes by its session, so it waits for
// the poll that shows it.
func TestAClaudesEventNamingNoProcessWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{}
		n := startWith(t, obs, Options{})
		e := hookEvent("e1", claude.HookStop, t0.Add(time.Second))
		e.Ancestry = nil
		n.Ingest(e)
		if u := unmatched(n); u != (model.UnmatchedHooks{}) {
			t.Errorf("lost before the poll showed its session: %+v", u)
		}
		obs.setRuns(busyRun(t0))
		poll(t, n)
		if r := only(t, n); r.HeardAt.IsZero() || r.Because != model.BecauseTurnDone {
			t.Errorf("its run didn't take it: %+v", r)
		}
		if u := unmatched(n); u != (model.UnmatchedHooks{}) {
			t.Errorf("lost: %+v", u)
		}
	})
}

// An event is the run's whose process ran the hook, directly or through a
// shell, whatever the process is called, and whichever of two agents on one
// conversation it is. One that comes before its run shows waits for it.
func TestAnEventOfARunsOwnProcess(t *testing.T) {
	for _, tt := range []struct {
		name string
		walk []string
	}{
		{"directly", []string{aloneSecond}},
		{"directly, with what started it", []string{aloneSecond, aloneShell}},
		{"through a shell", []string{aloneShell, aloneSecond}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := &alone{runs: []node.Run{aloneRun(aloneAgent, 101)}}
				n := startBeside(t, &fakeObserver{}, h, Options{})
				n.Ingest(aloneEvent("e1", "stop", itsTerminal, tt.walk...))
				h.set(aloneRun(aloneAgent, 101), aloneRun(aloneSecond, 102))
				poll(t, n)
				s := n.Snapshot()
				if r := runOf(t, s, aloneSecond); r.Because != model.BecauseTurnDone || r.TerminalID != itsTerminal {
					t.Errorf("its run: %+v", r)
				}
				if r := runOf(t, s, aloneAgent); r.Activity != model.ActivityRunning || !r.HeardAt.IsZero() || r.TerminalID != "" {
					t.Errorf("the other on its conversation: %+v", r)
				}
			})
		})
	}
}
