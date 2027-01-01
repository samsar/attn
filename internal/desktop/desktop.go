// Package desktop brings windows forward, which on Linux is the compositor's
// to do: a terminal app may ask for its own window, and is mostly refused.
// Each desktop attn knows has a driver here, which knows windows, and nothing
// of the tabs in them (internal/terminal).
package desktop

import (
	"errors"
	"strings"
)

var (
	// ErrNotFound means the desktop has no such window.
	ErrNotFound = errors.New("no such window")
	// ErrAmbiguous means several windows could be the one, and attn won't guess.
	ErrAmbiguous = errors.New("several windows could be it")
	// ErrFailed means the desktop didn't do as asked, or didn't answer.
	ErrFailed = errors.New("couldn't ask the desktop")
)

// Window is what a window is found by.
type Window struct {
	// PID is the process it is of, a terminal app's.
	PID int
	// Title is what runs in its front tab, by which the windows of one process
	// are told apart: the window's own title is that, or ends with it, after a
	// mark of the agent's state.
	Title string
}

// titled reports whether a window of the title own shows w's.
func (w Window) titled(own string) bool {
	return w.Title != "" && (own == w.Title || strings.HasSuffix(own, " "+w.Title))
}
