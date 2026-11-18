package procutil

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	// stderrKeep is how many trailing bytes of a stream command's stderr
	// are kept, and stderrLines how many last lines explain why it ended.
	stderrKeep  = 4 << 10
	stderrLines = 3
	// streamWaitDelay bounds the wait for a command's stderr to close after
	// it exits, since a process it left behind may hold it open, and the
	// wait for a command whose stdout ended to exit by itself.
	streamWaitDelay = 2 * time.Second
)

// Stream is a running command whose stdin and stdout are a byte stream,
// such as one reaching attn node dial-stdio on a host. Its stderr's last
// lines say why it ended. Closing it kills the command and its process
// group; one whose stdout ended is given a moment to exit first.
type Stream struct {
	name   string // the command, as a person reads it
	cmd    *exec.Cmd
	stdin  *os.File
	stdout *os.File
	stderr *tail
	exited chan struct{} // closed once Wait returns, waitErr its error
	// waitErr is the command's exit, read once exited is closed.
	waitErr error

	closeOnce sync.Once
	// ended reports that its stdout reached EOF. killed reports that Close
	// sent SIGKILL, which ended the command unless it had already exited,
	// as its exit status shows.
	ended, killed atomic.Bool
}

// Ended is why a stream's command ended by itself: its exit code (-1 for
// a signal) and its last stderr lines, joined on one line.
type Ended struct {
	Name  string
	Code  int
	Words string
	err   error
}

func (e *Ended) Error() string {
	if e.Words == "" {
		return fmt.Sprintf("%s exited: %v", e.Name, e.err)
	}
	if e.err == nil {
		return fmt.Sprintf("%s said: %s", e.Name, e.Words)
	}
	return fmt.Sprintf("%s exited (%v): %s", e.Name, e.err, e.Words)
}

func (e *Ended) Unwrap() error { return e.err }

// StartStream starts argv in env, in its own process group, so the
// stream's end kills whatever it started too. Its pipes are the stream
// itself, so no exec goroutine sits between them and the reader. The
// command lives as long as the stream, whatever started it.
func StartStream(argv, env []string) (*Stream, error) {
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("make the command's stdin: %w", err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, errors.Join(fmt.Errorf("make the command's stdout: %w", err), inR.Close(), inW.Close())
	}
	s := &Stream{name: filepath.Base(argv[0]), stdin: inW, stdout: outR, stderr: &tail{max: stderrKeep}, exited: make(chan struct{})}
	// Not CommandContext: the command lives as long as the stream.
	s.cmd = exec.Command(argv[0], argv[1:]...) //nolint:gosec,noctx // G204: the caller's argv, run whole
	s.cmd.Env = env
	s.cmd.Stdin, s.cmd.Stdout, s.cmd.Stderr = inR, outW, s.stderr
	s.cmd.WaitDelay = streamWaitDelay
	s.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	startErr := s.cmd.Start()
	// The command holds its own pipe ends now, or never will.
	closeErr := errors.Join(inR.Close(), outW.Close())
	if startErr != nil {
		return nil, errors.Join(fmt.Errorf("run %s: %w", argv[0], startErr), inW.Close(), outR.Close(), closeErr)
	}
	go func() {
		s.waitErr = s.cmd.Wait()
		close(s.exited)
	}()
	return s, nil
}

func (s *Stream) Read(p []byte) (int, error) {
	n, err := s.stdout.Read(p)
	if errors.Is(err, io.EOF) {
		s.ended.Store(true)
	}
	return n, err
}

func (s *Stream) Write(p []byte) (int, error) { return s.stdin.Write(p) }

// Close kills the command and its group, unless it already exited, and
// waits for it. A command whose stdout ended gets streamWaitDelay to exit
// by itself first: ssh closes its stdout as the remote command ends, and
// exits with that command's status a moment later, which says why.
func (s *Stream) Close() error {
	s.closeOnce.Do(func() {
		if s.ended.Load() {
			wait := time.NewTimer(streamWaitDelay)
			select {
			case <-s.exited:
			case <-wait.C:
			}
			wait.Stop()
		}
		select {
		case <-s.exited:
		default:
			s.killed.Store(true)
			// It may exit as it is killed; either way it is gone.
			_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGKILL)
		}
		_, _ = s.stdin.Close(), s.stdout.Close()
		<-s.exited
	})
	return nil
}

// EndedBecause returns why the command ended, once the stream is closed:
// an *Ended with its exit status and last stderr lines; nil when it was
// killed or exited 0 without saying anything.
func (s *Stream) EndedBecause() error {
	<-s.exited
	words, killed := s.stderr.lastLines(stderrLines), s.killed.Load() && signalled(s.waitErr, syscall.SIGKILL)
	if words == "" && (killed || s.waitErr == nil) {
		return nil
	}
	e := &Ended{Name: s.name, Code: -1, Words: words}
	if !killed {
		e.err = s.waitErr
	}
	if s.waitErr == nil {
		e.Code = 0
	} else if exit, ok := errors.AsType[*exec.ExitError](s.waitErr); ok {
		e.Code = exit.ExitCode()
	}
	return e
}

// signalled reports whether exit error err says sig ended the command.
func signalled(err error, sig syscall.Signal) bool {
	exit, ok := errors.AsType[*exec.ExitError](err)
	if !ok {
		return false
	}
	status, ok := exit.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && status.Signal() == sig
}

// tail keeps the last max bytes written to it.
type tail struct {
	max int
	mu  sync.Mutex
	b   []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if over := len(t.b) - t.max; over > 0 {
		t.b = t.b[over:]
	}
	return len(p), nil
}

// lastLines returns its last n non-blank lines, joined on one line.
func (t *tail) lastLines(n int) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var lines []string
	for line := range strings.SplitSeq(string(t.b), "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	return strings.Join(lines[max(0, len(lines)-n):], " · ")
}
