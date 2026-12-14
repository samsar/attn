package tty

import (
	"os"

	"golang.org/x/sys/unix"
)

// noKey is the character of a terminal's special key that no key types.
const noKey = 0

// noStopKeys has modes' keys stop nothing: ctrl+z.
func noStopKeys(modes *unix.Termios) { modes.Cc[unix.VSUSP] = noKey }

// DiscardInput discards what was typed at terminal fd and not read yet.
func DiscardInput(fd uintptr) error {
	return os.NewSyscallError("TCFLSH", unix.IoctlSetInt(int(fd), unix.TCFLSH, unix.TCIFLUSH))
}

// blockTTOU blocks SIGTTOU on the calling thread, until restore.
func blockTTOU() (restore func() error, err error) {
	var set, old unix.Sigset_t
	set.Val[0] = 1 << (unix.SIGTTOU - 1)
	if err := unix.PthreadSigmask(unix.SIG_BLOCK, &set, &old); err != nil {
		return nil, os.NewSyscallError("rt_sigprocmask", err)
	}
	return func() error {
		return os.NewSyscallError("rt_sigprocmask", unix.PthreadSigmask(unix.SIG_SETMASK, &old, nil))
	}, nil
}
