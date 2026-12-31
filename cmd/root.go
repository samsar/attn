// Package cmd is the attn command line: the board with no arguments, the
// daemon, and the CLI commands. Every data path goes through the API
// client; only `attn daemon` runs the daemon itself.
package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/setup"
	"github.com/samsar/attn/internal/ui/tui"
	"github.com/samsar/attn/internal/version"
)

const (
	exitFailure = 1
	exitUsage   = 2
	// exitDegraded: the command printed what was asked, but attn can't trust
	// it (the poll is failing, or agents are unknown), or part couldn't be
	// read.
	exitDegraded = 3
	// exitUnchanged: asked whether a sign-in should replace the one there may
	// be, you didn't say yes, so none began.
	exitUnchanged = model.SignInUnchanged
	// exitNotNeeded: a sign-in asked for only if one is needed wasn't.
	exitNotNeeded   = model.SignInNotNeeded
	exitInterrupted = 130 // 128+SIGINT, what a shell reports for ctrl-c
)

// exitCode is an error that has already been reported: the command exits
// with the code and prints nothing more.
type exitCode int

func (c exitCode) Error() string { return "exit status " + strconv.Itoa(int(c)) }

// usageError is a mistake in how the command was called that cobra can't
// check itself, such as a malformed flag value.
type usageError struct{ err error }

func (e usageError) Error() string { return e.err.Error() }
func (e usageError) Unwrap() error { return e.err }

func Execute(ctx context.Context, args []string) int {
	if len(args) > 0 && args[0] == "hook" {
		_ = handHook(ctx, defaultHookDeps(), args[1:])
		return 0
	}
	d := defaultDeps()
	return run(ctx, newRootCmd(d), args, d.stdout, d.stderr)
}

// run runs root with args. A failure prints once as "attn: <message>" and
// exits 1, or 2 for a usage error. An interrupted run prints nothing,
// unless it left the terminal for the user to fix.
func run(ctx context.Context, root *cobra.Command, args []string, stdout, stderr io.Writer) int {
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)

	// Cobra rejects bad commands, flags and arguments before calling RunE, so
	// an error from a run that never reached one is a usage error.
	started := false
	markStarted(root, &started)

	cmd, err := root.ExecuteContextC(ctx)
	if err == nil {
		return 0
	}
	if code, ok := errors.AsType[exitCode](err); ok {
		return int(code)
	}
	if ctx.Err() != nil && !errors.Is(err, tui.ErrRestore) {
		return exitInterrupted
	}
	fmt.Fprintf(stderr, "attn: %v\n", err)
	if _, ok := errors.AsType[usageError](err); ok || !started {
		fmt.Fprintf(stderr, "Run '%s --help' for usage.\n", cmd.CommandPath())
		return exitUsage
	}
	return exitFailure
}

func markStarted(root *cobra.Command, started *bool) {
	if runE := root.RunE; runE != nil {
		root.RunE = func(cmd *cobra.Command, args []string) error {
			*started = true
			return runE(cmd, args)
		}
	}
	for _, sub := range root.Commands() {
		markStarted(sub, started)
	}
}

func newRootCmd(d deps) *cobra.Command {
	var (
		snapshot, snapshotAgent, snapshotTab string
		snapshotArchived                     bool
		at                                   tui.Place
	)
	root := &cobra.Command{
		Use:   "attn",
		Short: "A control plane for your coding agents",
		Long: `attn shows every coding agent you run on one board: which need you, and for
how long. With no arguments it opens the board, starting the attn daemon if
none is running. attn setup connects it to your coding agents, and attn docs
says how the rest works.`,
		Version:       fmt.Sprintf("%s (commit %s, built %s)", version.Version, version.Commit, version.Date),
		Args:          cobra.NoArgs,
		SilenceErrors: true, // run prints the error, so it appears once
		SilenceUsage:  true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if snapshot != "" {
				return printSnapshot(cmd.Context(), d, snapshot, snapshotAgent, snapshotTab, snapshotArchived)
			}
			return openBoard(cmd.Context(), d, false, at)
		},
	}
	root.SetVersionTemplate("attn {{.Version}}\n")
	root.CompletionOptions.DisableDefaultCmd = true
	root.Flags().StringVar(&snapshot, "snapshot", "", "render one frame of the board at WxH, without color, and exit")
	root.Flags().StringVar(&snapshotAgent, "snapshot-agent", "", "with --snapshot, render this agent's view instead")
	root.Flags().BoolVar(&snapshotArchived, "snapshot-archived", false, "with --snapshot, render the Archived view instead")
	root.Flags().StringVar(&snapshotTab, "snapshot-tab", "", "with --snapshot-agent, render this tab of its view: transcript, conversations, events or background")
	root.Flags().StringVar(&at.View, atView, "", "open the board in this view")
	root.Flags().StringVar(&at.Agent, atAgent, "", "open the board on this agent")
	// What a board that opens itself again after an upgrade says to the next.
	root.Flags().Lookup(atView).Hidden = true
	root.Flags().Lookup(atAgent).Hidden = true
	// Debugging aids for checking the board without a terminal.
	root.Flags().Lookup("snapshot").Hidden = true
	root.Flags().Lookup("snapshot-agent").Hidden = true
	root.Flags().Lookup("snapshot-archived").Hidden = true
	root.Flags().Lookup("snapshot-tab").Hidden = true
	root.AddCommand(newDaemonCmd(d), newAgentsCmd(d), newAgentCmd(d), newSearchCmd(d), newLibraryCmd(d), newNewCmd(d), newAttachCmd(d), newShellCmd(d), newReplyCmd(d), newStatusCmd(d), newUsageCmd(d),
		newHookCmd(d), newExecRunCmd(d), newSetupCmd(d), newInstallCmd(d), newUninstallCmd(d), newUpgradeCmd(d), newDoctorCmd(d), newDocsCmd(d), newKeysCmd(d), newMCPCmd(d), newChiefCmd(d),
		newNodeCmd(d), newHostCmd(d))
	return root
}

// atView and atAgent are the flags of a board that opens itself again: where the
// one before it stood.
const (
	atView  = "at-view"
	atAgent = "at-agent"
)

// openBoard runs the board in this terminal, standing at at. Opening it may replace the
// daemon (see connect); once open, it never starts or stops one but as you
// have setup start it at login. setUp opens it on setup's panel.
func openBoard(ctx context.Context, d deps, setUp bool, at tui.Place) error {
	if !d.isTerminal() {
		return errors.New("the board needs a terminal; use attn agents")
	}
	// Once the daemon runs a newer file than the one this board started
	// from, the board says it is outdated. A board that can't identify its
	// own file never does.
	var outdated func(model.DaemonInfo) bool
	self, selfErr := d.self()
	if selfErr == nil {
		outdated = func(di model.DaemonInfo) bool { return daemon.Outdated(self, di.Executable) }
	}
	h, c, err := d.connect(ctx)
	if err != nil {
		return err
	}
	here, focus := d.boardHere(h, self.Path)
	answers, _ := setup.Read(h) // one that can't be read is begun anew
	err = d.runTUI(ctx, c, tui.Options{Outdated: outdated, Here: here, Focus: focus, Attn: d.attnRunner(self, selfErr), Setup: boardSetup{d}, SetUp: setUp, Reopens: selfErr == nil, At: at,
		Started: tui.Start(answers.Started), KeepStart: func(at tui.Start) error {
			return setup.Change(h, func(a *setup.Answers) { a.Started = setup.Started(at) })
		}})
	again, ok := errors.AsType[*tui.ReopenError](err)
	if !ok {
		return err
	}
	// This process becomes the new attn, so the shell that waits for it does on.
	argv := []string{self.Path, "--" + atView + "=" + again.View, "--" + atAgent + "=" + again.Agent}
	if err := d.exec(self.Path, argv, d.environ()); err != nil {
		return fmt.Errorf("attn was upgraded, and its board couldn't open again: %w", err)
	}
	return nil
}

// attnRunner starts the attn commands the board runs, each its child, by the
// path the board itself was started by: a daemon one starts reports that
// path, and an upgrade is found there, where a link's target stays the old
// build. While another build is at that path, none runs. selfErr, where
// attn can't tell its file, fails each.
func (d deps) attnRunner(self model.Executable, selfErr error) tui.RunAttn {
	return func(args []string, stdout, stderr io.Writer) (tui.Child, error) {
		now, err := self, selfErr
		if err == nil {
			now, err = executable.At(self.Path)
		}
		switch {
		case err != nil:
			return nil, fmt.Errorf("find this attn's file: %w", err)
		case !now.SameFile(self):
			return nil, errors.New("attn was upgraded: quit and reopen the board")
		}
		child, err := procutil.StartChild(append([]string{self.Path}, args...), d.environ(), stdout, stderr)
		if err != nil {
			return nil, err
		}
		return child, nil
	}
}

// boardHere is the board's terminal, which shows hosted agents in place of
// the board and opens tabs and splits running this attn (with ATTN_HOME
// set, since a new tab has the terminal app's environment, not the
// board's), and what brings agents' tabs to the front. A board that can't
// name its own file opens nothing.
func (d deps) boardHere(h home.Home, path string) (tui.Opener, tui.Focuser) {
	var named string
	if d.getenv("ATTN_HOME") != "" {
		named = h.Path
	}
	srv := d.tmux(h)
	here := tui.Here(path, named, srv, d.where, d.shells, srv.Owns(d.getenv("TMUX")), d.getenv)
	return here, tui.Tabs(here)
}

// printSnapshot renders one frame of the board, the Archived view, or an
// agent's view and tab, for checking without a terminal.
func printSnapshot(ctx context.Context, d deps, size, agent, tab string, archived bool) error {
	w, h, err := parseSize(size)
	if err != nil {
		return usageError{err}
	}
	if tab != "" && (agent == "" || !slices.Contains([]string{"transcript", "conversations", "events", "background"}, tab)) {
		return usageError{fmt.Errorf("--snapshot-tab takes transcript, conversations, events or background, with --snapshot-agent, not %q", tab)}
	}
	_, c, err := d.connect(ctx)
	if err != nil {
		return err
	}
	var f tui.Frame
	if f.Board, err = c.Board(ctx, ""); err != nil {
		return err
	}
	if f.Status, err = c.Status(ctx); err != nil {
		return err
	}
	// Without the registry or usage (an older daemon) the frame lacks action
	// keys or usage, as the board does.
	if f.Actions, err = c.Actions(ctx); err != nil {
		fmt.Fprintf(d.stderr, "attn: no action keys: %v\n", err)
	}
	if f.Usage, err = c.Usage(ctx); err != nil {
		fmt.Fprintf(d.stderr, "attn: no usage: %v\n", err)
	}
	if km, err := c.Keys(ctx); err != nil {
		fmt.Fprintf(d.stderr, "attn: the default keys, since the daemon serves none: %v\n", err)
	} else {
		f.Keys = &km
	}
	if ch, err := c.Chief(ctx); err == nil {
		f.Chief = &ch
		if ch.ProposalsOpen() > 0 {
			p, err := c.Proposals(ctx, model.ProposalsQuery{State: model.ProposalsOpen})
			if err != nil {
				fmt.Fprintf(d.stderr, "attn: no proposals: %v\n", err)
			}
			f.Proposals = p.Proposals
		}
	}
	if archived {
		v, err := c.Archived(ctx, "")
		if err != nil {
			return err
		}
		f.Archived = &v
	}
	if agent != "" {
		s, err := readShown(ctx, c, agent)
		if err != nil {
			return err
		}
		f.Agent, f.Card, f.Facts, f.FactsError, f.Process = &s.AgentDetail, &s.Card, s.Facts, s.FactsError, s.Process
		if err := readTab(ctx, c, agent, tab, &f); err != nil {
			return err
		}
	}
	fmt.Fprintln(d.stdout, tui.Snapshot(f, w, h, d.now()))
	return nil
}

// readTab reads the agent tab's content into f; nothing for the Overview
// ("").
func readTab(ctx context.Context, c *client.Client, agent, tab string, f *tui.Frame) error {
	var err error
	switch tab {
	case "transcript":
		var t model.Transcript
		t, err = c.Transcript(ctx, agent, model.TranscriptQuery{})
		f.Transcript = &t
	case "conversations":
		var cs model.Conversations
		cs, err = c.Conversations(ctx, agent)
		f.Conversations = &cs
	case "events":
		var e model.AgentEvents
		e, err = c.Events(ctx, agent, 0, 0)
		f.Events = &e
	case "background":
		var w model.Work
		w, err = c.Work(ctx, agent)
		f.Work = &w
	}
	return err
}

func parseSize(s string) (w, h int, err error) {
	ws, hs, ok := strings.Cut(s, "x")
	w, werr := strconv.Atoi(ws)
	h, herr := strconv.Atoi(hs)
	if !ok || werr != nil || herr != nil || w <= 0 || h <= 0 {
		return 0, 0, fmt.Errorf("--snapshot takes WxH, like 120x30, not %q", s)
	}
	return w, h, nil
}
