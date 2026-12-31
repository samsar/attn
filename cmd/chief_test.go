package cmd

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/chief"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

// deskHarness hosts the desk with its --restricted recipe and its spec's
// environment, or refuses while tooOld is set.
type deskHarness struct{ tooOld string }

func (*deskHarness) ID() string   { return "claude" }
func (*deskHarness) Name() string { return "Claude Code" }
func (*deskHarness) Observe(context.Context) (harness.Observation, error) {
	return harness.Observation{}, nil
}
func (*deskHarness) Launch(node.RunSpec) (harness.Command, error) { return harness.Command{}, nil }
func (*deskHarness) Matches([]string) bool                        { return false }

func (h *deskHarness) Desk(spec harness.DeskSpec) (harness.DeskRecipe, error) {
	if h.tooOld != "" {
		return harness.DeskRecipe{}, &harness.NoDesk{Reason: h.tooOld}
	}
	return harness.DeskRecipe{Args: []string{"--restricted"}, Env: spec.Env}, nil
}

// chiefAPI serves the fixture board with the chief's desk on h and chief:
// set to set. A started desk shows up in the next observation as a hosted
// agent needing you.
func chiefAPI(t *testing.T, h *deskHarness, set *model.ChiefSetting) *apitest.Server {
	t.Helper()
	var mu sync.Mutex
	n := apitest.NewNode(node.Snapshot{Runs: boardRuns(), Health: healthy})
	s := apitest.Start(t, n, apitest.Options{
		Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow }, Hosts: true,
		Chief: func(hm home.Home) *chief.Desk {
			return chief.New(chief.Options{
				Home: hm, Attn: "/opt/attn/bin/attn",
				Harness: func(id string) (harness.Harness, bool) { return h, id == "claude" },
				Setting: func() model.ChiefSetting {
					mu.Lock()
					defer mu.Unlock()
					return *set
				},
			})
		},
	})
	t.Setenv("ATTN_HOME", s.Home)
	starts := 0
	n.SetStart(func(_ context.Context, spec node.RunSpec) (node.Started, error) {
		mu.Lock()
		starts++
		pid := 8 + starts
		mu.Unlock()
		desk := node.Run{
			Key: fmt.Sprintf("pid:%d:%d", pid, pid), Harness: "claude", PID: 100 * pid, Kind: model.KindInteractive, Cwd: spec.Dir, TTY: "/dev/ttys019",
			Terminal: model.TerminalTmux, RunID: spec.ID,
			Conversation: node.Conversation{SessionID: fmt.Sprintf("00000000-0000-4000-8000-0000000000c%d", pid), Title: "chief"},
			Activity:     model.ActivityNeedsYou, Because: model.BecauseTurnDone, Detail: "turn done",
		}
		n.Set(node.Snapshot{Runs: append(boardRuns(), desk), Health: healthy})
		return node.Started{ID: spec.ID, Key: desk.Key}, nil
	})
	return s
}

// attn chief starts the desk in this shell's environment and opens it by
// its agent's id; run again, it opens the running one; attn attach chief
// opens it too. A new desk while the old one works begins once its turn
// ends, opening nothing; after that it begins and opens.
func TestChief(t *testing.T) {
	s := chiefAPI(t, &deskHarness{}, &model.ChiefSetting{})
	c := &testCLI{t: t, term: true, env: []string{"HOME=/Users/test", "TERM=xterm-ghostty"}, tmux: &fakeTmux{command: attachCommand}}
	if code := c.run("chief"); code != 0 {
		t.Fatalf("exit %d:\n%s%s", code, c.stdout.String(), c.stderr.String())
	}
	starts := s.Node.Starts()
	if len(starts) != 1 || starts[0].Dir != (home.Home{Path: s.Home}).Chief() || !slices.Equal(starts[0].Args, []string{"--restricted"}) ||
		!slices.Contains(starts[0].Env, "TERM=xterm-ghostty") || !slices.Contains(starts[0].Env, "ATTN_HOME="+s.Home) {
		t.Fatalf("started %+v", starts)
	}
	run := starts[0].ID
	if want := [][2]string{{run, ""}}; !slices.Equal(c.tmux.attached, want) || len(c.execs) != 1 {
		t.Errorf("attached %v, ran %d", c.tmux.attached, len(c.execs))
	}
	if a, ok := s.State.AgentOfRun("pid:9:9"); !ok || a.Unread {
		t.Errorf("the desk, opened: %+v, %v; want it read", a, ok)
	}

	again := &testCLI{t: t, term: true, env: c.env, tmux: &fakeTmux{command: attachCommand}}
	if code := again.run("chief"); code != 0 || len(s.Node.Starts()) != 1 || len(again.tmux.attached) != 1 {
		t.Errorf("again: exit %d, %d starts, attached %v\n%s", code, len(s.Node.Starts()), again.tmux.attached, again.stderr.String())
	}
	byName := &testCLI{t: t, term: true, env: c.env, tmux: &fakeTmux{command: attachCommand}}
	if code := byName.run("attach", "chief"); code != 0 || !slices.Equal(byName.tmux.attached, [][2]string{{run, ""}}) {
		t.Errorf("attn attach chief: exit %d, attached %v\n%s", code, byName.tmux.attached, byName.stderr.String())
	}
	working := s.Node.Snapshot()
	for i := range working.Runs {
		if working.Runs[i].Key == "pid:9:9" {
			working.Runs[i].Activity, working.Runs[i].Because = model.ActivityRunning, ""
		}
	}
	s.Node.Set(working)
	observed(t, s, "pid:9:9", model.ActivityRunning)
	fresh := &testCLI{t: t, term: true, env: c.env, tmux: &fakeTmux{command: attachCommand}}
	if code := fresh.run("chief", "--new"); code != 0 || fresh.stdout.String() != "attn: the chief's desk ends once its turn does; a new one begins then, which attn chief opens\n" ||
		len(fresh.execs) != 0 || len(s.Node.Starts()) != 1 {
		t.Errorf("attn chief --new while it works: exit %d, said %q%q, %d starts", code, fresh.stdout.String(), fresh.stderr.String(), len(s.Node.Starts()))
	}

	for i := range working.Runs {
		if working.Runs[i].Key == "pid:9:9" {
			working.Runs[i].Activity, working.Runs[i].Because = model.ActivityNeedsYou, model.BecauseTurnDone
		}
	}
	s.Node.Set(working)
	observed(t, s, "pid:9:9", model.ActivityNeedsYou)
	begun := &testCLI{t: t, term: true, env: c.env, tmux: &fakeTmux{command: attachCommand}}
	if code := begun.run("chief", "--new"); code != 0 || len(s.Node.Starts()) != 2 || len(begun.tmux.attached) != 1 || begun.tmux.attached[0][0] == run {
		t.Errorf("attn chief --new at its prompt: exit %d, %d starts, attached %v\n%s", code, len(s.Node.Starts()), begun.tmux.attached, begun.stderr.String())
	}
}

// observed waits until s has taken in that the agent of the run under key does
// want: setting the node's snapshot only signals it.
func observed(t *testing.T, s *apitest.Server, key string, want model.Activity) {
	t.Helper()
	var a model.Agent
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if a, _ = s.State.AgentOfRun(key); a.Activity == want {
			return
		}
	}
	t.Fatalf("the agent of %s stayed %q, want %q", key, a.Activity, want)
}

// The desk opens by its agent's id once Claude lists the run; else by the
// run's id, while starting or resuming.
func TestDeskRef(t *testing.T) {
	run := &model.HostedRun{ID: "r-00000000c41e", Runtime: model.RuntimeTmux}
	for _, tt := range []struct {
		name string
		desk *model.Agent
		want string
	}{
		{"listed", &model.Agent{ID: "a-00000000c41e", RunID: run.ID, Activity: model.ActivityNeedsYou}, "a-00000000c41e"},
		{"starting", nil, run.ID},
		{"resuming", &model.Agent{ID: "a-00000000c41e", Activity: model.ActivityEnded}, run.ID},
	} {
		if got, err := deskRef(model.Chief{Running: true, Run: run, Desk: tt.desk}); err != nil || got != tt.want {
			t.Errorf("%s: %q, %v; want %q", tt.name, got, err, tt.want)
		}
	}
}

// Where attn won't start the desk (chief: off, a Claude too old) attn
// chief says why and opens nothing; outside a terminal it starts nothing.
// attn attach chief with none running says how to start it.
func TestChiefRefused(t *testing.T) {
	for _, tt := range []struct {
		name string
		h    *deskHarness
		set  model.ChiefSetting
		why  string
	}{
		{"off", &deskHarness{}, model.ChiefSetting{Off: true}, "config.yaml says chief: off"},
		{"another harness", &deskHarness{}, model.ChiefSetting{Harness: "opencode"}, "attn doesn't run OpenCode"},
		{"Claude too old", &deskHarness{tooOld: "the chief needs Claude Code 2.1.304 or later, and this is 2.1.300"}, model.ChiefSetting{}, "2.1.304 or later"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := chiefAPI(t, tt.h, &tt.set)
			c := &testCLI{t: t, term: true, tmux: &fakeTmux{command: attachCommand}}
			if code := c.run("chief"); code == 0 || !strings.Contains(c.stderr.String(), tt.why) || len(c.execs) != 0 || len(s.Node.Starts()) != 0 {
				t.Errorf("exit %d, said %q, ran %d, started %d", code, c.stderr.String(), len(c.execs), len(s.Node.Starts()))
			}
		})
	}
	s := chiefAPI(t, &deskHarness{}, &model.ChiefSetting{})
	notATerminal := &testCLI{t: t, tmux: &fakeTmux{command: attachCommand}}
	if code := notATerminal.run("chief"); code == 0 || !strings.Contains(notATerminal.stderr.String(), "this isn't one") || len(s.Node.Starts()) != 0 {
		t.Errorf("outside a terminal: exit %d, said %q, started %d", code, notATerminal.stderr.String(), len(s.Node.Starts()))
	}
	none := &testCLI{t: t, term: true, tmux: &fakeTmux{command: attachCommand}}
	if code := none.run("attach", "chief"); code == 0 || !strings.Contains(none.stderr.String(), "the chief isn't running: attn chief starts it") {
		t.Errorf("attn attach chief, none running: exit %d, said %q", code, none.stderr.String())
	}
	board := &testCLI{t: t, term: true, tmux: &fakeTmux{command: attachCommand}}
	if code := board.run("attach", "--board", "chief"); code == 0 || !strings.Contains(board.stderr.String(), "the board opens it by its id") {
		t.Errorf("attn attach --board chief: exit %d, said %q", code, board.stderr.String())
	}
}

// attn mcp --as takes only chief and a task.
func TestMCPAs(t *testing.T) {
	c := &testCLI{t: t}
	if code := c.run("mcp", "--as", "boss"); code == 0 || !strings.Contains(c.stderr.String(), `attn mcp --as takes chief or task:<id>, not "boss"`) {
		t.Errorf("exit %d, said %q", code, c.stderr.String())
	}
}

// The desk's agent is on no column: attn agents lists the others.
func TestChiefOffTheAgents(t *testing.T) {
	chiefAPI(t, &deskHarness{}, &model.ChiefSetting{})
	c := &testCLI{t: t, term: true, env: []string{"HOME=/Users/test"}, tmux: &fakeTmux{command: attachCommand}}
	if code := c.run("chief"); code != 0 {
		t.Fatalf("exit %d:\n%s", code, c.stderr.String())
	}
	list := &testCLI{t: t}
	if code := list.run("agents"); code != 0 || strings.Contains(list.stdout.String(), state.AgentID("local", "pid:9:9")) {
		t.Errorf("attn agents: exit %d, listed the desk:\n%s", code, list.stdout.String())
	}
}

// attn chief forget forgets yours, a project's (its folder made absolute)
// or every note, saying how many and what a forget can't reach; it takes
// one of them, no more.
func TestChiefForget(t *testing.T) {
	s := chiefAPI(t, &deskHarness{}, &model.ChiefSetting{})
	ctx := t.Context()
	for _, n := range []model.NoteRequest{{Text: "prefers squash merges"}, {Text: "open: the sync PR"}, {Scope: "project:/Users/test/projects/attn", Text: "its CI is slow"}} {
		if _, err := s.Client.AddNote(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	c := &testCLI{t: t}
	if code := c.run("chief", "forget", "you"); code != 0 || !strings.HasPrefix(c.stdout.String(), "attn: forgot 2 notes.\nA forget doesn't reach attn's backups") {
		t.Errorf("forget you: exit %d, said %q%q", code, c.stdout.String(), c.stderr.String())
	}
	all := &testCLI{t: t}
	if code := all.run("chief", "forget", "--all"); code != 0 || !strings.HasPrefix(all.stdout.String(), "attn: forgot 1 note.") {
		t.Errorf("forget --all: exit %d, said %q%q", code, all.stdout.String(), all.stderr.String())
	}
	for _, args := range [][]string{{"chief", "forget"}, {"chief", "forget", "you", "--all"}, {"chief", "forget", "you", "/p"}} {
		bad := &testCLI{t: t}
		if code := bad.run(args...); code == 0 || !strings.Contains(bad.stderr.String(), "attn chief forget") {
			t.Errorf("%q: exit %d, said %q", args, code, bad.stderr.String())
		}
	}
	if got, err := forgetScope("projects/api"); err != nil || !strings.HasPrefix(got, "project:/") || !strings.HasSuffix(got, "/projects/api") {
		t.Errorf("a relative folder: %q, %v", got, err)
	}
}
