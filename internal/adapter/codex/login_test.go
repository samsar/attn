package codex

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/textutil"
)

// hostWorld is a world on a host, whose Codex home is ~/.codex, and which finds
// codex on the login shell's PATH alone.
func hostWorld(t *testing.T) (w *world, userHome string) {
	t.Helper()
	w = newWorld(t)
	userHome = t.TempDir()
	cfg := w.a.cfg
	cfg.Bin, cfg.Home, cfg.OnHost, cfg.UserHome = "", filepath.Join(userHome, ".codex"), true, userHome
	cfg.LookPath = func(string) (string, error) { return "", errors.New("none") }
	w.a = New(cfg)
	return w, userHome
}

// codexIn puts a codex in a new folder, for a PATH.
func codexIn(t *testing.T) (dir string) { return filepath.Dir(standIn(t)) }

// On a host Codex is the login shell's, as that was last read, so one installed
// or moved since the node started is found; and it is asked things in that
// shell's environment.
func TestCodexOfTheLoginShell(t *testing.T) {
	w, _ := hostWorld(t)
	if got := w.a.Path(); got != "" {
		t.Errorf("before any: %q", got)
	}
	first, second := codexIn(t), codexIn(t)
	for _, dir := range []string{first, second} {
		w.a.Login([]string{"PATH=/none:" + dir, "CODEX_THREAD_ID=x", "NODE=/opt/node"})
		if got := w.a.Path(); got != filepath.Join(dir, "codex") {
			t.Errorf("found %q, want it in %s", got, dir)
		}
	}
	if got := w.a.env(); !slices.Equal(got, []string{"PATH=/none:" + second, "NODE=/opt/node"}) {
		t.Errorf("asked in %q", got)
	}
	w.a.Login([]string{"PATH=/none"})
	if _, err := w.a.Launch(node.RunSpec{}); w.a.Path() != "" || !errors.Is(err, node.ErrNotInstalled) {
		t.Errorf("taken away: %q, %v", w.a.Path(), err)
	}

	mac := newWorld(t)
	mac.a.cfg.Env = []string{"PATH=/usr/bin"}
	if mac.a.Login([]string{"PATH=" + first}); mac.a.Path() != "/opt/codex" || !slices.Equal(mac.a.env(), []string{"PATH=/usr/bin"}) {
		t.Errorf("on this machine: %q in %q", mac.a.Path(), mac.a.env())
	}
}

// The home stays the one the node started with: a login shell that names
// another is logged once, by no path, and starts no agent attn wouldn't see,
// saying what to do there; the agents attn has go on in their own.
func TestAHostsCodexHomeMoved(t *testing.T) {
	w, userHome := hostWorld(t)
	other, bin := t.TempDir(), "PATH="+codexIn(t)
	for _, tt := range []struct {
		home  string
		warns int
	}{
		{"", 0}, {filepath.Join(userHome, ".codex"), 0}, {"relative", 0}, {other, 1}, {other, 1}, {"", 1}, {other, 2},
	} {
		w.a.Login([]string{bin, "CODEX_HOME=" + tt.home})
		if n := strings.Count(w.log.String(), "level=WARN"); n != tt.warns {
			t.Fatalf("CODEX_HOME %q: warned %d times, want %d: %s", tt.home, n, tt.warns, &w.log)
		}
	}
	if strings.Contains(w.log.String(), other) {
		t.Errorf("the log names the home: %s", &w.log)
	}
	env := []string{bin, "HOME=" + userHome, "CODEX_HOME=" + other}
	_, err := w.a.Launch(node.RunSpec{Dir: "/w", Env: env})
	if !errors.Is(err, node.ErrCantStart) || !strings.Contains(err.Error(), "end attn node serve there") || strings.Contains(err.Error(), "config.yaml") || strings.Contains(err.Error(), "daemon") {
		t.Errorf("a start: %v", err)
	}
	if _, err := w.a.Launch(node.RunSpec{Dir: "/w", Env: []string{bin, "HOME=" + userHome, "CODEX_HOME=codex"}}); !errors.Is(err, node.ErrCantStart) ||
		!strings.HasSuffix(err.Error(), ": make CODEX_HOME a whole path in the login shell there: it is codex, another folder for each agent") {
		t.Errorf("a start in a home of each folder's: %v", err)
	}
	if err := os.Mkdir(filepath.Join(userHome, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd, err := w.a.Launch(node.RunSpec{Dir: "/w", Env: env, Resume: turnsThread})
	if err != nil || homeOf(cmd.Env, "/w") != filepath.Join(userHome, ".codex") {
		t.Errorf("a resume: in %q, %v", cmd.Env, err)
	}
}

// Codex makes its default home as it first runs, and stops where a variable
// names one that isn't there: attn says so, and what to do on the host.
func TestLaunchOnAHostWithoutAHome(t *testing.T) {
	w, userHome := hostWorld(t)
	bin := codexIn(t)
	w.a.Login([]string{"PATH=" + bin})
	cmd, err := w.a.Launch(node.RunSpec{Dir: "/w", Env: []string{"PATH=" + bin, "HOME=" + userHome}})
	if err != nil || len(cmd.Argv) == 0 || cmd.Argv[0] != filepath.Join(bin, "codex") {
		t.Errorf("none yet: %q, %v", cmd.Argv, err)
	}
	gone := filepath.Join(t.TempDir(), "gone")
	cfg := w.a.cfg
	cfg.Home = gone
	a := New(cfg)
	a.Login([]string{"PATH=" + bin, "CODEX_HOME=" + gone})
	want := node.ErrCantStart.Error() + ": make the folder CODEX_HOME names there, or unset it: Codex makes no home but its default, and " + gone + " isn't there"
	if _, err := a.Launch(node.RunSpec{Dir: "/w", Env: []string{"PATH=" + bin, "CODEX_HOME=" + gone}}); err == nil || err.Error() != want {
		t.Errorf("one named: %v, want %q", err, want)
	}
}

// A host's words reach you cut to 200 characters, so what to do comes before
// the paths, however long.
func TestAHostsRefusalsSayWhatToDo(t *testing.T) {
	w, _ := hostWorld(t)
	long := "/home/dev/" + strings.Repeat("a-long-folder-name/", 10)
	bin := "PATH=" + codexIn(t)
	for reads, want := range map[string]string{long + "old": "end attn node serve there, and attn starts it again on Codex's new home", long + "new": "make the folder CODEX_HOME names there, or unset it"} {
		cfg := w.a.cfg
		cfg.Home = reads
		a := New(cfg)
		a.Login([]string{bin})
		_, err := a.Launch(node.RunSpec{Dir: "/w", Env: []string{bin, "CODEX_HOME=" + long + "new"}})
		if !errors.Is(err, node.ErrCantStart) || !strings.Contains(textutil.Clean(err.Error(), 200), want) {
			t.Errorf("reading %s: %v; want %q within 200 characters", reads, err, want)
		}
	}
}

// What you do about attn's hooks on a host is done there, in the agent itself.
func TestAHostsHooksWaitThere(t *testing.T) {
	w := newWorld(t)
	w.a.cfg.OnHost, w.a.trust.onHost = true, true
	say := w.asking(hookAnswer("attn's untrusted"))
	w.write(filepath.Join(w.dir, "hooks.json"), `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/home/dev/.attn/bin/attn hook codex Stop"}]}]}}`)
	if installed, waiting := w.answered(); installed || waiting != "trust them as a Codex agent opens there, or in its /hooks" {
		t.Errorf("installed %v, waiting %q", installed, waiting)
	}
	say(hookAnswer("attn's trusted"))
	w.write(filepath.Join(w.dir, "config.toml"), "[hooks]\n")
	w.pass(askEvery)
	if installed, waiting := w.answered(); !installed || waiting != "" {
		t.Errorf("trusted: installed %v, waiting %q", installed, waiting)
	}

	w = newWorld(t)
	w.a.cfg.OnHost, w.a.trust.onHost, w.a.cfg.Bin = true, true, ""
	w.a.cfg.LookPath = func(string) (string, error) { return "", errors.New("none") }
	w.write(filepath.Join(w.dir, "hooks.json"), `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/home/dev/.attn/bin/attn hook codex Stop"}]}]}}`)
	if w.answered(); w.a.HooksUnsure() != "there is no codex on the login PATH to ask whether it runs them" {
		t.Errorf("no codex there: %q", w.a.HooksUnsure())
	}
}
