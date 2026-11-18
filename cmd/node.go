package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/local"
	"github.com/samsar/attn/internal/runtime/tmux"
)

func newNodeCmd(d deps) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "node",
		Short: "Serve this machine's agents to attn on a Mac, over a stream",
		Long: `A node serves the agents on its machine (its Claude sessions and attn's
tmux) to attn on a Mac, whose config.yaml names the machine as a host. The
Mac reaches it over ssh, where attn host add put attn in ~/.attn, or
through the host's exec: command, either running attn node dial-stdio
here; that starts attn node serve where none runs. They act on this home:
ATTN_HOME, else ~/.attn, never one a daemon serves.`,
		Args: cobra.NoArgs,
	}
	cmd.AddCommand(newNodeServeCmd(d), newNodeDialStdioCmd(d), newNodeInstallCmd(d))
	return cmd
}

// tmuxSurvey says what the home's tmux runtime makes of the tmux it would
// run, for a node's handshake and attn node install's answer.
func tmuxSurvey(h home.Home) func(ctx context.Context) model.HostTmux {
	return func(ctx context.Context) model.HostTmux {
		return tmux.New(h.Tmux(), tmux.Options{Env: os.Environ()}).Survey(ctx)
	}
}

func newNodeServeCmd(d deps) *cobra.Command {
	return &cobra.Command{
		Use:   "serve",
		Short: "Serve this home's node on its socket until SIGTERM",
		Long: `Serve this home's node on node.sock in the home (mode 0600, no TCP port),
logging JSON lines to logs/node.log, for attn node dial-stdio to carry to
the Mac: one node a home, and never in a home a daemon serves, nor a
daemon in one it serves. It runs until SIGTERM, its tmux and agents
running on. attn node dial-stdio starts it where none runs, so you rarely
need this; curl --unix-socket node.sock http://node/node/v0/hello shows
its handshake.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			h, err := home.Resolve()
			if err != nil {
				return err
			}
			logFile, err := daemon.OpenNodeLog(h)
			if err != nil {
				return err
			}
			defer logFile.Close()
			log, err := daemon.NewLogger(logFile, d.getenv("ATTN_LOG_LEVEL"))
			if err != nil {
				return err
			}
			m, err := thisMachine(h, log)
			if err != nil {
				log.Error("node failed", "err", err)
				return err
			}
			err = daemon.ServeNode(cmd.Context(), daemon.NodeOptions{
				Home: h, Log: log, Executable: m.exe.Path, Tmux: tmuxSurvey(h),
				NewNode: func(log *slog.Logger, kept model.HostKept) node.Node {
					return m.node(log, &local.Served{LoginEnv: daemon.HostLoginEnv}, daemon.TmuxScope(h, kept))
				},
			})
			switch {
			case errors.Is(err, daemon.ErrNodeRunning):
				// Another node took the home first; the dial that started this one
				// reaches that one instead.
				log.Info("another node serves this home", "err", err)
				return exitCode(0)
			case err != nil:
				log.Error("node failed", "err", err)
				return err
			}
			return nil
		},
	}
}

func newNodeInstallCmd(d deps) *cobra.Command {
	var o daemon.NodeInstallOptions
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Make this build the home's current one (attn host add runs it)",
		Long: `Make the build this attn runs from, ~/.attn/builds/<name>/attn, the home's
current one, as attn on a Mac runs it over ssh once it has pushed the
build: bin/attn is swapped to it, the node of another build is stopped
(the next dial starts this one), builds other than this one and the one
before are pruned unless a process runs them, and node/install.json
records what attn did here beyond the home. --linger turns lingering on,
where your account may, so systemd keeps the node without a login.
It refuses a node of another attn's (one its log follows, else the one
that installed it); --take stops that node and removes its log. It
answers in JSON, and refuses on a Mac and in a daemon's home.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			h, err := home.Resolve()
			if err != nil {
				return err
			}
			if o.Executable, err = os.Executable(); err != nil {
				return fmt.Errorf("find the attn binary: %w", err)
			}
			o.Home, o.Tmux = h, tmuxSurvey(h)
			in, err := daemon.InstallNode(cmd.Context(), o)
			if err != nil {
				return err
			}
			return json.NewEncoder(d.stdout).Encode(in)
		},
	}
	cmd.Flags().StringVar(&o.Build, "build", "", "the SHA-256 of the build to make current, which this attn must be")
	cmd.Flags().StringVar(&o.Attn, "attn", "", "the id of the attn installing it")
	cmd.Flags().BoolVar(&o.Take, "take", false, "stop a node of another attn's, and remove its log")
	cmd.Flags().BoolVar(&o.Linger, "linger", false, "turn lingering on, where your account may")
	return cmd
}

func newNodeDialStdioCmd(d deps) *cobra.Command {
	return &cobra.Command{
		Use:   "dial-stdio",
		Short: "Carry this home's node over stdin and stdout, starting it if none runs",
		Long: `Connect stdin and stdout to this home's node, starting attn node serve
where none answers, then copy bytes both ways until either side closes.
Where the user's systemd manager lingers and answers, the node runs as
the transient unit attn-node.service, restarted if it fails; elsewhere it
runs detached. Either way it runs in your login shell's PATH, as a
terminal's, not the ssh session's. A Mac's attn runs it over ssh, or through a host's exec:
command (docker exec -i), and speaks /node/v0 over it. Before the stream
it writes one line, "attn dial-stdio"; nothing else goes to stdout. Why
it failed goes to stderr, with the last lines of the node's log. The node
outlives it.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			h, err := home.Resolve()
			if err != nil {
				return err
			}
			exe, err := os.Executable()
			if err != nil {
				return fmt.Errorf("find the attn binary to start the node: %w", err)
			}
			return daemon.DialStdio(cmd.Context(), daemon.DialOptions{
				Home: h, Executable: exe, Stdin: d.stdin, Stdout: d.stdout, Log: slog.New(slog.NewTextHandler(d.stderr, nil)),
			})
		},
	}
}
