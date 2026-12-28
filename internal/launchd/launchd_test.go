package launchd

import (
	"context"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/loginitem"
	"github.com/samsar/attn/internal/procutil"
)

var update = flag.Bool("update", false, "rewrite the golden plist in testdata")

// fakeLaunchctl answers launchctl's verbs as launchd would for one agent,
// recording every call. It runs nothing.
type fakeLaunchctl struct {
	calls  []string
	loaded bool
	noGUI  bool
	fail   string // a verb that fails
	// printed is print's output for a loaded agent.
	printed string
}

func (f *fakeLaunchctl) run(_ context.Context, c procutil.Cmd) ([]byte, error) {
	f.calls = append(f.calls, strings.Join(c.Args, " "))
	verb := c.Args[0]
	if verb == f.fail {
		return nil, &procutil.ExitError{Code: 5, Stderr: "Bootstrap failed: 5: Input/output error"}
	}
	switch verb {
	case "print":
		switch {
		case f.noGUI:
			return nil, &procutil.ExitError{Code: exitNoDomain}
		case !f.loaded:
			return nil, &procutil.ExitError{Code: exitNoService}
		}
		return []byte(f.printed), nil
	case "bootstrap":
		f.loaded = true
	case "bootout":
		f.loaded = false
	}
	return nil, nil
}

func newAgent(t *testing.T, f *fakeLaunchctl) *Agent {
	t.Helper()
	a, err := New("/Users/test/.attn", "/Users/test/.attn", Options{AgentsDir: t.TempDir(), UID: 501, Launchctl: "/bin/launchctl", Run: f.run})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

var spec = Spec{
	Program: "/opt/homebrew/bin/attn", Home: "/Users/test/.attn", Log: "/Users/test/.attn/logs/daemon.log",
	Dirs: []string{"/Users/test/.local/bin", "/opt/homebrew/bin"}, Env: []Var{{Name: "ATTN_CLAUDE_BIN", Value: "/Users/test/.local/bin/claude"}},
}

func TestRender(t *testing.T) {
	got, err := Render(BaseLabel, spec)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("testdata", "agent.plist")
	if *update {
		if err := os.WriteFile(path, got, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update to create it)", err)
	}
	if string(got) != string(want) {
		t.Errorf("plist differs from %s (run with -update if intended):\n%s", path, got)
	}

	// Strings are escaped as XML, and each variable is carried, in order.
	odd := spec
	odd.Home, odd.Env = "/Users/test/a<b>&c", []Var{{Name: "CLAUDE_CONFIG_DIR", Value: "/Users/test/.claude-work"}, {Name: "XDG_CONFIG_HOME", Value: "/Users/test/x&y"}}
	got, err = Render(BaseLabel, odd)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(got); !strings.Contains(s, "<string>/Users/test/a&lt;b&gt;&amp;c</string>") || !strings.Contains(s, "<key>CLAUDE_CONFIG_DIR</key>\n\t\t<string>/Users/test/.claude-work</string>\n\t\t<key>XDG_CONFIG_HOME</key>\n\t\t<string>/Users/test/x&amp;y</string>\n\t\t<key>PATH</key>") {
		t.Errorf("plist:\n%s", s)
	}

	// With no variables, the harnesses' folders are still first on PATH.
	named := spec
	named.Env = nil
	got, err = Render(BaseLabel, named)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(got); strings.Contains(s, "ATTN_CLAUDE_BIN") || !strings.Contains(s, "<key>PATH</key>\n\t\t<string>"+"/Users/test/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:") {
		t.Errorf("plist without variables:\n%s", s)
	}
}

func TestLabel(t *testing.T) {
	if got := label("/Users/test/.attn/", "/Users/test/.attn"); got != BaseLabel {
		t.Errorf("the default home's label is %q", got)
	}
	other := label("/tmp/attn.x", "/Users/test/.attn")
	if !strings.HasPrefix(other, BaseLabel+".") || len(other) != len(BaseLabel)+9 || other == label("/tmp/attn.y", "/Users/test/.attn") {
		t.Errorf("another home's label is %q", other)
	}
}

func TestInstallAndUninstall(t *testing.T) {
	f := &fakeLaunchctl{}
	a := newAgent(t, f)
	if err := a.Install(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	target := "gui/501/" + BaseLabel
	if want := []string{"print " + target, "enable " + target, "bootstrap gui/501 " + a.Path()}; !slices.Equal(f.calls, want) {
		t.Errorf("install ran %q, want %q", f.calls, want)
	}
	info, err := os.Stat(a.Path())
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("plist: %v, %v", info, err)
	}

	// Installing again replaces the loaded agent.
	f.calls = nil
	if err := a.Install(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	if want := []string{"print " + target, "bootout " + target, "enable " + target, "bootstrap gui/501 " + a.Path()}; !slices.Equal(f.calls, want) {
		t.Errorf("reinstall ran %q, want %q", f.calls, want)
	}

	f.calls = nil
	removed, err := a.Uninstall(t.Context())
	if err != nil || !removed {
		t.Fatalf("uninstall: %v, %v", removed, err)
	}
	if want := []string{"print " + target, "bootout " + target}; !slices.Equal(f.calls, want) {
		t.Errorf("uninstall ran %q, want %q", f.calls, want)
	}
	if _, err := os.Stat(a.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the plist is still there: %v", err)
	}
	if removed, err := a.Uninstall(t.Context()); err != nil || removed {
		t.Errorf("a second uninstall: %v, %v", removed, err)
	}
}

// Kickstart starts the agent's daemon in the user's GUI domain and
// reports when launchd refuses.
func TestKickstart(t *testing.T) {
	f := &fakeLaunchctl{loaded: true}
	a := newAgent(t, f)
	if err := a.Kickstart(t.Context()); err != nil {
		t.Fatal(err)
	}
	if want := []string{"kickstart gui/501/" + BaseLabel}; !slices.Equal(f.calls, want) {
		t.Errorf("kickstart ran %q, want %q", f.calls, want)
	}
	f = &fakeLaunchctl{fail: "kickstart"}
	if err := newAgent(t, f).Kickstart(t.Context()); err == nil || !strings.Contains(err.Error(), "start the launchd agent's daemon") {
		t.Errorf("a failed kickstart: %v", err)
	}
}

// Preflight refuses specs launchd couldn't run for long, asking launchd
// only whether there is a GUI session.
func TestPreflight(t *testing.T) {
	t.Setenv("GOCACHE", "/Users/test/Library/Caches/go-build")
	tests := []struct {
		name    string
		program string
		euid    int
		want    string
	}{
		{"installed", "/opt/homebrew/bin/attn", 501, ""},
		{"as root", "/opt/homebrew/bin/attn", 0, "not root"},
		{"relative", "bin/attn", 501, "the daemon's absolute path"},
		{"go run", filepath.Join(os.TempDir(), "go-build1234", "b001", "exe", "attn"), 501, "a temporary build"},
		{"in /tmp", "/tmp/attn-test/attn", 501, "a temporary build under /tmp"},
		{"the build cache", "/Users/test/Library/Caches/go-build/ab/exe/attn", 501, "a temporary build under /Users/test/Library/Caches/go-build"},
		{"beside the build cache", "/Users/test/Library/Caches/go-builds/attn", 501, ""},
	}
	for _, tt := range tests {
		f := &fakeLaunchctl{}
		a := newAgent(t, f)
		a.opts.Geteuid = func() int { return tt.euid }
		sp := spec
		sp.Program = tt.program
		err := a.Preflight(t.Context(), sp)
		switch {
		case tt.want == "" && err != nil:
			t.Errorf("%s: %v", tt.name, err)
		case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
			t.Errorf("%s: %v, want it to say %q", tt.name, err, tt.want)
		}
		if slices.ContainsFunc(f.calls, func(c string) bool { return !strings.HasPrefix(c, "print ") }) {
			t.Errorf("%s: preflight ran %q", tt.name, f.calls)
		}
	}
	if err := newAgent(t, &fakeLaunchctl{noGUI: true}).Preflight(t.Context(), spec); !errors.Is(err, ErrNoGUISession) {
		t.Errorf("without a GUI session: %v", err)
	}
}

func TestInstallRefusals(t *testing.T) {
	f := &fakeLaunchctl{noGUI: true}
	a := newAgent(t, f)
	if err := a.Install(t.Context(), spec); !errors.Is(err, ErrNoGUISession) {
		t.Errorf("without a GUI session: %v", err)
	}
	relative := spec
	relative.Dirs = []string{"bin"}
	if err := newAgent(t, &fakeLaunchctl{}).Install(t.Context(), relative); err == nil || !strings.Contains(err.Error(), `can't hold "bin"`) {
		t.Errorf("a relative folder: %v", err)
	}
	f = &fakeLaunchctl{fail: "bootstrap"}
	a = newAgent(t, f)
	if err := a.Install(t.Context(), spec); err == nil || !strings.Contains(err.Error(), "launchctl print gui/501/"+BaseLabel) {
		t.Errorf("a failed bootstrap: %v", err)
	}
	if _, err := os.Stat(a.Path()); err != nil {
		t.Errorf("the plist launchd refused is gone: %v", err)
	}
}

// Status reads the pid from print's top-level properties, never from a
// nested block.
func TestStatus(t *testing.T) {
	const running = "gui/501/" + BaseLabel + " = {\n\tactive count = 1\n\tstate = running\n\tenvironment = {\n\t\tpid = 1\n\t}\n\tpid = 4242\n}\n"
	const stopped = "gui/501/" + BaseLabel + " = {\n\tactive count = 0\n\tstate = not running\n\tenvironment = {\n\t\tpid = 1\n\t}\n\tlast exit code = 0\n}\n"
	tests := []struct {
		name string
		f    *fakeLaunchctl
		want Job
	}{
		{"not loaded", &fakeLaunchctl{}, Job{}},
		{"running", &fakeLaunchctl{loaded: true, printed: running}, Job{Loaded: true, PID: 4242}},
		{"exited", &fakeLaunchctl{loaded: true, printed: stopped}, Job{Loaded: true}},
	}
	for _, tt := range tests {
		got, err := newAgent(t, tt.f).Status(t.Context())
		if err != nil || got != tt.want {
			t.Errorf("%s: %+v, %v; want %+v", tt.name, got, err, tt.want)
		}
	}
	// Another home folder's agent has the default home's label too: not this one's.
	theirs := &fakeLaunchctl{loaded: true, printed: "x = {\n\tpath = /Users/other/Library/LaunchAgents/" + BaseLabel + ".plist\n\tpid = 4242\n}\n"}
	other := newAgent(t, theirs)
	if _, err := other.Status(t.Context()); !errors.Is(err, loginitem.ErrNoSession) {
		t.Errorf("another home folder's agent: %v", err)
	}
	if removed, err := other.Uninstall(t.Context()); removed || !errors.Is(err, loginitem.ErrNoSession) {
		t.Errorf("uninstall of another's: %v, %v", removed, err)
	}
	if slices.ContainsFunc(theirs.calls, func(c string) bool { return !strings.HasPrefix(c, "print ") }) {
		t.Errorf("it touched another's: %q", theirs.calls)
	}
	mine := &fakeLaunchctl{loaded: true}
	a := newAgent(t, mine)
	mine.printed = "x = {\n\tpath = " + a.Path() + "\n\tpid = 4242\n}\n"
	if got, err := a.Status(t.Context()); err != nil || got.PID != 4242 {
		t.Errorf("its own: %+v, %v", got, err)
	}
	bad := &fakeLaunchctl{loaded: true, printed: "x = {\n\tpid = many\n}\n"}
	if _, err := newAgent(t, bad).Status(t.Context()); err == nil || !strings.Contains(err.Error(), `pid "many"`) {
		t.Errorf("a pid that isn't a number: %v", err)
	}
	if _, err := newAgent(t, &fakeLaunchctl{noGUI: true}).Status(t.Context()); !errors.Is(err, ErrNoGUISession) {
		t.Errorf("without a GUI session: %v", err)
	}
}
