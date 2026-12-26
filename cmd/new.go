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
		asJSON, hooks      bool
		host, dir, harness string
	)
	cmd := &cobra.Command{
		Use:   "new [dir] [-- harness args]",
		Short: "Start Claude, OpenCode, Codex or Antigravity in attn's own tmux, as an agent attn hosts",
		Long: `Start Claude (or --harness opencode, codex or antigravity, or
config.yaml's harnesses: default:) in dir (this directory by default),
with the arguments after --, in attn's own tmux, as an agent attn hosts: it
shows on the board within a second or two, and runs on when you quit attn or
restart the daemon; should attn's tmux stop (your Mac restarts), attn resumes
its conversation there.
attn attach <id> opens it in a terminal, and ` + tmux.DetachKey + ` gives the terminal
back. The harness gets this shell's environment, less what names this
terminal, and is the one the daemon polls (ATTN_CLAUDE_BIN, config.yaml's
harnesses: claude: path:, or claude on its PATH; for OpenCode,
ATTN_OPENCODE_BIN, harnesses: opencode: path:, or opencode on its PATH; for
Codex, ATTN_CODEX_BIN, harnesses: codex: path:, or codex on its PATH; for
Antigravity, ATTN_AGY_BIN, harnesses: antigravity: path:, or agy on its PATH).
It needs tmux 3.5 or later (brew install tmux).

OpenCode starts on a session attn names, its tabs off, its shared server
started first; it needs harnesses: opencode: enabled: true and attn's
plugin in OpenCode (attn install hooks). attn chooses the session and the
folder: OpenCode takes --auto and, to give a prompt, --prompt, and
nothing else.

Codex starts with --no-daemon, so that its session runs in its own process,
and doesn't ask about an update first; it needs harnesses: codex: enabled:
true. It takes a prompt and its own options but for those that choose the
session, the folder or a server, and any attn doesn't know. Where Codex asks
something before it opens (whether to trust the folder), its card says so.

Antigravity starts with --no-server, so that its session runs in its own
process; it needs harnesses: antigravity: enabled: true. It takes a prompt
with -i and its own options but for those that choose the session, a server,
its log or its home, and any attn doesn't know. Where it asks whether to
trust the folder, its card says turn done: open it to answer.

--host <name> starts it on that host instead, in attn's tmux there, in
the host's own login shell's environment (nothing of this shell's goes
along), its claude, opencode, codex or agy the one that shell finds: --dir
names the folder there, absolute or from ~ (that host's home). OpenCode there
needs attn's plugin in it: where it isn't, a terminal asks to put it in
(--hooks answers yes), and attn host remove takes it out. Codex there
starts without attn's hooks too, its card then slower to change: where they
aren't in it, a terminal asks to put them in first (--hooks answers yes),
and Codex asks you to trust them as the agent opens.`,
		Args: func(cmd *cobra.Command, args []string) error {
			dirs, _ := splitAtDash(cmd, args)
			switch {
			case len(dirs) > 1:
				return fmt.Errorf("attn new takes one directory, then -- and its harness's arguments, not %q", dirs)
			case len(dirs) == 1 && dir != "":
				return errors.New("attn new takes its directory once: as an argument, or --dir")
			case hooks && host == "":
				return errors.New("--hooks puts attn's hooks in on a host (--host): on this Mac, attn install hooks does")
			case host != "" && len(dirs) == 0 && dir == "":
				return fmt.Errorf("attn new --host %s takes --dir, the folder on %s", host, host)
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			dirs, harnessArgs := splitAtDash(cmd, args)
			if len(dirs) == 1 {
				dir = dirs[0]
			}
			if host != "" {
				return startAgentOn(cmd.Context(), d, model.RunRequest{Host: host, Harness: harness, Dir: dir, Hooks: hooks, Args: harnessArgs}, asJSON)
			}
			return startAgent(cmd.Context(), d, model.RunRequest{Harness: harness, Dir: cmp.Or(dir, "."), Args: harnessArgs}, asJSON)
		},
	}
	cmd.Flags().StringVar(&harness, "harness", "", "the harness to start, by its id (claude, opencode, codex, antigravity); config.yaml's default when absent")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the run, and its agent, as the API serves them")
	cmd.Flags().StringVar(&host, "host", "", "start it on this host, by its name in config.yaml")
	cmd.Flags().BoolVar(&hooks, "hooks", false, "on a host, first put attn's hooks in the harness there, where they aren't, without asking")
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

// startAgent has the daemon start req's harness in its folder with its
// arguments, in this shell's environment.
func startAgent(ctx context.Context, d deps, req model.RunRequest, asJSON bool) error {
	dir := req.Dir
	abs, err := filepath.Abs(dir)
	if err != nil {
		return fmt.Errorf("find %s: %w", dir, err)
	}
	switch info, err := os.Stat(abs); {
	case err != nil:
		return fmt.Errorf("start an agent in %s: %w", dir, err)
	case !info.IsDir():
		return fmt.Errorf("start an agent in %s: it isn't a directory", dir)
	}
	_, c, err := d.connect(ctx)
	if err != nil {
		return err
	}
	req.Dir, req.Env = abs, d.environ()
	res, err := c.StartRun(ctx, req, client.NewIdempotencyKey())
	if apiErr, ok := errors.AsType[*client.APIError](err); ok && apiErr.Status == http.StatusNotFound {
		// Only a daemon from another build lacks the route; attn leaves it running.
		return errors.New("this daemon is an attn from before attn new; attn daemon restart runs this one")
	}
	return started(ctx, d, c, res, err, asJSON)
}

// startAgentOn has the daemon start req's harness on its host in its
// folder there, absolute or from ~ (the host's home), with its arguments,
// in the host's own login shell's environment: no environment of this
// shell's is sent. A harness that lacks attn's hooks gets them where you say
// so, in a terminal: before the start where it can go without them, and isn't
// about to be refused for want of a sign-in, else once that is refused.
func startAgentOn(ctx context.Context, d deps, req model.RunRequest, asJSON bool) error {
	host, dir := req.Host, req.Dir
	_, c, err := d.connect(ctx)
	if err != nil {
		return err
	}
	harness, err := harnessToStart(ctx, c, req.Harness)
	if err != nil {
		return err
	}
	fromHome := dir == "~" || strings.HasPrefix(dir, "~/")
	first := model.HarnessFactsOf(harness).OffersHooks() && !req.Hooks
	var there model.Host
	if fromHome || first {
		if there, err = hostHeld(ctx, c, host); err != nil {
			return err
		}
	}
	if fromHome {
		if there.Home == "" {
			return fmt.Errorf("attn doesn't know %s's home yet: give --dir as an absolute path there", host)
		}
		dir = filepath.Join(there.Home, dir[1:])
	}
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("attn new --host %s takes the folder there as an absolute path, or from ~, not %q", host, dir)
	}
	req.Dir = filepath.Clean(dir)
	asks := d.isTerminal() && !asJSON
	hh, runs := there.Harness(harness)
	lacks := runs && first && hh.LacksHooks()
	if lacks && !hh.NoModel() {
		req.Hooks, err = d.hooksFirst(ctx, host, harness, asks)
		if err != nil {
			return err
		}
	}
	res, err := c.StartRun(ctx, req, client.NewIdempotencyKey())
	if apiErr, ok := errors.AsType[*client.APIError](err); ok && apiErr.Problem.Type == model.ProblemNoHooks && asks {
		facts := model.HarnessFactsOf(harness)
		question := fmt.Sprintf("%s: put attn's %s in %s there, so its agents reach the board? attn host remove takes %s out",
			host, facts.HooksWord(), model.HarnessWord(harness), facts.Agree("it", "them"))
		if err := d.confirm(question, false, ""); err != nil {
			return err
		}
		req.Hooks = true
		res, err = c.StartRun(ctx, req, client.NewIdempotencyKey())
	}
	if err == nil && lacks && hh.NoModel() {
		d.tellNoHooks(host, harness) // it was signed in there since it said it wasn't
	}
	return started(ctx, d, c, res, err, asJSON)
}

// harnessToStart is the harness a start asks for, asked being its id, else the
// one the daemon starts by default.
func harnessToStart(ctx context.Context, c *client.Client, asked string) (string, error) {
	if asked != "" {
		return asked, nil
	}
	st, err := c.Status(ctx)
	if err != nil {
		return "", err
	}
	if i := slices.IndexFunc(st.Harnesses, func(hs model.HarnessStatus) bool { return hs.Default }); i >= 0 {
		return st.Harnesses[i].ID, nil
	}
	return model.HarnessClaude, nil
}

// hostHeld is the host by that name as the daemon holds it, zero where it holds
// none.
func hostHeld(ctx context.Context, c *client.Client, name string) (model.Host, error) {
	held, err := c.Hosts(ctx)
	if err != nil {
		return model.Host{}, err
	}
	i := slices.IndexFunc(held.Hosts, func(h model.Host) bool { return h.Name == name })
	if i < 0 {
		return model.Host{}, nil
	}
	return held.Hosts[i], nil
}

// hooksFirst reports whether to put attn's hooks in harness on host before an
// agent starts there, which it can without them: what you say where attn asks,
// else no, saying how they go in.
func (d deps) hooksFirst(ctx context.Context, host, harness string, asks bool) (bool, error) {
	if !asks {
		d.tellNoHooks(host, harness)
		return false, nil
	}
	facts, goes := model.HarnessFactsOf(harness), "attn host remove takes it out"
	if facts.HooksTrusted {
		goes = "It asks you to trust them as it opens, and attn host remove takes them out"
	}
	err := d.confirm(fmt.Sprintf("%s: put attn's %s in %s there first, so each turn reaches the board at once? %s",
		host, facts.HooksWord(), model.HarnessWord(harness), goes), false, "")
	if errors.Is(err, errDeclined) {
		return false, ctx.Err()
	}
	return err == nil, err
}

// tellNoHooks says that harness's agent on host starts without attn's hooks, and
// how they go in.
func (d deps) tellNoHooks(host, harness string) {
	facts := model.HarnessFactsOf(harness)
	fmt.Fprintf(d.stderr, "attn: %s on %s has %s, so its card is slower to change; --hooks puts %s in\n",
		model.HarnessWord(harness), host, facts.Agree("no plugin of attn's", "none of attn's hooks"), facts.Agree("it", "them"))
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
		h := model.HarnessWordsOf(res.Harness)
		fmt.Fprintf(w, "%s  started in %s, in %s; %s %s, so it isn't on the board yet\n", res.Run.ID, tmuxOf, res.Run.Dir, h.Word, h.Unseen)
	}
	if r := res.Replaces; r != nil {
		name := model.HarnessWord(res.Harness)
		fmt.Fprintf(w, "%s %s replaced its server, %s: every %s session's server restarted\n", name, r.To, r.From, name)
	}
	fmt.Fprintf(w, "attn attach %s opens it here; %s gives the terminal back\n", open, tmux.DetachKey)
}
