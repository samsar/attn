package tui

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The opener is open on macOS, xdg-open on Linux where it is installed,
// and none elsewhere, each refusal saying why.
func TestOpener(t *testing.T) {
	found := func(name string) (string, error) { return "/usr/bin/" + name, nil }
	missing := func(name string) (string, error) {
		return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
	}
	for _, tt := range []struct {
		goos     string
		lookPath func(string) (string, error)
		want     string
		err      string
	}{
		{"darwin", missing, "/usr/bin/open", ""},
		{"linux", found, "/usr/bin/xdg-open", ""},
		{"linux", missing, "", "xdg-open isn't installed"},
		{"freebsd", found, "", "attn opens a browser on macOS and Linux, not freebsd"},
	} {
		got, err := opener(tt.goos, tt.lookPath)
		if got != tt.want || (err == nil) != (tt.err == "") || (err != nil && err.Error() != tt.err) {
			t.Errorf("opener(%s) = %q, %v; want %q, %q", tt.goos, got, err, tt.want, tt.err)
		}
	}
}

// An opener that exits well opened the URL; one that fails says why, from
// its stderr where it wrote one. Stand-ins take the opener's place: true,
// false, and a shell asked to run a script that isn't there.
func TestRunOpener(t *testing.T) {
	path := func(name string) string {
		p, err := exec.LookPath(name)
		if err != nil {
			t.Skipf("no %s here: %v", name, err)
		}
		return p
	}
	if err := runOpener(t.Context(), path("true"), "https://example.com"); err != nil {
		t.Errorf("an opener that exits well: %v", err)
	}
	err := runOpener(t.Context(), path("false"), "https://example.com")
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 1 || err.Error() != "false: exit status 1" {
		t.Errorf("an opener that fails quietly: %v", err)
	}
	missing := filepath.Join(t.TempDir(), "missing")
	err = runOpener(t.Context(), path("sh"), missing)
	if _, ok := errors.AsType[*exec.ExitError](err); !ok || !strings.HasPrefix(err.Error(), "sh: ") || !strings.Contains(err.Error(), "missing") ||
		strings.Contains(err.Error(), "\n") {
		t.Errorf("an opener that says why: %v", err)
	}
}
