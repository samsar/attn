//go:build unix

package platform

import (
	"errors"
	"fmt"
	"syscall"
)

// Signal sends sig to pid alone, never its group, returning ErrNoProcess
// for a missing pid. Callers first check by start time that pid is the
// process they mean.
func Signal(pid int, sig syscall.Signal) error {
	err := syscall.Kill(pid, sig)
	switch {
	case errors.Is(err, syscall.ESRCH):
		return fmt.Errorf("pid %d: %w", pid, ErrNoProcess)
	case errors.Is(err, syscall.EPERM):
		return fmt.Errorf("pid %d: %w", pid, ErrNotPermitted)
	case err != nil:
		return fmt.Errorf("signal process %d: %w", pid, err)
	}
	return nil
}
