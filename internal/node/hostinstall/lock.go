package hostinstall

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/samsar/attn/internal/node/wire"
)

// lockRetry is how often a held lock is tried again.
const lockRetry = 100 * time.Millisecond

// HostLock is the lock that serializes changing one host from this Mac:
// attn host add, take and remove, and the daemon's upgrade.
type HostLock struct {
	f    *os.File
	path string
}

// Lock takes host name's lock in dir, retrying until ctx ends, which
// returns wire.ErrBusy. A lock file removed while it was waited for is
// never held: the one at its path is taken instead.
func Lock(ctx context.Context, dir, name string) (*HostLock, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("make %s: %w", dir, err)
	}
	path := filepath.Join(dir, name+".lock")
	for {
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			return nil, fmt.Errorf("open %s's lock: %w", name, err)
		}
		if err := flock(ctx, f, name); err != nil {
			return nil, errors.Join(err, f.Close())
		}
		same, err := isFileAt(f, path)
		switch {
		case err != nil:
			return nil, errors.Join(err, f.Close())
		case same:
			return &HostLock{f: f, path: path}, nil
		}
		if err := f.Close(); err != nil {
			return nil, fmt.Errorf("close %s's lock: %w", name, err)
		}
	}
}

// flock takes f's lock, retrying until ctx ends.
func flock(ctx context.Context, f *os.File, name string) error {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch {
		case err == nil:
			return nil
		case !errors.Is(err, syscall.EWOULDBLOCK):
			return fmt.Errorf("lock %s: %w", name, err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: %s", wire.ErrBusy, name)
		case <-time.After(lockRetry):
		}
	}
}

// isFileAt reports whether f is still the file at path.
func isFileAt(f *os.File, path string) (bool, error) {
	held, err := f.Stat()
	if err != nil {
		return false, fmt.Errorf("check the lock: %w", err)
	}
	there, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("check the lock: %w", err)
	}
	return os.SameFile(held, there), nil
}

// Release releases the lock.
func (l *HostLock) Release() { _ = l.f.Close() } // closing releases it; nothing was written

// Remove removes the lock's file, for a host this Mac no longer holds,
// then releases it.
func (l *HostLock) Remove() error {
	err := os.Remove(l.path)
	l.Release()
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove the host's lock: %w", err)
	}
	return nil
}
