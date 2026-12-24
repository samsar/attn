package adaptertest

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/adapter/realhome"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
)

// Once a package's tests are elsewhere, every harness's hooks go below the home
// they were given; and an installer given a folder that was yours until then, in
// your home or where a variable named it, by its own path or through a link,
// panics, naming it, before it reads or writes there. What is yours here is a
// stand-in's.
func TestElsewhere(t *testing.T) {
	kinds := adapter.Kinds
	t.Cleanup(func() { adapter.Kinds = kinds })
	yours, userHome := t.TempDir(), t.TempDir()
	for _, name := range append(kinds.Places(), realhome.YoursEnv) { // as they were, once t ends
		t.Setenv(name, "")
	}
	t.Setenv("HOME", yours)
	work := filepath.Join(yours, "work", "claude")
	t.Setenv(config.ClaudeHomeEnv, work)
	if err := Elsewhere(userHome); err != nil {
		t.Fatal(err)
	}
	if err := realhome.CheckPath(model.HarnessClaude, filepath.Join(work, "settings.json")); !errors.Is(err, realhome.ErrYours) {
		t.Errorf("in the folder that %s named: %v", config.ClaudeHomeEnv, err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(yours, link); err != nil {
		t.Fatal(err)
	}
	for _, k := range adapter.Kinds {
		if in := k.Hooks.In(harness.Place{Getenv: os.Getenv, UserHome: os.Getenv("HOME")}); !strings.HasPrefix(in, userHome+"/") {
			t.Errorf("%s's hooks go in %s", k.ID, in)
		}
		for _, home := range []string{yours, link} {
			s := harness.Site{In: k.Hooks.In(harness.Place{Getenv: os.Getenv, UserHome: home}), Attn: "/opt/attn", Backups: t.TempDir()}
			for what, do := range map[string]func(){
				"Put":   func() { _, _ = k.Hooks.Put(s) },
				"Take":  func() { _, _ = k.Hooks.Take(s) },
				"Stand": func() { k.Hooks.Stand(s) },
			} {
				if said := panicOf(do); !strings.Contains(said, s.In+" is your own") {
					t.Errorf("%s of %s's hooks in %s: panic %q, want one that names it", what, k.ID, s.In, said)
				}
			}
		}
	}
	if left, err := os.ReadDir(yours); err != nil || len(left) != 0 {
		t.Errorf("written in the stand-in home: %v (%v)", left, err)
	}
}

func panicOf(do func()) (said string) {
	defer func() { said, _ = recover().(string) }()
	do()
	return ""
}
