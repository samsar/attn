// Package kitty focuses agents' windows in kitty, and opens tabs and splits
// there, through kitty's own command, kitten @, over the socket kitty listens
// on. kitty listens only once kitty.conf says so (allow_remote_control and
// listen_on), and names its socket in every window's environment
// (KITTY_LISTEN_ON).
//
// kitty often runs as several processes, one per window of the desktop, each
// with a socket and window numbers of its own. So a window is known by its
// process and number (model.KittyWindow, from KITTY_PID and KITTY_WINDOW_ID),
// and another process's socket is the board's with that process's pid in place
// of its own: kitty puts its pid in the name of every socket listen_on names.
package kitty

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal"
)

const (
	app     = "kitty"
	command = "kitten"
)

// Config configures the kitty adapter.
type Config struct {
	// Run runs kitten (terminal.RunCLI).
	Run terminal.CLI
	// TTYOf returns a process's controlling terminal.
	TTYOf func(pid int) (string, error)
	// Board is the board's own window (model.KittyWindow), "" for a board
	// elsewhere, which knows no socket to reach kitty by.
	Board string
	// Listen is the board's KITTY_LISTEN_ON, "" while kitty doesn't listen.
	Listen string
}

// Terminal is the kitty adapter: a Terminal and an Opener.
type Terminal struct {
	c Config
}

// New returns the kitty adapter over c.
func New(c Config) Terminal { return Terminal{c: c} }

// CanFocus reports whether the board runs in kitty, and ref has a window's id
// or a tty.
func (t Terminal) CanFocus(ref terminal.Ref) bool {
	_, _, byID := model.ParseKittyWindow(ref.ID)
	return t.c.Board != "" && (byID || model.ValidTTY(ref.TTY))
}

// Focus focuses the window with ref's id, in whichever kitty has it, else the
// one on ref's tty, and brings it to the front.
func (t Terminal) Focus(ctx context.Context, ref terminal.Ref) (string, error) {
	if !t.CanFocus(ref) {
		return "", fmt.Errorf("%s, with no window's id or tty, or from outside it: %w", app, terminal.ErrNotFound)
	}
	if t.c.Listen == "" {
		return "", fmt.Errorf("%s: %w", app, terminal.ErrNotListening)
	}
	if pid, window, ok := model.ParseKittyWindow(ref.ID); ok {
		if err := t.focus(ctx, pid, window); !errors.Is(err, terminal.ErrNotFound) {
			return ref.ID, err
		}
	}
	if !model.ValidTTY(ref.TTY) {
		return "", fmt.Errorf("%s has no window %s: %w", app, ref.ID, terminal.ErrNotFound)
	}
	return t.focusTTY(ctx, ref.TTY)
}

func (t Terminal) focus(ctx context.Context, pid, window string) error {
	at, ok := t.socket(pid)
	if !ok {
		return fmt.Errorf("%s names no socket of its process %s: %w", app, pid, terminal.ErrNotFound)
	}
	_, err := t.c.Run(ctx, nil, "@", "--to", at, "focus-window", "--match", "id:"+window)
	return failed(err)
}

// socket is where the kitty of process pid listens.
func (t Terminal) socket(pid string) (string, bool) {
	own, _, _ := model.ParseKittyWindow(t.c.Board)
	if pid == own {
		return t.c.Listen, true
	}
	i := strings.LastIndex(t.c.Listen, own)
	if i < 0 || !strings.HasPrefix(t.c.Listen, "unix:") {
		return "", false
	}
	return t.c.Listen[:i] + pid + t.c.Listen[i+len(own):], true
}

// maxProcesses bounds the kittys asked for a tty, each a call of milliseconds;
// a socket left behind counts too.
const maxProcesses = 32

// processes are the kittys that listen, the board's first: those with a socket
// named as its is.
func (t Terminal) processes() []string {
	own, _, _ := model.ParseKittyWindow(t.c.Board)
	all := []string{own}
	path, ok := strings.CutPrefix(t.c.Listen, "unix:")
	i := strings.LastIndex(path, own)
	if !ok || i < 0 || !filepath.IsAbs(path) || strings.ContainsAny(path, `*?[\`) {
		return all
	}
	before, after := path[:i], path[i+len(own):]
	sockets, _ := filepath.Glob(before + "*" + after)
	for _, socket := range sockets {
		pid := strings.TrimSuffix(strings.TrimPrefix(socket, before), after)
		if pid != own && model.KittyWindow(pid, "1") != "" && len(all) < maxProcesses {
			all = append(all, pid)
		}
	}
	return all
}

// focusTTY focuses the window whose process is on tty.
func (t Terminal) focusTTY(ctx context.Context, tty string) (string, error) {
	for _, pid := range t.processes() {
		tabs, err := t.tabs(ctx, pid)
		if errors.Is(err, terminal.ErrNotFound) {
			continue // a kitty that is gone, its socket left
		}
		if err != nil {
			return "", err
		}
		for _, tab := range tabs {
			for _, w := range tab.Windows {
				if on, err := t.c.TTYOf(w.PID); err == nil && on == tty {
					n := strconv.Itoa(w.ID)
					return model.KittyWindow(pid, n), t.focus(ctx, pid, n)
				}
			}
		}
	}
	return "", fmt.Errorf("%s has no window on %s: %w", app, tty, terminal.ErrNotFound)
}

// tab is a tab of kitty's, as kitten @ ls lists it.
type tab struct {
	Layout  string `json:"layout"`
	Windows []struct {
		ID  int `json:"id"`
		PID int `json:"pid"`
	} `json:"windows"`
}

// tabs are the tabs of the kitty that is process pid.
func (t Terminal) tabs(ctx context.Context, pid string) ([]tab, error) {
	at, ok := t.socket(pid)
	if !ok {
		return nil, fmt.Errorf("%s names no socket of its process %s: %w", app, pid, terminal.ErrNotFound)
	}
	out, err := t.c.Run(ctx, nil, "@", "--to", at, "ls")
	if err := failed(err); err != nil {
		return nil, err
	}
	var listed []struct {
		Tabs []tab `json:"tabs"`
	}
	if err := json.Unmarshal(out, &listed); err != nil {
		return nil, fmt.Errorf("read %s's windows: %w: %w", app, terminal.ErrFailed, err)
	}
	var tabs []tab
	for _, window := range listed {
		tabs = append(tabs, window.Tabs...)
	}
	return tabs, nil
}

// OpenTab opens a tab running cmd in the board's window of the desktop.
func (t Terminal) OpenTab(ctx context.Context, board terminal.Ref, cmd terminal.Command) (terminal.Ref, error) {
	return t.launch(ctx, board, cmd, func(string) []string { return []string{"--type=tab"} })
}

// Split opens a window running cmd to the right of the board's. Only kitty's
// splits layout puts one there, so a tab the board has to itself takes that
// layout; one you share with it keeps its own.
func (t Terminal) Split(ctx context.Context, board terminal.Ref, cmd terminal.Command) (terminal.Ref, error) {
	return t.launch(ctx, board, cmd, func(window string) []string {
		if t.alone(ctx, window) {
			// Where your kitty.conf leaves the layout out, the window opens where
			// the tab's own layout has it.
			_, _ = t.c.Run(ctx, nil, "@", "--to", t.c.Listen, "goto-layout", "--match", "window_id:"+window, "splits")
		}
		return []string{"--type=window", "--location=vsplit", "--next-to", "id:" + window}
	})
}

// alone reports whether window is the only one of its tab, in another layout
// than splits.
func (t Terminal) alone(ctx context.Context, window string) bool {
	own, _, _ := model.ParseKittyWindow(t.c.Board)
	tabs, err := t.tabs(ctx, own)
	if err != nil {
		return false
	}
	for _, tab := range tabs {
		if len(tab.Windows) == 1 && strconv.Itoa(tab.Windows[0].ID) == window {
			return tab.Layout != "splits"
		}
	}
	return false
}

// launch opens a window of kitty's running cmd, as how says from the board's,
// and focuses it.
func (t Terminal) launch(ctx context.Context, board terminal.Ref, cmd terminal.Command, how func(window string) []string) (terminal.Ref, error) {
	argv, err := cmd.Argv()
	if err != nil {
		return terminal.Ref{}, err
	}
	pid, window, ok := model.ParseKittyWindow(board.ID)
	switch {
	case !ok:
		return terminal.Ref{}, fmt.Errorf("%s, with no window of the board's to open beside: %w", app, terminal.ErrNotFound)
	case t.c.Listen == "":
		return terminal.Ref{}, fmt.Errorf("%s: %w", app, terminal.ErrNotListening)
	}
	args := append([]string{"@", "--to", t.c.Listen, "launch", "--match", "window_id:" + window}, how(window)...)
	out, err := t.c.Run(ctx, nil, append(append(args, "--"), argv...)...)
	if err := failed(err); err != nil {
		return terminal.Ref{}, err
	}
	return terminal.Ref{ID: model.KittyWindow(pid, strings.TrimSpace(string(out)))}, nil
}

// failed words a call to kitten that failed: no such window, or a kitty that
// has gone and its socket with it, else what terminal.CLIFailed says.
func failed(err error) error {
	switch {
	case err == nil:
		return nil
	case terminal.CLISaid(err, "No matching windows", "No matching tabs", "Failed to connect"):
		return fmt.Errorf("%s: %w: %w", app, terminal.ErrNotFound, err)
	}
	return terminal.CLIFailed(app, command, err)
}
