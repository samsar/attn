package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/hostinstall"
	"github.com/samsar/attn/internal/node/local"
	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/runtime/tmux"
)

func newNodeCmd(d deps) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "node",
		Short: "Serve this machine's agents to attn on a Mac, over a stream",
		Long: `A node serves the agents on its machine (the sessions of Claude, and of
OpenCode, Codex and Antigravity where the Mac takes them, and attn's tmux)
to attn on a Mac, whose config.yaml names the machine as a host. The Mac
reaches it over ssh, where attn host add put attn in ~/.attn, or through the
host's exec: command, either running attn node dial-stdio here; that starts
attn node serve where none runs. They act on this home: ATTN_HOME, else
~/.attn, never one a daemon serves.`,
		Args: cobra.NoArgs,
	}
	cmd.AddCommand(newNodeServeCmd(d), newNodeDialStdioCmd(d), newNodeInstallCmd(d), newNodeHooksCmd(d), newNodeDoctorCmd(d), newNodeSignInCmd(d))
	return cmd
}

// tmuxSurvey says what the home's tmux runtime makes of the tmux it would
// run, for a node's handshake.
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
					return m.node(log, &hostNode{
						served: &local.Served{LoginEnv: daemon.HostLoginEnv, PutHooks: daemon.StartHooks(h)},
						tmux:   daemon.TmuxScope(h, kept), openCode: daemon.OpenCodeScope(h, kept), installed: daemon.Installed(h),
					})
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
			if o.Executable, err = executable.Path(); err != nil {
				return fmt.Errorf("find the attn binary: %w", err)
			}
			o.Home = h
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
			exe, err := executable.Path()
			if err != nil {
				return fmt.Errorf("find the attn binary to start the node: %w", err)
			}
			return daemon.DialStdio(cmd.Context(), daemon.DialOptions{
				Home: h, Executable: exe, Stdin: d.stdin, Stdout: d.stdout, Log: slog.New(slog.NewTextHandler(d.stderr, nil)),
			})
		},
	}
}

func newNodeHooksCmd(d deps) *cobra.Command {
	var claudeAlone bool
	var with []string
	cmd := &cobra.Command{
		Use:   "hooks",
		Short: "Put attn's hooks in the harnesses here, or take them out (attn host add and remove run it)",
		Long: `Put attn's hooks in the settings of the Claude your login shell runs here
(settings.json, in its CLAUDE_CONFIG_DIR or ~/.claude), and attn's plugin
in the OpenCode it runs, where it runs one (plugins/attn in OpenCode's
config folder), or take them out, as attn on a Mac runs it over ssh when
you say yes to attn host add, and again at attn host remove. Each hook,
and the plugin, runs this home's bin/attn by its absolute path. Claude's
file is backed up into the home first and replaced whole, only if Claude
hasn't rewritten it meanwhile; every other key and hook stays as it was.
Hooks of attn's there already that attn didn't put there are left alone,
as someone else's, as is a plugins/attn with files attn didn't write, and
uninstall takes out only what attn put there. node/install.json records
which. --with does the same for another harness attn knows (codex: attn's
hooks in its hooks.json, after the others there), whose part of the answer
is under its id; uninstall passes over one attn here doesn't know. It
answers in JSON, and refuses on a Mac and in a daemon's home.`,
		Args: cobra.NoArgs,
	}
	cmd.PersistentFlags().BoolVar(&claudeAlone, "claude", false, "Claude's hooks alone, and any that --with names, not OpenCode's plugin")
	cmd.PersistentFlags().StringArrayVar(&with, "with", nil, "another harness's hooks too, by its `id`")
	for _, c := range []struct {
		use, short string
		do         func(context.Context, daemon.HooksOptions) (hostinstall.HookedAll, error)
	}{
		{"install", "Put attn's hooks in Claude's settings here, its plugin in OpenCode, and what --with names", daemon.InstallHooks},
		{"uninstall", "Take what attn put in Claude's settings, OpenCode and what --with names here out", daemon.UninstallHooks},
		{"status", "Say how attn's hooks stand here, changing nothing", daemon.LookAtHooks},
	} {
		cmd.AddCommand(&cobra.Command{
			Use:   c.use,
			Short: c.short,
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				h, err := home.Resolve()
				if err != nil {
					return err
				}
				o := daemon.HooksOptions{Home: h, LoginEnv: daemon.HostLoginEnv}
				switch {
				case claudeAlone:
					o.Harnesses = append([]string{claude.ID}, with...)
				case len(with) > 0:
					o.Harnesses = slices.Concat(hostinstall.OwnFields, with)
				}
				hooked, err := c.do(cmd.Context(), o)
				if err != nil {
					return err
				}
				return json.NewEncoder(d.stdout).Encode(hooked)
			},
		})
	}
	return cmd
}

// signedInWait bounds telling the node a sign-in ended.
const signedInWait = 2 * time.Second

func newNodeSignInCmd(d deps) *cobra.Command {
	var ifNeeded bool
	cmd := &cobra.Command{
		Use:   "sign-in <" + strings.Join(adapter.Kinds.SignIns().IDs(), "|") + ">",
		Short: "Sign a harness in here, or connect an account in OpenCode, in this terminal (attn host signin runs it over ssh -t)",
		Long: `Run a harness's own sign-in here, in this terminal: claude auth login,
codex login --device-auth, agy login --no-browser, or opencode auth login,
which connects an account in OpenCode. It is the one your login shell finds,
which the node starts agents with, in that shell's environment. Codex ends
the sign-in it has as it begins another, and Antigravity may, so where
either is signed in, or attn can't tell, attn asks first. --if-needed
begins none, and asks nothing, where the harness says it is signed in, or
needs no sign-in, and exits with status 5. Once it exits, the node asks the
harness again whether it is signed in, or which accounts it has connected,
so the Mac sees it at once. attn host signin runs it over ssh -t. attn never
reads or copies a credential.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			k, ok := adapter.Kinds.SignIns().Get(args[0])
			if !ok {
				return fmt.Errorf("attn node sign-in takes %s, not %q", anyOf(adapter.Kinds.SignIns().IDs()), args[0])
			}
			if runtime.GOOS == "darwin" {
				return fmt.Errorf("on a Mac, %s signs %s in", model.HarnessFactsOf(k.ID).SignIn, model.HarnessWord(k.ID))
			}
			h, err := home.Resolve()
			if err != nil {
				return err
			}
			return signInHere(cmd.Context(), d, h, k, ifNeeded)
		},
	}
	cmd.Flags().BoolVar(&ifNeeded, ifNeededFlag, false, "begin no sign-in where the harness says it is signed in, or needs none")
	return cmd
}

// ifNeededFlag has a sign-in begin only where the harness doesn't say that it
// needs none, for one that is a step on the way to something else.
const ifNeededFlag = "if-needed"

// anyOf lists ids as what one of may be given: claude or opencode.
func anyOf(ids []string) string {
	last := len(ids) - 1
	if last < 1 {
		return strings.Join(ids, "")
	}
	return strings.Join(ids[:last], ", ") + " or " + ids[last]
}

// signInHere runs k's own sign-in in this terminal, or, with ifNeeded, only where
// k doesn't say that it needs none, then has h's node ask k again, however it
// ended, and exits as it did.
func signInHere(ctx context.Context, d deps, h home.Home, k harness.Kind, ifNeeded bool) error {
	code, err := runSignIn(ctx, d, h, k, ifNeeded)
	if err != nil {
		return err
	}
	tellSignedIn(ctx, d, h, code)
	if code != 0 {
		return exitCode(code)
	}
	return nil
}

// tellSignedIn tells h's node that a sign-in ended with code, and you where
// it can't; not of one left or failed, which changed nothing the node would
// be late to see, and whose last line says why.
func tellSignedIn(ctx context.Context, d deps, h home.Home, code int) {
	told, cancel := context.WithTimeout(context.WithoutCancel(ctx), signedInWait)
	defer cancel()
	if err := wire.SignedIn(told, h.NodeSocket()); err != nil && code == 0 {
		fmt.Fprintf(d.stderr, "attn: the node here sees the sign-in within 10 minutes: %v\n", err)
	}
}

// runSignIn runs the k on the login PATH to sign in, in this terminal and the
// environment k's own part gives it of the login shell's, and returns its exit
// code; you are asked first where that would end a sign-in it may have, and, with
// ifNeeded, told instead where k says it needs none. A ctrl+c reaches the harness,
// which ends its sign-in; attn waits for it.
func runSignIn(ctx context.Context, d deps, h home.Home, k harness.Kind, ifNeeded bool) (int, error) {
	env, err := daemon.HostLoginEnv(ctx)
	if err != nil {
		return 0, err
	}
	known, _ := config.HarnessOf(k.ID)
	found := tmux.OnPath(lookupEnvIn(env, "PATH"), known.Command)
	if len(found) == 0 {
		return 0, fmt.Errorf("%s isn't on the login PATH here: %s", known.Command, model.InstallWords(k.ID))
	}
	if k.SignIn.Cant != nil {
		if why := k.SignIn.Cant(env); why != "" {
			return 0, errors.New(why)
		}
	}
	if ends := model.HarnessFactsOf(k.ID).SignInEnds; k.SignIn.Check != nil && (ends || ifNeeded) {
		auth, err := k.SignIn.Check(ctx, harness.Asking{Run: procutil.Run, Path: found[0], Env: k.Env.Complete(env, true), Dir: h.Path})
		switch {
		case ifNeeded && err == nil && auth.SignedIn:
			fmt.Fprintln(d.stdout, standsWords(k.ID, auth)+".")
			return exitNotNeeded, nil
		case ends && !signsInAgain(ctx, d, k.ID, auth, err):
			fmt.Fprintln(d.stdout, "Nothing changed.")
			return exitUnchanged, nil
		}
	}
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	defer signal.Stop(interrupts)
	env = k.SignInEnv(ctx, harness.Asking{Run: procutil.Run, Path: found[0], Env: env, Dir: h.Path})
	if ctx.Err() != nil {
		return exitInterrupted, nil // left while k was asked what its sign-in needs
	}
	login := exec.Command(found[0], k.SignIn.Args...) //nolint:noctx,gosec // it ends as you do, not with ctx; G204: the harness on the login PATH
	login.Env, login.Stdin, login.Stdout, login.Stderr = env, d.stdin, d.stdout, d.stderr
	err = login.Run()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return max(exit.ExitCode(), 1), nil
	}
	if err != nil {
		return 0, fmt.Errorf("run %s %s: %w", found[0], strings.Join(k.SignIn.Args, " "), err)
	}
	return 0, nil
}

// standsWords says that harness id, signed in as auth says, needs no sign-in here.
func standsWords(id string, auth harness.Auth) string {
	if auth.Method == harness.NoNeed {
		return model.HarnessWord(id) + " uses another provider here, and needs no sign-in"
	}
	return model.HarnessWord(id) + " is " + signedInWords(auth) + " here"
}

// signsInAgain reports whether to go on with a sign-in of harness id that ends the
// one it has, or may: where id says it is signed in (auth), or needs no sign-in, or
// doesn't say (err), only once you say so.
func signsInAgain(ctx context.Context, d deps, id string, auth harness.Auth, err error) bool {
	const ends = " as it begins, even if you then leave it. Go on?"
	question, verb := "", "ends"
	if model.HarnessFactsOf(id).SignInMayEnd {
		verb = "may end"
	}
	switch {
	case ctx.Err() != nil:
		return false
	case err != nil:
		question = fmt.Sprintf("attn can't tell whether %s is signed in here (%s), and a new sign-in %s any it has", model.HarnessWord(id), harness.WhyUnknown(err), verb) + ends
	case !auth.SignedIn:
		return true
	case auth.Method == harness.NoNeed:
		question = standsWords(id, auth) + ". Sign in all the same?"
	default:
		question = standsWords(id, auth) + ", and a new sign-in " + verb + " that one" + ends
	}
	fmt.Fprint(d.stdout, question+" [y/N] ")
	answer := make(chan string, 1)
	go func() {
		said, err := bufio.NewReader(d.stdin).ReadString('\n')
		if err != nil {
			said = "" // no answer is a no
		}
		answer <- strings.ToLower(strings.TrimSpace(said))
	}()
	select {
	case said := <-answer:
		return said == "y" || said == "yes"
	case <-ctx.Done():
		fmt.Fprintln(d.stdout)
		return false
	}
}
