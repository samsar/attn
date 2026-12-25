//go:build e2e

package e2e

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/adapter/realhome"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
)

// A test whose environment leaves one harness's folder in the home of whoever
// runs it, by its own path or through a link, fails: attn ends before it does
// anything, naming the folder, and notes it for goBuild, or for TestMain. That
// home is a stand-in here.
func TestATestThatForgetsAHarnesssHome(t *testing.T) {
	ownRefusals(t)
	bin := buildAttn(t)
	yours := t.TempDir()
	base := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return name == "HOME" || slices.Contains(adapter.Kinds.Places(), name)
	})
	base = append(base, "ATTN_HOME="+shortHome(t).Path, realhome.YoursEnv+"="+realhome.Yours(realhome.InHome(yours)))
	if out, code := attn(t, bin, slices.Concat(base, []string{"HOME=" + t.TempDir()}), "uninstall", "hooks"); code != 0 || refusal(t, refusedNote(bin)) != "" {
		t.Fatalf("in a home of its own: exit %d\n%s", code, out)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(yours, link); err != nil {
		t.Fatal(err)
	}
	for _, k := range adapter.Kinds {
		for _, home := range []string{yours, link} {
			env := slices.Concat(base, []string{"HOME=" + home})
			for _, other := range adapter.Kinds {
				for _, name := range other.Env.Places {
					if other.ID != k.ID {
						env = append(env, name+"="+t.TempDir())
					}
				}
			}
			in := k.Hooks.In(harness.Place{Getenv: func(string) string { return "" }, UserHome: home})
			for _, verb := range []string{"install", "uninstall"} {
				out, code := attn(t, bin, env, verb, "hooks")
				if noted := refusal(t, refusedNote(bin)); code != 97 || !strings.Contains(out, model.HarnessWord(k.ID)+": "+in+" is your own") || noted != out {
					t.Errorf("%s hooks with %s's folder in %s: exit %d, noted %q\n%s", verb, k.ID, home, code, noted, out)
				}
				for _, other := range adapter.Kinds {
					// One that no variable moves is there too, whichever was forgotten.
					if other.ID != k.ID && len(other.Env.Places) > 0 && strings.Contains(out, model.HarnessWord(other.ID)+": ") {
						t.Errorf("%s hooks with %s's folder in %s names %s\n%s", verb, k.ID, home, other.ID, out)
					}
				}
			}
		}
	}

	// The note is found however attn was started: by a link to it, a copy, or a
	// link to a copy, as Homebrew has it. One that nobody asked for fails the run
	// (TestMain).
	copied, linked, installed := filepath.Join(t.TempDir(), "attn"), filepath.Join(t.TempDir(), "attn"), filepath.Join(t.TempDir(), "attn")
	copyFile(t, bin, copied)
	if err := errors.Join(os.Symlink(bin, linked), os.Symlink(copied, installed)); err != nil {
		t.Fatal(err)
	}
	for _, started := range []string{copied, linked, installed} {
		out, code := attn(t, started, slices.Concat(base, []string{"HOME=" + yours}), "uninstall", "hooks")
		if left := refusedSince(); code != 97 || left != out {
			t.Errorf("started as %s: exit %d, noted %q\n%s", started, code, left, out)
		}
		if noted := refusal(t, refusedNote(bin)); noted != out || refusedSince() != "" {
			t.Errorf("started as %s, its test fails by %q, want %q, and nothing left of it", started, noted, out)
		}
	}
	if left := writtenIn(t, yours); len(left) != 0 {
		t.Errorf("written in the stand-in home: %q", left)
	}
}

// writtenIn is what home holds, which was empty before attn ran with it. Rosetta's
// cache isn't attn's: where it runs the tests' programs, as in an amd64 container on
// Apple silicon, each leaves a .cache/rosetta in its home.
func writtenIn(t *testing.T, home string) []string {
	t.Helper()
	names := func(dir string) []string {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, len(entries))
		for i, e := range entries {
			out[i] = e.Name()
		}
		return out
	}
	left := names(home)
	if slices.Equal(left, []string{".cache"}) && slices.Equal(names(filepath.Join(home, ".cache")), []string{"rosetta"}) {
		return nil
	}
	return left
}

// Rosetta's cache alone passes: beside anything else, all of it is told.
func TestWrittenIn(t *testing.T) {
	for _, tt := range []struct{ holds, want []string }{
		{nil, nil},
		{[]string{".cache/rosetta"}, nil},
		{[]string{".cache"}, []string{".cache"}},
		{[]string{".cache/attn"}, []string{".cache"}},
		{[]string{".cache/attn", ".cache/rosetta"}, []string{".cache"}},
		{[]string{".cache/rosetta", ".claude"}, []string{".cache", ".claude"}},
	} {
		home := t.TempDir()
		for _, dir := range tt.holds {
			if err := os.MkdirAll(filepath.Join(home, dir), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if got := writtenIn(t, home); !slices.Equal(got, tt.want) {
			t.Errorf("a home with %q: %q, want %q", tt.holds, got, tt.want)
		}
	}
}

// goBuild alone builds an attn that a test runs on this machine: any other could
// find your harnesses' folders. Those listed build for Linux, to run in a
// container, or ask go a question.
func TestOnlyGoBuildBuildsAttn(t *testing.T) {
	runGo := []string{"goBuild", "moveHome", "build", "buildForLinux", "newExeBox", "linuxClaude", "TestTheAttnYouRunHasNoGuard", "TestTheAttnYouRunFindsAllProcesses"}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range parsed.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && slices.Contains(runGo, fn.Name.Name) {
				continue
			}
			ast.Inspect(d, func(n ast.Node) bool {
				if word, ok := n.(*ast.BasicLit); ok && word.Value == `"go"` {
					t.Errorf("%s runs go itself: build attn with goBuild, which refuses to run in your home", file)
				}
				return true
			})
		}
	}
}

// Only the attn that the tests build holds the guard: make build's has none of
// it.
func TestTheAttnYouRunHasNoGuard(t *testing.T) {
	const guard = "github.com/samsar/attn/internal/adapter/realhome"
	for tags, want := range map[string]bool{"": false, "e2e": true} {
		out, err := exec.CommandContext(t.Context(), "go", "list", "-deps", "-tags", tags, "github.com/samsar/attn").Output()
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(strings.Fields(string(out)), guard); got != want {
			t.Errorf("built with the tags %q, attn holds the guard: %v, want %v", tags, got, want)
		}
	}
}
