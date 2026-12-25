package harness

import (
	"context"
	"slices"
	"strings"

	"github.com/samsar/attn/internal/procutil"
)

// Kind is what attn knows of a harness whether or not one runs: what the
// commands, the daemon and a host's node ask before, or without, an adapter
// of it. internal/adapter lists them.
type Kind struct {
	// ID is the harness's id, as its adapter's.
	ID  string
	Env Env
	// Hooks puts attn's hooks in the harness.
	Hooks  Installer
	SignIn SignIn
	// Shares reports whether argv is the command line of a server that sessions
	// of the harness share, whichever of them started it. A node ends none with
	// the run that it was begun in, whether it runs the harness or not. Nil for
	// a harness that has none, or whose servers its adapter knows (Served).
	Shares func(argv []string) bool
}

// Env is what environment variables mean to a harness.
type Env struct {
	// Places names the variables that say where the harness keeps its things.
	// A host's node takes them from the login shell, and the launchd agent
	// carries those the installing shell sets.
	Places []string
	// Session reports whether variable name ties a process to one of the
	// harness's sessions. Nothing attn leaves running keeps one.
	Session func(name string) bool
	// Adds returns the variables, as name=value, that a command of the
	// harness's (a run, a probe, a sign-in) needs beside env, the environment it
	// would have, on a host (onHost) or on this Mac; nil for a harness that
	// needs none. An adapter that runs may know better (Completes).
	Adds func(env []string, onHost bool) []string
}

// Complete returns env with what a command of the harness's needs beside it.
func (e Env) Complete(env []string, onHost bool) []string {
	if e.Adds == nil {
		return env
	}
	return append(slices.Clip(env), e.Adds(env, onHost)...)
}

// SignIn is a harness's own sign-in, or, for one that works through accounts,
// its connecting one.
type SignIn struct {
	// Args are its arguments, as auth login; none for a harness attn signs in on
	// no host yet.
	Args []string
	// Env returns the environment it runs in, of q's, a host's login shell's,
	// nothing being added after; it may ask the harness at q first. Nil for a
	// harness whose sign-in gets what any command of its does.
	Env func(ctx context.Context, q Asking) []string
	// Check asks the harness at q whether it is signed in, as Authed does, where
	// no adapter of it runs, q's environment having what Kind.Env adds. Nil for
	// one that works through accounts.
	Check func(ctx context.Context, q Asking) (Auth, error)
	// Cant says why the harness can't run at all in env, a host's login shell's,
	// and what to do about it there; "" where it can. Nil for one that always can.
	Cant func(env []string) string
}

// Asking is how a harness is asked something where no adapter of it runs: the
// executable at Path, by Run, in Env and in Dir, a folder of attn's.
type Asking struct {
	Run  func(context.Context, procutil.Cmd) ([]byte, error)
	Path string
	Env  []string
	Dir  string
}

// SignInEnv is the environment the harness's sign-in runs in on a host, of
// q's, the login shell's.
func (k Kind) SignInEnv(ctx context.Context, q Asking) []string {
	if k.SignIn.Env == nil {
		return k.Env.Complete(q.Env, true)
	}
	return k.SignIn.Env(ctx, q)
}

// Kinds are harnesses in the order attn names them.
type Kinds []Kind

// Get returns harness id; false for one not among them.
func (ks Kinds) Get(id string) (Kind, bool) {
	i := slices.IndexFunc(ks, func(k Kind) bool { return k.ID == id })
	if i < 0 {
		return Kind{}, false
	}
	return ks[i], true
}

// SignIns are those attn can sign in on a host.
func (ks Kinds) SignIns() Kinds {
	return slices.DeleteFunc(slices.Clone(ks), func(k Kind) bool { return len(k.SignIn.Args) == 0 })
}

// IDs are the harnesses' ids, in order.
func (ks Kinds) IDs() []string {
	ids := make([]string, 0, len(ks))
	for _, k := range ks {
		ids = append(ids, k.ID)
	}
	return ids
}

// Places names, once each, the variables that say where any of the harnesses
// keeps its things.
func (ks Kinds) Places() []string {
	var names []string
	for _, k := range ks {
		for _, name := range k.Env.Places {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names
}

// Shares reports whether argv is the command line of a server that sessions of
// any of the harnesses share.
func (ks Kinds) Shares(argv []string) bool {
	return slices.ContainsFunc(ks, func(k Kind) bool { return k.Shares != nil && k.Shares(argv) })
}

// Scrub returns env without the variables that tie a process to a session of
// any of the harnesses, which a process that outlives the session would carry,
// and pass on, for life.
func (ks Kinds) Scrub(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if !slices.ContainsFunc(ks, func(k Kind) bool { return k.Env.Session != nil && k.Env.Session(name) }) {
			out = append(out, kv)
		}
	}
	return out
}
