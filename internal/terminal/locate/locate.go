// Package locate finds where a process runs: its controlling terminal, and
// the terminal app or multiplexer its process ancestry leads to, from the
// kernel's process table. The node places each run with it, and the API
// serves the result. The board's command (cmd) gives the board a function
// built on it, for the board itself and for the terminals attn's tmux
// shows a hosted run in, so the board (internal/terminal) never reads the
// process table itself.
package locate

import (
	"errors"
	"strings"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
)

// maxAncestry bounds the walk up a process's parents. A terminal app is a
// few steps up (the shell, login, iTerm2's session server), and the bound
// also stops a walk that would loop.
const maxAncestry = 32

// Place is where a process runs: its controlling terminal, and the
// terminal its ancestry leads to; each empty when attn can't tell.
type Place struct {
	TTY string
	App model.Terminal
}

// Local returns where pid runs on this machine, reading TTY only for pid
// itself and using platform.ProcBasic for the ancestor walk to skip up to 32
// unnecessary /dev stat calls.
func Local(pid int) (Place, error) {
	return processWalk(pid, platform.ProcInfo, platform.ProcBasic)
}

// TTY returns the terminal device pid runs on, on this machine, without the
// walk up its ancestors that finds the app.
func TTY(pid int) (string, error) {
	p, err := platform.ProcInfo(pid)
	return p.TTY, err
}

// Process returns where pid runs, from the kernel's process table; proc
// reads one process (platform.ProcInfo, or a test's fake). The terminal
// is the nearest known ancestor, so an agent in tmux is in tmux whatever
// app tmux's client runs in: tmux's server, the agent's ancestor, is a
// child of launchd, not of that app.
func Process(pid int, proc func(int) (platform.Proc, error)) (Place, error) {
	return processWalk(pid, proc, proc)
}

func processWalk(pid int, first, parent func(int) (platform.Proc, error)) (Place, error) {
	p, err := first(pid)
	if err != nil {
		return Place{}, err
	}
	place := Place{TTY: p.TTY}
	for range maxAncestry {
		if p.PPID <= 1 {
			break
		}
		p, err = parent(p.PPID)
		switch {
		case errors.Is(err, platform.ErrNoProcess), errors.Is(err, platform.ErrNotPermitted):
			// The parent exited while we looked, so the process now belongs to
			// launchd, with no app above it. Or this user may not see it, as
			// sshd on a Linux that hides others' processes (hidepid=1).
			return place, nil
		case err != nil:
			return Place{}, err
		}
		if place.App = appOf(p.Comm); place.App != "" {
			break
		}
	}
	return place, nil
}

// appOf returns the terminal a process is, by the kernel's name for its
// executable, or "".
func appOf(comm string) model.Terminal {
	switch {
	// iTerm2 hosts its sessions in iTermServer-<version>, which survives
	// a restart of the app.
	case comm == "iTerm2", strings.HasPrefix(comm, "iTermServer"):
		return model.TerminalITerm2
	case comm == "ghostty":
		return model.TerminalGhostty
	// Rex's server runs every pane and outlives the app (Rex Beta, whose
	// process is Rex), as tmux's server outlives its client. The rex CLI
	// shares the server's name but starts no shell.
	case comm == "rex":
		return model.TerminalRex
	case comm == "kitty":
		return model.TerminalKitty
	case comm == "wezterm-gui":
		return model.TerminalWezTerm
	case comm == "Terminal":
		return model.TerminalApple
	// VS Code's integrated terminals are children of its pty host, a
	// "Code Helper" process.
	case strings.HasPrefix(comm, "Code Helper"):
		return model.TerminalVSCode
	// On Linux tmux names its processes by role, its server
	// "tmux: server".
	case comm == "tmux", strings.HasPrefix(comm, "tmux: "):
		return model.TerminalTmux
	}
	return ""
}
