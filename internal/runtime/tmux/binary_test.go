package tmux

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux/own"
)

func TestParseVersion(t *testing.T) {
	for _, tt := range []struct {
		out  string
		want Version
		ok   bool
	}{
		{"tmux 3.8\n", Version{3, 8, "3.8"}, true},
		{"tmux 3.5a", Version{3, 5, "3.5a"}, true},
		{"tmux 3.10", Version{3, 10, "3.10"}, true},
		{"tmux next-3.9", Version{3, 9, "next-3.9"}, true},
		{"tmux 3.4", Version{3, 4, "3.4"}, true},
		{"tmux master", Version{}, false},
		{"tmux openbsd-7.6", Version{}, false},
		{"", Version{}, false},
	} {
		got, ok := parseVersion(tt.out)
		if got != tt.want || ok != tt.ok {
			t.Errorf("parseVersion(%q) = %+v, %v; want %+v, %v", tt.out, got, ok, tt.want, tt.ok)
		}
	}
	for _, tt := range []struct {
		v    Version
		want bool
	}{
		{Version{3, 5, "3.5"}, true}, {Version{3, 8, "3.8"}, true}, {Version{4, 0, "4.0"}, true},
		{Version{3, 4, "3.4"}, false}, {Version{2, 9, "2.9"}, false},
	} {
		if got := tt.v.atLeast(minVersion); got != tt.want {
			t.Errorf("%s at least %s: %v, want %v", tt.v, minVersion, got, tt.want)
		}
	}
}

// fakeTmux lays out a tmux reporting version the way Homebrew does (a
// versioned file linked from bin/tmux) and returns the link and its target.
func fakeTmux(t *testing.T, version string) (link, file string) {
	t.Helper()
	prefix := t.TempDir()
	file = filepath.Join(prefix, "Cellar", "tmux", "x", "bin", "tmux")
	link = filepath.Join(prefix, "bin", "tmux")
	for _, dir := range []string{filepath.Dir(file), filepath.Dir(link)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(file, []byte("#!/bin/sh\necho 'tmux "+version+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	// On macOS the temp directory itself is under a symlink.
	resolved, err := filepath.EvalSymlinks(file)
	if err != nil {
		t.Fatal(err)
	}
	return link, resolved
}

// notOnPath is a PATH without tmux.
func notOnPath(string) []string { return nil }

// noOwn is a build that carries no tmux, as the Mac's.
func noOwn() (own.Tmux, bool) { return own.Tmux{}, false }

// found is a PATH with a tmux at each of paths, in order.
func found(paths ...string) func(string) []string {
	return func(string) []string { return paths }
}

// Find picks the first tmux 3.5+ on PATH, in its order, then Homebrew's,
// resolved to its versioned file; otherwise it names each one found and
// how to fix it (Homebrew where attn looks for it, else the system's
// packages).
func TestFind(t *testing.T) {
	onPath, onPathReal := fakeTmux(t, "3.9")
	brew, brewReal := fakeTmux(t, "3.8")
	old, oldReal := fakeTmux(t, "3.4")
	older, olderReal := fakeTmux(t, "3.3")
	odd, oddReal := fakeTmux(t, "master")
	missing := filepath.Join(t.TempDir(), "tmux")
	broken := filepath.Join(t.TempDir(), "tmux")
	if err := os.WriteFile(broken, []byte("#!/bin/sh\nexit 3\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	brokenReal, err := filepath.EvalSymlinks(broken)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name     string
		path     func(string) []string
		homebrew []string
		want     Binary
		err      error
		says     string
	}{
		{"on PATH", found(onPath), []string{brew}, Binary{onPathReal, Version{3, 9, "3.9"}}, nil, ""},
		{"PATH's first too old, a later one not", found(old, onPath), []string{}, Binary{onPathReal, Version{3, 9, "3.9"}}, nil, ""},
		{"one on PATH twice", found(old, old, onPath), []string{}, Binary{onPathReal, Version{3, 9, "3.9"}}, nil, ""},
		{"Homebrew's", notOnPath, []string{missing, brew}, Binary{brewReal, Version{3, 8, "3.8"}}, nil, ""},
		{"Homebrew's, PATH's too old", found(older), []string{brew}, Binary{brewReal, Version{3, 8, "3.8"}}, nil, ""},
		{"none", notOnPath, []string{missing}, Binary{}, ErrNotInstalled, "install it with brew install tmux"},
		{"too old", notOnPath, []string{old}, Binary{}, ErrTooOld,
			"tmux is too old: " + oldReal + " is tmux 3.4; attn needs 3.5 or later: upgrade it with brew upgrade tmux"},
		{"each too old", found(older), []string{old}, Binary{}, ErrTooOld,
			olderReal + " is tmux 3.3; " + oldReal + " is tmux 3.4; attn needs 3.5 or later: upgrade it with brew upgrade tmux"},
		{"PATH's too old, none of Homebrew's", found(older), []string{missing}, Binary{}, ErrTooOld,
			olderReal + " is tmux 3.3; attn needs 3.5 or later: install Homebrew's with brew install tmux"},
		{"none, without Homebrew (Linux)", notOnPath, []string{}, Binary{}, ErrNotInstalled, "attn runs agents in tmux 3.5 or later; install it from your system's packages"},
		{"too old, without Homebrew (Linux)", found(old), []string{}, Binary{}, ErrTooOld,
			oldReal + " is tmux 3.4; attn needs 3.5 or later: install a newer one from your system's packages, or put one on the login PATH, which attn tries in order"},
		{"each on PATH too old (Linux)", found(old, older), []string{}, Binary{}, ErrTooOld,
			oldReal + " is tmux 3.4; " + olderReal + " is tmux 3.3; attn needs 3.5 or later: install a newer one from your system's packages, or put one on the login PATH, which attn tries in order"},
		{"a version attn can't read", notOnPath, []string{odd}, Binary{}, ErrTooOld, oddReal + ` says it is "tmux master", which isn't a version attn knows`},
		{"one that won't say", found(broken), []string{missing}, Binary{}, nil, "ask " + brokenReal + " its version: exit status 3"},
		{"one that won't say, and one too old", found(broken), []string{old}, Binary{}, ErrTooOld,
			"ask " + brokenReal + " its version: exit status 3; " + oldReal + " is tmux 3.4"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := New(t.TempDir(), Options{LookPaths: tt.path, Homebrew: tt.homebrew, Own: noOwn})
			got, err := s.Find(t.Context())
			if got != tt.want || (tt.err != nil && !errors.Is(err, tt.err)) || (tt.says != "" && (err == nil || !strings.Contains(err.Error(), tt.says))) ||
				(tt.err == nil && tt.says == "" && err != nil) {
				t.Errorf("Find = %+v, %v; want %+v, %v saying %q", got, err, tt.want, tt.err, tt.says)
			}
		})
	}
}

// Survey says, as a node's handshake carries it, the tmux attn starts
// agents in, or the first one too old and why, or none installed.
func TestSurvey(t *testing.T) {
	ok, _ := fakeTmux(t, "3.5a")
	old, _ := fakeTmux(t, "3.4")
	older, _ := fakeTmux(t, "3.3")
	for _, tt := range []struct {
		name     string
		path     func(string) []string
		homebrew []string
		want     model.HostTmux
	}{
		{"one it starts agents in", found(ok), []string{}, model.HostTmux{Version: "3.5a", Starts: true}},
		{"too old", found(old), []string{}, model.HostTmux{Version: "3.4", Why: "too old for attn to start agents (3.5 or later)"}},
		{"each too old: the first", found(older), []string{old}, model.HostTmux{Version: "3.3", Why: "too old for attn to start agents (3.5 or later)"}},
		{"one on PATH after one too old", found(old, ok), []string{}, model.HostTmux{Version: "3.5a", Starts: true}},
		{"none", notOnPath, []string{}, model.HostTmux{Why: "not installed: attn starts agents in tmux 3.5 or later"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := New(t.TempDir(), Options{LookPaths: tt.path, Homebrew: tt.homebrew, Own: noOwn}).Survey(t.Context()); got != tt.want {
				t.Errorf("Survey = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// Every tmux on PATH that may be run is a candidate, in PATH's order, not
// only the first: Ubuntu's /bin/tmux 3.4 before /usr/local/bin/tmux 3.8,
// a PATH a profile sets, is no reason to refuse. Relative directories,
// files that can't be run and folders named tmux are skipped.
func TestEachTmuxOnPath(t *testing.T) {
	system, systemReal := fakeTmux(t, "3.4")
	local, localReal := fakeTmux(t, "3.8")
	unrunnable := filepath.Join(t.TempDir(), "tmux")
	if err := os.WriteFile(unrunnable, []byte("#!/bin/sh\necho 'tmux 3.9'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	folder := t.TempDir()
	if err := os.Mkdir(filepath.Join(folder, "tmux"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := strings.Join([]string{"bin", "", filepath.Dir(system), filepath.Dir(unrunnable), folder, t.TempDir(), filepath.Dir(local)}, string(filepath.ListSeparator))
	if got, want := onPath(path, "tmux"), []string{system, local}; !slices.Equal(got, want) {
		t.Errorf("onPath = %q, want %q", got, want)
	}
	t.Setenv("PATH", path)
	got, err := New(t.TempDir(), Options{Homebrew: []string{}}).Find(t.Context())
	if want := (Binary{localReal, Version{3, 8, "3.8"}}); err != nil || got != want {
		t.Errorf("Find = %+v, %v; want %+v", got, err, want)
	}
	t.Setenv("PATH", filepath.Dir(system))
	if _, err := New(t.TempDir(), Options{Homebrew: []string{}, Own: noOwn}).Find(t.Context()); !errors.Is(err, ErrTooOld) || !strings.Contains(err.Error(), systemReal+" is tmux 3.4") {
		t.Errorf("Find with only the system's: %v", err)
	}
}

// literal escapes a trailing ";", which tmux reads as the end of a command.
func TestLiteral(t *testing.T) {
	for in, want := range map[string]string{
		"plain": "plain", ";": `\;`, "a;": `a\;`, "a;b": "a;b", `a\;`: `a\\;`, "": "",
	} {
		if got := literal(in); got != want {
			t.Errorf("literal(%q) = %q, want %q", in, got, want)
		}
	}
}

// A run's env drops what tmux sets for panes, what names the launching
// terminal (Rex's pane vars, but not its server), and PWD; tmux itself
// gets only the user's identity and a system PATH.
func TestEnvironments(t *testing.T) {
	env := []string{"TERM=xterm-ghostty", "TERM_PROGRAM=ghostty", "TERM_PROGRAM_VERSION=1.3.1", "COLORTERM=truecolor", "TMUX=/x,1,0", "TMUX_PANE=%1",
		"LC_TERMINAL=iTerm2", "LC_TERMINAL_VERSION=3.6.6", "ITERM_SESSION_ID=w0t0p0:x", "ITERM_PROFILE=Default", "TERM_SESSION_ID=x", "COLORFGBG=7;0",
		"GHOSTTY_RESOURCES_DIR=/x", "GHOSTTY_BIN_DIR=/x", "KITTY_WINDOW_ID=1", "WEZTERM_PANE=1", "PWD=/Users/test/elsewhere",
		"REX_SESSION=session:x", "REX_BLOCK=block:x", "REX_CLIENT=client:x", "REX_BIN_DIR=/x", "REX_SERVER=unix:///x",
		"HOME=/Users/test", "USER=test", "LOGNAME=test", "PATH=/opt/homebrew/bin:/usr/bin", "SSH_AUTH_SOCK=/tmp/agent", "TERMINFO_DIRS=/x",
		"LC_ALL=en_US.UTF-8", "OLDPWD=/x", "EMPTY="}
	if got, want := paneEnv(env), []string{"REX_SERVER=unix:///x", "HOME=/Users/test", "USER=test", "LOGNAME=test", "PATH=/opt/homebrew/bin:/usr/bin", "SSH_AUTH_SOCK=/tmp/agent", "TERMINFO_DIRS=/x",
		"LC_ALL=en_US.UTF-8", "OLDPWD=/x", "EMPTY="}; !slices.Equal(got, want) {
		t.Errorf("paneEnv = %q, want %q", got, want)
	}
	if got, want := tmuxEnv(env), []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "HOME=/Users/test", "USER=test", "LOGNAME=test"}; !slices.Equal(got, want) {
		t.Errorf("tmuxEnv = %q, want %q", got, want)
	}
}

// The tmux socket path is as long as the daemon's attn.sock, so if one fits
// the Unix socket path limit, so does the other.
func TestSocketFitsWhereTheDaemonsDoes(t *testing.T) {
	if s := New("/h/tmux", Options{}); len(s.Socket()) != len("/h/attn.sock") {
		t.Errorf("%s is %d bytes; /h/attn.sock is %d", s.Socket(), len(s.Socket()), len("/h/attn.sock"))
	}
}

// Candidates lists each tmux Find tries, once each, in its order, with
// its version, or why attn starts no agents with it: too old, a version it
// doesn't know, or one it couldn't ask.
func TestCandidates(t *testing.T) {
	newer, newerReal := fakeTmux(t, "3.8")
	old, oldReal := fakeTmux(t, "3.4")
	odd, oddReal := fakeTmux(t, "master")
	broken := filepath.Join(t.TempDir(), "tmux")
	if err := os.WriteFile(broken, []byte("#!/bin/sh\nexit 3\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	brokenReal, err := filepath.EvalSymlinks(broken)
	if err != nil {
		t.Fatal(err)
	}
	s := New(t.TempDir(), Options{LookPaths: found(newer, old, newer, odd, broken), Homebrew: []string{}})
	got := s.Candidates(t.Context())
	if len(got) != 4 || got[0] != (Candidate{Path: newerReal, Version: Version{3, 8, "3.8"}}) ||
		got[1] != (Candidate{Path: oldReal, Version: Version{3, 4, "3.4"}, Why: oldReal + " is tmux 3.4"}) ||
		got[2].Path != oddReal || !strings.Contains(got[2].Why, `"tmux master", which isn't a version attn knows`) ||
		got[3].Path != brokenReal || !strings.Contains(got[3].Why, "ask "+brokenReal) {
		t.Errorf("candidates %+v", got)
	}
	if paths := OnPath(filepath.Dir(newer)+":relative:"+filepath.Dir(old), "tmux"); len(paths) != 2 {
		t.Errorf("OnPath = %q", paths)
	}
}
