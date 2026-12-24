package platform

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"syscall"
)

// ProcArgs returns the argv pid was started with, from /proc/<pid>/cmdline.
// Only this user's processes are read (else ErrNotPermitted), and a
// process that wrote over its arguments gives ErrArgsOverwritten.
func ProcArgs(pid int) ([]string, error) {
	argv, err := procFile(pid, "cmdline")
	switch {
	case err != nil:
		return nil, err
	case overwritten(argv):
		return nil, fmt.Errorf("pid %d: %w", pid, ErrArgsOverwritten)
	}
	return argv, nil
}

// ProcEnv returns the environment pid was started with, from
// /proc/<pid>/environ, for this user's processes only (else
// ErrNotPermitted). It is ErrNoEnv when empty (an unreaped zombie).
// Callers compare values and drop them; they are never kept, logged or
// shown.
func ProcEnv(pid int) ([]string, error) {
	env, err := procFile(pid, "environ")
	switch {
	case err != nil:
		return nil, err
	case len(env) == 0:
		return nil, fmt.Errorf("pid %d: %w", pid, ErrNoEnv)
	}
	return env, nil
}

// ProcVar returns the value that variable name had in the environment pid was
// started with, "" where it wasn't set, with ProcEnv's errors.
func ProcVar(pid int, name string) (string, error) {
	env, err := ProcEnv(pid)
	return lookup(env, name), err
}

// procFile returns the NUL-separated strings of /proc/<pid>/<name>, after
// checking the process is this user's.
func procFile(pid int, name string) ([]string, error) {
	dir := "/proc/" + strconv.Itoa(pid)
	info, err := os.Stat(dir)
	if err != nil {
		return nil, procErr(pid, err)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Getuid() {
		return nil, fmt.Errorf("pid %d: %w", pid, ErrNotPermitted)
	}
	b, err := os.ReadFile(dir + "/" + name)
	if err != nil {
		return nil, procErr(pid, err)
	}
	return splitNUL(b), nil
}

// procErr maps an error reading pid's /proc to attn's errors.
func procErr(pid int, err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ESRCH):
		return fmt.Errorf("pid %d: %w", pid, ErrNoProcess)
	case errors.Is(err, fs.ErrPermission):
		return fmt.Errorf("pid %d: %w", pid, ErrNotPermitted)
	}
	return fmt.Errorf("read process %d: %w", pid, err)
}
