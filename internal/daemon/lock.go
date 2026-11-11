package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Single-instance protocol.
//
// A running daemon holds an exclusive flock(2) on $ATTN_HOME/daemon.pid
// for its whole life and records its pid inside. Liveness is the lock,
// never the pid: the kernel drops a flock however the holder dies, so a
// crash's leftover pid can't pass for a running daemon, and a recycled pid
// is never mistaken for ours. flock, not fcntl locks, which are released
// when the process closes any descriptor for the file.
//
// The file is truncated on clean exit but never removed or replaced: a new
// daemon locking a fresh inode while a prober holds the old one would let
// two daemons believe they are alone.

// ErrAlreadyRunning means another daemon holds the home's lock.
var ErrAlreadyRunning = errors.New("attn daemon already running")

const (
	// lockWait is how long a starting daemon retries the lock: a probing
	// client holds a shared lock for microseconds, which mustn't make the
	// daemon give up.
	lockWait  = 2 * time.Second
	lockRetry = 50 * time.Millisecond
)

// Lock is a daemon's exclusive hold on its home.
type Lock struct {
	f *os.File
}

// AcquireLock takes the lock at path for this process, retrying for up to
// 2s.
func AcquireLock(path string) (*Lock, error) {
	return acquireLock(path, lockWait)
}

// acquireLock takes the lock at path, retrying for wait, and records this
// process's pid in it. A held lock fails with ErrAlreadyRunning naming the
// holder's pid.
func acquireLock(path string, wait time.Duration) (*Lock, error) {
	return takeLock(path, wait, ErrAlreadyRunning)
}

// takeLock is acquireLock for any lock using this protocol, a daemon's or
// a node's; a held lock fails with held, naming the holder's pid.
func takeLock(path string, wait time.Duration, held error) (*Lock, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock %s: %w", path, err)
	}
	if err := lockWithRetry(f, wait); err != nil {
		defer f.Close()
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("lock %s: %w", path, err)
		}
		if pid, perr := readPID(f); perr == nil && pid > 0 {
			return nil, fmt.Errorf("%w (pid %d)", held, pid)
		}
		return nil, held
	}
	if err := writePID(f, os.Getpid()); err != nil {
		f.Close()
		return nil, fmt.Errorf("record pid in %s: %w", path, err)
	}
	return &Lock{f: f}, nil
}

// Release empties the pid file while still holding the lock, so nobody
// reads a pid about to be gone, then drops the lock.
func (l *Lock) Release() error {
	truncErr := l.f.Truncate(0)
	if err := errors.Join(truncErr, l.f.Close()); err != nil {
		return fmt.Errorf("release daemon lock: %w", err)
	}
	return nil
}

func lockWithRetry(f *os.File, wait time.Duration) error {
	deadline := time.Now().Add(wait)
	for {
		err := flock(f, syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(lockRetry)
	}
}

// ProbeLock reports whether a daemon holds the lock at path, and the pid
// recorded in it. It never creates the file: a missing home has no daemon.
func ProbeLock(path string) (held bool, pid int, err error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, fmt.Errorf("open daemon lock: %w", err)
	}
	defer f.Close() // also drops the shared lock, if we got it

	switch err := flock(f, syscall.LOCK_SH|syscall.LOCK_NB); {
	case err == nil:
		return false, 0, nil
	case !errors.Is(err, syscall.EWOULDBLOCK):
		return false, 0, fmt.Errorf("probe daemon lock: %w", err)
	}
	pid, err = readPID(f)
	return true, pid, err
}

// lockStart takes the exclusive start lock so concurrent auto-starts spawn
// one daemon. It is a separate file from the daemon's lock so the two
// never contend. It retries until the lock is free or ctx ends, because a
// blocking flock can't be interrupted and would leave the caller deaf to
// ctrl-c while another starter holds it. Closing the file releases it.
func lockStart(ctx context.Context, path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open start lock: %w", err)
	}
	for {
		err := flock(f, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, fmt.Errorf("take start lock: %w", err)
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(lockRetry):
		}
	}
}

// flock applies how to f. Every lock here is non-blocking, so a call
// returns at once and a signal can't interrupt it.
func flock(f *os.File, how int) error {
	return syscall.Flock(int(f.Fd()), how)
}

func readPID(f *os.File) (int, error) {
	b, err := io.ReadAll(io.NewSectionReader(f, 0, 32))
	if err != nil {
		return 0, fmt.Errorf("read daemon pid: %w", err)
	}
	s := strings.TrimSpace(string(b))
	if s == "" {
		return 0, nil
	}
	pid, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("malformed pid %q in %s: %w", s, f.Name(), err)
	}
	return pid, nil
}

// writePID replaces the file's contents in place; see above for why it is
// never swapped for a new file.
func writePID(f *os.File, pid int) error {
	if err := f.Truncate(0); err != nil {
		return err
	}
	_, err := f.WriteAt([]byte(strconv.Itoa(pid)+"\n"), 0)
	return err
}
