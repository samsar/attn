package tmux

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/procutil"
)

// marker is typed after what a test sends; tmux types into a pane in
// order, so once the marker arrives, everything before it has too.
const marker = "<END>"

// typed waits for the marker to reach the agent in dir and returns what
// arrived between before and the marker.
func typed(t *testing.T, s *Server, bin, id, dir, before string) string {
	t.Helper()
	ctl(t, s, bin, "send-keys", "-t", paneTarget(id), "-l", marker)
	waitFor(t, "the marker to reach the agent", func() bool { return strings.HasSuffix(inputOf(dir), marker) })
	return strings.TrimSuffix(strings.TrimPrefix(inputOf(dir), before), marker)
}

// typesReplies skips the test when b is older than pasteVersion and so
// can't report bracketed paste (see TestSendOnAnOlderTmux).
func typesReplies(t *testing.T, b Binary) {
	t.Helper()
	if !b.SaysPaste() {
		t.Skipf("tmux %s can't say whether a program is taking a paste: replies need %s", b.Version, pasteVersion)
	}
}

// takingPaste starts the fake agent and waits for it to enable bracketed
// paste, as Claude does once its prompt is up.
func takingPaste(t *testing.T, s *Server, bin, id string, env []string) string {
	t.Helper()
	dir := create(t, s, id, env)
	readReport(t, dir)
	waitFor(t, "the agent to take a paste", func() bool {
		return ctl(t, s, bin, "display-message", "-p", "-t", paneTarget(id), "#{bracket_paste_flag}") == "1"
	})
	return dir
}

// Send types a reply the way Claude Code's own supervisor does: one
// bracketed paste with newlines as CR, then a single Enter. Tabs, accents,
// CJK, emoji and a 4 KiB reply arrive intact, and no paste buffer is left.
func TestSend(t *testing.T) {
	s, b := server(t)
	typesReplies(t, b)
	const id = "r-0000000000a1"
	dir := takingPaste(t, s, b.Path, id, agentEnv())
	for _, text := range []string{
		"yes",
		"héllo\twörld 日本語 🙂👍🏽",
		"first line\nsecond line\n\nfourth",
		strings.Repeat("0123456789abcde\n", 256),
	} {
		before := inputOf(dir)
		if err := s.Send(t.Context(), id, text); err != nil {
			t.Fatalf("Send of %d bytes: %v", len(text), err)
		}
		want := "\x1b[200~" + strings.ReplaceAll(text, "\n", "\r") + "\x1b[201~\r"
		if got := typed(t, s, b.Path, id, dir, before); got != want {
			t.Errorf("a reply of %d bytes reached the agent as %d bytes, want %d: the paste, then Enter once", len(text), len(got), len(want))
		}
	}
	if left := ctl(t, s, b.Path, "list-buffers", "-F", "#{buffer_name}"); left != "" {
		t.Errorf("paste buffers left: %q", left)
	}
	// Deleting a missing buffer (a load cut short before tmux stored it)
	// adds no error of its own.
	failed := errors.New("the load failed")
	if err := s.dropBuffer(t.Context(), b.Path, bufferName(id), failed); !errors.Is(err, failed) || err.Error() != failed.Error() {
		t.Errorf("dropping no buffer: %v, want the load's error alone", err)
	}
}

// Send types nothing into a run a terminal shows, one not taking a paste,
// a session attn didn't start, an unknown run, or with no server; nor text
// with control characters other than tab and newline, which would arrive
// as keys. An older tmux refuses the same cases, and otherwise fails as
// too old (TestSendOnAnOlderTmux).
func TestSendRefuses(t *testing.T) {
	s, b := server(t)
	const id, plain, byHand = "r-0000000000b1", "r-0000000000b2", "r-0000000000b3"
	notReady := ErrNotReady
	var dir string
	if b.SaysPaste() {
		dir = takingPaste(t, s, b.Path, id, agentEnv())
	} else {
		notReady = ErrTooOld
		dir = create(t, s, id, agentEnv())
		readReport(t, dir)
	}
	plainDir := create(t, s, plain, envOf("plain"))
	readReport(t, plainDir)
	ctl(t, s, b.Path, "new-session", "-d", "-s", byHand, "--", "/bin/sh")

	for _, text := range []string{"a\x1b[201~b", "bell\a", "a\rb", "del\x7f", "c1\u0085", string([]byte{0xff, 'x'})} {
		if err := s.Send(t.Context(), id, text); !errors.Is(err, ErrNotText) {
			t.Errorf("Send of %q = %v, want ErrNotText", text, err)
		}
	}
	for name, tt := range map[string]struct {
		id   string
		want error
	}{
		"not taking a paste": {plain, notReady},
		"made by hand":       {byHand, ErrNoSession},
		"not in the server":  {"r-ffffffffffff", ErrNoSession},
		"not a run id":       {"=r-0000000000b1:", ErrNoSession},
	} {
		if err := s.Send(t.Context(), tt.id, "hello"); !errors.Is(err, tt.want) {
			t.Errorf("%s: Send = %v, want %v", name, err, tt.want)
		}
	}
	if got := typed(t, s, b.Path, plain, plainDir, inputOf(plainDir)); got != "" {
		t.Errorf("the agent not taking a paste read %d bytes", len(got))
	}

	c, err := s.AttachCommand(t.Context(), id, "", model.PlaceTab, model.StatusLineOn, model.ViewFull)
	if err != nil {
		t.Fatal(err)
	}
	tm := runIn(t, c, []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "TERM=xterm-256color"})
	waitFor(t, "the agent's screen", func() bool { return tm.shows(agentMark) })
	before := inputOf(dir)
	if err := s.Send(t.Context(), id, "hello"); !errors.Is(err, ErrAttached) {
		t.Errorf("attached: Send = %v, want ErrAttached", err)
	}
	if got := typed(t, s, b.Path, id, dir, before); got != "" {
		t.Errorf("attached: the agent read %d bytes, want none", len(got))
	}
	tm.send(t, "\x1c")
	if err := tm.exited(t); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the terminal to detach", func() bool {
		v, err := s.Viewers(t.Context(), id)
		return err == nil && len(v) == 0
	})
	before = inputOf(dir)
	err = s.Send(t.Context(), id, "after")
	switch {
	case b.SaysPaste() && err != nil:
		t.Errorf("detached: Send = %v", err)
	case !b.SaysPaste() && !errors.Is(err, ErrTooOld):
		t.Errorf("detached, on tmux %s: Send = %v, want ErrTooOld", b.Version, err)
	case !b.SaysPaste():
		if got := typed(t, s, b.Path, id, dir, before); got != "" {
			t.Errorf("detached, on tmux %s: the agent read %d bytes, want none", b.Version, len(got))
		}
	}

	kill(t, s, b.Path)
	if err := s.Send(t.Context(), id, "hello"); !errors.Is(err, ErrNoServer) {
		t.Errorf("no server: Send = %v, want ErrNoServer", err)
	}
}

// asking starts an askingAgent as run id, and returns its folder.
func asking(t *testing.T, s *Server, b Binary, id string) string {
	t.Helper()
	typesReplies(t, b)
	return takingPaste(t, s, b.Path, id, envOf("asks"))
}

// asksNow has the agent in dir ask, showing it as how says, and waits until tmux knows.
func asksNow(t *testing.T, s *Server, bin, id, dir, how string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, asksName), []byte(how), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the agent to ask", func() bool {
		v, err := s.view(t.Context(), bin, id)
		return err == nil && !v.ready
	})
}

// SendGuarded types as Send does. The next waits until the program is known to have
// taken it: Enter alone needn't send it.
func TestSendGuarded(t *testing.T) {
	s, b := server(t)
	const id = "r-0000000000d1"
	dir := asking(t, s, b, id)
	for _, text := range []string{"yes, go on", "first line\n\nthird", "héllo 日本語"} {
		before, looks := inputOf(dir), ""
		err := s.SendGuarded(t.Context(), id, text, func(_ context.Context, pasted bool) error {
			looks += fmt.Sprintln(pasted, strings.TrimPrefix(inputOf(dir), before) != "", strings.HasSuffix(inputOf(dir), "~\r"))
			return nil
		})
		if err != nil {
			t.Fatalf("SendGuarded(%q): %v", text, err)
		}
		if want := "false false false\ntrue true false\n"; looks != want {
			t.Errorf("%q: the looks, whether pasted, and whether anything and Enter had arrived:\n%swant\n%s", text, looks, want)
		}
		want := "\x1b[200~" + strings.ReplaceAll(text, "\n", "\r") + "\x1b[201~\r"
		if got := typed(t, s, b.Path, id, dir, before); got != want {
			t.Errorf("%q arrived as %q", text, got)
		}
		ctl(t, s, b.Path, "send-keys", "-t", paneTarget(id), "Enter") // the marker's, as a prompt
		before = inputOf(dir)
		err = s.SendGuarded(t.Context(), id, "too early", func(context.Context, bool) error { return nil })
		if !errors.Is(err, ErrLeft) || typed(t, s, b.Path, id, dir, before) != "" {
			t.Errorf("before %q was taken: %v, the agent read %q; want ErrLeft and nothing", text, err, strings.TrimPrefix(inputOf(dir), before))
		}
		ctl(t, s, b.Path, "send-keys", "-t", paneTarget(id), "Enter")
		if err := s.Took(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
}

// Whenever the agent begins to ask, however it shows it, no Enter reaches it. A text
// it has by then is left at its prompt, and the next is refused until a terminal has
// shown the run.
func TestSendGuardedNeverAnswers(t *testing.T) {
	s, b := server(t)
	moved := errors.New("its conversation moved on")
	for i, tt := range []struct {
		name   string
		before func(t *testing.T, id, dir string)
		look   func(t *testing.T, id, dir string, pasted bool) error
		want   error
	}{
		{name: "before the first look", want: ErrNotReady, before: func(t *testing.T, id, dir string) { asksNow(t, s, b.Path, id, dir, hidesCursor) }},
		{name: "in the first look", want: ErrNotReady, look: func(t *testing.T, id, dir string, pasted bool) error {
			if !pasted {
				asksNow(t, s, b.Path, id, dir, hidesCursor)
			}
			return nil
		}},
		{name: "in the first look, by its progress alone", want: ErrNotReady, look: func(t *testing.T, id, dir string, pasted bool) error {
			if !pasted {
				asksNow(t, s, b.Path, id, dir, saysPaused)
			}
			return nil
		}},
		{name: "the first look says no", want: moved, look: func(*testing.T, string, string, bool) error { return moved }},
		{name: "as the paste arrives", want: ErrNoEnter, before: func(t *testing.T, _, dir string) {
			if err := os.WriteFile(filepath.Join(dir, onPasteName), []byte(hidesCursor), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "in the second look", want: ErrNoEnter, look: func(t *testing.T, id, dir string, pasted bool) error {
			if pasted {
				asksNow(t, s, b.Path, id, dir, hidesCursor)
			}
			return nil
		}},
		{name: "in the second look, by its progress alone", want: ErrNoEnter, look: func(t *testing.T, id, dir string, pasted bool) error {
			if pasted {
				asksNow(t, s, b.Path, id, dir, saysPaused)
			}
			return nil
		}},
		{name: "the second look says no", want: ErrNoEnter, look: func(_ *testing.T, _, _ string, pasted bool) error {
			if pasted {
				return moved
			}
			return nil
		}},
		{name: "a cursor that doesn't move", want: ErrNoEnter, before: func(t *testing.T, _, dir string) {
			if err := os.WriteFile(filepath.Join(dir, deafName), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			id := fmt.Sprintf("r-0000000000e%d", i)
			dir := asking(t, s, b, id)
			if tt.before != nil {
				tt.before(t, id, dir)
			}
			look := func(_ context.Context, pasted bool) error {
				if tt.look == nil {
					return nil
				}
				return tt.look(t, id, dir, pasted)
			}
			if err := s.SendGuarded(t.Context(), id, "go on", look); !errors.Is(err, tt.want) {
				t.Errorf("SendGuarded = %v, want %v", err, tt.want)
			}
			pasted := errors.Is(tt.want, ErrNoEnter)
			if got := typed(t, s, b.Path, id, dir, ""); pasted && got != "\x1b[200~go on\x1b[201~" || !pasted && got != "" {
				t.Errorf("the agent read %q", got)
			}
			if _, err := os.Stat(filepath.Join(dir, answeredName)); err == nil {
				t.Error("it was answered")
			}
			if !pasted {
				return
			}

			for _, name := range []string{asksName, deafName} {
				if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
					t.Fatal(err)
				}
			}
			waitFor(t, "the agent's prompt again", func() bool { v, err := s.view(t.Context(), b.Path, id); return err == nil && v.ready })
			yes := func(context.Context, bool) error { return nil }
			before := inputOf(dir)
			if err := s.SendGuarded(t.Context(), id, "again", yes); !errors.Is(err, ErrLeft) || inputOf(dir) != before {
				t.Errorf("the next: %v, the agent read %q; want ErrLeft and nothing", err, strings.TrimPrefix(inputOf(dir), before))
			}
			if i > 4 { // once is enough to show that a terminal ends that
				return
			}
			c, err := s.AttachCommand(t.Context(), id, "", model.PlaceTab, model.StatusLineOn, model.ViewFull)
			if err != nil {
				t.Fatal(err)
			}
			tm := runIn(t, c, []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "TERM=xterm-256color"})
			waitFor(t, "the agent's screen", func() bool { return tm.shows(agentMark) })
			tm.send(t, "\x1c")
			if err := tm.exited(t); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the terminal to detach", func() bool { v, err := s.view(t.Context(), b.Path, id); return err == nil && v.ready })
			if err := s.SendGuarded(t.Context(), id, "again", yes); err != nil {
				t.Errorf("once a terminal has shown it: %v", err)
			}
		})
	}
}

// fakeSend is a tmux whose run is taking a paste (or, with old, can't say)
// and whose command named fail is refused, or with cut times out; a timed
// out load stores the text only with stored. It records the commands and
// tracks the buffer as tmux would.
type fakeSend struct {
	fail             string
	cut, stored, old bool
	ran              [][]string
	buffer           bool
}

func (f *fakeSend) run(_ context.Context, c procutil.Cmd) ([]byte, error) {
	args := c.Args[4:] // after -S <socket> -f <config>
	f.ran = append(f.ran, args)
	switch {
	case args[0] == f.fail && f.cut:
		f.buffer = f.buffer || args[0] == "load-buffer" && f.stored
		return nil, procutil.ErrTimeout
	case args[0] == f.fail:
		return nil, &procutil.ExitError{Code: 1, Stderr: "can't find pane"}
	case args[0] == "display-message" && f.old:
		return []byte("r-0000000000c1 0 \n"), nil
	case args[0] == "display-message":
		return []byte("r-0000000000c1 0 1\n"), nil
	case args[0] == "load-buffer":
		f.buffer = true
	case args[0] == "delete-buffer" && !f.buffer:
		return nil, &procutil.ExitError{Code: 1, Stderr: "unknown buffer: " + args[2]}
	case args[0] == "delete-buffer", args[0] == "paste-buffer":
		f.buffer = false
	}
	return nil, nil
}

// fakeServer is a Server whose tmux calls go to run, with a listening
// socket so the server looks up.
func fakeServer(t *testing.T, run func(context.Context, procutil.Cmd) ([]byte, error)) *Server {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "tmux")
	if err := os.WriteFile(bin, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	s := New(shortDir(t), Options{
		LookPaths: func(string) []string { return []string{bin} },
		Run:       run,
		Verify:    func(context.Context, string) bool { return true },
	})
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.recordFile(), []byte(bin+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", s.Socket())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return s
}

// A paste cut short or a failed Enter may have typed the text, so Send
// returns ErrMaybeTyped; a refused paste or a failed load typed nothing.
// Either way no buffer is left, and the text goes to tmux on stdin, never
// on its command line.
func TestSendMaybeTyped(t *testing.T) {
	const id, text = "r-0000000000c1", "a secret reply"
	for _, tt := range []struct {
		name, fail         string
		cut, stored, maybe bool
		lastCommand        string
	}{
		{name: "the paste cut short", fail: "paste-buffer", cut: true, maybe: true, lastCommand: "delete-buffer"},
		{name: "the paste refused", fail: "paste-buffer", lastCommand: "delete-buffer"},
		{name: "Enter refused", fail: "send-keys", maybe: true, lastCommand: "send-keys"},
		{name: "loading refused", fail: "load-buffer", lastCommand: "load-buffer"},
		{name: "loading cut short, the text stored", fail: "load-buffer", cut: true, stored: true, lastCommand: "delete-buffer"},
		{name: "loading cut short, nothing stored", fail: "load-buffer", cut: true, lastCommand: "delete-buffer"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeSend{fail: tt.fail, cut: tt.cut, stored: tt.stored}
			err := fakeServer(t, f.run).Send(t.Context(), id, text)
			if err == nil || errors.Is(err, ErrMaybeTyped) != tt.maybe || strings.Contains(err.Error(), "delete the paste buffer") {
				t.Errorf("Send = %v, want an error, ErrMaybeTyped %v, the buffer deleted", err, tt.maybe)
			}
			if f.buffer {
				t.Error("a buffer holding the text is left")
			}
			if last := f.ran[len(f.ran)-1]; last[0] != tt.lastCommand {
				t.Errorf("the last command %q, want %s", last, tt.lastCommand)
			}
			for _, args := range f.ran {
				if slices.ContainsFunc(args, func(a string) bool { return strings.Contains(a, "secret") }) {
					t.Errorf("tmux's command line holds the text: %q", args)
				}
			}
		})
	}
}

// tmux older than pasteVersion leaves #{bracket_paste_flag} empty, so Send
// can't tell whether the program takes a paste and types nothing.
func TestSendOnAnOlderTmux(t *testing.T) {
	f := &fakeSend{old: true}
	err := fakeServer(t, f.run).Send(t.Context(), "r-0000000000c1", "yes")
	if !errors.Is(err, ErrTooOld) || errors.Is(err, ErrNotReady) || !strings.Contains(err.Error(), "replies need tmux 3.7 or later") {
		t.Errorf("Send = %v, want ErrTooOld saying replies need tmux 3.7", err)
	}
	if len(f.ran) != 1 || f.ran[0][0] != "display-message" {
		t.Errorf("ran %q, want the look alone", f.ran)
	}
}
