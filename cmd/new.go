package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

func newNewCmd(d deps) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "new [dir] [-- claude args]",
		Short: "Start Claude in attn's own tmux, as an agent attn hosts",
		Long: `Start Claude in dir (this directory by default), with the arguments after --,
in attn's own tmux, as an agent attn hosts: it shows on the board within a
second or two, and runs on when you quit attn or restart the daemon; should
attn's tmux stop (your Mac restarts), attn resumes its conversation there.
attn attach <id> opens it in a terminal, and ` + tmux.DetachKey + ` gives the terminal
back. Claude gets this shell's environment, less what names this terminal,
and is the claude the daemon polls (ATTN_CLAUDE_BIN, config.yaml's
harnesses: claude: path:, or claude on its PATH).
It needs tmux 3.5 or later (brew install tmux).`,
		Args: func(cmd *cobra.Command, args []string) error {
			if dirs, _ := splitAtDash(cmd, args); len(dirs) > 1 {
				return fmt.Errorf("attn new takes one directory, then -- and Claude's arguments, not %q", dirs)
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			dirs, claudeArgs := splitAtDash(cmd, args)
			dir := "."
			if len(dirs) == 1 {
				dir = dirs[0]
			}
			return startAgent(cmd.Context(), d, dir, claudeArgs, asJSON)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the run, and its agent, as the API serves them")
	return cmd
}

func splitAtDash(cmd *cobra.Command, args []string) (before, after []string) {
	dash := cmd.ArgsLenAtDash()
	if dash < 0 {
		return args, nil
	}
	return args[:dash], args[dash:]
}

// startAgent has the daemon start Claude in dir with args, in this shell's
// environment.
func startAgent(ctx context.Context, d deps, dir string, args []string, asJSON bool) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return fmt.Errorf("find %s: %w", dir, err)
	}
	switch info, err := os.Stat(abs); {
	case err != nil:
		return fmt.Errorf("start Claude in %s: %w", dir, err)
	case !info.IsDir():
		return fmt.Errorf("start Claude in %s: it isn't a directory", dir)
	}
	_, c, err := d.connect(ctx)
	if err != nil {
		return err
	}
	res, err := c.StartRun(ctx, model.RunRequest{Dir: abs, Args: args, Env: d.environ()}, client.NewIdempotencyKey())
	if apiErr, ok := errors.AsType[*client.APIError](err); ok && apiErr.Status == http.StatusNotFound {
		// Only a daemon from another build lacks the route; attn leaves it running.
		return errors.New("this daemon is an attn from before attn new; attn daemon restart runs this one")
	}
	if err != nil {
		return err
	}
	if asJSON {
		return printJSON(d.stdout, res)
	}
	printStarted(d.stdout, res)
	return nil
}

func printStarted(w io.Writer, res model.RunResult) {
	open := res.Run.ID
	if a := res.Agent; a != nil {
		open = a.ID
		fmt.Fprintf(w, "%s  %s %s  %s  %s  (in attn's tmux, run %s)\n", a.ID, a.Display.Glyph, a.State, a.Detail, a.Title, res.Run.ID)
	} else {
		fmt.Fprintf(w, "%s  started in attn's tmux, in %s; Claude hasn't listed it yet, so it isn't on the board yet\n", res.Run.ID, res.Run.Dir)
	}
	fmt.Fprintf(w, "attn attach %s opens it here; %s gives the terminal back\n", open, tmux.DetachKey)
}
