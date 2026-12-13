package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/node/hostinstall"
)

// unmarkWait bounds the wait for a provider's create lock to take its mark
// away: a create under way is marking it anew.
const unmarkWait = time.Second

// CreateLock takes provider's create lock in h, waiting until ctx ends:
// machines are counted, marked and made under it, so two commands never
// make one too many between them, nor two for one host. A host's name
// holds no ".", so it is never a host's lock.
func CreateLock(ctx context.Context, h home.Home, provider string) (*hostinstall.HostLock, error) {
	return hostinstall.Lock(ctx, h.SSHDir(), provider+".create")
}

// MarkCreate marks that attn is about to make a machine with provider, an
// empty file in h whose time is now, so the daemon looks for the machine
// though no host comes to hold it. Made anew, it has a provider listed
// within a minute. It is called under the create lock.
func MarkCreate(h home.Home, provider string) error {
	if err := os.MkdirAll(h.MadeDir(), 0o700); err != nil {
		return err
	}
	path := h.Made(provider)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	now := time.Now()
	return os.Chtimes(path, now, now)
}

// marks is h's marks as the watcher reads them (provider.Marks).
type marks struct{ home home.Home }

func (m marks) At(provider string) (time.Time, bool, error) {
	info, err := os.Stat(m.home.Made(provider))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return time.Time{}, false, nil
	case err != nil:
		return time.Time{}, false, err
	}
	return info.ModTime(), true, nil
}

// Clear removes provider's mark under its create lock, so one a create
// makes meanwhile stays.
func (m marks) Clear(ctx context.Context, provider string, at time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, unmarkWait)
	defer cancel()
	lock, err := CreateLock(ctx, m.home, provider)
	if err != nil {
		return fmt.Errorf("a create is under way: %w", err)
	}
	defer lock.Release()
	now, marked, err := m.At(provider)
	if err != nil || !marked || !now.Equal(at) {
		return err
	}
	return os.Remove(m.home.Made(provider))
}
