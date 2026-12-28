// Package wezterm focuses agents' panes in WezTerm, and opens tabs and splits
// there, through WezTerm's own command, wezterm cli, over the socket each
// WezTerm listens on (WEZTERM_UNIX_SOCKET), with nothing to turn on. The
// socket is named for its process, whose panes are numbered from 0, so a pane
// is known by both (model.WezTermPane). Every pane is listed with its tty.
//
// WezTerm brings a pane's tab to the front of its window, but has no command
// that brings the window to the front of the desktop's: a pane in another
// window than the board's is focused, and Focus says its window wasn't raised
// (terminal.ErrNotRaised).
package wezterm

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
	app     = "WezTerm"
	command = "wezterm"
)

// Config configures the WezTerm adapter.
type Config struct {
	// Run runs wezterm (terminal.RunCLI).
	Run terminal.CLI
	// Board is the board's own pane (model.WezTermPane), "" for a board
	// elsewhere.
	Board string
	// Dir is the folder WezTerm keeps its sockets in (Dir), "" for none.
	Dir string
}

// Terminal is the WezTerm adapter: a Terminal and an Opener.
type Terminal struct {
	c Config
}

// New returns the WezTerm adapter over c.
func New(c Config) Terminal { return Terminal{c: c} }

// Dir is the folder WezTerm keeps its sockets in: the board's own socket's,
// for a board in WezTerm, else where WezTerm puts them.
func Dir(getenv func(string) string) string {
	if socket := getenv("WEZTERM_UNIX_SOCKET"); filepath.IsAbs(socket) {
		return filepath.Dir(socket)
	}
	if run := getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(run) {
		return filepath.Join(run, "wezterm")
	}
	if home := getenv("HOME"); filepath.IsAbs(home) {
		return filepath.Join(home, ".local/share/wezterm")
	}
	return ""
}

// CanFocus reports whether ref has a pane's id, or a tty.
func (t Terminal) CanFocus(ref terminal.Ref) bool {
	_, _, byID := model.ParseWezTermPane(ref.ID)
	return t.c.Dir != "" && (byID || model.ValidTTY(ref.TTY))
}

// pane is a pane as wezterm cli lists it, and the WezTerm whose it is.
type pane struct {
	process string
	Window  int    `json:"window_id"`
	Pane    int    `json:"pane_id"`
	TTY     string `json:"tty_name"`
}

func (p pane) id() string { return model.WezTermPane(p.process, strconv.Itoa(p.Pane)) }

// Focus brings the tab of the pane with ref's id, else on ref's tty, to the
// front of its window.
func (t Terminal) Focus(ctx context.Context, ref terminal.Ref) (string, error) {
	if !t.CanFocus(ref) {
		return "", fmt.Errorf("%s, with no pane's id or tty: %w", app, terminal.ErrNotFound)
	}
	p, err := t.find(ctx, ref)
	if err != nil {
		return "", err
	}
	if _, err := t.ask(ctx, p.process, "activate-pane", "--pane-id", strconv.Itoa(p.Pane)); err != nil {
		return "", err
	}
	if !t.inBoardsWindow(ctx, p) {
		return p.id(), fmt.Errorf("%s: %w", app, terminal.ErrNotRaised)
	}
	return p.id(), nil
}

// find is the pane with ref's id, unless ref's tty says another has its
// number now, else the one on that tty.
func (t Terminal) find(ctx context.Context, ref terminal.Ref) (pane, error) {
	process, number, byID := model.ParseWezTermPane(ref.ID)
	if byID {
		panes, err := t.panes(ctx, process)
		if err != nil && !errors.Is(err, terminal.ErrNotFound) {
			return pane{}, err
		}
		for _, p := range panes {
			if strconv.Itoa(p.Pane) == number && (ref.TTY == "" || p.TTY == "" || p.TTY == ref.TTY) {
				return p, nil
			}
		}
	}
	if model.ValidTTY(ref.TTY) {
		for _, process := range t.processes() {
			panes, err := t.panes(ctx, process)
			if errors.Is(err, terminal.ErrNotFound) {
				continue // a WezTerm that is gone, its socket left
			}
			if err != nil {
				return pane{}, err
			}
			for _, p := range panes {
				if p.TTY == ref.TTY {
					return p, nil
				}
			}
		}
	}
	return pane{}, fmt.Errorf("%s has no such pane: %w", app, terminal.ErrNotFound)
}

// inBoardsWindow reports whether p is in the board's own window, which a key
// was just pressed in.
func (t Terminal) inBoardsWindow(ctx context.Context, p pane) bool {
	process, number, ok := model.ParseWezTermPane(t.c.Board)
	if !ok || process != p.process {
		return false
	}
	panes, err := t.panes(ctx, process)
	if err != nil {
		return false
	}
	for _, other := range panes {
		if strconv.Itoa(other.Pane) == number {
			return other.Window == p.Window
		}
	}
	return false
}

// maxProcesses bounds the WezTerms asked for a tty: it is nearly always one,
// and a socket left behind counts too.
const maxProcesses = 8

// processes are the WezTerms with a socket, the board's first.
func (t Terminal) processes() []string {
	var all []string
	if own, _, ok := model.ParseWezTermPane(t.c.Board); ok {
		all = append(all, own)
	}
	sockets, _ := filepath.Glob(filepath.Join(t.c.Dir, model.WezTermSocket+"*"))
	for _, socket := range sockets {
		process := strings.TrimPrefix(filepath.Base(socket), model.WezTermSocket)
		if model.WezTermPane(process, "0") != "" && (len(all) == 0 || process != all[0]) && len(all) < maxProcesses {
			all = append(all, process)
		}
	}
	return all
}

func (t Terminal) panes(ctx context.Context, process string) ([]pane, error) {
	out, err := t.ask(ctx, process, "list", "--format", "json")
	if err != nil {
		return nil, err
	}
	var panes []pane
	if err := json.Unmarshal(out, &panes); err != nil {
		return nil, fmt.Errorf("read %s's panes: %w: %w", app, terminal.ErrFailed, err)
	}
	for i := range panes {
		panes[i].process = process
	}
	return panes, nil
}

// ask runs wezterm cli on the WezTerm of process, never starting one.
func (t Terminal) ask(ctx context.Context, process string, args ...string) ([]byte, error) {
	socket := "WEZTERM_UNIX_SOCKET=" + filepath.Join(t.c.Dir, model.WezTermSocket+process)
	out, err := t.c.Run(ctx, []string{socket}, append([]string{"cli", "--no-auto-start"}, args...)...)
	switch {
	case err == nil:
		return out, nil
	case terminal.CLISaid(err, "failed to connect", "not found"):
		return nil, fmt.Errorf("%s: %w: %w", app, terminal.ErrNotFound, err)
	}
	return nil, terminal.CLIFailed(app, command, err)
}

// OpenTab opens a tab running cmd in the board's window.
func (t Terminal) OpenTab(ctx context.Context, board terminal.Ref, cmd terminal.Command) (terminal.Ref, error) {
	return t.open(ctx, board, cmd, "spawn")
}

// Split opens a pane running cmd to the right of the board's.
func (t Terminal) Split(ctx context.Context, board terminal.Ref, cmd terminal.Command) (terminal.Ref, error) {
	return t.open(ctx, board, cmd, "split-pane", "--right")
}

func (t Terminal) open(ctx context.Context, board terminal.Ref, cmd terminal.Command, how ...string) (terminal.Ref, error) {
	argv, err := cmd.Argv()
	if err != nil {
		return terminal.Ref{}, err
	}
	process, number, ok := model.ParseWezTermPane(board.ID)
	if !ok {
		return terminal.Ref{}, fmt.Errorf("%s, with no pane of the board's to open beside: %w", app, terminal.ErrNotFound)
	}
	out, err := t.ask(ctx, process, append(append(how, "--pane-id", number, "--"), argv...)...)
	if err != nil {
		return terminal.Ref{}, err
	}
	return terminal.Ref{ID: model.WezTermPane(process, strings.TrimSpace(string(out)))}, nil
}
