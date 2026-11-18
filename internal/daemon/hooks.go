package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/adapter/claude/settings"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/node/hostinstall"
)

// ErrHooksRefused means attn node hooks won't edit Claude's settings here:
// the error says why.
var ErrHooksRefused = errors.New("attn node hooks refused")

// HooksOptions configure InstallHooks and UninstallHooks.
type HooksOptions struct {
	Home home.Home
	// LoginEnv reads the login shell's environment, whose
	// CLAUDE_CONFIG_DIR names the Claude home its sessions use.
	LoginEnv func(context.Context) ([]string, error)

	goos     string
	now      func() time.Time
	userHome func() (string, error)
}

func (o HooksOptions) withDefaults() HooksOptions {
	o.goos = cmp.Or(o.goos, runtime.GOOS)
	if o.now == nil {
		o.now = time.Now
	}
	if o.userHome == nil {
		o.userHome = os.UserHomeDir
	}
	return o
}

// InstallHooks puts attn's hooks in the settings file of the Claude that
// runs here (attn node hooks install, which attn host add runs on a host),
// each command running the home's bin/attn by its absolute path:
// settings.Edit backs the file up into the home first and replaces it
// whole, only if Claude hasn't rewritten it meanwhile. Hooks of attn's
// there already that attn didn't put there are someone else's: they stay,
// and none are added beside them. It records how the hooks stand in
// install.json, under the install's lock.
func InstallHooks(ctx context.Context, o HooksOptions) (hostinstall.Hooked, error) {
	return editHooks(ctx, o.withDefaults(), true)
}

// UninstallHooks takes attn's own hooks out of the settings file attn put
// them in (attn node hooks uninstall, which attn host remove runs first):
// exactly the commands it added, nothing of anyone else's. Where attn put
// none, it changes nothing. Either way install.json records them off.
func UninstallHooks(ctx context.Context, o HooksOptions) (hostinstall.Hooked, error) {
	return editHooks(ctx, o.withDefaults(), false)
}

// editHooks installs or uninstalls attn's hooks, as install says.
func editHooks(ctx context.Context, o HooksOptions, install bool) (hostinstall.Hooked, error) {
	h := o.Home
	if err := o.check(); err != nil {
		return hostinstall.Hooked{}, err
	}
	lock, err := takeLock(h.NodeInstallLock(), installLockWait, fmt.Errorf("%w: an install runs here", ErrHooksRefused))
	if err != nil {
		return hostinstall.Hooked{}, err
	}
	defer lock.Release() //nolint:errcheck // releasing a lock about to close; the kernel drops it anyway
	rec := readRecord(h)
	if rec == nil {
		return hostinstall.Hooked{}, fmt.Errorf("%w: no node is installed in %s (its node/install.json)", ErrHooksRefused, h.Path)
	}
	path := rec.Settings
	if install || path == "" {
		if path, err = o.settingsFile(ctx); err != nil {
			return hostinstall.Hooked{}, err
		}
	}
	ours := claude.SettingsHooks(h.Bin())
	isOurs := func(command string) bool {
		return slices.ContainsFunc(ours, func(hk settings.Hook) bool { return hk.Command == command })
	}
	stand := hostinstall.HooksOff
	var edited settings.Edited
	switch {
	case install:
		edited, err = settings.Edit(path, h.BackupsDir(), o.now(), func(doc []byte) ([]byte, error) {
			theirs, err := settings.Inspect(doc, func(c string) bool { return claude.IsHookCommand(c) && !isOurs(c) })
			if err != nil {
				return nil, err
			}
			if stand = hostinstall.HooksAttn; len(theirs.Events) > 0 {
				stand = hostinstall.HooksTheirs
				return doc, nil
			}
			return settings.AddHooks(doc, ours)
		})
	case rec.Hooks == hostinstall.HooksAttn:
		edited, err = settings.Edit(path, h.BackupsDir(), o.now(), func(doc []byte) ([]byte, error) {
			return settings.RemoveHooks(doc, isOurs)
		})
	}
	if err != nil {
		return hostinstall.Hooked{}, err
	}
	if !install && rec.Hooks != hostinstall.HooksAttn && rec.Hooks != "" {
		// Theirs, or off: nothing of attn's to take out, and theirs stay as
		// theirs.
		stand = rec.Hooks
	}
	if rec.Hooks != stand || rec.Settings != path {
		rec.Hooks, rec.Settings = stand, path
		if err := writeRecord(h, *rec); err != nil {
			return hostinstall.Hooked{}, err
		}
	}
	return hostinstall.Hooked{Changed: edited.Changed, Path: path, Backup: edited.Backup, Hooks: stand}, nil
}

// check refuses on macOS, where attn install hooks edits the settings, and
// in a home that isn't attn's or is a daemon's.
func (o HooksOptions) check() error {
	if o.goos == "darwin" {
		return fmt.Errorf("%w: on a Mac, attn install hooks puts attn's hooks in", ErrHooksRefused)
	}
	if err := o.Home.Check(); err != nil {
		return fmt.Errorf("%w: %w", ErrHooksRefused, err)
	}
	if _, err := os.Stat(o.Home.DB()); err == nil {
		return fmt.Errorf("%w: %s is a daemon's home (attn.db): attn install hooks puts its hooks in there", ErrHooksRefused, o.Home.Path)
	}
	return nil
}

// settingsFile is the settings file of the Claude the login shell runs:
// in its CLAUDE_CONFIG_DIR, else ~/.claude.
func (o HooksOptions) settingsFile(ctx context.Context) (string, error) {
	env, err := o.LoginEnv(ctx)
	if err != nil {
		return "", fmt.Errorf("read the login shell's environment, for its CLAUDE_CONFIG_DIR: %w", err)
	}
	userHome, err := o.userHome()
	if err != nil {
		return "", fmt.Errorf("find the home directory: %w", err)
	}
	dir := filepath.Join(userHome, ".claude")
	if d := lookupEnv(env, config.ClaudeHomeEnv); filepath.IsAbs(d) {
		dir = d
	}
	return filepath.Join(dir, "settings.json"), nil
}
