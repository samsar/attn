package cmd

import (
	"log/slog"
	"os"
	"path/filepath"
	"slices"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/adapter/antigravity"
	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/adapter/codex"
	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
)

// harnessesOf reads config.yaml's harnesses: section as a daemon starting
// now would. A problem in the section falls back to attn's defaults; attn
// keys check, doctor and the daemon's log report it.
func harnessesOf(h home.Home) config.Harnesses {
	cfg, _ := config.HarnessesIn(h.Config())
	return cfg
}

// harnessIDs is the ids of the harnesses cfg has attn run, in its order.
func harnessIDs(cfg config.Harnesses) []string {
	return slices.DeleteFunc(adapter.Kinds.IDs(), func(id string) bool { return !cfg.Runs(id) })
}

// harnessesThere is config.yaml's harnesses as attn takes them from hosts
// (config.Harnesses.Here).
func (d deps) harnessesThere(h home.Home) config.Harnesses {
	return harnessesOf(h).Here(d.getenv, d.lookPath)
}

// noneFound says that no harness cfg has attn run is installed.
func noneFound(cfg config.Harnesses) string { return model.NoneInstalledWords(harnessIDs(cfg)) }

// daemonHarnesses is the harnesses the daemon runs: Claude's, and each other
// unless config.yaml turns it off. One that isn't installed is in there too, for
// the day it is.
func daemonHarnesses(cfg config.Harnesses, getenv func(string) string, h home.Home, userHome string, log *slog.Logger) *harness.Registry {
	hs := []harness.Harness{claudeAdapter(cfg.Install(claude.ID, getenv, userHome), h, userHome, false, log)}
	if cfg.Runs(opencode.ID) {
		cc := openCodeHere(cfg, getenv, h, userHome, false, log)
		attn, err := executable.Path()
		if err != nil {
			// With no executable to compare, Launch takes the plugin for
			// another attn's and says so as it refuses.
			log.Warn("can't find attn's own executable, so attn can't start OpenCode agents", "err", err)
		}
		cc.Attn = attn
		hs = append(hs, opencode.New(cc))
	}
	if cfg.Runs(codex.ID) {
		inst := cfg.Install(codex.ID, getenv, userHome)
		hs = append(hs, codex.New(codex.Config{
			Bin: inst.Path, Home: inst.Home, User: os.Getuid(), Env: completing(false)(codex.ID, adapter.Kinds.Scrub(os.Environ())), Log: log,
		}))
	}
	if cfg.Runs(antigravity.ID) {
		inst := cfg.Install(antigravity.ID, getenv, userHome)
		hs = append(hs, antigravity.New(antigravity.Config{
			Bin: inst.Path, Home: inst.Home, UID: os.Getuid(),
			Env: completing(false)(antigravity.ID, adapter.Kinds.Scrub(os.Environ())), UsageHome: h.Agy(), Log: log,
		}))
	}
	return harness.NewRegistry(hs...)
}

// hostHarnesses is the harnesses a host's node runs: Claude's, OpenCode's, Codex's
// and Antigravity's, each where the login shell finds it. Whether to take any but
// Claude's is the Mac's config.yaml's to say, so no host needs one. attn's hooks
// there run the home's bin/attn, which outlives this build: where attn didn't
// put itself, as on a host reached by a command of yours, there is none for them
// to run, and Claude's agents alone.
func hostHarnesses(cfg config.Harnesses, getenv func(string) string, h home.Home, userHome string, on *hostNode, log *slog.Logger) *harness.Registry {
	hs := []harness.Harness{claudeAdapter(cfg.Install(claude.ID, getenv, userHome), h, userHome, true, log)}
	if on.installed {
		cc := openCodeHere(cfg, getenv, h, userHome, true, log)
		cc.OnHost, cc.UserHome, cc.Attn, cc.WorkDir, cc.Scope = true, userHome, h.Bin(), h.Path, on.openCode
		hs = append(hs, opencode.New(cc), codexThere(getenv, h, userHome, log), antigravityThere(cfg, getenv, h, userHome, log))
	}
	return harness.NewRegistry(hs...)
}

// codexThere configures Codex's adapter for a host, its home where its hooks go
// there (codex.Kind).
func codexThere(getenv func(string) string, h home.Home, userHome string, log *slog.Logger) *codex.Adapter {
	hooks := codex.Kind.Hooks.In(harness.Place{Getenv: getenv, UserHome: userHome, OnHost: true})
	return codex.New(codex.Config{
		Home: filepath.Dir(hooks), User: os.Getuid(), Env: completing(true)(codex.ID, adapter.Kinds.Scrub(os.Environ())),
		OnHost: true, UserHome: userHome, WorkDir: h.Path, Log: log,
	})
}

// antigravityThere configures Antigravity's adapter for a host. It is to ask agy about
// its sign-in in the home, as the doctor there and attn node sign-in do: its note of
// when it last asked is kept there, for all three to go by.
func antigravityThere(cfg config.Harnesses, getenv func(string) string, h home.Home, userHome string, log *slog.Logger) *antigravity.Adapter {
	return antigravity.New(antigravity.Config{
		Home: cfg.Install(antigravity.ID, getenv, userHome).Home, UID: os.Getuid(),
		OnHost: true, WorkDir: h.Path, Log: log,
	})
}

// openCodeHere configures OpenCode's adapter for this machine: the opencode
// binary cfg names (else the one on PATH), OpenCode's database and config
// paths from its environment variables, and a wait for attn's plugins to
// report. Attn, the attn whose plugin an agent it starts must run, is the
// caller's to set.
func openCodeHere(cfg config.Harnesses, getenv func(string) string, h home.Home, userHome string, onHost bool, log *slog.Logger) opencode.Config {
	return opencode.Config{
		Bin:       cfg.Install(opencode.ID, getenv, userHome).Path,
		Env:       completing(onHost)(opencode.ID, os.Environ()),
		Database:  opencode.DatabasePath(getenv, userHome),
		ConfigDir: opencode.ConfigDir(getenv, userHome),
		Warmup:    opencode.Warmup,
		Replies:   h.OpenCode(),
		Log:       log,
	}
}

// claudeAdapter configures Claude Code's adapter. With no binary in inst
// it looks up claude on PATH at every poll. Its usage cache is in Claude's
// global config, under userHome unless CLAUDE_CONFIG_DIR says otherwise.
func claudeAdapter(inst config.Install, h home.Home, userHome string, onHost bool, log *slog.Logger) *claude.Adapter {
	return claude.New(claude.Config{
		ClaudeBin:  inst.Path,
		ConfigDir:  inst.Home,
		ManagedDir: claude.ManagedDir(),
		WorkDir:    h.Path,
		Env:        completing(onHost)(claude.ID, os.Environ()),
		Settings:   filepath.Join(inst.Home, "settings.json"),
		UsageFile:  claude.GlobalConfig(os.Getenv, userHome),
		Log:        log,
	})
}
