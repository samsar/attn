package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/adapter/realhome"
	"github.com/samsar/attn/internal/harness"
)

// A test of a command that leaves one harness's folder in the home of whoever
// runs it panics, naming the folder, before anything is read or written there.
// That home is a stand-in here.
func TestATestThatForgetsAHarnesssHome(t *testing.T) {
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
				said := func() (said string) {
					defer func() { said, _ = recover().(string) }()
					c.run(args...)
					return ""
				}()
				if !strings.Contains(said, in+" is your own") {
					t.Errorf("panic %q, want one that names %s\n%s%s", said, in, c.stdout.String(), c.stderr.String())
				}
				if left, err := os.ReadDir(yours); err != nil || len(left) != 0 {
					t.Errorf("written in the stand-in home: %v (%v)", left, err)
				}
			})
		}
	}
}
