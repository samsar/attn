//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// venv is set only in your tab, so a move leaves it behind; nothing attn
// keeps, logs or prints may hold its value. yourPrompt starts your
// session; no resume carries it, and attn doesn't keep it.
const (
	venv       = "VIRTUAL_ENV=/e2e/venv/value"
	venvValue  = "/e2e/venv/value"
	yourPrompt = "fix the flaky test"
)

// TestMove moves sessions you started into attn's tmux. Your tabs are
// panes of a private tmux server running the fake Claude, with attn's
// hooks installed:
//   - at its prompt: attn agent move names what it leaves behind (the
//     tab-only variable), ends it with SIGTERM (SessionEnd says other, the
//     tab's shell returns, bracketed paste off) and resumes it in attn's
//     tmux with its arguments minus the prompt: the same agent, hosted,
//     active, never archived, one process on its conversation;
//   - working: the move waits for its turn to end, across a daemon
//     restart;
//   - working, called off: nothing changes;
//   - a hosted agent is refused, saying why;
//   - neither the log nor attn.db holds the prompt or the variable's
//     value.
func TestMove(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h, projects := shortHome(t), t.TempDir()
	sessions := sessionsDir(t)
	srv := tmux.New(h.Tmux(), tmux.Options{Env: os.Environ()})
	installed, err := srv.Find(t.Context())
	if err != nil {
		t.Skipf("no tmux to test with: %v", err)
	}
	bin := filepath.Join(t.TempDir(), "attn")
	build(t, bin, "-X github.com/samsar/attn/internal/terminal.osascriptPath=/usr/bin/false")
	t.Cleanup(func() { killTmux(t, h, srv, installed) })
	stopDaemonAtEnd(t, h)
	configDir := t.TempDir()
	env := moveEnv(t, h, bin, self, configDir, sessions)
	if out, code := attn(t, bin, env, "install", "hooks"); code != 0 {
		t.Fatalf("attn install hooks: exit %d\n%s", code, out)
	}
	yours := newYourTmux(t, installed, env)

	work := projectDir(t, projects, "e2e mine")
	yours.tab(t, "mine", work, []string{venv}, "--model", "opus", yourPrompt)
	a := awaitIn(t, bin, env, work, "your session", func(a model.Agent) bool { return a.Activity == model.ActivityNeedsYou })
	if a.Hosted() || a.Terminal != model.TerminalTmux {
		t.Fatalf("your session: runtime %q, terminal %q; want one of yours, in a tmux of yours", a.Runtime, a.Terminal)
	}
	writeTranscript(t, configDir, session{cwd: a.Cwd, sessionID: a.SessionID}, "e2e move")
	if mode, says := yours.bracketedPaste(t, "mine"); says && mode != "1" {
		t.Errorf("your tab, as your Claude runs: bracketed paste %q, want on", mode)
	}
	out, code := attn(t, bin, env, "agent", "move", a.ID)
	if code != 0 || !strings.HasPrefix(out, a.ID+"  move into attn") || !strings.Contains(out, "left behind: ") ||
		!strings.Contains(out, "VIRTUAL_ENV") || strings.Contains(out, venvValue) {
		t.Fatalf("attn agent move: exit %d\n%s", code, out)
	}
	moved := awaitRestart(t, bin, env, a.ID, "it hosted", func(m model.Agent) bool { return m.Hosted() && m.Move == nil })
	if moved.Intent != model.IntentActive || moved.SessionID != a.SessionID {
		t.Errorf("moved: intent %s, session %q; want it active, its conversation the same", moved.Intent, moved.SessionID)
	}
	if starts := startsOf(t, work); len(starts) != 2 || !slices.Equal(starts[1], []string{"--resume", a.SessionID, "--model", "opus"}) {
		t.Errorf("the fake was started %q; want yours, then its conversation resumed with its arguments, its prompt left out", starts)
	}
	if ends := endsOf(t, work); !slices.Equal(ends, []string{"other"}) {
		t.Errorf("your Claude ended with %q; want its SessionEnd hook run once, saying other", ends)
	}
	if alive(a.PID) {
		t.Errorf("your Claude, pid %d, runs still", a.PID)
	}
	if screen := yours.screen(t, "mine"); !strings.Contains(screen, "SHELL BACK") {
		t.Errorf("your tab, its shell not back:\n%s", screen)
	}
	// The fake turns bracketed paste off as it exits, as Claude's shutdown
	// does. This checks that it ended its own way with its shell back, not
	// that the terminal is restored, which is Claude's job.
	if mode, says := yours.bracketedPaste(t, "mine"); says && mode != "0" {
		t.Errorf("your tab, its shell back: bracketed paste %q, want off", mode)
	}
	if n := sessionsOn(t, env, a.SessionID); n != 1 {
		t.Errorf("%d processes on its conversation, want one", n)
	}
	events := eventsOf(t, bin, env, a.ID)
	for _, want := range []string{
		"you asked attn to move it into its tmux once it can",
		"its process ended: attn ended it to move it into its tmux",
		"attn moved it into its tmux: its Claude ended in your tab, its conversation resumed there",
	} {
		if !slices.Contains(events, want) {
			t.Errorf("its events lack %q: %q", want, events)
		}
	}
	if slices.Contains(archivedOf(t, bin, env), a.ID) {
		t.Error("moving it archived it")
	}

	// Working: it waits for its turn to end, across a daemon restart.
	busy := projectDir(t, projects, "e2e busy")
	if err := os.WriteFile(filepath.Join(busy, busyName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	yours.tab(t, "busy", busy, nil, "--model", "sonnet")
	b := awaitIn(t, bin, env, busy, "your busy session", func(a model.Agent) bool { return a.Activity == model.ActivityRunning })
	writeTranscript(t, configDir, session{cwd: b.Cwd, sessionID: b.SessionID}, "e2e busy")
	if out, code := attn(t, bin, env, "agent", "move", b.ID); code != 0 || !strings.Contains(out, "move into attn: waits for its turn to end") {
		t.Fatalf("attn agent move as it works: exit %d\n%s", code, out)
	}
	if out, code := attn(t, bin, env, "daemon", "restart"); code != 0 {
		t.Fatalf("attn daemon restart: exit %d\n%s", code, out)
	}
	if w := awaitRestart(t, bin, env, b.ID, "its move, taken up", func(a model.Agent) bool { return a.Move != nil }); w.Move.State != model.OperationWaiting || w.Hosted() {
		t.Errorf("after a daemon restart: %+v", w.Move)
	}
	if err := os.Remove(filepath.Join(busy, busyName)); err != nil {
		t.Fatal(err)
	}
	awaitRestart(t, bin, env, b.ID, "it hosted", func(a model.Agent) bool { return a.Hosted() && a.Move == nil })
	if starts := startsOf(t, busy); len(starts) != 2 || !slices.Equal(starts[1], []string{"--resume", b.SessionID, "--model", "sonnet"}) {
		t.Errorf("the busy fake was started %q", starts)
	}

	// Working, called off: nothing changes.
	off := projectDir(t, projects, "e2e off")
	if err := os.WriteFile(filepath.Join(off, busyName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	yours.tab(t, "off", off, nil)
	c := awaitIn(t, bin, env, off, "your session to call off", func(a model.Agent) bool { return a.Activity == model.ActivityRunning })
	if out, code := attn(t, bin, env, "agent", "move", c.ID); code != 0 {
		t.Fatalf("attn agent move: exit %d\n%s", code, out)
	}
	if out, code := attn(t, bin, env, "agent", "move", c.ID, "--cancel"); code != 0 || !strings.HasPrefix(out, c.ID+"  move called off") {
		t.Errorf("--cancel: exit %d\n%s", code, out)
	}
	if err := os.Remove(filepath.Join(off, busyName)); err != nil {
		t.Fatal(err)
	}
	if c = awaitRestart(t, bin, env, c.ID, "it at its prompt", func(a model.Agent) bool { return a.Activity == model.ActivityNeedsYou }); c.Hosted() || c.Move != nil || !alive(c.PID) {
		t.Errorf("called off: hosted %t, move %+v, alive %t; want it as it was", c.Hosted(), c.Move, alive(c.PID))
	}

	// A conversation that began with no transcript to resume: the move fails
	// and its Claude is left as it is.
	lost := projectDir(t, projects, "e2e no transcript")
	if err := os.WriteFile(filepath.Join(lost, busyName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	yours.tab(t, "lost", lost, nil)
	d := awaitIn(t, bin, env, lost, "your session without a transcript", func(a model.Agent) bool { return a.Activity == model.ActivityRunning })
	if err := os.Remove(filepath.Join(lost, busyName)); err != nil {
		t.Fatal(err)
	}
	awaitRestart(t, bin, env, d.ID, "it at its prompt", func(a model.Agent) bool { return a.Activity == model.ActivityNeedsYou })
	if out, code := attn(t, bin, env, "agent", "move", d.ID); code != 0 {
		t.Fatalf("attn agent move: exit %d\n%s", code, out)
	}
	if d = awaitRestart(t, bin, env, d.ID, "its move to end", func(a model.Agent) bool { return a.Move == nil }); d.Hosted() || !alive(d.PID) ||
		!slices.Contains(eventsOf(t, bin, env, d.ID), "attn didn't move it: its conversation's transcript is gone") {
		t.Errorf("no transcript: hosted %t, alive %t, events %q; want it as it was, the move failed", d.Hosted(), alive(d.PID), eventsOf(t, bin, env, d.ID))
	}

	if out, code := attn(t, bin, env, "agent", "move", a.ID); code != exitFailure || !strings.Contains(out, "attn hosts it already") {
		t.Errorf("moving one attn hosts: exit %d\n%s", code, out)
	}

	if out, code := attn(t, bin, env, "daemon", "stop"); code != 0 {
		t.Fatalf("attn daemon stop: exit %d\n%s", code, out)
	}
	checkLog(t, h, []string{yourPrompt, venvValue})
	for _, name := range []string{"attn.db", "attn.db-wal"} {
		if b, err := os.ReadFile(filepath.Join(h.Path, name)); err == nil && (bytes.Contains(b, []byte(yourPrompt)) || bytes.Contains(b, []byte(venvValue))) {
			t.Errorf("%s holds your prompt, or the variable's value", name)
		}
	}
}

// exitFailure is attn's exit code when the daemon refuses a request.
const exitFailure = 1

// moveEnv is the environment for a move: the throwaway home, configDir as
// Claude's, the fake as Claude with its sessions listed by the fake claude
// agents --json from sessions (sessionsDir), each running attn's
// SessionEnd hook as it ends.
func moveEnv(t *testing.T, h home.Home, bin, self, configDir, sessions string) []string {
	t.Helper()
	return append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, "TMUX=") || strings.HasPrefix(kv, "PATH=") || strings.HasPrefix(kv, "VIRTUAL_ENV=")
	}),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+self,
		// The fake's hooks find this attn first, as a session's find yours.
		"PATH="+filepath.Dir(bin)+":/usr/bin:/bin",
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, nil),
		hostedEnv+"="+sessions,
		sessionEndEnv+"=1",
		"TERM=xterm-256color",
		"GORACE=atexit_sleep_ms=0",
	)
}

// projectDir is a project folder named name in projects, a test's
// throwaway directory made before anything that runs in its folders
// starts, so it is removed after they are stopped.
func projectDir(t *testing.T, projects, name string) string {
	t.Helper()
	dir := filepath.Join(projects, name)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// sessionsDir is where the fake sessions note themselves, one <pid>.json
// each, made after the project folders and before the tmux servers and
// tabs the sessions run in: its cleanup comes once those are killed, and
// waits for every session to end, as one that is hung up still runs its
// SessionEnd and writes in its project folder before it exits.
func sessionsDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(func() {
		waitUntil(t, "the fake sessions to end", func() bool {
			entries, err := os.ReadDir(dir)
			return err == nil && !slices.ContainsFunc(entries, func(e os.DirEntry) bool {
				pid, err := strconv.Atoi(strings.TrimSuffix(e.Name(), ".json"))
				return err == nil && alive(pid)
			})
		})
	})
	return dir
}

// yourTmux is a private tmux server whose panes stand in for your tabs:
// each runs the fake Claude, then says its shell is back and waits. It is
// killed when the test ends.
type yourTmux struct {
	installed tmux.Binary
	socket    string
	env       []string
}

func newYourTmux(t *testing.T, installed tmux.Binary, env []string) *yourTmux {
	t.Helper()
	// tmux runs a pane's command through $SHELL, and TestMain's stand-in login
	// shell doesn't run such commands; a terminal's would be sh.
	env = append(slices.DeleteFunc(slices.Clone(env), func(kv string) bool { return strings.HasPrefix(kv, "SHELL=") }), "SHELL=/bin/sh")
	y := &yourTmux{installed: installed, socket: filepath.Join(shortDir(t), "yours.sock"), env: env}
	t.Cleanup(func() {
		if out, err := y.run("kill-server"); err != nil && !strings.Contains(out, "no server running") {
			t.Errorf("kill your tmux: %v: %s", err, out)
		}
	})
	return y
}

// run runs tmux on y's socket, reading no configuration.
func (y *yourTmux) run(args ...string) (string, error) {
	cmd := exec.Command(y.installed.Path, append([]string{"-S", y.socket, "-f", "/dev/null"}, args...)...)
	cmd.Env = y.env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// tab starts session name: a pane running the fake Claude in dir with
// args and vars set for it alone, as a tab whose shell has them.
func (y *yourTmux) tab(t *testing.T, name, dir string, vars []string, args ...string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	y.tabOf(t, name, dir, vars, self, args...)
}

// tabOf is tab, running program.
func (y *yourTmux) tabOf(t *testing.T, name, dir string, vars []string, program string, args ...string) {
	t.Helper()
	words := make([]string, 0, 1+len(args))
	words = append(words, shellQuote(program))
	for _, a := range args {
		words = append(words, shellQuote(a))
	}
	script := filepath.Join(t.TempDir(), "tab.sh")
	body := "#!/bin/sh\ncd " + shellQuote(dir) + " || exit 1\n" + strings.Join(words, " ") + "\necho 'SHELL BACK'\nexec sleep 600\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	newSession := make([]string, 0, 9+2*len(vars))
	newSession = append(newSession, "new-session", "-d", "-s", name, "-x", "100", "-y", "30")
	for _, v := range vars {
		newSession = append(newSession, "-e", v)
	}
	if out, err := y.run(append(newSession, script)...); err != nil {
		t.Fatalf("your tab %s: %v: %s", name, err, out)
	}
}

func (y *yourTmux) screen(t *testing.T, name string) string {
	t.Helper()
	out, err := y.run("capture-pane", "-p", "-t", "="+name+":")
	if err != nil {
		t.Fatalf("capture %s: %v: %s", name, err, out)
	}
	return out
}

// bracketedPaste reports whether session name's pane has bracketed paste
// on ("1" or "0"); says is false for tmux before 3.7, which doesn't report
// it.
func (y *yourTmux) bracketedPaste(t *testing.T, name string) (mode string, says bool) {
	t.Helper()
	if !y.installed.SaysPaste() {
		return "", false
	}
	out, err := y.run("display-message", "-p", "-t", "="+name+":", "#{bracket_paste_flag}")
	if err != nil {
		t.Fatalf("the modes of %s: %v: %s", name, err, out)
	}
	return strings.TrimSpace(out), true
}

// shellQuote quotes s as one sh word.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// awaitIn waits up to 45 s for the agent working in dir to satisfy done,
// and returns it.
func awaitIn(t *testing.T, bin string, env []string, dir, what string, done func(model.Agent) bool) model.Agent {
	t.Helper()
	var found model.Agent
	waitUntil(t, what, func() bool {
		for _, a := range agentsOf(t, bin, env) {
			if samePath(a.Cwd, dir) {
				found = a
				return done(a)
			}
		}
		return false
	})
	return found
}

// sessionsOn is how many live fake sessions carry conversation session.
func sessionsOn(t *testing.T, env []string, session string) int {
	t.Helper()
	var dir string
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, hostedEnv+"="); ok {
			dir = v
		}
	}
	entries, err := hostedSessions(dir)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		var s struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(e, &s) == nil && s.SessionID == session {
			n++
		}
	}
	return n
}

// TestMoveFromTheBoard moves your session from the board. Your tab and the
// board run in fake iTerm2s, your session is the fake Claude under an
// interactive sh, and attn has a fake osascript. The palette's Move into
// attn asks to confirm, saying your tab will show it again and naming the
// tab-only variable, never its value; y moves it; then the board runs attn
// attach in your tab, its shell back at the prompt, with one typing script
// given only your tab's tty and attn's line, and a toast says so.
func TestMoveFromTheBoard(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h, fakes, projects := shortHome(t), shortDir(t), t.TempDir()
	sessions := sessionsDir(t)
	srv := tmux.New(h.Tmux(), tmux.Options{Env: os.Environ()})
	installed, err := srv.Find(t.Context())
	if err != nil {
		t.Skipf("no tmux to test with: %v", err)
	}
	osascript := filepath.Join(fakes, "osascript")
	if err := os.WriteFile(osascript, []byte(fakeOsascript), 0o700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "attn")
	build(t, bin, "-X github.com/samsar/attn/internal/terminal.osascriptPath="+osascript)
	terminalApp := copyAs(t, self, fakes, fakeTerminalName)
	t.Cleanup(func() { killTmux(t, h, srv, installed) })
	stopDaemonAtEnd(t, h)
	configDir := t.TempDir()
	env := append(slices.DeleteFunc(moveEnv(t, h, bin, self, configDir, sessions), func(kv string) bool { return strings.HasPrefix(kv, "TMPDIR=") }),
		"TMPDIR="+fakes)
	if out, code := attn(t, bin, env, "install", "hooks"); code != 0 {
		t.Fatalf("attn install hooks: exit %d\n%s", code, out)
	}

	// Your tab: an interactive sh on its own terminal runs the fake Claude.
	ptm, tty, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		tty.Close()
		ptm.Close()
	})
	tab := exec.Command(terminalApp, "/bin/sh", "-i")
	tab.Env = append(slices.DeleteFunc(slices.Clone(env), func(kv string) bool { return strings.HasPrefix(kv, "ENV=") }),
		venv, "TERM_PROGRAM=iTerm.app", "ITERM_SESSION_ID=w0t4p1:"+fakeITermTab)
	tab.Stdin, tab.Stdout, tab.Stderr = tty, tty, tty
	tab.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := tab.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		tab.Process.Kill()
		tab.Wait()
	})
	shown := &tabScreen{}
	go func() { _, _ = io.Copy(shown, ptm) }()
	work := projectDir(t, projects, "e2e from the board")
	if _, err := ptm.WriteString("cd " + shellQuote(work) + " && " + shellQuote(self) + " --model opus\n"); err != nil {
		t.Fatal(err)
	}
	a := awaitIn(t, bin, env, work, "your session", func(a model.Agent) bool { return a.Activity == model.ActivityNeedsYou })
	if a.Terminal != model.TerminalITerm2 || a.TTY != tty.Name() {
		t.Fatalf("your session: terminal %q on %q; want iTerm2's, on %s", a.Terminal, a.TTY, tty.Name())
	}
	writeTranscript(t, configDir, session{cwd: a.Cwd, sessionID: a.SessionID}, "e2e from the board")

	b := startBoardWith(t, exec.Command(terminalApp, bin), env)
	b.waitFor(t, "e2e from the board")
	b.send(t, ":")
	b.waitFor(t, "▌ : ")
	for _, r := range "move into attn" {
		b.send(t, string(r))
	}
	b.waitFor(t, "Move into attn")
	b.send(t, "\r")
	b.waitFor(t, "into attn's tmux?")
	b.waitFor(t, "Left behind: VIRTUAL_ENV.")
	b.waitFor(t, "then runs attn attach")
	if strings.Contains(b.screen(), venvValue) {
		t.Error("the confirmation shows the variable's value")
	}
	since := len(shown.text())
	b.send(t, "y")
	calls := waitCalls(t, fakes, 1)
	if c := calls[0]; !strings.Contains(c.Source, "write text commandLine") || len(c.Args) != 3 || c.Args[0] != tty.Name() || c.Args[1] != "" ||
		!strings.HasSuffix(c.Args[2], bin+" attach "+a.ID) {
		t.Errorf("the board ran %q with %q; want the typing script, with your tab's tty and attn attach on the agent", c.Source, c.Args)
	}
	b.waitForWithin(t, "moved into attn ·", 30*time.Second)
	if strings.Contains(b.screen(), "Enter opens it") {
		t.Errorf("the toast says Enter opens it, where its tab shows it:\n%s", b.screen())
	}
	if moved := awaitRestart(t, bin, env, a.ID, "it hosted", func(m model.Agent) bool { return m.Hosted() }); moved.SessionID != a.SessionID {
		t.Errorf("moved: session %q, want %q", moved.SessionID, a.SessionID)
	}
	if after := shown.text()[since:]; !strings.Contains(after, "\x1b[?2004l") || !strings.HasSuffix(strings.TrimRight(after, " "), "$") {
		t.Errorf("your tab after the move: %q; want bracketed paste off, and your shell's prompt", after)
	}
	b.send(t, "\x03")
	b.wait(t)
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{venvValue, fakeITermTab, yourPrompt})
}

// tabScreen is what was written to one of your tabs, safe to read while
// being written.
type tabScreen struct {
	mu  sync.Mutex
	out bytes.Buffer
}

func (s *tabScreen) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.out.Write(p)
}

func (s *tabScreen) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.out.String()
}
