package procutil

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// heard is a child's output as it came.
type heard struct {
	mu  sync.Mutex
	b   strings.Builder
	got chan struct{} // a write arrived
}

func newHeard() *heard { return &heard{got: make(chan struct{}, 1)} }

func (h *heard) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.b.Write(p)
	select {
	case h.got <- struct{}{}:
	default:
	}
	return len(p), nil
}

func (h *heard) String() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.b.String()
}

// until waits for h to hold want.
func (h *heard) until(t *testing.T, want string) {
	t.Helper()
	late := time.After(5 * time.Second)
	for !strings.Contains(h.String(), want) {
		select {
		case <-h.got:
		case <-late:
			t.Fatalf("heard %q, want %q", h, want)
		}
	}
}

func startSh(t *testing.T, script string) (c *Child, stdout, stderr *heard) {
	t.Helper()
	stdout, stderr = newHeard(), newHeard()
	c, err := StartChild([]string{"/bin/sh", "-c", script}, []string{"PATH=/usr/bin:/bin", "GREETING=hello"}, stdout, stderr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Kill() })
	return c, stdout, stderr
}

// A child runs in the environment given, reads /dev/null, and its stdout
// and stderr come apart, whole by the time Wait returns, with its exit
// status. One exited is neither interrupted nor killed.
func TestChild(t *testing.T) {
	c, stdout, stderr := startSh(t, `cat; echo "$GREETING"; echo why >&2; exit 3`)
	err := c.Wait()
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 3 {
		t.Errorf("Wait: %v, want exit status 3", err)
	}
	if stdout.String() != "hello\n" || stderr.String() != "why\n" {
		t.Errorf("stdout %q, stderr %q", stdout, stderr)
	}
	if err := errors.Join(c.Interrupt(), c.Kill()); err != nil {
		t.Errorf("signalling one that exited: %v", err)
	}
	if _, err := StartChild([]string{"/nonexistent/attn"}, nil, stdout, stderr); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a file that isn't there: %v", err)
	}
}

// Interrupt reaches the command alone, which says where it stands and
// exits as it likes.
func TestChildInterrupt(t *testing.T) {
	c, stdout, _ := startSh(t, `trap 'echo stopped; exit 130' INT; echo ready; while :; do sleep 0.01; done`)
	stdout.until(t, "ready")
	if err := c.Interrupt(); err != nil {
		t.Fatal(err)
	}
	err := c.Wait()
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 130 || stdout.String() != "ready\nstopped\n" {
		t.Errorf("interrupted: %v, said %q", err, stdout)
	}
}

// Kill ends a child that ignores SIGINT, and what it started.
func TestChildKill(t *testing.T) {
	c, stdout, _ := startSh(t, `trap '' INT; sleep 60 & echo "pid $!"; while :; do sleep 0.01; done`)
	stdout.until(t, "\n")
	pid, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(stdout.String(), "pid ")))
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(c.Interrupt(), c.Kill()); err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(); err == nil || !signalled(err, syscall.SIGKILL) {
		t.Errorf("killed: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("what the child started (%d) outlived it", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A child that exits 0 while what it left behind holds its output open, as
// an ssh master can, has ended, its output taken.
func TestChildLeavesItsOutputOpen(t *testing.T) {
	c, stdout, _ := startSh(t, `sleep 60 & echo "pid $!"`)
	if err := c.Wait(); err != nil {
		t.Errorf("Wait: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(stdout.String(), "pid ")))
	if err != nil {
		t.Fatalf("said %q: %v", stdout, err)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Errorf("the one left behind: %v", err)
	}
}
