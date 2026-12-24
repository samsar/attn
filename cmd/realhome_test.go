package cmd

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/adapter/realhome"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
)

// A test of a command that leaves one harness's folder in the home of whoever
// runs it panics, naming the folder, before anything is read or written there.
// That home is a stand-in here.
func TestATestThatForgetsAHarnesssHome(t *testing.T) {
	releaseAntigravity(t) // nothing is put in a harness whose hooks are held back
	for _, k := range adapter.Kinds {
		for _, args := range [][]string{{"install", "hooks"}, {"uninstall", "hooks"}, {"doctor"}} {
			t.Run(k.ID+" "+args[0], func(t *testing.T) {
				c, _ := hooksCLI(t, "")
				yours := t.TempDir()
				t.Setenv(realhome.YoursEnv, realhome.Yours(realhome.InHome(yours)))
				config := []string{"harnesses:"}
				for _, other := range adapter.Kinds {
					for _, name := range other.Env.Places {
						t.Setenv(name, filepath.Join(t.TempDir(), "set"))
					}
					if other.ID != "claude" {
						config = append(config, "  "+other.ID+":", "    enabled: true")
					}
				}
				for _, name := range k.Env.Places {
					t.Setenv(name, "")
				}
				t.Setenv("HOME", yours)
				h := os.Getenv("ATTN_HOME")
				if err := os.Mkdir(h, 0o700); err != nil {
					t.Fatal(err)
				}
				markHome(t, h)
				if err := os.WriteFile(filepath.Join(h, "config.yaml"), []byte(strings.Join(config, "\n")), 0o600); err != nil {
					t.Fatal(err)
				}
				in := k.Hooks.In(harness.Place{Getenv: os.Getenv, UserHome: yours})
				if k.ID == model.HarnessAntigravity { // doctor reads a plugin that is there
					if err := os.MkdirAll(k.Hooks.Path(in), 0o700); err != nil {
						t.Fatal(err)
					}
				}
				before := entries(t, yours)
				said := func() (said string) {
					defer func() { said, _ = recover().(string) }()
					c.run(args...)
					return ""
				}()
				if !strings.Contains(said, in+" is your own") {
					t.Errorf("panic %q, want one that names %s\n%s%s", said, in, c.stdout.String(), c.stderr.String())
				}
				if after := entries(t, yours); !slices.Equal(after, before) {
					t.Errorf("the stand-in home holds %v, was %v", after, before)
				}
			})
		}
	}
}

// entries is every file and folder below dir.
func entries(t *testing.T, dir string) (paths []string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
		paths = append(paths, path)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return paths
}
