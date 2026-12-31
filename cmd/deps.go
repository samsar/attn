package cmd

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/adapter/codex"
	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/launchd"
	"github.com/samsar/attn/internal/loginitem"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/provider"
	"github.com/samsar/attn/internal/provider/builtins"
	"github.com/samsar/attn/internal/runtime/tmux"
	"github.com/samsar/attn/internal/shellenv"
	"github.com/samsar/attn/internal/terminal/locate"
	"github.com/samsar/attn/internal/ui/tui"
)

// deps are what the commands work through. Execute builds the real ones;
// tests build fakes, so no test starts a daemon or needs a terminal.
type deps struct {
	// ensureDaemon starts the home's daemon if none answers, and replaces one
	// running an older build of this attn.
	ensureDaemon func(ctx context.Context, h home.Home) (daemon.Upgrade, error)
	// stopDaemon returns the stopped daemon's pid (0 for none).
	stopDaemon    func(ctx context.Context, h home.Home) (int, error)
	restartDaemon func(ctx context.Context, h home.Home) (daemon.Restarted, error)
	newClient     func(socket string) *client.Client
	sendHook      func(ctx context.Context, socket string, e model.HookEvent) error
	now           func() time.Time
	stdout        io.Writer
	stderr        io.Writer
	// isTerminal reports whether stdin and stdout are terminals; inTerminal
	// whether stdin is, which tmux draws on; toTerminal whether stdout and
	// stderr are, so a line meant for you reaches you and not a script.
	isTerminal func() bool
	inTerminal func() bool
	toTerminal func() bool
	// runTUI runs the board.
	runTUI func(ctx context.Context, c *client.Client, o tui.Options) error
	self   func() (model.Executable, error)
	// install has launchd or systemd (keeper) start h's daemon at login and
	// now, returning the agent's or service's name and the pid it runs.
	install   func(ctx context.Context, h home.Home, spec loginitem.Spec) (label string, pid int, err error)
	uninstall func(ctx context.Context, h home.Home) (bool, error)
	// atLogin reports whether h's daemon starts at login; an error that is
	// loginitem.ErrNoSession says that nothing here could.
	atLogin func(ctx context.Context, h home.Home) (bool, error)
	// lingering is whether systemd keeps this user's services with nobody signed
	// in, and who the user is, "" where that isn't a question here; linger turns
	// it on.
	lingering func(h home.Home) (on bool, user string)
	linger    func(ctx context.Context, h home.Home) error
	// stdin is what a hook reads Claude's input from; ancestry names the
	// hook's parent and grandparent.
	stdin    io.Reader
	getenv   func(string) string
	ancestry func() []string
	lookPath func(string) (string, error)
	pause    func(ctx context.Context, d time.Duration) error
	// environ is handed to the Claude that attn new starts.
	environ func() []string
	// where finds a process's terminal and the terminal app its ancestry
	// leads to; ghosttyTab is Ghostty's id for the terminal you are typing in, and
	// rexWindow the Rex window a pane is in.
	tmux  func(h home.Home) tmuxServer
	where func(pid int) (locate.Place, error)
	// shells finds the shell a session you started runs under and whether it
	// is back at its prompt, so the board can run attn attach in the tab a
	// move left.
	shells     locate.Shells
	ghosttyTab func(ctx context.Context) (string, error)
	rexWindow  func(ctx context.Context, pane string) (string, error)
	// exec replaces this process (attn attach hands the terminal to tmux this
	// way); chdir moves it, as attn shell does before exec.
	exec  func(path string, argv, env []string) error
	chdir func(dir string) error
	// drawOnStdin points stdout at the terminal on stdin, which the board
	// hands attn attach --board while it reads stdout itself: ssh, unlike
	// tmux, draws on stdout.
	drawOnStdin func() error
	// loginShell is SHELL, else the account's shell.
	loginShell func(ctx context.Context) (string, error)
	// openCodeTUIs lists the running OpenCode TUIs, which doctor checks for
	// attn's plugin.
	openCodeTUIs func() ([]opencode.TUI, error)
	// codexHooks asks the Codex at path whether it runs attn's hooks, which are
	// in its home.
	codexHooks func(ctx context.Context, path, home string) (codex.Standing, error)
	// host reaches ssh host name as to says, for attn host add, take and
	// remove.
	host func(h home.Home, name string, to target) (hostSide, error)
	// providers makes the providers built into attn (builtins.All).
	providers func(o builtins.Options) provider.Registry
	// resolve is where ssh takes dest, as ssh -G says, connecting nowhere:
	// its user and the host's name.
	resolve func(ctx context.Context, dest string) (user, hostname string, err error)
	// auth asks the harness at q whether it is signed in, by k's own check,
	// which doctor does; q.Run is its own to set.
	auth func(ctx context.Context, k harness.Kind, q harness.Asking) (harness.Auth, error)
	// runCLI runs a coding agent's own command, or a package manager's.
	runCLI func(ctx context.Context, c procutil.Cmd) ([]byte, error)
	// runShown runs argv with env added and its output shown to you, fed stdin,
	// or your terminal for nil.
	runShown func(ctx context.Context, argv []string, stdin []byte, env ...string) error
	// runEditor runs argv, your editor, in this terminal until it ends.
	runEditor func(ctx context.Context, argv []string) error
}

// defaultHookDeps builds only the minimal dependencies needed by `attn hook`,
// skipping Cobra command setup and daemon/TUI wiring on the per-tool-call path.
func defaultHookDeps() deps {
	return deps{
		sendHook: client.SendHook,
		now:      time.Now,
		stdout:   os.Stdout,
		stdin:    os.Stdin,
		getenv:   os.Getenv,
		ancestry: hookAncestry,
	}
}

func defaultDeps() deps {
	return deps{
		ensureDaemon: func(ctx context.Context, h home.Home) (daemon.Upgrade, error) {
			jobs, err := loginAgent(h)
			if err != nil {
				return daemon.Upgrade{}, err
			}
			return daemon.Ensure(ctx, h, jobs)
		},
		stopDaemon: daemon.Stop,
		restartDaemon: func(ctx context.Context, h home.Home) (daemon.Restarted, error) {
			jobs, err := loginAgent(h)
			if err != nil {
				return daemon.Restarted{}, err
			}
			return daemon.Restart(ctx, h, jobs)
		},
		newClient: client.New,
		sendHook:  client.SendHook,
		now:       time.Now,
		stdout:    os.Stdout,
		stderr:    os.Stderr,
		isTerminal: func() bool {
			return platform.IsTerminal(os.Stdin.Fd()) && platform.IsTerminal(os.Stdout.Fd())
		},
		inTerminal: func() bool { return platform.IsTerminal(os.Stdin.Fd()) },
		toTerminal: func() bool { return platform.IsTerminal(os.Stdout.Fd()) && platform.IsTerminal(os.Stderr.Fd()) },
		runTUI:     tui.Run,
		runEditor:  tui.Edit,
		self:       executable.Self,
		install: func(ctx context.Context, h home.Home, spec loginitem.Spec) (string, int, error) {
			agent, err := loginAgent(h)
			if err != nil {
				return "", 0, err
			}
			pid, err := daemon.Install(ctx, h, agent, spec)
			return agent.Label(), pid, err
		},
		uninstall: func(ctx context.Context, h home.Home) (bool, error) {
			agent, err := loginAgent(h)
			if err != nil {
				return false, err
			}
			return daemon.Uninstall(ctx, h, agent)
		},
		atLogin: func(ctx context.Context, h home.Home) (bool, error) {
			agent, err := loginAgent(h)
			if err != nil {
				return false, err
			}
			job, err := agent.Status(ctx)
			return job.Loaded, err
		},
		lingering: func(h home.Home) (bool, string) {
			if u, err := daemon.UnitOf(h); err == nil && runtime.GOOS == "linux" {
				return u.Lingering()
			}
			return true, ""
		},
		linger: func(ctx context.Context, h home.Home) error {
			u, err := daemon.UnitOf(h)
			if err != nil {
				return err
			}
			return u.Linger(ctx)
		},
		host:      newSSHSide,
		providers: builtins.All,
		resolve:   resolveSSH,
		stdin:     os.Stdin,
		getenv:    os.Getenv,
		ancestry:  hookAncestry,
		lookPath:  exec.LookPath,
		pause:     pause,
		environ:   os.Environ,
		tmux: func(h home.Home) tmuxServer {
			return tmux.New(h.Tmux(), tmux.Options{Env: os.Environ()})
		},
		where:       locate.Local,
		shells:      locate.Shells{Proc: platform.ProcInfo},
		ghosttyTab:  tui.GhosttyTab,
		rexWindow:   tui.RexWindow,
		exec:        syscall.Exec,
		chdir:       os.Chdir,
		drawOnStdin: func() error { return unix.Dup2(0, 1) },
		loginShell: func(ctx context.Context) (string, error) {
			return shellenv.Shell(ctx, procutil.Run, os.Environ(), shellenv.UserName())
		},
		openCodeTUIs: func() ([]opencode.TUI, error) {
			return opencode.FindTUIs(platform.Processes, platform.ProcArgs, platform.ProcInfo)
		},
		codexHooks: func(ctx context.Context, path, home string) (codex.Standing, error) {
			return codex.NewReader(home, nil).AskHooks(ctx, path, completing(false)(codex.ID, adapter.Kinds.Scrub(os.Environ())))
		},
		runCLI:   procutil.Run,
		runShown: runShown(os.Stdout, os.Stderr, os.Environ),
		auth: func(ctx context.Context, k harness.Kind, q harness.Asking) (harness.Auth, error) {
			q.Run = procutil.Run
			return k.SignIn.Check(ctx, q)
		},
	}
}

func pause(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// launchctl, when set at link time, replaces /bin/launchctl. Only the e2e
// tests set it, to a fake, so no test touches the real launchd.
var launchctl string

// loginAgent is what starts h's daemon at login: launchd's agent on macOS,
// systemd's user service elsewhere.
func loginAgent(h home.Home) (daemon.Agent, error) {
	if runtime.GOOS != "darwin" {
		return daemon.UnitOf(h)
	}
	def, err := home.Default()
	if err != nil {
		return nil, err
	}
	return launchd.New(h.Path, def.Path, launchd.Options{Launchctl: launchctl})
}

// keeper is what starts programs at login here, in words.
func keeper() string {
	if runtime.GOOS == "darwin" {
		return "launchd"
	}
	return "systemd"
}

// connect returns a client for the home's daemon, starting it if needed or
// replacing one that runs an older build. What it did, or why it left
// another build running, is one line on stderr.
func (d deps) connect(ctx context.Context) (home.Home, *client.Client, error) {
	h, err := home.Resolve()
	if err != nil {
		return home.Home{}, nil, err
	}
	up, err := d.ensureDaemon(ctx, h)
	if err != nil {
		return home.Home{}, nil, err
	}
	if line := upgradeLine(up); line != "" {
		fmt.Fprintln(d.stderr, "attn: "+line)
	}
	return h, d.newClient(h.Socket()), nil
}

// upgradeLine is that line; "" when there is nothing to say.
func upgradeLine(up daemon.Upgrade) string {
	old := up.Daemon
	switch up.Outcome {
	case daemon.Kept:
		return ""
	case daemon.Replaced:
		via := ""
		if up.By != "" {
			via = ", through " + up.By
		}
		return fmt.Sprintf("replaced the daemon (pid %d, attn %s) with this attn%s (pid %d)", old.PID, old.Version, via, up.PID)
	case daemon.OtherBuild:
		from := ""
		if old.Executable != nil && old.Executable.Path != "" {
			from = ", " + old.Executable.Path
		}
		return fmt.Sprintf("the daemon (pid %d) is another attn (%s%s), which this one leaves running; attn daemon restart starts this one",
			old.PID, old.Version, from)
	case daemon.NotReplaced:
		return fmt.Sprintf("left the daemon (pid %d, attn %s) running: %v", old.PID, old.Version, up.Err)
	}
	return ""
}
