package locate

import (
	"errors"
	"time"

	"github.com/samsar/attn/internal/platform"
)

// Shell is the shell a user-started session runs under in its tab: the
// process that ran it as its own job, by pid and start time. It is zero
// when there is none, as for a session a wrapper ran in its own process
// group, which ends with it.
type Shell struct {
	PID   int
	Start time.Time
}

// Shells finds the shell a process runs under, and whether that shell is
// back at its prompt, from the kernel's process table; Proc reads one
// process (platform.ProcInfo, or a test's fake). The board's command gives
// the board one, as it gives it Process, so the board never reads the
// process table itself.
type Shells struct {
	Proc func(int) (platform.Proc, error)
}

// Of returns the shell pid runs under: its parent, on the same terminal,
// when pid's process group differs from its parent's (the job a
// job-control shell, as every interactive one is, makes of each command).
// Otherwise it returns zero: a wrapper's process group, which a script
// running Claude shares, ends with it and leaves no prompt behind.
func (s Shells) Of(pid int) (Shell, error) {
	p, err := s.Proc(pid)
	if err != nil {
		return Shell{}, err
	}
	if p.PPID <= 1 || p.TTY == "" {
		return Shell{}, nil
	}
	parent, err := s.Proc(p.PPID)
	switch {
	case errors.Is(err, platform.ErrNoProcess):
		return Shell{}, nil
	case err != nil:
		return Shell{}, err
	case parent.PGID == p.PGID || parent.TTY != p.TTY:
		return Shell{}, nil
	}
	return Shell{PID: parent.PID, Start: parent.Start}, nil
}

// AtPrompt reports whether sh is back at its prompt: it still runs as the
// same process and leads the foreground process group of its terminal,
// the one keys go to, so no command of its runs in its place.
func (s Shells) AtPrompt(sh Shell) (bool, error) {
	if sh.PID <= 0 {
		return false, nil
	}
	p, err := s.Proc(sh.PID)
	switch {
	case errors.Is(err, platform.ErrNoProcess):
		return false, nil
	case err != nil:
		return false, err
	}
	return p.Start.Equal(sh.Start) && p.TPGID == p.PGID && p.PGID == p.PID, nil
}
