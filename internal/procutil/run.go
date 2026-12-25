// Package procutil runs subprocesses the way attn always must: with a
// timeout, capped output, and the whole process group killed when cut
// short.
package procutil

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/samsar/attn/internal/textutil"
)

var (
	// ErrTimeout means the command ran past Cmd.Timeout. It also matches
	// context.DeadlineExceeded.
	ErrTimeout = errors.New("timed out")
	// ErrOutputTooLarge means the command wrote more than Cmd.MaxStdout bytes
	// to stdout; it was killed as soon as it crossed the cap.
	ErrOutputTooLarge = errors.New("output too large")
	// ErrOutputLeftOpen means the command exited 0 but a process it left held
	// its output open past Cmd.WaitDelay. Run returns the output so far with
	// it; that process is killed with the group unless it left it.
	ErrOutputLeftOpen = errors.New("exited, leaving its output open")
)

const (
	defaultWaitDelay = time.Second
	// maxExitStderr is how much stderr an ExitError keeps; the head says what
	// went wrong. maxExitTail is how much of its end it keeps too, for a
	// command that says why last.
	maxExitStderr = 512
	maxExitTail   = 4 << 10
)

// Cmd is one command to run, without a shell. Args excludes argv[0]. A nil
// Env means an empty environment, never this process's, so callers pass
// what they mean. A nil Stdin reads /dev/null.
type Cmd struct {
	Path      string
	Args      []string
	Env       []string
	Dir       string
	Stdin     []byte
	Timeout   time.Duration
	MaxStdout int64
	MaxStderr int64
	// WaitDelay bounds how long Run reads the output pipes after the
	// command exits or is killed, since a process it left (or one that
	// left its group) can hold them open. Zero means one second.
	WaitDelay time.Duration
	// NoTerminal runs it in a session of its own, with no controlling
	// terminal: an interactive shell run from a terminal would otherwise
	// try to take it over and stop.
	NoTerminal bool
	// Joined has its stderr go where its stdout does, under MaxStdout, for a
	// command that answers on either. An ExitError's Stderr and Tail are then
	// empty.
	Joined bool
}

// ExitError is a command that exited non-zero. Stderr is the head of its
// stderr and Tail its last 4 KiB, each cleaned for display; Stdout is its
// capped stdout as written, for commands that report failure there (a JSON
// result, say).
type ExitError struct {
	Code   int
	Stderr string
	Tail   string
	Stdout []byte
}

func (e *ExitError) Error() string {
	if e.Stderr == "" {
		return fmt.Sprintf("exit status %d", e.Code)
	}
	return fmt.Sprintf("exit status %d: %s", e.Code, e.Stderr)
}

// ExitCause returns err in words that name a command's exit status but not
// its stderr, which can quote the user's settings, account or prompts. An
// error that isn't an exit keeps its own words.
func ExitCause(err error) string {
	if exit, ok := errors.AsType[*ExitError](err); ok {
		return fmt.Sprintf("exit status %d", exit.Code)
	}
	return err.Error()
}

// Run runs c and returns its stdout.
//
// The command gets its own process group, which is SIGKILLed on timeout,
// when ctx ends or stdout crosses its cap, and after the command ends, so
// nothing it started outlives it unless it left the group.
// exec.CommandContext alone kills only the direct child, leaving any
// helper running unbounded.
func Run(ctx context.Context, c Cmd) ([]byte, error) {
	timeoutCtx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	runCtx, abort := context.WithCancelCause(timeoutCtx)
	defer abort(nil)

	stdout := &cappedBuffer{max: c.MaxStdout, overflow: func() { abort(ErrOutputTooLarge) }}
	stderr := &cappedBuffer{max: c.MaxStderr}
	cmd := exec.CommandContext(runCtx, c.Path, c.Args...) //nolint:gosec // G204: callers pass an executable and its argv, run without a shell
	cmd.Env = c.Env
	if cmd.Env == nil {
		cmd.Env = []string{}
	}
	cmd.Dir = c.Dir
	if c.Stdin != nil {
		cmd.Stdin = bytes.NewReader(c.Stdin)
	}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if c.Joined {
		cmd.Stderr = stdout
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if c.NoTerminal {
		// A session's leader leads its process group too, which the kills
		// below name.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = cmp.Or(c.WaitDelay, defaultWaitDelay)

	err := cmd.Run()
	if killErr := killLeft(cmd); killErr != nil {
		return nil, errors.Join(killErr, err)
	}
	switch {
	case errors.Is(context.Cause(runCtx), ErrOutputTooLarge):
		return nil, fmt.Errorf("%w: more than %d bytes on stdout", ErrOutputTooLarge, c.MaxStdout)
	case ctx.Err() != nil:
		return nil, fmt.Errorf("interrupted: %w", ctx.Err())
	case errors.Is(timeoutCtx.Err(), context.DeadlineExceeded):
		return nil, fmt.Errorf("%w after %s: %w", ErrTimeout, c.Timeout, context.DeadlineExceeded)
	case err == nil:
		return stdout.buf, nil
	case errors.Is(err, exec.ErrWaitDelay):
		return stdout.buf, fmt.Errorf("%w for %s", ErrOutputLeftOpen, cmd.WaitDelay)
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		words := textutil.Clean(string(stderr.buf), 0)
		return nil, &ExitError{Code: exitErr.ExitCode(), Stderr: headOf(words, maxExitStderr), Tail: tailOf(words, maxExitTail), Stdout: stdout.buf}
	}
	return nil, fmt.Errorf("run %s: %w", c.Path, err)
}

// killLeft kills whatever the ended cmd left in its process group. The
// group id is the command's pid, which the kernel won't reuse while the
// group has a member, so only the command's leftovers are signalled. An
// empty group is gone, its id reused only after pids wrap. macOS returns
// EPERM for a group whose members are all exiting, which here must be the
// case.
func killLeft(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if err != nil && !errors.Is(err, syscall.ESRCH) && !errors.Is(err, syscall.EPERM) {
		return fmt.Errorf("kill what %s left running: %w", cmd.Path, err)
	}
	return nil
}

// headOf cuts s to at most n bytes on a rune boundary.
func headOf(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// tailOf is the last n bytes of s at most, from a rune boundary.
func tailOf(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := len(s) - n
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return s[i:]
}

// cappedBuffer collects up to max bytes. Past that it calls overflow, if
// set, and fails the write, stopping exec's copy; without overflow it keeps
// the head and drops the rest.
type cappedBuffer struct {
	buf      []byte
	max      int64
	overflow func()
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	room := b.max - int64(len(b.buf))
	if int64(len(p)) <= room {
		b.buf = append(b.buf, p...)
		return len(p), nil
	}
	if b.overflow != nil {
		b.overflow()
		return 0, ErrOutputTooLarge
	}
	b.buf = append(b.buf, p[:max(room, 0)]...)
	return len(p), nil
}
