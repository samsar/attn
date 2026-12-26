package cmd

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/launchd"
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
command starts it in the background when none is running, and replaces
one that runs an older build of attn, so you rarely need this. Stop it
with ctrl-c, or attn daemon stop.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// The daemon's stderr is often a log file (a client's or launchd's), so
			// even its refusals are JSON lines.
			log, err := daemon.NewLogger(d.stderr, os.Getenv("ATTN_LOG_LEVEL"))
			if err != nil {
				slog.New(slog.NewJSONHandler(d.stderr, nil)).Error("daemon failed", "err", err)
				return exitCode(exitFailure)
			}
			// launchd restarts a daemon that exits non-zero, so a daemon that a restart
			// wouldn't help (another serves the home, or it refused) exits 0.
			err = runDaemon(cmd, log)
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
	cmd.AddCommand(newStopCmd(d), newRestartCmd(d), newDaemonInstallCmd(d), newDaemonUninstallCmd(d))
	return cmd
}

func newStopCmd(d deps) *cobra.Command {
	return &cobra.Command{
		Use:   "stop",
		Short: "Stop the daemon",
		Long: `Stop this home's daemon gracefully, and wait for it to exit. The next attn
command starts one again. Under launchd, the daemon stays down until then,
or until the next login; attn daemon restart has launchd start it again.`,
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
With the launchd agent installed, launchd starts it instead, running the
attn it was installed with (attn daemon install changes that), even after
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

// restartLine says what attn daemon restart did and, when launchd runs a
// different attn, how to make it run this one.
func restartLine(r daemon.Restarted) string {
	did, was := "started", ""
	if r.Stopped != 0 {
		did, was = "restarted", fmt.Sprintf("; it was pid %d", r.Stopped)
	}
	if !r.Launchd {
		return fmt.Sprintf("%s (pid %d%s)", did, r.Daemon.PID, was)
	}
	line := fmt.Sprintf("launchd %s it (pid %d%s)", did, r.Daemon.PID, was)
	if !r.This {
		line += fmt.Sprintf(", as another attn (%s); attn daemon install has launchd run this one", r.Daemon.Version)
	}
	return line
}

func newDaemonInstallCmd(d deps) *cobra.Command {
	return &cobra.Command{
		Use:   "install",
		Short: "Run the daemon under launchd, which starts it at login",
		Long: `Install a per-user launchd agent for this home's daemon: launchd starts it
at every login, and again if it crashes. A daemon already running is
stopped and handed over to launchd. The agent polls the claude config.yaml
names (harnesses: claude: path:), which it reads as it starts, or else the
one this shell finds on its PATH (or ATTN_CLAUDE_BIN), and Claude's config
directory (CLAUDE_CONFIG_DIR, when set). Run it again after moving either.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if runtime.GOOS != "darwin" {
				return errors.New("attn daemon install sets up a macOS launchd agent; elsewhere, any attn command starts the daemon")
			}
			h, err := home.Resolve()
			if err != nil {
				return err
			}
			spec, err := agentSpec(h)
			if err != nil {
				return err
			}
			label, pid, err := d.install(cmd.Context(), h, spec)
			if err != nil {
				return err
			}
			fmt.Fprintf(d.stdout, "attn daemon: installed the launchd agent %s\nlaunchd runs the daemon (pid %d), and starts it at every login.\n", label, pid)
			return nil
		},
	}
}

func newDaemonUninstallCmd(d deps) *cobra.Command {
	return &cobra.Command{
		Use:   "uninstall",
		Short: "Stop running the daemon under launchd",
		Long: `Remove this home's launchd agent, which stops the daemon it runs. The next
attn command starts the daemon itself, as before the install.`,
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
				fmt.Fprintln(d.stdout, "attn daemon: no launchd agent was installed")
				return nil
			}
			fmt.Fprintln(d.stdout, "attn daemon: removed the launchd agent and stopped its daemon; the next attn command starts one")
			return nil
		},
	}
}

// agentSpec is what the launchd agent runs, with what the daemon needs of
// this shell: the harness attn always runs, and what says where each it runs
// keeps its things.
func agentSpec(h home.Home) (launchd.Spec, error) {
	program, err := os.Executable()
	if err != nil {
		return launchd.Spec{}, fmt.Errorf("find the attn binary: %w", err)
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return launchd.Spec{}, fmt.Errorf("find the home directory: %w", err)
	}
	spec := launchd.Spec{Program: program, Home: h.Path, Log: h.DaemonLog()}
	cfg := harnessesOf(h)
	for _, known := range config.Known {
		if !cfg.Runs(known.ID) {
			continue
		}
		if known.Always {
			if err := pin(&spec, cfg, known, userHome); err != nil {
				return launchd.Spec{}, err
			}
		}
		kind, _ := adapter.Kinds.Get(known.ID)
		for _, name := range kind.Env.Places {
			if v := os.Getenv(name); v != "" && !slices.ContainsFunc(spec.Env, func(have launchd.Var) bool { return have.Name == name }) {
				spec.Env = append(spec.Env, launchd.Var{Name: name, Value: v})
			}
		}
	}
	return spec, nil
}

// pin has spec's daemon run the known harness this shell finds, since
// launchd's PATH wouldn't find it. One config.yaml names is left to it: the
// harness's variable in the plist would override it at every restart.
func pin(spec *launchd.Spec, cfg config.Harnesses, known config.Harness, userHome string) error {
	named := cfg.Set[known.ID].Path != ""
	inst := cfg.Install(known.ID, func(name string) string {
		if named && name == known.BinEnv {
			return ""
		}
		return os.Getenv(name)
	}, userHome)
	bin := inst.Path
	if bin == "" {
		found, err := exec.LookPath(inst.Command)
		if err != nil {
			return fmt.Errorf("find %s for the daemon to poll (set %s to its path): %w", known.Command, known.BinEnv, err)
		}
		bin = found
	}
	bin, err := filepath.Abs(bin)
	if err != nil {
		return fmt.Errorf("find %s for the daemon to poll: %w", known.Command, err)
	}
	spec.Harness = bin
	if !named {
		spec.Env = append(spec.Env, launchd.Var{Name: known.BinEnv, Value: bin})
	}
	return nil
}

// runDaemon runs the daemon until the context ends. Every failure is
// logged once, here or by daemon.Run.
func runDaemon(cmd *cobra.Command, log *slog.Logger) error {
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
	return daemon.Run(cmd.Context(), opts)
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
		DefaultHarness:  m.cfg.TheDefault(),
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
