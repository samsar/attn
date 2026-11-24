package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

func newNewCmd(d deps) *cobra.Command {
	var (
		asJSON    bool
		host, dir string
	)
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
It needs tmux 3.5 or later (brew install tmux).

--host <name> starts it on that host instead, in attn's tmux there, in
the host's own login shell's environment (nothing of this shell's goes
along), its claude the one that shell finds: --dir names the folder
there, absolute or from ~ (that host's home).`,
		Args: func(cmd *cobra.Command, args []string) error {
			dirs, _ := splitAtDash(cmd, args)
			switch {
			case len(dirs) > 1:
				return fmt.Errorf("attn new takes one directory, then -- and Claude's arguments, not %q", dirs)
			case len(dirs) == 1 && dir != "":
				return errors.New("attn new takes its directory once: as an argument, or --dir")
			case host != "" && len(dirs) == 0 && dir == "":
				return fmt.Errorf("attn new --host %s takes --dir, the folder on %s", host, host)
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			dirs, claudeArgs := splitAtDash(cmd, args)
			if len(dirs) == 1 {
				dir = dirs[0]
			}
			if host != "" {
				return startAgentOn(cmd.Context(), d, host, dir, claudeArgs, asJSON)
			}
			return startAgent(cmd.Context(), d, cmp.Or(dir, "."), claudeArgs, asJSON)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the run, and its agent, as the API serves them")
	cmd.Flags().StringVar(&host, "host", "", "start it on this host, by its name in config.yaml")
	cmd.Flags().StringVar(&dir, "dir", "", "the folder to start it in; on a host, absolute or from ~")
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
	return started(ctx, d, c, res, err, asJSON)
}

// startAgentOn has the daemon start Claude on host in dir, a folder there,
// absolute or from ~ (the host's home), with args, in the host's own login
// shell's environment: no environment of this shell's is sent.
func startAgentOn(ctx context.Context, d deps, host, dir string, args []string, asJSON bool) error {
	_, c, err := d.connect(ctx)
	if err != nil {
		return err
	}
	if dir == "~" || strings.HasPrefix(dir, "~/") {
		held, err := c.Hosts(ctx)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(held.Hosts, func(h model.Host) bool { return h.Name == host })
		if i < 0 || held.Hosts[i].Home == "" {
			return fmt.Errorf("attn doesn't know %s's home yet: give --dir as an absolute path there", host)
		}
		dir = filepath.Join(held.Hosts[i].Home, dir[1:])
	}
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("attn new --host %s takes the folder there as an absolute path, or from ~, not %q", host, dir)
	}
	res, err := c.StartRun(ctx, model.RunRequest{Host: host, Dir: filepath.Clean(dir), Args: args}, client.NewIdempotencyKey())
	return started(ctx, d, c, res, err, asJSON)
}

// started says what the daemon started (res), or why not (err), then asks
// for a star if the daemon says it's time.
func started(ctx context.Context, d deps, c *client.Client, res model.RunResult, err error, asJSON bool) error {
	if err != nil {
		return err
	}
	if asJSON {
		return printJSON(d.stdout, res)
	}
	printStarted(d.stdout, res)
	askForStar(ctx, d, c, res)
	return nil
}

func printStarted(w io.Writer, res model.RunResult) {
	open, tmuxOf := res.Run.ID, "attn's tmux"
	if host, _, ok := strings.Cut(res.Run.ID, "/"); ok {
		tmuxOf = "attn's tmux on " + host
	}
	if a := res.Agent; a != nil {
		open = a.ID
		fmt.Fprintf(w, "%s  %s %s  %s  %s  (in %s, run %s)\n", a.ID, a.Display.Glyph, a.State, a.Detail, a.Title, tmuxOf, res.Run.ID)
	} else {
		fmt.Fprintf(w, "%s  started in %s, in %s; Claude hasn't listed it yet, so it isn't on the board yet\n", res.Run.ID, tmuxOf, res.Run.Dir)
	}
	fmt.Fprintf(w, "attn attach %s opens it here; %s gives the terminal back\n", open, tmux.DetachKey)
}
