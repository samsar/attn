package ghostty

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"testing"

	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/terminal"
)

const (
	boardTTY = "/dev/pts/4"
	agentTTY = "/dev/pts/5"
)

// desktop is a session bus whose Ghostty is process 100, with a terminal on
// each tty of surfaces, and its command; it records what it was asked.
type desktop struct {
	ownerErr, presentErr, lookErr, runErr error
	surfaces                              map[string]string
	presented                             []uint64
	ran                                   [][]string
	env                                   []string
}

func (d *desktop) Owner(context.Context) (int, error) { return 100, d.ownerErr }

func (d *desktop) Present(_ context.Context, surface uint64) error {
	d.presented = append(d.presented, surface)
	return d.presentErr
}

func (d *desktop) adapter() Linux {
	return NewLinux(LinuxConfig{
		Bus: d, Env: []string{"DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus"},
		Run: func(_ context.Context, env []string, args ...string) ([]byte, error) {
			d.ran, d.env = append(d.ran, args), env
			return nil, d.runErr
		},
		Surface: func(ghostty int, tty string) (string, error) {
			if ghostty != 100 {
				return "", fmt.Errorf("asked of process %d", ghostty)
			}
			return d.surfaces[tty], d.lookErr
		},
	})
}

func twoTerminals() *desktop {
	return &desktop{surfaces: map[string]string{boardTTY: "0xa67f0ecf7f97dde5", agentTTY: "0x1f"}}
}

// The terminal on the agent's tty is presented by its surface id. A terminal
// that can't be named is ErrNotFound with nothing asked of Ghostty, which would
// report success.
func TestLinuxFocus(t *testing.T) {
	d := twoTerminals()
	if id, err := d.adapter().Focus(t.Context(), terminal.Ref{TTY: agentTTY, ID: "another app's"}); id != "" || err != nil {
		t.Errorf("%q, %v", id, err)
	}
	if !slices.Equal(d.presented, []uint64{0x1f}) {
		t.Errorf("presented %#x", d.presented)
	}
	if d.adapter().CanFocus(terminal.Ref{ID: "0x1f", Title: "t", Cwd: "/a"}) || !d.adapter().CanFocus(terminal.Ref{TTY: agentTTY}) {
		t.Error("finds a terminal by something other than its tty")
	}

	notOnBus := fmt.Errorf("no Ghostty: %w", terminal.ErrNotFound)
	for _, tt := range []struct {
		name string
		d    desktop
		tty  string
		want error
	}{
		{"no tty", desktop{}, "", terminal.ErrNotFound},
		{"a tty of another terminal's, or of a Ghostty before 1.4", desktop{}, "/dev/pts/9", terminal.ErrNotFound},
		{"an id that isn't one", desktop{surfaces: map[string]string{agentTTY: "0xzz"}}, agentTTY, terminal.ErrNotFound},
		{"an id with no 0x", desktop{surfaces: map[string]string{agentTTY: "31"}}, agentTTY, terminal.ErrNotFound},
		{"no Ghostty on the bus", desktop{ownerErr: notOnBus}, agentTTY, terminal.ErrNotFound},
		{"the process table unread", desktop{lookErr: errors.New("read /proc")}, agentTTY, terminal.ErrFailed},
	} {
		_, err := tt.d.adapter().Focus(t.Context(), terminal.Ref{TTY: tt.tty})
		if !errors.Is(err, tt.want) || len(tt.d.presented) != 0 || tt.d.adapter().Drives(t.Context(), tt.tty) {
			t.Errorf("%s: %v, presented %#x; want %v, nothing", tt.name, err, tt.d.presented, tt.want)
		}
	}
	d.presentErr = terminal.ErrFailed
	if _, err := d.adapter().Focus(t.Context(), terminal.Ref{TTY: agentTTY}); !errors.Is(err, terminal.ErrFailed) {
		t.Errorf("Ghostty refusing: %v", err)
	}
}

// A tab opens in the window of the board's own terminal, running attn by its
// arguments, each its own, with the session bus's address in the command's
// environment. Where the board's terminal isn't found nothing runs.
func TestLinuxOpenTab(t *testing.T) {
	d := twoTerminals()
	cmd := terminal.Command{Attn: "/My Tools/attn", Verb: terminal.Attach, ID: "a-0123456789ab"}
	ref, err := d.adapter().OpenTab(t.Context(), terminal.Ref{TTY: boardTTY}, cmd)
	want := []string{"+new-tab", "--surface-id=0xa67f0ecf7f97dde5", "-e", "/My Tools/attn", "attach", "a-0123456789ab"}
	if err != nil || ref != (terminal.Ref{}) || len(d.ran) != 1 || !slices.Equal(d.ran[0], want) {
		t.Errorf("%+v, %v, ran %q; want %q", ref, err, d.ran, want)
	}
	if !slices.Equal(d.env, []string{"DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus"}) {
		t.Errorf("env %q", d.env)
	}

	for _, tt := range []struct {
		name string
		tty  string
		cmd  terminal.Command
		err  error
		want error
		ran  int
	}{
		{"the board elsewhere", "/dev/pts/9", cmd, nil, terminal.ErrNotFound, 0},
		{"not a command of attn's", boardTTY, terminal.Command{Attn: "/a/attn", Verb: "rm", ID: "a-0123456789ab"}, nil, nil, 0},
		{"no ghostty command", boardTTY, cmd, fs.ErrNotExist, terminal.ErrCantOpen, 1},
		{"ghostty failing", boardTTY, cmd, &procutil.ExitError{Code: 1}, terminal.ErrFailed, 1},
	} {
		d := twoTerminals()
		d.runErr = tt.err
		_, err := d.adapter().OpenTab(t.Context(), terminal.Ref{TTY: tt.tty}, tt.cmd)
		if err == nil || tt.want != nil && !errors.Is(err, tt.want) || len(d.ran) != tt.ran {
			t.Errorf("%s: %v, ran %q; want %v", tt.name, err, d.ran, tt.want)
		}
	}
}

// A window opens in the same Ghostty, and only once the board is found there:
// elsewhere Ghostty would open one all the same, or start.
func TestLinuxOpenWindow(t *testing.T) {
	d := twoTerminals()
	cmd := terminal.Command{Attn: "/My Tools/attn", Verb: terminal.Attach, ID: "a-0123456789ab", Beside: boardTTY}
	ref, err := d.adapter().OpenWindow(t.Context(), terminal.Ref{TTY: boardTTY}, cmd)
	want := []string{"+new-window", "-e", "/My Tools/attn", "attach", "--beside", boardTTY, "a-0123456789ab"}
	if err != nil || ref != (terminal.Ref{}) || len(d.ran) != 1 || !slices.Equal(d.ran[0], want) {
		t.Errorf("%+v, %v, ran %q; want %q", ref, err, d.ran, want)
	}
	d = twoTerminals()
	if _, err := d.adapter().OpenWindow(t.Context(), terminal.Ref{TTY: "/dev/pts/9"}, cmd); !errors.Is(err, terminal.ErrNotFound) || len(d.ran) != 0 {
		t.Errorf("the board elsewhere: %v, ran %q", err, d.ran)
	}
}

// It opens windows, not splits, and is found by tty.
func TestLinuxOpensTabsAndWindows(t *testing.T) {
	var l any = Linux{}
	if _, ok := l.(terminal.WindowOpener); !ok {
		t.Error("opens no tabs and windows")
	}
	if _, ok := l.(terminal.Splitter); ok {
		t.Error("opens splits")
	}
	if _, ok := l.(terminal.TTYFinder); !ok {
		t.Error("isn't found by tty")
	}
}
