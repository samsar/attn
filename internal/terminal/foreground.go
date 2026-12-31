package terminal

import (
	"errors"
	"fmt"
	"io"
	"os/exec"
	"syscall"

	"github.com/charmbracelet/x/term"
	"golang.org/x/sys/unix"

	"github.com/samsar/attn/internal/terminal/tty"
)

// A sign-in, as a login, has the board's terminal as a shell's job has it:
// in a process group of its own, in the terminal's foreground, with ctrl+c
// its signal. So ctrl+c ends one that is still connecting, when nothing reads
// the terminal yet, or that asks for a password, and never the board, which
// the terminal then doesn't signal; once a sign-in is connected, ssh reads
// the keys, and ctrl+c is Claude's. Nothing would bring back one ctrl+z
// stopped, so no other key signals; ssh has the host's terminal take the same
// keys.
//
// The terminal signals a resize to its foreground alone: Bubble Tea reads the
// size again as it takes the terminal back, and so does Run before it draws.

// foreground is the terminal fd the board is in the foreground of: its
// modes as the board lends it, and the board's process group.
type foreground struct {
	fd    uintptr
	found *term.State
	group int
	// started, unless nil, is called once what run runs has started, as pid.
	started func(pid int)
}

// foregroundOf is terminal r's foreground, if it is the board's; not where r
// is no terminal, or one the board doesn't run in, which could be lent to no
// other group.
func foregroundOf(r io.Reader) (foreground, bool) {
	f, ok := r.(interface{ Fd() uintptr })
	if !ok {
		return foreground{}, false
	}
	found, err := term.GetState(f.Fd())
	if err != nil {
		return foreground{}, false
	}
	group, err := tty.Foreground(f.Fd())
	if err != nil || group != unix.Getpgrp() {
		return foreground{}, false
	}
	return foreground{fd: f.Fd(), found: found, group: group}, true
}

// run runs cmd in the terminal's foreground until it ends, then puts the
// board back there, the terminal quiet (quiet) until loud restores it. cmd
// is in the foreground before its program begins, or it doesn't start; keys
// signal only from then on, so that none of them signals the board.
func (f foreground) run(cmd *exec.Cmd) (loud func() error, ran error) {
	q := quieted(f.found)
	// The board writes what cmd says from the background, maybe before lend:
	// under stty tostop, that would stop the board.
	q.Lflag &^= unix.TOSTOP
	if err := term.SetState(f.fd, &q); err != nil {
		return func() error { return restore(f.fd, f.found) }, fmt.Errorf("lend the board's terminal: %w", err)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Foreground: true, Ctty: int(f.fd)}
	if err := cmd.Start(); err != nil {
		return f.back(), err
	}
	if f.started != nil {
		f.started(cmd.Process.Pid)
	}
	err := tty.FromBackground(func() error { return f.lend(&q) })
	if err != nil {
		_ = cmd.Process.Signal(syscall.SIGTERM) // ctrl+c wouldn't end it
	}
	ran = errors.Join(cmd.Wait(), err)
	return f.back(), ran
}

// lend has the terminal, set as q, as what it is lent to has it: as the board
// found it, ctrl+c its one key that signals. One that has set it since, as ssh
// does once connected, keeps it so.
func (f foreground) lend(q *term.State) error {
	now, err := term.GetState(f.fd)
	if err != nil || *now != *q {
		return err
	}
	lent := *f.found
	tty.InterruptKeyAlone(&lent.Termios)
	return term.SetState(f.fd, &lent)
}

// back puts the board back in the foreground, the terminal quiet until loud
// restores the modes it was lent with.
func (f foreground) back() (loud func() error) {
	err := tty.FromBackground(func() error {
		// Quiet first, so that a ctrl+c more is no signal to the board. Where
		// that fails, so does restoring the modes, which says so.
		q := quieted(f.found)
		_ = term.SetState(f.fd, &q)
		return tty.SetForeground(f.fd, f.group)
	})
	return func() error {
		if err != nil {
			return fmt.Errorf("take the board's terminal back: %w", err)
		}
		return restore(f.fd, f.found)
	}
}
