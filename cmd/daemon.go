package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/loginitem"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/local"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/runtime/tmux"
	"github.com/samsar/attn/internal/version"
)

func newDaemonCmd(d deps) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "daemon",
		Short: "Run the attn daemon in the foreground",
		Long: `Run the attn daemon in the foreground, logging JSON lines to stderr. Any other
command starts it in the background when none is running, and replaces one
that runs an older build of attn, so you rarely need this. A running daemon
moves to a new build at its path by itself. Stop it with ctrl-c, or attn
daemon stop.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// The daemon's stderr is often a log file (a client's, or launchd's), so
			// even its refusals are JSON lines.
			log, err := daemon.NewLogger(d.stderr, os.Getenv("ATTN_LOG_LEVEL"))
			if err != nil {
				slog.New(slog.NewJSONHandler(d.stderr, nil)).Error("daemon failed", "err", err)
				return exitCode(exitFailure)
			}
			// launchd and systemd restart a daemon that exits non-zero, so a daemon that a restart
			// wouldn't help (another serves the home, or it refused) exits 0.
			err = d.runDaemon(cmd, log)
			_, refused := errors.AsType[*daemon.Refusal](err)
			switch {
			case errors.Is(err, daemon.ErrAlreadyRunning), refused:
				return exitCode(0)
			case err != nil:
				return exitCode(exitFailure)
			}
			return nil
		},
	}
	cmd.AddCommand(newStopCmd(d), newRestartCmd(d), newDaemonInstallCmd(d), newDaemonUninstallCmd(d), newDaemonCheckCmd())
	return cmd
}

func newStopCmd(d deps) *cobra.Command {
	return &cobra.Command{
		Use:   "stop",
		Short: "Stop the daemon",
		Long: `Stop this home's daemon gracefully, and wait for it to exit. The next attn
command starts one again. One that starts at login (attn daemon install)
stays down until then, or until the next login; attn daemon restart starts it
again.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			h, err := home.Resolve()
			if err != nil {
				return err
			}
			pid, err := d.stopDaemon(cmd.Context(), h)
			if err != nil {
				return err
			}
			if pid == 0 {
				fmt.Fprintln(d.stdout, "attn daemon: not running")
				return nil
			}
			fmt.Fprintf(d.stdout, "attn daemon: stopped (pid %d)\n", pid)
			return nil
		},
	}
}

func newRestartCmd(d deps) *cobra.Command {
	return &cobra.Command{
		Use:   "restart",
		Short: "Restart the daemon as this attn",
		Long: `Stop this home's daemon, if one runs, and start this attn's in its place.
Where attn daemon install had launchd or systemd start it, that does so
instead, running the attn it was installed with (attn daemon install changes that), even after
attn daemon stop. It refuses, stopping nothing, when attn.db is from a
newer attn than this one.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			h, err := home.Resolve()
			if err != nil {
				return err
			}
			r, err := d.restartDaemon(cmd.Context(), h)
			if err != nil {
				return err
			}
			fmt.Fprintln(d.stdout, "attn daemon: "+restartLine(r))
			return nil
		},
	}
}

// restartLine says what attn daemon restart did and, when launchd or systemd
// runs a different attn, how to make it run this one.
func restartLine(r daemon.Restarted) string {
	did, was := "started", ""
	if r.Stopped != 0 {
		did, was = "restarted", fmt.Sprintf("; it was pid %d", r.Stopped)
	}
	if r.By == "" {
		return fmt.Sprintf("%s (pid %d%s)", did, r.Daemon.PID, was)
	}
	line := fmt.Sprintf("%s %s it (pid %d%s)", r.By, did, r.Daemon.PID, was)
	if !r.This {
		line += fmt.Sprintf(", as another attn (%s); attn daemon install has %s run this one", r.Daemon.Version, r.By)
	}
	return line
}

func newDaemonInstallCmd(d deps) *cobra.Command {
	return &cobra.Command{
		Use:   "install",
		Short: "Start the daemon at login, through launchd or systemd",
		Long: `Have the system start this home's daemon at every login, and again if it
crashes: a launchd agent of yours on macOS, a systemd user service on Linux.
A daemon already running is stopped and handed over to it. It polls the
claude config.yaml names (harnesses: claude: path:), which it reads as it
starts, or else the one this shell finds on its PATH (or ATTN_CLAUDE_BIN),
and Claude's config directory (CLAUDE_CONFIG_DIR, when set). Run it again
after moving either.

On Linux, a service of yours runs while you are signed in, unless lingering is
on for you: attn setup turns it on where you come in over ssh.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			h, err := home.Resolve()
			if err != nil {
				return err
			}
			label, pid, err := startAtLogin(cmd.Context(), d, h)
			if errors.Is(err, loginitem.ErrNoSession) && keeper() == "systemd" {
				return errors.New("no systemd answers for you here, so nothing can start attn at login; any attn command starts the daemon")
			}
			if err != nil {
				return err
			}
			fmt.Fprintf(d.stdout, "attn daemon: installed %s\n%s runs the daemon (pid %d), and starts it at every login.\n", agentWords(label), keeper(), pid)
			return nil
		},
	}
}

// startAtLogin has launchd or systemd start h's daemon, now and at every login.
func startAtLogin(ctx context.Context, d deps, h home.Home) (label string, pid int, err error) {
	spec, err := agentSpec(d, h)
	if err != nil {
		return "", 0, err
	}
	return d.install(ctx, h, spec)
}

// agentWords names what starts the daemon at login, called label.
func agentWords(label string) string {
	if keeper() == "systemd" {
		return "the systemd service " + label
	}
	return "the launchd agent " + label
}

func newDaemonUninstallCmd(d deps) *cobra.Command {
	return &cobra.Command{
		Use:   "uninstall",
		Short: "Stop starting the daemon at login",
		Long: `Remove this home's launchd agent, or its systemd service, which stops the
daemon it runs. The next attn command starts the daemon itself, as before the
install.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			h, err := home.Resolve()
			if err != nil {
				return err
			}
			removed, err := d.uninstall(cmd.Context(), h)
			if err != nil {
				return err
			}
			if !removed {
				fmt.Fprintln(d.stdout, "attn daemon: it wasn't set to start at login")
				return nil
			}
			fmt.Fprintln(d.stdout, "attn daemon: it no longer starts at login, and is stopped; the next attn command starts one")
			return nil
		},
	}
}

// laterDirs are the folders under the home directory where harnesses' own
// installers put them: one installed after attn daemon install is found there.
var laterDirs = []string{".local/bin", ".opencode/bin"}

// agentSpec is what starts at login, with what the daemon needs of
// this shell: the folder of each harness attn runs that it finds, and what says
// where each keeps its things.
func agentSpec(d deps, h home.Home) (loginitem.Spec, error) {
	program, err := executable.Path()
	if err != nil {
		return loginitem.Spec{}, fmt.Errorf("find the attn binary: %w", err)
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return loginitem.Spec{}, fmt.Errorf("find the home directory: %w", err)
	}
	spec := loginitem.Spec{Program: program, Home: h.Path, Log: h.DaemonLog()}
	cfg := harnessesOf(h)
	for _, known := range config.Known {
		if !cfg.Runs(known.ID) {
			continue
		}
		if err := pin(d, &spec, cfg, known, userHome); err != nil {
			return loginitem.Spec{}, err
		}
		kind, _ := adapter.Kinds.Get(known.ID)
		for _, name := range kind.Env.Places {
			if v := d.getenv(name); v != "" && !slices.ContainsFunc(spec.Env, func(have loginitem.Var) bool { return have.Name == name }) {
				spec.Env = append(spec.Env, loginitem.Var{Name: name, Value: v})
			}
		}
	}
	for _, dir := range laterDirs {
		addDir(&spec, filepath.Join(userHome, dir))
	}
	return spec, nil
}

// addDir adds dir to the folders spec's daemon looks in, unless it is there.
func addDir(spec *loginitem.Spec, dir string) {
	if !slices.Contains(spec.Dirs, dir) {
		spec.Dirs = append(spec.Dirs, dir)
	}
}

// pin has spec's daemon find the known harness where this shell does, since
// launchd's or systemd's PATH may not; one that isn't installed is left out. The one attn
// always runs is named by its variable too, unless config.yaml names it: the
// variable there would override that at every restart.
func pin(d deps, spec *loginitem.Spec, cfg config.Harnesses, known config.Harness, userHome string) error {
	named := cfg.Set[known.ID].Path != ""
	inst := cfg.Install(known.ID, func(name string) string {
		if named && name == known.BinEnv {
			return ""
		}
		return d.getenv(name)
	}, userHome)
	bin := inst.Path
	if bin == "" {
		found, err := d.lookPath(inst.Command)
		if err != nil {
			return nil //nolint:nilerr // not installed is no failure
		}
		bin = found
	}
	bin, err := filepath.Abs(bin)
	if err != nil {
		return fmt.Errorf("find %s for the daemon to poll: %w", known.Command, err)
	}
	addDir(spec, filepath.Dir(bin))
	if known.Always && !named {
		spec.Env = append(spec.Env, loginitem.Var{Name: known.BinEnv, Value: bin})
	}
	return nil
}

// runDaemon runs the daemon until the context ends. Every failure is
// logged once, here or by daemon.Run.
func (d deps) runDaemon(cmd *cobra.Command, log *slog.Logger) error {
	h, err := home.Resolve()
	if err != nil {
		log.Error("daemon failed", "err", err)
		return err
	}
	opts, err := daemonOptions(h, log)
	if err != nil {
		log.Error("daemon failed", "err", err)
		return err
	}
	opts.Started = d.renewHooks
	err = daemon.Run(cmd.Context(), opts)
	if !errors.Is(err, daemon.ErrRenew) {
		return err
	}
	err = daemon.Renew(opts.Executable.Path, d.exec)
	log.Error("daemon failed", "err", err)
	return err
}

func daemonOptions(h home.Home, log *slog.Logger) (daemon.Options, error) {
	m, err := thisMachine(h, log)
	if err != nil {
		return daemon.Options{}, err
	}
	return daemon.Options{
		Home:            h,
		Version:         version.Version,
		Executable:      m.exe,
		Log:             log,
		NewNode:         func(log *slog.Logger) node.Node { return m.node(log, nil) },
		ClaudeConfigDir: m.cfg.Install(claude.ID, os.Getenv, m.userHome).Home,
		DefaultHarness:  m.cfg.Default,
		HostsTake:       harnessIDs(m.cfg.Here(os.Getenv, exec.LookPath)),
		HarnessesRead:   m.cfgRead,
		UserHome:        m.userHome,
	}, nil
}

// machine is what this machine's node is built from: its home, harnesses,
// user's home folder, host name and attn's own binary.
type machine struct {
	h        home.Home
	cfg      config.Harnesses
	cfgRead  bool // config.yaml gave cfg, which else is attn's defaults
	userHome string
	host     string
	exe      model.Executable
}

// thisMachine reads what this machine's node is built from.
func thisMachine(h home.Home, log *slog.Logger) (machine, error) {
	userHome, err := os.UserHomeDir()
	if err != nil {
		return machine{}, fmt.Errorf("find the home directory: %w", err)
	}
	host, err := os.Hostname()
	if err != nil {
		return machine{}, fmt.Errorf("read the host name: %w", err)
	}
	// Clients replace a daemon by the file it runs from; a daemon that can't
	// tell runs on and is never replaced.
	exe, err := executable.Self()
	if err != nil {
		log.Warn("can't identify the daemon's binary; clients won't replace it with a newer build", "err", err)
	}
	cfg, read := config.HarnessesIn(h.Config())
	return machine{h: h, cfg: cfg, cfgRead: read, userHome: userHome, host: host, exe: exe}, nil
}

// completing is what a node here, a host's or this Mac's, adds to the
// environment of each command it runs of a harness's.
func completing(onHost bool) func(id string, env []string) []string {
	return func(id string, env []string) []string {
		kind, _ := adapter.Kinds.Get(id)
		return kind.Env.Complete(env, onHost)
	}
}

// node is this machine's node, logging to log: the daemon's own, or, with
// on set, a host's as attn node serve serves it.
func (m machine) node(log *slog.Logger, on *hostNode) node.Node {
	o := local.Options{Host: m.host, Log: log, Spool: m.h.HookSpool(), Replies: m.h.QueuedReplies(), Hangups: m.h.Hangups(), Shares: adapter.Kinds.Shares, Complete: completing(on != nil)}
	t := tmux.Options{Env: os.Environ(), Exec: []string{m.exe.Path, "exec-run"}}
	var harnesses *harness.Registry
	if on == nil {
		harnesses = daemonHarnesses(m.cfg, os.Getenv, m.h, m.userHome, log)
		t.Scope = daemon.DaemonTmuxScope(m.h)
		asks := m.h.Asks()
		o.Unnamed = func(id string) bool { return (id != claude.ID || asks) && !m.cfg.Names(id) }
	} else {
		harnesses = hostHarnesses(m.cfg, os.Getenv, m.h, m.userHome, on, log)
		o.Served, t.Scope = on.served, on.tmux
	}
	o.Runtime = tmux.New(m.h.Tmux(), t)
	return local.New(harnesses, o)
}

// hostNode is what makes a node a host's: how it serves its runs, and the
// scopes its tmux server and OpenCode's shared server start in, nil where
// they start as they are.
type hostNode struct {
	served         *local.Served
	tmux, openCode *procutil.Scope
	// installed says attn put itself there.
	installed bool
}
