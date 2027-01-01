package tmux

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/procutil"
)

// noting starts the fake agent as run id with its keys noted, and waits for it to
// take a paste.
func noting(t *testing.T, s *Server, bin, id string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, err := s.Create(t.Context(), Spec{ID: id, Dir: dir, Argv: []string{self}, Env: agentEnv(), Typing: true}); err != nil {
		t.Fatal(err)
	}
	readReport(t, dir)
	takesPaste(t, s, bin, id)
	return dir
}

func takesPaste(t *testing.T, s *Server, bin, id string) {
	t.Helper()
	waitFor(t, "the agent to take a paste", func() bool {
		return ctl(t, s, bin, "display-message", "-p", "-t", paneTarget(id), "#{bracket_paste_flag}") == "1"
	})
}

// shown is a terminal that shows run id.
func shown(t *testing.T, s *Server, id string) *terminal {
	t.Helper()
	tm := runIn(t, mustAttach(t, s, id), []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "TERM=xterm-256color"})
	waitFor(t, "the agent's screen", func() bool { return tm.shows(agentMark) })
	return tm
}

// leaves presses ctrl+\ in tm, and waits for it to go.
func leaves(t *testing.T, tm *terminal) {
	t.Helper()
	tm.send(t, "\x1c")
	if err := tm.exited(t); err != nil {
		t.Fatal(err)
	}
}

// tmux tells whether something is typed at a run's prompt, whoever typed it and
// whether they are still there: from the first key to the prompt the program next
// takes. Looking, scrolling, leaving and coming back type nothing.
func TestAtRest(t *testing.T) {
	s, b := server(t)
	typesReplies(t, b)
	const id = "r-0000000000b1"
	dir := noting(t, s, b.Path, id)
	never := time.Time{}
	at := func(when string, prompted time.Time, quiet time.Duration, want error) {
		t.Helper()
		if err := s.AtRest(t.Context(), id, Rest{Prompted: prompted, Quiet: quiet}); !errors.Is(err, want) || want == nil && err != nil {
			t.Errorf("%s: %v, want %v", when, err, want)
		}
	}
	// keys sends keys, and waits for them to reach the agent.
	keys := func(tm *terminal, send, arrive string) {
		t.Helper()
		before := inputOf(dir)
		tm.send(t, send)
		waitFor(t, "the keys to reach the agent", func() bool { return inputOf(dir) != before })
		if got := strings.TrimPrefix(inputOf(dir), before); got != arrive {
			t.Errorf("%q reached the agent as %q", send, got)
		}
	}
	at("begun", never, time.Hour, nil)

	tm := shown(t, s, id)
	at("a terminal shows it", never, 0, nil)
	at("a terminal that just came", never, time.Hour, ErrAttached)
	keys(tm, "\x1b[5~", "\x1b[5~")
	at("scrolled", never, 0, nil)
	leaves(t, tm)
	at("looked at and left", never, time.Hour, nil)

	tm = shown(t, s, id)
	keys(tm, "é", "é")
	at("a key", time.Now().Add(time.Hour), 0, ErrTyped)
	leaves(t, tm)
	at("typed and left", time.Now().Add(time.Hour), time.Hour, ErrTyped)
	before := inputOf(dir)
	if err := s.SendAtRest(t.Context(), id, "news", Rest{}); !errors.Is(err, ErrTyped) || inputOf(dir) != before {
		t.Errorf("sent over it: %v, and the agent got %q", err, strings.TrimPrefix(inputOf(dir), before))
	}

	tm = shown(t, s, id)
	at("back at it", never, 0, ErrTyped)
	keys(tm, "\r", "\r")
	at("Enter, which no prompt followed", time.Now().Add(-time.Hour), 0, ErrTyped)
	at("Enter, and the prompt it sent", time.Now(), 0, nil)
	keys(tm, "\x1b[200~pasted\x1b[201~", "\x1b[200~pasted\x1b[201~")
	at("a paste", time.Now().Add(time.Hour), 0, ErrTyped)
	other := shown(t, s, id) // which takes over
	at("another terminal shows it", time.Now().Add(time.Hour), 0, ErrTyped)
	keys(other, "\r", "\r")
	at("sent there", time.Now(), 0, nil)
	keys(other, "no", "no")
	other.cmd.Process.Kill()
	waitFor(t, "its terminal to go", func() bool { return ctl(t, s, b.Path, "list-clients") == "" })
	at("typed in a terminal that closed", time.Now().Add(time.Hour), 0, ErrTyped)

	const plain = "r-0000000000b2"
	takingPaste(t, s, b.Path, plain, agentEnv())
	if err := s.AtRest(t.Context(), plain, Rest{}); !errors.Is(err, ErrTyped) {
		t.Errorf("a run whose keys aren't noted: %v, want ErrTyped", err)
	}
}

// On every tmux attn supports, each key typed at a run whose keys are noted reaches
// it, once and in order, after an Enter and in a terminal that comes back too.
func TestNotedKeysArrive(t *testing.T) {
	s, _ := server(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const id = "r-0000000000b9"
	dir := t.TempDir()
	if _, err := s.Create(t.Context(), Spec{ID: id, Dir: dir, Argv: []string{self}, Env: agentEnv(), Typing: true}); err != nil {
		t.Fatal(err)
	}
	readReport(t, dir)
	for range 2 {
		tm := shown(t, s, id)
		for _, send := range []string{"hello chief\r", "again\r"} {
			before := inputOf(dir)
			tm.send(t, send)
			waitFor(t, "the Enter to reach the agent", func() bool { return strings.HasSuffix(strings.TrimPrefix(inputOf(dir), before), "\r") })
			if got := strings.TrimPrefix(inputOf(dir), before); got != send {
				t.Errorf("%q reached the agent as %q", send, got)
			}
		}
		leaves(t, tm)
	}
}

// Keys that arrive together, as over a slow ssh, are keys and no paste: ctrl+\
// leaves the agent, which gets those before it alone, and they are noted as typed.
func TestKeysThatArriveTogether(t *testing.T) {
	s, b := server(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const id = "r-0000000000ba"
	dir := t.TempDir()
	if _, err := s.Create(t.Context(), Spec{ID: id, Dir: dir, Argv: []string{self}, Env: agentEnv(), Typing: true}); err != nil {
		t.Fatal(err)
	}
	readReport(t, dir)
	tm := shown(t, s, id)
	tm.send(t, "\rhello\x1c")
	if err := tm.exited(t); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the keys to reach the agent", func() bool { return inputOf(dir) != "" })
	if got := inputOf(dir); got != "\rhello" {
		t.Errorf("the agent got %q", got)
	}
	if !b.SaysPaste() {
		return // an older tmux notes nothing
	}
	if err := s.AtRest(t.Context(), id, Rest{Prompted: time.Now().Add(time.Hour)}); !errors.Is(err, ErrTyped) {
		t.Errorf("what came after the Enter: %v, want ErrTyped", err)
	}
}

// What attn types at rest is one paste and Enter, in a terminal that shows it too;
// until the agent took a prompt since, no more is typed.
func TestSendAtRest(t *testing.T) {
	s, b := server(t)
	typesReplies(t, b)
	const id = "r-0000000000b3"
	dir := noting(t, s, b.Path, id)
	shown(t, s, id)
	before := inputOf(dir)
	if err := s.SendAtRest(t.Context(), id, "attn: a line", Rest{Quiet: time.Hour}); !errors.Is(err, ErrAttached) {
		t.Errorf("under your keys: %v", err)
	}
	if err := s.SendAtRest(t.Context(), id, "attn: a line", Rest{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the line to reach the agent", func() bool { return strings.HasSuffix(inputOf(dir), "\r") })
	if got := strings.TrimPrefix(inputOf(dir), before); got != "\x1b[200~attn: a line\x1b[201~\r" {
		t.Errorf("the agent got %q", got)
	}
	if err := s.SendAtRest(t.Context(), id, "attn: another", Rest{}); !errors.Is(err, ErrTyped) {
		t.Errorf("before the agent took the first: %v, want ErrTyped", err)
	}
	if err := s.AtRest(t.Context(), id, Rest{Prompted: time.Now()}); err != nil {
		t.Errorf("once it did: %v", err)
	}
}

// A key that lands just before Enter holds it, however late: tmux looks and presses
// in one command.
func TestSendAtRestUnderAKey(t *testing.T) {
	s, b := server(t)
	typesReplies(t, b)
	const id = "r-0000000000b6"
	dir := noting(t, s, b.Path, id)
	tm := shown(t, s, id)
	run, typed := s.opts.Run, false
	s.opts.Run = func(ctx context.Context, c procutil.Cmd) ([]byte, error) {
		if !typed && slices.ContainsFunc(c.Args, func(arg string) bool { return strings.Contains(arg, "Enter") }) {
			typed = true
			tm.send(t, "n")
			waitFor(t, "the key", func() bool {
				return ctl(t, s, b.Path, "display-message", "-p", "-t", paneTarget(id), "#{"+draftOption+"}") == "1"
			})
		}
		return run(ctx, c)
	}
	if err := s.SendAtRest(t.Context(), id, "attn: a line", Rest{}); !typed || !errors.Is(err, ErrNoEnter) {
		t.Errorf("a key before Enter: %v, want ErrNoEnter", err)
	}
	if got := inputOf(dir); !strings.HasSuffix(got, "attn: a line\x1b[201~n") {
		t.Errorf("the agent got %q, want the line and your key, unsent", got)
	}
}

// Keys that answered what the program asked aren't words at its prompt, unless one
// came after.
func TestAnswered(t *testing.T) {
	s, b := server(t)
	typesReplies(t, b)
	const id = "r-0000000000b4"
	noting(t, s, b.Path, id)
	tm := shown(t, s, id)
	began := time.Now().Add(time.Second)
	if empty, err := s.Empty(t.Context(), id, time.Time{}, began); err != nil || !empty {
		t.Fatalf("as it asks: %v, %v", empty, err)
	}
	tm.send(t, "1")
	rest := func() error { return s.AtRest(t.Context(), id, Rest{}) }
	waitFor(t, "the key", func() bool { return errors.Is(rest(), ErrTyped) })
	if err := s.Answered(t.Context(), id, time.Now().Add(-time.Hour)); err != nil || !errors.Is(rest(), ErrTyped) {
		t.Errorf("a key since it was answered: %v, then %v", err, rest())
	}
	if err := s.Answered(t.Context(), id, time.Now()); err != nil || rest() != nil {
		t.Errorf("answered: %v, then %v", err, rest())
	}
}

// A run started again has an empty prompt, whatever was typed at the last one's.
func TestRespawnedAtRest(t *testing.T) {
	s, b := server(t)
	typesReplies(t, b)
	const id = "r-0000000000b5"
	dir := takingPaste(t, s, b.Path, id, envOf("lingering")) // as an attn that noted nothing started it
	old := readReport(t, dir)
	tm := shown(t, s, id)
	tm.send(t, "half a sen")
	waitFor(t, "the keys", func() bool { return strings.HasSuffix(inputOf(dir), "sen") })
	began, err := platform.ProcStart(old.PID)
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	next := t.TempDir()
	if _, err := s.Respawn(t.Context(), Spec{ID: id, Dir: next, Argv: []string{self}, Env: agentEnv(), Typing: true, Replaces: Process{PID: old.PID, Start: began}}); err != nil {
		t.Fatal(err)
	}
	readReport(t, next)
	takesPaste(t, s, b.Path, id)
	if err := s.AtRest(t.Context(), id, Rest{}); err != nil {
		t.Errorf("started again: %v", err)
	}
	tm.send(t, "x")
	waitFor(t, "a key at its prompt", func() bool { return errors.Is(s.AtRest(t.Context(), id, Rest{}), ErrTyped) })
}
