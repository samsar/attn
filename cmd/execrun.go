package cmd

import (
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// newExecRunCmd is what a pane of attn's tmux runs to become its run. The
// run's values arrive in a file, never on tmux's command line. A run that
// replaces a harness's process first waits for its shutdown.
func newExecRunCmd(d deps) *cobra.Command {
	return &cobra.Command{
		Use:   "exec-run <file>",
		Short: "Become a run attn's tmux hosts, from the file attn wrote for it; attn's tmux runs it",
		Long: `Read the run's file attn wrote as it started a run in its tmux (attn new),
remove it, and replace this process with the run: its harness, in its
folder, with its environment. Each pane of attn's tmux runs it as it starts.`,
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			return tmux.ExecRun(args[0], shutdownOf, os.Stderr, d.exec)
		},
	}
}

// shutdownOf is how a run attn's tmux hosts ends, by its harness: OpenCode's
// teardown and log flush, or Claude's SessionEnd hooks' budget.
func shutdownOf(harness string, env []string) (string, time.Duration) {
	if harness == opencode.ID {
		return "OpenCode", opencode.EndWait
	}
	return "Claude", claude.ShutdownWait(env)
}
