//go:build e2e

package e2e

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/vt"
	"github.com/creack/pty"
)

// Your keys, with the real binary: saving config.yaml while the daemon
// runs changes the served keys and the board's hints without a restart.
// The board rebinds a key from ? into config.yaml, keeping the file's
// other lines, and applies it at once, refusing ctrl+c meanwhile rather
// than quitting. A bad save keeps the keys, with a toast saying why.
func TestYourKeys(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAttn(t)
	h := shortHome(t)
	configDir := t.TempDir()
	alpha := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/alpha", name: "alpha-name", sessionID: "00000000-0000-4000-8000-0000000000a1", status: "idle"}
	agentsFile := writeAgents(t, []session{alpha})
	stopDaemonAtEnd(t, h)
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+self,
		modeEnv+"=claude",
		agentsEnv+"="+agentsFile,
		"GORACE=atexit_sleep_ms=0",
		"TERM=xterm-256color",
	)
	if out, code := attn(t, bin, env, "agents", "--plain"); code != 0 {
		t.Fatalf("attn agents: exit %d\n%s", code, out)
	}

	// A save while the daemon runs.
	const file = "# my keys\nkeys:\n  archived: A   # capital\n  move_down: [z, down]\n" + fullView
	if err := os.WriteFile(h.Config(), []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, "the saved keys", func() (string, bool) {
		out, _ := attn(t, bin, env, "keys", "--plain")
		return out, strings.Contains(out, "board\tA\tarchived\tyours\n") && strings.Contains(out, "board\tz\tmove_down\tyours\n")
	})
	if out, code := attn(t, bin, env, "--snapshot", "120x30"); code != 0 || !strings.Contains(out, "A  archived →") || strings.Contains(out, "a  archived →") {
		t.Errorf("the snapshot's hints: exit %d\n%s", code, out)
	}
	if out, code := attn(t, bin, env, "keys", "check"); code != 0 || !strings.Contains(out, "ok, 2 bindings with keys of yours") {
		t.Errorf("attn keys check: exit %d\n%s", code, out)
	}

	// The board: ?, then Archived's row (the tenth, by arrow), r, ctrl+c, then
	// O.
	b := startBoard(t, bin, env)
	b.waitFor(t, "A  archived →")
	b.waitFor(t, "┌┐┼┼┌┐")
	b.checkCardEdges(t)
	b.send(t, "?")
	b.waitFor(t, "/ search keys, what they do, where they act")
	b.send(t, strings.Repeat("\x1b[B", 9))
	b.waitFor(t, "Archived · on the board · yours; a by default")
	b.send(t, "r")
	b.waitFor(t, "press the new key for Archived")
	b.send(t, "\x03")
	b.waitFor(t, "ctrl+c always quits, so nothing else takes it")
	b.send(t, "O")
	b.waitFor(t, "Archived is O now, saved in config.yaml")
	got, err := os.ReadFile(h.Config())
	if err != nil || string(got) != "# my keys\nkeys:\n  archived: O   # capital\n  move_down: [z, down]\n"+fullView {
		t.Errorf("config.yaml after the rebinding: %v\n%s", err, got)
	}
	b.send(t, "\x1b")
	b.waitFor(t, "O  archived →")

	// A bad save: the keys stay, and a toast says why.
	if err := os.WriteFile(h.Config(), []byte("keys:\n  archived: O\n  park: X\n"+fullView), 0o600); err != nil {
		t.Fatal(err)
	}
	b.waitFor(t, "config.yaml, line 3, column 9")
	if !strings.Contains(b.screen(), "O  archived →") {
		t.Errorf("the keys changed with a bad save:\n%s", b.screen())
	}
	b.send(t, "\x03")
	b.wait(t)

	if out, code := attn(t, bin, env, "keys", "check"); code != 1 || !strings.Contains(out, "config.yaml:3:9: X is both Park and Drop on the board") {
		t.Errorf("attn keys check on the bad save: exit %d\n%s", code, out)
	}
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{alpha.name, alpha.cwd})
}

// waitForOutput runs get until it reports done, for at most 10 s.
func waitForOutput(t *testing.T, what string, get func() (string, bool)) {
	t.Helper()
	waitForOutputWithin(t, what, 10*time.Second, get)
}

func waitForOutputWithin(t *testing.T, what string, d time.Duration, get func() (string, bool)) {
	t.Helper()
	deadline := time.Now().Add(d)
	for {
		out, done := get()
		if done {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: never came:\n%s", what, out)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// board is the real board in a pseudo-terminal, drawn by an emulator; out
// is everything it wrote.
type board struct {
	cmd  *exec.Cmd
	ptm  *os.File
	emu  *vt.SafeEmulator
	done chan error

	mu  sync.Mutex
	out bytes.Buffer
}

// boardOnMacOS skips the rest of a test off macOS: the board is macOS-only
// for now, a Linux node runs none, and these tests time a terminal's
// frames, which an emulated container can't keep up with.
func boardOnMacOS(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("the board is macOS's alone: a Linux node runs none")
	}
}

// startBoard runs the board at 120×32 until it quits or the test ends.
func startBoard(t *testing.T, bin string, env []string) *board {
	t.Helper()
	return startBoardWith(t, exec.Command(bin), env)
}

// startBoardWith runs cmd (the board, or what runs it) at 120×32 until it
// quits or the test ends.
func startBoardWith(t *testing.T, cmd *exec.Cmd, env []string) *board {
	t.Helper()
	return startBoardIn(t, cmd, env, false)
}

// startBoardIn is startBoardWith in a terminal that, with answers, answers
// the board's OSC 7501 program status probe as iTerm2 3.7.5+ does, and
// otherwise answers none of the board's queries.
func startBoardIn(t *testing.T, cmd *exec.Cmd, env []string, answers bool) *board {
	t.Helper()
	boardOnMacOS(t)
	const w, h = 120, 32
	cmd.Env = env
	ptm, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: w, Rows: h})
	if err != nil {
		t.Fatal(err)
	}
	b := &board{cmd: cmd, ptm: ptm, emu: vt.NewSafeEmulator(w, h), done: make(chan error, 1)}
	// The board's queries go unanswered, as in a terminal that doesn't know
	// them: the emulator's answers are read and dropped until stop.
	stop, discarding := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(discarding)
		buf := make([]byte, 4<<10)
		for {
			if _, err := b.emu.Read(buf); err != nil {
				return
			}
			select {
			case <-stop:
				return
			default:
			}
		}
	}()
	drawing := make(chan struct{})
	go func() {
		defer close(drawing)
		buf := make([]byte, 32<<10)
		answered := 0
		for {
			n, err := ptm.Read(buf)
			if n > 0 {
				b.mu.Lock()
				b.out.Write(buf[:n])
				b.mu.Unlock()
				b.emu.Write(buf[:n])
				if answers {
					answered = b.answerProbes(answered)
				}
			}
			if err != nil {
				return
			}
		}
	}()
	go func() { b.done <- cmd.Wait() }()
	t.Cleanup(func() {
		cmd.Process.Kill()
		ptm.Close()
		<-drawing
		// A status query makes the emulator answer, which wakes the reader so it
		// can stop. Closing the emulator instead would race its reads.
		close(stop)
		b.emu.Write([]byte("\x1b[5n"))
		<-discarding
	})
	return b
}

// answerProbes answers each program status probe the board wrote past the
// first answered ones, echoing the probe's body as a terminal that knows
// the protocol does, and returns how many are answered now.
func (b *board) answerProbes(answered int) int {
	probes := strings.Count(b.written(), ansi.RequestProgramStatusSupport)
	for ; answered < probes; answered++ {
		if _, err := b.ptm.Write([]byte("\x1b]7501;?\x1b\\")); err != nil {
			return answered
		}
	}
	return answered
}

// checkCardEdges checks the terminal draws a card's outline as the board
// does: its left edge one cell, the corner above it blank, and its top
// edge one cell each from the next cell on.
func (b *board) checkCardEdges(t *testing.T) {
	t.Helper()
	for y := 1; y < b.emu.Height(); y++ {
		for x := 0; x+1 < b.emu.Width(); x++ {
			if edge := b.emu.CellAt(x, y); edge == nil || edge.Content != "▕" {
				continue
			}
			edge, corner, top, next := b.emu.CellAt(x, y), b.emu.CellAt(x, y-1), b.emu.CellAt(x+1, y-1), b.emu.CellAt(x+2, y-1)
			if edge.Width != 1 || corner.Content != " " || top.Content != "▁" || top.Width != 1 || next.Content != "▁" {
				t.Errorf("a card's edge at %d,%d: %q (%d wide) under %q and %q%q (%d wide)", x, y, edge.Content, edge.Width, corner.Content, top.Content, next.Content, top.Width)
			}
			return
		}
	}
	t.Errorf("no card on the screen:\n%s", b.screen())
}

func (b *board) written() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.out.String()
}

// waitForWritten waits up to 10 s until the board's output from byte
// since on holds every one of want.
func (b *board) waitForWritten(t *testing.T, what string, since int, want ...string) {
	t.Helper()
	waitForOutput(t, what, func() (string, bool) {
		out := b.written()[since:]
		for _, w := range want {
			if !strings.Contains(out, w) {
				return fmt.Sprintf("%q", out[max(len(out)-400, 0):]), false
			}
		}
		return "", true
	})
}

func (b *board) screen() string { return ansi.Strip(b.emu.Render()) }

func (b *board) send(t *testing.T, keys string) {
	t.Helper()
	if _, err := b.ptm.Write([]byte(keys)); err != nil {
		t.Fatal(err)
	}
}

// waitFor waits up to 10 s for the screen to show text.
func (b *board) waitFor(t *testing.T, text string) {
	t.Helper()
	b.waitForWithin(t, text, 10*time.Second)
}

func (b *board) waitForWithin(t *testing.T, text string, d time.Duration) {
	t.Helper()
	waitForOutputWithin(t, "the board showing "+text, d, func() (string, bool) {
		s := b.screen()
		return s, strings.Contains(s, text)
	})
}

// waitForAgents waits up to 10 s for the whole board, holding n agents.
func (b *board) waitForAgents(t *testing.T, n int) {
	t.Helper()
	waitForOutputWithin(t, fmt.Sprintf("the board holding %d agents", n), 10*time.Second, func() (string, bool) {
		s := b.screen()
		total, ok := boardTotal(s)
		return s, ok && total == n
	})
}

// waitForBoard waits up to 10 s for the whole board, however many agents
// it holds.
func (b *board) waitForBoard(t *testing.T) {
	t.Helper()
	waitForOutputWithin(t, "the whole board", 10*time.Second, func() (string, bool) {
		s := b.screen()
		_, ok := boardTotal(s)
		return s, ok
	})
}

// wait waits for the board to quit, and fails unless it exited 0.
func (b *board) wait(t *testing.T) {
	t.Helper()
	select {
	case err := <-b.done:
		if err != nil {
			t.Errorf("the board ended: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("the board didn't quit")
	}
}
