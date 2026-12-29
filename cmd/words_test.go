package cmd

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samsar/attn/internal/api"
	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/model/modeltest"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

// harnessAPI serves runs, as harness's, on a node that runs it beside Claude,
// with attn's hooks installed. The node does everything for Meridian's agents,
// and for OpenCode's what its adapter does.
func harnessAPI(t *testing.T, harness string, runs ...node.Run) *apitest.Server {
	t.Helper()
	for i := range runs {
		runs[i].Harness = harness
	}
	n := apitest.NewNode(node.Snapshot{Runs: runs, Health: node.Health{Interval: 2 * time.Second, Harnesses: []node.HarnessHealth{
		{Harness: harness, LastAttempt: cliNow, LastSuccess: cliNow, Version: "2.1.301", Hooks: model.Hooks{Installed: true}},
	}}})
	switch harness {
	case model.HarnessOpenCode:
		n.WithOpenCode()
	case model.HarnessAntigravity:
		n.WithHarness(node.HarnessInfo{ID: harness, Name: "Antigravity", Capabilities: []string{"hooks", "versions"}})
	case modeltest.Meridian:
		n.WithHarness(node.HarnessInfo{ID: modeltest.Meridian, Name: modeltest.MeridianName,
			Capabilities: []string{model.CapTranscripts, model.CapRestart, model.CapMove, model.CapReply}})
	}
	n.SetLeftBehind(func(string, []string) ([]string, error) { return nil, node.ErrNoEnv })
	s := apitest.Start(t, n, apitest.Options{Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow }, Hosts: true,
		API: func(o *api.Options) {
			o.LoginEnv = func(context.Context) ([]string, error) { return []string{"HOME=/Users/test"}, nil }
		}})
	t.Setenv("ATTN_HOME", s.Home)
	return s
}

// says fails the test unless attn args exits with code, printing want on
// either stream, and nothing of another harness's.
func (c *testCLI) says(code int, want string, args ...string) {
	c.t.Helper()
	got := c.run(args...)
	out := c.stdout.String() + c.stderr.String()
	modeltest.NoClaude(c.t, out)
	if got != code || !strings.Contains(out, want) {
		c.t.Errorf("attn %s: exit %d, %q\nwant %d, %q", strings.Join(args, " "), got, out, code, want)
	}
}

// What attn's commands say of an agent of a harness that isn't Claude's, and
// have you run for it, is that harness's.
func TestCommandsInTheHarnesssOwnWords(t *testing.T) {
	hosted, working, background, yours := hostedFixtureRun(), boardRuns()[2], backgroundRun("6a7b8c9d", ""), boardRuns()[1]
	hosted.Version = "2.1.300"
	working.Terminal, working.RunID = model.TerminalTmux, "r-000000000003"
	yours.TTY, yours.Terminal, yours.ArgsRead = "/dev/ttys002", model.TerminalITerm2, true
	yours.Conversation.SessionID = "mer-2"
	background.Conversation.SessionID = "mer-6"
	s := harnessAPI(t, modeltest.Meridian, hosted, working, background, yours)
	id := func(key string) string { return state.AgentID("local", key) }
	c := &testCLI{t: t, term: true, tmux: &fakeTmux{command: attachCommand}}

	c.says(exitFailure, id("bg:6a7b8c9d")+" runs on with no window open: cd "+background.Cwd+" && mer resume mer-6 opens it", "attach", id("bg:6a7b8c9d"))
	c.says(exitFailure, "is working: --end ends its Meridian anyway, and --keep-running leaves it running", "agent", "done", id("pid:3:3"))

	c.says(exitFailure, "it begins with ! or /, which Meridian runs as one of its own; --command sends it as one", "reply", id("pid:5:5"), "/new")
	c.says(exitFailure, "which would reach Meridian as a key", "reply", id("pid:5:5"), "a\x1bb")
	s.Node.SetSend(func(_ context.Context, _, text string) error {
		snap := s.Node.Snapshot()
		snap.Prompts = map[string][]node.Prompt{"pid:5:5": {{Hash: model.PromptHash(text), At: cliNow}}}
		s.Node.Set(snap)
		return nil
	})
	c.says(0, "✓ delivered  Meridian took the reply", "reply", id("pid:5:5"), "yes")

	c.says(0, "restart on Meridian 2.1.301, without saving: about to begin", "agent", "restart", id("pid:5:5"), "--no-save")
	c.says(0, "on Meridian 2.1.301, without saving: about to begin", "agent", "show", id("pid:5:5"))

	c.says(0, "its tab gets its shell back as its Meridian ends; to open it there then: attn attach "+id("pid:2:2")+", not the resume command Meridian prints there",
		"agent", "move", id("pid:2:2"))
	if want := "attn can't read the environment its Meridian began with"; !strings.Contains(c.stdout.String(), want) {
		t.Errorf("the move doesn't say %q:\n%s", want, c.stdout.String())
	}

	c.says(0, "", "agent", "edit", id("pid:2:2"), "--title", "mine")
	c.says(0, "mine (yours; Meridian's is “design attn”)", "agent", "show", id("pid:2:2"))
	c.says(0, "design attn (Meridian's)", "agent", "edit", id("pid:2:2"), "--title", "")

	s.Node.SetTranscripts(&cliTranscripts{missing: 2})
	c.says(0, "no transcript yet: Meridian writes it as its first turn ends", "agent", "log", id("pid:2:2"))
}

// What attn's commands say of an OpenCode agent is true of OpenCode: its server
// runs on without a TUI, --session opens its session, and its queue takes words
// alone.
func TestCommandsOfAnOpenCodeAgent(t *testing.T) {
	session := func(key string, a model.Activity) node.Run {
		r := boardRuns()[1]
		r.Key, r.Activity, r.Because, r.Conversation.SessionID = "opencode:"+key, a, "", key
		return r
	}
	working, background, yours := session("ses_a", model.ActivityRunning), session("ses_b", model.ActivityRunning), session("ses_c", model.ActivityNeedsYou)
	working.Terminal, working.RunID = model.TerminalTmux, "r-000000000003"
	background.Kind, background.Terminal, background.TTY = model.KindBackground, "", ""
	s := harnessAPI(t, model.HarnessOpenCode, working, background, yours)
	s.Node.SetTranscripts(&cliTranscripts{missing: 10})
	id := func(session string) string { return state.AgentID("local", "opencode:"+session) }
	const noCommand = "it begins with ! or /, and OpenCode's queue takes words, not commands: give it the command in its session\n"
	for _, tt := range []struct {
		code int
		want string
		args []string
	}{
		{exitFailure, id("ses_b") + " is in no TUI attn can find: cd " + background.Cwd + " && opencode --session ses_b opens it\n", []string{"attach", id("ses_b")}},
		{exitFailure, "is working: --end ends its OpenCode anyway, and --keep-running leaves it running\n", []string{"agent", "done", id("ses_a")}},
		{exitFailure, "reply to " + id("ses_c") + ": " + noCommand, []string{"reply", id("ses_c"), "/new"}},
		{exitFailure, "reply to " + id("ses_c") + ": " + noCommand, []string{"reply", id("ses_c"), "/new", "--command"}},
		{exitFailure, "reply to " + id("ses_c") + ": it holds a control character, which attn puts on no queue\n", []string{"reply", id("ses_c"), "a\x1bb"}},
		{exitFailure, "reply to " + id("ses_c") + ": it runs in a terminal of yours, which attn doesn't type into", []string{"reply", id("ses_c"), "go on"}},
		{0, "", []string{"agent", "edit", id("ses_c"), "--title", "mine"}},
		{0, "mine (yours; OpenCode's is “design attn”)", []string{"agent", "show", id("ses_c")}},
		{0, "design attn (OpenCode's)", []string{"agent", "edit", id("ses_c"), "--title", ""}},
		{0, "※ nothing to read: nothing has been said in it yet, or OpenCode no longer keeps it\n", []string{"agent", "log", id("ses_c")}},
	} {
		c := &testCLI{t: t, term: true, tmux: &fakeTmux{command: attachCommand}}
		code := c.run(tt.args...)
		if out := c.stdout.String() + c.stderr.String(); code != tt.code || !strings.Contains(out, tt.want) || strings.Contains(out, "Claude") {
			t.Errorf("attn %s: exit %d, %q\nwant %d, %q", strings.Join(tt.args, " "), code, out, tt.code, tt.want)
		}
	}
}

// Of an agent whose harness's sessions attn doesn't read, the commands that would
// show what was said say that, as the board does, and not that nothing was.
func TestCommandsOfAnAgentAttnDoesntRead(t *testing.T) {
	run := boardRuns()[1]
	s := harnessAPI(t, model.HarnessAntigravity, run)
	s.Node.SetTranscripts(&cliTranscripts{missing: 10})
	id := state.AgentID("local", run.Key)
	const unread = "attn doesn't read Antigravity's sessions\n"
	for _, tt := range []struct {
		want string
		args []string
	}{
		{"※ " + unread, []string{"agent", "log", id}},
		{"※ " + unread, []string{"agent", "work", id}},
		{"you never looked: from its beginning; " + unread, []string{"agent", "show", id}},
	} {
		c := &testCLI{t: t}
		if code := c.run(tt.args...); code != 0 || !strings.Contains(c.stdout.String(), tt.want) {
			t.Errorf("attn %s: exit %d, %q\nwant 0, %q", strings.Join(tt.args, " "), code, c.stdout.String()+c.stderr.String(), tt.want)
		}
	}
}

// Where the daemon can't say what it reads, the commands that ask say the rest.
func TestCommandsWithNoStatusToAsk(t *testing.T) {
	run := boardRuns()[1]
	s := harnessAPI(t, model.HarnessAntigravity, run)
	s.Node.SetTranscripts(&cliTranscripts{missing: 10})
	noStatus(t, s)
	id := state.AgentID("local", run.Key)
	const untold = "; attn can't tell whether it reads Antigravity's sessions: "
	for _, tt := range []struct {
		want string
		args []string
	}{
		{untold, []string{"agent", "log", id}},
		{untold, []string{"agent", "work", id}},
		{"you never looked: from its beginning; its transcript can't be found" + untold, []string{"agent", "show", id}},
	} {
		c := &testCLI{t: t}
		if code := c.run(tt.args...); code != 0 || !strings.Contains(c.stdout.String(), tt.want) {
			t.Errorf("attn %s: exit %d, %q\nwant 0, %q", strings.Join(tt.args, " "), code, c.stdout.String()+c.stderr.String(), tt.want)
		}
	}
}

// Of a transcript known to be deleted they say that alone: attn does read those
// sessions.
func TestADeletedTranscriptWithNoStatusToAsk(t *testing.T) {
	keeper := &keptTranscripts{}
	s := apitest.Start(t, apitest.NewNode(node.Snapshot{Runs: boardRuns(), Health: healthy}), apitest.Options{
		Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow }, API: func(o *api.Options) { o.Transcripts = keeper },
	})
	s.Node.SetTranscripts(readsCopy{missing: true})
	s.Node.SetWork(noWork{})
	noStatus(t, s)
	id := state.AgentID("local", "pid:1:1")
	for _, tt := range []struct {
		of              model.AgentTranscript
		log, work, show string
	}{
		{model.AgentTranscript{PeriodDays: 30, KeptAt: cliNow.AddDate(0, 0, -4), DeletedAt: cliNow.AddDate(0, 0, -1)}, "Claude deleted its transcript · attn has no copy now",
			"Claude deleted its transcript · attn agent log reads attn's copy, without its background work", "Claude deleted its transcript · attn agent log reads attn's copy"},
		{model.AgentTranscript{PeriodDays: 30, Gone: true}, "Claude deleted its transcript after 30 days unused · attn kept no copy",
			"Claude deleted its transcript after 30 days unused · attn kept no copy", "Claude deleted its transcript after 30 days unused · attn kept no copy"},
	} {
		keeper.of = tt.of
		for command, want := range map[string]string{"log": "※ " + tt.log, "work": "※ " + tt.work, "show": "you never looked: from its beginning; " + tt.show} {
			c := &testCLI{t: t}
			if code := c.run("agent", command, id); code != 0 || !strings.Contains(c.stdout.String(), want+"\n") {
				t.Errorf("attn agent %s: exit %d, %q\nwant 0, %q", command, code, c.stdout.String()+c.stderr.String(), want)
			}
		}
	}
}

// What says nothing of whether attn reads an agent's sessions doesn't ask: show's
// JSON never does, and the board's print asks once, for the board's own status.
func TestNoStatusAskedForNothing(t *testing.T) {
	run := boardRuns()[1]
	s := harnessAPI(t, model.HarnessAntigravity, run)
	s.Node.SetTranscripts(&cliTranscripts{missing: 10})
	daemon := s.API.Handler()
	var asked atomic.Int32
	inFront(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/status" {
			asked.Add(1)
		}
		daemon.ServeHTTP(w, r)
	})
	id := state.AgentID("local", run.Key)
	for _, tt := range []struct {
		want int32
		args []string
	}{
		{1, []string{"agent", "show", id}},
		{0, []string{"agent", "show", id, "--json"}},
		{1, []string{"--snapshot", "120x30", "--snapshot-agent", id}},
	} {
		asked.Store(0)
		c := &testCLI{t: t}
		if code := c.run(tt.args...); code != 0 || asked.Load() != tt.want {
			t.Errorf("attn %s: exit %d, asked for the status %d times, want %d\n%s", strings.Join(tt.args, " "), code, asked.Load(), tt.want, c.stderr.String())
		}
	}
}

// noStatus has attn's commands ask s, which fails to say how attn is doing.
func noStatus(t *testing.T, s *apitest.Server) {
	t.Helper()
	daemon := s.API.Handler()
	inFront(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/status" {
			http.Error(w, "no luck", http.StatusInternalServerError)
			return
		}
		daemon.ServeHTTP(w, r)
	})
}

// inFront has attn's commands ask answer, in an attn home of its own.
func inFront(t *testing.T, answer http.HandlerFunc) {
	t.Helper()
	dir, err := os.MkdirTemp("", "attn")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	t.Setenv("ATTN_HOME", dir)
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", filepath.Join(dir, "attn.sock"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: answer}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
}

// A reply that waits still names the harness that hasn't taken it, and a move
// of an agent whose harness prints no resume command has no word on one.
func TestWordsWithNoDaemonAsked(t *testing.T) {
	var out bytes.Buffer
	printReply(&out, model.Operation{ID: "o-1", Agent: "a-1", State: model.OperationSent}, model.HarnessWordsOf(modeltest.Meridian))
	if want := "a-1  … still waiting for Meridian (o-1): attn agent events a-1 says how it ends\n"; out.String() != want {
		t.Errorf("%q, want %q", out.String(), want)
	}
	out.Reset()
	printRestarts(&out, []model.Operation{{ID: "o-2", Agent: "a-1", Version: "0.9.0"}}, []model.Agent{{ID: "a-1", Title: "fix it", Harness: modeltest.Meridian}})
	if want := "a-1  restarting on Meridian 0.9.0  fix it  (o-2)\n"; out.String() != want {
		t.Errorf("%q, want %q", out.String(), want)
	}
	out.Reset()
	printStarted(&out, model.RunResult{Run: model.HostedRun{ID: "r-1", Dir: "/x"}, Harness: modeltest.Meridian})
	if want := "r-1  started in attn's tmux, in /x; Meridian hasn't opened it yet, so it isn't on the board yet\n"; !strings.HasPrefix(out.String(), want) {
		t.Errorf("%q, want %q first", out.String(), want)
	}
	name, wait := shutdownOf(modeltest.Meridian, nil)
	if name != "Meridian" || wait != 20*time.Second {
		t.Errorf("Meridian ends as %s, in %v", name, wait)
	}
	if name, wait = shutdownOf("pi", nil); name != "pi" || wait != 75*time.Second {
		t.Errorf("one the table doesn't know ends as %s, in %v", name, wait)
	}
	if got := opensInBackground(model.Agent{Harness: "pi", Job: "5f3e9a1c", SessionID: "s-1", Cwd: "/x"}); got != "" {
		t.Errorf("a command for one attn knows none of: %q", got)
	}
}

// A refusal asks for the agent's harness only where it names it, and then waits
// out a daemon that waits for its own poll, rather than say Claude's words.
func TestARefusalAsksForTheHarnessItNames(t *testing.T) {
	const poll = 2 * time.Second // what the daemon waits for a poll before it answers without one
	r := boardRuns()[1]
	daemon := harnessAPI(t, modeltest.Meridian, r).API.Handler()
	var asked atomic.Int32
	inFront(t, func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if strings.HasPrefix(r.URL.Path, "/v1/agents/") {
			time.Sleep(poll + 100*time.Millisecond)
		}
		daemon.ServeHTTP(w, r)
	})

	c, id := &testCLI{t: t}, state.AgentID("local", r.Key)
	for _, text := range []string{" ", strings.Repeat("x", model.MaxReplyBytes+1), "\xff"} {
		if code := c.run("reply", id, text); code != exitFailure || asked.Load() != 0 {
			t.Errorf("%.10q: exit %d, the daemon asked %d times; want it refused, asking nothing", text, code, asked.Load())
		}
	}
	c.says(exitFailure, "it begins with ! or /, which Meridian runs as one of its own; --command sends it as one", "reply", id, "/new")
}

// attn new on a host whose harness lacks attn's hooks asks to put them in by
// what they are in that harness: hooks here, a plugin in OpenCode.
func TestNewAsksForHooksInTheHarnesssOwnWords(t *testing.T) {
	n := apitest.NewNode(node.Snapshot{Health: healthy})
	n.WithHarness(node.HarnessInfo{ID: modeltest.Meridian, Name: modeltest.MeridianName})
	n.SetStart(func(_ context.Context, spec node.RunSpec) (node.Started, error) {
		if !spec.Hooks {
			return node.Started{}, node.ErrNoHooks
		}
		return node.Started{ID: spec.ID, Server: "4242@1792400000"}, nil
	})
	fleet := &openCodeFleet{homeFleet{vmFleet{vm: model.HostConnected}}, model.HostHarness{ID: modeltest.Meridian, Name: modeltest.MeridianName}}
	s := apitest.Start(t, n, apitest.Options{Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow },
		API: func(o *api.Options) { o.Hosts = fleet }})
	t.Setenv("ATTN_HOME", s.Home)
	c := &testCLI{t: t, term: true, stdin: "y\n"}
	c.says(0, "vm: put attn's hooks in Meridian there, so its agents reach the board? attn host remove takes them out [y/N]",
		"new", "--host", "vm", "--harness", modeltest.Meridian, "--dir", "~/projects/keep")
	if starts := s.Node.Starts(); len(starts) != 2 || starts[0].Hooks || !starts[1].Hooks {
		t.Errorf("asked the node for %+v, want a start with the hooks once you say so", starts)
	}
}
