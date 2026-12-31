package terminal

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/x/term"
	"golang.org/x/sys/unix"

	"github.com/samsar/attn/internal/terminal/tty"
)

// The board shows a hosted agent in its own terminal, in place of itself
// (Enter): it hands the terminal to attn attach --board, run in the
// foreground until the agent detaches (ctrl+\) or its Claude exits, then
// takes it back and redraws. Bubble Tea's Exec runs the Handover and
// restores the modes it set (alternate screen, keyboard, mouse, bracketed
// paste); the board restores its own modes and its title, since tmux
// titles the terminal after the agent's pane meanwhile (Before, After),
// and redraws its last frame the moment tmux lets go (Back) rather than
// at Bubble Tea's next frame.

// handoverStop is how long attn attach has to exit once the board is
// stopped by a signal while it runs; tmux's client restores the terminal
// as it exits on SIGTERM.
const handoverStop = 2 * time.Second

// attachWords is what a Handover runs, but for a sign-in or a login.
const attachWords = "attn attach"

// maxSaid caps what the board keeps of attn attach's and tmux's output: a
// line or two, the last saying why an attach failed.
const maxSaid = 4 << 10

// Handover runs attn attach --board on an agent or run id in the board's
// own terminal, in the foreground: Bubble Tea's Exec gives it the terminal
// (SetStdin, SetStdout), then runs it (Run). tmux draws on the terminal
// through stdin, so what attn attach and tmux print to stdout and stderr
// (why it failed; tmux's [detached …] at the end) comes to the board
// instead of the terminal's main screen, which the board left. Before and
// After are what the board writes around it: its own modes restored to the
// terminal's, then set again, with its title. Back is the board's frame at
// handover, written before After if the terminal is still the size it was
// drawn at; a terminal resized meanwhile would wrap it, so it gets only
// the board's next frame, at its new size.
//
// One that signs a harness in on a host (SignIn), or logs ssh in to one
// (Login), is the exception: what it prints is for the terminal, which shows
// it (shown). So is your editor (NewEditor), which draws on the terminal
// itself.
type Handover struct {
	Before, After string
	Back          Frame

	cmd   *exec.Cmd
	out   io.Writer
	said  said
	shown *shown // nil but for a sign-in or a login
	edits bool   // your editor
}

// Frame is the sequence that draws a whole frame on a W×H terminal.
type Frame struct {
	Seq  string
	W, H int
}

// NewHandover returns a Handover running argv, ended with ctx: tmux's
// client gets SIGTERM and handoverStop to exit.
func NewHandover(ctx context.Context, argv []string) *Handover {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // G204: attn's own path and an id attn made, run without a shell
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = handoverStop
	h := &Handover{cmd: cmd}
	cmd.Stdout, cmd.Stderr = &h.said, &h.said
	return h
}

// SetStdin gives attn attach the terminal, which tmux draws on.
func (h *Handover) SetStdin(r io.Reader) { h.cmd.Stdin = r }

// SetStdout sets the terminal, which Before and After are written to.
func (h *Handover) SetStdout(w io.Writer) {
	h.out = w
	if h.edits {
		h.cmd.Stdout = file(w)
	}
}

// SetStderr gives your editor w, and otherwise discards it: attn attach's
// output is the board's to read.
func (h *Handover) SetStderr(w io.Writer) {
	if h.edits {
		h.cmd.Stderr = file(w)
	}
}

// Run writes Before, runs attn attach until it ends, then writes Back if
// it fits and After, whatever attn attach did, keeping the terminal quiet
// meanwhile (quiet). A failure is a *HandoverError with what it said last
// and anything that failed after.
//
// What you type as attn attach ends is the board's, as a key after ctrl+\
// is meant to be. What you type as a sign-in, a login or your editor ends was
// typed at it, and is discarded: the board has keys that destroy.
func (h *Handover) Run() error {
	if err := h.write(h.Before); err != nil {
		return err
	}
	loud, ran := h.run()
	err := h.write(h.back() + h.After)
	if h.shown != nil || h.edits {
		discardTyped(h.cmd.Stdin)
	}
	err = errors.Join(err, loud())
	switch {
	case ran == nil:
		return err
	case h.shown != nil:
		return errors.Join(h.shown.failed(ran), err)
	case h.edits:
		return errors.Join(ran, err)
	}
	return errors.Join(&HandoverError{Said: h.said.last(), Err: ran}, err)
}

// run runs attn attach, or the sign-in, login or editor in the terminal's
// foreground where the board is in it, until it ends, leaving the terminal
// quiet until loud.
func (h *Handover) run() (loud func() error, ran error) {
	if h.edits {
		return h.edit()
	}
	if h.shown != nil {
		h.shown.out = h.out
		h.cmd.Stdout, h.cmd.Stderr = h.shown.streams()
		if f, ok := foregroundOf(h.cmd.Stdin); ok {
			return f.run(h.cmd)
		}
	}
	loud = quiet(h.cmd.Stdin)
	ran = h.cmd.Run()
	return loud, ran
}

// discardTyped discards what was typed at terminal r, if it is one, and not
// read yet.
func discardTyped(r io.Reader) {
	if f, ok := r.(interface{ Fd() uintptr }); ok {
		// Where it can't be, r is no terminal, or one that is gone, which loud
		// says.
		_ = tty.DiscardInput(f.Fd())
	}
}

// quiet stops the terminal r, if it is one, from turning keys into signals
// and echoing them, until the returned func restores it. Bubble Tea leaves
// it cooked for a moment while attn attach starts and after tmux lets go,
// when a ctrl+\ would kill the board (SIGQUIT) and typing would land on
// the main screen. Typing meanwhile waits for tmux, which detaches on
// ctrl+\, or for the board. If the terminal can't be set it stays as it
// was, which costs only that moment.
func quiet(r io.Reader) (loud func() error) {
	noop := func() error { return nil }
	f, ok := r.(interface{ Fd() uintptr })
	if !ok {
		return noop
	}
	found, err := term.GetState(f.Fd())
	if err != nil { // not a terminal
		return noop
	}
	q := quieted(found)
	if err := term.SetState(f.Fd(), &q); err != nil {
		return noop
	}
	return func() error { return restore(f.Fd(), found) }
}

// quieted is found with no key a signal, and none echoed.
func quieted(found *term.State) term.State {
	q := *found
	q.Lflag &^= unix.ISIG | unix.ECHO
	return q
}

// restore puts terminal fd's modes back as found.
func restore(fd uintptr, found *term.State) error {
	if err := term.SetState(fd, found); err != nil {
		return fmt.Errorf("put the board's terminal back: %w", err)
	}
	return nil
}

// back returns Back's frame if the terminal is still the size it was drawn
// at, and nothing if it isn't or can't tell: resized while attn attach ran,
// or not a terminal at all.
func (h *Handover) back() string {
	f, ok := h.out.(interface{ Fd() uintptr })
	if h.Back.Seq == "" || !ok {
		return ""
	}
	w, ht, err := term.GetSize(f.Fd())
	if err != nil || w != h.Back.W || ht != h.Back.H {
		return ""
	}
	return h.Back.Seq
}

// write writes seq to the terminal, if the board gave one.
func (h *Handover) write(seq string) error {
	if h.out == nil || seq == "" {
		return nil
	}
	if _, err := io.WriteString(h.out, seq); err != nil {
		return fmt.Errorf("write to the board's terminal: %w", err)
	}
	return nil
}

// HandoverError is a failed attn attach in the board's own terminal, or
// the sign-in or login What names: Said, the last thing it said (its own
// words, tmux's or ssh's), and Err, how it exited. For either, Said is why it
// failed, in words that are the board's to show, and is never empty but for
// one you left (Left), which began no sign-in where Unchanged, and a sign-in
// begun by neither, as the harness says it needs none (NotNeeded).
type HandoverError struct {
	What      string
	Said      string
	Left      bool
	Unchanged bool
	NotNeeded bool
	Err       error
}

// Why is why attn attach failed, as the board may say it of an agent on
// host ("" on this Mac): Said, but for ssh's words, which name the host as
// ssh reaches it (sshWhy).
func (e *HandoverError) Why(host string) string {
	if host != "" && e.BySSH() {
		return sshWhy(host, e.Said)
	}
	return e.Said
}

// BySSH reports whether ssh failed, rather than what it ran, or attn.
func (e *HandoverError) BySSH() bool { return exitOf(e.Err) == sshFailed }

func (e *HandoverError) Error() string {
	ended := cmp.Or(e.What, attachWords) + ": " + e.Err.Error()
	if e.Said == "" {
		return ended
	}
	return ended + ": " + e.Said
}

func (e *HandoverError) Unwrap() error { return e.Err }

// said keeps the last maxSaid bytes of a command's output.
type said struct{ buf []byte }

func (s *said) Write(p []byte) (int, error) {
	s.buf = append(s.buf, p...)
	if over := len(s.buf) - maxSaid; over > 0 {
		s.buf = s.buf[over:]
	}
	return len(p), nil
}

// last returns the last non-blank line said, without attn's "attn:" prefix
// or tmux's brackets ([lost server]).
func (s *said) last() string {
	lines := bytes.Split(bytes.TrimSpace(s.buf), []byte("\n"))
	line := strings.TrimSpace(string(lines[len(lines)-1]))
	line = strings.TrimPrefix(line, "attn: ")
	if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
		line = line[1 : len(line)-1]
	}
	return line
}

// Why the board can't show an agent in its place: it doesn't know attn's
// own path to hand its terminal to, or it runs in a pane of attn's tmux,
// where attn attach would switch the terminal away from it.
var (
	errNoAttn     = errors.New("the board doesn't know its own attn")
	errInAttnTmux = errors.New("the board runs in a pane of attn's own tmux")
)
