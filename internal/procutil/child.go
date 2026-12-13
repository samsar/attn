package procutil

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// childWaitDelay bounds the wait for a child's output to close after it
// exits, since a process it left behind may hold it open.
const childWaitDelay = 2 * time.Second

// Child is a command that runs beside this process and can be asked to
// stop before it is killed. It has its own process group, so a signal to
// this process's group doesn't reach it, and Kill ends what it started in
// that group too.
type Child struct {
	cmd     *exec.Cmd
	exited  chan struct{} // closed once the command is waited for, waitErr its error
	waitErr error
}

// StartChild starts argv in env, reading /dev/null. What it writes goes to
// stdout and stderr as it comes, each from a goroutine of its own; a writer
// that blocks blocks the command, so neither may.
func StartChild(argv, env []string, stdout, stderr io.Writer) (*Child, error) {
	// Not CommandContext: it only kills, and a child is interrupted first.
	cmd := exec.Command(argv[0], argv[1:]...) //nolint:gosec,noctx // G204: the caller's argv, run without a shell
	cmd.Env, cmd.Stdout, cmd.Stderr = env, stdout, stderr
	cmd.WaitDelay = childWaitDelay
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("run %s: %w", argv[0], err)
	}
	c := &Child{cmd: cmd, exited: make(chan struct{})}
	go func() {
		defer close(c.exited)
		// Output left open is a process it left behind's: the command itself
		// exited 0.
		if err := cmd.Wait(); !errors.Is(err, exec.ErrWaitDelay) {
			c.waitErr = err
		}
	}()
	return c, nil
}

// Interrupt sends the command SIGINT, as ctrl+c does in a terminal; what it
// started is its own to stop. One that has exited is left alone.
func (c *Child) Interrupt() error {
	if err := c.cmd.Process.Signal(os.Interrupt); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("interrupt %s: %w", c.cmd.Path, err)
	}
	return nil
}

// Kill kills the command and its group, unless it has exited.
func (c *Child) Kill() error {
	select {
	case <-c.exited:
		return nil
	default:
	}
	// EPERM is macOS's answer for a group whose members are all exiting.
	if err := syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) && !errors.Is(err, syscall.EPERM) {
		return fmt.Errorf("kill %s: %w", c.cmd.Path, err)
	}
	return nil
}

// Wait waits for the command to exit and its output to be taken. It
// returns nil for exit 0, else an *exec.ExitError.
func (c *Child) Wait() error {
	<-c.exited
	return c.waitErr
}
