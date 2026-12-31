package codex

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/node"
)

// standIn is an executable codex, which no test runs.
func standIn(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(path, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLaunch(t *testing.T) {
	bin := standIn(t)
	a := New(Config{Bin: bin})
	args := []string{"-m", "gpt", "-s", "workspace-write", "--add-dir", "../lib", "fix it"}
	start := slices.Concat([]string{bin, "--no-daemon", "-c", "check_for_update_on_startup=false"}, args)
	for _, tt := range []struct {
		name string
		spec node.RunSpec
		argv []string
	}{
		{"a start", node.RunSpec{Args: args}, start},
		{"one afresh, whose id is Codex's to give", node.RunSpec{Begin: turnsThread, Args: args}, start},
		{"a resume", node.RunSpec{Resume: turnsThread, Args: Carried(args)}, []string{
			bin, "resume", turnsThread, "--no-daemon", "-c", "check_for_update_on_startup=false", "-c", `tui.resume_cwd="session"`, "-s", "workspace-write",
		}},
	} {
		tt.spec.Env = []string{"PATH=/bin", "CODEX_THREAD_ID=x"}
		cmd, err := a.Launch(tt.spec)
		if err != nil || !slices.Equal(cmd.Argv, tt.argv) || !slices.Equal(cmd.Env, []string{"PATH=/bin"}) {
			t.Errorf("%s: %q in %q, %v; want %q", tt.name, cmd.Argv, cmd.Env, err, tt.argv)
		}
	}
}

// A Codex that would keep its sessions in another home than attn reads isn't
// started, and an agent attn has goes on in the one attn reads.
func TestLaunchInAnotherHome(t *testing.T) {
	read, other := t.TempDir(), t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(read, link); err != nil {
		t.Fatal(err)
	}
	a := New(Config{Bin: standIn(t), Home: read})
	for _, tt := range []struct {
		name  string
		env   []string
		other string // the home refused
	}{
		{"none told", []string{"PATH=/bin"}, ""},
		{"the one attn reads", []string{"HOME=/h", "CODEX_HOME=" + read + "/"}, ""},
		{"a link to it", []string{"CODEX_HOME=" + link}, ""},
		{"another", []string{"HOME=/h", "CODEX_HOME=" + other}, other},
		{"your default", []string{"HOME=" + other}, filepath.Join(other, ".codex")},
		{"one beside the folder", []string{"CODEX_HOME=codex"}, "/w/codex"},
	} {
		cmd, err := a.Launch(node.RunSpec{Dir: "/w", Env: tt.env})
		if tt.other == "" {
			if err != nil || !slices.Equal(cmd.Env, tt.env) {
				t.Errorf("%s: %q, %v", tt.name, cmd.Env, err)
			}
			continue
		}
		if !errors.Is(err, node.ErrCantStart) || !strings.Contains(err.Error(), read) || !strings.Contains(err.Error(), tt.other+",") {
			t.Errorf("%s: %v, want it refused, naming both homes", tt.name, err)
		}
		for _, spec := range []node.RunSpec{{Resume: turnsThread}, {Begin: turnsThread}} {
			spec.Dir, spec.Env = "/w", tt.env
			cmd, err := a.Launch(spec)
			if err != nil || homeOf(cmd.Env, "/w") != read {
				t.Errorf("%s, an agent of attn's: in %q, %v; want it in the home attn reads", tt.name, cmd.Env, err)
			}
		}
	}
}

func TestLaunchWithoutCodex(t *testing.T) {
	gone := filepath.Join(t.TempDir(), "codex")
	for _, tt := range []struct {
		cfg  Config
		want string
	}{
		{Config{LookPath: func(string) (string, error) { return "", errors.New("none") }}, "attn can't find codex: ATTN_CODEX_BIN"},
		{Config{Bin: gone}, "attn can't find codex at " + gone + ": ATTN_CODEX_BIN"},
	} {
		if _, err := New(tt.cfg).Launch(node.RunSpec{}); !errors.Is(err, node.ErrCantStart) || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("err = %v, want %q", err, tt.want)
		}
	}
}

// What a Codex session sets for its commands goes with what names it, where
// one asked for the run, and is your own anywhere else.
func TestLaunchEnv(t *testing.T) {
	yours := []string{"PATH=/bin", "CODEX_HOME=/h", "OPENAI_API_KEY=k", "NO_COLOR=1", "PAGER=cat"}
	if got := LaunchEnv(yours); !slices.Equal(got, yours) {
		t.Errorf("from a shell of yours = %q", got)
	}
	got := LaunchEnv([]string{
		"PATH=/bin", "CODEX_HOME=/h", "CODEX_THREAD_ID=t", "CODEX_CI=1", "CODEX_SANDBOX=seatbelt", "NO_COLOR=1", "PAGER=cat", "GIT_PAGER=delta", "GH_PAGER=cat",
	})
	if want := []string{"PATH=/bin", "CODEX_HOME=/h", "GIT_PAGER=delta"}; !slices.Equal(got, want) {
		t.Errorf("from a Codex session = %q, want %q", got, want)
	}
}

// attn gives it no first message yet, and says so rather than start it
// without.
func TestLaunchWithAFirstMessage(t *testing.T) {
	a := New(Config{Bin: standIn(t)})
	want := "attn doesn't give " + a.Name() + " a first message yet"
	if _, err := a.Launch(node.RunSpec{Prompt: "fix the parser"}); !errors.Is(err, node.ErrCantStart) || !strings.Contains(err.Error(), want) {
		t.Errorf("%v, want %s", err, want)
	}
}
