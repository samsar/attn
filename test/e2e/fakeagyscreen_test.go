//go:build e2e

package e2e

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/x/term"
)

// Files of the user's home by which a test and the screen of an agy that attn runs
// speak; its pid ends the name of each.
const (
	// agyAnswered has a line for each question that was answered at the keyboard, with
	// what was at its prompt by then.
	agyAnswered = "agy-answered-"
	// agyRaises is how long after the next paste (time.Duration) it goes on by itself
	// and asks for your approval, as at the end of a command it left running.
	agyRaises = "agy-raises-"
)

// agyMark is on the screen of an agy that attn runs.
const agyMark = "FAKE AGY READY"

// agyScreen is that screen. As agy's, it takes a paste at its prompt and while it asks
// you something too, when it hides its cursor and says that its progress is paused.
// Enter sends what is at the prompt, or answers yes.
type agyScreen struct {
	asks  string // the conversation that asks, "" for none
	typed []byte
}

// screen takes over the terminal of one that attn runs, and reads it until that is gone.
func (a *agyRun) screen() error {
	if os.Getenv(hooksEnv) != "" || os.Getenv("TMUX") == "" {
		return nil
	}
	if _, err := term.MakeRaw(os.Stdin.Fd()); err != nil {
		return err
	}
	a.shown = &agyScreen{}
	os.Stdout.WriteString("\x1b[?2004h")
	a.draws()
	go func() {
		var read []byte
		buf := make([]byte, 1)
		for {
			if _, err := os.Stdin.Read(buf); err != nil {
				return
			}
			read = append(read, buf[0])
			a.mu.Lock()
			err := a.reads(read)
			a.mu.Unlock()
			if err != nil {
				_ = appendLine(agyNotes(agyAnswered+strconv.Itoa(os.Getpid())), "the fake failed: "+err.Error())
			}
		}
	}()
	return nil
}

// draws shows its prompt, and whether it asks.
func (a *agyRun) draws() {
	if a.shown == nil {
		return
	}
	state := "\x1b[?25h\x1b]9;4;0\a"
	if a.shown.asks != "" {
		state = "\x1b[?25l\x1b]9;4;4;50\a"
	}
	fmt.Fprintf(os.Stdout, "\x1b[H\x1b[2J%s\r\n> %s%s", agyMark, bytes.ReplaceAll(a.shown.typed, []byte("\r"), []byte("\r\n")), state)
}

// asking has it show that conversation id asks something, "" for none.
func (a *agyRun) asking(id string) {
	if a.shown != nil {
		a.shown.asks = id
		a.draws()
	}
}

// reads takes in the last byte of read, all that was typed until now.
func (a *agyRun) reads(read []byte) error {
	s, c := a.shown, read[len(read)-1]
	pasting := bytes.Count(read, []byte(pasteStart)) > bytes.Count(read, []byte(pasteEnd))
	defer a.draws()
	switch {
	case bytes.HasSuffix(read, []byte(pasteStart)), bytes.HasSuffix(read, []byte(pasteEnd)):
		s.typed = s.typed[:len(s.typed)-len(pasteStart)+2] // its escape was never there
		if pasting {
			return nil
		}
		return a.raises()
	case !pasting && c == 0x03:
		return syscall.Kill(os.Getpid(), syscall.SIGTERM)
	case !pasting && c == 0x15: // ctrl+u
		s.typed = nil
	case !pasting && s.asks != "" && (c == '\r' || c == '1' || c == 'y'):
		id := s.asks
		if err := appendLine(agyNotes(agyAnswered+strconv.Itoa(os.Getpid())), string(s.typed)); err != nil {
			return err
		}
		_, err := a.goOn(id, "answer", "yes")
		return err
	case !pasting && c == '\r':
		text := strings.ReplaceAll(string(s.typed), "\r", "\n")
		s.typed = nil
		if text == "" {
			return nil
		}
		_, err := a.prompt(a.shows, text)
		return err
	case c >= 0x20 || c == '\r' || c == '\t':
		s.typed = append(s.typed, c)
	}
	return nil
}

// raises has it ask by itself as long after this as the test says, once.
func (a *agyRun) raises() error {
	path := agyNotes(agyRaises + strconv.Itoa(os.Getpid()))
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	after, parseErr := time.ParseDuration(string(b))
	if err := errors.Join(err, parseErr, os.Remove(path)); err != nil {
		return err
	}
	time.AfterFunc(after, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		err := a.now(a.shows, true, "RUNNING")
		_, callErr := a.calls(a.shows, "")
		_, waitErr := a.goOn(a.shows, "waits", "run_command touch e2e-never")
		if err = errors.Join(err, callErr, waitErr); err != nil {
			_ = appendLine(agyNotes(agyAnswered+strconv.Itoa(os.Getpid())), "the fake failed: "+err.Error())
		}
	})
	return nil
}
