package terminal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"sync"

	"github.com/charmbracelet/x/ansi"
)

// The board signs Claude in on a host in its own terminal too: it hands the
// terminal to attn host signin --board, which becomes ssh -t there, running
// Claude's own sign-in. What that prints is yours to read (the link to open,
// the code asked for), so the terminal shows it as it comes, on the
// alternate screen, which keeps it out of the terminal's scrollback. Of it
// the board keeps the last line alone, in memory until the sign-in ends,
// and tells you it only where it says why the sign-in failed.

// sshFailed is the status ssh exits with for a failure of its own, rather
// than that of what it ran.
const sshFailed = 255

// hostName is a host as config.yaml may name it.
var hostName = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

// SignIn returns attn host signin --board on host for the board to hand its
// own terminal to until Claude's sign-in there ends, ending with ctx. It
// returns ErrCantOpen where Handover would. The process inherits the board's
// environment, ATTN_HOME included.
func (h *Here) SignIn(ctx context.Context, host string) (*Handover, error) {
	if err := h.handsOver(); err != nil {
		return nil, err
	}
	if !hostName.MatchString(host) {
		return nil, fmt.Errorf("%q isn't a host's name", host)
	}
	return NewSignIn(ctx, []string{h.Attn, "host", "signin", boardFlag, "--", host}), nil
}

// NewSignIn returns a Handover running argv, a sign-in, whose output the
// terminal shows.
func NewSignIn(ctx context.Context, argv []string) *Handover {
	h := NewHandover(ctx, argv)
	h.what, h.shown = "attn host signin", &shown{}
	return h
}

// shown writes a sign-in's output to the terminal (out), keeping the last
// line of what each of its stdout and stderr said.
type shown struct {
	mu             sync.Mutex // its stdout and stderr are written each in a goroutine
	out            io.Writer
	stdout, stderr lastLine
}

// stream is stdout or stderr, as the command writes to it.
type stream struct {
	to   *shown
	line *lastLine
}

func (s stream) Write(p []byte) (int, error) {
	s.to.mu.Lock()
	defer s.to.mu.Unlock()
	s.line.take(p)
	if s.to.out == nil {
		return len(p), nil
	}
	if _, err := s.to.out.Write(p); err != nil {
		return 0, fmt.Errorf("write to the board's terminal: %w", err)
	}
	return len(p), nil
}

// streams are its stdout and stderr.
func (s *shown) streams() (stdout, stderr io.Writer) {
	return stream{s, &s.stdout}, stream{s, &s.stderr}
}

// why says why the sign-in ended with err: ssh's own last word, where ssh
// failed; attn's, here or there; or Claude's, where it reads as a failure.
// "" where none does, as when you left it.
func (s *shown) why(err error) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	here, there := s.stderr.text(), s.stdout.text()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() == sshFailed && here != "" {
		return here
	}
	for _, line := range []string{here, there} {
		if own, ok := strings.CutPrefix(line, "attn: "); ok {
			return own
		}
	}
	if saysWhy(there) {
		return there
	}
	return ""
}

// failure matches a line that says something failed; private one that may
// hold a link, an address or what you pasted at a prompt, which the board
// repeats nowhere.
var (
	failure = regexp.MustCompile(`(?i)\b(error|fail(s|ed|ure)?|invalid|expired|denied|refused|rejected|timed out|unable|couldn't|can't|cannot)\b`)
	private = regexp.MustCompile(`://|@|> |#`)
)

// saysWhy reports whether line, the last Claude printed, says why its
// sign-in failed, and nothing private.
func saysWhy(line string) bool { return failure.MatchString(line) && !private.MatchString(line) }

// lastLine is the last line of an output that isn't blank, as far as
// maxSaid.
type lastLine struct{ last, line []byte }

func (l *lastLine) take(p []byte) {
	for len(p) > 0 {
		i := bytes.IndexAny(p, "\r\n")
		if i < 0 {
			l.add(p)
			return
		}
		l.add(p[:i])
		l.end()
		p = p[i+1:]
	}
}

func (l *lastLine) add(p []byte) { l.line = append(l.line, p[:min(len(p), maxSaid-len(l.line))]...) }

// end ends the line, which is the last unless it is blank.
func (l *lastLine) end() {
	if plain(l.line) != "" {
		l.last = append(l.last[:0], l.line...)
	}
	l.line = l.line[:0]
}

// text is the last line, plain: the one not ended yet, unless it is blank.
func (l *lastLine) text() string {
	if line := plain(l.line); line != "" {
		return line
	}
	return plain(l.last)
}

// plain is line without escape sequences or space around it.
func plain(line []byte) string { return strings.TrimSpace(ansi.Strip(string(line))) }
