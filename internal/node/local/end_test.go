//go:build darwin || linux

package local

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	ossignal "os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/creack/pty"

	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
)

// fakeClaudeEnv makes this test binary act as Claude in a terminal tab: it
// sets raw input, bracketed paste, the kitty keyboard protocol and focus
// reports, and on SIGTERM restores them, writes "other" (its SessionEnd
// reason) to the named file and exits. fakeShellEnv makes it act as the
// tab's shell: it runs the fake Claude, writes its pid to the named file,
// and stays after it ends, as a shell at its prompt does.
const (
	fakeClaudeEnv = "ATTN_NODE_FAKE_CLAUDE"
	fakeShellEnv  = "ATTN_NODE_FAKE_SHELL"
)

const (
	fakeModesOn  = "\x1b[?2004h\x1b[>1u\x1b[?1004h"
	fakeModesOff = "\x1b[?2004l\x1b[<u\x1b[?1004l"
	fakeReady    = "FAKE CLAUDE READY"
	fakeBack     = "FAKE SHELL BACK"
)

func TestFakeClaudeHelper(t *testing.T) {
	switch shell, ended := os.Getenv(fakeShellEnv), os.Getenv(fakeClaudeEnv); {
	case shell != "":
		fakeShell(t, shell, ended)
	case ended != "":
		fakeClaude(t, ended)
	default:
		t.Skip("run by TestEndRestoresTheTerminal")
	}
}

func fakeShell(t *testing.T, pidFile, ended string) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fake := exec.Command(self, "-test.run=^TestFakeClaudeHelper$")
	fake.Env = []string{fakeClaudeEnv + "=" + ended}
	fake.Stdin, fake.Stdout, fake.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := fake.Start(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(fake.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = fake.Wait() // how it ended is in its file
	os.Stdout.WriteString(fakeBack)
	time.Sleep(time.Hour) // until the test kills it
}

func fakeClaude(t *testing.T, ended string) {
	terminated := make(chan os.Signal, 1)
	ossignal.Notify(terminated, syscall.SIGTERM)
	saved, err := term.MakeRaw(os.Stdin.Fd())
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout.WriteString(fakeModesOn + fakeReady)
	<-terminated
	os.Stdout.WriteString(fakeModesOff)
	if err := term.Restore(os.Stdin.Fd(), saved); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ended, []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// End, on real processes, ends a fake Claude run by a fake shell on its
// own pty: by the time End returns, Claude has restored its terminal's
// modes and exited, and the shell is still running.
func TestEndRestoresTheTerminal(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ptm, tty, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer ptm.Close()
	defer tty.Close()
	dir := t.TempDir()
	pidFile, endedFile := filepath.Join(dir, "pid"), filepath.Join(dir, "ended")
	shell := exec.Command(self, "-test.run=^TestFakeClaudeHelper$")
	shell.Env = []string{fakeShellEnv + "=" + pidFile, fakeClaudeEnv + "=" + endedFile}
	shell.Stdin, shell.Stdout, shell.Stderr = tty, tty, tty
	shell.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := shell.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = shell.Process.Kill()
		_ = shell.Wait()
	})
	screen := &written{}
	go func() { _, _ = io.Copy(screen, ptm) }()
	waitFor(t, "the fake Claude to take its terminal", func() bool { return screen.has(fakeReady) })
	if st, err := term.GetState(tty.Fd()); err != nil || isCooked(st) {
		t.Fatalf("its terminal before: %v; want raw input", err)
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(b))
	if err != nil {
		t.Fatal(err)
	}
	began, err := platform.ProcStart(pid)
	if err != nil {
		t.Fatal(err)
	}

	n := newNode(&fakeObserver{}, Options{Log: slog.New(slog.DiscardHandler)})
	if err := n.End(t.Context(), node.ProcessKey(pid, began)); err != nil {
		t.Fatalf("End: %v", err)
	}
	if _, err := platform.ProcStart(pid); !errors.Is(err, platform.ErrNoProcess) {
		t.Errorf("the fake Claude after End: %v, want gone", err)
	}
	if b, err := os.ReadFile(endedFile); err != nil || string(b) != "other" {
		t.Errorf("its SessionEnd: %q, %v; want other", b, err)
	}
	waitFor(t, "the shell back", func() bool { return screen.has(fakeModesOff) && screen.has(fakeBack) })
	if st, err := term.GetState(tty.Fd()); err != nil || !isCooked(st) {
		t.Errorf("its terminal after: %v; want cooked input and echo again", err)
	}
	if _, err := platform.ProcStart(shell.Process.Pid); err != nil {
		t.Errorf("the shell after End: %v, want it running", err)
	}
}

// isCooked reports whether st is line input with echo, as at a shell.
func isCooked(st *term.State) bool {
	return st.Lflag&syscall.ICANON != 0 && st.Lflag&syscall.ECHO != 0
}

// written collects a terminal's output, safe to read while written.
type written struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (w *written) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *written) has(s string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.Contains(w.buf.String(), s)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}
