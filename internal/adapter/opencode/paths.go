package opencode

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
)

// OpenCode's paths are resolved as OpenCode resolves them
// (packages/cli/src/database-path.ts and packages/util/src/global.ts at
// v2.1.0). Its version is read from its executable's path, never by running
// it: even --version and --help append to OpenCode's log.

// The variables that move OpenCode's database and config folder.
const (
	DatabaseEnv  = "OPENCODE_DB"
	ConfigDirEnv = "OPENCODE_CONFIG_DIR"
)

// placeEnv are the variables that say where OpenCode keeps its database,
// config and running server's address.
var placeEnv = []string{DatabaseEnv, ConfigDirEnv, "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"}

// Kind is OpenCode as attn knows it whether or not one runs.
var Kind = harness.Kind{
	ID:    ID,
	Env:   harness.Env{Places: placeEnv, Session: func(name string) bool { return name == sessionEnv }},
	Hooks: pluginHooks{},
	// It starts OpenCode's shared server, which must keep nothing of attn's.
	SignIn: harness.SignIn{Args: []string{"auth", "login"}, Env: func(_ context.Context, q harness.Asking) []string { return ServerEnv(q.Env) }},
}

// DatabasePath is OpenCode's database: OPENCODE_DB (relative to the data
// folder), else opencode.db in $XDG_DATA_HOME/opencode or
// ~/.local/share/opencode; "" for an in-memory database.
func DatabasePath(getenv func(string) string, userHome string) string {
	data := filepath.Join(xdg(getenv, "XDG_DATA_HOME", userHome, ".local", "share"), "opencode")
	switch name := getenv(DatabaseEnv); {
	case name == ":memory:":
		return ""
	case name == "":
		return filepath.Join(data, "opencode.db")
	case filepath.IsAbs(name):
		return filepath.Clean(name)
	default:
		return filepath.Join(data, name)
	}
}

// ConfigDir is OpenCode's config folder, where attn's plugin goes:
// OPENCODE_CONFIG_DIR, else $XDG_CONFIG_HOME/opencode, else
// ~/.config/opencode.
func ConfigDir(getenv func(string) string, userHome string) string {
	if dir := getenv(ConfigDirEnv); dir != "" {
		return filepath.Clean(dir)
	}
	return filepath.Join(xdg(getenv, "XDG_CONFIG_HOME", userHome, ".config"), "opencode")
}

// xdg is the folder the XDG variable name sets, if absolute (as the XDG
// spec requires); else def below userHome.
func xdg(getenv func(string) string, name, userHome string, def ...string) string {
	if dir := getenv(name); filepath.IsAbs(dir) {
		return filepath.Clean(dir)
	}
	return filepath.Join(append([]string{userHome}, def...)...)
}

// InstalledVersion is the version of the OpenCode at path, following
// Homebrew's link to …/Cellar/opencode/<version>/bin/opencode; "" for any
// other install.
func InstalledVersion(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	return VersionOfPath(resolved)
}

// VersionOfPath is the version a Homebrew Cellar path
// (…/Cellar/opencode/2.1.0/bin/opencode) names; "" for any other path.
func VersionOfPath(executable string) string {
	bin := filepath.Dir(executable)
	v := filepath.Dir(bin)
	if filepath.Base(executable) != "opencode" || filepath.Base(bin) != "bin" || filepath.Base(filepath.Dir(v)) != "opencode" {
		return ""
	}
	if version := filepath.Base(v); model.IsVersion(version) {
		return version
	}
	return ""
}

// V2 reports whether version is OpenCode 2 or later, the only OpenCode
// attn supports; false if it can't tell.
func V2(version string) bool {
	order, ok := model.CompareVersions(version, "2.0.0")
	return ok && order >= 0
}

// subcommands are OpenCode's commands (packages/cli/src/commands/
// commands.ts at v2.5.1), none of which runs the TUI.
var subcommands = []string{
	"acp", "api", "auth", "debug", "login", "machine", "mcp", "mini", "models", "pair", "plugin", "reload",
	"run", "serve", "service", "session", "stats", "uninstall", "update", "upgrade",
}

// valued are OpenCode's options that may take their value as the next
// argument.
var valued = []string{"--session", "-s", "--prompt", "-p", "--server", "--log-level", "--completions"}

// Matches reports whether argv is an OpenCode TUI's command line: opencode
// with no subcommand, though perhaps a folder to start in.
func Matches(argv []string) bool {
	if len(argv) == 0 || filepath.Base(argv[0]) != "opencode" {
		return false
	}
	for i := 1; i < len(argv); i++ {
		arg := argv[i]
		switch {
		case slices.Contains(valued, arg):
			i++
		case strings.HasPrefix(arg, "-"):
		default:
			return !slices.Contains(subcommands, arg)
		}
	}
	return true
}

// TUI is an OpenCode TUI running on this machine.
type TUI struct {
	PID   int
	Start time.Time
	TTY   string
}

// FindTUIs lists the running OpenCode TUIs: processes named opencode whose
// command line Matches. A process that ends while being read is skipped.
func FindTUIs(procs func() ([]platform.Proc, error), args func(int) ([]string, error), info func(int) (platform.Proc, error)) ([]TUI, error) {
	all, err := procs()
	if err != nil {
		return nil, fmt.Errorf("list the processes: %w", err)
	}
	var out []TUI
	for _, p := range all {
		if p.Comm != "opencode" {
			continue
		}
		argv, err := args(p.PID)
		if err != nil || !Matches(argv) {
			continue
		}
		full, err := info(p.PID)
		if err != nil {
			continue
		}
		out = append(out, TUI{PID: p.PID, Start: full.Start, TTY: full.TTY})
	}
	return out, nil
}
