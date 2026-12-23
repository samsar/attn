package cmd

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
)

// harnessesOf reads config.yaml's harnesses: section as a daemon starting
// now would. A problem in the section falls back to attn's defaults; attn
// keys check, doctor and the daemon's log report it.
func harnessesOf(h home.Home) config.Harnesses {
	cfg, _ := config.HarnessesIn(h.Config())
	return cfg
}

// claudeInstall finds Claude Code from the environment and config.yaml.
func claudeInstall(h home.Home, getenv func(string) string) (config.Install, error) {
	userHome, err := os.UserHomeDir()
	if err != nil {
		return config.Install{}, fmt.Errorf("find the home directory: %w", err)
	}
	return harnessesOf(h).Claude(getenv, userHome), nil
}

// daemonHarnesses is the harnesses the daemon runs: Claude's, and
// OpenCode's when config.yaml enables it.
func daemonHarnesses(cfg config.Harnesses, getenv func(string) string, h home.Home, userHome string, log *slog.Logger) *harness.Registry {
	hs := []harness.Harness{claudeAdapter(cfg.Claude(getenv, userHome), h, userHome, log)}
	if cfg.OpenCodeEnabled {
		cc := openCodeHere(cfg, getenv, userHome, log)
		attn, err := os.Executable()
		if err != nil {
			// With no executable to compare, Launch takes the plugin for
			// another attn's and says so as it refuses.
			log.Warn("can't find attn's own executable, so attn can't start OpenCode agents", "err", err)
		}
		cc.Attn = attn
		hs = append(hs, opencode.New(cc))
	}
	return harness.NewRegistry(hs...)
}

// hostHarnesses is the harnesses a host's node runs: Claude's and
// OpenCode's, each where the login shell finds it. Whether to take OpenCode's
// is the Mac's config.yaml's to say, so no host needs one. The plugin of an
// OpenCode agent there runs the home's bin/attn, which outlives this build:
// where attn didn't put itself, as on a host reached by a command of yours,
// there is none for it to run, and Claude's agents alone.
func hostHarnesses(cfg config.Harnesses, getenv func(string) string, h home.Home, userHome string, on *hostNode, log *slog.Logger) *harness.Registry {
	hs := []harness.Harness{claudeAdapter(cfg.Claude(getenv, userHome), h, userHome, log)}
	if on.installed {
		cc := openCodeHere(cfg, getenv, userHome, log)
		cc.OnHost, cc.UserHome, cc.Attn, cc.WorkDir, cc.Scope = true, userHome, h.Bin(), h.Path, on.openCode
		hs = append(hs, opencode.New(cc))
	}
	return harness.NewRegistry(hs...)
}

// openCodeHere configures OpenCode's adapter for this machine: the opencode
// binary cfg names (else the one on PATH), OpenCode's database and config
// paths from its environment variables, and a wait for attn's plugins to
// report. Attn, the attn whose plugin an agent it starts must run, is the
// caller's to set.
func openCodeHere(cfg config.Harnesses, getenv func(string) string, userHome string, log *slog.Logger) opencode.Config {
	return opencode.Config{
		Bin:       cfg.OpenCode(getenv, userHome).Path,
		Env:       os.Environ(),
		Database:  opencode.DatabasePath(getenv, userHome),
		ConfigDir: opencode.ConfigDir(getenv, userHome),
		Warmup:    opencode.Warmup,
		Log:       log,
	}
}

// claudeAdapter configures Claude Code's adapter. With no binary in inst
// it looks up claude on PATH at every poll. Its usage cache is in Claude's
// global config, under userHome unless CLAUDE_CONFIG_DIR says otherwise.
func claudeAdapter(inst config.Install, h home.Home, userHome string, log *slog.Logger) *claude.Adapter {
	return claude.New(claude.Config{
		ClaudeBin:  inst.Path,
		ConfigDir:  inst.Home,
		ManagedDir: claude.ManagedDir(),
		WorkDir:    h.Path,
		Env:        os.Environ(),
		Settings:   filepath.Join(inst.Home, "settings.json"),
		UsageFile:  claude.GlobalConfig(os.Getenv, userHome),
		Log:        log,
	})
}
