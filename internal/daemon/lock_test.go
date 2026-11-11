package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.pid")

	held, pid, err := ProbeLock(path)
	if err != nil || held || pid != 0 {
		t.Fatalf("probe before any daemon: %v %d %v", held, pid, err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("probing created the lock file")
	}

	lock, err := acquireLock(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	held, pid, err = ProbeLock(path)
	if err != nil || !held || pid != os.Getpid() {
		t.Errorf("probe while held: %v %d %v, want held by %d", held, pid, err, os.Getpid())
	}

	start := time.Now()
	_, err = acquireLock(path, 200*time.Millisecond)
	if !errors.Is(err, ErrAlreadyRunning) || !strings.Contains(err.Error(), "(pid "+strconv.Itoa(os.Getpid())+")") {
		t.Errorf("second lock: %v, want ErrAlreadyRunning naming the holder", err)
	}
	if d := time.Since(start); d < 200*time.Millisecond {
		t.Errorf("gave up after %s, before the retry window", d)
	}

	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	held, pid, err = ProbeLock(path)
	if err != nil || held || pid != 0 {
		t.Errorf("probe after release: %v %d %v", held, pid, err)
	}
	if b, err := os.ReadFile(path); err != nil || len(b) != 0 {
		t.Errorf("released lock file: %q, %v; want it kept and empty", b, err)
	}
}

func TestLockStartHonoursContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.start.lock")
	first, err := lockStart(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	ctx, cancel := contextWithTimeout(t, 100*time.Millisecond)
	defer cancel()
	if _, err := lockStart(ctx, path); !errors.Is(err, ctx.Err()) || ctx.Err() == nil {
		t.Errorf("err = %v, want the context's", err)
	}
}
