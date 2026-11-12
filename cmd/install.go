package cmd

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/adapter/claude/settings"
	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
)

func newInstallCmd(d deps) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install attn into Claude Code, and OpenCode where config.yaml enables it",
		Args:  cobra.NoArgs,
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "hooks",
		Short: "Have Claude Code, and OpenCode, tell attn what each session does",
		Long: `Add attn's hooks to Claude Code's user settings (settings.json, in
CLAUDE_CONFIG_DIR or ~/.claude): each runs this attn by the absolute path it
has on your PATH, so no session's PATH can choose another attn. Every other
key and hook in the file stays as it was, the file is backed up into the
attn home first, and it is replaced whole, only if Claude hasn't rewritten
it meanwhile. Running sessions pick the hooks up by themselves.
attn uninstall hooks takes them out exactly.

Where config.yaml enables OpenCode (harnesses: opencode: enabled: true),
also write attn's plugin into OpenCode's config folder (plugins/attn, in
OPENCODE_CONFIG_DIR or ~/.config/opencode): a folder of attn's alone,
whose two files run attn hook opencode by this attn's path. OpenCode's
server loads it at once; each TUI at its next start.`,
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error { return installHooks(d) },
	})
	return cmd
}

func newUninstallCmd(d deps) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "uninstall",
		Short: "Take attn out of Claude Code",
		Args:  cobra.NoArgs,
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "hooks",
		Short: "Remove attn's hooks from Claude Code's settings, and attn's plugin from OpenCode",
		Long: `Remove every attn hook from Claude Code's user settings, and nothing else:
the file comes back byte for byte as it was before attn install hooks, with
whatever changed in it since. attn's settings backups in the attn home are
removed when it finishes.

Remove attn's plugin from OpenCode's config folder too, whether or not
config.yaml enables OpenCode now: the files attn wrote, then the plugins
folder its install made, once empty.`,
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error { return uninstallHooks(d) },
	})
	return cmd
}

// errNotOnPath: Claude's hooks would run an attn that is missing or isn't
// this one. The error says how to fix it; attn never edits PATH.
var errNotOnPath = errors.New("attn isn't on your PATH")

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
	path, err := settingsPath(d, h)
	if err != nil {
		return err
	}
	if err := h.Ensure(slog.Default()); err != nil {
		return err
	}
	edited, err := settings.Edit(path, h.BackupsDir(), d.now(), func(b []byte) ([]byte, error) {
		return addAttnHooks(b, attn)
	})
	if err != nil {
		return err
	}
	if !edited.Changed {
		fmt.Fprintf(d.stdout, "attn: hooks already installed in %s\n", path)
		return installPlugin(d, h, attn)
	}
	fmt.Fprintf(d.stdout, "attn: installed hooks for %d events in %s%s\n", len(claude.Hooks), path, backedUp(edited))
	fmt.Fprintln(d.stdout, "Running Claude sessions pick them up by themselves; attn uninstall hooks takes them out.")
	if note := homeNote(h, "the hooks report", "each Claude session's environment"); note != "" {
		fmt.Fprintln(d.stderr, "attn: "+note)
	}
	return installPlugin(d, h, attn)
}

// installPlugin writes attn's plugin into OpenCode's config folder when
// config.yaml enables OpenCode. Like Claude's hooks, the plugin runs attn
// by this absolute path, which must be this one (attnOnPath).
func installPlugin(d deps, h home.Home, attn string) error {
	if !harnessesOf(h).OpenCodeEnabled {
		return nil
	}
	files, err := opencode.PluginFiles(attn)
	if err != nil {
		return err
	}
	config, err := openCodeConfig(d)
	if err != nil {
		return err
	}
	changed, err := opencode.InstallPlugin(config, files)
	switch {
	case err != nil:
		return err
	case !changed:
		fmt.Fprintf(d.stdout, "attn: its plugin already installed in %s\n", opencode.PluginDir(config))
	default:
		fmt.Fprintf(d.stdout, "attn: installed its plugin in %s\n", opencode.PluginDir(config))
		fmt.Fprintln(d.stdout, "OpenCode's server loads it at once, each OpenCode TUI at its next start; attn uninstall hooks takes it out.")
		if note := homeNote(h, "its plugin in OpenCode reports", "OpenCode's environment"); note != "" {
			fmt.Fprintln(d.stderr, "attn: "+note)
		}
	}
	return nil
}

// uninstallPlugin removes attn's plugin whatever config.yaml now says of
// OpenCode.
func uninstallPlugin(d deps) error {
	config, err := openCodeConfig(d)
	if err != nil {
		return err
	}
	removed, err := opencode.UninstallPlugin(config)
	switch {
	case err != nil:
		return err
	case removed:
		fmt.Fprintf(d.stdout, "attn: removed its plugin from %s\n", opencode.PluginDir(config))
	}
	return nil
}

func openCodeConfig(d deps) (string, error) {
	userHome, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find the home directory: %w", err)
	}
	return opencode.ConfigDir(d.getenv, userHome), nil
}

// homeNote warns when h isn't the attn home that what reports to, since
// it runs in env, where ATTN_HOME is normally unset.
func homeNote(h home.Home, what, env string) string {
	def, err := home.Default()
	if err != nil || h.Path == def.Path {
		return ""
	}
	return what + " to the attn home of " + env + ", ~/.attn unless it sets ATTN_HOME, not to " + h.Path
}

func uninstallHooks(d deps) error {
	h, err := home.Resolve()
	if err != nil {
		return err
	}
	path, err := settingsPath(d, h)
	if err != nil {
		return err
	}
	isHome := h.Check() == nil
	backupDir := h.BackupsDir()
	if !isHome {
		// Not an attn home: don't write into its backups or prune its
		// files. The uninstall's own copy goes to a temporary folder and
		// is removed with it.
		temp, err := os.MkdirTemp("", "attn-settings-")
		if err != nil {
			return fmt.Errorf("make a temporary settings backup folder: %w", err)
		}
		defer func() { _ = os.RemoveAll(temp) }()
		backupDir = temp
	}
	edited, err := settings.Edit(path, backupDir, d.now(), func(b []byte) ([]byte, error) {
		return settings.RemoveHooks(b, claude.IsHookCommand)
	})
	if err != nil {
		return err
	}
	if isHome {
		if err := settings.RemoveBackups(h.BackupsDir()); err != nil {
			fmt.Fprintf(d.stderr, "attn: couldn't remove attn's settings backups: %v\n", err)
		}
	}
	if !edited.Changed {
		fmt.Fprintf(d.stdout, "attn: no attn hooks in %s\n", path)
		return uninstallPlugin(d)
	}
	fmt.Fprintf(d.stdout, "attn: removed attn's hooks from %s\n", path)
	return uninstallPlugin(d)
}

func backedUp(e settings.Edited) string {
	if e.Backup == "" {
		return ""
	}
	return " (backed up to " + e.Backup + ")"
}

// addAttnHooks replaces attn's hooks, including ones an older attn wrote
// with attn on PATH, with the absolute-path forms: install must not leave
// both behind to run twice.
func addAttnHooks(doc []byte, attn string) ([]byte, error) {
	doc, err := settings.RemoveHooks(doc, claude.IsHookCommand)
	if err != nil {
		return nil, err
	}
	return settings.AddHooks(doc, attnHooks(attn))
}

// attnHooks is attn's hooks with attn at path, the absolute file Claude
// runs for each event.
func attnHooks(attn string) []settings.Hook {
	hooks := make([]settings.Hook, 0, len(claude.Hooks))
	for _, h := range claude.Hooks {
		hooks = append(hooks, settings.Hook{Event: h.Event, Command: claude.HookCommandAt(h.Event, attn), Async: h.Async, Timeout: h.Timeout})
	}
	return hooks
}

// settingsPath is the Claude settings file attn's hooks go in, in the
// Claude home the daemon of h uses.
func settingsPath(d deps, h home.Home) (string, error) {
	inst, err := claudeInstall(h, d.getenv)
	if err != nil {
		return "", err
	}
	return filepath.Join(inst.Home, "settings.json"), nil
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
	return fmt.Sprintf("Add %s to PATH in your shell's startup file, then start Claude sessions from a new terminal", filepath.Dir(exe))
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
