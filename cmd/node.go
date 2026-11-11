package cmd

import (
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/home"
)

func newNodeCmd(d deps) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "node",
		Short: "Serve this machine's agents to attn on a Mac, over a stream",
		Long: `A node serves the agents on its machine (its Claude sessions and attn's
tmux) to attn on a Mac, whose config.yaml names the machine as a host. The
Mac reaches it through the host's exec: command, which runs attn node
dial-stdio here; that starts attn node serve where none runs. Both act on
this home: ATTN_HOME, else ~/.attn, never one a daemon serves.`,
		Args: cobra.NoArgs,
	}
	cmd.AddCommand(newNodeServeCmd(d), newNodeDialStdioCmd(d))
	return cmd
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
			opts, err := daemonOptions(h, log)
			if err != nil {
				log.Error("node failed", "err", err)
				return err
			}
			err = daemon.ServeNode(cmd.Context(), daemon.NodeOptions{Home: h, Log: log, NewNode: opts.NewNode, Executable: opts.Executable.Path})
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

func newNodeDialStdioCmd(d deps) *cobra.Command {
	return &cobra.Command{
		Use:   "dial-stdio",
		Short: "Carry this home's node over stdin and stdout, starting it if none runs",
		Long: `Connect stdin and stdout to this home's node, starting attn node serve,
detached, where none answers, then copy bytes both ways until either side
closes. A Mac's attn runs it through a host's exec: command (docker exec
-i, ssh) and speaks /node/v0 over it. Nothing else goes to stdout; why it
failed goes to stderr, with the last lines of the node's log. The node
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
