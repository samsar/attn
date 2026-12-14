//go:build darwin || linux

// Package tty is the job control of a terminal the standard library and
// x/term leave out: which process group is in its foreground, and what a key
// there signals.
package tty

import (
	"errors"
	"os"
	"runtime"

	"golang.org/x/sys/unix"
)

// Foreground is the process group in the foreground of terminal fd, which
// its keys' signals go to; an error where fd isn't this process's
// controlling terminal.
func Foreground(fd uintptr) (int, error) {
	group, err := unix.IoctlGetInt(int(fd), unix.TIOCGPGRP)
	return group, os.NewSyscallError("TIOCGPGRP", err)
}

// SetForeground puts group in the foreground of terminal fd.
func SetForeground(fd uintptr, group int) error {
	return os.NewSyscallError("TIOCSPGRP", unix.IoctlSetPointerInt(int(fd), unix.TIOCSPGRP, group))
}

// FromBackground runs change, which changes the terminal this process is in
// the background of, on the goroutine it is called on. The terminal would
// stop the process for it (SIGTTOU), but not where the thread that does it
// blocks the signal. Ignoring the signal would do as well, but the process
// can't be rid of that again (os/signal's Reset leaves it ignored), and what
// it runs would inherit it.
func FromBackground(change func() error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	restore, err := blockTTOU()
	if err != nil {
		return err
	}
	return errors.Join(change(), restore())
}

// InterruptKeyAlone has ctrl+c (modes' interrupt key) be the one key that
// signals: none quits what runs there with a core dump, nor stops it. A
// process in the background isn't stopped for writing either.
func InterruptKeyAlone(modes *unix.Termios) {
	modes.Lflag |= unix.ISIG
	modes.Lflag &^= unix.TOSTOP
	modes.Cc[unix.VQUIT] = noKey
	noStopKeys(modes)
}
