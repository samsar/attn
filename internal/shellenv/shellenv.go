// Package shellenv reads the user's login shell environment, as a new
// terminal tab would start with. Agents attn resumes without a user shell
// run in it.
package shellenv

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/procutil"
)

const (
	// timeout bounds the shell: a normal profile loads well under a second,
	// and one this slow is stuck waiting on something (a prompt, a network
	// mount).
	timeout = 5 * time.Second
	// maxOutput caps the shell's output: the environment plus whatever the
	// profile prints first.
	maxOutput = 1 << 20
)

// ErrNoShell means neither SHELL nor the user's account names a shell.
var ErrNoShell = errors.New("SHELL doesn't name your login shell")

// Run runs a command, like procutil.Run.
type Run func(context.Context, procutil.Cmd) ([]byte, error)

// Login returns the environment the user's login shell starts with. It
// runs shell as a login, interactive shell, as a terminal tab does, so it
// reads every profile file (zsh reads .zshrc only when interactive), with
// base as its inherited environment. No terminal is attached: profile
// output is skipped, and a profile waiting for input gets none. The
// command is constant, with no attn values, and the environment starts
// after a random marker. A helper the profile started that holds the
// output open is ignored, since the environment was printed by then.
func Login(ctx context.Context, run Run, shell string, base []string) ([]string, error) {
	if !filepath.IsAbs(shell) {
		return nil, fmt.Errorf("%w (%q): attn runs it to start agents in your environment", ErrNoShell, shell)
	}
	// A marker no profile prints by chance; what follows it is the
	// environment.
	marker := "attn-env-" + rand.Text() + ":"
	// printf and exec work in every shell attn may meet (zsh, bash, fish, sh);
	// env -0 ends each variable with a NUL, keeping values with line breaks
	// whole.
	command := "printf '%s' " + marker + "; exec /usr/bin/env -0"
	out, err := run(ctx, procutil.Cmd{
		Path: shell, Args: []string{"-l", "-i", "-c", command}, Env: append(slices.Clip(base), "SHELL="+shell), Dir: home(base),
		Timeout: timeout, MaxStdout: maxOutput, MaxStderr: 64 << 10,
	})
	if err != nil && !errors.Is(err, procutil.ErrOutputLeftOpen) {
		return nil, fmt.Errorf("start your login shell, %s: %w", shell, err)
	}
	_, after, ok := bytes.Cut(out, []byte(marker))
	if !ok {
		return nil, fmt.Errorf("your login shell, %s, didn't say its environment", shell)
	}
	// Anything after the last NUL is a helper's output, not the environment.
	after = after[:bytes.LastIndexByte(after, 0)+1]
	var env []string
	for kv := range strings.SplitSeq(string(after), "\x00") {
		if name, _, ok := strings.Cut(kv, "="); ok && name != "" {
			env = append(env, kv)
		}
	}
	if len(env) == 0 {
		return nil, fmt.Errorf("your login shell, %s, said no environment", shell)
	}
	return env, nil
}

// Shell returns the user's login shell: SHELL from base, or, when that is
// unset (a daemon launchd started), the account's shell from the macOS
// directory (dscl) for user name.
func Shell(ctx context.Context, run Run, base []string, name string) (string, error) {
	if shell := lookup(base, "SHELL"); filepath.IsAbs(shell) {
		return shell, nil
	}
	out, err := run(ctx, procutil.Cmd{
		Path: "/usr/bin/dscl", Args: []string{".", "-read", "/Users/" + name, "UserShell"},
		Timeout: timeout, MaxStdout: 64 << 10, MaxStderr: 64 << 10,
	})
	if err != nil {
		return "", fmt.Errorf("%w, and attn can't read your account's: %w", ErrNoShell, err)
	}
	shell, ok := strings.CutPrefix(strings.TrimSpace(string(out)), "UserShell:")
	if shell = strings.TrimSpace(shell); !ok || !filepath.IsAbs(shell) {
		return "", fmt.Errorf("%w, nor does your account", ErrNoShell)
	}
	return shell, nil
}

// UserName is this process's user name, from its account, or USER when
// that can't be read.
func UserName() string {
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return os.Getenv("USER")
}

// home is HOME from base, where a login shell starts; "" means the
// caller's directory.
func home(base []string) string { return lookup(base, "HOME") }

func lookup(env []string, name string) string {
	for _, kv := range slices.Backward(env) {
		if value, ok := strings.CutPrefix(kv, name+"="); ok {
			return value
		}
	}
	return ""
}
