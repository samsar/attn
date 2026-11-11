package tmux

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/samsar/attn/internal/procutil"
)

// A reply is typed as one bracketed paste, then Enter as its own key, the
// way Claude Code's own supervisor types into a Claude on a pty. Claude
// reads a bracketed paste whole however the terminal splits it. Typed as
// plain keys, text and a CR arriving in one read of 64 bytes or more stay
// one input, with the CR a line break rather than Enter.

var (
	// ErrAttached means a terminal shows the run; whoever is there may be
	// typing, and attn's text would mix with theirs.
	ErrAttached = errors.New("a terminal shows it")
	// ErrNotReady means the program hasn't enabled bracketed paste (Claude
	// does while its prompt is up), so a paste would arrive as typed keys.
	ErrNotReady = errors.New("it isn't taking a paste")
	// ErrNotText means the text isn't UTF-8 or holds a control character
	// other than tab or line break, which would reach the program as keys.
	ErrNotText = errors.New("not text: control characters other than tabs and line breaks")
	// ErrMaybeTyped means typing failed after tmux had the paste: some or
	// all of the text may be in the prompt, submitted or not.
	ErrMaybeTyped = errors.New("attn's tmux may have typed part of it")
)

// submitSettle is the wait between the paste and Enter, so the paste is
// fully in before Enter arrives. Claude's own supervisor waits 10 ms.
const submitSettle = 100 * time.Millisecond

// sendFormat reads a pane's run id, attached-terminal count and bracketed
// paste flag. tmux prints unknown variables as empty, so a tmux older than
// pasteVersion leaves the flag empty.
const sendFormat = "#{" + runOption + "} #{session_attached} #{bracket_paste_flag}"

// pasteVersion is the first tmux with #{bracket_paste_flag}. Send refuses
// to type where it can't check the flag (e.g. Debian 13's 3.5a, backports'
// 3.6b).
var pasteVersion = Version{Major: 3, Minor: 7, Name: "3.7"}

// SaysPaste reports whether b can report bracketed paste, which Send needs.
func (b Binary) SaysPaste() bool { return b.Version.atLeast(pasteVersion) }

// bufferName is the paste buffer for run id's text; pasting deletes it.
func bufferName(id string) string { return "attn-" + id }

// Send pastes text into run id's program and presses Enter, provided the
// pane is an attn run, no terminal shows it, and the program takes a
// bracketed paste. Line breaks arrive as CR, as in a terminal's paste.
// Only an error wrapping ErrMaybeTyped may have typed anything.
//
// A terminal attaching in the milliseconds between the check and the paste
// sees the text arrive; nothing guards that.
func (s *Server) Send(ctx context.Context, id, text string) error {
	if !runIDPattern.MatchString(id) {
		return fmt.Errorf("%w: %q", ErrNoSession, id)
	}
	if !isText(text) {
		return ErrNotText
	}
	if !s.alive(ctx) {
		return noServer(ctx)
	}
	c, err := s.client(ctx)
	if err != nil {
		return err
	}
	if err := s.takesPaste(ctx, c.Path, id); err != nil {
		return err
	}
	if err := s.paste(ctx, c.Path, id, text); err != nil {
		return err
	}
	settle := time.NewTimer(submitSettle)
	defer settle.Stop()
	select {
	case <-ctx.Done():
		return fmt.Errorf("%w: run %s has the text, not Enter: %w", ErrMaybeTyped, id, ctx.Err())
	case <-settle.C:
	}
	if _, err := s.tmux(ctx, c.Path, "send-keys", "-t", paneTarget(id), "Enter"); err != nil {
		return fmt.Errorf("%w: run %s has the text, not Enter: %w", ErrMaybeTyped, id, err)
	}
	return nil
}

// takesPaste refuses a pane that isn't an attn run, is shown in a terminal,
// or isn't known to take a paste.
func (s *Server) takesPaste(ctx context.Context, bin, id string) error {
	out, err := s.tmux(ctx, bin, "display-message", "-p", "-t", paneTarget(id), sendFormat)
	if err != nil {
		return fmt.Errorf("look at run %s in attn's tmux: %w", id, err)
	}
	f := strings.Split(strings.TrimSuffix(string(out), "\n"), " ")
	switch {
	case len(f) != 3 || f[0] != id:
		return fmt.Errorf("%w: %s", ErrNoSession, id)
	case f[1] != "0":
		return fmt.Errorf("%w: run %s", ErrAttached, id)
	case f[2] == "":
		// The cause is the tmux, not this run, so the error names no run.
		return fmt.Errorf("%w to type a reply: replies need tmux %s or later, the first to say whether a program is taking a paste", ErrTooOld, pasteVersion)
	case f[2] != "1":
		return fmt.Errorf("%w: run %s", ErrNotReady, id)
	}
	return nil
}

// paste loads text into a buffer from stdin, so it is on no command line,
// then pastes it bracketed into run id's pane. A buffer left by a failure
// is deleted, or the server would keep the text for any client to read.
func (s *Server) paste(ctx context.Context, bin, id, text string) error {
	buffer := bufferName(id)
	load := procutil.Cmd{
		Path: bin, Args: s.args("load-buffer", "-b", buffer, "-"), Stdin: []byte(text),
		Env: s.env, Dir: s.dir, Timeout: commandTimeout, MaxStdout: maxStdout, MaxStderr: maxStderr,
	}
	if _, err := s.opts.Run(ctx, load); err != nil {
		err = fmt.Errorf("give attn's tmux the text for run %s: %w", id, err)
		// A refused command stored nothing; one cut short may have.
		if _, refused := errors.AsType[*procutil.ExitError](err); refused {
			return err
		}
		return s.dropBuffer(ctx, bin, buffer, err)
	}
	if _, err := s.tmux(ctx, bin, "paste-buffer", "-p", "-d", "-b", buffer, "-t", paneTarget(id)); err != nil {
		// A refused command (pane gone) pasted nothing; one cut short may
		// have.
		if _, refused := errors.AsType[*procutil.ExitError](err); refused {
			err = fmt.Errorf("paste into run %s: %w", id, err)
		} else {
			err = fmt.Errorf("%w: paste into run %s: %w", ErrMaybeTyped, id, err)
		}
		return s.dropBuffer(ctx, bin, buffer, err)
	}
	return nil
}

// dropBuffer deletes buffer even if ctx is done and returns err, joined
// with the delete's error if the buffer may remain. "unknown buffer" counts
// as deleted.
func (s *Server) dropBuffer(ctx context.Context, bin, buffer string, err error) error {
	_, derr := s.tmux(context.WithoutCancel(ctx), bin, "delete-buffer", "-b", buffer)
	if exitErr, ok := errors.AsType[*procutil.ExitError](derr); derr == nil || ok && strings.HasPrefix(exitErr.Stderr, "unknown buffer") {
		return err
	}
	return errors.Join(err, fmt.Errorf("delete the paste buffer: %w", derr))
}

// isText reports whether s is UTF-8 with no control characters but tab and
// newline: tmux shows others as ^X in a paste, and an escape could end the
// paste early.
func isText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool {
		return r != '\t' && r != '\n' && unicode.IsControl(r)
	})
}
