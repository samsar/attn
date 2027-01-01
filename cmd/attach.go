package cmd

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
	"github.com/samsar/attn/internal/terminal/locate"
	"github.com/samsar/attn/internal/textutil"
)

// What attn attach takes: an agent's id, or the run id attn new prints
// for a run Claude hasn't listed yet, on this Mac or on a host (box/r-…).
var (
	agentIDPattern = regexp.MustCompile(`^a-[0-9a-f]{12}$`)
	runIDPattern   = regexp.MustCompile(`^r-[0-9a-f]{12}$`)
	hostRunPattern = regexp.MustCompile(`^([a-z0-9-]{1,32})/(r-[0-9a-f]{12})$`)
)

// tmuxServer is attn's tmux server as attn attach, doctor and the board
// use it: internal/runtime/tmux, or a test's fake.
type tmuxServer interface {
	Find(ctx context.Context) (tmux.Binary, error)
	List(ctx context.Context) (tmux.Listing, error)
	AttachCommand(ctx context.Context, id, tmuxEnv string, place model.Place, setting model.StatusLine, view model.View) (tmux.Command, error)
	BoardCommand(ctx context.Context, id string, setting model.StatusLine, view model.View, heldBy int) (tmux.Command, error)
	Owns(tmuxEnv string) bool
	Viewers(ctx context.Context, id string) ([]tmux.Viewer, error)
	Clients(ctx context.Context) ([]tmux.Viewer, error)
	SetViewer(ctx context.Context, id string, v tmux.Viewer) error
	Move(ctx context.Context, v tmux.Viewer, id string, setting model.StatusLine, view model.View) error
	Title(ctx context.Context, id string) (string, error)
}

// noteTimeout bounds noting the tab a run is shown in (the terminal waits
// on it before showing the agent) and the daemon's answer of where the
// status line shows.
const noteTimeout = time.Second

func newAttachCmd(d deps) *cobra.Command {
	var (
		beside        string
		board, synced bool
	)
	cmd := &cobra.Command{
		Use:   "attach <id>",
		Short: "Open an agent attn started in this terminal",
		Long: `Open an agent attn started (attn new) in this terminal, its screen as it is:
attn's tmux shows it, and ` + tmux.DetachKey + ` gives the terminal back, the agent running on.
An agent is open in one place: a terminal that showed it lets go of it.
In a split of a tab that shows it, or of one opened with this same command
(iTerm2's ⌘D in a tab or split attn opened runs it again), it opens your
shell instead, in the folder of the agent that tab shows.
<id> is the agent's, as attn agents prints it, or the run id attn new
prints when Claude hadn't listed the run yet; chief opens the chief of
staff's desk, while it runs (attn chief starts it). A session Claude runs in
the background opens in the pane of attn's tmux that shows it, the
session that handed it over; one no such pane shows, claude attach opens
(attn attach says the command). Run from inside attn's own
tmux, it switches to the agent; from inside another tmux, it opens attn's
inside that one. tmux's status line, at the bottom, says it is attn's
tmux, and ` + tmux.DetachKey + ` to detach (or to close the split, beside a board).
The board's Enter runs it with --board, in the board's own terminal: the
line then says what else needs you, and that ` + tmux.DetachKey + ` brings the
board back; with --synced, where that terminal draws in synchronized
updates, it holds the board's frame until the agent's, and the agent's
until the board's. config.yaml's status_line says where the line shows:
on (everywhere, the default), board (the board's own terminal alone) or
off.`,
		Args: func(cmd *cobra.Command, args []string) error {
			if err := cobra.ExactArgs(1)(cmd, args); err != nil {
				return err
			}
			if !agentIDPattern.MatchString(args[0]) && !runIDPattern.MatchString(args[0]) && !hostRunPattern.MatchString(args[0]) && args[0] != chiefRef {
				return fmt.Errorf("attn attach takes an agent's id (a-…), as attn agents prints it, a run id (r-…, or box/r-… on a host), or chief, not %q", args[0])
			}
			if args[0] == chiefRef && (board || beside != "") {
				return errors.New("attn attach chief opens the chief in a terminal of yours; the board opens it by its id")
			}
			if beside != "" && !model.ValidTTY(beside) {
				return fmt.Errorf("attn attach --beside takes the board's terminal (/dev/ttys…), not %q", beside)
			}
			if beside != "" && board {
				return errors.New("attn attach takes --beside, for the split beside a board, or --board, for the board's own terminal, not both")
			}
			if synced && !board {
				return errors.New("attn attach --synced is for the board's own terminal, with --board")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if m := hostRunPattern.FindStringSubmatch(args[0]); m != nil {
				return attachOnHost(cmd.Context(), d, m[1], m[2], board, synced, func() {})
			}
			if board {
				return attachInBoard(cmd.Context(), d, args[0], synced)
			}
			ref := args[0]
			if ref == chiefRef {
				var err error
				if ref, err = chiefRunning(cmd.Context(), d); err != nil {
					return err
				}
			}
			return attach(cmd.Context(), d, ref, beside)
		},
	}
	cmd.Flags().StringVar(&beside, "beside", "", "the terminal of the board this is the split of, which the board's b opens and switches")
	cmd.Flags().BoolVar(&board, "board", false, "run by the board in its own terminal, which Enter hands over until the agent detaches: a status line says what else needs you")
	cmd.Flags().BoolVar(&synced, "synced", false, "with --board, the board's terminal draws in synchronized updates, which hold the board's last frame until the agent's first, and the agent's last until the board's")
	return cmd
}

// attach replaces this process with tmux showing ref, an agent's or run's
// id; beside is the board's terminal when this is the board's split. In a
// split of a tab that shows the agent, or of one opened with this same
// command line (iTerm2's ⌘D reruns it), it opens your shell instead.
func attach(ctx context.Context, d deps, ref, beside string) error {
	h, err := home.Resolve()
	if err != nil {
		return err
	}
	tmuxEnv := d.getenv("TMUX")
	srv := d.tmux(h)
	inOwn := srv.Owns(tmuxEnv)
	if !inOwn && !d.isTerminal() {
		return errors.New("attn attach shows the agent in this terminal, and this isn't one: run it in a terminal")
	}
	// Inside attn's own tmux, the switching terminal is already noted and the
	// switch carries its note (tmux.Server.AttachCommand).
	var here pane
	var clients []tmux.Viewer
	if !inOwn {
		here, clients = d.thisPane(ctx, true), terminalsShowing(ctx, srv)
		// A pane of this tab was opened with this same line, which iTerm2's ⌘D
		// reruns whatever that pane shows now. Check before looking up the
		// agent, which may have ended since.
		if v, ok := splitOf(here.Tab, clients, func(v tmux.Viewer) bool { return v.Ref == ref && v.Beside == beside }); ok {
			return shellBeside(ctx, d, v.Run, model.Agent{})
		}
	}
	run, agent, seen := ref, model.Agent{}, func() {}
	if !runIDPattern.MatchString(ref) {
		if agent, seen, err = hostedRun(ctx, d, ref); err != nil {
			return err
		}
		if m := hostRunPattern.FindStringSubmatch(agent.RunID); m != nil {
			return attachOnHost(ctx, d, m[1], m[2], false, false, seen)
		}
		run = agent.RunID
	}
	if _, ok := splitOf(here.Tab, clients, func(v tmux.Viewer) bool { return v.Run == run }); ok {
		return shellBeside(ctx, d, run, agent)
	}
	place := model.PlaceTab
	if beside != "" {
		place = model.PlaceSplit
	}
	setting, view := d.statusLine(ctx, h)
	c, err := srv.AttachCommand(ctx, run, tmuxEnv, place, setting, view)
	if err != nil {
		return attachRefused(run, err)
	}
	if !inOwn {
		sayTakenOver(d, ref, run, clients)
		// A tab attn couldn't note is still found by its tty or among the board's
		// tabs, so a failure isn't worth a word.
		_ = d.noteViewer(ctx, srv, run, ref, beside, here)
	}
	return execTmux(d, c, tmuxEnv, inOwn, seen)
}

// attachInBoard replaces this process with tmux showing ref in the board's
// own terminal (attn attach --board, run by the board's Enter). The note
// marks the terminal as the board's (Beside is its own tty), so the agent
// moves here from wherever it is open, a split of this tab included. tmux
// draws through stdin, since stdout and stderr may be the board's pipes.
// It never runs inside attn's own tmux, where the board's pane would be
// switched away. With synced, the terminal draws in synchronized updates,
// so tmux's client is held (tmux.Server.BoardCommand) and no frame of the
// main screen shows between the board and the agent.
func attachInBoard(ctx context.Context, d deps, ref string, synced bool) error {
	h, err := home.Resolve()
	if err != nil {
		return err
	}
	tmuxEnv := d.getenv("TMUX")
	srv := d.tmux(h)
	switch {
	case srv.Owns(tmuxEnv):
		return errors.New("attn attach --board shows the agent in the board's own terminal, which a pane of attn's own tmux isn't: the board opens it in a tab there")
	case !d.inTerminal():
		return errors.New("attn attach --board shows the agent in the board's terminal, and its input isn't one")
	}
	run, seen := ref, func() {}
	if !runIDPattern.MatchString(ref) {
		var agent model.Agent
		if agent, seen, err = hostedRun(ctx, d, ref); err != nil {
			return err
		}
		if m := hostRunPattern.FindStringSubmatch(agent.RunID); m != nil {
			return attachOnHost(ctx, d, m[1], m[2], true, synced, seen)
		}
		run = agent.RunID
	}
	heldBy := 0
	if synced {
		heldBy = os.Getpid()
	}
	setting, view := d.statusLine(ctx, h)
	c, err := srv.BoardCommand(ctx, run, setting, view, heldBy)
	if err != nil {
		return attachRefused(run, err)
	}
	// The board's terminal is noted by its tty only: asking Ghostty for a tab
	// id costs time, and asking Rex for its window while a synced terminal
	// holds the board's frame would freeze the board on a slow Rex. A failed
	// note only costs the agent's recorded place, not the attach.
	if here := d.thisPane(ctx, false); here.TTY != "" {
		noting, cancel := context.WithTimeout(ctx, noteTimeout)
		_ = srv.SetViewer(noting, run, tmux.Viewer{TTY: here.TTY, PID: os.Getpid(), Beside: here.TTY, Tab: here.Tab, Ref: ref})
		cancel()
	}
	return execTmux(d, c, tmuxEnv, false, seen)
}

// attachOnHost replaces this process with ssh -t to host, running attn
// attach there on run, its run id: in this terminal, or, with board, in the
// board's own (--board, and --synced with synced: the board's frame is held
// as it is locally, the update sequences passing through ssh). The
// argv is built from the host's reach, config.yaml's destination for an
// ssh host, and a checked run id, never from the host's words; seen marks
// the agent read first. A host that isn't answering, of a provider this
// build lacks, or whose machine isn't running, is refused at once, before
// ssh, so attaching never wakes a machine. Another terminal showing
// the agent there lets go of it, as attn attach there detaches others.
func attachOnHost(ctx context.Context, d deps, host, run string, board, synced bool, seen func()) error {
	h, err := home.Resolve()
	if err != nil {
		return err
	}
	r, err := d.hostReach(ctx, h, host)
	if errors.Is(err, errExecHost) {
		return fmt.Errorf("%s runs on %s, an exec host, which has no terminal attn can open: attn attach %s in its home opens it", run, host, run)
	}
	if lacking, ok := errors.AsType[*lackingError](err); ok {
		return fmt.Errorf("%s runs on %s: %s", run, host, lacking.why())
	}
	if asleep, ok := errors.AsType[*notRunningError](err); ok {
		return fmt.Errorf("%s runs on %s: %s", run, host, asleep.why)
	}
	if err != nil {
		return fmt.Errorf("%s runs on %s: %w", run, host, err)
	}
	dest, err := r.destination()
	if err != nil {
		return fmt.Errorf("%s runs on %s: %w", run, host, err)
	}
	if err := answering(ctx, d, host); err != nil {
		return err
	}
	if (board && !d.inTerminal()) || (!board && !d.isTerminal()) {
		return errors.New("attn attach shows the agent in this terminal, and this isn't one: run it in a terminal")
	}
	side, err := d.host(h, host, target{dest: dest, shown: r.shown()})
	if err != nil {
		return err
	}
	args := []string{"attach"}
	if board {
		args = append(args, "--board")
		if synced {
			args = append(args, "--synced")
		}
	}
	argv, err := side.Terminal(append(args, run)...)
	if err != nil {
		return err
	}
	// The board reads what attn attach says on stdout, and the terminal is
	// stdin, where tmux draws; ssh draws on stdout, so it gets the terminal.
	// ssh's own words, on stderr, still come to the board.
	if board {
		if err := d.drawOnStdin(); err != nil {
			return fmt.Errorf("can't give ssh the terminal: %w", err)
		}
	}
	seen()
	if err := d.exec(argv[0], argv, d.environ()); err != nil {
		return fmt.Errorf("run %s: %w", argv[0], err)
	}
	return nil
}

// answering refuses host unless the daemon holds it connected, in the
// words its agents' cards use.
func answering(ctx context.Context, d deps, host string) error {
	_, c, err := d.connect(ctx)
	if err != nil {
		return err
	}
	held, err := c.Hosts(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(held.Hosts, func(x model.Host) bool { return x.Name == host })
	switch {
	case i < 0:
		return fmt.Errorf("the daemon doesn't hold %s: attn daemon restart reads config.yaml again", host)
	case held.Hosts[i].State != model.HostConnected:
		on := held.Hosts[i]
		why := fmt.Sprintf("%s offline since %s", host, on.Since.Local().Format(time.TimeOnly))
		if on.Why != "" {
			why += " (" + on.Why + ")"
		}
		return errors.New(why)
	}
	return nil
}

// statusLine is config.yaml's status_line and view: as h's daemon serves
// them, defaulting to on and zen when it doesn't answer within
// noteTimeout or predates the setting. The line is a hint the agent must
// never wait on or fail for.
func (d deps) statusLine(ctx context.Context, h home.Home) (model.StatusLine, model.View) {
	ctx, cancel := context.WithTimeout(ctx, noteTimeout)
	defer cancel()
	km, err := d.newClient(h.Socket()).Keys(ctx)
	if err != nil {
		return model.StatusLineOn, model.ViewZen
	}
	setting, view := km.StatusLine, km.View
	if !setting.Known() {
		setting = model.StatusLineOn
	}
	if !view.Known() {
		view = model.ViewZen
	}
	return setting, view
}

// attachRefused says why attn's tmux gave no command to show run.
func attachRefused(run string, err error) error {
	switch {
	case errors.Is(err, tmux.ErrNoServer), errors.Is(err, tmux.ErrNoSession):
		return fmt.Errorf("%s isn't running in attn's tmux: its agent has ended", run)
	case errors.Is(err, tmux.ErrNotShown):
		return errors.New("this is a pane of attn's tmux that no terminal shows, so there is none to switch to the agent: run attn attach in a terminal")
	}
	return err
}

// execTmux replaces this process with c once seen has marked the agent
// read. Inside a tmux other than attn's it drops $TMUX, since tmux refuses
// to nest.
func execTmux(d deps, c tmux.Command, tmuxEnv string, inOwn bool, seen func()) error {
	if c.Gone != "" {
		fmt.Fprintf(d.stderr, "attn: the tmux that started attn's tmux server, %s, can't be used; attaching with %s\n", c.Gone, c.Path)
	}
	env := d.environ()
	if tmuxEnv != "" && !inOwn {
		env = slices.DeleteFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "TMUX=") })
	}
	if runtime.GOOS != "darwin" {
		var from string
		if env, from = knownTerm(env, func(term string) bool { return hasTerminfo(term, env) }); from != "" {
			fmt.Fprintf(d.stderr, "attn: this host has no terminfo for TERM=%s; attaching as %s\n", from, fallbackTerm)
		}
	}
	seen()
	if err := d.exec(c.Path, append([]string{c.Path}, c.Args...), env); err != nil {
		return fmt.Errorf("run %s: %w", c.Path, err)
	}
	return nil
}

// fallbackTerm is the TERM a host's attach takes where it has no terminfo
// for the Mac terminal's own: tmux refuses a terminal it can't describe,
// and every host has this one.
const fallbackTerm = "xterm-256color"

// knownTerm is env with TERM fallbackTerm where known says the terminfo has
// no entry for its TERM, and the TERM it replaced; env as is otherwise.
func knownTerm(env []string, known func(term string) bool) ([]string, string) {
	term := lookupEnvIn(env, "TERM")
	if term == "" || known(term) {
		return env, ""
	}
	env = slices.DeleteFunc(slices.Clone(env), func(kv string) bool { return strings.HasPrefix(kv, "TERM=") })
	return append(env, "TERM="+fallbackTerm), term
}

// terminfoDirs are where ncurses looks for a terminal's description when
// the environment names no other place.
var terminfoDirs = []string{"/etc/terminfo", "/lib/terminfo", "/usr/share/terminfo", "/usr/lib/terminfo"}

// hasTerminfo reports whether ncurses finds term's description, as env
// sets where it looks (TERMINFO, ~/.terminfo, TERMINFO_DIRS, then the
// system's), in a folder named by its first letter or that letter's hex.
func hasTerminfo(term string, env []string) bool {
	if strings.ContainsAny(term, "/\x00") || term == "." || term == ".." {
		return false
	}
	dirs := []string{lookupEnvIn(env, "TERMINFO")}
	if userHome := lookupEnvIn(env, "HOME"); userHome != "" {
		dirs = append(dirs, filepath.Join(userHome, ".terminfo"))
	}
	for _, dir := range filepath.SplitList(lookupEnvIn(env, "TERMINFO_DIRS")) {
		if dir == "" {
			dirs = append(dirs, terminfoDirs...)
			continue
		}
		dirs = append(dirs, dir)
	}
	dirs = append(dirs, terminfoDirs...)
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		for _, sub := range []string{term[:1], fmt.Sprintf("%02x", term[0])} {
			if _, err := os.Stat(filepath.Join(dir, sub, term)); err == nil {
				return true
			}
		}
	}
	return false
}

// terminalsShowing lists the terminals showing attn's runs, with their
// notes; none when tmux can't say, since the attach that follows reports
// the failure.
func terminalsShowing(ctx context.Context, srv tmuxServer) []tmux.Viewer {
	clients, err := srv.Clients(ctx)
	if err != nil {
		return nil
	}
	return clients
}

// pane is the terminal this attn attach runs in: its tty, the app its
// ancestry leads to, and the app's id for its tab ("" if none).
type pane struct {
	locate.Place
	Tab string
}

// thisPane is the terminal this process runs in, or the zero pane when
// attn can't place it. In iTerm2 the tab comes from ITERM_SESSION_ID; in
// Rex (only with askRex) from asking Rex for the window of REX_SESSION and
// REX_BLOCK's pane. Ghostty names none, and its splits run your shell,
// never the command their terminal was opened with. The variables count
// only in the app the ancestry leads to: inside another tmux they belong
// to whatever tab started that tmux.
func (d deps) thisPane(ctx context.Context, askRex bool) pane {
	place, err := d.where(os.Getpid())
	if err != nil {
		// An unplaced terminal still shows the agent; it's just noted nowhere.
		return pane{}
	}
	p := pane{Place: place}
	switch place.App {
	case model.TerminalITerm2:
		p.Tab = model.ITermTab(d.getenv("ITERM_SESSION_ID"))
	case model.TerminalRex:
		if askRex {
			p.Tab = d.rexTab(ctx)
		}
	case model.TerminalGhostty, model.TerminalKitty, model.TerminalWezTerm, model.TerminalApple, model.TerminalVSCode, model.TerminalTmux, "":
	}
	return p
}

// rexTab is the Rex window of this process's pane, asked within
// noteTimeout; "" when the environment names no pane or Rex doesn't
// answer. Attach still shows the agent then, with no split detection.
func (d deps) rexTab(ctx context.Context) string {
	pane := model.RexPane(d.getenv("REX_SESSION"), d.getenv("REX_BLOCK"))
	if pane == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, noteTimeout)
	defer cancel()
	window, err := d.rexWindow(ctx, pane)
	if err != nil {
		return ""
	}
	return window
}

// splitOf is the client noted (SetViewer) as a pane of tab for which
// match holds: the terminal this attn attach runs in a split of. None
// when tab is unknown.
func splitOf(tab string, clients []tmux.Viewer, match func(tmux.Viewer) bool) (tmux.Viewer, bool) {
	if tab == "" {
		return tmux.Viewer{}, false
	}
	i := slices.IndexFunc(clients, func(v tmux.Viewer) bool { return v.Tab == tab && match(v) })
	if i < 0 {
		return tmux.Viewer{}, false
	}
	return clients[i], true
}

// shellBeside replaces this process with your login shell in the folder of
// the agent on run, titled after it as attn shell does. This runs in a
// split of a tab showing that agent (iTerm2's ⌘D reruns the tab's
// command), where attaching would take the agent from the pane beside;
// you asked for a shell. A missing folder starts the shell in your home,
// saying why; a shell that can't start says why until Enter, since the
// split closes when attn attach exits.
func shellBeside(ctx context.Context, d deps, run string, a model.Agent) error {
	sh, err := d.loginShell(ctx)
	if err != nil {
		return holdOn(ctx, d, err)
	}
	if a.ID == "" {
		a, err = agentOnRun(ctx, d, run)
	}
	if err == nil {
		err = checkFolder(a.ID, a.Cwd)
	}
	dir := a.Cwd
	if err != nil {
		fmt.Fprintf(d.stderr, "attn: %s; your shell starts in your home\n", textutil.Clean(err.Error(), 0))
		dir = d.getenv("HOME")
	}
	if err := execShell(d, sh, dir, a.Title); err != nil {
		return holdOn(ctx, d, err)
	}
	return nil
}

// agentOnRun is the agent the daemon lists on run; none while Claude
// hasn't listed it.
func agentOnRun(ctx context.Context, d deps, run string) (model.Agent, error) {
	_, c, err := d.connect(ctx)
	if err != nil {
		return model.Agent{}, err
	}
	list, err := c.Agents(ctx)
	if err != nil {
		return model.Agent{}, fmt.Errorf("ask attn for %s's agent: %w", run, err)
	}
	i := slices.IndexFunc(list.Agents, func(a model.Agent) bool { return a.RunID == run })
	if i < 0 {
		return model.Agent{}, fmt.Errorf("attn doesn't know %s's folder yet", run)
	}
	return list.Agents[i], nil
}

// sayTakenOver says on stderr that ref was open in other terminals, which
// let go of it as this one attaches, so a tab that closed has its reason
// here once you detach. Inside attn's own tmux the switch runs as a !
// command, whose output the agent's screen hides, so it stays unsaid.
func sayTakenOver(d deps, ref, run string, clients []tmux.Viewer) {
	var ttys []string
	for _, v := range clients {
		if v.Run == run {
			ttys = append(ttys, strings.TrimPrefix(v.TTY, "/dev/"))
		}
	}
	if len(ttys) == 0 {
		return
	}
	fmt.Fprintf(d.stderr, "attn: %s was open in another terminal (%s), which lets go of it: it is open here now\n", ref, strings.Join(ttys, ", "))
}

// noteViewer records in attn's tmux which tab is about to show run, by
// the terminal app's id for it, so the board's Enter finds the tab at
// once; beside is the board whose split this is, so it finds its split
// again, also after a restart (tmux.Server.SetViewer). It also records
// ref, so a split rerunning this command line is recognized, and this
// pid, which becomes tmux's client, so a later client on the tty isn't
// mistaken for it. iTerm2 gives its id in ITERM_SESSION_ID and Rex in
// REX_SESSION and REX_BLOCK; Ghostty gives none, so attn asks Ghostty for
// its focused terminal, only when TERM_PROGRAM agrees. Bounded by
// noteTimeout.
func (d deps) noteViewer(ctx context.Context, srv tmuxServer, run, ref, beside string, here pane) error {
	if here.TTY == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, noteTimeout)
	defer cancel()
	id, err := d.tabID(ctx, here.App)
	if id == "" && beside == "" && here.Tab == "" {
		return err
	}
	v := tmux.Viewer{TTY: here.TTY, PID: os.Getpid(), ID: id, Beside: beside, Tab: here.Tab, Ref: ref}
	return errors.Join(err, srv.SetViewer(ctx, run, v))
}

// tabID is the terminal app's id for this process's tab, "" when attn
// can't tell.
func (d deps) tabID(ctx context.Context, app model.Terminal) (string, error) {
	switch app {
	case model.TerminalITerm2:
		return model.ITermSession(d.getenv("ITERM_SESSION_ID")), nil
	case model.TerminalRex:
		return model.RexPane(d.getenv("REX_SESSION"), d.getenv("REX_BLOCK")), nil
	case model.TerminalGhostty:
		if d.getenv("TERM_PROGRAM") != "ghostty" {
			return "", nil
		}
		id, err := d.ghosttyTab(ctx)
		if err != nil {
			return "", fmt.Errorf("ask Ghostty which terminal this is: %w", err)
		}
		return id, nil
	case model.TerminalKitty, model.TerminalWezTerm:
		if id := model.TerminalIDIn(d.getenv); app.NamesTab(id) {
			return id, nil
		}
	case model.TerminalApple, model.TerminalVSCode, model.TerminalTmux, "":
	}
	return "", nil
}

// hostedRun is agent id, whose live run attn hosts, and seen, which marks
// it read as Enter does; attach calls seen as tmux is about to show it. A
// background session shows in the pane of the session that handed it
// over; one no terminal attn can find shows is refused with the command
// that opens it.
func hostedRun(ctx context.Context, d deps, id string) (a model.Agent, seen func(), err error) {
	_, c, err := d.connect(ctx)
	if err != nil {
		return model.Agent{}, nil, err
	}
	detail, err := c.Agent(ctx, id)
	if apiErr, ok := errors.AsType[*client.APIError](err); ok && apiErr.Status == http.StatusNotFound {
		return model.Agent{}, nil, fmt.Errorf("no agent %s: attn agents lists them", id)
	}
	if err != nil {
		return model.Agent{}, nil, err
	}
	a = detail.Agent
	switch {
	case a.Activity == model.ActivityEnded:
		return model.Agent{}, nil, fmt.Errorf("%s has ended: its process is gone", id)
	case !a.Hosted() && a.ShownBy != nil && runIDPattern.MatchString(a.ShownBy.RunID):
		a.Runtime, a.RunID = model.RuntimeTmux, a.ShownBy.RunID
	case !a.Hosted() && a.Remote():
		return model.Agent{}, nil, fmt.Errorf("%s runs on %s in a terminal there, which attn can't enter: attn attach opens the agents attn starts", id, a.Host)
	case !a.Hosted() && a.Kind == model.KindBackground && a.Terminal == "":
		return model.Agent{}, nil, fmt.Errorf("%s %s%s", id, model.HarnessWordsOf(a.Harness).Background, opensInBackground(a))
	case !a.Hosted():
		return model.Agent{}, nil, fmt.Errorf("%s isn't an agent attn started (it runs %s); attn attach opens those attn new starts", id, whereWords(a))
	}
	seen = func() {
		// Even when already read, the daemon records that you looked.
		if _, err := c.Act(ctx, a.ID, model.ActionSeen, model.ActionRequest{}, client.NewIdempotencyKey()); err != nil {
			fmt.Fprintf(d.stderr, "attn: couldn't mark %s read: %v\n", a.ID, err)
		}
	}
	return a, seen, nil
}

// opensInBackground ends a sentence on a, a background session no terminal
// shows, with the command that opens it in one, or lists it; "" when attn knows
// none.
func opensInBackground(a model.Agent) string {
	o := model.HarnessWordsOf(a.Harness).OpensUnshown(a)
	switch {
	case o.Command == "":
		return ""
	case o.Folder != "":
		o.Command = strings.Join(a.PickUp(), " && ")
	}
	return ": " + o.Command + " " + o.Does + " it"
}

// whereWords says where an agent attn didn't start runs: its terminal and
// tty.
func whereWords(a model.Agent) string {
	where := "where attn can't tell"
	if name := a.TerminalName(); name != "" {
		where = "in " + name
	}
	if a.TTY != "" {
		where += ", on " + a.TTY
	}
	return where
}
