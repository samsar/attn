package tmux

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/procutil"
)

// These tests run the real tmux on a private socket in a temp directory,
// never the user's own server, and kill every server they start. They skip
// without tmux 3.5 or later.

// server returns a Server in a test directory, using the installed tmux,
// killed when the test ends. Its panes run this test binary as attn exec-run.
func server(t *testing.T) (*Server, Binary) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s := New(shortDir(t), Options{Env: os.Environ(), Exec: []string{self, execRun}})
	b, err := s.Find(t.Context())
	if err != nil {
		t.Skipf("no tmux to test with: %v", err)
	}
	t.Cleanup(func() { kill(t, s, b.Path) })
	return s, b
}

// kill ends s's server, if running, and waits until it is gone.
func kill(t *testing.T, s *Server, bin string) {
	t.Helper()
	if !s.alive(context.Background()) {
		return
	}
	if _, err := s.tmux(context.Background(), bin, "kill-server"); err != nil && s.alive(context.Background()) {
		t.Errorf("kill attn's tmux server: %v", err)
	}
	waitFor(t, "the server to go", func() bool { return !s.alive(context.Background()) })
}

// ctl runs a tmux command on s's server, failing the test on error.
func ctl(t *testing.T, s *Server, bin string, command ...string) string {
	t.Helper()
	out, err := s.tmux(t.Context(), bin, command...)
	if err != nil {
		t.Fatalf("tmux %v: %v", command, err)
	}
	return strings.TrimSuffix(string(out), "\n")
}

// create starts the fake agent as run id and returns its working
// directory, where it writes its report.
func create(t *testing.T, s *Server, id string, env []string, args ...string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	spec := Spec{ID: id, Dir: dir, Argv: append([]string{self}, args...), Env: env}
	if _, err := s.Create(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	return dir
}

// The agent is the pane's own process, with its args, folder and env
// exactly as given (tmux syntax in them untouched), except tmux's terminal
// vars replace the launching terminal's. The server reads only attn's
// config and records the resolved tmux path that started it.
func TestCreate(t *testing.T) {
	s, b := server(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// A folder and args that tmux would parse as commands or formats.
	dir := filepath.Join(t.TempDir(), "odd #{pid} folder;")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	args := []string{"--model", "opus", ";", "a;", "a;b", `x\;`, "#{pid}", "$HOME", "two words", ""}
	env := append(agentEnv(), "SEMI=v;", "FORMAT=#{pid}", "TERM=xterm-ghostty", "TERM_PROGRAM=ghostty", "COLORTERM=nope", "TMUX=/elsewhere,1,0", "TMUX_PANE=%9",
		"LC_TERMINAL=iTerm2", "ITERM_SESSION_ID=w0t0p0:x", "GHOSTTY_RESOURCES_DIR=/x", "PWD=/elsewhere",
		"REX_SESSION=session:x", "REX_BLOCK=block:x", "REX_SERVER=unix:///x")
	const id = "r-0123456789ab"
	host, err := s.Create(t.Context(), Spec{ID: id, Dir: dir, Argv: append([]string{self}, args...), Env: env})
	if err != nil {
		t.Fatal(err)
	}
	r := readReport(t, dir)

	if !slices.Equal(r.Args, args) {
		t.Errorf("the agent got %q, want %q", r.Args, args)
	}
	if !samePath(r.Cwd, dir) {
		t.Errorf("the agent runs in %q, want %q", r.Cwd, dir)
	}
	got := map[string]string{}
	for _, kv := range r.Env {
		name, value, _ := strings.Cut(kv, "=")
		got[name] = value
	}
	// tmux 3.6+ sets COLORTERM=truecolor in panes; 3.5 doesn't.
	colorterm := ""
	if b.Version.atLeast(Version{Major: 3, Minor: 6}) {
		colorterm = "truecolor"
	}
	for name, want := range map[string]string{
		"SEMI": "v;", "FORMAT": "#{pid}", modeEnv: "agent", "PATH": "/usr/bin:/bin", "PWD": dir,
		"TERM": "tmux-256color", "TERM_PROGRAM": "tmux", "COLORTERM": colorterm, "REX_SERVER": "unix:///x",
	} {
		if got[name] != want {
			t.Errorf("$%s = %q, want %q", name, got[name], want)
		}
	}
	for _, name := range []string{"LC_TERMINAL", "ITERM_SESSION_ID", "GHOSTTY_RESOURCES_DIR", "REX_SESSION", "REX_BLOCK"} {
		if value, ok := got[name]; ok {
			t.Errorf("$%s = %q: the terminal attn new ran in names none of the run's", name, value)
		}
	}
	if strings.HasPrefix(got["TMUX"], "/elsewhere") || !samePath(strings.Split(got["TMUX"], ",")[0], s.Socket()) || got["TMUX_PANE"] == "%9" {
		t.Errorf("$TMUX = %q, $TMUX_PANE = %q: want tmux's own", got["TMUX"], got["TMUX_PANE"])
	}

	l, err := s.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if want := []Session{{ID: id, PID: r.PID}}; !slices.Equal(l.Sessions, want) {
		t.Errorf("sessions %+v, want %+v: the agent is the pane's process", l.Sessions, want)
	}
	if l.PID == 0 || l.Started.IsZero() || time.Since(l.Started) > time.Minute || l.Version != b.Version.Name || l.Client != (Client{Path: b.Path}) {
		t.Errorf("listing %+v, want the server's pid, its start just now, tmux %s and %s", l, b.Version, b.Path)
	}
	if host != l.Host {
		t.Errorf("Create said the run is on %+v, the listing %+v", host, l.Host)
	}
	if on, has, err := s.Has(t.Context(), id); err != nil || !has || on != host {
		t.Errorf("Has = %+v, %v, %v; want the run, on %+v", on, has, err, host)
	}
	if on, has, err := s.Has(t.Context(), "r-0123456789"); err != nil || has || on != host {
		t.Errorf("Has of a run whose id begins another's = %+v, %v, %v; want none, on %+v", on, has, err, host)
	}
	if recorded, err := os.ReadFile(s.recordFile()); err != nil || string(recorded) != b.Path+"\n" {
		t.Errorf("recorded %q (%v), want %s", recorded, err, b.Path)
	}

	// Only attn's config is loaded, and tmux accepted all of it: a refused
	// line would show over the agent's pane.
	if conf, err := os.ReadFile(s.ConfigFile()); err != nil || string(conf) != config {
		t.Errorf("the configuration file holds %q (%v)", conf, err)
	}
	if files := ctl(t, s, b.Path, "display", "-p", "-t", paneTarget(id), "#{config_files}"); !samePath(files, s.ConfigFile()) {
		t.Errorf("the server read %q, want %s alone", files, s.ConfigFile())
	}
	if mode := ctl(t, s, b.Path, "display", "-p", "-t", paneTarget(id), "#{pane_in_mode}"); mode != "0" {
		t.Errorf("the pane is in a mode (%s): tmux refused something in the configuration", mode)
	}
	for option, want := range map[string]string{
		"prefix": "None", "prefix2": "None", "status": "off", "mouse": "off", "extended-keys": "on", "extended-keys-format": "csi-u",
		"escape-time": "0", "assume-paste-time": "0", "focus-events": "on", "allow-passthrough": "on", "set-titles": "on", "set-titles-string": "#{pane_title}",
		"history-limit": "10000", "default-terminal": "tmux-256color", "update-environment": "", "message-limit": "0",
		"destroy-unattached": "off", "remain-on-exit": "off", "exit-unattached": "off", "exit-empty": "off",
	} {
		if got := ctl(t, s, b.Path, "show", "-gv", option); got != want {
			t.Errorf("%s is %q, want %q", option, got, want)
		}
	}
	if keys := strings.Fields(ctl(t, s, b.Path, "list-keys", "-T", "root")); !slices.Equal(keys, []string{"bind-key", "-T", "root", `C-\\`, "detach-client"}) {
		t.Errorf("the root keys are %q, want the detach key alone", keys)
	}
	if _, err := s.tmux(t.Context(), b.Path, "list-keys", "-T", "prefix"); err == nil || !strings.Contains(err.Error(), "doesn't exist") {
		t.Errorf("the prefix's keys: %v, want none, their table gone", err)
	}
}

// Create is idempotent per run id: an existing run is left alone and its
// host returned, and a new id starts beside it.
func TestCreateIsIdempotent(t *testing.T) {
	s, _ := server(t)
	first := readReport(t, create(t, s, "r-000000000001", agentEnv()))
	again, err := s.Create(t.Context(), Spec{ID: "r-000000000001", Dir: t.TempDir(), Argv: []string{"/bin/sleep", "600"}, Env: agentEnv()})
	if err != nil {
		t.Fatal(err)
	}
	second := readReport(t, create(t, s, "r-000000000002", agentEnv()))
	l, err := s.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := []Session{{ID: "r-000000000001", PID: first.PID}, {ID: "r-000000000002", PID: second.PID}}
	if !slices.Equal(l.Sessions, want) {
		t.Errorf("sessions %+v, want %+v", l.Sessions, want)
	}
	if again != l.Host {
		t.Errorf("Create of a run there already said it is on %+v, the listing %+v", again, l.Host)
	}
}

// Runs survive their creator: killing its whole process group leaves the
// run and server up, and a fresh Server on the same directory (a restarted
// daemon) lists it. A session without a run id isn't listed.
func TestRunsOutliveTheirCreator(t *testing.T) {
	s, b := server(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self)
	cmd.Env = append(os.Environ(), modeEnv+"=creator", idEnv+"=r-00000000000c")
	cmd.Dir = filepath.Dir(s.dir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	r := readReport(t, cmd.Dir)
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("the creator exited on its own")
	}

	again := New(s.dir, Options{Env: os.Environ(), Exec: s.opts.Exec})
	l, err := again.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if want := []Session{{ID: "r-00000000000c", PID: r.PID}}; !slices.Equal(l.Sessions, want) || !alive(r.PID) {
		t.Errorf("after killing its creator: sessions %+v, agent alive %v; want %+v", l.Sessions, alive(r.PID), want)
	}
	ctl(t, s, b.Path, "new-session", "-d", "-s", "made-by-hand", "--", "/bin/sleep", "60")
	if l, err := again.List(t.Context()); err != nil || len(l.Sessions) != 1 {
		t.Errorf("with a session made by hand: %+v, %v; want the run alone", l.Sessions, err)
	}
}

// Attaching shows the agent's screen and forwards keys (modified ones as
// CSI u); the detach key returns the terminal with the agent still running.
// Reattaching restores the screen from tmux, since this agent never redraws.
func TestAttach(t *testing.T) {
	s, _ := server(t)
	const id = "r-00000000000a"
	out := create(t, s, id, envOf("still"))
	agent := readReport(t, out)
	env := []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "TERM=xterm-256color"}

	c, err := s.AttachCommand(t.Context(), id, "", model.PlaceTab, model.StatusLineOn, model.ViewFull)
	if err != nil {
		t.Fatal(err)
	}
	want := slices.Concat([]string{"-u", "-S", s.Socket(), "-f", s.ConfigFile()}, statusLine(id, model.PlaceTab, model.StatusLineOn, model.ViewFull),
		[]string{";", "attach-session", "-d", "-t", "=" + id})
	if !slices.Equal(c.Args, want) {
		t.Errorf("attach %q, want %q", c.Args, want)
	}
	tm := runIn(t, c, env)
	waitFor(t, "the agent's screen", func() bool { return tm.shows(agentMark) })
	tm.send(t, "hello")
	waitFor(t, "what was typed", func() bool { return tm.shows("TYPED[hello]") })
	tm.send(t, "\x1b[13;2u") // shift+enter in CSI u
	waitFor(t, "shift+enter", func() bool { return strings.Contains(inputOf(out), "\x1b[13;2u") })
	tm.send(t, "\x1c") // ctrl+\, the detach key
	if err := tm.exited(t); err != nil {
		t.Errorf("tmux exited %v after the detach key, want 0", err)
	}
	if !tm.wrote("[detached") || !alive(agent.PID) {
		t.Errorf("after detaching: said so %v, agent alive %v", tm.wrote("[detached"), alive(agent.PID))
	}
	if strings.Contains(inputOf(out), "\x1c") {
		t.Error("the detach key reached the agent")
	}

	again := runIn(t, c, env)
	waitFor(t, "the agent's screen again", func() bool { return again.shows("TYPED[hello") })
	again.send(t, "\x1c")
	if err := again.exited(t); err != nil {
		t.Errorf("tmux exited %v after the detach key, want 0", err)
	}
}

// Inside attn's tmux ($TMUX naming its socket, even via a symlink),
// AttachCommand switches the client showing that pane to the run,
// detaching the run's other clients first unless it is the pane's own run;
// with no client showing the pane it is ErrNotShown. Inside another tmux
// it nests an attach. An unknown run or no server is an error.
func TestAttachCommandInsideTmux(t *testing.T) {
	s, b := server(t)
	const id, other = "r-00000000000b", "r-00000000001b"
	create(t, s, id, agentEnv())
	create(t, s, other, agentEnv())
	session := strings.TrimPrefix(ctl(t, s, b.Path, "display", "-p", "-t", paneTarget(id), "#{session_id}"), "$")
	viaLink := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(s.Socket(), viaLink); err != nil {
		t.Fatal(err)
	}
	inOwn := []string{s.Socket() + ",123," + session, viaLink + ",123," + session}
	for _, tmuxEnv := range inOwn {
		if _, err := s.AttachCommand(t.Context(), id, tmuxEnv, model.PlaceTab, model.StatusLineOn, model.ViewFull); !errors.Is(err, ErrNotShown) {
			t.Errorf("inside attn's tmux, shown in no terminal (%s): %v, want ErrNotShown", tmuxEnv, err)
		}
	}

	attach, err := s.AttachCommand(t.Context(), id, "", model.PlaceTab, model.StatusLineOn, model.ViewFull)
	if err != nil {
		t.Fatal(err)
	}
	tm := runIn(t, attach, []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "TERM=xterm-256color"})
	waitFor(t, "the agent's screen", func() bool { return tm.shows(agentMark) })
	for _, tmuxEnv := range inOwn {
		c, err := s.AttachCommand(t.Context(), id, tmuxEnv, model.PlaceTab, model.StatusLineOn, model.ViewFull)
		if want := []string{"-S", s.Socket(), "-f", s.ConfigFile(), "switch-client", "-t", "=" + id}; err != nil || !slices.Equal(c.Args, want) {
			t.Errorf("inside attn's tmux, its own run (%s): %q, %v; want %q", tmuxEnv, c.Args, err, want)
		}
		c, err = s.AttachCommand(t.Context(), other, tmuxEnv, model.PlaceTab, model.StatusLineOn, model.ViewFull)
		want := slices.Concat([]string{"-S", s.Socket(), "-f", s.ConfigFile(), "detach-client", "-s", "=" + other, ";"},
			statusLine(other, model.PlaceTab, model.StatusLineOn, model.ViewFull), []string{";", "switch-client", "-t", "=" + other})
		if err != nil || !slices.Equal(c.Args, want) {
			t.Errorf("inside attn's tmux, another run (%s): %q, %v; want %q", tmuxEnv, c.Args, err, want)
		}
	}
	if c, err := s.AttachCommand(t.Context(), id, "/private/tmp/tmux-501/default,99,1", model.PlaceTab, model.StatusLineOn, model.ViewFull); err != nil || !slices.Contains(c.Args, "attach-session") {
		t.Errorf("inside another tmux: %q, %v; want attach-session", c.Args, err)
	}
	if _, err := s.AttachCommand(t.Context(), "r-ffffffffffff", "", model.PlaceTab, model.StatusLineOn, model.ViewFull); !errors.Is(err, ErrNoSession) {
		t.Errorf("a run it doesn't host: %v, want ErrNoSession", err)
	}
	kill(t, s, b.Path)
	if _, err := s.AttachCommand(t.Context(), id, "", model.PlaceTab, model.StatusLineOn, model.ViewFull); !errors.Is(err, ErrNoServer) {
		t.Errorf("no server: %v, want ErrNoServer", err)
	}
}

// Viewers returns a run's attached clients by tty and pid, only while
// attached and only for that run; List's Attached agrees. An unknown run
// or no server is an error.
func TestViewers(t *testing.T) {
	s, b := server(t)
	const id, other = "r-00000000000f", "r-000000000010"
	create(t, s, id, agentEnv())
	create(t, s, other, agentEnv())
	if v, err := s.Viewers(t.Context(), id); err != nil || len(v) != 0 {
		t.Fatalf("before any terminal attaches: %+v, %v", v, err)
	}
	attached := func() map[string]bool {
		t.Helper()
		l, err := s.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		shown := map[string]bool{}
		for _, session := range l.Sessions {
			shown[session.ID] = session.Attached
		}
		return shown
	}
	if got := attached(); !maps.Equal(got, map[string]bool{id: false, other: false}) {
		t.Errorf("listed before any terminal attaches: %v", got)
	}

	c, err := s.AttachCommand(t.Context(), id, "", model.PlaceTab, model.StatusLineOn, model.ViewFull)
	if err != nil {
		t.Fatal(err)
	}
	tm := runIn(t, c, []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "TERM=xterm-256color"})
	waitFor(t, "the agent's screen", func() bool { return tm.shows(agentMark) })
	if others, err := s.Viewers(t.Context(), other); err != nil || len(others) != 0 {
		t.Errorf("the other run: %+v, %v; want no terminal", others, err)
	}
	v, err := s.Viewers(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	// The client is the process attn attach exec'd into, on its
	// controlling terminal.
	client, err := platform.ProcInfo(tm.cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if want := []Viewer{{TTY: client.TTY, PID: tm.cmd.Process.Pid, Run: id}}; !slices.Equal(v, want) || !strings.HasPrefix(client.TTY, "/dev/") {
		t.Errorf("viewers %+v, want %+v", v, want)
	}
	if got := attached(); !maps.Equal(got, map[string]bool{id: true, other: false}) {
		t.Errorf("listed while a terminal shows %s: %v", id, got)
	}
	// Its title, glyphs whole, whatever the locale attn runs in.
	const title = "✳ Fix it · émile"
	runIn(t, Command{Path: b.Path, Args: []string{"-u", "-S", s.Socket(), "select-pane", "-t", paneTarget(id), "-T", title}}, []string{"PATH=/usr/bin:/bin", "TERM=xterm-256color"})
	waitFor(t, "the run's title", func() bool { got, err := s.Title(t.Context(), id); return err == nil && got == title })
	if got, err := s.Title(t.Context(), "r-ffffffffffff"); got != "" || err != nil {
		t.Errorf("the title of a run it doesn't host: %q, %v", got, err)
	}

	tm.send(t, "\x1c")
	if err := tm.exited(t); err != nil {
		t.Fatalf("detaching: %v", err)
	}
	waitFor(t, "the terminal to detach", func() bool {
		v, err := s.Viewers(t.Context(), id)
		return err == nil && len(v) == 0
	})
	if got := attached(); !maps.Equal(got, map[string]bool{id: false, other: false}) {
		t.Errorf("listed once it detached: %v", got)
	}
	if _, err := s.Viewers(t.Context(), "r-ffffffffffff"); !errors.Is(err, ErrNoSession) {
		t.Errorf("a run it doesn't host: %v, want ErrNoSession", err)
	}
	// An expired context (the board's Enter deadline) must return the
	// context's error, never ErrNoServer, since the run hasn't ended.
	done, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Viewers(done, id); !errors.Is(err, context.Canceled) || errors.Is(err, ErrNoServer) {
		t.Errorf("asked with no time left: %v, want the context's error", err)
	}
	if _, err := s.List(done); !errors.Is(err, context.Canceled) || errors.Is(err, ErrNoServer) {
		t.Errorf("listed with no time left: %v, want the context's error", err)
	}
	kill(t, s, b.Path)
	if _, err := s.Viewers(t.Context(), id); !errors.Is(err, ErrNoServer) {
		t.Errorf("no server: %v, want ErrNoServer", err)
	}
	if _, err := s.Title(t.Context(), id); !errors.Is(err, ErrNoServer) {
		t.Errorf("a title, with no server: %v, want ErrNoServer", err)
	}
}

// SetViewer's note shows on Viewers only for the client matching both its
// tty and pid (not a later client on a reused tty). Notes from older attn
// versions, which a server can outlive across an upgrade, still parse:
// the oldest shapes yield no id, the shorter newer ones the fields they
// have. A later note replaces the earlier one. The ids are made up.
func TestSetViewer(t *testing.T) {
	s, b := server(t)
	const id, other = "r-000000000011", "r-000000000012"
	const tab, later, board = "0D5F2A6E-1111-4222-8333-944455556666", "7F1A9C2E-0B44-4D0B-9E55-0C1D2E3F4A5B", "/dev/ttys001"
	const rexPane = "session:01a19caf-0000-7000-8000-00000000000a/block:01a19caf-0000-7000-8000-00000000000b"
	const rexWindow = "window:01a19caf-0000-7000-8000-00000000000c"
	create(t, s, id, agentEnv())
	create(t, s, other, agentEnv())
	c, err := s.AttachCommand(t.Context(), id, "", model.PlaceTab, model.StatusLineOn, model.ViewFull)
	if err != nil {
		t.Fatal(err)
	}
	tm := runIn(t, c, []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "TERM=xterm-256color"})
	waitFor(t, "the agent's screen", func() bool { return tm.shows(agentMark) })
	client, err := platform.ProcInfo(tm.cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	viewers := func(run string) []Viewer {
		t.Helper()
		v, err := s.Viewers(t.Context(), run)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}

	pid := tm.cmd.Process.Pid
	for _, tt := range []struct {
		name string
		v    Viewer
	}{
		{"another terminal", Viewer{TTY: "/dev/ttys999", PID: pid, ID: tab, Beside: board}},
		{"this terminal, another process", Viewer{TTY: client.TTY, PID: pid + 1, ID: tab, Beside: board}},
	} {
		if err := s.SetViewer(t.Context(), id, tt.v); err != nil {
			t.Fatal(err)
		}
		if v := viewers(id); len(v) != 1 || v[0].ID != "" || v[0].Beside != "" {
			t.Errorf("noted for %s: %+v, want nothing noted", tt.name, v)
		}
	}
	for _, old := range []string{client.TTY + " " + tab, client.TTY + " " + strconv.Itoa(pid) + " " + tab} {
		ctl(t, s, b.Path, "set-option", "-t", paneTarget(id), viewerOption, old)
		if v := viewers(id); len(v) != 1 || v[0].ID != "" {
			t.Errorf("a note of an older shape, %q: %+v, want no id", old, v)
		}
	}
	for _, before := range []struct {
		note string
		want Viewer
	}{
		{client.TTY + " " + strconv.Itoa(pid) + " " + tab + " " + board, Viewer{ID: tab, Beside: board}},
		{client.TTY + " " + strconv.Itoa(pid) + " " + tab + " " + board + " w0t2", Viewer{ID: tab, Beside: board, Tab: "w0t2"}},
		{client.TTY + " " + strconv.Itoa(pid) + " " + tab + " " + board + " w0t2 r-000000000011 x", Viewer{}},
	} {
		ctl(t, s, b.Path, "set-option", "-t", paneTarget(id), viewerOption, before.note)
		want := before.want
		want.TTY, want.PID, want.Run = client.TTY, pid, id
		if v := viewers(id); !slices.Equal(v, []Viewer{want}) {
			t.Errorf("a note of %d fields, %q: %+v, want %+v", len(strings.Fields(before.note)), before.note, v, want)
		}
	}
	for _, tt := range []struct {
		name string
		v    Viewer
	}{
		{"its tab", Viewer{TTY: client.TTY, PID: pid, ID: tab}},
		{"its tab again, another", Viewer{TTY: client.TTY, PID: pid, ID: later}},
		{"its tab, a pane of iTerm2's w0t2", Viewer{TTY: client.TTY, PID: pid, ID: tab, Tab: "w0t2"}},
		{"its tab, opened with an agent's id", Viewer{TTY: client.TTY, PID: pid, ID: tab, Tab: "w0t2", Ref: "a-0123456789ab"}},
		{"the board's split, with its tab", Viewer{TTY: client.TTY, PID: pid, ID: tab, Beside: board, Tab: "w0t2", Ref: id}},
		{"the board's split, its tab unknown", Viewer{TTY: client.TTY, PID: pid, Beside: board}},
		{"a Rex pane, in a Rex window", Viewer{TTY: client.TTY, PID: pid, ID: rexPane, Tab: rexWindow, Ref: "a-0123456789ab"}},
	} {
		if err := s.SetViewer(t.Context(), id, tt.v); err != nil {
			t.Fatal(err)
		}
		want := tt.v
		want.Run = id
		if got := viewers(id); !slices.Equal(got, []Viewer{want}) {
			t.Errorf("noted %s: %+v, want %+v", tt.name, got, want)
		}
	}
	if got := ctl(t, s, b.Path, "show-options", "-t", paneTarget(other), "-v", "-q", viewerOption); got != "" {
		t.Errorf("the other run's session noted %q", got)
	}
	if err := s.SetViewer(t.Context(), "r-ffffffffffff", Viewer{TTY: client.TTY, PID: pid, ID: tab}); err == nil {
		t.Error("noted a run the server doesn't host")
	}
	kill(t, s, b.Path)
	if err := s.SetViewer(t.Context(), id, Viewer{TTY: client.TTY, PID: pid, ID: tab}); !errors.Is(err, ErrNoServer) {
		t.Errorf("no server: %v, want ErrNoServer", err)
	}
}

// SetViewer and Move pass the note to tmux as one argument: tty, pid, tab
// id, board tty, terminal tab, and attach's id, "-" for none. Any field
// that isn't well formed (spaces, tmux formats, a trailing ";", a tty
// outside /dev), or a note with only the attach id, is refused before
// calling tmux.
func TestSetViewerRefuses(t *testing.T) {
	const tab = "0D5F2A6E-1111-4222-8333-944455556666"
	const rexPane = "session:01a19caf-0000-7000-8000-00000000000a/block:01a19caf-0000-7000-8000-00000000000b"
	const rexWindow = "window:01a19caf-0000-7000-8000-00000000000c"
	var ran [][]string
	s := fakeServer(t, func(_ context.Context, c procutil.Cmd) ([]byte, error) {
		ran = append(ran, c.Args[4:]) // after -S <socket> -f <config>
		return nil, nil
	})
	for _, tt := range []struct {
		v    Viewer
		note string
	}{
		{Viewer{TTY: "/dev/ttys004", PID: 4242, ID: tab}, "/dev/ttys004 4242 " + tab + " - - -"},
		{Viewer{TTY: "/dev/ttys004", PID: 4242, Beside: "/dev/ttys001"}, "/dev/ttys004 4242 - /dev/ttys001 - -"},
		{Viewer{TTY: "/dev/ttys004", PID: 4242, ID: tab, Beside: "/dev/ttys001"}, "/dev/ttys004 4242 " + tab + " /dev/ttys001 - -"},
		{Viewer{TTY: "/dev/ttys004", PID: 4242, ID: tab, Tab: "w0t2"}, "/dev/ttys004 4242 " + tab + " - w0t2 -"},
		{Viewer{TTY: "/dev/ttys004", PID: 4242, ID: tab, Tab: "w0t2", Ref: "a-0123456789ab"}, "/dev/ttys004 4242 " + tab + " - w0t2 a-0123456789ab"},
		{Viewer{TTY: "/dev/ttys004", PID: 4242, ID: tab, Beside: "/dev/ttys001", Tab: "w12t30", Ref: "r-000000000013"}, "/dev/ttys004 4242 " + tab + " /dev/ttys001 w12t30 r-000000000013"},
		{Viewer{TTY: "/dev/ttys004", PID: 4242, ID: rexPane, Beside: "/dev/ttys001", Tab: rexWindow, Ref: "r-000000000013"}, "/dev/ttys004 4242 " + rexPane + " /dev/ttys001 " + rexWindow + " r-000000000013"},
	} {
		ran = nil
		if err := s.SetViewer(t.Context(), "r-000000000013", tt.v); err != nil {
			t.Fatal(err)
		}
		if want := [][]string{{"set-option", "-t", "=r-000000000013:", viewerOption, tt.note}}; !slices.EqualFunc(ran, want, slices.Equal) {
			t.Errorf("ran %q, want %q", ran, want)
		}
	}
	for _, tt := range []struct {
		name string
		run  string
		v    Viewer
	}{
		{"a run id with a space", "r-0 x", Viewer{TTY: "/dev/ttys004", PID: 4242, ID: tab}},
		{"no terminal", "r-000000000013", Viewer{PID: 4242, ID: tab}},
		{"a terminal with a space", "r-000000000013", Viewer{TTY: "/dev/ttys004 x", PID: 4242, ID: tab}},
		{"a terminal outside /dev", "r-000000000013", Viewer{TTY: "/tmp/ttys004", PID: 4242, ID: tab}},
		{"no process", "r-000000000013", Viewer{TTY: "/dev/ttys004", ID: tab}},
		{"a process below zero", "r-000000000013", Viewer{TTY: "/dev/ttys004", PID: -1, ID: tab}},
		{"no id, no board", "r-000000000013", Viewer{TTY: "/dev/ttys004", PID: 4242}},
		{"an id with a space", "r-000000000013", Viewer{TTY: "/dev/ttys004", PID: 4242, ID: tab + " x"}},
		{"an id that is a format", "r-000000000013", Viewer{TTY: "/dev/ttys004", PID: 4242, ID: "#{pid}"}},
		{"an id ending a command", "r-000000000013", Viewer{TTY: "/dev/ttys004", PID: 4242, ID: tab + ";"}},
		{"a board that is no terminal", "r-000000000013", Viewer{TTY: "/dev/ttys004", PID: 4242, Beside: "/dev/ttys001;"}},
		{"a board with a space", "r-000000000013", Viewer{TTY: "/dev/ttys004", PID: 4242, ID: tab, Beside: "/dev/ttys001 x"}},
		{"a tab that isn't one", "r-000000000013", Viewer{TTY: "/dev/ttys004", PID: 4242, ID: tab, Tab: "w0t2p0"}},
		{"a tab with a space", "r-000000000013", Viewer{TTY: "/dev/ttys004", PID: 4242, ID: tab, Tab: "w0t2 x"}},
		{"a tab ending a command", "r-000000000013", Viewer{TTY: "/dev/ttys004", PID: 4242, Tab: "w0t2;"}},
		{"a Rex pane with a space", "r-000000000013", Viewer{TTY: "/dev/ttys004", PID: 4242, ID: rexPane + " x"}},
		{"a Rex block for a tab", "r-000000000013", Viewer{TTY: "/dev/ttys004", PID: 4242, ID: rexPane, Tab: "block:01a19caf-0000-7000-8000-00000000000b"}},
		{"an id run with a space", "r-000000000013", Viewer{TTY: "/dev/ttys004", PID: 4242, Tab: "w0t2", Ref: "a-0123456789ab x"}},
		{"an id run with that is a format", "r-000000000013", Viewer{TTY: "/dev/ttys004", PID: 4242, Tab: "w0t2", Ref: "#{pid}"}},
		{"an id run with ending a command", "r-000000000013", Viewer{TTY: "/dev/ttys004", PID: 4242, Tab: "w0t2", Ref: "a-0123456789ab;"}},
		{"nothing but the id run with", "r-000000000013", Viewer{TTY: "/dev/ttys004", PID: 4242, Ref: "a-0123456789ab"}},
	} {
		ran = nil
		if err := s.SetViewer(t.Context(), tt.run, tt.v); err == nil || len(ran) != 0 {
			t.Errorf("SetViewer, %s: %v, ran %q; want refused, nothing asked", tt.name, err, ran)
		}
		if err := s.Move(t.Context(), tt.v, tt.run, model.StatusLineOn, model.ViewFull); err == nil || len(ran) != 0 {
			t.Errorf("Move, %s: %v, ran %q; want refused, nothing asked", tt.name, err, ran)
		}
	}
}

// Clients lists every client of attn's runs with its run and note,
// skipping clients of sessions that aren't runs. No server is ErrNoServer.
func TestClients(t *testing.T) {
	s, b := server(t)
	const id, other = "r-000000000014", "r-000000000015"
	const tab, board = "0D5F2A6E-1111-4222-8333-944455556666", "/dev/ttys001"
	create(t, s, id, agentEnv())
	create(t, s, other, agentEnv())
	ctl(t, s, b.Path, "new-session", "-d", "-s", "by-hand", "--", "/bin/sleep", "600")
	if v, err := s.Clients(t.Context()); err != nil || len(v) != 0 {
		t.Fatalf("before any terminal attaches: %+v, %v", v, err)
	}
	env := []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "TERM=xterm-256color"}
	terminals := map[string]*terminal{}
	for _, run := range []string{id, other} {
		c, err := s.AttachCommand(t.Context(), run, "", model.PlaceTab, model.StatusLineOn, model.ViewFull)
		if err != nil {
			t.Fatal(err)
		}
		terminals[run] = runIn(t, c, env)
	}
	runIn(t, Command{Path: b.Path, Args: []string{"-u", "-S", s.Socket(), "attach-session", "-t", "=by-hand"}}, env)
	waitFor(t, "three terminals to attach", func() bool {
		l, err := s.tmux(t.Context(), b.Path, "list-clients")
		return err == nil && strings.Count(string(l), "\n") == 3
	})
	split := terminals[id]
	splitTTY, err := platform.ProcInfo(split.cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetViewer(t.Context(), id, Viewer{TTY: splitTTY.TTY, PID: split.cmd.Process.Pid, ID: tab, Beside: board}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Clients(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(got, func(a, b Viewer) int { return strings.Compare(a.Run, b.Run) })
	tab2, err := platform.ProcInfo(terminals[other].cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	want := []Viewer{
		{TTY: splitTTY.TTY, PID: split.cmd.Process.Pid, Run: id, ID: tab, Beside: board},
		{TTY: tab2.TTY, PID: terminals[other].cmd.Process.Pid, Run: other},
	}
	if !slices.Equal(got, want) {
		t.Errorf("clients %+v\nwant %+v", got, want)
	}
	kill(t, s, b.Path)
	if _, err := s.Clients(t.Context()); !errors.Is(err, ErrNoServer) {
		t.Errorf("no server: %v, want ErrNoServer", err)
	}
}

// Move switches a terminal (the board's split) to another run in place,
// taking the pane's title and moving the note. Any tab already showing
// that run detaches (attn attach exits 0) so it is open in one place, and
// the previous run is left unshown. A gone terminal is ErrNoClient (the
// tab keeps the run), a gone run ErrNoSession, no server ErrNoServer.
func TestMove(t *testing.T) {
	s, b := server(t)
	const shown, moved = "r-000000000016", "r-000000000017"
	const tab, board = "0D5F2A6E-1111-4222-8333-944455556666", "/dev/ttys001"
	create(t, s, shown, agentEnv())
	create(t, s, moved, agentEnv())
	ctl(t, s, b.Path, "select-pane", "-t", paneTarget(moved), "-T", "the moved agent's title")
	env := []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "TERM=xterm-256color"}
	attach := func(run string) *terminal {
		t.Helper()
		c, err := s.AttachCommand(t.Context(), run, "", model.PlaceTab, model.StatusLineOn, model.ViewFull)
		if err != nil {
			t.Fatal(err)
		}
		tm := runIn(t, c, env)
		waitFor(t, "the agent's screen", func() bool { return tm.shows(agentMark) })
		return tm
	}
	viewers := func(run string) []Viewer {
		t.Helper()
		v, err := s.Viewers(t.Context(), run)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	split := attach(shown)
	inTab := attach(moved)
	proc, err := platform.ProcInfo(split.cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	v := Viewer{TTY: proc.TTY, PID: split.cmd.Process.Pid, ID: tab, Beside: board, Tab: "w0t2", Ref: shown}
	if err := s.SetViewer(t.Context(), shown, v); err != nil {
		t.Fatal(err)
	}

	if err := s.Move(t.Context(), v, moved, model.StatusLineOn, model.ViewFull); err != nil {
		t.Fatal(err)
	}
	if err := inTab.exited(t); err != nil || !inTab.wrote("[detached") {
		t.Errorf("the tab showing it: exited %v, said it detached %v; want exit 0, saying so", err, inTab.wrote("[detached"))
	}
	want := v
	want.Run = moved
	if got := viewers(moved); !slices.Equal(got, []Viewer{want}) {
		t.Errorf("showing the moved run: %+v, want the split alone, its note with it, %+v", got, want)
	}
	if got := viewers(shown); len(got) != 0 {
		t.Errorf("showing the run it showed: %+v, want none", got)
	}
	waitFor(t, "the split titled as the moved run's pane", func() bool { return split.wrote("the moved agent's title") })

	again := attach(shown)
	gone := Viewer{TTY: "/dev/ttys999", PID: 4242, Beside: board}
	if err := s.Move(t.Context(), gone, shown, model.StatusLineOn, model.ViewFull); !errors.Is(err, ErrNoClient) {
		t.Errorf("a terminal gone: %v, want ErrNoClient", err)
	}
	if got := viewers(shown); len(got) != 1 || got[0].PID != again.cmd.Process.Pid {
		t.Errorf("after moving it to a terminal gone: %+v, want its tab still showing it", got)
	}
	if err := s.Move(t.Context(), want, "r-ffffffffffff", model.StatusLineOn, model.ViewFull); !errors.Is(err, ErrNoSession) {
		t.Errorf("a run gone: %v, want ErrNoSession", err)
	}
	if got := viewers(moved); !slices.Equal(got, []Viewer{want}) {
		t.Errorf("after the failures: %+v, want the split still on the moved run", got)
	}
	kill(t, s, b.Path)
	if err := s.Move(t.Context(), want, shown, model.StatusLineOn, model.ViewFull); !errors.Is(err, ErrNoServer) {
		t.Errorf("no server: %v, want ErrNoServer", err)
	}
}

// attn attach from a pane of attn's tmux (a ! command in a hosted Claude)
// switches that terminal to another run and moves the note with it, so the
// board still finds its split and Enter its tab. The target's own tab
// detaches as for any attach.
func TestAttachInsideTmuxCarriesTheNote(t *testing.T) {
	s, b := server(t)
	const shown, other = "r-000000000019", "r-00000000001a"
	const tab, board = "0D5F2A6E-1111-4222-8333-944455556666", "/dev/ttys001"
	create(t, s, shown, agentEnv())
	create(t, s, other, agentEnv())
	env := []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "TERM=xterm-256color"}
	attach := func(run string) *terminal {
		t.Helper()
		c, err := s.AttachCommand(t.Context(), run, "", model.PlaceTab, model.StatusLineOn, model.ViewFull)
		if err != nil {
			t.Fatal(err)
		}
		tm := runIn(t, c, env)
		waitFor(t, "the agent's screen", func() bool { return tm.shows(agentMark) })
		return tm
	}
	split := attach(shown)
	inTab := attach(other)
	proc, err := platform.ProcInfo(split.cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	v := Viewer{TTY: proc.TTY, PID: split.cmd.Process.Pid, ID: tab, Beside: board, Tab: "w0t2", Ref: shown}
	if err := s.SetViewer(t.Context(), shown, v); err != nil {
		t.Fatal(err)
	}
	session := strings.TrimPrefix(ctl(t, s, b.Path, "display-message", "-p", "-t", paneTarget(shown), "#{session_id}"), "$")
	pane := ctl(t, s, b.Path, "display-message", "-p", "-t", paneTarget(shown), "#{pane_id}")
	tmuxEnv := s.Socket() + ",123," + session

	c, err := s.AttachCommand(t.Context(), other, tmuxEnv, model.PlaceTab, model.StatusLineOn, model.ViewFull)
	if err != nil {
		t.Fatal(err)
	}
	// Run as from the pane: tmux finds the pane's client by the pane's tty
	// or, as here, by $TMUX_PANE.
	cmd := exec.Command(c.Path, c.Args...)
	cmd.Env = append(slices.Clone(env), "TMUX="+tmuxEnv, "TMUX_PANE="+pane)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("switch %q: %v: %s", c.Args, err, out)
	}
	if err := inTab.exited(t); err != nil || !inTab.wrote("[detached") {
		t.Errorf("the run's tab: exited %v, said it detached %v; want exit 0, saying so", err, inTab.wrote("[detached"))
	}
	got, err := s.Clients(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := v
	want.Run = other
	if !slices.Equal(got, []Viewer{want}) {
		t.Errorf("clients %+v\nwant the split alone, on the run it switched to, its note with it: %+v", got, want)
	}
}

// A stale note (left by a split since switched elsewhere) doesn't belong
// to the terminal now showing the run (one attn notes nothing for, like
// Terminal, ssh or the user's own tmux): switching from that pane gives a
// tab's status line and carries no note.
func TestAttachInsideTmuxLeavesAnotherTerminalsNote(t *testing.T) {
	s, b := server(t)
	const shown, other = "r-00000000001c", "r-00000000001d"
	create(t, s, shown, agentEnv())
	create(t, s, other, agentEnv())
	env := []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "TERM=xterm-256color"}
	inTab := runIn(t, mustAttach(t, s, shown), env)
	waitFor(t, "the agent's screen", func() bool { return inTab.shows(agentMark) })
	if err := s.SetViewer(t.Context(), shown, Viewer{TTY: "/dev/ttys999", PID: 4242, Beside: "/dev/ttys001"}); err != nil {
		t.Fatal(err)
	}
	session := strings.TrimPrefix(ctl(t, s, b.Path, "display-message", "-p", "-t", paneTarget(shown), "#{session_id}"), "$")
	pane := ctl(t, s, b.Path, "display-message", "-p", "-t", paneTarget(shown), "#{pane_id}")
	tmuxEnv := s.Socket() + ",123," + session

	c, err := s.AttachCommand(t.Context(), other, tmuxEnv, model.PlaceTab, model.StatusLineOn, model.ViewFull)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(c.Path, c.Args...)
	cmd.Env = append(slices.Clone(env), "TMUX="+tmuxEnv, "TMUX_PANE="+pane)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("switch %q: %v: %s", c.Args, err, out)
	}
	// tmux prints · as _ to a client without -u or a UTF-8 locale.
	if got := ctl(t, s, b.Path, "show-options", "-v", "-t", paneTarget(other), "status-format[0]"); !strings.Contains(got, detach) || strings.Contains(got, closeSplit) {
		t.Errorf("the line of the run it switched to: %q, want a tab's, %q", got, tabStatus)
	}
	if got := ctl(t, s, b.Path, "show-options", "-v", "-q", "-t", paneTarget(other), viewerOption); got != "" {
		t.Errorf("the run it switched to noted %q, want nothing", got)
	}
	proc, err := platform.ProcInfo(inTab.cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Clients(t.Context()); err != nil || !slices.Equal(got, []Viewer{{TTY: proc.TTY, PID: inTab.cmd.Process.Pid, Run: other}}) {
		t.Errorf("clients %+v, %v; want the tab alone, on the run it switched to, nothing noted", got, err)
	}
	waitFor(t, "a tab's line", func() bool { return inTab.shows(attnsTmux + hintGap + detach) })
}

// switchCommand carries the note only when it belongs to the switching
// terminal (same tty and pid) and parses; shorter notes from older
// versions get "-" for the missing fields, malformed fields become "-".
// Anything else (no note, an unknown shape, an empty note, another
// terminal's or process's) carries nothing. The target's status line is
// the noted place's (a tab's without a note) for the setting. With two
// terminals on the pane, the noted one's note wins.
func TestSwitchCommand(t *testing.T) {
	const id, pane, tab, board = "r-00000000001b", "r-00000000001a", "0D5F2A6E-1111-4222-8333-944455556666", "/dev/ttys001"
	const here, there = "/dev/ttys004 4166", "/dev/ttys005 5150"
	// shown parses the pane's clients as list-clients prints viewerFormat:
	// the client, the pane's run twice, then the session's note.
	shown := func(note string, terminals ...string) []Viewer {
		var out strings.Builder
		for _, term := range terminals {
			out.WriteString(term + " " + pane + " " + pane + " " + note + "\n")
		}
		return viewersIn([]byte(out.String()))
	}
	switched := func(place model.Place) []string {
		return slices.Concat([]string{"detach-client", "-s", "=" + id, ";"}, statusLine(id, place, model.StatusLineOn, model.ViewFull), []string{";", "switch-client", "-t", "=" + id})
	}
	carried := func(place model.Place, note string) []string {
		return append(switched(place), ";", "set-option", "-t", "="+id+":", viewerOption, note)
	}
	const inBoard, inSplit = here + " - /dev/ttys004 - a-0123456789ab", here + " - " + board + " - -"
	for _, tc := range []struct {
		name, note string
		terminals  []string
		want       []string
	}{
		{"the board's own tab", inBoard, nil, carried(model.PlaceBoard, inBoard)},
		{"the board's split", inSplit, nil, carried(model.PlaceSplit, inSplit)},
		{"a tab", here + " " + tab + " - - -", nil, carried(model.PlaceTab, here+" "+tab+" - - -")},
		{"a tab, a pane of iTerm2's w0t2", here + " " + tab + " - w0t2 -", nil, carried(model.PlaceTab, here+" "+tab+" - w0t2 -")},
		{"a tab opened with an agent's id", here + " " + tab + " - w0t2 a-0123456789ab", nil, carried(model.PlaceTab, here+" "+tab+" - w0t2 a-0123456789ab")},
		{"all four", here + " " + tab + " " + board + " w0t2 r-00000000001c", nil, carried(model.PlaceSplit, here+" "+tab+" "+board+" w0t2 r-00000000001c")},
		{"the board's split, before the tab", here + " - " + board, nil, carried(model.PlaceSplit, inSplit)},
		{"a tab, before the id", here + " " + tab + " - w0t2", nil, carried(model.PlaceTab, here+" "+tab+" - w0t2 -")},
		{"a tab that isn't one, as none", here + " " + tab + " - w0t2; -", nil, carried(model.PlaceTab, here+" "+tab+" - - -")},
		{"an id that isn't one, as none", here + " " + tab + " - w0t2 #{pid}", nil, carried(model.PlaceTab, here+" "+tab+" - w0t2 -")},
		{"the split's note, of the second of two terminals", inSplit, []string{there, here}, carried(model.PlaceSplit, inSplit)},
		{"none", "", nil, switched(model.PlaceTab)},
		{"an older shape", "/dev/ttys004 " + tab, nil, switched(model.PlaceTab)},
		{"a later shape", here + " " + tab + " - w0t2 a-0123456789ab x", nil, switched(model.PlaceTab)},
		{"nothing noted", here + " - -", nil, switched(model.PlaceTab)},
		{"nothing noted, a tab's field", here + " - - -", nil, switched(model.PlaceTab)},
		{"nothing noted but the id", here + " - - - a-0123456789ab", nil, switched(model.PlaceTab)},
		{"no terminal", "ttys004 4166 - " + board, nil, switched(model.PlaceTab)},
		{"no process", "/dev/ttys004 x - " + board, nil, switched(model.PlaceTab)},
		{"a board that isn't a terminal", here + " - board", nil, switched(model.PlaceTab)},
		{"the split's note, b having moved it on", there + " - " + board + " - -", nil, switched(model.PlaceTab)},
		{"the board's own tab's note, Enter having come back", board + " 4100 - " + board + " - a-0123456789ab", nil, switched(model.PlaceTab)},
		{"the split's note, this terminal's another process", "/dev/ttys004 4167 - " + board + " - -", nil, switched(model.PlaceTab)},
		{"another terminal's note, of two terminals", inSplit, []string{there, "/dev/ttys006 6000"}, switched(model.PlaceTab)},
	} {
		if tc.terminals == nil {
			tc.terminals = []string{here}
		}
		if got := switchCommand(id, shown(tc.note, tc.terminals...), model.StatusLineOn, model.ViewFull); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	for _, tc := range []struct {
		name, note string
		setting    model.StatusLine
		want       []string
	}{
		{"the board's split, the line in the board's tab alone", inSplit, model.StatusLineBoard, statusLine(id, model.PlaceSplit, model.StatusLineBoard, model.ViewFull)},
		{"the board's own tab, no line", inBoard, model.StatusLineOff, statusLine(id, model.PlaceBoard, model.StatusLineOff, model.ViewFull)},
	} {
		if got := switchCommand(id, shown(tc.note, here), tc.setting, model.ViewFull); !slices.Equal(got[4:4+len(tc.want)], tc.want) {
			t.Errorf("%s: %q, want the line %q", tc.name, got, tc.want)
		}
	}
}

// A run is open in one place: attaching a second terminal detaches the
// first (tmux says so and attn attach exits 0, as on ctrl+\).
func TestAttachTakesOver(t *testing.T) {
	s, _ := server(t)
	const id = "r-000000000018"
	create(t, s, id, agentEnv())
	c, err := s.AttachCommand(t.Context(), id, "", model.PlaceTab, model.StatusLineOn, model.ViewFull)
	if err != nil {
		t.Fatal(err)
	}
	env := []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "TERM=xterm-256color"}
	first := runIn(t, c, env)
	waitFor(t, "the agent's screen", func() bool { return first.shows(agentMark) })
	second := runIn(t, c, env)
	waitFor(t, "the agent's screen in the second", func() bool { return second.shows(agentMark) })
	if err := first.exited(t); err != nil || !first.wrote("[detached (from session "+id+")]") {
		t.Errorf("the first terminal: exited %v, said it detached %v; want exit 0, saying so", err, first.wrote("[detached"))
	}
	v, err := s.Viewers(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(v) != 1 || v[0].PID != second.cmd.Process.Pid {
		t.Errorf("viewers %+v, want the second terminal alone", v)
	}
}

// A run's session ends with its agent while the server stays, even after
// its last run, until attn ends it; when the server dies, its agents end
// with it, as their terminal closes.
func TestRunsEnd(t *testing.T) {
	s, b := server(t)
	first := readReport(t, create(t, s, "r-000000000001", agentEnv()))
	second := readReport(t, create(t, s, "r-000000000002", agentEnv()))
	if err := syscall.Kill(first.PID, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "its run to end", func() bool {
		_, has, err := s.Has(t.Context(), "r-000000000001")
		return err == nil && !has
	})
	if _, has, err := s.Has(t.Context(), "r-000000000002"); err != nil || !has {
		t.Errorf("the other run: %v, %v; want running", has, err)
	}

	kill(t, s, b.Path)
	waitFor(t, "its agent to end with the server", func() bool { return !alive(second.PID) })
	if _, err := s.List(t.Context()); !errors.Is(err, ErrNoServer) {
		t.Errorf("listing a server that died: %v, want ErrNoServer", err)
	}
	if _, has, err := s.Has(t.Context(), "r-000000000002"); !errors.Is(err, ErrNoServer) || has {
		t.Errorf("a run of a server that died: %v, %v; want ErrNoServer", has, err)
	}

	readReport(t, create(t, s, "r-000000000003", agentEnv()))
	third, err := s.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(third.Sessions[0].PID, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "its last run to end", func() bool {
		_, has, err := s.Has(t.Context(), "r-000000000003")
		return err == nil && !has
	})
	empty, err := s.List(t.Context())
	if err != nil || empty.PID != third.PID || !empty.Started.Equal(third.Started) || len(empty.Sessions) != 0 {
		t.Errorf("with its last run ended: %+v, %v; want the same server, hosting nothing", empty, err)
	}
}

// An empty server answers "no current target" for a run, which must still
// read as the run being gone (nothing to kill, attach or move), and the
// next run starts on that same server.
func TestAfterTheLastRun(t *testing.T) {
	s, _ := server(t)
	const ended, next = "r-000000000001", "r-000000000002"
	r := readReport(t, create(t, s, ended, agentEnv()))
	before, err := s.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(r.PID, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "its run to end", func() bool {
		_, has, err := s.Has(t.Context(), ended)
		return err == nil && !has
	})

	if on, has, err := s.Has(t.Context(), ended); err != nil || has || on != before.Host {
		t.Errorf("Has = %+v, %v, %v; want none, on %+v", on, has, err, before.Host)
	}
	if err := s.Kill(t.Context(), ended); err != nil {
		t.Errorf("Kill = %v, want nothing to end", err)
	}
	if _, err := s.AttachCommand(t.Context(), ended, "", model.PlaceTab, model.StatusLineOn, model.ViewFull); !errors.Is(err, ErrNoSession) {
		t.Errorf("AttachCommand = %v, want ErrNoSession", err)
	}
	if _, err := s.Viewers(t.Context(), ended); !errors.Is(err, ErrNoSession) {
		t.Errorf("Viewers = %v, want ErrNoSession", err)
	}
	gone := Viewer{TTY: "/dev/ttys999", PID: 4242, Beside: "/dev/ttys001"}
	if err := s.Move(t.Context(), gone, ended, model.StatusLineOn, model.ViewFull); !errors.Is(err, ErrNoSession) {
		t.Errorf("Move = %v, want ErrNoSession", err)
	}

	host, err := s.Create(t.Context(), Spec{ID: next, Dir: t.TempDir(), Argv: []string{"/bin/sleep", "600"}, Env: agentEnv()})
	if err != nil {
		t.Fatal(err)
	}
	after, err := s.List(t.Context())
	if err != nil || host != before.Host || after.Host != before.Host || len(after.Sessions) != 1 || after.Sessions[0].ID != next {
		t.Errorf("the next run: on %+v, listed %+v, %v; want it alone, on %+v", host, after, err, before.Host)
	}
}

// Kill ends a run's session and its agent, leaving the server and other
// runs. An unknown run, or an id that is only a prefix, is nothing to end;
// a tmux target in place of an id is refused; no server is ErrNoServer.
func TestKill(t *testing.T) {
	s, _ := server(t)
	if err := s.Kill(t.Context(), "r-000000000001"); !errors.Is(err, ErrNoServer) {
		t.Errorf("no server: %v, want ErrNoServer", err)
	}
	first := readReport(t, create(t, s, "r-000000000001", agentEnv()))
	second := readReport(t, create(t, s, "r-000000000002", agentEnv()))
	if err := s.Kill(t.Context(), "r-000000000001"); err != nil {
		t.Fatal(err)
	}
	if _, has, err := s.Has(t.Context(), "r-000000000001"); err != nil || has {
		t.Errorf("the run killed: %v, %v; want it gone", has, err)
	}
	waitFor(t, "its agent to end", func() bool { return !alive(first.PID) })
	if _, has, err := s.Has(t.Context(), "r-000000000002"); err != nil || !has || !alive(second.PID) {
		t.Errorf("the other run: %v, %v; want it running", has, err)
	}
	for _, id := range []string{"r-000000000001", "r-0000000000"} {
		if err := s.Kill(t.Context(), id); err != nil {
			t.Errorf("Kill(%q), which the server doesn't host: %v, want nothing to end", id, err)
		}
	}
	if err := s.Kill(t.Context(), "=r-000000000002"); err == nil {
		t.Error("Kill took a target for a run id")
	}
	if _, has, err := s.Has(t.Context(), "r-000000000002"); err != nil || !has {
		t.Errorf("the other run, after those: %v, %v; want it running", has, err)
	}
}

// Kill sends the run's process only a hangup, as a closing terminal does,
// and lets it take as long as it needs to exit. An attached terminal says
// [exited] and exits 0, so its tab or split closes; the server stays up.
func TestKillHangsUp(t *testing.T) {
	s, _ := server(t)
	const id = "r-00000000000b"
	dir := create(t, s, id, envOf("lingering"))
	agent := readReport(t, dir)
	tm := runIn(t, mustAttach(t, s, id), []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "TERM=xterm-256color"})
	waitFor(t, "the agent's screen", func() bool { return tm.shows(agentMark) })
	if err := s.Kill(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if err := tm.exited(t); err != nil || !tm.wrote("[exited]") {
		t.Errorf("the terminal showing it: exited %v, said so %v; want 0, [exited]", err, tm.wrote("[exited]"))
	}
	waitFor(t, "its agent to end", func() bool { return !alive(agent.PID) })
	if got, err := os.ReadFile(filepath.Join(dir, signalsName)); err != nil || string(got) != "hangup\nended\n" {
		t.Errorf("its agent got %q (%v); want a hangup alone, which it ended on", got, err)
	}
	if l, err := s.List(t.Context()); err != nil || len(l.Sessions) != 0 {
		t.Errorf("the server after: %+v, %v; want it hosting nothing", l, err)
	}
}

// An agent whose shutdown hangs outlives the hangup, and a plain kill, which
// asks for that same shutdown. The command attn gives for one (model.EndIt)
// ends it, and where a script started it, as npm's do, leaves neither, though
// the script waits for it or went with the hangup.
func TestEndItLeavesNothing(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for i, tt := range []struct{ name, script string }{
		{"the pane's own process", ""},
		{"started by a script", `"$ATTN_TMUX_TEST_AGENT"
exit $?
`},
		{"started by a script that passes signals on and waits for it", `"$ATTN_TMUX_TEST_AGENT" <&0 &
agent=$!
trap 'kill -HUP $agent' HUP
trap 'kill -TERM $agent' TERM
while kill -0 $agent 2>/dev/null; do wait $agent; done
`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := server(t)
			id, dir := fmt.Sprintf("r-0000000000c%d", i), t.TempDir()
			argv := []string{self}
			if tt.script != "" {
				argv = []string{filepath.Join(dir, "agent")}
				if err := os.WriteFile(argv[0], []byte("#!/bin/sh\n"+tt.script), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.Create(t.Context(), Spec{ID: id, Dir: dir, Argv: argv, Env: append(envOf("stuck"), "ATTN_TMUX_TEST_AGENT="+self)}); err != nil {
				t.Fatal(err)
			}
			agent := readReport(t, dir)
			gone := false
			t.Cleanup(func() {
				if !gone { // else its pid may be another's
					_ = syscall.Kill(agent.PID, syscall.SIGKILL)
				}
			})
			l, err := s.List(t.Context())
			if err != nil || len(l.Sessions) != 1 {
				t.Fatalf("listed %+v, %v; want its run", l, err)
			}
			pane := l.Sessions[0].PID
			if (pane == agent.PID) != (tt.script == "") {
				t.Fatalf("the pane's process is %d, the agent's %d", pane, agent.PID)
			}

			if err := s.Kill(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the hangup to reach it", func() bool {
				got, err := os.ReadFile(filepath.Join(dir, signalsName))
				return err == nil && string(got) == "hangup\n"
			})
			if err := syscall.Kill(agent.PID, syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			time.Sleep(200 * time.Millisecond)
			if !alive(agent.PID) {
				t.Fatal("a plain kill ended it")
			}
			if out, err := exec.Command("/bin/sh", "-c", model.EndIt(agent.PID)).CombinedOutput(); err != nil {
				t.Fatalf("%s: %v\n%s", model.EndIt(agent.PID), err, out)
			}
			waitFor(t, "the agent to go", func() bool { return !alive(agent.PID) })
			gone = true
			waitFor(t, "what started it to go", func() bool { return !alive(pane) })
		})
	}
}

// mustAttach returns the command that attaches a tab to run id.
func mustAttach(t *testing.T, s *Server, id string) Command {
	t.Helper()
	c, err := s.AttachCommand(t.Context(), id, "", model.PlaceTab, model.StatusLineOn, model.ViewFull)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// List identifies the server by pid and start time. tmux's start time must
// not precede the process's, since attn compares them to tell whether the
// server it recorded still runs.
func TestListNamesTheServersProcess(t *testing.T) {
	s, _ := server(t)
	readReport(t, create(t, s, "r-000000000001", agentEnv()))
	l, err := s.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	began, err := platform.ProcStart(l.PID)
	if err != nil {
		t.Fatal(err)
	}
	if d := l.Started.Unix() - began.Unix(); d < 0 || d > 5 {
		t.Errorf("the server says it started at %d, its process at %v", l.Started.Unix(), began)
	}
}

// An older attn's server may have exit-empty on, and tmux reads the config
// only at startup, so List turns it off: the server outlives its last run.
func TestListKeepsAnOlderServer(t *testing.T) {
	s, b := server(t)
	r := readReport(t, create(t, s, "r-000000000001", agentEnv()))
	if _, err := s.List(t.Context()); err != nil { // a server listed before is no exception
		t.Fatal(err)
	}
	ctl(t, s, b.Path, "set-option", "-s", "exit-empty", "on")
	before, err := s.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := ctl(t, s, b.Path, "show-options", "-sv", "exit-empty"); got != "off" {
		t.Errorf("exit-empty is %q once listed, want off", got)
	}
	if err := syscall.Kill(r.PID, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "its last run to end", func() bool {
		_, has, err := s.Has(t.Context(), "r-000000000001")
		return err == nil && !has
	})
	after, err := s.List(t.Context())
	if err != nil || after.PID != before.PID || !after.Started.Equal(before.Started) || len(after.Sessions) != 0 {
		t.Errorf("with its last run ended: %+v, %v; want the same server, hosting nothing", after, err)
	}
}

// EndIdle ends the server only when it hosts no session at all, run or
// not. A server started afterwards has a different pid and start time.
func TestEndIdle(t *testing.T) {
	s, b := server(t)
	if ended, err := s.EndIdle(t.Context()); err != nil || ended {
		t.Errorf("no server: %v, %v; want nothing ended", ended, err)
	}
	r := readReport(t, create(t, s, "r-000000000001", agentEnv()))
	before, err := s.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if ended, err := s.EndIdle(t.Context()); err != nil || ended || !s.alive(t.Context()) {
		t.Errorf("hosting a run: %v, %v; want the server running", ended, err)
	}
	ctl(t, s, b.Path, "new-session", "-d", "-s", "by-hand", "--", "/bin/sleep", "600")
	if err := syscall.Kill(r.PID, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "its run to end", func() bool {
		_, has, err := s.Has(t.Context(), "r-000000000001")
		return err == nil && !has
	})
	if ended, err := s.EndIdle(t.Context()); err != nil || ended || !s.alive(t.Context()) {
		t.Errorf("with a session made by hand: %v, %v; want the server running", ended, err)
	}
	ctl(t, s, b.Path, "kill-session", "-t", "=by-hand")
	if ended, err := s.EndIdle(t.Context()); err != nil || !ended {
		t.Errorf("hosting nothing: %v, %v; want the server ended", ended, err)
	}
	waitFor(t, "the server to go", func() bool { return !s.alive(t.Context()) })

	// Wait for the report so the agent is done writing in its folder before
	// the test removes it.
	readReport(t, create(t, s, "r-000000000002", agentEnv()))
	after, err := s.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if after.PID == before.PID && after.Started.Equal(before.Started) {
		t.Errorf("a server started since names itself as the last did: %d at %v", after.PID, after.Started)
	}
}

// tmux exits 1 both when it can't reach the server (which can stop
// between attn's socket check and the command) and for a missing run, in
// wording that varies, so attn asks for a listing to tell them apart. A
// missing run is gone: Kill is a no-op, Create starts it, AttachCommand
// and Viewers return ErrNoSession. An unreachable server is ErrNoServer
// and Create starts nothing, since a second server could run a run twice.
// Any other error is neither.
func TestExitOneSays(t *testing.T) {
	const sock = "/Users/test/.attn/tmux/sock"
	const id = "r-000000000001"
	for _, tt := range []struct {
		name string
		// stderr is tmux's message for every failing command; listing is
		// the listing output when the server answers.
		stderr, listing string
		gone, noServer  bool
	}{
		{name: "no such session", stderr: "can't find session: " + id, listing: "7 1791858682 3.8\nr-000000000002\n", gone: true},
		{name: "no session at all", stderr: "no current target", listing: "7 1791858682 3.8\n", gone: true},
		{name: "no connection", stderr: "error connecting to " + sock + " (No such file or directory)", noServer: true},
		{name: "none listening", stderr: "no server running on " + sock, noServer: true},
		{name: "other words", stderr: "lost server"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var created bool
			s := fakeServer(t, func(_ context.Context, c procutil.Cmd) ([]byte, error) {
				switch {
				case c.Args[4] == "new-session":
					created = true
					return []byte("7 1791858682 3.8\n"), nil
				case c.Args[4] == "display-message" && tt.listing != "":
					return []byte(tt.listing), nil
				}
				return nil, &procutil.ExitError{Code: 1, Stderr: tt.stderr}
			})
			s.opts.Exec = []string{"/opt/attn/attn", "exec-run"}
			neither := !tt.gone && !tt.noServer

			on, has, err := s.Has(t.Context(), id)
			switch {
			case tt.gone && (err != nil || has || on.PID != 7):
				t.Errorf("Has = %+v, %v, %v; want the run gone, from server 7", on, has, err)
			case tt.noServer && !errors.Is(err, ErrNoServer):
				t.Errorf("Has = %v, %v; want ErrNoServer", has, err)
			case neither && (err == nil || errors.Is(err, ErrNoServer)):
				t.Errorf("Has = %v, %v; want an error, saying neither", has, err)
			}

			err = s.Kill(t.Context(), id)
			switch {
			case tt.gone && err != nil:
				t.Errorf("Kill = %v; want nothing to end", err)
			case tt.noServer && !errors.Is(err, ErrNoServer):
				t.Errorf("Kill = %v; want ErrNoServer", err)
			case neither && (err == nil || errors.Is(err, ErrNoServer)):
				t.Errorf("Kill = %v; want an error, saying neither", err)
			}

			_, err = s.AttachCommand(t.Context(), id, "", model.PlaceTab, model.StatusLineOn, model.ViewFull)
			switch {
			case tt.gone && !errors.Is(err, ErrNoSession):
				t.Errorf("AttachCommand = %v; want ErrNoSession", err)
			case tt.noServer && !errors.Is(err, ErrNoServer):
				t.Errorf("AttachCommand = %v; want ErrNoServer", err)
			case neither && (err == nil || errors.Is(err, ErrNoServer) || errors.Is(err, ErrNoSession)):
				t.Errorf("AttachCommand = %v; want an error, saying neither", err)
			}
			if _, err := s.Viewers(t.Context(), id); tt.gone && !errors.Is(err, ErrNoSession) {
				t.Errorf("Viewers = %v; want ErrNoSession", err)
			}

			host, err := s.Create(t.Context(), Spec{ID: id, Dir: "/Users/test/projects/attn", Argv: []string{"/opt/test/claude"}})
			switch {
			case tt.gone && (err != nil || !created || host.PID != 7):
				t.Errorf("Create = %+v, %v, started %v; want the run started", host, err, created)
			case tt.noServer && (!errors.Is(err, ErrNoServer) || created):
				t.Errorf("Create = %+v, %v, started %v; want ErrNoServer, nothing started", host, err, created)
			case neither && (err == nil || created):
				t.Errorf("Create = %+v, %v, started %v; want an error, nothing started", host, err, created)
			}
		})
	}
}

// A stale socket left by a killed server counts as no server.
func TestNoServer(t *testing.T) {
	s := New(shortDir(t), Options{})
	if _, err := s.List(t.Context()); !errors.Is(err, ErrNoServer) {
		t.Errorf("List = %v, want ErrNoServer", err)
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", s.Socket())
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()
	if _, err := s.List(t.Context()); !errors.Is(err, ErrNoServer) {
		t.Errorf("List with a stale socket = %v, want ErrNoServer", err)
	}
	if _, has, err := s.Has(t.Context(), "r-000000000001"); !errors.Is(err, ErrNoServer) || has {
		t.Errorf("Has = %v, %v; want ErrNoServer", has, err)
	}
}

// A listing cut short by the context returns the context's error, never
// ErrNoServer: tmux may just be slow, and treating it as gone would disown
// its runs. A refused listing returns tmux's error, also not ErrNoServer.
func TestListCutShort(t *testing.T) {
	lists := map[string]func(context.Context, *Server) error{
		"List": func(ctx context.Context, s *Server) error {
			_, err := s.List(ctx)
			return err
		},
		"Clients": func(ctx context.Context, s *Server) error {
			_, err := s.Clients(ctx)
			return err
		},
	}
	for name, list := range lists {
		ctx, cancel := context.WithCancel(t.Context())
		s := fakeServer(t, func(ctx context.Context, _ procutil.Cmd) ([]byte, error) {
			cancel()
			return nil, fmt.Errorf("interrupted: %w", ctx.Err())
		})
		if err := list(ctx, s); !errors.Is(err, context.Canceled) || errors.Is(err, ErrNoServer) {
			t.Errorf("%s cut short = %v, want the context's error", name, err)
		}
		cancel()

		refused := errors.New("exit status 1: protocol version mismatch")
		s = fakeServer(t, func(context.Context, procutil.Cmd) ([]byte, error) { return nil, refused })
		if err := list(t.Context(), s); !errors.Is(err, refused) || errors.Is(err, ErrNoServer) {
			t.Errorf("%s refused = %v, want tmux's error", name, err)
		}
	}
}

// Clients use the tmux binary that started the server while it exists;
// once brew cleanup removes it, they fall back to the installed one and
// report which is gone.
func TestClientIsTheServers(t *testing.T) {
	s, b := server(t)
	create(t, s, "r-000000000001", agentEnv())
	link := filepath.Join(t.TempDir(), "tmux-3.8")
	if err := os.Symlink(b.Path, link); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(s.recordFile(), []byte(link+"\n")); err != nil {
		t.Fatal(err)
	}
	if l, err := s.List(t.Context()); err != nil || l.Client != (Client{Path: link}) {
		t.Errorf("with the recorded tmux on disk: %+v, %v; want it", l.Client, err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if l, err := s.List(t.Context()); err != nil || l.Client != (Client{Path: b.Path, Gone: link}) || len(l.Sessions) != 1 {
		t.Errorf("with the recorded tmux gone: %+v, %v; want %s, and %s gone", l, err, b.Path, link)
	}
}

// A record that verifies is checked once, not on every command.
func TestClientVerifiesTheRecordOnce(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "tmux")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	calls := 0
	s := New(dir, Options{Run: func(_ context.Context, cmd procutil.Cmd) ([]byte, error) {
		if len(cmd.Args) != 1 || cmd.Args[0] != "-V" {
			t.Errorf("ran %q, want -V", cmd.Args)
		}
		calls++
		return []byte("tmux 3.8\n"), nil
	}})
	if err := writeFile(s.recordFile(), []byte(bin+"\n")); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if c, err := s.client(t.Context()); err != nil || c.Path != bin {
			t.Fatalf("client = %+v, %v; want %s", c, err, bin)
		}
	}
	if calls != 1 {
		t.Errorf("verified %d times, want once", calls)
	}
}

// A recorded path that isn't a tmux, or isn't absolute, is not run as one:
// clients fall back to the installed tmux and report the record gone.
func TestClientRefusesANonTmux(t *testing.T) {
	s, b := server(t)
	create(t, s, "r-000000000001", agentEnv())
	path := filepath.Join(t.TempDir(), "not-tmux")
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho not tmux\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(s.recordFile(), []byte(path+"\n")); err != nil {
		t.Fatal(err)
	}
	if l, err := s.List(t.Context()); err != nil || l.Client != (Client{Path: b.Path, Gone: path}) {
		t.Errorf("a recorded non-tmux: %+v, %v; want %s, and %s gone", l.Client, err, b.Path, path)
	}
	if err := writeFile(s.recordFile(), []byte("tmux\n")); err != nil {
		t.Fatal(err)
	}
	if l, err := s.List(t.Context()); err != nil || l.Client != (Client{Path: b.Path, Gone: "tmux"}) {
		t.Errorf("a relative record: %+v, %v; want %s", l.Client, err, b.Path)
	}
}

// A run's file is read only as a private regular file: a symlink or a file
// another user could read is refused before its arguments run.
func TestTakeLaunchRefusesUnsafeFiles(t *testing.T) {
	s := New(t.TempDir(), Options{})
	dir := s.launchesDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	content := `{"dir":"/tmp","argv":["/bin/true"],"env":[]}`
	target := filepath.Join(t.TempDir(), "launch.json")
	if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "r-000000000001")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := takeLaunch(link); err == nil {
		t.Error("a symlink was taken as a run file")
	}
	open := filepath.Join(dir, "r-000000000002")
	if err := os.WriteFile(open, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := takeLaunch(open); err == nil {
		t.Error("a 0644 file was taken as a run file")
	}
}

// SweepLaunches removes run files a pane never read, and leaves fresh ones.
func TestSweepLaunches(t *testing.T) {
	s := New(t.TempDir(), Options{})
	dir := s.launchesDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, "r-000000000001")
	fresh := filepath.Join(dir, "r-000000000002")
	for _, p := range []string{old, fresh} {
		if err := writeFile(p, []byte("{}")); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-2 * staleAfter)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	if err := s.SweepLaunches(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the old run file: %v, want it gone", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Errorf("the fresh run file: %v, want it kept", err)
	}
}

// A run's args and env never go on tmux's command line: on macOS ps shows
// the starting client's command line for the server's whole life, and tmux
// may log it. They go through the run's file, which the pane removes on
// read, at any size (tmux refuses commands over 16 KiB). Failures report
// counts, never values.
func TestRunValuesStayOutOfTmux(t *testing.T) {
	s, b := server(t)
	marker := "attn-test-marker-" + strconv.Itoa(os.Getpid())
	big := strings.Repeat("x", 20<<10)
	args := []string{marker, big}
	env := append(agentEnv(), "MARKER="+marker, "BIG="+big)
	// The first run starts the server; the second's command would land in
	// its message log.
	for _, id := range []string{"r-00000000000d", "r-00000000000e"} {
		r := readReport(t, create(t, s, id, env, args...))
		if !slices.Equal(r.Args, args) || !slices.Contains(r.Env, "MARKER="+marker) || !slices.Contains(r.Env, "BIG="+big) {
			t.Errorf("run %s: the agent got %d arguments, and its environment without what was asked", id, len(r.Args))
		}
	}

	l, err := s.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ps, err := exec.CommandContext(t.Context(), "ps", "-ww", "-o", "command=", "-p", strconv.Itoa(l.PID)).Output()
	if err != nil || len(ps) == 0 {
		t.Fatalf("ps of the server: %d bytes, %v", len(ps), err)
	}
	if runtime.GOOS == "darwin" && !bytes.Contains(ps, []byte("new-session")) {
		t.Error("the server's ps line isn't the command that started it, as macOS's tmux keeps it: the check below proves nothing")
	}
	if bytes.Contains(ps, []byte(marker)) {
		t.Error("the server's command line holds a run's value")
	}
	// tmux 3.5 shows its message log only to an attached client.
	c, err := s.AttachCommand(t.Context(), "r-00000000000d", "", model.PlaceTab, model.StatusLineOff, model.ViewFull)
	if err != nil {
		t.Fatal(err)
	}
	runIn(t, c, []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "TERM=xterm-256color"})
	var shown []Viewer
	waitFor(t, "a terminal to attach", func() bool {
		shown, err = s.Viewers(t.Context(), "r-00000000000d")
		return err == nil && len(shown) == 1
	})
	if strings.Contains(ctl(t, s, b.Path, "show-messages", "-t", shown[0].TTY), marker) {
		t.Error("the server's message log holds a run's value")
	}
	if files, err := os.ReadDir(s.launchesDir()); err != nil || len(files) != 0 {
		t.Errorf("%d runs' files left (%v), want none: each pane removes its own", len(files), err)
	}
}

// With a scope, only the new-session that starts the server runs under
// it, with the scope's environment beside tmux's; a later run joins the
// server as is. Each server's scope is asked for anew, so a scope a
// leftover process keeps after its server ended, whose name systemd won't
// start again meanwhile, never blocks the next server. A scope that fails
// starts nothing: no server, no run file; tmux failing inside one is
// tmux's failure, not the scope's.
func TestTmuxInItsScope(t *testing.T) {
	s, b := server(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "scoped")
	// As systemd-run does, the scope refuses a name it has started before.
	const scope = `if grep -q "^$1 " "$0" 2>/dev/null; then echo "Failed to start transient scope unit: Unit $1.scope was already loaded" >&2; exit 1; fi
echo "$1 $SCOPED $2" >> "$0"; shift; exec "$@"`
	servers := 0
	s.opts.Scope = &procutil.Scope{
		Argv: func() []string {
			servers++
			return []string{"/bin/sh", "-c", scope, log, "attn-tmux-" + strconv.Itoa(servers)}
		},
		Env: []string{"SCOPED=yes"},
	}
	start := func(id string) {
		t.Helper()
		if _, err := s.Create(t.Context(), Spec{ID: id, Dir: t.TempDir(), Argv: []string{self}, Env: agentEnv()}); err != nil {
			t.Fatal(err)
		}
	}
	start("r-000000000001")
	start("r-000000000002")
	if got, err := os.ReadFile(log); err != nil || string(got) != "attn-tmux-1 yes "+b.Path+"\n" {
		t.Errorf("the scope ran %q, %v; want once, for the server's start", got, err)
	}
	if l, err := s.List(t.Context()); err != nil || len(l.Sessions) != 2 {
		t.Errorf("the server hosts %+v, %v", l.Sessions, err)
	}
	kill(t, s, b.Path)
	start("r-000000000003")
	if got, err := os.ReadFile(log); err != nil || string(got) != "attn-tmux-1 yes "+b.Path+"\nattn-tmux-2 yes "+b.Path+"\n" {
		t.Errorf("the scopes ran %q, %v; want one for each server", got, err)
	}

	scoped := func(script string) *Server {
		return New(shortDir(t), Options{Env: os.Environ(), Exec: []string{self, execRun},
			Scope: &procutil.Scope{Argv: func() []string { return []string{"/bin/sh", "-c", script} }}})
	}
	failing := scoped("echo Failed to connect to user scope bus >&2; exit 1")
	_, err = failing.Create(t.Context(), Spec{ID: "r-000000000004", Dir: t.TempDir(), Argv: []string{self}, Env: agentEnv()})
	if !errors.Is(err, procutil.ErrNoScope) || !strings.Contains(err.Error(), "attn's tmux server can't start in a scope of its own (sh): exit status 1: Failed to connect") {
		t.Errorf("a scope that fails: %v; want ErrNoScope, saying why", err)
	}
	if _, err := failing.List(t.Context()); !errors.Is(err, ErrNoServer) {
		t.Errorf("after a scope failed: %v; want no server", err)
	}
	if left, err := os.ReadDir(failing.launchesDir()); err != nil || len(left) > 0 {
		t.Errorf("run files left: %v, %v", left, err)
	}

	_, err = scoped("echo duplicate session: r-000000000005 >&2; exit 1").Create(t.Context(), Spec{ID: "r-000000000005", Dir: t.TempDir(), Argv: []string{self}, Env: agentEnv()})
	if err == nil || errors.Is(err, procutil.ErrNoScope) || !strings.Contains(err.Error(), "duplicate session") {
		t.Errorf("tmux failing in its scope: %v; want tmux's own error", err)
	}
}

func TestAgentScrolling(t *testing.T) {
	for _, harness := range []string{model.HarnessCodex, model.HarnessAntigravity} {
		t.Run(harness, func(t *testing.T) {
			s, b := server(t)
			const id = "r-00000000000a"
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			out := t.TempDir()
			if _, err = s.Create(t.Context(), Spec{ID: id, Harness: harness, Dir: out, Argv: []string{self}, Env: envOf("still")}); err != nil {
				t.Fatal(err)
			}
			readReport(t, out)
			c, err := s.AttachCommand(t.Context(), id, "", model.PlaceTab, model.StatusLineOff, model.ViewFull)
			if err != nil {
				t.Fatal(err)
			}
			tm := runIn(t, c, []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "TERM=xterm-256color"})
			waitFor(t, "agent ready", func() bool { return tm.shows(agentMark) })
			tm.send(t, "hello")
			waitFor(t, "agent input", func() bool { return tm.shows("TYPED[hello]") })
			tm.send(t, "\x1b[<64;3;3M")
			if harness == model.HarnessCodex {
				waitFor(t, "wheel up", func() bool { return strings.Contains(inputOf(out), "\x1b[5~") })
				tm.send(t, "\x1b[<65;3;3M")
				waitFor(t, "wheel down", func() bool { return strings.Contains(inputOf(out), "\x1b[6~") })
			} else {
				mode := func() bool { return ctl(t, s, b.Path, "display", "-p", "-t", paneTarget(id), "#{pane_in_mode}") == "1" }
				waitFor(t, "agy scrollback", mode)
				tm.send(t, "q")
				waitFor(t, "back to agy", func() bool { return !mode() })
				tm.send(t, "\x1b[5~")
				waitFor(t, "page up", mode)
			}
			tm.send(t, "\x1c")
			if err := tm.exited(t); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestListWithClients(t *testing.T) {
	s, _ := server(t)
	readReport(t, create(t, s, "r-000000000001", agentEnv()))

	l1, v1, err := s.ListWithClients(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(l1.Sessions) != 1 || l1.Sessions[0].ID != "r-000000000001" || len(v1) != 0 {
		t.Fatalf("detached: sessions=%+v viewers=%+v", l1.Sessions, v1)
	}

	c, err := s.AttachCommand(t.Context(), "r-000000000001", "", model.PlaceTab, model.StatusLineOff, model.ViewFull)
	if err != nil {
		t.Fatal(err)
	}
	tm := runIn(t, c, []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "TERM=xterm-256color"})
	waitFor(t, "client attached", func() bool {
		l, v, err := s.ListWithClients(t.Context())
		return err == nil && len(l.Sessions) == 1 && l.Sessions[0].Attached && len(v) == 1 && v[0].Run == "r-000000000001"
	})
	tm.send(t, "\x1c")
	if err := tm.exited(t); err != nil {
		t.Fatal(err)
	}
}
