package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/adapter/antigravity"
	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/adapter/codex"
	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/loginitem"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/setup"
	"github.com/samsar/attn/internal/textutil"
	"github.com/samsar/attn/internal/ui/tui"
	"github.com/samsar/attn/internal/version"
)

func newSetupCmd(d deps) *cobra.Command {
	var (
		plan, asJSON, yes, noLogin, daily bool
		only, mcp                         []string
	)
	cmd := &cobra.Command{
		Use:   "setup",
		Short: "Connect attn to your coding agents, and start it at login",
		Long: `Find the coding agents' CLIs installed here (Claude Code, OpenCode, Codex and
Antigravity), put attn's hooks in each, so attn knows the moment one needs
you, and start attn at login, so your agents come back after a restart.

--plan says what it found and each file it would change, and changes nothing.
--yes does it without asking. With no flag, in a terminal, the board opens on
its setup, where you choose; elsewhere attn setup is --plan: it never waits
for an answer. It is safe to run
again: what is in place stays as it is, and a part that fails leaves the
others done.

--only names the CLIs attn's hooks go in; --no-login leaves out starting at
login. --mcp gives a CLI attn's tools too (attn mcp), which let a session ask
attn what your agents do: claude and codex take it, by their own mcp add.
--daily has attn ask GitHub once a day whether there is a newer version, which
it then says on the board; Homebrew and other package managers bring attn's
upgrades themselves.

--json answers in JSON: the CLIs found, each step and how it stands (todo,
in_place, done, failed, waits, left_out), and under needs_human what only a
person can do, such as trusting attn's hooks in Codex or signing in. It exits
1 when a step failed.

A sandbox that keeps commands from your home folder keeps attn setup from it
too: run it outside. attn uninstall takes all of it out.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if plan && yes {
				return usageError{errors.New("--plan changes nothing, and --yes does it: give one of them")}
			}
			ctx := cmd.Context()
			s, err := d.settingUp()
			if err != nil {
				return err
			}
			choice, err := s.choice(cmd.Flags().Changed("only"), only, mcp, !noLogin)
			if err != nil {
				return err
			}
			choice.Daily = daily
			found := s.look(ctx, choice)
			if cmd.Flags().NFlag() == 0 && found.Blocked == "" && d.isTerminal() {
				return openBoard(ctx, d, true, tui.Place{})
			}
			todo := slices.ContainsFunc(found.Steps, func(st model.SetupStep) bool { return st.State == model.SetupTodo })
			if todo && !plan && !yes && !asJSON && d.isTerminal() {
				s.print(found, false)
				if err := d.confirm("\nDo it?", false, "attn setup"); err != nil {
					return err
				}
				yes = true
			}
			if !yes || found.Blocked != "" {
				return s.answer(found, asJSON, false, yes)
			}
			return s.answer(s.do(ctx, found, choice, func(model.Setup) {}), asJSON, true, yes)
		},
	}
	cmd.Flags().BoolVar(&plan, "plan", false, "say what it would do, and change nothing")
	cmd.Flags().BoolVar(&yes, "yes", false, "do it without asking")
	cmd.Flags().BoolVar(&asJSON, "json", false, "answer in JSON")
	cmd.Flags().BoolVar(&noLogin, "no-login", false, "don't start attn at login")
	cmd.Flags().BoolVar(&daily, "daily", false, "look for new versions of attn once a day, asking GitHub")
	cmd.Flags().StringSliceVar(&only, "only", nil, "put attn's hooks in these alone: claude, opencode, codex, antigravity")
	cmd.Flags().StringSliceVar(&mcp, "mcp", nil, "give these attn's tools (attn mcp) too: claude, codex")
	return cmd
}

// settingUp is attn's setup here, for attn setup and the board's setup screen.
type settingUp struct {
	d        deps
	h        home.Home
	userHome string
	cfg      config.Harnesses
	// unread is why config.yaml's harnesses can't be read, which may turn some
	// off: then no hooks go anywhere.
	unread string
	// attn is the path attn's hooks run, or attnErr why there is none.
	attn    string
	attnErr error
}

func (d deps) settingUp() (settingUp, error) {
	h, err := home.Resolve()
	if err != nil {
		return settingUp{}, err
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return settingUp{}, fmt.Errorf("find the home directory: %w", err)
	}
	s := settingUp{d: d, h: h, userHome: userHome}
	var read bool
	if s.cfg, read = config.HarnessesIn(h.Config()); !read {
		s.unread = h.Config() + " can't be read, and may turn some off: attn keys check says what is wrong"
	}
	s.attn, s.attnErr = s.hooksRun()
	return s, nil
}

// hooksRun is the path attn's hooks run: attn's on PATH, which must be this
// one, or this one's own where PATH has none and it is in a place that lasts.
func (s settingUp) hooksRun() (string, error) {
	onPath, err := attnOnPath(s.d)
	if err == nil {
		return filepath.Abs(onPath.Path)
	}
	self, selfErr := s.d.self()
	if _, found := whichAttn(s.d); found || selfErr != nil || executable.TemporaryDir(self.Path) != "" {
		return "", err
	}
	return self.Path, nil
}

// offPath reports whether no attn is on PATH.
func (s settingUp) offPath() bool {
	_, found := whichAttn(s.d)
	return !found
}

// choice is what the flags of attn setup ask for.
func (s settingUp) choice(onlySome bool, only, mcp []string, login bool) (model.SetupChoice, error) {
	c := model.SetupChoice{CLIs: s.found(), MCP: mcp, Login: login}
	if onlySome {
		for _, id := range only {
			if _, known := config.HarnessOf(id); !known {
				return c, usageError{fmt.Errorf("--only takes %s, not %q", strings.Join(config.KnownHarnesses(), ", "), id)}
			}
			if !slices.Contains(c.CLIs, id) {
				return c, fmt.Errorf("--only names %s, which attn doesn't find here", id)
			}
		}
		c.CLIs = only
	}
	for _, id := range mcp {
		if !slices.Contains(mcpTakers, id) {
			return c, usageError{fmt.Errorf("--mcp takes %s, not %q: attn docs operations#attn-mcp says how to give other clients attn's tools", strings.Join(mcpTakers, ", "), id)}
		}
	}
	return c, nil
}

// found are the harnesses attn's hooks can go in here, by id.
func (s settingUp) found() []string {
	var ids []string
	for _, k := range adapter.Kinds {
		if hooksGoIn(s.d, s.cfg, k, s.userHome) {
			ids = append(ids, k.ID)
		}
	}
	return ids
}

// setupName is harness id as setup names it.
func setupName(id string) string {
	if id == claude.ID {
		return "Claude Code"
	}
	return model.HarnessWord(id)
}

// look is what setup finds and would do with choice, changing nothing.
func (s settingUp) look(ctx context.Context, choice model.SetupChoice) model.Setup {
	out := model.Setup{Attn: version.Version, System: runtime.GOOS, CLIs: []model.SetupCLI{}, Missing: []string{}, Steps: []model.SetupStep{}, NeedsHuman: []model.HumanTodo{}}
	if out.Blocked = s.blocked(); out.Blocked != "" {
		return out
	}
	ids := s.found()
	for _, k := range config.Known {
		if s.cfg.Runs(k.ID) && !slices.Contains(ids, k.ID) {
			out.Missing = append(out.Missing, setupName(k.ID))
		}
	}
	out.CLIs = s.clis(ctx, ids)
	for _, id := range ids {
		out.Steps = append(out.Steps, s.hooksStep(id, slices.Contains(choice.CLIs, id)))
	}
	if step, ok := s.loginStep(ctx, choice.Login); ok {
		out.Steps = append(out.Steps, step)
		if on, user := s.d.lingering(s.h); !on && user != "" && s.noDesktop() {
			linger := model.SetupStep{Kind: model.SetupLinger, Does: "keep attn running while you aren't signed in (loginctl enable-linger)", State: step.State}
			if step.State == model.SetupInPlace { // attn starts at login, and stops as you sign out
				linger.State = model.SetupLeft
				if choice.Login {
					linger.State = model.SetupTodo
				}
			}
			out.Steps = append(out.Steps, linger)
		}
	}
	if step, ok := s.dailyStep(choice.Daily); ok {
		out.Steps = append(out.Steps, step)
	}
	for _, id := range mcpTakers {
		if slices.Contains(ids, id) || slices.Contains(choice.MCP, id) {
			out.Steps = append(out.Steps, s.mcpStep(ctx, id, slices.Contains(choice.MCP, id)))
		}
	}
	out.NeedsHuman = s.left(ctx, out)
	return out
}

// noDesktop reports whether you are signed in over ssh or with no display: X11
// that ssh forwards is no desktop here.
func (s settingUp) noDesktop() bool {
	if s.d.getenv("SSH_CONNECTION") != "" || s.d.getenv("SSH_TTY") != "" {
		return true
	}
	return s.d.getenv("DISPLAY") == "" && s.d.getenv("WAYLAND_DISPLAY") == ""
}

// blocked says why setup does nothing here: the machine is another attn's host.
func (s settingUp) blocked() string {
	homes := []home.Home{s.h}
	if def, err := home.Default(); err == nil && def != s.h {
		homes = append(homes, def)
	}
	for _, h := range homes {
		if daemon.Installed(h) {
			return fmt.Sprintf("this machine is a host of an attn elsewhere, which put itself in %s and looks after its agents: setup changes nothing here", h.Path)
		}
	}
	return ""
}

// clis are the harnesses ids as found, each asked whether it is signed in, but
// Antigravity, which asks Google: that waits for your yes (do).
func (s settingUp) clis(ctx context.Context, ids []string) []model.SetupCLI {
	open := s.open(ctx)
	out := make([]model.SetupCLI, len(ids))
	var asking sync.WaitGroup
	for i, id := range ids {
		k, _ := adapter.Kinds.Get(id)
		site := siteHere(s.d, s.cfg, k, s.userHome)
		out[i] = model.SetupCLI{ID: id, Name: setupName(id), Path: site.Bin, Early: id == antigravity.ID}
		if open != nil {
			n := open[id]
			out[i].Open = &n
		}
		if id != antigravity.ID {
			asking.Go(func() { out[i].SignedIn = s.signedIn(ctx, k, site.Bin, s.userHome) })
		}
	}
	asking.Wait()
	return out
}

// signedIn is whether k, at bin, says it is signed in, asked in dir; nil where
// it doesn't say.
func (s settingUp) signedIn(ctx context.Context, k harness.Kind, bin, dir string) *bool {
	if bin == "" || k.SignIn.Check == nil {
		return nil
	}
	auth, err := askSignIn(ctx, s.d, k, bin, dir)
	if err != nil {
		return nil
	}
	return &auth.SignedIn
}

// open counts the sessions the running daemon sees on this machine, by
// harness; nil where none runs.
func (s settingUp) open(ctx context.Context) map[string]int {
	if _, running := daemonStatus(ctx, s.d, s.h); !running {
		return nil
	}
	list, err := s.d.newClient(s.h.Socket()).Agents(ctx)
	if err != nil {
		return nil
	}
	n := map[string]int{}
	for _, a := range list.Agents {
		if a.PID != 0 && (a.Host == "" || a.Host == model.HostLocal) {
			n[a.Harness]++
		}
	}
	return n
}

// site is where attn's hooks go in k here, running attn.
func (s settingUp) site(k harness.Kind) harness.Site {
	site := siteHere(s.d, s.cfg, k, s.userHome)
	site.Attn, site.Backups = s.attn, s.h.BackupsDir()
	site.MakesHome = site.In == k.Hooks.In(harness.Place{Getenv: func(string) string { return "" }, UserHome: s.userHome})
	return site
}

// hooksStep is putting attn's hooks in harness id, as they stand.
func (s settingUp) hooksStep(id string, wanted bool) model.SetupStep {
	k, _ := adapter.Kinds.Get(id)
	site := s.site(k)
	what := "attn's hooks in "
	if model.HarnessFactsOf(id).Plugin {
		what = "attn's plugin in "
	}
	step := model.SetupStep{Kind: model.SetupHooks, CLI: id, Does: what + setupName(id), Files: []string{k.Hooks.Path(site.In)}}
	if s.attnErr == nil {
		if n := len(hookEvents(id)); n > 0 {
			step.Writes = fmt.Sprintf("%s: %d hooks, each running %s hook <event>", step.Files[0], n, s.attn)
		} else {
			step.Writes = step.Files[0] + ": attn's plugin, a folder of its own, which runs " + s.attn + " hook"
		}
	}
	switch {
	case s.unread != "":
		step.State, step.Why = model.SetupWaits, s.unread
		return step
	case s.attnErr != nil:
		step.State, step.Why = model.SetupWaits, s.attnErr.Error()
		return step
	}
	site.Dry, site.Without = true, s.takenOut(id, site)
	edit, err := k.Hooks.Put(site)
	switch {
	case err != nil:
		step.State, step.Why = model.SetupWaits, whyNot(err)
	case !edit.Changed:
		step.State = model.SetupInPlace
	case !wanted:
		step.State = model.SetupLeft
	default:
		step.State = model.SetupTodo
	}
	return step
}

// takenOut are the events whose hook attn put in harness id and you took out
// since; none where every one of them is gone, which setup puts back.
func (s settingUp) takenOut(id string, site harness.Site) []string {
	a, err := setup.Read(s.h)
	if err != nil || len(a.Hooks[id]) == 0 {
		return nil
	}
	in, err := eventsIn(site)
	if err != nil || len(in) == 0 {
		return nil
	}
	return without(a.Hooks[id], in)
}

// without are the events of put that aren't in in.
func without(put, in []string) []string {
	return slices.DeleteFunc(slices.Clone(put), func(e string) bool { return slices.Contains(in, e) })
}

// loginStep is starting attn at login; false where nothing here could.
func (s settingUp) loginStep(ctx context.Context, wanted bool) (model.SetupStep, bool) {
	step := model.SetupStep{Kind: model.SetupLogin, Does: "start attn at login, through " + keeper(), State: model.SetupTodo}
	if agent, err := loginAgent(s.h); err == nil {
		step.Files = []string{agent.Path()}
		step.Writes = agent.Path() + ": " + keeper() + " runs " + cmp.Or(s.attn, "attn") + " daemon as you log in, and again if it fails"
	}
	on, err := s.d.atLogin(ctx, s.h)
	switch {
	case errors.Is(err, loginitem.ErrNoSession):
		return step, false
	case err != nil:
		step.State, step.Why = model.SetupWaits, whyNot(err)
	case on:
		step.State = model.SetupInPlace
	case !wanted:
		step.State = model.SetupLeft
	}
	return step, true
}

// dailyStep is looking for a new version each day; false where a package
// manager brings attn's.
func (s settingUp) dailyStep(wanted bool) (model.SetupStep, bool) {
	step := model.SetupStep{Kind: model.SetupDaily, Does: "look for new versions daily", State: model.SetupLeft, Why: "attn setup --daily turns it on"}
	if by := s.d.installedBy().kind; by != byScript && (by != byHand || !version.IsRelease()) {
		return step, false
	}
	a, _ := setup.Read(s.h) // unread, it is off
	switch {
	case a.Daily:
		step.State, step.Why = model.SetupInPlace, ""
	case wanted:
		step.State, step.Why = model.SetupTodo, ""
	}
	step.Writes = "nothing outside attn's folder: attn asks GitHub for attn's newest release once a day"
	return step, true
}

// mcpTakers are the harnesses whose own command gives them attn's tools.
var mcpTakers = []string{claude.ID, codex.ID}

// mcpStep is giving harness id attn's tools. Whether it has them is asked of
// it only where you want them there.
func (s settingUp) mcpStep(ctx context.Context, id string, wanted bool) model.SetupStep {
	step := model.SetupStep{Kind: model.SetupMCP, CLI: id, Does: "give " + setupName(id) + " attn's tools (attn mcp)", State: model.SetupLeft}
	switch {
	case !wanted:
		step.Why = "attn setup --mcp " + id + " does it"
	case s.attnErr != nil:
		step.State, step.Why = model.SetupWaits, s.attnErr.Error()
	default:
		step.State = model.SetupTodo
		if s.runOf(ctx, id, "mcp", "get", "attn") == nil {
			step.State = model.SetupInPlace
		}
	}
	return step
}

// runOf runs harness id's own command with args.
func (s settingUp) runOf(ctx context.Context, id string, args ...string) error {
	k, _ := adapter.Kinds.Get(id)
	bin := siteHere(s.d, s.cfg, k, s.userHome).Bin
	if bin == "" {
		return fmt.Errorf("attn finds no %s to run", setupName(id))
	}
	_, err := s.d.runCLI(ctx, procutil.Cmd{Path: bin, Args: args, Env: completing(false)(id, adapter.Kinds.Scrub(s.d.environ())), Dir: s.userHome,
		Timeout: 30 * time.Second, MaxStdout: 64 << 10, MaxStderr: 4 << 10})
	return err
}

// do does plan's steps that are to do, telling said after each, and returns
// the plan as they then stand. One that fails leaves the others done.
func (s settingUp) do(ctx context.Context, plan model.Setup, choice model.SetupChoice, said func(model.Setup)) model.Setup {
	if err := s.h.Ensure(slog.Default()); err != nil {
		for i := range plan.Steps {
			if plan.Steps[i].State == model.SetupTodo {
				plan.Steps[i].State, plan.Steps[i].Why = model.SetupFailed, whyNot(err)
			}
		}
		return plan
	}
	plan.Steps = slices.Clone(plan.Steps)
	for i := range plan.Steps {
		step := &plan.Steps[i]
		if step.State != model.SetupTodo {
			continue
		}
		step.State, step.Why = model.SetupDone, ""
		if err := s.step(ctx, step); err != nil {
			step.State, step.Why = model.SetupFailed, whyNot(err)
		}
		said(plan)
	}
	if err := setup.Change(s.h, func(a *setup.Answers) {
		a.At, a.Later, a.Daily = s.d.now(), false, a.Daily || choice.Daily
		a.Offer(s.found()...)
	}); err != nil {
		fmt.Fprintf(s.d.stderr, "attn: %s\n", whyNot(err))
	}
	plan.CLIs = slices.Clone(plan.CLIs)
	for i, c := range plan.CLIs {
		if c.ID == antigravity.ID && slices.Contains(choice.CLIs, c.ID) {
			plan.CLIs[i].SignedIn = s.signedIn(ctx, antigravity.Kind, c.Path, s.h.Path)
		}
	}
	plan.NeedsHuman = s.left(ctx, plan)
	return plan
}

// step does one step.
func (s settingUp) step(ctx context.Context, step *model.SetupStep) error {
	switch step.Kind {
	case model.SetupHooks:
		k, _ := adapter.Kinds.Get(step.CLI)
		edit, err := s.put(k)
		step.Backup = edit.Backup
		return err
	case model.SetupLogin:
		_, _, err := startAtLogin(ctx, s.d, s.h)
		return err
	case model.SetupLinger:
		if err := s.d.linger(ctx, s.h); err != nil {
			return err
		}
		return setup.Change(s.h, func(a *setup.Answers) { a.Linger = true })
	case model.SetupMCP:
		if err := s.runOf(ctx, step.CLI, s.mcpAdd(step.CLI)...); err != nil {
			return err
		}
		return setup.Change(s.h, func(a *setup.Answers) {
			if !slices.Contains(a.MCP, step.CLI) {
				a.MCP = append(a.MCP, step.CLI)
			}
		})
	}
	return nil
}

// put puts attn's hooks in k, and notes which.
func (s settingUp) put(k harness.Kind) (harness.Edit, error) {
	site := s.site(k)
	site.Without = s.takenOut(k.ID, site)
	edit, err := k.Hooks.Put(site)
	if err != nil {
		return edit, err
	}
	return edit, setup.Change(s.h, func(a *setup.Answers) {
		a.PutHooks(k.ID, hookEvents(k.ID))
	})
}

// hookEvents are the events attn's hooks in harness id run on, none for a
// plugin.
func hookEvents(id string) []string {
	events := []string{}
	switch id {
	case claude.ID:
		for _, h := range claude.Hooks {
			events = append(events, h.Event)
		}
	case codex.ID:
		for _, h := range codex.Hooks("") {
			events = append(events, h.Event)
		}
	}
	return events
}

// mcpAdd are the arguments that give harness id attn's tools.
func (s settingUp) mcpAdd(id string) []string {
	args, env, scope := []string{"mcp", "add"}, "--env", []string(nil)
	if id == claude.ID {
		env, scope = "-e", []string{"--scope", "user"}
	}
	if s.d.getenv("ATTN_HOME") != "" {
		args = append(args, env, "ATTN_HOME="+s.h.Path)
	}
	// Claude's -e takes every word up to the next flag, so the scope follows it.
	return append(append(args, scope...), "attn", "--", s.attn, "mcp")
}

// left is what only a person can do, as plan stands.
func (s settingUp) left(ctx context.Context, plan model.Setup) []model.HumanTodo {
	todos := []model.HumanTodo{}
	if len(plan.CLIs) == 0 {
		todos = append(todos, model.HumanTodo{What: "install a coding agent's CLI, such as Claude Code", Why: noneFound(s.cfg) + ". attn finds one by itself once it is there"})
	}
	if s.offPath() && s.attnErr == nil {
		todos = append(todos, model.HumanTodo{What: "put attn on your PATH, in your shell's startup file", Command: "export PATH=\"" + filepath.Dir(s.attn) + ":$PATH\""})
	}
	for _, step := range plan.Steps {
		switch {
		case step.Kind == model.SetupHooks:
			todos = append(todos, s.hooksLeft(ctx, step)...)
		case step.Kind == model.SetupLinger && step.State == model.SetupFailed:
			_, user := s.d.lingering(s.h)
			todos = append(todos, model.HumanTodo{What: "have systemd keep attn running while you aren't signed in", Command: "sudo loginctl enable-linger " + user})
		}
	}
	for _, c := range plan.CLIs {
		if c.SignedIn != nil && !*c.SignedIn {
			todos = append(todos, model.HumanTodo{What: "sign in to " + c.Name, Command: signInCommand(c.ID)})
		}
	}
	return append(todos, model.HumanTodo{What: "open the board", Command: "attn"})
}

// signInCommand is the command that signs harness id in on this machine.
func signInCommand(id string) string {
	switch id {
	case codex.ID:
		return "codex login"
	case antigravity.ID:
		return "agy login"
	}
	return model.HarnessFactsOf(id).SignIn
}

// hooksLeft is what a harness wants of a person before it runs attn's hooks,
// which step puts or has put there.
func (s settingUp) hooksLeft(ctx context.Context, step model.SetupStep) []model.HumanTodo {
	if step.State != model.SetupTodo && step.State != model.SetupDone && step.State != model.SetupInPlace {
		return nil
	}
	k, _ := adapter.Kinds.Get(step.CLI)
	site := s.site(k)
	switch step.CLI {
	case codex.ID:
		if step.State != model.SetupTodo {
			asked, cancel := context.WithTimeout(ctx, signInTimeout)
			defer cancel()
			if stand, err := s.d.codexHooks(asked, site.Bin, filepath.Dir(site.In)); err == nil && stand != codex.HooksUntrusted {
				return nil
			}
		}
		return []model.HumanTodo{{What: "trust attn's hooks in Codex: in codex, type /hooks and trust attn's", Command: "codex", Why: "Codex runs a hook only once you say so"}}
	case opencode.ID:
		return s.openCodeLeft(step, site)
	}
	if stand := k.Hooks.Stand(site); stand.Waiting != "" {
		return []model.HumanTodo{{What: stand.Waiting, Why: model.HooksWaitingWords(k.ID, stand.Waiting)}}
	}
	return nil
}

// openCodeLeft names the OpenCode windows that opened before attn's plugin.
func (s settingUp) openCodeLeft(step model.SetupStep, site harness.Site) []model.HumanTodo {
	tuis, err := s.d.openCodeTUIs()
	if err != nil || len(tuis) == 0 {
		return nil
	}
	if step.State != model.SetupTodo && len(tuisBeforePlugin(tuis, site.In)) == 0 {
		return nil
	}
	return []model.HumanTodo{{What: "restart the OpenCode windows open now (" + count(len(tuis), "window") + ")", Why: "each takes up attn's plugin as it starts"}}
}

// whyNot is err for a person or an agent, saying where a sandbox may be what
// refused.
func whyNot(err error) string {
	if errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS) {
		return err.Error() + ": if a sandbox keeps this command from your home folder, run it outside the sandbox"
	}
	return err.Error()
}

// answer prints plan, or what was done of it, and fails where a step did.
func (s settingUp) answer(plan model.Setup, asJSON, did, asked bool) error {
	if asJSON {
		if err := printJSON(s.d.stdout, plan); err != nil {
			return err
		}
	} else {
		s.print(plan, did)
	}
	if plan.Failed() || asked && plan.Blocked != "" {
		return exitCode(exitFailure)
	}
	return nil
}

// stepGlyphs is how each step stands, at a glance.
var stepGlyphs = map[model.SetupState]string{
	model.SetupTodo: "·", model.SetupInPlace: "✓", model.SetupDone: "✓", model.SetupFailed: "✗", model.SetupWaits: "!", model.SetupLeft: "–",
}

// print prints plan in words.
func (s settingUp) print(plan model.Setup, did bool) {
	w := s.d.stdout
	if plan.Blocked != "" {
		fmt.Fprintln(w, plan.Blocked)
		return
	}
	fmt.Fprintf(w, "Found on %s\n", "this machine")
	for _, c := range plan.CLIs {
		fmt.Fprintf(w, "  %-13s %s\n", c.Name, strings.Join(cliWords(c), ", "))
	}
	if len(plan.Missing) > 0 {
		fmt.Fprintf(w, "  not installed: %s\n", strings.Join(plan.Missing, ", "))
	}
	if len(plan.Steps) > 0 {
		fmt.Fprintln(w, "\nSetup")
	}
	for _, step := range plan.Steps {
		if step.Kind != model.SetupMCP && step.Kind != model.SetupDaily || step.State != model.SetupLeft {
			s.printStep(w, step)
		}
	}
	if len(plan.NeedsHuman) > 0 {
		fmt.Fprintln(w, "\nFor you")
	}
	for _, t := range plan.NeedsHuman {
		line := "  " + t.What
		if t.Command != "" {
			line += ": " + t.Command
		}
		fmt.Fprintln(w, line)
	}
	todo := slices.ContainsFunc(plan.Steps, func(st model.SetupStep) bool { return st.State == model.SetupTodo })
	if !did && todo && !s.d.isTerminal() {
		fmt.Fprintln(w, "\nNothing has changed: attn setup --yes does it.")
	}
}

func (s settingUp) printStep(w io.Writer, step model.SetupStep) {
	line := fmt.Sprintf("  %s %s", stepGlyphs[step.State], step.Does)
	if len(step.Files) > 0 {
		line += "  " + textutil.Tilde(strings.Join(step.Files, ", "), s.userHome)
	}
	if step.Backup != "" {
		line += " (backed up)"
	}
	if words := map[model.SetupState]string{model.SetupInPlace: "in place already", model.SetupLeft: "left out", model.SetupWaits: "can't yet", model.SetupFailed: "failed"}[step.State]; words != "" {
		line += ": " + words
	}
	if step.Why != "" {
		line += ": " + textutil.Tilde(step.Why, s.userHome)
	}
	fmt.Fprintln(w, line)
}

// cliWords says of c what setup found.
func cliWords(c model.SetupCLI) []string {
	var words []string
	switch {
	case c.SignedIn == nil:
		words = append(words, cmp.Or(c.Path, "found"))
	case *c.SignedIn:
		words = append(words, "signed in")
	default:
		words = append(words, "not signed in")
	}
	if c.Open != nil && *c.Open > 0 {
		words = append(words, count(*c.Open, "session")+" open")
	}
	if c.Early {
		words = append(words, "early support")
	}
	return words
}
