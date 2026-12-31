package terminal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/creack/pty"
	"golang.org/x/sys/unix"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal/tty"
)

// lendsTerminal has this test binary stand in for the board: it lends its
// terminal to the sign-in its next argument runs, then reads keys;
// lendsToEditor to the editor.
const (
	lendsTerminal = "lends-terminal"
	lendsToEditor = "lends-to-editor"
)

// lendTerminal is the board's part: SIGINT ends its context, as in attn's
// main, the sign-in or editor argv has its terminal, and once that is back it reads
// keys until q. Each thing it writes is one the test waits for.
func lendTerminal(argv []string, to func(context.Context, []string) *Handover) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fd := os.Stdin.Fd()
	found, err := term.GetState(fd)
	if err != nil {
		fmt.Println("not a terminal:", err)
		return 1
	}
	found.Lflag |= unix.TOSTOP // as stty tostop has it
	if err := term.SetState(fd, found); err != nil {
		fmt.Println("stty tostop:", err)
		return 1
	}
	h := to(ctx, argv)
	h.SetStdin(os.Stdin)
	h.SetStdout(os.Stdout)
	h.SetStderr(os.Stderr)
	ran := h.Run()
	herr, _ := errors.AsType[*HandoverError](ran)
	after, err := term.GetState(fd)
	if err != nil {
		fmt.Println("no terminal after:", err)
		return 1
	}
	group, err := tty.Foreground(fd)
	fmt.Printf("<back: failed %v, left %v, modes as found %v, in the foreground %v, asked to end %v>\r\n",
		ran != nil, herr != nil && herr.Left, *after == *found, err == nil && group == unix.Getpgrp(), ctx.Err() != nil)
	if ctx.Err() != nil {
		return 0
	}
	if _, err := term.MakeRaw(fd); err != nil {
		fmt.Println("make raw:", err)
		return 1
	}
	fmt.Print("<reading>")
	for key := make([]byte, 1); key[0] != 'q'; {
		if _, err := os.Stdin.Read(key); err != nil {
			return 1
		}
		fmt.Printf("<key %q>", key)
	}
	return 0
}

// lent is a board that lends its terminal, a job there of a shell, as yours
// is: the terminal stops one of those that changes it from the background.
type lent struct {
	ptm *os.File
	cmd *exec.Cmd

	mu  sync.Mutex
	out bytes.Buffer
}

func lends(t *testing.T, argv ...string) *lent { return lendsAs(t, lendsTerminal, argv...) }

func lendsAs(t *testing.T, as string, argv ...string) *lent {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	l := &lent{cmd: exec.Command("/bin/sh", append([]string{"-m", "-c", `"$0" "$@"; echo "<over: $?>"`, self, as}, argv...)...)}
	if l.ptm, err = pty.Start(l.cmd); err != nil {
		t.Fatal(err)
	}
	read := make(chan struct{})
	go func() {
		defer close(read)
		_, _ = io.Copy(l, l.ptm)
	}()
	t.Cleanup(func() {
		_ = l.cmd.Process.Kill() // its terminal then hangs up on what it runs
		_ = l.cmd.Wait()
		l.ptm.Close()
		<-read
	})
	return l
}

func (l *lent) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.out.Write(p)
}

func (l *lent) shows() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.out.String()
}

func (l *lent) types(t *testing.T, keys string) {
	t.Helper()
	if _, err := l.ptm.WriteString(keys); err != nil {
		t.Fatal(err)
	}
}

func (l *lent) awaits(t *testing.T, text string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(l.shows(), text); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no %q on the terminal:\n%q", text, l.shows())
		}
	}
}

// awaitsKeys waits for text, then for the terminal to be the sign-in's, its
// keys echoed and ctrl+c a signal.
func (l *lent) awaitsKeys(t *testing.T, text string) {
	t.Helper()
	l.awaits(t, text)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		// The terminal's modes, read from its other end.
		modes, err := term.GetState(l.ptm.Fd())
		if err != nil {
			t.Fatal(err)
		}
		if modes.Lflag&unix.ISIG != 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("ctrl+c never signals at the sign-in")
		}
	}
}

// backToTheBoard waits for the board to have its terminal back as it was,
// the sign-in left or not, and to read none of what was typed at that: only
// q, typed since.
func (l *lent) backToTheBoard(t *testing.T, failed, left bool) {
	t.Helper()
	l.awaits(t, fmt.Sprintf("<back: failed %v, left %v, modes as found true, in the foreground true, asked to end false>", failed, left))
	l.awaits(t, "<reading>")
	l.types(t, "q")
	l.awaits(t, `<key "q">`)
	if n := strings.Count(l.shows(), "<key "); n != 1 {
		t.Errorf("the board read keys typed at the sign-in:\n%q", l.shows())
	}
}

// ctrl+c ends a sign-in that is still connecting, which reads nothing, and
// only that: the board is back, with nothing typed meanwhile acting on it.
func TestSignInEndsAtCtrlC(t *testing.T) {
	l := lends(t, "/bin/sh", "-c", `printf '<connecting>'; exec sleep 600`)
	l.awaitsKeys(t, "<connecting>")
	l.types(t, "Xy\r")
	l.awaits(t, "Xy") // echoed
	l.types(t, "\x03")
	l.backToTheBoard(t, true, true)
}

// What you typed at a sign-in that never read it is nothing to the board:
// in Hosts, X then y destroys a host.
func TestSignInDiscardsWhatWasTyped(t *testing.T) {
	for name, exit := range map[string]string{"failed": "255", "ended well": "0"} {
		t.Run(name, func(t *testing.T) {
			goes := filepath.Join(t.TempDir(), "goes")
			if err := syscall.Mkfifo(goes, 0o600); err != nil {
				t.Fatal(err)
			}
			l := lends(t, "/bin/sh", "-c", `printf '<connecting>'; read -r _ < "$0"; exit "$1"`, goes, exit)
			l.awaitsKeys(t, "<connecting>")
			l.types(t, "Xy\rXy")
			l.awaits(t, "Xy\r\nXy") // echoed, so typed
			if err := os.WriteFile(goes, []byte("\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			l.backToTheBoard(t, exit != "0", false)
		})
	}
}

// A sign-in is in the terminal's foreground, where ctrl+c is the one key
// that signals: nothing would bring back one ctrl+z stopped. It may read the
// terminal from the start, and write to it though it is another group's.
func TestSignInHasTheForeground(t *testing.T) {
	l := lends(t, "/bin/sh", "-c", `printf 'code? '; read -r code; stty -a; echo "got $code"; echo "attn: no" >&2; exit 1`)
	l.awaitsKeys(t, "code? ")
	l.types(t, "abc\r")
	l.backToTheBoard(t, true, false)
	modes := strings.ReplaceAll(l.shows(), " = ", "=")
	fields := strings.FieldsFunc(modes, func(r rune) bool { return strings.ContainsRune(" ;\r\n", r) })
	for _, want := range []string{"isig", "icanon", "echo", "intr=^C", "susp=<undef>", "quit=<undef>", "-tostop"} {
		if !slices.Contains(fields, want) {
			t.Errorf("the sign-in's terminal isn't %s:\n%s", want, modes)
		}
	}
	if !strings.Contains(l.shows(), "got abc\r\n") {
		t.Errorf("the sign-in read something else:\n%s", l.shows())
	}
}

// One that can't start leaves the board its terminal.
func TestSignInCantStartThere(t *testing.T) {
	l := lends(t, filepath.Join(t.TempDir(), "attn"))
	l.backToTheBoard(t, true, false)
}

// Stopping the board with a signal while a sign-in has the terminal ends
// that too.
func TestSignInEndsWithTheBoard(t *testing.T) {
	l := lends(t, "/bin/sh", "-c", `printf '<pid %d>' "$PPID"; printf '<connecting>'; exec sleep 600`)
	l.awaits(t, "<connecting>")
	_, shown, _ := strings.Cut(l.shows(), "<pid ")
	shown, _, _ = strings.Cut(shown, ">")
	board, err := strconv.Atoi(shown)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(board, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	l.awaits(t, "asked to end true>")
}

// In a terminal the board isn't in the foreground of, a sign-in has it as
// attn attach does, quiet; what was typed at it is discarded all the same,
// and what was typed as attn attach ended is left for the board.
func TestHandoverDiscards(t *testing.T) {
	for _, tt := range []struct {
		name string
		lend func(ctx context.Context, argv []string) *Handover
		left string
	}{
		{"a sign-in", func(ctx context.Context, argv []string) *Handover {
			return NewSignIn(ctx, "sb6", model.HarnessClaude, argv)
		}, ""},
		{"attn attach", NewHandover, "Xy"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ptm, pts, err := pty.Open()
			if err != nil {
				t.Fatal(err)
			}
			defer ptm.Close()
			defer pts.Close()
			if _, err := term.MakeRaw(pts.Fd()); err != nil {
				t.Fatal(err)
			}
			// It reads the first key typed, so the others are there as it ends.
			h := tt.lend(t.Context(), []string{"/bin/sh", "-c", "stty -a; dd bs=1 count=1 2>/dev/null"})
			var out bytes.Buffer
			h.SetStdin(pts)
			h.SetStdout(&out)
			if _, err := ptm.WriteString("aXy"); err != nil {
				t.Fatal(err)
			}
			if err := h.Run(); err != nil {
				t.Fatal(err)
			}
			// What attn attach prints is the board's, not the terminal's.
			if fields := strings.Fields(out.String() + string(h.said.buf)); !slices.Contains(fields, "-isig") || !slices.Contains(fields, "-echo") {
				t.Errorf("a terminal with signals or echo:\n%s%s", out.String(), h.said.buf)
			}
			if _, err := ptm.WriteString("q"); err != nil {
				t.Fatal(err)
			}
			var left []byte
			for key := make([]byte, 1); ; left = append(left, key[0]) {
				if _, err := pts.Read(key); err != nil {
					t.Fatal(err)
				}
				if key[0] == 'q' {
					break
				}
			}
			if string(left) != tt.left {
				t.Errorf("the board is left %q, want %q", left, tt.left)
			}
		})
	}
}
