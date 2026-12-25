package terminal

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// The board signs a harness in on a host in its own terminal too: it hands the
// terminal to attn host signin --board, which becomes ssh -t there, running
// the harness's own sign-in. What that prints is yours to read (the link to open,
// the code asked for), so the terminal shows it as it comes, on the
// alternate screen, which keeps it out of the terminal's scrollback. Of it
// the board keeps the last line, and attn's own near the end, in memory
// until the sign-in ends, and tells you one only where it says why the
// sign-in failed.

// hostName is a host as config.yaml may name it.
var hostName = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

// SignIn returns attn host signin --board of harness on host for the board to
// hand its own terminal to until the sign-in there ends, ending with ctx, begun,
// with ifNeeded, only where the harness there doesn't say it needs none. It
// returns ErrCantOpen where Handover would. The process inherits the board's
// environment, ATTN_HOME included.
func (h *Here) SignIn(ctx context.Context, host, harness string, ifNeeded bool) (*Handover, error) {
	if err := h.handsOver(); err != nil {
		return nil, err
	}
	if !hostName.MatchString(host) {
		return nil, fmt.Errorf("%q isn't a host's name", host)
	}
	argv := []string{h.Attn, "host", "signin", boardFlag}
	if harness != model.SignInDefault {
		argv = append(argv, "--harness", harness)
	}
	if ifNeeded {
		argv = append(argv, "--if-needed")
	}
	return NewSignIn(ctx, host, harness, append(argv, "--", host)), nil
}

// NewSignIn returns a Handover running argv, a sign-in of harness on host,
// whose output the terminal shows.
func NewSignIn(ctx context.Context, host, harness string, argv []string) *Handover {
	h := NewHandover(ctx, argv)
	h.shown = &shown{what: "attn host signin", by: model.HarnessWord(harness), run: model.SignInCommand(host, harness), sshWhy: func(said string) string { return sshWhy(host, said) }}
	return h
}

// shown writes the output of a sign-in on a host, or a login of one
// (login.go), to the terminal (out), keeping of each of its stdout and
// stderr what may say why it failed. what names the command in its failure,
// by the harness that prints there, run is it as you run it yourself, and
// sshWhy why ssh failed, its last line said.
type shown struct {
	what, by, run  string
	sshWhy         func(said string) string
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

// failed is the command's failure, having ended with err: why, in words
// that are the board's to show, or that you left it.
func (s *shown) failed(err error) *HandoverError {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := &HandoverError{What: s.what, Err: err}
	s.stdout.end()
	s.stderr.end()
	theirs := plain(s.stdout.last)
	switch own := cmp.Or(s.stderr.own(), s.stdout.own()); {
	case exitOf(err) == sshFailed:
		e.Said = s.sshWhy(plain(s.stderr.last))
	case own != "":
		e.Said = own
	case exitOf(err) == model.SignInUnchanged:
		e.Left, e.Unchanged = true, true
	case exitOf(err) == model.SignInNotNeeded:
		e.NotNeeded = true
	case failure.MatchString(theirs) && wordsAlone(theirs):
		e.Said = theirs
	case failure.MatchString(theirs):
		e.Said = s.by + " said why in words that may hold your code or a link: " + s.again() + " shows them"
	case left(err):
		e.Left = true
	default:
		e.Said = ended(err) + ": " + s.again() + " shows more"
	}
	return e
}

// again is the command as you run it yourself, where all it prints stays.
func (s *shown) again() string { return s.run + " in a terminal" }

// failure matches a line that says something failed.
var failure = regexp.MustCompile(`(?i)\b(error|fail(s|ed|ure)?|invalid|expired|denied|refused|rejected|timed out|unable|couldn't|can't|cannot)\b`)

// word is a word of a sentence, or a short number: nothing long enough to
// be a code or a token, nor with what a link, an address or a path has in
// it.
var word = regexp.MustCompile(`^["'“‘(]*([A-Za-z][A-Za-z'’-]{0,15}|[0-9]{1,4})["'”’),.:;!?]*$`)

// wordsAlone reports whether line is words alone, which the board may
// repeat. What a sign-in prints may hold its link, the code pasted at
// it or your account, in any form: a line with anything else in it stays on
// the terminal.
func wordsAlone(line string) bool {
	return !slices.ContainsFunc(strings.Fields(line), func(w string) bool { return !word.MatchString(w) })
}

// ownLines is how many lines after one of attn's own it still says why:
// attn ends a usage error with a line on its help.
const ownLines = 3

// lastLine is the last line of an output that isn't blank, and the last of
// attn's own (attn: …) with how many came since, each as far as maxSaid.
type lastLine struct {
	last, line []byte
	attns      string
	since      int
}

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
	if said := plain(l.line); said != "" {
		l.last = append(l.last[:0], l.line...)
		l.since++
		if own, ok := strings.CutPrefix(said, "attn: "); ok {
			l.attns, l.since = own, 0
		}
	}
	l.line = l.line[:0]
}

// own is attn's own last line, if it is among the last few, else "".
func (l *lastLine) own() string {
	if l.since > ownLines {
		return ""
	}
	return l.attns
}

// plain is line without escape sequences or space around it.
func plain(line []byte) string { return strings.TrimSpace(ansi.Strip(string(line))) }
