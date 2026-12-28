package cmd

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"

	"github.com/samsar/attn/internal/adapter/codex"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// codexLook is Codex on a host: whether attn runs its agents here, which it does
// where it installed itself; where it is ("" where it isn't) and its version;
// why it doesn't run for want of its home, "" where it does; whether it is
// signed in; and whether attn's hooks are in it, and what it says of those that
// are, or why nothing does.
type codexLook struct {
	installed     bool
	path, version string
	noHome        string
	auth          harness.Auth
	authErr       error
	hooked        bool
	stand         codex.Standing
	hooksErr      error
}

// lookAtCodex asks the Codex on the login PATH whether it is signed in, and
// whether it runs attn's hooks, where they are in it.
func lookAtCodex(ctx context.Context, h home.Home, in loginShell) codexLook {
	found := tmux.OnPath(in.path, "codex")
	if len(found) == 0 {
		return codexLook{}
	}
	l := codexLook{installed: daemon.Installed(h), path: found[0], version: codex.InstalledVersion(found[0])}
	q := in.asking(h, codex.ID, l.path)
	q.Env = codex.LaunchEnv(q.Env)
	if l.noHome = codex.NoHome(q.Env); l.noHome != "" {
		return l
	}
	l.auth, l.authErr = codex.AuthOf(ctx, q)
	codexs := filepath.Dir(codex.Kind.Hooks.In(in.place()))
	events, err := codex.InstalledHooks(codexs)
	if l.hooked, l.hooksErr = len(events) > 0, err; l.hooked {
		l.stand, l.hooksErr = codex.NewReader(codexs, slog.New(slog.DiscardHandler)).AskHooks(ctx, l.path, q.Env)
	}
	return l
}

// codexFinding says what a Codex agent finds here. That none is installed, or
// attn's hooks aren't in it yet, is nothing to fix; nor is one never signed in
// where another harness can run, though it is worth saying.
func (l hostLook) codexFinding() finding {
	c := l.codex
	where := c.path
	switch {
	case c.path == "":
		return finding{verdict: pass, topic: codex.ID, text: "not on the login PATH: " + model.HarnessSite(codex.ID) + " says how to install it, for its agents here"}
	case !c.installed:
		return finding{verdict: pass, topic: codex.ID, text: "at " + c.path + "; attn runs its agents only on a host it installed itself on, as attn host add does"}
	case c.version != "":
		where = "codex " + c.version + " at " + c.path
	}
	if c.noHome != "" {
		return finding{verdict: warn, topic: codex.ID, text: where + "; " + c.noHome}
	}
	v, auth := pass, ""
	switch {
	case c.authErr != nil:
		v, auth = warn, cantTellSignIn(c.authErr)
	case c.auth.SignedIn:
		auth = signedInWords(c.auth)
	default:
		v, auth = fail, "not signed in: "+l.fix("attn host signin", "--harness "+codex.ID)+" signs it in"
		if l.runsBesideCodex() {
			v = warn
		}
	}
	hooks := "attn's hooks go in as an agent starts"
	switch {
	case c.hooksErr != nil:
		v, hooks = max(v, warn), fmt.Sprintf("attn couldn't learn whether it runs attn's hooks: %v", c.hooksErr)
	case !c.hooked:
	case c.stand == codex.HooksTrusted:
		hooks = "it runs attn's hooks"
	case c.stand == codex.HooksUntrusted:
		v, hooks = max(v, warn), model.HooksWaitingWords(codex.ID, codex.TrustThere)
	default:
		v, hooks = max(v, warn), "it lists none of attn's hooks, which are in it: its config, or your organization's, turns such hooks off"
	}
	return finding{verdict: v, topic: codex.ID, text: where + "; " + auth + "; " + hooks}
}

// runsBesideCodex reports whether an agent of Claude's or OpenCode's can start
// here, as far as attn can tell.
func (l hostLook) runsBesideCodex() bool {
	o := l.opencode
	return l.claude != "" && (l.authErr != nil || l.auth.SignedIn) ||
		o.installed && o.path != "" && (o.accountsErr != nil || o.accounts.Models)
}
