package ghostty

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal"
)

// SurfaceVar is the variable Ghostty 1.4 and later sets in the environment of
// what each of its terminals runs: the terminal's id, 0x and up to 16 hex
// digits, for as long as that Ghostty runs.
const SurfaceVar = "GHOSTTY_SURFACE_ID"

// Bus is the Ghostty on the desktop's session bus: SessionBus, or a test's
// fake.
type Bus interface {
	// Owner is the process of the Ghostty that answers on the bus, or
	// terminal.ErrNotFound when none does. It never starts one.
	Owner(ctx context.Context) (int, error)
	// Present shows a surface's tab in its window and asks for that window to
	// come forward, which is the desktop's to grant. Ghostty says nothing of a
	// surface it doesn't have.
	Present(ctx context.Context, surface uint64) error
}

// LinuxConfig configures the adapter for Ghostty on Linux.
type LinuxConfig struct {
	Bus Bus
	// Run runs ghostty (terminal.RunCLI), and Env is what it needs besides
	// what any process does: the session bus's address.
	Run terminal.CLI
	Env []string
	// Surface is SurfaceVar in the environment of what the Ghostty of a
	// process runs on a tty, "" where it runs nothing there or sets none.
	Surface func(ghostty int, tty string) (string, error)
}

// Linux is the adapter for Ghostty on Linux, which has no scripting: tabs open
// through its command, ghostty +new-tab, and come to the front through its
// actions on the session bus. Both name a terminal by its surface id, found
// from the terminal's tty, so any terminal is found, one of yours too.
//
// Only one Ghostty answers on the bus. A terminal of another (one started as
// ghostty -e, or with a class of its own) isn't found, and neither is one of a
// Ghostty before 1.4, which sets no SurfaceVar. That check comes before every
// request, since Ghostty reports success for a surface it doesn't have, and
// opens the tab in whichever window it likes.
//
// It opens no splits, since Ghostty's action for one takes no command to run
// there, but windows (terminal.WindowOpener).
type Linux struct {
	c LinuxConfig
}

// NewLinux returns the adapter over c.
func NewLinux(c LinuxConfig) Linux { return Linux{c: c} }

// FindsByTTY marks the adapter as finding any of its terminals by tty alone
// (terminal.TTYFinder).
func (Linux) FindsByTTY() {}

// Drives reports whether attn can open tabs beside the terminal on tty.
func (l Linux) Drives(ctx context.Context, tty string) bool {
	_, err := l.surface(ctx, tty)
	return err == nil
}

// CanFocus reports whether ref has a tty.
func (Linux) CanFocus(ref terminal.Ref) bool { return ttyOf(ref) != "" }

// Focus shows the tab of the terminal on ref's tty and asks for its window to
// come forward. It returns no id, since the tty finds the terminal each time.
func (l Linux) Focus(ctx context.Context, ref terminal.Ref) (string, error) {
	id, err := l.surface(ctx, ttyOf(ref))
	if err != nil {
		return "", err
	}
	return "", l.c.Bus.Present(ctx, id)
}

// OpenTab opens a tab running cmd in the window of the board, found by its tty.
// It returns an empty Ref: the tab is found by its own tty once attn attach
// runs there.
func (l Linux) OpenTab(ctx context.Context, board terminal.Ref, cmd terminal.Command) (terminal.Ref, error) {
	return l.open(ctx, board, cmd, func(id uint64) []string { return []string{"+new-tab", fmt.Sprintf("--surface-id=0x%x", id)} })
}

// OpenWindow opens a window running cmd in the board's Ghostty, found by its
// tty, and returns an empty Ref, as OpenTab does. The desktop places it.
func (l Linux) OpenWindow(ctx context.Context, board terminal.Ref, cmd terminal.Command) (terminal.Ref, error) {
	return l.open(ctx, board, cmd, func(uint64) []string { return []string{"+new-window"} })
}

// open runs ghostty with action's arguments, for the board's surface, then cmd.
func (l Linux) open(ctx context.Context, board terminal.Ref, cmd terminal.Command, action func(surface uint64) []string) (terminal.Ref, error) {
	argv, err := cmd.Argv()
	if err != nil {
		return terminal.Ref{}, err
	}
	id, err := l.surface(ctx, ttyOf(board))
	if err != nil {
		return terminal.Ref{}, err
	}
	if _, err := l.c.Run(ctx, l.c.Env, slices.Concat(action(id), []string{"-e"}, argv)...); err != nil {
		return terminal.Ref{}, terminal.CLIFailed(app, "ghostty", err)
	}
	return terminal.Ref{}, nil
}

// surface is the id of the terminal on tty, in the Ghostty on the bus.
func (l Linux) surface(ctx context.Context, tty string) (uint64, error) {
	if !model.ValidTTY(tty) {
		return 0, fmt.Errorf("%s, with no tty to find its terminal by: %w", app, terminal.ErrNotFound)
	}
	owner, err := l.c.Bus.Owner(ctx)
	if err != nil {
		return 0, err
	}
	named, err := l.c.Surface(owner, tty)
	if err != nil {
		return 0, fmt.Errorf("look for %s's terminal on %s: %w: %w", app, tty, terminal.ErrFailed, err)
	}
	hex, prefixed := strings.CutPrefix(named, "0x")
	id, err := strconv.ParseUint(hex, 16, 64)
	if !prefixed || err != nil {
		return 0, fmt.Errorf("the %s on the session bus has no terminal attn can name on %s: %w", app, tty, terminal.ErrNotFound)
	}
	return id, nil
}
