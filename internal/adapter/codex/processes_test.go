package codex

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/platform"
)

func TestProgramOf(t *testing.T) {
	const daemon = "/Users/test/.codex/packages/app-server-daemon/releases/0.180.0-aarch64-apple-darwin/bin/codex"
	for _, tt := range []struct {
		argv string
		want Program
	}{
		{"codex", ProgramTUI},
		{"/Users/test/.local/bin/codex --no-daemon -m gpt-6.3-astra", ProgramTUI},
		{"codex resume " + turnsThread + " --no-daemon", ProgramTUI},
		{"codex -c model=x resume --last", ProgramTUI},
		{"codex fork " + turnsThread, ProgramTUI},
		{"codex agents", ProgramTUI},
		{"codex fix the build", ProgramTUI},
		{"codex -m exec", ProgramTUI},       // a model's name
		{"codex -- exec", ProgramTUI},       // a prompt
		{"codex -i a.png exec", ProgramTUI}, // two images
		{"codex-aarch64-apple-darwin", ProgramTUI},
		{"codex-x86_64-unknown-linux-musl resume", ProgramTUI},
		{"codex exec --json hi", ProgramExec},
		{"codex -m gpt-6.3-astra e hi", ProgramExec},
		{"codex review", ProgramExec},
		{daemon + " app-server --listen unix:// --analytics-default-enabled --managed-daemon", ProgramDaemon},
		{daemon + " app-server daemon pid-update-loop", ProgramUpdater},
		{"codex app-server", ProgramServer},
		{"codex login", ProgramCommand},
		{"codex update", ProgramCommand},
		{"codex-code-mode-host", NotCodex},
		{"vim codex", NotCodex},
		{"", NotCodex},
	} {
		argv := strings.Fields(tt.argv)
		if got := ProgramOf(argv); got != tt.want || Matches(argv) != (tt.want == ProgramTUI) {
			t.Errorf("ProgramOf(%q) = %q, want %q", tt.argv, got, tt.want)
		}
	}
}

// lock opens the lock file name as a process that has run its thread since
// began does.
func (h *testHome) lock(name string, began time.Time) *os.File {
	h.t.Helper()
	path := filepath.Join(h.dir, locksDir, name)
	h.write(path, "")
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { f.Close() })
	if err := os.Chtimes(path, began, began); err != nil {
		h.t.Fatal(err)
	}
	return f
}

// This test's own process holds the files a TUI would.
func TestHeldThreads(t *testing.T) {
	h := recordedHome(t)
	pid := os.Getpid()
	held := func(want ...string) {
		t.Helper()
		if got, err := h.read.HeldThreads(pid); err != nil || !slices.Equal(got, want) {
			t.Errorf("held = %q, %v; want %q", got, err, want)
		}
	}
	shows := func(want string) {
		t.Helper()
		if got, err := h.read.ThreadOf(t.Context(), pid); err != nil || got != want {
			t.Errorf("thread = %q, %v; want %q", got, err, want)
		}
	}
	held()
	shows("")
	h.write(filepath.Join(h.dir, locksDir, killedThread+lockExt), "") // left by a process killed
	h.lock(".coordination.lock", at(0))
	h.lock("notes"+lockExt, at(0))
	h.lock(threadN(9), at(0))                                                     // not a lock file
	watched, err := os.Open(filepath.Join(h.dir, locksDir, killedThread+lockExt)) // by whoever watches the folder
	if err != nil {
		t.Fatal(err)
	}
	defer watched.Close()
	held()

	root := h.lock(rootThread+lockExt, at(0))
	h.lock(guardianThread+lockExt, at(1))
	h.lock(childThread+lockExt, at(60))
	held(guardianThread, rootThread, childThread)
	shows(rootThread)

	fresh := h.lock(threadN(1)+lockExt, at(120)) // after /new, not prompted yet
	shows("")
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	shows(threadN(1))
	if err := fresh.Close(); err != nil {
		t.Fatal(err)
	}
	shows("")

	other := newHome(t)
	if got, err := other.read.HeldThreads(pid); err != nil || len(got) != 0 {
		t.Errorf("another home's: %q, %v", got, err)
	}
}

// A home reached by a link, or typed in another case where the disk takes
// either, is the one whose locks a process holds.
func TestHeldThreadsOfAHomeByAnotherName(t *testing.T) {
	h := newHome(t)
	h.lock(rootThread+lockExt, at(0))
	link := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(h.dir, link); err != nil {
		t.Fatal(err)
	}
	names := []string{link}
	// t.TempDir's folder is named after the test, so has letters to change.
	if shouted := strings.Replace(h.dir, "TestHeld", "TESTHELD", 1); shouted != h.dir {
		if _, err := os.Stat(shouted); err == nil {
			names = append(names, shouted)
		}
	}
	if runtime.GOOS == "darwin" && len(names) == 1 {
		t.Log("the disk tells cases apart: only the link is checked")
	}
	for _, name := range names {
		if got, err := NewReader(name, nil).HeldThreads(os.Getpid()); err != nil || !slices.Equal(got, []string{rootThread}) {
			t.Errorf("held in %s = %q, %v; want %q", name, got, err, rootThread)
		}
	}
}

// Which of the threads a TUI holds it shows, as its reviewer's come and go.
func TestThreadShown(t *testing.T) {
	yours, reviewer, subagent := kind{root: true}, kind{reviewer: true}, kind{subagent: true}
	silent := func(id string, second int) heldThread { return heldThread{id: id, since: at(second), silent: true} }
	said := func(id string, second int, k kind) heldThread { return heldThread{id: id, since: at(second), kind: k} }
	for _, tt := range []struct {
		name string
		held []heldThread
		want string
	}{
		{"none", nil, ""},
		{"just opened", []heldThread{silent("a", 0), silent("b", 1)}, "a"},
		{"just opened, in one tick of the clock", []heldThread{silent("b", 0), silent("a", 0)}, "a"},
		{"just opened, you its reviewer", []heldThread{silent("a", 0)}, "a"},
		{"prompted, nothing reviewed yet", []heldThread{said("a", 0, yours), silent("b", 1)}, "a"},
		{"reviewed", []heldThread{said("a", 0, yours), said("b", 1, reviewer)}, "a"},
		{"a second reviewer's, later", []heldThread{said("a", 0, yours), said("b", 1, reviewer), said("c", 500, reviewer)}, "a"},
		{"a subagent, its reviewer waiting", []heldThread{said("a", 0, yours), silent("b", 1), said("c", 60, subagent), silent("d", 61)}, "a"},
		{"two subagents at once", []heldThread{said("a", 0, yours), silent("b", 1), said("c", 60, subagent), said("d", 60, subagent), silent("e", 61), silent("f", 61)}, "a"},
		{"after /new", []heldThread{said("a", 0, yours), silent("b", 1), silent("c", 60), silent("d", 61)}, ""},
		{"after /new, nothing prompted before it", []heldThread{silent("a", 0), silent("b", 1), silent("c", 60), silent("d", 61)}, ""},
		{"after /new, you the reviewer", []heldThread{said("a", 0, yours), silent("b", 60)}, ""},
		{"after /new at once", []heldThread{silent("a", 0), silent("b", 1), silent("c", 3), silent("d", 4)}, ""},
		{"after /new, the first let go", []heldThread{silent("c", 60), silent("d", 61)}, "c"},
		{"beside one of Codex's own", []heldThread{said("a", 0, yours), said("m", 1, kind{}), silent("b", 2)}, "a"},
	} {
		if got := shown(tt.held); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}

// A thread resumed long after it was made has a new lock file, and its
// reviewer's comes just after that.
func TestThreadOfAResumedThread(t *testing.T) {
	h := recordedHome(t)
	h.lock(turnsThread+lockExt, at(9000))
	h.lock(threadN(1)+lockExt, at(9001))
	if got, err := h.read.ThreadOf(t.Context(), os.Getpid()); err != nil || got != turnsThread {
		t.Errorf("thread = %q, %v", got, err)
	}
}

func TestHeldThreadsOfAProcessThatIsGone(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if _, err := newHome(t).read.HeldThreads(cmd.Process.Pid); !errors.Is(err, platform.ErrNoProcess) {
		t.Errorf("err = %v, want ErrNoProcess", err)
	}
}

func TestVersionOfPath(t *testing.T) {
	for path, want := range map[string]string{
		"/Users/test/.codex/packages/standalone/releases/0.180.0-aarch64-apple-darwin/bin/codex":         "0.180.0",
		"/Users/test/.codex/packages/app-server-daemon/releases/0.181.2-x86_64-unknown-linux-musl":       "0.181.2",
		"/usr/local/lib/codex/releases/rust-v0.180.0-x86_64-unknown-linux-musl/codex":                    "0.180.0",
		"/Users/test/.codex/packages/standalone/releases/0.181.0-alpha.3-aarch64-apple-darwin/bin/codex": "0.181.0-alpha.3",
		"/opt/homebrew/Caskroom/codex/0.180.0/codex-aarch64-apple-darwin":                                "0.180.0",
		"/usr/local/bin/codex":               "",
		"/Users/test/projects/1.2.3/codex":   "",
		"/Users/test/releases/codex/current": "",
	} {
		if got := VersionOfPath(path); got != want {
			t.Errorf("VersionOfPath(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestInstalledVersions(t *testing.T) {
	h := newHome(t)
	link := func(kind, version string) string {
		t.Helper()
		dir := filepath.Join(h.dir, "packages", kind)
		h.write(filepath.Join(dir, "releases", version+"-aarch64-apple-darwin", "bin", "codex"), "")
		if err := os.Symlink(filepath.Join("releases", version+"-aarch64-apple-darwin"), filepath.Join(dir, "current")); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(dir, "current", "bin", "codex")
	}
	if got := h.read.DaemonVersion(); got != "" {
		t.Errorf("no daemon: %q", got)
	}
	cli := filepath.Join(h.dir, "codex")
	if err := os.Symlink(link("standalone", "0.180.0"), cli); err != nil {
		t.Fatal(err)
	}
	link("app-server-daemon", "0.179.1")
	if got, daemon := InstalledVersion(cli), h.read.DaemonVersion(); got != "0.180.0" || daemon != "0.179.1" {
		t.Errorf("versions = %q, daemon %q", got, daemon)
	}
	if got := InstalledVersion(filepath.Join(h.dir, "gone")); got != "" {
		t.Errorf("none installed: %q", got)
	}
}
