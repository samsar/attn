package cmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

const maxShellTitle = 60

func newShellCmd(d deps) *cobra.Command {
	var hold bool
	cmd := &cobra.Command{
		Use:   "shell <id>",
		Short: "Open a shell in an agent's folder, in this terminal",
		Long: `Open your shell ($SHELL) in the folder of agent <id>, in this terminal: a login
shell, as a new terminal tab starts one, with this terminal's environment.
Any agent, attn started it or not, ended too, while its folder is there.
<id> is the agent's, as attn agents prints it. The board's s runs it in a
split beside the board, with --hold.`,
		Args: func(cmd *cobra.Command, args []string) error {
			if err := cobra.ExactArgs(1)(cmd, args); err != nil {
				return err
			}
			if !agentIDPattern.MatchString(args[0]) {
				return fmt.Errorf("attn shell takes an agent's id (a-…), as attn agents prints it, not %q", args[0])
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			err := shell(cmd.Context(), d, args[0])
			if err != nil && hold && d.isTerminal() {
				return holdOn(cmd.Context(), d, err)
			}
			return err
		},
	}
	cmd.Flags().BoolVar(&hold, "hold", false, "if it fails, say why and wait for Enter before exiting, for a split that closes as attn shell exits")
	return cmd
}

// holdOn prints why attn shell failed and waits for Enter, end of input or
// a signal. The board's split closes when attn shell exits, so the reason
// would flash past unread.
func holdOn(ctx context.Context, d deps, err error) error {
	fmt.Fprintf(d.stderr, "attn: %s\n\nPress Enter to close.\n", textutil.Clean(err.Error(), 0))
	read := make(chan struct{})
	go func() {
		defer close(read)
		_, _ = bufio.NewReader(d.stdin).ReadString('\n')
	}()
	select {
	case <-read:
	case <-ctx.Done():
	}
	return exitCode(exitFailure)
}

// shell replaces this process with the user's login shell in agent id's
// folder, its terminal titled after the agent.
func shell(ctx context.Context, d deps, id string) error {
	if !d.isTerminal() {
		return errors.New("attn shell opens a shell in this terminal, and this isn't one: run it in a terminal")
	}
	sh := d.getenv("SHELL")
	if !filepath.IsAbs(sh) {
		return fmt.Errorf("attn shell runs your shell, $SHELL, which isn't an absolute path (%q)", sh)
	}
	_, c, err := d.connect(ctx)
	if err != nil {
		return err
	}
	detail, err := c.Agent(ctx, id)
	if apiErr, ok := errors.AsType[*client.APIError](err); ok && apiErr.Status == http.StatusNotFound {
		return fmt.Errorf("no agent %s: attn agents lists them", id)
	}
	if err != nil {
		return err
	}
	a := detail.Agent
	if a.Remote() {
		return d.remoteShell(ctx, a)
	}
	if err := checkFolder(id, a.Cwd); err != nil {
		return err
	}
	return execShell(d, sh, a.Cwd, a.Title)
}

// remoteShell says how to open a shell in the folder of a, an agent on
// another host: ssh to an ssh: host, as config.yaml names it; why not, on
// a provider's machine that isn't running; any other host's shell is yours
// to open.
func (d deps) remoteShell(ctx context.Context, a model.Agent) error {
	h, err := home.Resolve()
	if err != nil {
		return err
	}
	how := "a shell there is yours to open"
	r, err := d.hostReach(ctx, h, a.Host)
	if asleep, ok := errors.AsType[*notRunningError](err); ok {
		how = asleep.why
	} else if err == nil && r.provider == config.StaticProvider {
		if dest, err := r.destination(); err == nil {
			how = "ssh " + dest + " opens a shell there"
		}
	}
	return fmt.Errorf("%s runs on %s, in %s: %s", a.ID, a.Host, a.Cwd, how)
}

func checkFolder(id, dir string) error {
	switch info, err := os.Stat(dir); {
	case dir == "":
		return fmt.Errorf("attn doesn't know %s's folder", id)
	case errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("%s's folder, %s, is gone", id, dir)
	case err != nil:
		return fmt.Errorf("%s's folder: %w", id, err)
	case !info.IsDir():
		return fmt.Errorf("%s's folder, %s, isn't a directory", id, dir)
	}
	return nil
}

func execShell(d deps, sh, dir, title string) error {
	if err := d.chdir(dir); err != nil {
		return fmt.Errorf("go to %s: %w", dir, err)
	}
	// Stripping every control character keeps the title from ending the
	// sequence or starting another.
	if title != "" {
		fmt.Fprintf(d.stdout, "\x1b]2;shell · %s\x07", textutil.Clean(title, maxShellTitle))
	}
	// A login shell's argv[0] begins with a dash.
	argv := []string{"-" + filepath.Base(sh)}
	if err := d.exec(sh, argv, shellEnv(d.environ(), dir)); err != nil {
		return fmt.Errorf("run %s: %w", sh, err)
	}
	return nil
}

// shellEnv sets PWD to dir, which the shell trusts for its starting folder,
// and drops OLDPWD.
func shellEnv(env []string, dir string) []string {
	env = slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		return strings.HasPrefix(kv, "PWD=") || strings.HasPrefix(kv, "OLDPWD=")
	})
	return append(env, "PWD="+dir)
}
