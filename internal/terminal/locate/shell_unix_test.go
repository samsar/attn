//go:build darwin || linux

package locate

import (
	"io"

	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/samsar/attn/internal/platform"
)

// A real interactive shell on its own terminal, as a tab runs one, reading
// no profile: a command it runs is its own job, under it, in the
// terminal's foreground, so the shell isn't at its prompt until the
// command ends.
func TestShellsOfARealShell(t *testing.T) {
	ptm, tty, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer ptm.Close()
	defer tty.Close()
	go func() { _, _ = io.Copy(io.Discard, ptm) }()
	sh := exec.Command("/bin/sh", "-i")
	sh.Env = []string{"HOME=" + t.TempDir(), "PATH=/usr/bin:/bin", "PS1=$ ", "TERM=dumb"}
	sh.Stdin, sh.Stdout, sh.Stderr = tty, tty, tty
	sh.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := sh.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = sh.Process.Kill()
		_ = sh.Wait()
	})
	if _, err := ptm.WriteString("sleep 60\n"); err != nil {
		t.Fatal(err)
	}
	var job int
	waitUntil(t, "the shell to run sleep", func() bool {
		procs, err := platform.Processes()
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range procs {
			if p.PPID == sh.Process.Pid && p.Comm == "sleep" {
				job = p.PID
				return true
			}
		}
		return false
	})
	s := Shells{Proc: platform.ProcInfo}
	waitUntil(t, "sleep in the terminal's foreground", func() bool {
		p, err := platform.ProcInfo(job)
		return err == nil && p.TPGID == job
	})
	shell, err := s.Of(job)
	if err != nil || shell.PID != sh.Process.Pid || shell.Start.IsZero() {
		t.Fatalf("Of(sleep) = %+v, %v; want the shell, %d", shell, err, sh.Process.Pid)
	}
	if at, err := s.AtPrompt(shell); err != nil || at {
		t.Errorf("while sleep runs: at its prompt %v, %v", at, err)
	}
	if err := syscall.Kill(job, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the shell back at its prompt", func() bool {
		at, err := s.AtPrompt(shell)
		return err == nil && at
	})
}

// waitUntil waits up to 10 s for cond, looking every 10 ms.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}
