package harness

import (
	"slices"
	"strings"
)

// Kind is what attn knows of a harness whether or not one runs: what the
// commands, the daemon and a host's node ask before, or without, an adapter
// of it. internal/adapter lists them.
type Kind struct {
	// ID is the harness's id, as its adapter's.
	ID  string
	Env Env
	// Hooks puts attn's hooks in the harness.
	Hooks Installer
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
	// needs none.
	Adds func(env []string, onHost bool) []string
}

// Complete returns env with what a command of the harness's needs beside it.
func (e Env) Complete(env []string, onHost bool) []string {
	if e.Adds == nil {
		return env
	}
	return append(slices.Clip(env), e.Adds(env, onHost)...)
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
