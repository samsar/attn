package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/adapter/antigravity"
	"github.com/samsar/attn/internal/adapter/codex"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/hookfile"
	"github.com/samsar/attn/internal/loginitem"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/setup"
)

func newInstallCmd(d deps) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install attn into Claude Code, OpenCode, Codex and Antigravity, those installed here",
		Args:  cobra.NoArgs,
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "hooks",
		Short: "Have Claude Code, OpenCode, Codex and Antigravity tell attn what each session does",
		Long: `Add attn's hooks to Claude Code's user settings (settings.json, in
CLAUDE_CONFIG_DIR or ~/.claude): each runs this attn by the absolute path it
has on your PATH, so no session's PATH can choose another attn. Every other
key and hook in the file stays as it was, the file is backed up into the
attn home first, and it is replaced whole, only if Claude hasn't rewritten
it meanwhile. Running sessions pick the hooks up by themselves.
attn uninstall hooks takes them out exactly.

It does so in each of the four that is installed, unless config.yaml turns
it off (harnesses: codex: enabled: false).

For OpenCode, it writes attn's plugin into OpenCode's config folder (plugins/attn, in
OPENCODE_CONFIG_DIR or ~/.config/opencode): a folder of attn's alone,
whose two files run attn hook opencode by this attn's path. OpenCode's
server loads it at once; each TUI at its next start.

For Codex, it adds attn's hooks to its hooks.json (in CODEX_HOME or ~/.codex), after every
other hook there. Codex runs none of them until you say it may: run codex,
then /hooks, and trust attn's.

For Antigravity, it writes attn's plugin into its CLI's home
(~/.gemini/config/plugins/attn), a folder of attn's alone. It needs agy
1.6.3 or later, run once. A session takes it up from its next prompt.`,
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error { return installHooks(d) },
	})
	return cmd
}

func newUninstallCmd(d deps) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "uninstall",
		Short: "Take attn out of this machine: its hooks, its start at login and its daemon",
		Long: `Take out what attn setup put in place: attn's hooks in every coding agent's
CLI, its start at login, and attn's tools (attn mcp) where setup gave them;
then stop the daemon. It asks first; --yes answers for you.

The agents attn hosts go on running in its tmux, and attn's own folder stays,
with your history, your library and config.yaml. It ends by saying how to
remove both, and attn itself.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return uninstallAll(cmd.Context(), d, yes) },
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "don't ask")
	cmd.AddCommand(&cobra.Command{
		Use:   "hooks",
		Short: "Remove attn's hooks from Claude Code and Codex, and attn's plugins from OpenCode and Antigravity",
		Long: `Remove every attn hook from Claude Code's user settings, and nothing else:
the file comes back byte for byte as it was before attn install hooks, with
whatever changed in it since. attn's settings backups in the attn home are
removed when it finishes.

Remove attn's plugin from OpenCode's config folder too, whether or not
OpenCode is installed now: the files attn wrote, then the plugins
folder its install made, once empty. attn's hooks come out of Codex's
hooks.json likewise, and every other hook there stays where it was. A
plugin of attn's comes out of Antigravity (~/.gemini/config/plugins/attn),
and a folder of that name that is anyone else's stays.`,
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error { return uninstallHooks(d) },
	})
	return cmd
}

// errNotOnPath: Claude's hooks would run an attn that is missing or isn't
// this one. The error says how to fix it; attn never edits PATH.
var errNotOnPath = errors.New("attn isn't on your PATH")

// installHooks puts attn's hooks in each harness attn runs that is installed, or
// that config.yaml names, in order; one that refuses them leaves the others done,
// and one attn found by itself that has never run is no failure. They run attn by the
// absolute path it has on PATH, which must be this one (attnOnPath).
func installHooks(d deps) error {
	onPath, err := attnOnPath(d)
	if err != nil {
		return fmt.Errorf("%w; then run attn install hooks again", err)
	}
	attn, err := filepath.Abs(onPath.Path)
	if err != nil {
		return fmt.Errorf("find attn's path for its hooks: %w", err)
	}
	h, err := home.Resolve()
	if err != nil {
		return err
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("find the home directory: %w", err)
	}
	if err := h.Ensure(slog.Default()); err != nil {
		return err
	}
	cfg, read := config.HarnessesIn(h.Config())
	if !read {
		return fmt.Errorf("%s: attn can't read its harnesses:, which may turn some off, so it puts no hooks anywhere: attn keys check says what is wrong", h.Config())
	}
	s := settingUp{d: d, h: h, userHome: userHome, cfg: cfg, attn: attn}
	var failed []error
	found := false
	for _, k := range adapter.Kinds {
		if !hooksGoIn(d, cfg, k, userHome) {
			continue
		}
		found = true
		edit, err := s.put(k)
		switch {
		case !cfg.Names(k.ID) && (errors.Is(err, antigravity.ErrNoHome) || errors.Is(err, antigravity.ErrTooOld) || errors.Is(err, codex.ErrNoHome)):
			fmt.Fprintf(d.stdout, "attn: nothing put in %s yet: %v\n", model.HarnessWord(k.ID), err)
			continue
		case err != nil:
			failed = append(failed, err)
			continue
		}
		sayEdit(d, h, edit)
	}
	if !found {
		return errors.New(noneFound(cfg) + "; then run attn install hooks again")
	}
	return errors.Join(failed...)
}

// hooksGoIn reports whether attn install hooks puts attn's hooks in k: it is
// installed, config.yaml names it, or it has a home here, as a claude that is
// your shell's alias alone does.
func hooksGoIn(d deps, cfg config.Harnesses, k harness.Kind, userHome string) bool {
	known, _ := config.HarnessOf(k.ID)
	if !cfg.Runs(k.ID) {
		return false
	}
	if cfg.Names(k.ID) || cfg.Finds(k.ID, d.getenv, d.lookPath) {
		return true
	}
	if !known.Always {
		return false
	}
	_, err := os.Stat(cfg.Install(k.ID, d.getenv, userHome).Home)
	return err == nil
}

// siteHere is where attn's hooks go in k on this Mac.
func siteHere(d deps, cfg config.Harnesses, k harness.Kind, userHome string) harness.Site {
	s := harness.Site{In: k.Hooks.In(harness.Place{Getenv: d.getenv, UserHome: userHome}), Now: d.now()}
	if inst := cfg.Install(k.ID, d.getenv, userHome); inst.Path != "" {
		s.Bin = inst.Path
	} else if found, err := d.lookPath(inst.Command); err == nil {
		s.Bin = found
	}
	return s
}

// sayEdit prints what an edit of a harness's hooks did, and warns where they
// report to an attn home other than h.
func sayEdit(d deps, h home.Home, edit harness.Edit) {
	if edit.Did != "" {
		fmt.Fprintln(d.stdout, "attn: "+edit.Did)
	}
	if edit.Next != "" {
		fmt.Fprintln(d.stdout, edit.Next)
	}
	if def, err := home.Default(); edit.Reports != "" && err == nil && h.Path != def.Path {
		fmt.Fprintf(d.stderr, "attn: %s, ~/.attn unless it sets ATTN_HOME, not to %s\n", edit.Reports, h.Path)
	}
}

// uninstallHooks takes attn's hooks out of every harness, whatever config.yaml
// now says of it; one it can't edit leaves the others done.
func uninstallHooks(d deps) error {
	h, err := home.Resolve()
	if err != nil {
		return err
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("find the home directory: %w", err)
	}
	isHome := h.Check() == nil
	backups := h.BackupsDir()
	if !isHome {
		// Not an attn home: don't write into its backups or prune its
		// files. The uninstall's own copy goes to a temporary folder and
		// is removed with it.
		temp, err := os.MkdirTemp("", "attn-settings-")
		if err != nil {
			return fmt.Errorf("make a temporary settings backup folder: %w", err)
		}
		defer func() { _ = os.RemoveAll(temp) }()
		backups = temp
	}
	cfg := harnessesOf(h)
	var failed []error
	for _, k := range adapter.Kinds {
		s := siteHere(d, cfg, k, userHome)
		s.Backups = backups
		edit, err := k.Hooks.Take(s)
		if err != nil {
			failed = append(failed, err)
			continue
		}
		if isHome && !model.HarnessFactsOf(k.ID).Plugin {
			if err := hookfile.RemoveBackups(backups, s.In); err != nil {
				fmt.Fprintf(d.stderr, "attn: couldn't remove attn's settings backups: %v\n", err)
			}
		}
		sayEdit(d, h, edit)
	}
	if isHome {
		if err := setup.Change(h, func(a *setup.Answers) { a.Hooks = nil }); err != nil {
			failed = append(failed, err)
		}
	}
	return errors.Join(failed...)
}

// uninstallAll takes out what attn setup put in place; a part that fails
// leaves the others done.
func uninstallAll(ctx context.Context, d deps, yes bool) error {
	h, err := home.Resolve()
	if err != nil {
		return err
	}
	if err := d.confirm("Take out attn's hooks, stop starting it at login, and stop its daemon?", yes, "attn uninstall"); err != nil {
		return err
	}
	answers, _ := setup.Read(h) // unread, it says only what attn gave its tools to
	hosted := 0
	if l, err := d.tmux(h).List(ctx); err == nil {
		hosted = len(l.Sessions)
	}
	var failed []error
	if err := uninstallHooks(d); err != nil {
		failed = append(failed, err)
	}
	if s, err := d.settingUp(); err == nil {
		for _, id := range answers.MCP {
			if err := s.runOf(ctx, id, "mcp", "remove", "attn"); err != nil {
				failed = append(failed, fmt.Errorf("take attn's tools out of %s: %w", setupName(id), err))
				continue
			}
			fmt.Fprintf(d.stdout, "attn: took attn's tools out of %s\n", setupName(id))
		}
	}
	switch removed, err := d.uninstall(ctx, h); {
	case errors.Is(err, loginitem.ErrNoSession):
	case err != nil:
		failed = append(failed, err)
	case removed:
		fmt.Fprintln(d.stdout, "attn: it no longer starts at login")
	}
	switch pid, err := d.stopDaemon(ctx, h); {
	case err != nil:
		failed = append(failed, err)
	case pid != 0:
		fmt.Fprintf(d.stdout, "attn: stopped the daemon (pid %d)\n", pid)
	}
	if h.Check() == nil {
		if err := setup.Change(h, func(a *setup.Answers) { a.MCP, a.Linger = nil, false }); err != nil {
			failed = append(failed, err)
		}
	}
	if hosted > 0 {
		fmt.Fprintf(d.stdout, "%s attn hosts still run in its tmux: tmux -S %s attach shows them, and any attn command brings attn back.\n",
			count(hosted, "agent"), filepath.Join(h.Tmux(), "sock"))
	}
	if answers.Linger {
		fmt.Fprintln(d.stdout, "Lingering, which setup turned on, stays on, as other services of yours may count on it: loginctl disable-linger turns it off.")
	}
	fmt.Fprintf(d.stdout, "Left: attn's own folder, %s, with your history, your library and config.yaml; and attn itself: %s removes it.\n", h.Path, d.installedBy().remove)
	return errors.Join(failed...)
}

// attnOnPath returns attn on PATH, the absolute file install writes into
// Claude's hooks, or fails unless it is this attn: another may not know
// attn hook, and a missing one leaves every session's hooks doing nothing.
func attnOnPath(d deps) (model.Executable, error) {
	self, err := d.self()
	if err != nil {
		return model.Executable{}, err
	}
	onPath, found := whichAttn(d)
	switch {
	case !found:
		return model.Executable{}, fmt.Errorf("%w, the file attn's hooks run. %s", errNotOnPath, putOnPath(d, self.Path))
	case !onPath.SameFile(self):
		return model.Executable{}, fmt.Errorf("%w as this one: attn on your PATH is %s, and this is %s, so attn install hooks has no stable path to write. "+
			"Run that one's attn install hooks, or put this one first on your PATH", errNotOnPath, onPath.Path, self.Path)
	}
	return onPath, nil
}

// checkOnPath reports whether attnOnPath finds this attn, for doctor.
func checkOnPath(d deps) error {
	_, err := attnOnPath(d)
	return err
}

// putOnPath says how to put exe on PATH: a link in a directory of yours
// already on it, which every session picks up at its next hook; else add
// exe's directory to PATH, which only new sessions see.
func putOnPath(d deps, exe string) string {
	if dir := linkDir(d.getenv("PATH")); dir != "" {
		return fmt.Sprintf("Link this one there: ln -s %s %s", exe, filepath.Join(dir, "attn"))
	}
	return fmt.Sprintf("Add %s to PATH in your shell's startup file, then start %s sessions from a new terminal", filepath.Dir(exe), harnessesHere(d))
}

// harnessesHere names the harnesses attn's hooks go in here (hooksGoIn), Claude
// where there is none: Claude, or Claude and OpenCode.
func harnessesHere(d deps) string {
	var cfg config.Harnesses // attn's defaults, with no home to read
	if h, err := home.Resolve(); err == nil {
		cfg = harnessesOf(h)
	}
	var names []string
	userHome, _ := os.UserHomeDir()
	for _, k := range adapter.Kinds {
		if hooksGoIn(d, cfg, k, userHome) {
			names = append(names, model.HarnessWord(k.ID))
		}
	}
	if len(names) == 0 {
		return model.HarnessWord(model.HarnessClaude)
	}
	return inWords(names)
}

// inWords lists names in a sentence: a, b and c.
func inWords(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	last := len(names) - 1
	return strings.Join(names[:last], ", ") + " and " + names[last]
}

// linkDir is ~/.local/bin (where Claude installs itself), or else ~/bin,
// whichever is on path first; "" for neither. Other directories on PATH
// are often managed by another tool (asdf's shims, pyenv, cargo,
// node_modules), which may wipe or be shadowed by a link of ours.
func linkDir(path string) string {
	userHome, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	onPath := map[string]bool{}
	for _, dir := range filepath.SplitList(path) {
		onPath[filepath.Clean(dir)] = true
	}
	for _, dir := range []string{filepath.Join(userHome, ".local", "bin"), filepath.Join(userHome, "bin")} {
		if info, err := os.Stat(dir); onPath[dir] && err == nil && info.IsDir() {
			return dir
		}
	}
	return ""
}

// whichAttn is the attn on PATH, identified on disk, and whether there is
// one.
func whichAttn(d deps) (model.Executable, bool) {
	path, err := d.lookPath("attn")
	if err != nil {
		return model.Executable{}, false
	}
	exe, err := executable.At(path)
	if err != nil {
		return model.Executable{Path: path}, false
	}
	return exe, true
}
