package terminal

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

// The board hands its terminal to attn attach --board, by attn's path and
// an attn-made id, inheriting the board's environment, with --synced when
// the board's terminal draws in synchronized updates; never from a pane of
// attn's tmux, without attn's path, or for an id attn didn't make, each
// refused before anything runs.
func TestHereHandover(t *testing.T) {
	h := &Here{Attn: attnPath}
	if !h.InPlace() {
		t.Fatal("a board with attn's path shows no agent in its place")
	}
	for synced, want := range map[bool][]string{
		false: {attnPath, "attach", "--board", "a-0123456789ab"},
		true:  {attnPath, "attach", "--board", "--synced", "a-0123456789ab"},
	} {
		ho, err := h.Handover(t.Context(), "a-0123456789ab", synced)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(ho.cmd.Args, want) || ho.cmd.Path != attnPath || ho.cmd.Env != nil {
			t.Errorf("synced %v: runs %q in %v, want %q in the board's environment", synced, ho.cmd.Args, ho.cmd.Env, want)
		}
	}
	for name, tt := range map[string]struct {
		h       *Here
		id      string
		cantRun bool
	}{
		"in attn's own tmux":     {&Here{Attn: attnPath, InAttnTmux: true}, "a-0123456789ab", true},
		"without attn's path":    {&Here{}, "a-0123456789ab", true},
		"an id attn didn't make": {h, "a-0123456789ab; rm -rf ~", false},
	} {
		if _, err := tt.h.Handover(t.Context(), tt.id, true); err == nil || errors.Is(err, ErrCantOpen) != tt.cantRun {
			t.Errorf("%s: %v, ErrCantOpen %v", name, err, tt.cantRun)
		}
	}
}

// A restarted terminal brings the board back by running attn's path alone;
// a board in a home ATTN_HOME names, without attn's path, or run from a
// temporary build has nothing to bring it back by.
func TestHereRelaunch(t *testing.T) {
	for name, tt := range map[string]struct {
		h    *Here
		want []string
	}{
		"installed":           {&Here{Attn: attnPath}, []string{attnPath}},
		"in attn's own tmux":  {&Here{Attn: attnPath, InAttnTmux: true}, []string{attnPath}},
		"in a named home":     {&Here{Attn: attnPath, Home: "/Users/test/attn-dev"}, nil},
		"without attn's path": {&Here{}, nil},
		"go run's build":      {&Here{Attn: filepath.Join(os.TempDir(), "go-build1234", "b001", "exe", "attn")}, nil},
	} {
		if got := tt.h.Relaunch(); !slices.Equal(got, tt.want) {
			t.Errorf("%s: Relaunch = %q, want %q", name, got, tt.want)
		}
	}
}

// A handover writes the board's Before, runs attn attach on the terminal,
// and writes After, whatever attn attach did; its output (tmux's
// [detached …]) reaches the board, never the terminal. A failure reports
// its last line, without attn's "attn:" or tmux's brackets, or its exit
// status if it said nothing.
func TestHandover(t *testing.T) {
	const before, after = "\x1b[?1007l", "\x1b[?1007h"
	for _, tt := range []struct {
		name, script, stdin, said string
		exit                      int
	}{
		{"detached", `echo "[detached (from session r-0123456789ab)]"`, "", "", 0},
		{"its Claude exited", `echo "[exited]"`, "", "", 0},
		{"refused", `echo "attn: a-0123456789ab has ended: its process is gone" >&2; exit 1`, "", "a-0123456789ab has ended: its process is gone", 1},
		{"its server lost", `echo; echo "[lost server]"; exit 1`, "", "lost server", 1},
		{"the terminal its input", `read key; echo "read $key" >&2; exit 2`, "ctrl\n", "read ctrl", 2},
		{"a lot said", `i=0; while [ $i -lt 500 ]; do echo "a line of tmux's own words, said again"; i=$((i+1)); done; echo "the last" >&2; exit 1`, "", "the last", 1},
		{"nothing said", `exit 3`, "", "", 3},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := NewHandover(t.Context(), []string{"/bin/sh", "-c", tt.script})
			h.Before, h.After = before, after
			var out bytes.Buffer
			h.SetStdin(strings.NewReader(tt.stdin))
			h.SetStdout(&out)
			h.SetStderr(&out)
			err := h.Run()
			if want := before + after; out.String() != want {
				t.Errorf("wrote %q to the terminal, want %q", out.String(), want)
			}
			if len(h.said.buf) > maxSaid {
				t.Errorf("kept %d bytes of what it said", len(h.said.buf))
			}
			if tt.exit == 0 {
				if err != nil {
					t.Errorf("Run = %v", err)
				}
				return
			}
			herr, ok := errors.AsType[*HandoverError](err)
			exit, exited := errors.AsType[*exec.ExitError](err)
			if !ok || herr.Said != tt.said || !exited || exit.ExitCode() != tt.exit {
				t.Errorf("Run = %v, want what it said, %q, and exit %d", err, tt.said, tt.exit)
			}
		})
	}
}

// The board's frame (Back) is written after attn attach ends, whatever it
// did, before After, if the terminal is still the size the frame was drawn
// at; not if it was resized meanwhile, which would wrap it, nor when the
// board writes to no terminal.
func TestHandoverDrawsTheBoardBack(t *testing.T) {
	const frame, after = "\x1b[?2026h\x1b[?1049hthe board\x1b[?2026l", "\x1b[?1007h"
	for _, tt := range []struct {
		name, script string
		onTerminal   bool
		want         string
	}{
		{"its size as it was", "true", true, frame + after},
		{"attn attach failed", "exit 1", true, frame + after},
		{"resized meanwhile", "stty cols 100 rows 30", true, after},
		{"no terminal", "true", false, after},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ptmx, tty, err := pty.Open()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				ptmx.Close()
				tty.Close()
			})
			if err := pty.Setsize(ptmx, &pty.Winsize{Cols: 80, Rows: 24}); err != nil {
				t.Fatal(err)
			}
			h := NewHandover(t.Context(), []string{"/bin/sh", "-c", tt.script})
			h.After, h.Back = after, Frame{Seq: frame, W: 80, H: 24}
			out := &onTerminal{tty: tty}
			h.SetStdin(tty)
			if tt.onTerminal {
				h.SetStdout(out)
			} else {
				h.SetStdout(&out.Buffer)
			}
			if err := h.Run(); (err != nil) != (tt.script == "exit 1") {
				t.Fatalf("Run = %v", err)
			}
			if out.String() != tt.want {
				t.Errorf("wrote %q to the terminal, want %q", out.String(), tt.want)
			}
		})
	}
}

// onTerminal keeps what is written to it, standing in for the terminal
// tty, whose size it reports.
type onTerminal struct {
	bytes.Buffer
	tty *os.File
}

func (o *onTerminal) Fd() uintptr { return o.tty.Fd() }

// While attn attach starts, and after tmux lets go, the terminal turns no
// key into a signal (a ctrl+\ would kill the board) and echoes none (it
// would land on the main screen), and is restored afterwards.
func TestHandoverQuietsTheTerminal(t *testing.T) {
	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ptmx.Close()
		tty.Close()
	})
	found, err := term.GetState(tty.Fd())
	if err != nil {
		t.Fatal(err)
	}
	if found.Lflag&(unix.ISIG|unix.ECHO) != unix.ISIG|unix.ECHO {
		t.Fatalf("a new terminal without signals or echo: %#x", found.Lflag)
	}
	h := NewHandover(t.Context(), []string{"/bin/sh", "-c", "stty -a"})
	h.SetStdin(tty)
	h.SetStdout(&bytes.Buffer{})
	if err := h.Run(); err != nil {
		t.Fatal(err)
	}
	if flags := strings.Fields(string(h.said.buf)); !slices.Contains(flags, "-isig") || !slices.Contains(flags, "-echo") {
		t.Errorf("attn attach ran on a terminal with signals or echo:\n%s", h.said.buf)
	}
	after, err := term.GetState(tty.Fd())
	if err != nil {
		t.Fatal(err)
	}
	if *after != *found {
		t.Errorf("the terminal after: %+v, want as it was: %+v", *after, *found)
	}
}

// Stopping the board with a signal while attn attach runs ends it: tmux's
// client gets SIGTERM and restores the terminal as it exits.
func TestHandoverEndsWithTheBoard(t *testing.T) {
	ready := filepath.Join(t.TempDir(), "ready")
	if err := syscall.Mkfifo(ready, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	h := NewHandover(ctx, []string{"/bin/sh", "-c", `trap 'echo "[terminated]"; exit 0' TERM; echo > "$0"; while :; do sleep 0.05; done`, ready})
	h.SetStdout(&bytes.Buffer{})
	done := make(chan error, 1)
	go func() { done <- h.Run() }()
	if _, err := os.ReadFile(ready); err != nil { // returns once the trap is set
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-done:
		if herr, ok := errors.AsType[*HandoverError](err); !ok || herr.Said != "terminated" || !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v, want it told to end, as SIGTERM tells it, as the board's context was", err)
		}
	case <-time.After(handoverStop + time.Second):
		t.Fatal("attn attach ran on past the board")
	}
}

// HandoverError reports what attn attach said, and how it exited.
func TestHandoverError(t *testing.T) {
	exit := errors.New("exit status 1")
	if got := (&HandoverError{Said: "lost server", Err: exit}).Error(); got != "attn attach: exit status 1: lost server" {
		t.Errorf("Error() = %q", got)
	}
	if got := (&HandoverError{Err: exit}).Error(); got != "attn attach: exit status 1" || !errors.Is(&HandoverError{Err: exit}, exit) {
		t.Errorf("Error() = %q", got)
	}
}
