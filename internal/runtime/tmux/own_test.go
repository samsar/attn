package tmux

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/runtime/tmux/own"
	"github.com/samsar/attn/internal/textutil"
)

// carried is a build that carries a tmux of version: a script that says so.
func carried(t *testing.T, version string) func() (own.Tmux, bool) {
	t.Helper()
	return carriedAs(t, version, "#!/bin/sh\necho 'tmux "+version+"'\n")
}

// carriedAs is an attn's own tmux of version whose executable is exe.
func carriedAs(t *testing.T, version, exe string) func() (own.Tmux, bool) {
	t.Helper()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	if _, err := z.Write([]byte(exe)); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256([]byte(exe))
	return func() (own.Tmux, bool) {
		return own.Tmux{Version: version, SHA256: hex.EncodeToString(h[:]), Gzip: b.Bytes()}, true
	}
}

// Where every tmux on PATH is missing, too old or can't run, attn runs its
// own, unpacked in the server's directory, and says what is wrong with the
// system's; where one will do, that one is run and nothing is unpacked.
func TestAttnsOwnTmux(t *testing.T) {
	newer, _ := fakeTmux(t, "3.5a")
	old, oldReal := fakeTmux(t, "3.4")
	odd, _ := fakeTmux(t, "master")
	broken := filepath.Join(t.TempDir(), "tmux")
	if err := os.WriteFile(broken, []byte("#!/bin/sh\nexit 3\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name  string
		path  func(string) []string
		other int // the system's tmuxes among the candidates
		own   string
	}{
		{"too old", found(old), 1, "the system's 3.4 is too old"},
		{"none", notOnPath, 0, "the system has none"},
		{"can't run", found(broken), 1, "the system's can't run"},
		{"can't run, and one too old", found(broken, old), 2, "the system's 3.4 is too old"},
		{"a version attn can't read", found(odd), 1, "attn doesn't know the system's version"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			s := New(filepath.Join(dir, "tmux"), Options{LookPaths: tt.path, Homebrew: []string{}, Own: carried(t, "3.8a")})
			b, err := s.Find(t.Context())
			if err != nil || b.Version != (Version{3, 8, "3.8a"}) || !strings.HasPrefix(b.Path, s.ownDir()+"/3.8a-") {
				t.Fatalf("Find = %+v, %v", b, err)
			}
			if got := s.Survey(t.Context()); got != (model.HostTmux{Version: "3.8a", Starts: true, Own: tt.own}) {
				t.Errorf("Survey = %+v", got)
			}
			got := s.Candidates(t.Context())
			if len(got) != tt.other+1 || got[tt.other] != (Candidate{Path: b.Path, Version: b.Version, Own: tt.own}) {
				t.Fatalf("Candidates = %+v", got)
			}
			for _, c := range got[:tt.other] {
				if c.Why == "" || c.Own != "" {
					t.Errorf("the system's: %+v", c)
				}
			}
		})
	}
	s := New(filepath.Join(t.TempDir(), "tmux"), Options{LookPaths: found(old, newer), Homebrew: []string{}, Own: carried(t, "3.8a")})
	if b, err := s.Find(t.Context()); err != nil || b.Version.Name != "3.5a" {
		t.Errorf("with one that will do: %+v, %v", b, err)
	}
	if got := s.Survey(t.Context()); got != (model.HostTmux{Version: "3.5a", Starts: true}) {
		t.Errorf("with one that will do, Survey = %+v", got)
	}
	if got := s.Candidates(t.Context()); len(got) != 2 || got[0].Path != oldReal || got[1].Own != "" {
		t.Errorf("with one that will do, Candidates = %+v", got)
	}
	if _, err := os.Stat(s.ownDir()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("with one that will do, it unpacked its own: %v", err)
	}
}

// Where attn's own can't run either, the refusal is what it was, with why
// after it.
func TestAttnsOwnTmuxCantRun(t *testing.T) {
	old, oldReal := fakeTmux(t, "3.4")
	// noexec runs the system's tmux, and refuses attn's own as a filesystem
	// mounted noexec does.
	noexec := func(ctx context.Context, cmd procutil.Cmd) ([]byte, error) {
		if strings.Contains(cmd.Path, "/"+ownName+"/") {
			return nil, &fs.PathError{Op: "fork/exec", Path: cmd.Path, Err: fs.ErrPermission}
		}
		return procutil.Run(ctx, cmd)
	}
	home := t.TempDir()
	blocked := filepath.Join(t.TempDir(), "tmux")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(t.TempDir(), "tmux")
	if err := os.WriteFile(broken, []byte("#!/bin/sh\nexit 3\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	brokenReal, err := filepath.EvalSymlinks(broken)
	if err != nil {
		t.Fatal(err)
	}
	mine, _ := carried(t, "3.8a")()
	taken := filepath.Join(home, "f", ownName, "3.8a-"+mine.SHA256[:12], "tmux")
	if err := os.MkdirAll(taken, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, dir string
		path      func(string) []string
		run       func(context.Context, procutil.Cmd) ([]byte, error)
		own       func() (own.Tmux, bool)
		is        error
		says      string // the old refusal
		why       string // why attn's own won't do
		survey    model.HostTmux
	}{
		{"too old, noexec", filepath.Join(home, "a"), found(old), noexec, carried(t, "3.8a"), ErrTooOld,
			"tmux is too old: " + oldReal + " is tmux 3.4; attn needs 3.5 or later: install a newer one from your system's packages",
			"can't run: the system runs no program from " + filepath.Join(home, "a") + " (is it mounted noexec?)",
			model.HostTmux{Version: "3.4", Why: "too old for attn to start agents (3.5 or later)"}},
		{"none, noexec", filepath.Join(home, "b"), notOnPath, noexec, carried(t, "3.8a"), ErrNotInstalled,
			"tmux isn't installed: attn runs agents in tmux 3.5 or later; install it from your system's packages",
			"can't run: the system runs no program from " + filepath.Join(home, "b") + " (is it mounted noexec?)",
			model.HostTmux{Why: "not installed: attn starts agents in tmux 3.5 or later"}},
		{"another tmux than it says", filepath.Join(home, "c"), notOnPath, nil, carried(t, "master"), ErrNotInstalled,
			"tmux isn't installed", `can't run: it says it is "tmux master", which isn't a version attn knows`,
			model.HostTmux{Why: "not installed: attn starts agents in tmux 3.5 or later"}},
		{"nowhere to unpack it", blocked, notOnPath, nil, carried(t, "3.8a"), ErrNotInstalled,
			"tmux isn't installed", "can't be unpacked: not a directory (mkdir " + blocked + "/own)",
			model.HostTmux{Why: "not installed: attn starts agents in tmux 3.5 or later"}},
		{"a folder where it goes", filepath.Join(home, "f"), notOnPath, nil, carried(t, "3.8a"), ErrNotInstalled,
			"tmux isn't installed", "can't be unpacked: file exists (rename " + taken + ")",
			model.HostTmux{Why: "not installed: attn starts agents in tmux 3.5 or later"}},
		{"no program this system runs", filepath.Join(home, "d"), notOnPath, nil, carriedAs(t, "3.8a", "\x7fELF of another kind\n"), ErrNotInstalled,
			"tmux isn't installed", "can't run: exec format error",
			model.HostTmux{Why: "not installed: attn starts agents in tmux 3.5 or later"}},
		{"nor does the system's run", filepath.Join(home, "e"), found(broken), nil, carriedAs(t, "3.8a", "\x7fELF of another kind\n"), nil,
			"ask " + brokenReal + " its version: exit status 3", "can't run: exec format error",
			model.HostTmux{Why: "the system's can't run"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := New(tt.dir, Options{LookPaths: tt.path, Homebrew: []string{}, Run: tt.run, Own: tt.own})
			mine, _ := tt.own()
			_, err := s.Find(t.Context())
			if tt.is != nil && !errors.Is(err, tt.is) || !strings.HasPrefix(err.Error(), tt.says) ||
				!strings.Contains(err.Error(), "; attn's own, "+mine.Version+", ") || !strings.HasSuffix(err.Error(), tt.why) {
				t.Errorf("Find: %v", err)
			}
			got := s.Survey(t.Context())
			if got.Version != tt.survey.Version || got.Starts || got.Own != "" ||
				!strings.HasPrefix(got.Why, tt.survey.Why+"; attn's own, "+mine.Version+", ") || !strings.HasSuffix(got.Why, tt.why) {
				t.Errorf("Survey = %+v", got)
			}
			// A host's words are cut to 200 on their way to the Mac.
			if cause, _, _ := strings.Cut(tt.why, "/"); !strings.Contains(textutil.Clean(got.Why, 200), cause) || strings.Count(got.Why, "/tmux") > 1 {
				t.Errorf("cut, it doesn't say %q, or it names a file twice: %s", cause, got.Why)
			}
			c := s.Candidates(t.Context())
			if last := c[len(c)-1]; last.Own == "" || !strings.HasSuffix(last.Why, tt.why) || last.Version.Name != mine.Version {
				t.Errorf("Candidates = %+v", c)
			}
		})
	}
}

// Starting a server records the tmux that starts it and removes the other
// tmuxes of attn's own: an older attn's, and any once the system's will
// do.
func TestCreatorPrunesAttnsOwnTmux(t *testing.T) {
	dir := t.TempDir()
	start := func(path func(string) []string, version string) (record string) {
		t.Helper()
		s := New(dir, Options{LookPaths: path, Homebrew: []string{}, Own: carried(t, version)})
		bin, running, err := s.creator(t.Context())
		if err != nil || running {
			t.Fatalf("creator = %q, %v, %v", bin, running, err)
		}
		b, err := os.ReadFile(s.recordFile())
		if err != nil || strings.TrimSpace(string(b)) != bin {
			t.Fatalf("recorded %q (%v), not %s", b, err, bin)
		}
		return bin
	}
	unpacked := func() []string {
		t.Helper()
		entries, err := os.ReadDir(filepath.Join(dir, ownName))
		if err != nil {
			t.Fatal(err)
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return names
	}
	first := start(notOnPath, "3.8a")
	if got := unpacked(); len(got) != 1 || got[0] != filepath.Base(filepath.Dir(first)) {
		t.Errorf("unpacked %q, with %s recorded", got, first)
	}
	second := start(notOnPath, "3.9")
	if got := unpacked(); len(got) != 1 || got[0] != filepath.Base(filepath.Dir(second)) {
		t.Errorf("unpacked %q, with %s recorded", got, second)
	}
	system, resolved := fakeTmux(t, "3.9a")
	if got := start(found(system), "3.9"); got != resolved {
		t.Errorf("started %s, want the system's %s", got, resolved)
	}
	if got := unpacked(); len(got) != 0 {
		t.Errorf("%q left, with the system's in use", got)
	}
}

// Runs hosted by attn's own tmux, as only a Linux build has it: an attn
// that has another of its own by then, or finds the system's upgraded,
// keeps to the tmux that started the server, file and all, until it ends.
func TestRunsInAttnsOwnTmux(t *testing.T) {
	if _, ok := own.Embedded(); !ok {
		t.Skip("this build carries no tmux")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{Env: os.Environ(), Exec: []string{self, execRun}, LookPaths: notOnPath, Homebrew: []string{}}
	s := New(shortDir(t), opts)
	b, err := s.Find(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { kill(t, s, b.Path) })
	create(t, s, "r-000000000001", agentEnv())
	upgraded, upgradedReal := fakeTmux(t, "3.9")
	for name, later := range map[string]Options{
		"another of attn's own": {Env: opts.Env, Exec: opts.Exec, LookPaths: notOnPath, Homebrew: []string{}, Own: carried(t, "3.9")},
		"the system's upgraded": {Env: opts.Env, Exec: opts.Exec, LookPaths: found(upgraded), Homebrew: []string{}},
	} {
		s := New(s.dir, later)
		if found, err := s.Find(t.Context()); err != nil || found.Version.Name != "3.9" {
			t.Fatalf("%s: Find = %+v, %v", name, found, err)
		}
		if l, err := s.List(t.Context()); err != nil || l.Client != (Client{Path: b.Path}) || l.Version != b.Version.Name || len(l.Sessions) != 1 {
			t.Errorf("%s: %+v, %v; want the server's own %s", name, l, err, b.Path)
		}
		if bin, running, err := s.creator(t.Context()); err != nil || !running || bin != b.Path {
			t.Errorf("%s: the next run would start by %s (running %v), %v", name, bin, running, err)
		}
		// The record gone, a process still runs the file.
		s.pruneOwn(upgradedReal)
		if _, err := os.Stat(b.Path); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	kill(t, s, b.Path)
	s.pruneOwn(upgradedReal)
	if _, err := os.Stat(b.Path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("it stays once the server has ended: %v", err)
	}
}
