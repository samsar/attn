package tmux

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"image/color"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
	"github.com/charmbracelet/x/vt"
	"github.com/creack/pty"

	"github.com/samsar/attn/internal/model"
)

// The test binary doubles, by mode, as the fake agent, as a process that
// creates a run and is killed, and as a held board client; run with
// execRun and a run's file, it acts as attn exec-run.
const (
	// modeEnv is "agent", "still" (never redraws on resize), "plain"
	// (never enables bracketed paste), "lingering" (takes a moment to exit
	// after a hangup, like Claude's shutdown), "stuck" (never exits after
	// one, its shutdown hung), "busy" (redraws constantly), "quits" (on its
	// second ctrl+c, as Codex does in a turn), "asks" (takes a paste as it asks
	// something too), "creator" or "board".
	modeEnv = "ATTN_TMUX_TEST_MODE"
	execRun = "exec-run"
	// idEnv is the run id: a creator creates it in the server at ./tmux,
	// with the agent in its cwd; a board shows it, held, from the server
	// whose directory is its cwd.
	idEnv = "ATTN_TMUX_TEST_ID"
)

// Files the fake agent writes in its cwd: its start report, every input
// read, and each ending signal (plus "ended" when lingering).
const (
	reportName  = "report.json"
	inputName   = "input"
	signalsName = "signals"
)

// lingerFor is how long a lingering agent takes to exit after a hangup;
// replacedWait is how long its replacement waits, matching attn's wait for
// a Claude with no SessionEnd budget of its own.
const (
	lingerFor    = 300 * time.Millisecond
	replacedWait = 75 * time.Second
)

// agentMark is shown on the agent's screen, above what was typed into it.
const agentMark = "FAKE AGENT READY"

func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == execRun {
		fmt.Fprintln(os.Stderr, ExecRun(os.Args[2], func(string, []string) (string, time.Duration) { return "Claude", replacedWait }, os.Stderr, syscall.Exec))
		os.Exit(1)
	}
	switch os.Getenv(modeEnv) {
	case "agent":
		os.Exit(fakeAgent(true, true, 0))
	case "still":
		os.Exit(fakeAgent(false, true, 0))
	case "plain":
		os.Exit(fakeAgent(true, false, 0))
	case "lingering":
		os.Exit(fakeAgent(true, true, lingerFor))
	case "stuck":
		os.Exit(fakeAgent(true, true, time.Hour))
	case "busy":
		os.Exit(busyAgent())
	case "quits":
		os.Exit(quittingAgent())
	case "asks":
		os.Exit(askingAgent())
	case "creator":
		os.Exit(creator())
	case "board":
		os.Exit(boardClient())
	}
	os.Exit(m.Run())
}

// report is what an agent was started with.
type report struct {
	PID  int      `json:"pid"`
	Args []string `json:"args"`
	Cwd  string   `json:"cwd"`
	Env  []string `json:"env"`
}

// fakeAgent mimics Claude Code as far as the runtime sees it: alternate
// screen, raw mode, modifyOtherKeys (CSI > 4;2m, as Claude asks under
// tmux), optional bracketed paste, echoes what is typed, optionally
// redraws on resize, and exits on q, SIGHUP or SIGTERM (noting which),
// lingering if asked.
func fakeAgent(redraw, paste bool, linger time.Duration) int {
	cwd, err := os.Getwd()
	if err != nil {
		return 1
	}
	b, err := json.Marshal(report{PID: os.Getpid(), Args: os.Args[1:], Cwd: cwd, Env: os.Environ()})
	if err != nil || writeFile(reportName, b) != nil {
		return 1
	}
	if st, err := term.MakeRaw(os.Stdin.Fd()); err == nil {
		defer term.Restore(os.Stdin.Fd(), st)
	}
	var typed []byte
	draw := func() {
		fmt.Fprintf(os.Stdout, "\x1b[H\x1b[2J%s\r\nTYPED[%s]", agentMark, typed)
	}
	modes := "\x1b[?1049h\x1b[>4;2m"
	if paste {
		modes += "\x1b[?2004h"
	}
	os.Stdout.WriteString(modes)
	defer os.Stdout.WriteString("\x1b[?2004l\x1b[>4m\x1b[?1049l")
	draw()

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGWINCH, syscall.SIGHUP, syscall.SIGTERM)
	input := make(chan []byte)
	go func() {
		buf := make([]byte, 1024)
		for {
			n, err := os.Stdin.Read(buf)
			if err != nil {
				close(input)
				return
			}
			input <- append([]byte(nil), buf[:n]...)
		}
	}()
	var gaveUp <-chan time.Time
	for {
		select {
		case <-gaveUp:
			return 1
		case s := <-signals:
			if s != syscall.SIGWINCH {
				appendFile(signalsName, []byte(s.String()+"\n"))
				if linger > 0 {
					time.Sleep(linger)
					appendFile(signalsName, []byte("ended\n"))
				}
				return 0
			}
			if redraw {
				draw()
			}
		case chunk, ok := <-input:
			switch {
			case !ok && linger > 0:
				// The terminal hung up: exit via the SIGHUP handling, as
				// Claude does, but give up after 2s if no signal comes.
				input, gaveUp = nil, time.After(2*time.Second)
				continue
			case !ok || bytes.Equal(chunk, []byte("q")):
				return 0
			}
			appendFile(inputName, chunk)
			for _, c := range chunk {
				if c >= 0x20 && c < 0x7f {
					typed = append(typed, c)
				}
			}
			draw()
		}
	}
}

// Files by which a test drives an asking agent, in its cwd: it asks while there is
// asksName, showing so as that says, or from a paste on with onPasteName, which it
// renames so. It shows nothing of what is typed with deafName, and writes answeredName
// once an Enter answers it.
const (
	asksName     = "asks"
	onPasteName  = "asks-on-paste"
	deafName     = "deaf"
	answeredName = "answered"

	hidesCursor = "hides its cursor"
	saysPaused  = "says it is paused"
)

// askingAgent mimics an agent whose TUI takes a paste while it asks something too,
// where Enter answers: it hides its cursor then, or says that its progress is paused.
func askingAgent() int {
	if st, err := term.MakeRaw(os.Stdin.Fd()); err == nil {
		defer term.Restore(os.Stdin.Fd(), st)
	}
	there := func(name string) bool { _, err := os.Stat(name); return err == nil }
	var typed []byte
	pasting, asks := false, ""
	draw := func() {
		shown := typed
		if there(deafName) {
			shown = nil
		}
		fmt.Fprintf(os.Stdout, "\x1b[H\x1b[2J%s\r\n> %s", agentMark, shown)
		switch asks {
		case hidesCursor:
			os.Stdout.WriteString("\x1b[?25l")
		case saysPaused:
			os.Stdout.WriteString("\x1b]9;4;4;50\a")
		default:
			os.Stdout.WriteString("\x1b[?25h\x1b]9;4;0\a")
		}
	}
	os.Stdout.WriteString("\x1b[?2004h")
	draw()
	if writeFile(reportName, []byte("{}")) != nil {
		return 1
	}
	input := make(chan []byte)
	go func() {
		buf := make([]byte, 1024)
		for {
			n, err := os.Stdin.Read(buf)
			if err != nil {
				close(input)
				return
			}
			input <- append([]byte(nil), buf[:n]...)
		}
	}()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGHUP, syscall.SIGTERM)
	look := time.NewTicker(5 * time.Millisecond)
	for {
		select {
		case <-signals:
			return 0
		case <-look.C:
			b, _ := os.ReadFile(asksName)
			if string(b) != asks {
				asks = string(b)
				draw()
			}
		case chunk, ok := <-input:
			if !ok {
				return 0
			}
			appendFile(inputName, chunk)
			if bytes.Contains(chunk, []byte("\x1b[200~")) {
				pasting = true
				_ = os.Rename(onPasteName, asksName) // where a test has put one
			}
			if bytes.Contains(chunk, []byte("\x1b[201~")) {
				pasting = false
			}
			switch enter := !pasting && bytes.HasSuffix(chunk, []byte("\r")); {
			case enter && asks != "":
				appendFile(answeredName, []byte("yes\n"))
			case enter:
				typed = nil
			default:
				for _, c := range chunk {
					if c >= 0x20 && c < 0x7f {
						typed = append(typed, c)
					}
				}
			}
			draw()
		}
	}
}

// busyAgent mimics Claude with its spinner running: it redraws about 30
// times a second, each frame in its own synchronized update, until SIGHUP
// or SIGTERM.
func busyAgent() int {
	if st, err := term.MakeRaw(os.Stdin.Fd()); err == nil {
		defer term.Restore(os.Stdin.Fd(), st)
	}
	os.Stdout.WriteString("\x1b[?1049h")
	defer os.Stdout.WriteString("\x1b[?1049l")
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGHUP, syscall.SIGTERM)
	frames := time.NewTicker(time.Second / 30)
	defer frames.Stop()
	for i := 0; ; i++ {
		select {
		case <-signals:
			return 0
		case <-frames.C:
			fmt.Fprintf(os.Stdout, "\x1b[?2026h\x1b[H%s\r\n%c working\x1b[J\x1b[?2026l", agentMark, `|/-\`[i%4])
		}
	}
}

// quittingAgent mimics Codex in a turn: its first ctrl+c stops the turn and
// the second quits, which it notes, as it does a hangup, which ends it at once.
func quittingAgent() int {
	cwd, err := os.Getwd()
	if err != nil {
		return 1
	}
	b, err := json.Marshal(report{PID: os.Getpid(), Args: os.Args[1:], Cwd: cwd, Env: os.Environ()})
	if err != nil {
		return 1
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGHUP)
	st, err := term.MakeRaw(os.Stdin.Fd())
	if err != nil {
		return 1
	}
	defer term.Restore(os.Stdin.Fd(), st)
	if writeFile(reportName, b) != nil {
		return 1
	}
	os.Stdout.WriteString("\x1b[?1049h\x1b[H" + agentMark)
	keys := make(chan byte)
	go func() {
		buf := make([]byte, 1)
		for {
			if _, err := os.Stdin.Read(buf); err != nil {
				return // the hangup says why
			}
			keys <- buf[0]
		}
	}()
	for stopped := false; ; {
		select {
		case <-signals:
			appendFile(signalsName, []byte("hangup\n"))
			return 0
		case key := <-keys:
			appendFile(inputName, []byte{key})
			if key != ctrlC {
				continue
			}
			if stopped {
				appendFile(signalsName, []byte("quit\n"))
				return 0
			}
			stopped = true
		}
	}
}

// ctrlC is what a program that reads its terminal raw gets for ctrl+c.
const ctrlC = 0x03

func appendFile(path string, b []byte) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	// A lost write shows up as a test failure on read.
	_, _ = f.Write(b)
}

// creator creates a run as the daemon does, then waits to be killed.
func creator() int {
	cwd, err := os.Getwd()
	if err != nil {
		return 1
	}
	self, err := os.Executable()
	if err != nil {
		return 1
	}
	s := New(filepath.Join(cwd, "tmux"), Options{Env: os.Environ(), Exec: []string{self, execRun}})
	spec := Spec{ID: os.Getenv(idEnv), Dir: cwd, Argv: []string{self}, Env: agentEnv()}
	if _, err := s.Create(context.Background(), spec); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	time.Sleep(time.Minute)
	return 0
}

// boardClient acts as attn attach --board with a held terminal: it execs
// BoardCommand's command, held by this process's pid.
func boardClient() int {
	cwd, err := os.Getwd()
	if err != nil {
		return 1
	}
	s := New(cwd, Options{Env: os.Environ()})
	c, err := s.BoardCommand(context.Background(), os.Getenv(idEnv), model.StatusLineOn, model.ViewFull, os.Getpid())
	if err == nil {
		err = syscall.Exec(c.Path, append([]string{c.Path}, c.Args...), os.Environ())
	}
	fmt.Fprintln(os.Stderr, err)
	return 1
}

func agentEnv() []string { return envOf("agent") }

// envOf is the environment for running the test binary in mode.
func envOf(mode string) []string {
	return []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", modeEnv + "=" + mode}
}

// readReport waits for the agent in dir to start and returns its report.
func readReport(t *testing.T, dir string) report {
	t.Helper()
	var r report
	waitFor(t, "the agent to start", func() bool {
		b, err := os.ReadFile(filepath.Join(dir, reportName))
		return err == nil && json.Unmarshal(b, &r) == nil
	})
	return r
}

// waitFor polls cond for up to 10s. Its failure names what it waited for,
// never a screen's contents.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("waited 10s for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func alive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

// terminal is a pty running a command, rendered by an emulator that
// answers the queries a real terminal answers.
type terminal struct {
	cmd  *exec.Cmd
	ptm  *os.File
	emu  *vt.SafeEmulator
	done chan error
	// drawn is closed once all output has been read and nothing holds the
	// pty open.
	drawn chan struct{}

	mu  sync.Mutex
	out bytes.Buffer
}

// runIn runs c in a 100×30 terminal until it exits or the test ends.
func runIn(t *testing.T, c Command, env []string) *terminal {
	t.Helper()
	return runSized(t, c, env, 100, 30, nil)
}

// runSized is runIn with a w×h terminal that reports bg as its background
// (black for nil).
func runSized(t *testing.T, c Command, env []string, w, h uint16, bg color.Color) *terminal {
	t.Helper()
	emu := vt.NewSafeEmulator(int(w), int(h))
	if bg != nil {
		emu.SetBackgroundColor(bg)
	}
	cmd := exec.Command(c.Path, c.Args...)
	cmd.Env = env
	ptm, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: w, Rows: h})
	if err != nil {
		t.Fatal(err)
	}
	tm := &terminal{cmd: cmd, ptm: ptm, emu: emu, done: make(chan error, 1), drawn: make(chan struct{})}
	// Relay the emulator's answers to tmux's terminal queries until stop.
	stop, answering := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(answering)
		buf := make([]byte, 1024)
		for {
			n, err := tm.emu.Read(buf)
			if err != nil {
				return
			}
			select {
			case <-stop:
				return
			default:
			}
			if _, err := ptm.Write(buf[:n]); err != nil {
				// The pane is gone. Keep reading: the cleanup's status
				// query must have a reader, or its write blocks forever
				// and the test times out.
				continue
			}
		}
	}()
	go func() {
		defer close(tm.drawn)
		buf := make([]byte, 32<<10)
		for {
			n, err := ptm.Read(buf)
			if n > 0 {
				tm.mu.Lock()
				tm.out.Write(buf[:n])
				tm.mu.Unlock()
				tm.emu.Write(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	go func() { tm.done <- cmd.Wait() }()
	t.Cleanup(func() {
		cmd.Process.Kill()
		ptm.Close()
		<-tm.drawn
		// A status query makes the emulator answer, waking the reader so
		// it sees stop; closing the emulator instead would race its read.
		close(stop)
		tm.emu.Write([]byte("\x1b[5n"))
		<-answering
	})
	return tm
}

func (tm *terminal) shows(text string) bool {
	return strings.Contains(ansi.Strip(tm.emu.Render()), text)
}

func (tm *terminal) wrote(text string) bool {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	return strings.Contains(tm.out.String(), text)
}

// lastRow returns a copy of the bottom row's cells, since the screen's own
// cells change as tmux draws.
func (tm *terminal) lastRow() []uv.Cell {
	lines := strings.Split(tm.emu.Render(), "\n")
	row := vt.NewEmulator(tm.emu.Width(), 1)
	if _, err := row.Write([]byte(lines[len(lines)-1])); err != nil {
		return nil
	}
	cells := make([]uv.Cell, row.Width())
	for x := range cells {
		if c := row.CellAt(x, 0); c != nil {
			cells[x] = *c
		}
	}
	return cells
}

// text joins the cells' content, a blank cell as a space.
func text(cells []uv.Cell) string {
	var b strings.Builder
	for _, c := range cells {
		b.WriteString(cmp.Or(c.Content, " "))
	}
	return b.String()
}

func (tm *terminal) send(t *testing.T, b string) {
	t.Helper()
	if _, err := tm.ptm.Write([]byte(b)); err != nil {
		t.Fatal(err)
	}
}

// exited waits up to 10s for the command to exit and for its output to be
// read. On Linux the last output can still be in flight after exit; it has
// all arrived once nothing (tmux's server included) holds the pty open.
func (tm *terminal) exited(t *testing.T) error {
	t.Helper()
	deadline := time.After(10 * time.Second)
	var err error
	select {
	case err = <-tm.done:
	case <-deadline:
		t.Fatal("the command didn't exit within 10s")
	}
	select {
	case <-tm.drawn:
	case <-deadline:
		t.Fatal("the terminal was still open 10s after the command began to exit")
	}
	return err
}

// inputOf returns everything the agent in dir has read.
func inputOf(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, inputName))
	if err != nil {
		return ""
	}
	return string(b)
}

// shortDir returns a server directory short enough for its socket:
// t.TempDir() under macOS's $TMPDIR with a long test name exceeds the
// 103-byte socket path limit.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "tmx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove %s: %v", dir, err)
		}
	})
	return filepath.Join(dir, "tmux")
}
