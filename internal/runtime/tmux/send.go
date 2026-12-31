package tmux

import (
	"context"
	"errors"
	"fmt"
	"strconv"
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
	// ErrNoEnter means the text was pasted and Enter wasn't pressed (SendGuarded):
	// it may be in the prompt, not submitted.
	ErrNoEnter = errors.New("it has the text, not Enter")
	// ErrLeft means that an earlier text may still be there, left so, and that no
	// terminal has shown the run since: this one would be submitted joined to it.
	ErrLeft = errors.New("an earlier text may be at its prompt")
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
	bin, err := s.sendable(ctx, id, text)
	if err != nil {
		return err
	}
	if err := s.paste(ctx, bin, id, text); err != nil {
		return err
	}
	settle := time.NewTimer(submitSettle)
	defer settle.Stop()
	select {
	case <-ctx.Done():
		return fmt.Errorf("%w: run %s has the text, not Enter: %w", ErrMaybeTyped, id, ctx.Err())
	case <-settle.C:
	}
	if _, err := s.tmux(ctx, bin, "send-keys", "-t", paneTarget(id), "Enter"); err != nil {
		return fmt.Errorf("%w: run %s has the text, not Enter: %w", ErrMaybeTyped, id, err)
	}
	return nil
}

// SendGuarded is Send for a program that takes a paste while it asks something
// too, where Enter could give the answer. It presses Enter only if nothing
// changed as the text went in, by two looks: the caller's at the program, which
// look takes before the paste and, with pasted, before Enter; and tmux's at the
// pane, whose cursor must show, and must have moved with the text. None of the
// pane's text is read. An error wrapping ErrNoEnter left the text there, one
// wrapping ErrMaybeTyped may have submitted it, and any other typed nothing. After
// either the run takes no other until a terminal has shown it (ErrLeft), as after
// Enter until Took.
func (s *Server) SendGuarded(ctx context.Context, id, text string, look func(ctx context.Context, pasted bool) error) error {
	bin, err := s.sendable(ctx, id, text)
	if err != nil {
		return err
	}
	if err := look(ctx, false); err != nil {
		return err
	}
	before, err := s.view(ctx, bin, id)
	switch {
	case err != nil:
		return err
	case before.left:
		return fmt.Errorf("%w: run %s", ErrLeft, id)
	case !before.ready:
		return fmt.Errorf("%w: run %s shows no cursor at a prompt", ErrNotReady, id)
	}
	// Before the paste, so that it stands if attn ends midway.
	mark := []string{"set-option", "-t", paneTarget(id), leftOption}
	if _, err := s.tmux(ctx, bin, append(mark, strconv.FormatInt(time.Now().Unix(), 10))...); err != nil {
		return fmt.Errorf("mark run %s in attn's tmux: %w", id, err)
	}
	if err := s.paste(ctx, bin, id, text); err != nil {
		if !errors.Is(err, ErrMaybeTyped) {
			_, uerr := s.tmux(ctx, bin, "set-option", "-u", "-t", paneTarget(id), leftOption)
			err = errors.Join(err, uerr)
		}
		return err
	}
	now, err := s.moved(ctx, bin, id, before.cursor)
	if err == nil {
		err = look(ctx, true)
	}
	if err != nil {
		return fmt.Errorf("%w: run %s: %w", ErrNoEnter, id, err)
	}
	return s.enter(ctx, bin, id, now)
}

// Took says that run id's program took what SendGuarded typed, by its own record:
// Enter alone needn't send it, and what is still there would go with the next.
func (s *Server) Took(ctx context.Context, id string) error {
	c, err := s.client(ctx)
	if err != nil {
		return err
	}
	if _, err := s.tmux(ctx, c.Path, "set-option", "-u", "-t", paneTarget(id), leftOption); err != nil {
		return fmt.Errorf("take the mark of a reply off run %s: %w", id, err)
	}
	return nil
}

// sendable refuses what can't be sent, and a run that can't take it now
// (takesPaste). It returns the tmux to send with.
func (s *Server) sendable(ctx context.Context, id, text string) (bin string, err error) {
	if !runIDPattern.MatchString(id) {
		return "", fmt.Errorf("%w: %q", ErrNoSession, id)
	}
	if !isText(text) {
		return "", ErrNotText
	}
	if !s.alive(ctx) {
		return "", noServer(ctx)
	}
	c, err := s.client(ctx)
	if err != nil {
		return "", err
	}
	return c.Path, s.takesPaste(ctx, c.Path, id)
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

const (
	// leftOption is the session option holding when SendGuarded last pasted into a
	// run, in Unix seconds; unset once its program took that (Took).
	leftOption = "@attn_left"
	// viewFormat reads a pane as sendFormat does, then whether it is in one of
	// tmux's own modes, whether its cursor shows, where that is, what its program
	// says of its progress, when a paste was left there, and when a terminal last
	// came to show it. It has no comma, which would end it where tmux compares it
	// (enter).
	viewFormat = sendFormat + " #{pane_in_mode} #{cursor_flag} #{cursor_x} #{cursor_y} #{pane_pb_state}" +
		" #{" + leftOption + "} #{session_last_attached}"
	// progressPaused is the progress of a program that waits for an answer.
	progressPaused = "paused"
	// moveWait is how long the cursor has to move with a paste.
	moveWait = 2 * time.Second
)

// view is what tmux says of a run's pane, none of its text: shown is viewFormat as
// it reads, and cursor where the cursor is. ready says that nobody looks at it, and
// that it takes a paste, shows its cursor and says it waits for no answer; left that
// a paste may be there which no terminal has shown.
type view struct {
	shown, cursor string
	ready, left   bool
}

func (s *Server) view(ctx context.Context, bin, id string) (view, error) {
	out, err := s.tmux(ctx, bin, "display-message", "-p", "-t", paneTarget(id), viewFormat)
	if err != nil {
		return view{}, fmt.Errorf("look at run %s in attn's tmux: %w", id, err)
	}
	v := view{shown: strings.TrimSuffix(string(out), "\n")}
	f := strings.Split(v.shown, " ")
	if len(f) != 10 || f[0] != id {
		return view{}, fmt.Errorf("%w: %s", ErrNoSession, id)
	}
	v.cursor = f[5] + " " + f[6]
	v.ready = f[1] == "0" && f[2] == "1" && f[3] == "0" && f[4] == "1" && f[7] != progressPaused
	pasted, _ := strconv.ParseInt(f[8], 10, 64) // 0 for none
	seen, _ := strconv.ParseInt(f[9], 10, 64)   // and for never
	v.left = pasted > seen
	return v, nil
}

// moved waits for the cursor of run id to have left from, where it was before a
// paste, and to stay where it went: the text went in where the cursor is.
func (s *Server) moved(ctx context.Context, bin, id, from string) (view, error) {
	waiting, cancel := context.WithTimeout(ctx, moveWait)
	defer cancel()
	pace := time.NewTicker(submitSettle)
	defer pace.Stop()
	for last := (view{}); ; {
		select {
		case <-waiting.Done():
			return view{}, errors.New("its cursor didn't move with the text")
		case <-pace.C:
		}
		now, err := s.view(waiting, bin, id)
		if err != nil {
			return view{}, err
		}
		if now.ready && now.cursor != from && now == last {
			return now, nil
		}
		last = now
	}
}

// What tmux prints of enter.
const (
	enterPressed = "pressed"
	enterHeld    = "held"
)

// enter presses Enter in run id's pane if that is still as was.
func (s *Server) enter(ctx context.Context, bin, id string, was view) error {
	return s.enterIf(ctx, bin, id, "#{==:"+viewFormat+","+was.shown+"}")
}

// enterIf presses Enter in run id's pane where tmux's format still says so. tmux
// itself looks and presses, so nothing the program shows, and no key of yours,
// comes between.
func (s *Server) enterIf(ctx context.Context, bin, id, still string) error {
	pane := paneTarget(id)
	out, err := s.tmux(ctx, bin, "if-shell", "-F", "-t", pane, still,
		"send-keys -t '"+pane+"' Enter ; display-message -p "+enterPressed,
		"display-message -p "+enterHeld)
	switch said := strings.TrimSpace(string(out)); {
	case err != nil:
		return fmt.Errorf("%w: run %s has the text, maybe Enter: %w", ErrMaybeTyped, id, err)
	case said == enterPressed:
		return nil
	case said == enterHeld:
		return fmt.Errorf("%w: run %s changed just before Enter", ErrNoEnter, id)
	}
	return fmt.Errorf("%w: run %s has the text, and tmux didn't say whether it pressed Enter", ErrMaybeTyped, id)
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
