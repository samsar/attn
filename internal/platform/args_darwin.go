package platform

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// ProcArgs returns the argv pid was started with, from KERN_PROCARGS2.
// Only this user's processes are read (else ErrNotPermitted), and a
// process that wrote over its arguments gives ErrArgsOverwritten.
func ProcArgs(pid int) ([]string, error) {
	argv, _, err := procArgs(pid)
	switch {
	case err != nil:
		return nil, err
	case overwritten(argv):
		return nil, fmt.Errorf("pid %d: %w", pid, ErrArgsOverwritten)
	}
	return argv, nil
}

// ProcEnv returns the environment pid was started with, for this user's
// processes only (else ErrNotPermitted). It is ErrNoEnv when the record
// holds none: Apple's own programs, whose environment the kernel hides,
// and processes that wrote over their arguments, after which the record no
// longer locates the environment. Callers compare values and drop them;
// they are never kept, logged or shown.
func ProcEnv(pid int) ([]string, error) {
	argv, env, err := procArgs(pid)
	switch {
	case err != nil:
		return nil, err
	case overwritten(argv), len(env) == 0:
		return nil, fmt.Errorf("pid %d: %w", pid, ErrNoEnv)
	}
	return env, nil
}

// ProcVar returns the value that variable name had in the environment pid was
// started with, "" where it wasn't set, with ProcEnv's errors. It is read too
// of a process that wrote a title over its arguments.
func ProcVar(pid int, name string) (string, error) {
	buf, err := procRecord(pid)
	if err != nil {
		return "", err
	}
	argv, env, err := parseProcArgs(buf)
	if err != nil {
		return "", fmt.Errorf("read the arguments of process %d: %w", pid, err)
	}
	if overwritten(argv) {
		env = envPastTitle(buf)
	}
	if len(env) == 0 {
		return "", fmt.Errorf("pid %d: %w", pid, ErrNoEnv)
	}
	return lookup(env, name), nil
}

// procArgs reads pid's arguments and environment.
func procArgs(pid int) (argv, env []string, err error) {
	buf, err := procRecord(pid)
	if err != nil {
		return nil, nil, err
	}
	argv, env, err = parseProcArgs(buf)
	if err != nil {
		return nil, nil, fmt.Errorf("read the arguments of process %d: %w", pid, err)
	}
	return argv, env, nil
}

// procRecord reads pid's KERN_PROCARGS2 record after checking its owner: the
// kernel refuses another user's process with the same error as a missing
// pid.
func procRecord(pid int) ([]byte, error) {
	p, err := ProcInfo(pid)
	if err != nil {
		return nil, err
	}
	if p.UID != os.Getuid() {
		return nil, fmt.Errorf("pid %d: %w", pid, ErrNotPermitted)
	}
	buf, err := unix.SysctlRaw("kern.procargs2", pid)
	switch {
	case errors.Is(err, unix.EINVAL), errors.Is(err, unix.ESRCH):
		// It ended after ProcInfo.
		return nil, fmt.Errorf("pid %d: %w", pid, ErrNoProcess)
	case err != nil:
		return nil, fmt.Errorf("read the arguments of process %d: %w", pid, err)
	}
	return buf, nil
}
