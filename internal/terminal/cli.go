package terminal

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/procutil"
)

// Bounds on one call to a terminal app's command, which answers in
// milliseconds over the app's socket.
const (
	cliTimeout = 3 * time.Second
	cliOutput  = 4 << 20
)

// CLI runs a terminal app's command (kitten, wezterm) with args, env added to
// the few variables any process expects, and returns its stdout: RunCLI, or a
// test's fake.
type CLI func(ctx context.Context, env []string, args ...string) ([]byte, error)

// CLIError is a call to a terminal app's command that failed in a way attn
// doesn't know: which command, and its exit status and output, which a toast
// never shows.
type CLIError struct {
	Command string
	Exit    *procutil.ExitError
}

func (e *CLIError) Error() string { return e.Command + ": " + e.Exit.Error() }

func (e *CLIError) Unwrap() error { return e.Exit }

// RunCLI is the CLI at path, run directly, with no shell; "" is none
// installed. The board's own window is left out of its environment: a call
// names the one it is about.
func RunCLI(path string) CLI {
	return func(ctx context.Context, env []string, args ...string) ([]byte, error) {
		if path == "" {
			return nil, fs.ErrNotExist
		}
		return procutil.Run(ctx, procutil.Cmd{
			Path: path, Args: args, Env: append(plainEnv(os.Environ()), env...),
			Timeout: cliTimeout, MaxStdout: cliOutput, MaxStderr: cliOutput,
		})
	}
}

// plainEnv keeps of env what any process expects.
func plainEnv(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		switch name {
		case "HOME", "USER", "LOGNAME", "PATH", "TMPDIR", "LANG", "XDG_RUNTIME_DIR", "XDG_CONFIG_HOME", "DISPLAY", "WAYLAND_DISPLAY":
			return false
		}
		return !strings.HasPrefix(name, "LC_")
	})
}

// FindCLI is the first of paths that is a program, else name on PATH, else "".
func FindCLI(name string, lookPath func(string) (string, error), paths ...string) string {
	for _, path := range paths {
		if info, err := os.Stat(path); err == nil && filepath.IsAbs(path) && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return path
		}
	}
	if path, err := lookPath(name); err == nil && filepath.IsAbs(path) {
		return path
	}
	return ""
}

// CLIFailed words err, a call to app's command that failed: it isn't there,
// or it failed in a way its adapter doesn't know.
func CLIFailed(app, command string, err error) error {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, exec.ErrNotFound) {
		return fmt.Errorf("%s's %s isn't there: %w: %w", app, command, ErrCantOpen, err)
	}
	if exit, ok := errors.AsType[*procutil.ExitError](err); ok {
		err = &CLIError{Command: command, Exit: exit}
	}
	return fmt.Errorf("ask %s: %w: %w", app, ErrFailed, err)
}

// CLISaid reports whether err is a command's failure that said any of words.
func CLISaid(err error, words ...string) bool {
	exit, ok := errors.AsType[*procutil.ExitError](err)
	return ok && slices.ContainsFunc(words, func(w string) bool { return strings.Contains(exit.Stderr, w) })
}
