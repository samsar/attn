// Package builtins is the providers built into attn, wired in code as
// harnesses are. It lives apart from internal/provider because each
// built-in has a package of its own, which imports internal/provider.
package builtins

import (
	"log/slog"

	"github.com/samsar/attn/internal/provider"
	"github.com/samsar/attn/internal/provider/exe"
)

// processes is how many provider processes run at once in one attn
// process, across every built-in.
const processes = 4

// Options are what every built-in is made with: the environment of the
// commands it runs (the hosts', as daemon.HostEnv gives it), the log its
// calls go to, and this attn's id, by which it tells the machines this
// attn made ("" where it has none, so it makes none).
type Options struct {
	Env  []string
	Log  *slog.Logger
	Attn string
}

// maker makes a built-in from the options and the slots every built-in
// shares.
type maker func(Options, *provider.Slots) provider.Provider

// tagged is the built-ins that only files under a build tag add, each in
// its init, by the name config.yaml gives it. A build without the tag has
// none of them.
var tagged = map[string]maker{}

// All is the providers built into attn, by the name config.yaml gives
// them, every one sharing one provider.Slots: exe.dev, plus tagged's.
// Static isn't one, as config.yaml can't name it.
func All(o Options) provider.Registry {
	slots := provider.NewSlots(processes)
	all := provider.Registry{exe.Name: exe.New(exe.Options{Env: o.Env, Attn: o.Attn, Slots: slots, Log: o.Log})}
	for name, build := range tagged {
		all[name] = build(o, slots)
	}
	return all
}
