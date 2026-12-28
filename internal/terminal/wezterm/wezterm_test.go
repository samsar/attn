package wezterm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/terminal"
)

const listed = `[
	{"window_id":0,"tab_id":0,"pane_id":0,"tty_name":"/dev/pts/0"},
	{"window_id":0,"tab_id":1,"pane_id":1,"tty_name":"/dev/pts/1"},
	{"window_id":1,"tab_id":2,"pane_id":2,"tty_name":"/dev/pts/2"}]`

// weztermAt has WezTerm 24 listen in a folder where 9 left a socket behind,
// and says what it was asked last.
func weztermAt(t *testing.T, board string) (w Terminal, asked *string) {
	t.Helper()
	dir := t.TempDir()
	for _, socket := range []string{"gui-sock-9", "gui-sock-24", "sock"} {
		if err := os.WriteFile(filepath.Join(dir, socket), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	asked = new(string)
	run := func(_ context.Context, env []string, args ...string) ([]byte, error) {
		line := strings.Join(args, " ")
		if len(env) != 1 || env[0] != "WEZTERM_UNIX_SOCKET="+dir+"/gui-sock-24" {
			return nil, &procutil.ExitError{Code: 1, Stderr: "failed to connect to Socket"}
		}
		switch {
		case line == "cli --no-auto-start list --format json":
			return []byte(listed), nil
		case strings.Contains(line, " spawn "), strings.Contains(line, " split-pane "):
			*asked = line
			return []byte("7\n"), nil
		}
		*asked = line
		return nil, nil
	}
	return New(Config{Run: run, Board: board, Dir: dir}), asked
}

func TestFocus(t *testing.T) {
	for _, tt := range []struct {
		name, board string
		ref         terminal.Ref
		id          string
		err         error
	}{
		{"by its id", "wezterm:24/0", terminal.Ref{ID: "wezterm:24/1", TTY: "/dev/pts/1"}, "wezterm:24/1", nil},
		{"by its tty", "wezterm:24/0", terminal.Ref{TTY: "/dev/pts/1"}, "wezterm:24/1", nil},
		{"its number another pane's now", "wezterm:24/0", terminal.Ref{ID: "wezterm:24/0", TTY: "/dev/pts/1"}, "wezterm:24/1", nil},
		{"its WezTerm gone", "wezterm:24/0", terminal.Ref{ID: "wezterm:9/1", TTY: "/dev/pts/1"}, "wezterm:24/1", nil},
		{"in another window", "wezterm:24/0", terminal.Ref{ID: "wezterm:24/2"}, "wezterm:24/2", terminal.ErrNotRaised},
		{"from outside WezTerm", "", terminal.Ref{TTY: "/dev/pts/1"}, "wezterm:24/1", terminal.ErrNotRaised},
		{"gone", "wezterm:24/0", terminal.Ref{ID: "wezterm:24/5", TTY: "/dev/pts/5"}, "", terminal.ErrNotFound},
	} {
		w, asked := weztermAt(t, tt.board)
		id, err := w.Focus(t.Context(), tt.ref)
		if id != tt.id || !errors.Is(err, tt.err) || (tt.err == nil && err != nil) {
			t.Errorf("%s: %q, %v", tt.name, id, err)
		}
		if _, pane, ok := strings.Cut(tt.id, "/"); ok && *asked != "cli --no-auto-start activate-pane --pane-id "+pane {
			t.Errorf("%s: asked %q", tt.name, *asked)
		}
	}
}

func TestOpen(t *testing.T) {
	w, asked := weztermAt(t, "wezterm:24/0")
	cmd, board := terminal.Command{Attn: "/usr/bin/attn", Verb: terminal.Attach, ID: "a-000000000001"}, terminal.Ref{ID: "wezterm:24/0"}
	if ref, err := w.OpenTab(t.Context(), board, cmd); err != nil || ref.ID != "wezterm:24/7" || *asked != "cli --no-auto-start spawn --pane-id 0 -- /usr/bin/attn attach a-000000000001" {
		t.Errorf("a tab: %+v, %v, asked %q", ref, err, *asked)
	}
	if ref, err := w.Split(t.Context(), board, cmd); err != nil || ref.ID != "wezterm:24/7" || *asked != "cli --no-auto-start split-pane --right --pane-id 0 -- /usr/bin/attn attach a-000000000001" {
		t.Errorf("a split: %+v, %v, asked %q", ref, err, *asked)
	}
}
