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
	"sync"
	"time"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/adapter/claude/settings"
	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/node/hostinstall"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// ErrHooksRefused means attn node hooks won't edit Claude's settings here:
// the error says why.
var ErrHooksRefused = errors.New("attn node hooks refused")

// startHooksWait bounds how long a start waits for an install, or another
// edit of the hooks, to end before it puts its harness's in.
const startHooksWait = 2 * time.Second

// HooksOptions configure InstallHooks, UninstallHooks and LookAtHooks.
type HooksOptions struct {
	Home home.Home
	// LoginEnv reads the login shell's environment, whose
	// CLAUDE_CONFIG_DIR names the Claude home its sessions use, whose PATH
	// finds OpenCode, and whose variables say where OpenCode's config is.
	LoginEnv func(context.Context) ([]string, error)
	// Harnesses are those whose hooks to edit, by id; none means Claude's
	// and OpenCode's.
	Harnesses []string

	lockWait time.Duration
	goos     string
	now      func() time.Time
	userHome func() (string, error)
}

func (o HooksOptions) withDefaults() HooksOptions {
	o.lockWait = cmp.Or(o.lockWait, installLockWait)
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
// runs here, and attn's plugin in the config of the OpenCode on the login
// shell's PATH, where there is one (attn node hooks install, which attn host
// add runs on a host), each running the home's bin/attn by its absolute path.
// settings.Edit backs Claude's file up into the home first and replaces it
// whole, only if Claude hasn't rewritten it meanwhile. Hooks of attn's there
// already that attn didn't put there are someone else's: they stay, and none
// are added beside them; so does a plugin folder with another attn's plugin,
// or anyone else's files. It records how each stands in install.json, under
// the install's lock; one failing leaves the other done.
func InstallHooks(ctx context.Context, o HooksOptions) (hostinstall.HookedAll, error) {
	return editHooks(ctx, o.withDefaults(), true)
}

// UninstallHooks takes attn's own hooks out of the settings file attn put
// them in, and its plugin out of OpenCode's config (attn node hooks
// uninstall, which attn host remove runs first): exactly the commands and
// files it added, nothing of anyone else's. Where attn put none, it changes
// nothing. Either way install.json records them off.
func UninstallHooks(ctx context.Context, o HooksOptions) (hostinstall.HookedAll, error) {
	return editHooks(ctx, o.withDefaults(), false)
}

// LookAtHooks says how attn's hooks stand here, as install.json records them,
// changing nothing (attn node hooks status, which attn host add asks before
// it asks you); OpenCode's only where it is on the login shell's PATH.
func LookAtHooks(ctx context.Context, o HooksOptions) (hostinstall.HookedAll, error) {
	e, err := o.withDefaults().begin(ctx)
	if err != nil {
		return hostinstall.HookedAll{}, err
	}
	path := e.rec.Settings
	if path == "" {
		if path, err = e.settingsFile(); err != nil {
			return hostinstall.HookedAll{}, err
		}
	}
	all := hostinstall.HookedAll{Path: path, Hooks: cmp.Or(e.rec.Hooks, hostinstall.HooksOff)}
	folder, err := e.openCodeConfig()
	if err != nil || folder == "" {
		return all, err
	}
	all.OpenCode = &hostinstall.Hooked{Path: opencode.PluginDir(folder), Hooks: cmp.Or(e.rec.Plugin, hostinstall.HooksOff)}
	return all, nil
}

// StartHooks is how h's node puts attn's hooks in a harness for its first
// run there (local.Served), in env, the login shell's environment.
func StartHooks(h home.Home) func(ctx context.Context, harness string, env []string) error {
	return func(ctx context.Context, harness string, env []string) error {
		o := HooksOptions{
			Home: h, Harnesses: []string{harness}, lockWait: startHooksWait,
			LoginEnv: func(context.Context) ([]string, error) { return env, nil },
		}
		put, err := InstallHooks(ctx, o)
		switch {
		case err != nil:
			return fmt.Errorf("attn's hooks didn't go in: %w", err)
		case put.OpenCode != nil && put.OpenCode.Hooks == hostinstall.HooksTheirs:
			return fmt.Errorf("%s holds a plugin this attn didn't write, which attn leaves alone: move it away, and start OpenCode again", put.OpenCode.Path)
		}
		return nil
	}
}

// hooksEdit is one edit of the hooks here: what it is asked, install.json's
// record of them, and the login shell's environment, read when first needed.
type hooksEdit struct {
	HooksOptions
	rec *hostinstall.Record
	env func() ([]string, error)
}

// begin checks that the hooks here may be edited, and reads their record.
func (o HooksOptions) begin(ctx context.Context) (*hooksEdit, error) {
	if err := o.check(); err != nil {
		return nil, err
	}
	rec := readRecord(o.Home)
	if rec == nil {
		return nil, fmt.Errorf("%w: no node is installed in %s (its node/install.json)", ErrHooksRefused, o.Home.Path)
	}
	return &hooksEdit{HooksOptions: o, rec: rec, env: sync.OnceValues(func() ([]string, error) { return o.LoginEnv(ctx) })}, nil
}

// editHooks installs or uninstalls attn's hooks, as install says.
func editHooks(ctx context.Context, o HooksOptions, install bool) (hostinstall.HookedAll, error) {
	if err := o.check(); err != nil {
		return hostinstall.HookedAll{}, err
	}
	lock, err := takeLock(o.Home.NodeInstallLock(), o.lockWait, fmt.Errorf("%w: an install runs here", ErrHooksRefused))
	if err != nil {
		return hostinstall.HookedAll{}, err
	}
	defer lock.Release() //nolint:errcheck // releasing a lock about to close; the kernel drops it anyway
	e, err := o.begin(ctx)
	if err != nil {
		return hostinstall.HookedAll{}, err
	}
	was := *e.rec
	var all hostinstall.HookedAll
	var failed []error
	if e.edits(claude.ID) {
		if all.Hooked, err = e.claudeHooks(install); err != nil {
			failed = append(failed, err)
		}
	}
	if e.edits(opencode.ID) {
		plugin := e.takePluginOut
		if install {
			plugin = e.putPluginIn
		}
		if all.OpenCode, err = plugin(); err != nil {
			failed = append(failed, err)
		}
	}
	if *e.rec != was {
		if err := writeRecord(o.Home, *e.rec); err != nil {
			failed = append(failed, err)
		}
	}
	return all, errors.Join(failed...)
}

// edits reports whether e edits harness's hooks.
func (e *hooksEdit) edits(harness string) bool {
	return len(e.Harnesses) == 0 || slices.Contains(e.Harnesses, harness)
}

// claudeHooks installs or uninstalls attn's hooks in Claude's settings.
func (e *hooksEdit) claudeHooks(install bool) (hostinstall.Hooked, error) {
	h, rec, path := e.Home, e.rec, e.rec.Settings
	if install || path == "" {
		var err error
		if path, err = e.settingsFile(); err != nil {
			return hostinstall.Hooked{}, err
		}
	}
	ours := claude.SettingsHooks(h.Bin())
	isOurs := func(command string) bool {
		return slices.ContainsFunc(ours, func(hk settings.Hook) bool { return hk.Command == command })
	}
	stand := hostinstall.HooksOff
	var edited settings.Edited
	var err error
	switch {
	case install:
		edited, err = settings.Edit(path, h.BackupsDir(), e.now(), func(doc []byte) ([]byte, error) {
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
		edited, err = settings.Edit(path, h.BackupsDir(), e.now(), func(doc []byte) ([]byte, error) {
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
	rec.Hooks, rec.Settings = stand, path
	return hostinstall.Hooked{Changed: edited.Changed, Path: path, Backup: edited.Backup, Hooks: stand}, nil
}

// putPluginIn puts attn's plugin in the config of the OpenCode on the login
// shell's PATH, nil where there is none, and takes it out of the config
// folder it was in before, if that moved.
func (e *hooksEdit) putPluginIn() (*hostinstall.Hooked, error) {
	folder, err := e.openCodeConfig()
	if err != nil || folder == "" {
		return nil, err
	}
	if e.rec.Plugin == hostinstall.HooksAttn && e.rec.PluginIn != folder {
		if _, err := e.takePluginOut(); err != nil {
			return nil, err
		}
	}
	state, changed, err := opencode.PutPlugin(folder, e.Home.Bin())
	if err != nil {
		return nil, err
	}
	e.rec.Plugin, e.rec.PluginIn = hostinstall.HooksAttn, folder
	if state != opencode.PluginCurrent {
		e.rec.Plugin = hostinstall.HooksTheirs
	}
	return &hostinstall.Hooked{Changed: changed, Path: opencode.PluginDir(folder), Hooks: e.rec.Plugin}, nil
}

// takePluginOut takes out the plugin attn put in OpenCode, nil where it put
// none or another attn's has replaced it since.
func (e *hooksEdit) takePluginOut() (*hostinstall.Hooked, error) {
	folder := e.rec.PluginIn
	if e.rec.Plugin != hostinstall.HooksAttn || folder == "" {
		return nil, nil //nolint:nilnil // nothing of attn's is there, which is no failure
	}
	out := &hostinstall.Hooked{Path: opencode.PluginDir(folder), Hooks: hostinstall.HooksOff}
	if opencode.PluginRuns(folder, e.Home.Bin()) {
		var err error
		if out.Changed, err = opencode.UninstallPlugin(folder); err != nil {
			return nil, err
		}
	}
	e.rec.Plugin = hostinstall.HooksOff
	return out, nil
}

// refreshPlugin brings the plugin attn put in OpenCode up to this build's,
// where rec says it did and it runs the home's attn still, reporting whether
// that changed it.
func refreshPlugin(h home.Home, rec *hostinstall.Record) (bool, error) {
	if rec == nil || rec.Plugin != hostinstall.HooksAttn || !opencode.PluginRuns(rec.PluginIn, h.Bin()) {
		return false, nil
	}
	_, changed, err := opencode.PutPlugin(rec.PluginIn, h.Bin())
	return changed, err
}

// openCodeConfig is the config folder of the OpenCode the login shell runs,
// "" where it finds none.
func (e *hooksEdit) openCodeConfig() (string, error) {
	env, err := e.env()
	if err != nil {
		return "", fmt.Errorf("read the login shell's environment, for its OpenCode: %w", err)
	}
	if len(tmux.OnPath(lookupEnv(env, "PATH"), "opencode")) == 0 {
		return "", nil
	}
	userHome, err := e.userHome()
	if err != nil {
		return "", fmt.Errorf("find the home directory: %w", err)
	}
	return opencode.ConfigDir(func(name string) string { return lookupEnv(env, name) }, userHome), nil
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
func (e *hooksEdit) settingsFile() (string, error) {
	env, err := e.env()
	if err != nil {
		return "", fmt.Errorf("read the login shell's environment, for its CLAUDE_CONFIG_DIR: %w", err)
	}
	userHome, err := e.userHome()
	if err != nil {
		return "", fmt.Errorf("find the home directory: %w", err)
	}
	dir := filepath.Join(userHome, ".claude")
	if d := lookupEnv(env, config.ClaudeHomeEnv); filepath.IsAbs(d) {
		dir = d
	}
	return filepath.Join(dir, "settings.json"), nil
}
