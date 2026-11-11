package shellenv

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/procutil"
)

// fakeShell is a login shell in dir that prints noise before its command,
// sets variables as a profile would, runs its command through sh, and
// records how it was started.
func fakeShell(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "fakesh")
	script := `#!/bin/sh
printf '%s\n' "$*" > "$(dirname "$0")/argv"
echo "welcome back, profile output here"
printf 'attn-env-NOT-THE-MARKER:'
export FROM_PROFILE='set by the profile'
export MULTILINE='one
two'
exec /bin/sh -c "$4"
`
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// The environment is what the shell has after its profile: inherited plus
// profile-set values, a value with a line break kept whole, profile output
// skipped. The shell starts as a login, interactive shell in the home
// directory.
func TestLogin(t *testing.T) {
	dir := t.TempDir()
	shell := fakeShell(t, dir)
	base := []string{"HOME=" + dir, "PATH=/usr/bin:/bin", "INHERITED=yes"}
	env, err := Login(t.Context(), procutil.Run, shell, base)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"INHERITED=yes", "FROM_PROFILE=set by the profile", "MULTILINE=one\ntwo", "HOME=" + dir, "SHELL=" + shell} {
		if !slices.Contains(env, want) {
			t.Errorf("the environment lacks %q: %q", want, env)
		}
	}
	for _, kv := range env {
		if strings.Contains(kv, "welcome back") || strings.Contains(kv, "NOT-THE-MARKER") {
			t.Errorf("what the profile printed reached the environment: %q", kv)
		}
	}
	argv, err := os.ReadFile(filepath.Join(dir, "argv"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(argv), "-l -i -c printf '%s' attn-env-") || !strings.HasSuffix(string(argv), "; exec /usr/bin/env -0\n") {
		t.Errorf("the shell was started with %q", argv)
	}
}

// The system sh as a login shell, in a test home: inherited values pass
// through.
func TestLoginSystemShell(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".profile"), []byte("export FROM_PROFILE=yes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := []string{"HOME=" + dir, "PATH=/usr/bin:/bin", "INHERITED=yes"}
	env, err := Login(t.Context(), procutil.Run, "/bin/sh", base)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"INHERITED=yes", "FROM_PROFILE=yes"} {
		if !slices.Contains(env, want) {
			t.Errorf("the environment lacks %q", want)
		}
	}
}

// No shell, a failing one, one that prints nothing after the marker, and
// one that never prints it: each is an error naming the shell.
func TestLoginFails(t *testing.T) {
	if _, err := Login(t.Context(), procutil.Run, "", nil); !errors.Is(err, ErrNoShell) {
		t.Errorf("no SHELL: %v, want ErrNoShell", err)
	}
	if _, err := Login(t.Context(), procutil.Run, "zsh", nil); !errors.Is(err, ErrNoShell) {
		t.Errorf("a SHELL that isn't a path: %v, want ErrNoShell", err)
	}
	boom := errors.New("exit status 1: no such file")
	for name, run := range map[string]func(context.Context, procutil.Cmd) ([]byte, error){
		"fails": func(context.Context, procutil.Cmd) ([]byte, error) { return nil, boom },
		"no marker": func(context.Context, procutil.Cmd) ([]byte, error) {
			return []byte("HOME=/Users/test\x00"), nil
		},
		"nothing after it": func(_ context.Context, c procutil.Cmd) ([]byte, error) {
			marker := strings.Fields(c.Args[3])[2]
			return []byte(marker), nil
		},
	} {
		if _, err := Login(t.Context(), run, "/bin/zsh", nil); err == nil || !strings.Contains(err.Error(), "/bin/zsh") {
			t.Errorf("%s: %v, want an error naming the shell", name, err)
		}
	}
}

// A helper the profile started keeps the shell's output open past its
// end: the environment printed before then is used, the helper's later
// output isn't, and no environment is still an error.
func TestLoginOutputLeftOpen(t *testing.T) {
	leftOpen := func(out string) Run {
		return func(_ context.Context, c procutil.Cmd) ([]byte, error) {
			marker := strings.TrimSuffix(strings.Fields(c.Args[3])[2], ";")
			return []byte("profile says hi\n" + marker + out), fmt.Errorf("%w for 1s", procutil.ErrOutputLeftOpen)
		}
	}
	env, err := Login(t.Context(), leftOpen("HOME=/Users/test\x00PATH=/bin\x00helper=says this"), "/bin/zsh", nil)
	if err != nil || !slices.Equal(env, []string{"HOME=/Users/test", "PATH=/bin"}) {
		t.Errorf("Login = %q, %v; want the environment, without what the helper printed", env, err)
	}
	if _, err := Login(t.Context(), leftOpen(""), "/bin/zsh", nil); err == nil || !strings.Contains(err.Error(), "said no environment") {
		t.Errorf("nothing printed: %v, want an error", err)
	}
}

// The shell is the last SHELL in the environment; with none, or one that
// isn't a path, the account's shell from the macOS directory; else an
// error.
func TestShell(t *testing.T) {
	var asked []string
	account := func(out string, err error) Run {
		return func(_ context.Context, c procutil.Cmd) ([]byte, error) {
			asked = append([]string{c.Path}, c.Args...)
			return []byte(out), err
		}
	}
	never := account("", errors.New("not asked"))
	if got, err := Shell(t.Context(), never, []string{"SHELL=/bin/bash", "PATH=/bin", "SHELL=/bin/zsh"}, "test"); err != nil || got != "/bin/zsh" {
		t.Errorf("Shell = %q, %v", got, err)
	}
	for _, base := range [][]string{{"PATH=/bin"}, {"SHELL=zsh"}} {
		asked = nil
		got, err := Shell(t.Context(), account("UserShell: /opt/homebrew/bin/fish\n", nil), base, "test")
		if err != nil || got != "/opt/homebrew/bin/fish" || !slices.Equal(asked, []string{"/usr/bin/dscl", ".", "-read", "/Users/test", "UserShell"}) {
			t.Errorf("%q: Shell = %q, %v, asked %q; want the account's", base, got, err, asked)
		}
	}
	for name, run := range map[string]Run{
		"can't read it": account("", errors.New("exit status 56: no such user")),
		"no shell":      account("No such key: UserShell\n", nil),
		"not a path":    account("UserShell: zsh\n", nil),
	} {
		if _, err := Shell(t.Context(), run, nil, "test"); !errors.Is(err, ErrNoShell) {
			t.Errorf("%s: %v, want ErrNoShell", name, err)
		}
	}
}
