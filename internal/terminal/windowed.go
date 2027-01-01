package terminal

import (
	"context"
	"errors"
	"fmt"

	"github.com/samsar/attn/internal/desktop"
)

// Desktop brings a window forward: a driver of internal/desktop, or a test's
// fake.
type Desktop interface {
	Raise(ctx context.Context, w desktop.Window) error
}

// Windowed is a terminal app that brings a tab to the front of its window, on a
// desktop that brings the window forward. A terminal the app can't reach, as one
// in a Ghostty that isn't on the session bus, is reached by its window alone:
// the window comes forward with the tab it has in front.
type Windowed struct {
	Terminal TTYFinder
	Desktop  Desktop
	// ProcessOn is the process of the app that the terminal on tty is in, 0
	// where none is.
	ProcessOn func(tty string) (int, error)
}

// FindsByTTY marks it as finding any of its terminals by tty alone.
func (Windowed) FindsByTTY() {}

// CanFocus is the app's.
func (w Windowed) CanFocus(ref Ref) bool { return w.Terminal.CanFocus(ref) }

// Focus brings the tab at ref to the front of its window, then that window
// forward. It returns the app's ErrNotFound where neither is found, and
// ErrWindowBehind where the tab is in front in a window that stayed behind.
func (w Windowed) Focus(ctx context.Context, ref Ref) (string, error) {
	id, err := w.Terminal.Focus(ctx, ref)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return id, err
	}
	raised := w.raise(ctx, ref)
	switch {
	case raised == nil:
		return id, nil
	case err != nil:
		return id, errors.Join(err, raised)
	}
	return id, fmt.Errorf("%w: %w", ErrWindowBehind, raised)
}

func (w Windowed) raise(ctx context.Context, ref Ref) error {
	pid, err := w.ProcessOn(ref.TTY)
	switch {
	case err != nil:
		return fmt.Errorf("look for the process of the terminal on %s: %w", ref.TTY, err)
	case pid == 0:
		return desktop.ErrNotFound
	}
	return w.Desktop.Raise(ctx, desktop.Window{PID: pid, Title: ref.Title})
}
