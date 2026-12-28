package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samsar/attn/internal/api"
	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

// hostedFixtureRun is a hosted run: the pane of run r-0123456789ab in
// attn's tmux.
func hostedFixtureRun() node.Run {
	r := boardRuns()[1]
	r.Key, r.TTY, r.Terminal, r.RunID = "pid:5:5", "/dev/ttys010", model.TerminalTmux, "r-0123456789ab"
	return r
}

// attn new asks the daemon to start Claude in the named folder (this one by
// default) with the arguments after --, in this shell's environment, and
// says how to open it: by the agent once Claude lists it, else the run.
func TestNew(t *testing.T) {
	c := &testCLI{t: t, env: []string{"HOME=/Users/test", "PATH=/usr/bin"}}
	s := startAPI(t, append(boardRuns(), hostedFixtureRun()), healthy)
	seen := true
	s.Node.SetStart(func(_ context.Context, spec node.RunSpec) (node.Started, error) {
		if !seen {
			return node.Started{ID: spec.ID}, nil
		}
		return node.Started{ID: spec.ID, Key: "pid:5:5"}, nil
	})
	dir := t.TempDir()
	if code := c.run("new", dir, "--", "--model", "opus", "-p"); code != 0 {
		t.Fatalf("exit %d:\n%s%s", code, c.stdout.String(), c.stderr.String())
	}
	starts := s.Node.Starts()
	if len(starts) != 1 || starts[0].Dir != dir || !slices.Equal(starts[0].Args, []string{"--model", "opus", "-p"}) || !slices.Equal(starts[0].Env, c.env) {
		t.Fatalf("started %+v", starts)
	}
	id := state.AgentID("local", "pid:5:5")
	want := fmt.Sprintf("%s  ◆ needs_you  turn done  design attn  (in attn's tmux, run %s)\nattn attach %s opens it here; ctrl+\\ gives the terminal back\n", id, starts[0].ID, id)
	if got := c.stdout.String(); got != want {
		t.Errorf("printed %q, want %q", got, want)
	}

	// In this folder, before Claude lists it, as JSON.
	seen = false
	t.Chdir(dir)
	if code := c.run("new", "--json"); code != 0 {
		t.Fatalf("exit %d:\n%s%s", code, c.stdout.String(), c.stderr.String())
	}
	var res model.RunResult
	if err := json.Unmarshal(c.stdout.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if starts := s.Node.Starts(); len(starts) != 2 || !samePath(t, starts[1].Dir, dir) || len(starts[1].Args) != 0 || res.Run.ID != starts[1].ID || res.Agent != nil {
		t.Errorf("started %+v, printed %+v", starts, res)
	}
	if code := c.run("new"); code != 0 || !strings.Contains(c.stdout.String(), "started in attn's tmux, in "+dir+"; Claude hasn't listed it yet") ||
		!strings.Contains(c.stdout.String(), "attn attach r-") {
		t.Errorf("exit %d, printed %q", code, c.stdout.String())
	}
}

func samePath(t *testing.T, a, b string) bool {
	t.Helper()
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}

// What attn new refuses, before reaching the daemon and from it.
func TestNewRefused(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name  string
		args  []string
		start error
		code  int
		says  string
	}{
		{"two folders", []string{"new", dir, dir}, nil, exitUsage, "attn new takes one directory, then -- and its harness's arguments"},
		{"a folder that isn't", []string{"new", filepath.Join(dir, "gone")}, nil, exitFailure, "start an agent in " + filepath.Join(dir, "gone") + ": stat"},
		{"a file", []string{"new", file}, nil, exitFailure, "it isn't a directory"},
		{"no tmux", []string{"new", dir}, fmt.Errorf("%w: tmux isn't installed: attn runs agents in tmux 3.5 or later; install it with brew install tmux", node.ErrCantStart),
			exitFailure, "attn: can't start agents here: tmux isn't installed: attn runs agents in tmux 3.5 or later; install it with brew install tmux"},
		{"Claude exited", []string{"new", dir, "--", "--bogus"}, node.ErrExited, exitFailure,
			"attn: Claude exited as it started; to see why, run it in a terminal: cd " + dir + " && claude --bogus"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := &testCLI{t: t}
			s := startAPI(t, nil, healthy)
			s.Node.SetStart(func(context.Context, node.RunSpec) (node.Started, error) { return node.Started{}, tt.start })
			code := c.run(tt.args...)
			if code != tt.code || !strings.Contains(c.stderr.String(), tt.says) {
				t.Errorf("exit %d, %q; want %d saying %q", code, c.stderr.String(), tt.code, tt.says)
			}
			if tt.start == nil && len(s.Node.Starts()) != 0 {
				t.Errorf("started %+v", s.Node.Starts())
			}
		})
	}
}

// An older daemon has no route for attn new: it says how to run this one.
func TestNewOnAnOlderDaemon(t *testing.T) {
	c := &testCLI{t: t}
	dir, err := os.MkdirTemp("", "attn")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", filepath.Join(dir, "attn.sock"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprintf(w, `{"type":"urn:attn:problem:not-found","title":"not found","status":404,"detail":"no route for %s","instance":%q,"request_id":"r"}`, r.URL.Path, r.URL.Path)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	t.Setenv("ATTN_HOME", dir)
	if code := c.run("new", t.TempDir()); code != exitFailure ||
		!strings.Contains(c.stderr.String(), "this daemon is an attn from before attn new; attn daemon restart runs this one") {
		t.Errorf("exit %d, %q", code, c.stderr.String())
	}
}

// attn new --host starts Claude on that host, in a folder there given
// absolute or from ~ (its home, as the daemon says), with no environment
// of this shell's; its run id names the host.
func TestNewOnAHost(t *testing.T) {
	fleet := &homeFleet{vm: model.HostConnected}
	n := apitest.NewNode(node.Snapshot{Health: healthy})
	s := apitest.Start(t, n, apitest.Options{Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow },
		API: func(o *api.Options) { o.Hosts = fleet }})
	t.Setenv("ATTN_HOME", s.Home)
	c := &testCLI{t: t, env: []string{"HOME=/Users/test", "MAC_ONLY=1"}}
	for _, args := range [][]string{
		{"new", "--host", "vm", "--dir", "/home/dev/projects/keep", "--", "--model", "opus"},
		{"new", "--host", "vm", "--dir", "~/projects/keep", "--", "--model", "opus"},
		{"new", "--host", "vm", "~/projects/keep", "--", "--model", "opus"},
	} {
		if code := c.run(args...); code != 0 || !strings.Contains(c.stdout.String(), "started in attn's tmux on vm, in /home/dev/projects/keep") {
			t.Errorf("attn %q: exit %d\n%s%s", args, code, c.stdout.String(), c.stderr.String())
		}
	}
	for _, start := range s.Node.Starts() {
		if !strings.HasPrefix(start.ID, "vm/r-") || start.Dir != "/home/dev/projects/keep" || start.Env != nil || !slices.Equal(start.Args, []string{"--model", "opus"}) {
			t.Errorf("started %+v", start)
		}
	}
	for _, args := range [][]string{{"new", "--host", "vm"}, {"new", "--host", "vm", "--dir", "projects/keep"}} {
		if code := c.run(args...); code == 0 {
			t.Errorf("attn %q: exit 0", args)
		}
	}
}

// homeFleet is a vmFleet whose vm answers that its home is /home/dev and
// its Claude is signed in.
type homeFleet struct{ vmFleet }

func (f *homeFleet) Hosts() []model.Host {
	hosts := f.vmFleet.Hosts()
	hosts[1].Home = "/home/dev"
	hosts[1].Harnesses = []model.HostHarness{{ID: "claude", Name: "Claude Code", SignedIn: new(true)}}
	return hosts
}

// attn new --harness opencode asks for OpenCode; before it shows the
// session, attn new says OpenCode hasn't, and a start that replaced
// OpenCode's server says so. An argument OpenCode can't start with is
// refused in its words.
func TestNewOpenCode(t *testing.T) {
	c := &testCLI{t: t, env: []string{"HOME=/Users/test", "PATH=/usr/bin"}}
	n := apitest.NewNode(node.Snapshot{Health: node.Health{Interval: 2 * time.Second, Harnesses: []node.HarnessHealth{
		healthy.Harnesses[0],
		{Harness: "opencode", LastAttempt: cliNow, LastSuccess: cliNow, Path: "/opt/test/opencode", Version: "2.5.1", ServerVersion: "2.5.0"},
	}}})
	n.WithOpenCode()
	n.SetRefuses(func(harness string, argv []string) string {
		if harness == "opencode" && slices.Contains(argv, "--session") {
			return "attn chooses the session: leave out --session"
		}
		return ""
	})
	s := apitest.Start(t, n, apitest.Options{Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow }})
	t.Setenv("ATTN_HOME", s.Home)
	dir := t.TempDir()
	if code := c.run("new", "--harness", "opencode", dir, "--", "--auto"); code != 0 {
		t.Fatalf("exit %d:\n%s%s", code, c.stdout.String(), c.stderr.String())
	}
	if starts := n.Starts(); len(starts) != 1 || starts[0].Harness != "opencode" || !slices.Equal(starts[0].Args, []string{"--auto"}) {
		t.Errorf("started %+v", starts)
	}
	out := c.stdout.String()
	if !strings.Contains(out, "; OpenCode hasn't shown it yet, so it isn't on the board yet\n") ||
		!strings.Contains(out, "OpenCode 2.5.1 replaced its server, 2.5.0: every OpenCode session's server restarted\n") {
		t.Errorf("printed %q", out)
	}
	if code := c.run("new", "--harness", "opencode", dir, "--", "--session", "ses_x"); code != exitFailure ||
		!strings.Contains(c.stderr.String(), "attn chooses the session: leave out --session") || len(n.Starts()) != 1 {
		t.Errorf("exit %d, %q, started %+v", code, c.stderr.String(), n.Starts())
	}
}

// openCodeFleet is a homeFleet whose vm runs OpenCode too, as its hh says.
type openCodeFleet struct {
	homeFleet
	hh model.HostHarness
}

func (f *openCodeFleet) Hosts() []model.Host {
	hosts := f.homeFleet.Hosts()
	hosts[1].Harnesses = append(hosts[1].Harnesses, f.hh)
	return hosts
}

// signedInSince is an openCodeFleet whose vm, asked again, says that you signed
// its harness in there meanwhile.
type signedInSince struct {
	openCodeFleet
	asked atomic.Bool
}

func (f *signedInSince) For(host string) (node.Node, bool) {
	n, held := f.openCodeFleet.For(host)
	return askedAgain{n, f}, held
}

func (f *signedInSince) Hosts() []model.Host {
	hosts := f.openCodeFleet.Hosts()
	if f.asked.Load() {
		hosts[1].Harnesses[1].SignedIn = new(true)
	}
	return hosts
}

type askedAgain struct {
	node.Node
	fleet *signedInSince
}

func (n askedAgain) AskSignIn(context.Context, string) error { n.fleet.asked.Store(true); return nil }

// attn new starts a Codex that you signed in on the host since it last said it
// wasn't, and says then that it goes without attn's hooks, which it couldn't ask
// about first; not where they are in it.
func TestNewCodexSignedInSince(t *testing.T) {
	for _, tt := range []struct {
		name string
		hh   model.HostHarness
		says string
	}{
		{"without attn's hooks", model.HostHarness{ID: "codex", Name: "Codex", SignedIn: new(false)}, "attn: Codex on vm has none of attn's hooks, so its card is slower to change; --hooks puts them in\n"},
		{"with them", model.HostHarness{ID: "codex", Name: "Codex", SignedIn: new(false), Hooks: true}, ""},
	} {
		n := apitest.NewNode(node.Snapshot{Health: healthy})
		n.WithHarness(node.HarnessInfo{ID: "codex", Name: "Codex"})
		fleet := &signedInSince{openCodeFleet: openCodeFleet{homeFleet{vmFleet{vm: model.HostConnected}}, tt.hh}}
		s := apitest.Start(t, n, apitest.Options{Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow }, API: func(o *api.Options) { o.Hosts = fleet }})
		t.Setenv("ATTN_HOME", s.Home)
		c := &testCLI{t: t, term: true}
		if code := c.run("new", "--host", "vm", "--dir", "/home/dev/keep", "--harness", "codex"); code != 0 || c.stderr.String() != tt.says || strings.Contains(c.stdout.String(), "[y/N]") {
			t.Errorf("%s: exit %d, printed %q, %q; want %q", tt.name, code, c.stdout.String(), c.stderr.String(), tt.says)
		}
		if starts := s.Node.Starts(); len(starts) != 1 || starts[0].Harness != "codex" || starts[0].Hooks {
			t.Errorf("%s: asked the node for %+v, want one Codex", tt.name, starts)
		}
	}
}

// attn new --harness opencode on a host whose OpenCode lacks attn's plugin
// asks in a terminal to put it in, then starts; --hooks answers yes; with no
// terminal, or answering no, nothing starts and the refusal says how.
func TestNewOpenCodeOnAHost(t *testing.T) {
	const question = "vm: put attn's plugin in OpenCode there, so its agents reach the board? attn host remove takes it out [y/N]"
	for _, tt := range []struct {
		name   string
		args   []string
		term   bool
		answer string
		code   int
		hooks  []bool // of each start asked of the node
		asks   bool
		says   string
	}{
		{"asked, yes", nil, true, "y\n", 0, []bool{false, true}, true, "started in attn's tmux on vm"},
		{"asked, no", nil, true, "n\n", exitFailure, []bool{false}, true, ""},
		{"no terminal", nil, false, "", exitFailure, []bool{false}, false, "attn new --host vm --harness opencode --dir /home/dev/projects/keep --hooks puts it in"},
		{"--hooks", []string{"--hooks"}, false, "", 0, []bool{true}, false, "started in attn's tmux on vm"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fleet := &openCodeFleet{homeFleet{vmFleet{vm: model.HostConnected}}, model.HostHarness{ID: "opencode", Name: "OpenCode", Version: "2.6.7", SignedIn: new(true)}}
			n := apitest.NewNode(node.Snapshot{Health: healthy})
			n.WithOpenCode()
			n.SetStart(func(_ context.Context, spec node.RunSpec) (node.Started, error) {
				if !spec.Hooks {
					return node.Started{}, node.ErrNoHooks
				}
				return node.Started{ID: spec.ID, Server: "4242@1792400000"}, nil
			})
			s := apitest.Start(t, n, apitest.Options{Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow },
				API: func(o *api.Options) { o.Hosts = fleet }})
			t.Setenv("ATTN_HOME", s.Home)
			c := &testCLI{t: t, term: tt.term, stdin: tt.answer}
			code := c.run(append([]string{"new", "--host", "vm", "--harness", "opencode", "--dir", "~/projects/keep"}, tt.args...)...)
			out := c.stdout.String() + c.stderr.String()
			if code != tt.code || strings.Contains(out, question) != tt.asks || !strings.Contains(out, tt.says) {
				t.Errorf("exit %d, printed %q; want %d, asked %v, saying %q", code, out, tt.code, tt.asks, tt.says)
			}
			hooks := make([]bool, 0, len(tt.hooks))
			for _, start := range s.Node.Starts() {
				hooks = append(hooks, start.Hooks)
			}
			if !slices.Equal(hooks, tt.hooks) {
				t.Errorf("asked the node to start with hooks %v, want %v", hooks, tt.hooks)
			}
		})
	}

	c := &testCLI{t: t}
	startAPI(t, nil, healthy)
	if code := c.run("new", "--harness", "opencode", "--hooks", t.TempDir()); code != exitUsage || !strings.Contains(c.stderr.String(), "on this machine, attn install hooks does") {
		t.Errorf("--hooks on this machine: exit %d, %q", code, c.stderr.String())
	}
}

// attn new --harness antigravity on a host whose agy lacks attn's plugin asks to put it
// in first, as with Codex, and starts all the same where you say no or nothing can ask.
func TestNewAntigravityOnAHost(t *testing.T) {
	const question = "vm: put attn's plugin in Antigravity there first, so each turn reaches the board at once? attn host remove takes it out [y/N]"
	const says = "attn: Antigravity on vm has no plugin of attn's, so its card is slower to change; --hooks puts it in\n"
	for _, tt := range []struct {
		name               string
		there, term        bool
		answer             string
		hooks, asks, tells bool
	}{
		{"asked, yes", false, true, "y\n", true, true, false},
		{"asked, no", false, true, "n\n", false, true, false},
		{"no terminal", false, false, "", false, false, true},
		{"in it", true, true, "", false, false, false},
	} {
		n := apitest.NewNode(node.Snapshot{Health: healthy})
		n.WithHarness(node.HarnessInfo{ID: "antigravity", Name: "Antigravity"})
		fleet := &openCodeFleet{homeFleet{vmFleet{vm: model.HostConnected}}, model.HostHarness{ID: "antigravity", Name: "Antigravity", Hooks: tt.there}}
		s := apitest.Start(t, n, apitest.Options{Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow }, API: func(o *api.Options) { o.Hosts = fleet }})
		t.Setenv("ATTN_HOME", s.Home)
		c := &testCLI{t: t, term: tt.term, stdin: tt.answer}
		code := c.run("new", "--host", "vm", "--dir", "~/projects/keep", "--harness", "antigravity")
		if code != 0 || strings.Contains(c.stdout.String(), question) != tt.asks || (c.stderr.String() == says) != tt.tells {
			t.Errorf("%s: exit %d; printed %q, %q", tt.name, code, c.stdout.String(), c.stderr.String())
		}
		if starts := s.Node.Starts(); len(starts) != 1 || starts[0].Harness != "antigravity" || starts[0].Hooks != tt.hooks {
			t.Errorf("%s: asked the node for %+v, want one Antigravity, hooks %v", tt.name, starts, tt.hooks)
		}
	}
}

// attn new --harness codex on a host whose Codex lacks attn's hooks asks in a
// terminal to put them in first; --hooks answers yes. It starts all the same
// where you say no, or where nothing can ask, saying what puts them in; and it
// asks nothing where they are in it, or where Codex is signed out, which the
// start is refused for. Codex may be the default harness.
func TestNewCodexOnAHost(t *testing.T) {
	const question = "vm: put attn's hooks in Codex there first, so each turn reaches the board at once? It asks you to trust them as it opens, and attn host remove takes them out [y/N]"
	const says = "attn: Codex on vm has none of attn's hooks, so its card is slower to change; --hooks puts them in\n"
	waiting := model.HostHarness{ID: "codex", Name: "Codex", HooksWaiting: "trust them"}
	signedOut := model.HostHarness{ID: "codex", Name: "Codex", SignedIn: new(false)}
	for _, tt := range []struct {
		name   string
		hh     model.HostHarness
		args   []string
		term   bool
		answer string
		hooks  bool
		asks   bool
		tells  bool
	}{
		{"asked, yes", model.HostHarness{ID: "codex", Name: "Codex"}, []string{"--harness", "codex"}, true, "y\n", true, true, false},
		{"asked, no", model.HostHarness{ID: "codex", Name: "Codex"}, []string{"--harness", "codex"}, true, "n\n", false, true, false},
		{"by default", model.HostHarness{ID: "codex", Name: "Codex"}, nil, true, "y\n", true, true, false},
		{"no terminal", model.HostHarness{ID: "codex", Name: "Codex"}, []string{"--harness", "codex"}, false, "", false, false, true},
		{"--json", model.HostHarness{ID: "codex", Name: "Codex"}, []string{"--harness", "codex", "--json"}, true, "", false, false, true},
		{"--hooks", model.HostHarness{ID: "codex", Name: "Codex"}, []string{"--harness", "codex", "--hooks"}, true, "", true, false, false},
		{"in it", waiting, []string{"--harness", "codex"}, true, "", false, false, false},
		{"signed out", signedOut, []string{"--harness", "codex"}, true, "", false, false, false},
		{"signed out, no terminal", signedOut, []string{"--harness", "codex"}, false, "", false, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			n := apitest.NewNode(node.Snapshot{Health: healthy})
			n.WithHarness(node.HarnessInfo{ID: "codex", Name: "Codex"})
			fleet := &openCodeFleet{homeFleet{vmFleet{vm: model.HostConnected}}, tt.hh}
			s := apitest.Start(t, n, apitest.Options{Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow }, Default: "codex",
				API: func(o *api.Options) { o.Hosts = fleet }})
			t.Setenv("ATTN_HOME", s.Home)
			c := &testCLI{t: t, term: tt.term, stdin: tt.answer}
			code := c.run(append([]string{"new", "--host", "vm", "--dir", "~/projects/keep"}, tt.args...)...)
			if refused := tt.hh.NoModel(); refused {
				if said := c.stdout.String() + c.stderr.String(); code == 0 || strings.Contains(said, "hooks") || !strings.Contains(said, "attn host signin vm --harness codex") || len(s.Node.Starts()) != 0 {
					t.Errorf("exit %d, printed %q; want it refused for want of a sign-in alone", code, said)
				}
				return
			}
			if code != 0 || strings.Contains(c.stdout.String(), question) != tt.asks || (c.stderr.String() == says) != tt.tells {
				t.Errorf("exit %d, asked %v, told %v; printed %q, %q", code, tt.asks, tt.tells, c.stdout.String(), c.stderr.String())
			}
			if starts := s.Node.Starts(); len(starts) != 1 || starts[0].Harness != "codex" || starts[0].Hooks != tt.hooks {
				t.Errorf("asked the node for %+v, want one Codex, hooks %v", starts, tt.hooks)
			}
		})
	}
}
