package codex

import (
	"path/filepath"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/shellenv"
)

// loginEnv is a host's login shell's environment: its PATH, and all of it as
// Codex is asked things in it.
type loginEnv struct {
	path string
	env  []string
	// moved: it keeps Codex's things in another home than attn reads.
	moved bool
}

// Login takes where Codex is from env, the login shell's environment on a host
// as just read (harness.InLogin), so that one installed or moved since attn
// started is found. The home stays as it was: every look goes on from what it
// read there, so one that moved is read only by a node started since.
func (a *Adapter) Login(env []string) {
	if !a.cfg.OnHost {
		return
	}
	getenv := func(name string) string { return shellenv.Value(env, name) }
	home := filepath.Dir(Kind.Hooks.In(harness.Place{Getenv: getenv, UserHome: a.cfg.UserHome, OnHost: true}))
	now := &loginEnv{path: getenv("PATH"), env: LaunchEnv(env), moved: !sameFolder(home, a.cfg.Home)}
	if was := a.login.Swap(now); now.moved && (was == nil || !was.moved) {
		a.cfg.Log.Warn("the login shell sets another " + homeEnv + " than this node reads: end the node, and it starts again with that one")
	}
}

// env is the environment Codex is asked things in: on a host the login shell's,
// which finds whatever it runs by, once that has been read.
func (a *Adapter) env() []string {
	if login := a.login.Load(); login != nil {
		return login.env
	}
	return a.cfg.Env
}
