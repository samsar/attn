package platform

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
)

// lookErr maps an error met looking into pid's /proc entries, some of which go
// before the process does: of one that has ended, or begun to, they read as
// missing, or as another user's. That is ErrNoProcess here, and nothing else
// is, so a live process with no such entry, as a kernel thread has no
// executable, isn't taken for a gone one.
func lookErr(pid int, err error) error {
	ended, statErr := hasEnded(pid)
	if ended {
		return fmt.Errorf("pid %d: %w", pid, ErrNoProcess)
	}
	err = errors.Join(err, statErr)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read process %d: %w", pid, err)
	}
	return procErr(pid, err)
}

// hasEnded reports whether pid is gone, or has begun to end. What was read of
// a process before this says no was read of one still whole, but for one that
// was running a new program from another thread than its first: for a moment
// that has no files open.
//
// The flag it goes by is that of the process's first thread alone. A live
// process whose first thread has ended reads as ending for as long as its
// others run, and one that runs a new program from another thread does for a
// moment: a caller shouldn't take one reading as final.
func hasEnded(pid int) (bool, error) {
	stat, err := os.ReadFile(procPath(pid, "stat"))
	if err != nil {
		err = procErr(pid, err)
		if errors.Is(err, ErrNoProcess) {
			return true, nil
		}
		return false, err
	}
	return isExiting(stat), nil
}

// isExiting reads the flags in a process's stat. PF_EXITING is set before the
// kernel lets go of anything, and stays set until the process is reaped. The
// fields follow the name, in parentheses and itself free to hold any character.
func isExiting(stat []byte) bool {
	const (
		flags   = 6   // the field, counted from the state after the name
		exiting = 0x4 // PF_EXITING
	)
	fields := bytes.Fields(stat[bytes.LastIndexByte(stat, ')')+1:])
	if len(fields) <= flags {
		return false
	}
	n, err := strconv.ParseUint(string(fields[flags]), 10, 32)
	return err == nil && n&exiting != 0
}
