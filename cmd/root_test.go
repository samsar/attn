package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/adapter/adaptertest"
	"github.com/samsar/attn/internal/adapter/codex"
	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/adapter/realhome"
	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/launchd"
	"github.com/samsar/attn/internal/loginitem"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/provider"
	"github.com/samsar/attn/internal/provider/builtins"
	"github.com/samsar/attn/internal/runtime/tmux"
	"github.com/samsar/attn/internal/shellenv"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/terminal/locate"
	"github.com/samsar/attn/internal/ui/tui"
)

// cliNow is the clock the CLI tests print relative times against.
var cliNow = time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)

func TestMain(m *testing.M) {
	// Printed clock times are local; pin the zone so output matches anywhere.
	time.Local = time.UTC
	// Clear the terminal variables of the shell running the tests: a hook or
	// attn attach would read your session's ids (and a failing test could
	// print them), and inside attn's own tmux attn attach would switch rather
	// than attach. Each test sets what it needs.
	for _, name := range []string{"ITERM_SESSION_ID", "TERM_PROGRAM", "TMUX", "TMUX_PANE", "REX_SESSION", "REX_BLOCK", "REX_BIN_DIR", "REX_CLIENT", "REX_SERVER"} {
		if err := os.Unsetenv(name); err != nil {
			panic(err)
		}
	}
	// Point ATTN_HOME away from yours: attn attach asks the home's daemon
	// about the status line. A test that sets ATTN_HOME uses its own.
	dir, err := os.MkdirTemp("", "attn-cmd")
	if err != nil {
		panic(err)
	}
	if err := os.Setenv("ATTN_HOME", filepath.Join(dir, "h")); err != nil {
		panic(err)
	}
	// Likewise every harness's things, which install, uninstall and doctor touch.
	if err := adaptertest.Elsewhere(filepath.Join(dir, "user")); err != nil {
		panic(err)
	}
	for name, path := range map[string]string{
		"OPENCODE_CONFIG_DIR": filepath.Join(dir, "opencode-config"),
		"OPENCODE_DB":         filepath.Join(dir, "opencode-data", "opencode.db"),
		"XDG_CONFIG_HOME":     filepath.Join(dir, "xdg-config"),
		"XDG_DATA_HOME":       filepath.Join(dir, "xdg-data"),
		"CODEX_HOME":          filepath.Join(dir, "codex-home"),
	} {
		if err := os.Setenv(name, path); err != nil {
			panic(err)
		}
	}
	if err := pathOfShells(filepath.Join(dir, "bin")); err != nil {
		panic(err)
	}
	code := m.Run()
	if err := os.RemoveAll(dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(code)
}

// pathOfShells has PATH lead to bin alone, a new folder with what the tests run by name: a
// test that doesn't say where a harness's program is finds none, never yours.
func pathOfShells(bin string) error {
	err := os.Mkdir(bin, 0o700)
	for _, name := range append([]string{"env"}, chainShells...) {
		if path, missing := exec.LookPath(name); missing == nil {
			err = errors.Join(err, os.Symlink(path, filepath.Join(bin, name)))
		}
	}
	return errors.Join(err, os.Setenv("PATH", bin))
}

// testCLI is the CLI over fakes. The daemon is an apitest server whose
// socket is in ATTN_HOME, so "starting" it is a no-op that answers with
// upgrade.
type testCLI struct {
	t            *testing.T
	openCodeTUIs []opencode.TUI
	// codexHooks is how Codex says attn's hooks stand in it, codexSays why it
	// doesn't.
	codexHooks codex.Standing
	codexSays  error
	stdout     bytes.Buffer
	stderr     bytes.Buffer
	ensured    int
	upgrade    daemon.Upgrade
	tuiRan     bool
	// onSetup is the board opened on setup.
	onSetup bool
	// boardAt is where the board was opened, and tuiErr how it ended.
	boardAt tui.Place
	tuiErr  error
	// shown are the commands run with their output shown to you, runsShown what
	// each does.
	shown     []string
	runsShown func(stdin []byte) error
	// edited are the commands of editors run, and edits what each does.
	edited [][]string
	edits  func(file string) error
	// outdated is the check the board was handed, and here the terminal it
	// opens hosted agents in.
	outdated func(model.DaemonInfo) bool
	here     tui.Opener
	// term means stdin and stdout are terminals; stdinTerm means only stdin
	// is, as for the board's attn attach --board.
	term      bool
	stdinTerm bool
	// installed is the spec attn daemon install handed launchd; removed is
	// what uninstall finds to remove.
	installed *loginitem.Spec
	removed   bool
	loaded    bool
	// noLinger is systemd keeping your services only while you are signed in,
	// lingered attn having turned that on, failing with lingerErr.
	noLinger, lingered bool
	lingerErr          error
	// installErr fails the system's starting the daemon at login.
	installErr error
	// ran are the commands of others attn ran, runs answering each.
	ran  []string
	runs func(line string) error
	// stopped is the pid attn daemon stop finds; restarted is what attn daemon
	// restart does, and restarts how often it ran. ensureHome, when set,
	// makes the home as the daemon's start does.
	stopped    int
	restarted  daemon.Restarted
	restarts   int
	ensureHome func(home.Home) error
	// onRestart, when set, is what a restart does to the daemon's hosts.
	onRestart func()
	// stdin is a hook's input, and ancestry the processes above it.
	stdin    string
	ancestry []string
	// self is this attn's file (boardBuild when unset); onPath maps a command
	// to where PATH finds it.
	self   model.Executable
	onPath map[string]string
	// paused records every pause a command took; pauses return at once.
	// onPause, where set, is what happens meanwhile.
	paused  []time.Duration
	onPause func()
	// elapsed is how long ago the command began, by its clock.
	elapsed time.Duration
	// tmux defaults to tmux 3.8 installed with no server running. env is the
	// environment commands hand on; execs records what attn attach exec'd,
	// failing with execErr.
	tmux    *fakeTmux
	env     []string
	execs   []execCall
	execErr error
	chdirs  []string
	// drawnOnStdin counts attn attach giving ssh the terminal on stdout.
	drawnOnStdin int
	place        locate.Place
	// ghostty fakes Ghostty's answer for the focused terminal and rexWindow
	// Rex's answer for a pane's window; ghosttyAsked and rexAsked record
	// what was asked.
	ghostty      func(ctx context.Context) (string, error)
	ghosttyAsked int
	rexWindow    func(ctx context.Context, pane string) (string, error)
	rexAsked     []string
	// side is the ssh host attn host add, take and remove reach, and fleet
	// the daemon's hosts, which a restart connects.
	side  *fakeSide
	fleet *vmFleet
	// Doctor asks claude whether it is signed in, which the test answers
	// with signedOut or authErr, as procutil.Run does once its time runs
	// out with authTimesOut, signed in with claude.ai otherwise; authAsked
	// records each claude asked, never run, and authLeft the time the last
	// ask had left. asked, where set, is told each harness asked first, and
	// may fail it.
	asked        func(ctx context.Context, harness string) error
	signedOut    bool
	authErr      error
	authTimesOut bool
	authAsked    []string
	authLeft     time.Duration
	// providers are the providers built in, never a real one: none unless
	// a test sets them; made records the attn id each was made for.
	// resolved is where ssh -G resolves each destination, as user and host.
	providers provider.Registry
	made      []string
	resolved  map[string][2]string
}

type execCall struct {
	path      string
	argv, env []string
}

type fakeTmux struct {
	// findLeft is the time Find's context had left.
	findLeft  time.Duration
	binary    tmux.Binary
	findErr   error
	listing   tmux.Listing
	listErr   error
	command   tmux.Command
	attachErr error
	// owns is the $TMUX of a pane of the server's own.
	owns string
	// attached records each AttachCommand's run and the $TMUX it was asked
	// from; lines its place and status line; heldBy the pid holding each
	// board terminal; viewers the terminals showing a run; noted each tab
	// SetViewer noted, failing with noteErr.
	attached [][2]string
	lines    []shownLine
	heldBy   []int
	viewers  []tmux.Viewer
	noted    []notedViewer
	noteErr  error
}

type shownLine struct {
	place   model.Place
	setting model.StatusLine
	view    model.View
}

type notedViewer struct {
	run    string
	viewer tmux.Viewer
}

func (f *fakeTmux) SetViewer(_ context.Context, id string, v tmux.Viewer) error {
	f.noted = append(f.noted, notedViewer{id, v})
	return f.noteErr
}

func (f *fakeTmux) Find(ctx context.Context) (tmux.Binary, error) {
	f.findLeft = timeLeft(ctx)
	return f.binary, f.findErr
}

// timeLeft is the time ctx has left; 0 for no deadline.
func timeLeft(ctx context.Context) time.Duration {
	if deadline, ok := ctx.Deadline(); ok {
		return time.Until(deadline)
	}
	return 0
}

func (f *fakeTmux) List(context.Context) (tmux.Listing, error) { return f.listing, f.listErr }
func (f *fakeTmux) Owns(tmuxEnv string) bool                   { return tmuxEnv != "" && tmuxEnv == f.owns }

func (f *fakeTmux) Viewers(context.Context, string) ([]tmux.Viewer, error) {
	return f.viewers, f.listErr
}

func (f *fakeTmux) Clients(context.Context) ([]tmux.Viewer, error) { return f.viewers, f.listErr }

func (*fakeTmux) Title(context.Context, string) (string, error) { return "", nil }

func (*fakeTmux) Move(context.Context, tmux.Viewer, string, model.StatusLine, model.View) error {
	return nil
}

func (f *fakeTmux) AttachCommand(_ context.Context, id, tmuxEnv string, place model.Place, setting model.StatusLine, view model.View) (tmux.Command, error) {
	f.attached = append(f.attached, [2]string{id, tmuxEnv})
	f.lines = append(f.lines, shownLine{place, setting, view})
	return f.command, f.attachErr
}

// BoardCommand records "board" as the $TMUX it was asked from.
func (f *fakeTmux) BoardCommand(_ context.Context, id string, setting model.StatusLine, view model.View, heldBy int) (tmux.Command, error) {
	f.attached = append(f.attached, [2]string{id, "board"})
	f.lines = append(f.lines, shownLine{model.PlaceBoard, setting, view})
	f.heldBy = append(f.heldBy, heldBy)
	return f.command, f.attachErr
}

var tmux38 = tmux.Binary{Path: "/opt/homebrew/Cellar/tmux/3.8/bin/tmux", Version: tmux.Version{Major: 3, Minor: 8, Name: "3.8"}}

func (c *testCLI) deps() deps {
	if err := realhome.Check(os.Getenv); err != nil {
		panic(fmt.Sprintf("a test would have attn read or write in a harness's folder: %v", err))
	}
	return deps{
		ensureDaemon: func(_ context.Context, h home.Home) (daemon.Upgrade, error) {
			c.ensured++
			if c.ensureHome != nil {
				if err := c.ensureHome(h); err != nil {
					return daemon.Upgrade{}, err
				}
			}
			return c.upgrade, nil
		},
		stopDaemon: func(context.Context, home.Home) (int, error) { return c.stopped, nil },
		restartDaemon: func(context.Context, home.Home) (daemon.Restarted, error) {
			c.restarts++
			if c.fleet != nil {
				c.fleet.set(model.HostConnected)
			}
			if c.onRestart != nil {
				c.onRestart()
			}
			if c.side != nil {
				c.side.steps = append(c.side.steps, "restart")
			}
			return c.restarted, nil
		},
		newClient:  client.New,
		now:        func() time.Time { return cliNow.Add(c.elapsed) },
		stdout:     &c.stdout,
		stderr:     &c.stderr,
		isTerminal: func() bool { return c.term },
		inTerminal: func() bool { return c.term || c.stdinTerm },
		toTerminal: func() bool { return c.term },
		runTUI: func(_ context.Context, _ *client.Client, o tui.Options) error {
			c.tuiRan, c.outdated, c.here, c.onSetup, c.boardAt = true, o.Outdated, o.Here, o.SetUp, o.At
			return c.tuiErr
		},
		self: func() (model.Executable, error) {
			if c.self.Known() {
				return c.self, nil
			}
			return boardBuild, nil
		},
		install: func(_ context.Context, _ home.Home, spec loginitem.Spec) (string, int, error) {
			if c.installErr != nil {
				return "", 0, c.installErr
			}
			c.installed = &spec
			return launchd.BaseLabel, 4242, nil
		},
		uninstall: func(context.Context, home.Home) (bool, error) { return c.removed, nil },
		atLogin:   func(context.Context, home.Home) (bool, error) { return c.loaded, nil },
		runCLI: func(_ context.Context, cmd procutil.Cmd) ([]byte, error) {
			line := strings.Join(append([]string{filepath.Base(cmd.Path)}, cmd.Args...), " ")
			c.ran = append(c.ran, line)
			if c.runs == nil {
				return nil, nil
			}
			return nil, c.runs(line)
		},
		runShown: func(_ context.Context, argv []string, stdin []byte, env ...string) error {
			c.shown = append(c.shown, strings.Join(append(env, argv...), " "))
			if c.runsShown == nil {
				return nil
			}
			return c.runsShown(stdin)
		},
		runEditor: func(_ context.Context, argv []string) error {
			c.edited = append(c.edited, argv)
			if c.edits == nil {
				return nil
			}
			return c.edits(argv[len(argv)-1])
		},
		lingering: func(home.Home) (bool, string) { return !c.noLinger, "you" },
		linger:    func(context.Context, home.Home) error { c.lingered = true; return c.lingerErr },
		stdin:     strings.NewReader(c.stdin),
		getenv:    os.Getenv,
		ancestry:  func() []string { return c.ancestry },
		lookPath: func(name string) (string, error) {
			if p, ok := c.onPath[name]; ok {
				return p, nil
			}
			return "", fmt.Errorf("%s: %w", name, exec.ErrNotFound)
		},
		pause: func(ctx context.Context, d time.Duration) error {
			c.paused = append(c.paused, d)
			if c.onPause != nil {
				c.onPause()
			}
			return ctx.Err()
		},
		environ: func() []string { return slices.Clone(c.env) },
		tmux: func(home.Home) tmuxServer {
			if c.tmux == nil {
				c.tmux = &fakeTmux{binary: tmux38, listErr: tmux.ErrNoServer}
			}
			return c.tmux
		},
		exec: func(path string, argv, env []string) error {
			c.execs = append(c.execs, execCall{path, argv, env})
			return c.execErr
		},
		chdir: func(dir string) error {
			c.chdirs = append(c.chdirs, dir)
			return nil
		},
		drawOnStdin: func() error {
			c.drawnOnStdin++
			return nil
		},
		where: func(int) (locate.Place, error) { return c.place, nil },
		// Only the SHELL the test sets; never your account's shell.
		loginShell: func(ctx context.Context) (string, error) {
			noAccount := func(context.Context, procutil.Cmd) ([]byte, error) { return nil, errors.New("no account in this test") }
			return shellenv.Shell(ctx, noAccount, os.Environ(), "test")
		},
		// Only the OpenCode TUIs the test sets; never yours.
		openCodeTUIs: func() ([]opencode.TUI, error) { return c.openCodeTUIs, nil },
		// No test runs a Codex.
		codexHooks: func(context.Context, string, string) (codex.Standing, error) { return c.codexHooks, c.codexSays },
		ghosttyTab: func(ctx context.Context) (string, error) {
			c.ghosttyAsked++
			if c.ghostty == nil {
				return "", errors.New("no Ghostty in this test")
			}
			return c.ghostty(ctx)
		},
		rexWindow: func(ctx context.Context, pane string) (string, error) {
			c.rexAsked = append(c.rexAsked, pane)
			if c.rexWindow == nil {
				return "", errors.New("no Rex in this test")
			}
			return c.rexWindow(ctx, pane)
		},
		// Never a claude: the sign-in the test sets. Any other harness's is one
		// of the test's own.
		auth: func(ctx context.Context, k harness.Kind, q harness.Asking) (harness.Auth, error) {
			if c.asked != nil {
				if err := c.asked(ctx, k.ID); err != nil {
					return harness.Auth{}, err
				}
			}
			if k.ID != model.HarnessClaude {
				q.Run = procutil.Run
				return k.SignIn.Check(ctx, q)
			}
			c.authAsked = append(c.authAsked, q.Path)
			c.authLeft = timeLeft(ctx)
			switch {
			case c.authTimesOut:
				return harness.Auth{}, fmt.Errorf("claude auth status: interrupted: %w", context.DeadlineExceeded)
			case c.authErr != nil:
				return harness.Auth{}, c.authErr
			}
			return harness.Auth{SignedIn: !c.signedOut, Method: "claude.ai"}, nil
		},
		// Only the providers the test sets; never exe.dev.
		providers: func(o builtins.Options) provider.Registry {
			c.made = append(c.made, o.Attn)
			return c.providers
		},
		resolve: func(_ context.Context, dest string) (string, string, error) {
			r, ok := c.resolved[dest]
			if !ok {
				return "", "", errors.New("ssh -G: no such destination in this test")
			}
			return r[0], r[1], nil
		},
		// Only the host the test sets; never ssh.
		host: func(_ home.Home, name string, to target) (hostSide, error) {
			if c.side == nil {
				return nil, errors.New("no host in this test")
			}
			reached := name + " " + to.dest
			if to.newKey {
				reached += " (a new key taken)"
			}
			c.side.reached = append(c.side.reached, reached)
			return c.side, nil
		},
	}
}

func (c *testCLI) run(args ...string) int {
	c.t.Helper()
	return c.runIn(c.t.Context(), args...)
}

// runIn runs the command until ctx ends.
func (c *testCLI) runIn(ctx context.Context, args ...string) int {
	c.t.Helper()
	c.stdout.Reset()
	c.stderr.Reset()
	d := c.deps()
	return run(ctx, newRootCmd(d), args, &c.stdout, &c.stderr)
}

// boardRuns is the fixture board: one agent of each kind the board shows,
// with registry-style hints so every "since" is fixed.
func boardRuns() []node.Run {
	r := func(key, title, cwd string, a model.Activity, b model.Because, detail string, ago time.Duration) node.Run {
		return node.Run{
			Key: key, Harness: "claude", PID: 100, Kind: model.KindInteractive, Cwd: cwd, Name: key + "-name",
			Conversation: node.Conversation{SessionID: "00000000-0000-4000-8000-000000000001", Title: title},
			Activity:     a, Because: b, Detail: detail, ChangedAt: cliNow.Add(-ago),
		}
	}
	approval := r("pid:1:1", "fix token refresh race", "/Users/test/projects/atlas", model.ActivityNeedsYou, model.BecauseApproval, "permission prompt", 14*time.Minute)
	approval.Conversation.Context = node.Context{Tokens: 124_500, Window: 200_000}
	return []node.Run{
		approval,
		r("pid:2:2", "design attn", "/Users/test/projects/attn", model.ActivityNeedsYou, model.BecauseTurnDone, "turn done", 2*time.Hour),
		r("pid:3:3", "", "/Users/test/projects/curio", model.ActivityRunning, "", "busy", 45*time.Second),
		r("pid:4:4", strings.TrimSpace(strings.Repeat("a very long title ", 5)), "/Users/test", model.ActivityRunning, "", "busy", 3*24*time.Hour),
	}
}

func startAPI(t *testing.T, runs []node.Run, health node.Health) *apitest.Server {
	t.Helper()
	n := apitest.NewNode(node.Snapshot{Runs: runs, Health: health})
	s := apitest.Start(t, n, apitest.Options{Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow }})
	t.Setenv("ATTN_HOME", s.Home)
	return s
}

var healthy = node.Health{Interval: 2 * time.Second, Harnesses: []node.HarnessHealth{{
	Harness: "claude", LastAttempt: cliNow, LastSuccess: cliNow, LastDuration: 104 * time.Millisecond, Path: "/opt/test/claude",
}}}

// withClaude returns h with Claude's health changed, on a copy so h stays
// as it was.
func withClaude(h node.Health, change func(*node.HarnessHealth)) node.Health {
	h.Harnesses = slices.Clone(h.Harnesses)
	for i := range h.Harnesses {
		if h.Harnesses[i].Harness == "claude" {
			change(&h.Harnesses[i])
		}
	}
	return h
}

var boardBuild = model.Executable{Path: "/Users/test/projects/attn/bin/attn", Device: 16777230, Inode: 1001}

// startOldDaemon serves the fixture board as an older attn's daemon would:
// no action registry and no keys.
func startOldDaemon(t *testing.T, runs []node.Run) {
	t.Helper()
	api := startAPI(t, runs, healthy).API.Handler()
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
		switch r.URL.Path {
		case "/v1/healthz":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"status":"ok","pid":4242,"home":%q,"version":"v0.1.0","started_at":"2026-10-02T11:00:00Z"}`, dir)
		case "/v1/actions", "/v1/keys":
			http.NotFound(w, r)
		default:
			api.ServeHTTP(w, r)
		}
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	t.Setenv("ATTN_HOME", dir)
}

// errLaunchctlFailed is how launchctl failing to find the agent reaches
// the Upgrade.
var errLaunchctlFailed = fmt.Errorf("ask launchd about the daemon's agent: launchctl print gui/501/%s: %w",
	launchd.BaseLabel, &procutil.ExitError{Code: 1, Stderr: "Unrecognized target specifier."})

// What a client did about the daemon's build, or why it left another build
// running, is one line on stderr; a daemon of the same build gets none.
func TestUpgradeLines(t *testing.T) {
	startAPI(t, boardRuns(), healthy)
	old := model.Health{PID: 4242, Version: "37628d7-dirty"}
	elsewhere := old
	elsewhere.Executable = &model.Executable{Path: "/Users/test/go/bin/attn", Device: 1, Inode: 2}
	tests := []struct {
		name string
		up   daemon.Upgrade
		want string
	}{
		{"its own build", daemon.Upgrade{Daemon: old, PID: 4242}, ""},
		{"replaced", daemon.Upgrade{Outcome: daemon.Replaced, Daemon: old, PID: 5151},
			"attn: replaced the daemon (pid 4242, attn 37628d7-dirty) with this attn (pid 5151)\n"},
		{"replaced through launchd", daemon.Upgrade{Outcome: daemon.Replaced, Daemon: old, PID: 5151, By: "launchd"},
			"attn: replaced the daemon (pid 4242, attn 37628d7-dirty) with this attn, through launchd (pid 5151)\n"},
		{"another build", daemon.Upgrade{Outcome: daemon.OtherBuild, Daemon: elsewhere, PID: 4242},
			"attn: the daemon (pid 4242) is another attn (37628d7-dirty, /Users/test/go/bin/attn), which this one leaves running; attn daemon restart starts this one\n"},
		{"a newer attn.db", daemon.Upgrade{Outcome: daemon.NotReplaced, Daemon: old, PID: 4242, Err: &daemon.DowngradeError{Schema: 4, Knows: 3}},
			"attn: left the daemon (pid 4242, attn 37628d7-dirty) running: attn.db is at schema 4, newer than this attn knows (3)\n"},
		{"launchctl failing", daemon.Upgrade{Outcome: daemon.NotReplaced, Daemon: old, PID: 4242, Err: errLaunchctlFailed},
			"attn: left the daemon (pid 4242, attn 37628d7-dirty) running: ask launchd about the daemon's agent: " +
				"launchctl print gui/501/com.github.samsar.attn.daemon: exit status 1: Unrecognized target specifier.\n"},
	}
	for _, tt := range tests {
		c := &testCLI{t: t, upgrade: tt.up}
		if code := c.run("agents", "--plain"); code != 0 || c.stderr.String() != tt.want {
			t.Errorf("%s: exit %d, stderr %q; want %q", tt.name, code, c.stderr.String(), tt.want)
		}
	}
}

// An older daemon answers what it knows: the snapshot shows the board
// without action keys, as the board does.
func TestAnOlderDaemon(t *testing.T) {
	startOldDaemon(t, boardRuns())
	c := &testCLI{t: t}
	if code := c.run("--snapshot", "120x30"); code != 0 || !strings.HasPrefix(c.stderr.String(), "attn: no action keys: ") || !strings.Contains(c.stdout.String(), "fix token refresh") {
		t.Errorf("snapshot: exit %d, stderr %q", code, c.stderr.String())
	}
}

func TestVersion(t *testing.T) {
	c := &testCLI{t: t}
	if code := c.run("--version"); code != 0 || !strings.HasPrefix(c.stdout.String(), "attn dev (commit ") {
		t.Errorf("--version: %d %q", code, c.stdout.String())
	}
}

func TestUsageErrors(t *testing.T) {
	c := &testCLI{t: t}
	for _, args := range [][]string{
		{"nope"},
		{"--bogus"},
		{"agents", "--json", "--plain"},
		{"agents", "extra"},
		{"daemon", "extra"},
		{"daemon", "install", "extra"},
		{"status", "extra"},
		{"agent", "park"},
		{"agent", "wait", "a-000000000001", "--on", "time", "--until", "soon"},
		{"--snapshot", "wide"},
		{"--snapshot", "0x10"},
	} {
		code := c.run(args...)
		if code != exitUsage || !strings.HasPrefix(c.stderr.String(), "attn: ") || !strings.Contains(c.stderr.String(), "--help") {
			t.Errorf("%q: exit %d, stderr %q; want 2 with one attn: line and a pointer to --help", args, code, c.stderr.String())
		}
	}
}

func TestBoardNeedsATerminal(t *testing.T) {
	c := &testCLI{t: t}
	if code := c.run(); code != exitFailure || c.stderr.String() != "attn: the board needs a terminal; use attn agents\n" || c.tuiRan || c.ensured != 0 {
		t.Errorf("exit %d, stderr %q, tui %v, ensured %d", code, c.stderr.String(), c.tuiRan, c.ensured)
	}
	startAPI(t, nil, healthy)
	app := model.TerminalRex // attn drives it on every system
	c = &testCLI{t: t, term: true, place: locate.Place{App: app, TTY: "/dev/ttys001"}}
	if code := c.run(); code != 0 || !c.tuiRan || c.ensured != 1 {
		t.Errorf("in a terminal: exit %d, tui %v, ensured %d", code, c.tuiRan, c.ensured)
	}
	// The board gets its own file to tell when the daemon runs a newer build;
	// one that can't identify its file gets no check.
	if c.outdated == nil || c.outdated(model.DaemonInfo{Executable: &boardBuild}) {
		t.Error("the board's check finds its own build newer")
	}
	// It opens hosted agents in its own terminal and shows them in its place.
	if !c.here.CanOpen() || c.here.App() != app || !c.here.InPlace() {
		t.Errorf("the board opens agents: %v, in %q, in its place %v", c.here.CanOpen(), c.here.App(), c.here.InPlace())
	}
	// In a pane of attn's own tmux, it shows none in its place.
	t.Setenv("TMUX", "/h/tmux/sock,1,0")
	c.tmux = &fakeTmux{binary: tmux38, listErr: tmux.ErrNoServer, owns: "/h/tmux/sock,1,0"}
	if code := c.run(); code != 0 || c.here.InPlace() || !c.here.CanOpen() {
		t.Errorf("inside attn's tmux: exit %d, in its place %v, opens tabs %v", code, c.here.InPlace(), c.here.CanOpen())
	}
	d := c.deps()
	d.self = func() (model.Executable, error) { return model.Executable{}, errors.New("no binary") }
	if code := run(t.Context(), newRootCmd(d), []string{}, &c.stdout, &c.stderr); code != 0 || c.outdated != nil || c.here.CanOpen() || c.here.InPlace() {
		t.Errorf("without its own file: exit %d, check %v, opens agents %v, in its place %v", code, c.outdated != nil, c.here.CanOpen(), c.here.InPlace())
	}
}

// A signal stops the board silently, unless the board couldn't restore the
// terminal, which is left for you to fix.
func TestBoardStoppedBySignal(t *testing.T) {
	startAPI(t, nil, healthy)
	tests := []struct {
		name   string
		err    error // what the board returned
		code   int
		stderr string
	}{
		{"terminal put back", nil, 0, ""},
		{"terminal not put back", fmt.Errorf("%w: operation not permitted", tui.ErrRestore), exitFailure,
			"attn: restore the terminal's settings (run stty sane): operation not permitted\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &testCLI{t: t, term: true}
			d := c.deps()
			ctx, signal := context.WithCancel(t.Context())
			defer signal()
			d.runTUI = func(context.Context, *client.Client, tui.Options) error {
				signal() // as main's context ends at SIGTERM or SIGHUP
				return tt.err
			}
			if code := run(ctx, newRootCmd(d), []string{}, &c.stdout, &c.stderr); code != tt.code || c.stderr.String() != tt.stderr {
				t.Errorf("exit %d, stderr %q; want %d, %q", code, c.stderr.String(), tt.code, tt.stderr)
			}
		})
	}
}

func TestSnapshot(t *testing.T) {
	startAPI(t, boardRuns(), healthy)
	c := &testCLI{t: t}
	if code := c.run("--snapshot", "120x30"); code != 0 {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
	out := strings.TrimSuffix(c.stdout.String(), "\n")
	if lines := strings.Split(out, "\n"); len(lines) != 30 {
		t.Errorf("%d lines, want 30", len(lines))
	}
	for _, want := range []string{"NEEDS YOU", "RUNNING", "WAITING", "PARKED", "fix token refresh", "design attn", "z  show more"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in the frame:\n%s", want, out)
		}
	}
	if strings.ContainsRune(out, '\x1b') {
		t.Error("the frame has escape sequences")
	}

	if code := c.run("--snapshot", "120x30", "--snapshot-agent", state.AgentID("local", "pid:1:1")); code != 0 {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
	for _, want := range []string{" ── board › agent  fix token refresh race ─", " state      ◆ needs you", "╭─ Runtime ─", " folder ", " process "} {
		if !strings.Contains(c.stdout.String(), want) {
			t.Errorf("no %q in the agent's frame:\n%s", want, c.stdout.String())
		}
	}
}

// The board runs attn's commands by the path it was started by, a link kept
// as it is, in the board's environment, with nothing to read; none once
// another build is at that path, or where attn can't tell its file.
func TestBoardRunsAttn(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"old", "new"} {
		script := "#!/bin/sh\necho \"$0: $* in $ATTN_HOME\"\nread line || echo nothing to read >&2\nexit 3\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(dir, "attn")
	if err := os.Symlink("old", link); err != nil {
		t.Fatal(err)
	}
	self, err := executable.At(link)
	if err != nil {
		t.Fatal(err)
	}
	c := &testCLI{t: t, env: []string{"ATTN_HOME=/tmp/throwaway"}}
	attn := c.deps().attnRunner(self, nil)
	var stdout, stderr bytes.Buffer
	child, err := attn([]string{"host", "new", "sb3", "exe"}, &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if exit, ok := errors.AsType[*exec.ExitError](child.Wait()); !ok || exit.ExitCode() != 3 {
		t.Errorf("ended %v, want exit 3", exit)
	}
	if stdout.String() != link+": host new sb3 exe in /tmp/throwaway\n" || stderr.String() != "nothing to read\n" {
		t.Errorf("stdout %q, stderr %q", stdout.String(), stderr.String())
	}

	if err := errors.Join(os.Remove(link), os.Symlink("new", link)); err != nil {
		t.Fatal(err)
	}
	if child, err := attn(nil, &stdout, &stderr); child != nil || err == nil || err.Error() != "attn was upgraded: quit and reopen the board" {
		t.Errorf("with another build linked since: %v, %v", child, err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if child, err := attn(nil, &stdout, &stderr); child != nil || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("with its file gone: %v, %v", child, err)
	}
	if child, err := c.deps().attnRunner(model.Executable{}, errors.New("no file"))(nil, &stdout, &stderr); child != nil || err == nil || err.Error() != "find this attn's file: no file" {
		t.Errorf("with no file of its own: %v, %v", child, err)
	}
}

func TestErrorsPrintOnce(t *testing.T) {
	c := &testCLI{t: t}
	d := c.deps()
	d.ensureDaemon = func(context.Context, home.Home) (daemon.Upgrade, error) {
		return daemon.Upgrade{}, errors.New("attn daemon failed to start: boom")
	}
	t.Setenv("ATTN_HOME", t.TempDir())
	code := run(t.Context(), newRootCmd(d), []string{"agents"}, &c.stdout, &c.stderr)
	if code != exitFailure || c.stderr.String() != "attn: attn daemon failed to start: boom\n" {
		t.Errorf("exit %d, stderr %q", code, c.stderr.String())
	}
}

// A home the daemon won't serve is a refusal: said once, as JSON, with
// exit 0 so launchd leaves it stopped instead of relaunching it.
func TestDaemonRefusalExitsZero(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ATTN_HOME", dir)
	c := &testCLI{t: t}
	if code := c.run("daemon"); code != 0 {
		t.Errorf("exit %d, want 0", code)
	}
	line := strings.TrimSpace(c.stderr.String())
	if !json.Valid([]byte(line)) || strings.Contains(line, "\n") || !strings.Contains(line, `"msg":"daemon refuses to start`) || !strings.Contains(line, "not an attn home") {
		t.Errorf("stderr = %q, want one JSON line saying it refuses", c.stderr.String())
	}
}

// The daemon's stderr is often a log file, so even a refusal to start is
// a JSON line.
func TestDaemonSpeaksJSON(t *testing.T) {
	t.Setenv("ATTN_LOG_LEVEL", "loud")
	c := &testCLI{t: t}
	if code := c.run("daemon"); code != exitFailure {
		t.Errorf("exit %d, want 1", code)
	}
	line := strings.TrimSpace(c.stderr.String())
	if !json.Valid([]byte(line)) || strings.Contains(line, "\n") || !strings.Contains(line, `"msg":"daemon failed"`) || !strings.Contains(line, "ATTN_LOG_LEVEL") {
		t.Errorf("stderr = %q, want one JSON line saying why", c.stderr.String())
	}
}
