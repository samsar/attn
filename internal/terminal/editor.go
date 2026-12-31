package terminal

import (
	"context"
	"io"
	"os"
	"os/signal"
	"syscall"
)

// The board opens a file in your editor in its own terminal too, which the
// editor has as a sign-in has it (foreground.go): in its foreground, so that
// ctrl+c there, or in a command run from the editor, is no signal to the
// board, whose end would end an editor with work unsaved. The editor draws on
// the terminal itself, where a sign-in's output passes through the board.

// NewEditor returns a Handover running argv, an editor and its file.
func NewEditor(ctx context.Context, argv []string) *Handover {
	h := NewHandover(ctx, argv)
	h.edits, h.cmd.Stdout, h.cmd.Stderr = true, nil, nil
	return h
}

// edit runs the editor until it ends. One that stops itself, as vim does at
// ctrl+z, goes on at once: the shell that would bring it back is the board's.
func (h *Handover) edit() (loud func() error, ran error) {
	f, ok := foregroundOf(h.cmd.Stdin)
	if !ok {
		return func() error { return nil }, h.cmd.Run()
	}
	changed := make(chan os.Signal, 1)
	signal.Notify(changed, syscall.SIGCHLD)
	defer signal.Stop(changed)
	ended := make(chan struct{})
	defer close(ended)
	f.started = func(pid int) {
		go func() {
			for {
				select {
				case <-changed:
					_ = syscall.Kill(-pid, syscall.SIGCONT) // nothing to one that runs
				case <-ended:
					return
				}
			}
		}()
	}
	return f.run(h.cmd)
}

// file is the file behind w, which an editor must have itself to find a
// terminal there; w where there is none.
func file(w io.Writer) io.Writer {
	if f, ok := w.(interface{ File() *os.File }); ok {
		return f.File()
	}
	return w
}
