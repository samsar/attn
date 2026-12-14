package tty

import (
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

// noKey is the character of a terminal's special key that no key types.
const noKey = 0xff

// noStopKeys has modes' keys stop nothing: ctrl+z and ctrl+y.
func noStopKeys(modes *unix.Termios) { modes.Cc[unix.VSUSP], modes.Cc[unix.VDSUSP] = noKey, noKey }

// readEnd is TIOCFLUSH's argument for the input alone, <sys/fcntl.h>'s FREAD.
const readEnd = 1

// DiscardInput discards what was typed at terminal fd and not read yet.
func DiscardInput(fd uintptr) error {
	return os.NewSyscallError("TIOCFLUSH", unix.IoctlSetPointerInt(int(fd), unix.TIOCFLUSH, readEnd))
}

// The call behind pthread_sigmask (<sys/syscall.h>, <sys/signal.h>). Without
// cgo, attn makes the system call itself.
const (
	sysPthreadSigmask = 329 // SYS___pthread_sigmask
	sigBlock          = 1   // SIG_BLOCK
	sigSetmask        = 3   // SIG_SETMASK
)

// blockTTOU blocks SIGTTOU on the calling thread, until restore.
func blockTTOU() (restore func() error, err error) {
	set, old := uint32(1)<<(unix.SIGTTOU-1), uint32(0)
	if err := threadSigmask(sigBlock, &set, &old); err != nil {
		return nil, err
	}
	return func() error { return threadSigmask(sigSetmask, &old, nil) }, nil
}

func threadSigmask(how uintptr, set, old *uint32) error {
	_, _, errno := unix.RawSyscall(sysPthreadSigmask, how,
		uintptr(unsafe.Pointer(set)), uintptr(unsafe.Pointer(old))) //nolint:gosec // G103: the kernel reads and fills a sigset_t, 32 bits, as pthread_sigmask has it do
	if errno != 0 {
		return os.NewSyscallError("pthread_sigmask", errno)
	}
	return nil
}
