//go:build !attnfake

package builtins

import (
	"log/slog"
	"slices"
	"testing"

	"github.com/samsar/attn/internal/provider"
	"github.com/samsar/attn/internal/provider/exe"
	"github.com/samsar/attn/internal/provider/providertest"
)

// A build without a tag has no built-in a tag adds: no fake, and nothing
// tagged. exe.dev is built in, and passes its info's checks.
func TestAnUntaggedBuild(t *testing.T) {
	all := All(Options{Log: slog.New(slog.DiscardHandler)})
	if _, ok := all["fake"]; ok || len(tagged) != 0 {
		t.Errorf("all %v, tagged %v: want no fake and nothing tagged", all, tagged)
	}
	if len(all) != 1 || all[exe.Name] == nil {
		t.Fatalf("built in: %v", all)
	}
	info, err := all[exe.Name].Info(t.Context())
	if err != nil || info.Name != exe.Name || !slices.Equal(info.Capabilities, []provider.Verb{provider.VerbCreate, provider.VerbStart, provider.VerbPause,
		provider.VerbDestroy}) || info.Facts.PauseKeeps != "memory" || !info.Facts.WakesOnDial || info.Facts.SleepsAfter != 0 {
		t.Errorf("exe's info %+v, %v", info, err)
	}
}

// Each tagged built-in is made with All's options, and every one All makes
// shares one Slots; each All makes its own.
func TestATaggedBuiltin(t *testing.T) {
	t.Cleanup(func() { clear(tagged) })
	var slots []*provider.Slots
	var envs [][]string
	for _, name := range []string{"one", "two"} {
		tagged[name] = func(o Options, s *provider.Slots) provider.Provider {
			slots, envs = append(slots, s), append(envs, o.Env)
			return &providertest.Fake{About: provider.Info{Name: name}}
		}
	}
	o := Options{Env: []string{"PATH=/usr/bin"}, Log: slog.New(slog.DiscardHandler)}
	all := All(o)
	if len(all) != 3 || all["one"] == nil || all["two"] == nil || all[exe.Name] == nil {
		t.Fatalf("all %v", all)
	}
	if len(slots) != 2 || slots[0] == nil || slots[0] != slots[1] {
		t.Errorf("slots %v: want one, shared", slots)
	}
	for _, env := range envs {
		if !slices.Equal(env, o.Env) {
			t.Errorf("made with env %q, want %q", env, o.Env)
		}
	}
	All(o)
	if len(slots) != 4 || slots[2] != slots[3] || slots[2] == slots[0] {
		t.Errorf("a second All's slots %v: want its own, shared", slots[2:])
	}
}
