//go:build e2e

package e2e

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/charmbracelet/x/term"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

const (
	// codexEnds and codexPresses are the files of Codex's home where a fake one
	// records how it ended, and each ctrl+c.
	codexEnds    = "e2e-ends"
	codexPresses = "e2e-presses"
	// codexDeaf is the file of a folder this Codex takes no ctrl+c in, and codexSlow
	// of one where it takes 3 s to end on a signal.
	codexDeaf = "deaf"
	codexSlow = "slow"
	// codexQuit is a codexEnd's How for one that ctrl+c ended; for one a signal
	// ended it is the signal's.
	codexQuit = "quit"
)

type codexEnd struct {
	PID int    `json:"pid"`
	How string `json:"how"`
}

// ends are how the Codexes that ended did, the last one last.
func (c codexTest) ends(t *testing.T) []codexEnd {
	t.Helper()
	return ocLines[codexEnd](t, c.home, codexEnds)
}

// codexTUI ends as Codex's TUI does. The first ctrl+c stops the turn, and the
// next quits, which ends the command that the turn runs, runs the last hooks and
// leaves the terminal as it was. While another of its threads is in a turn, as
// one that a /new left there, it asks first, in a dialog that the next ctrl+c
// closes, so that no number of them ends it. A signal ends it there and then: the
// commands run on, and the terminal's modes stay.
type codexTUI struct {
	home  string
	modes *term.State
	// typed, where set, is given each line that you type in it.
	typed chan<- string

	mu     sync.Mutex
	thread string                // the one it shows
	turns  map[string]*codexWork // those that ran a command, by thread
	asks   bool                  // its dialog is open
}

// codexWork is a thread's turn: the command it runs, and whether it was
// stopped, which leaves the command running.
type codexWork struct {
	command *exec.Cmd
	stopped bool
}

func newCodexTUI(home string, typed chan<- string) (*codexTUI, error) {
	c := &codexTUI{home: home, typed: typed, turns: map[string]*codexWork{}}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGHUP, syscall.SIGTERM)
	go func() {
		by := <-signals
		if _, err := os.Stat(codexSlow); err == nil {
			time.Sleep(3 * time.Second)
		}
		c.end(by.String())
	}()
	var err error
	if c.modes, err = term.MakeRaw(os.Stdin.Fd()); err != nil {
		return nil, err
	}
	fmt.Print("\x1b[?2004h")
	go func() {
		key := make([]byte, 1)
		var line []byte
		for {
			if _, err := os.Stdin.Read(key); err != nil {
				return // a signal says why
			}
			switch {
			case key[0] == 0x03:
				c.interrupt()
			case c.typed == nil:
			case key[0] == '\r':
				c.typed <- string(line)
				line = line[:0]
			default:
				line = append(line, key[0])
			}
		}
	}()
	return c, nil
}

func (c *codexTUI) shows(thread string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.thread = thread
}

// work has the turn of the thread it shows run text, in a session of its own, as
// Codex runs a command, so that no hangup of the terminal's reaches it.
func (c *codexTUI) work(text string) error {
	cmd := exec.Command("/bin/sh", "-c", text)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.turns[c.thread] = &codexWork{command: cmd}
	return nil
}

func (c *codexTUI) interrupt() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := appendLine(filepath.Join(c.home, codexPresses), os.Getpid()); err != nil {
		panic(err)
	}
	if _, err := os.Stat(codexDeaf); err == nil {
		return
	}
	if c.asks {
		c.asks = false
		return
	}
	if turn := c.turns[c.thread]; turn != nil && !turn.stopped {
		turn.stopped = true
		if err := abortTurn(c.home, c.thread); err != nil {
			panic(err)
		}
		return
	}
	for _, turn := range c.turns {
		if !turn.stopped {
			c.asks = true
			fmt.Print("Quit and stop running sessions?\r\n")
			return
		}
	}
	for _, turn := range c.turns {
		turn.command.Process.Kill()
	}
	if c.thread != "" {
		runCodexHook(c.home, fmt.Sprintf(`SessionEnd {"hook_event_name":"SessionEnd","session_id":%q,"reason":"other"}`, c.thread))
	}
	fmt.Print("\x1b[?2004l")
	term.Restore(os.Stdin.Fd(), c.modes)
	c.end(codexQuit)
}

func (c *codexTUI) end(how string) {
	if err := appendLine(filepath.Join(c.home, codexEnds), codexEnd{os.Getpid(), how}); err != nil {
		panic(err)
	}
	os.Exit(0) //nolint:revive // deep-exit: as Codex does, whatever its test has it do at the time
}

// abortTurn writes in thread's rollout that its turn was interrupted.
func abortTurn(home, thread string) error {
	at, err := filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*", "*-"+thread+".jsonl"))
	if err != nil || len(at) != 1 {
		return errors.Join(fmt.Errorf("%d rollouts of its thread", len(at)), err)
	}
	f, err := os.OpenFile(at[0], os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(f, `{"timestamp":%q,"type":"event_msg","payload":%s}`+"\n", time.Now().UTC().Format(time.RFC3339Nano), codexAborted)
	return errors.Join(err, f.Close())
}

const codexAborted = `{"type":"turn_aborted","turn_id":"t","reason":"interrupted"}`

// runsItsOwn reports whether a Codex run with args runs its thread itself, where
// a plain one shows the shared server's.
func runsItsOwn(args []string) bool {
	return slices.ContainsFunc(args, func(a string) bool { return a == "--no-daemon" || a == "-c" || a == "-p" })
}

// atWork has the Codex that attn runs as pid begin a turn on thread n in dir,
// with a command that runs until the test is over (runs), and returns the
// command's process.
func (c codexTest) atWork(t *testing.T, n, pid int, dir string) int {
	t.Helper()
	c.write(t, n, codexBegin(n, 0, dir), codexTurn, codexPrompt(fmt.Sprintf("e2e task %d", n)))
	return c.runs(t, pid, dir, "")
}

// runs has the Codex that attn runs as pid, in dir, begin a command that does
// first and then runs until the test is over, and returns the command's process.
func (c codexTest) runs(t *testing.T, pid int, dir, first string) int {
	t.Helper()
	running := filepath.Join(dir, "running")
	t.Cleanup(func() { os.Remove(running) }) // the command ends without it
	c.tell(t, pid, "work "+first+"echo $$ > "+shellQuote(running)+"; while [ -e "+shellQuote(running)+" ]; do sleep 0.2; done")
	var command int
	waitUntil(t, "its command to run", func() bool {
		b, err := os.ReadFile(running)
		if err != nil {
			return false
		}
		command, err = strconv.Atoi(strings.TrimSpace(string(b)))
		return err == nil
	})
	// attn is to find it once its Codex has gone too, as it would find yours.
	if err := staysOurs(command); err != nil {
		t.Fatal(err)
	}
	return command
}

// TestCodexEnds ends Codexes that attn hosts (the real tmux, a fake codex). One
// at work quits, leaving no command, its turn interrupted; so does one that asks
// something before it opens. One that takes no ctrl+c gets a hangup, holding up
// no other meanwhile, though the daemon restarts as it quits, and attn ends the
// command it leaves.
func TestCodexEnds(t *testing.T) {
	c, srv, _ := codexHosting(t)
	h := c.attnHome
	c.restart(t)
	start := func(name string, marks ...string) (id, dir string, a model.Agent) {
		t.Helper()
		dir = c.folder(t, name)
		for _, mark := range marks {
			if err := os.WriteFile(filepath.Join(dir, mark), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		out, code := attn(t, c.bin, c.env, "new", "--harness", "codex", dir)
		id, _ = startedAgent(t, out, code)
		return id, dir, hostedAgent(t, c.bin, c.env, id)
	}
	busy := func(id string) {
		t.Helper()
		waitUntil(t, "its turn", func() bool { return hostedAgent(t, c.bin, c.env, id).Busy == "is working" })
	}
	done := func(id string) {
		t.Helper()
		if out, code := attn(t, c.bin, c.env, "agent", "done", id, "--end"); code != 0 || !strings.Contains(out, "attn is ending its Codex") {
			t.Fatalf("attn agent done: exit %d\n%s", code, out)
		}
	}
	gone := func(what string, pid int) {
		t.Helper()
		waitUntil(t, what, func() bool { return !alive(pid) })
	}
	lastLine := func(n int) string {
		t.Helper()
		b, err := os.ReadFile(c.rollout(n))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(b)), "\n")
		return lines[len(lines)-1]
	}

	// At work, on its own.
	id, dir, one := start("e2e-one")
	command := c.atWork(t, 1, one.PID, dir)
	busy(id)
	done(id)
	gone("it to quit", one.PID)
	gone("its command to end with it", command)
	if last := lastLine(1); !strings.Contains(last, codexAborted) {
		t.Errorf("its transcript ends in %s, want its turn interrupted", last)
	}

	// One that asks something before it opens.
	id, _, asking := start("e2e-asks", codexAsks)
	done(id)
	gone("one that asks to quit", asking.PID)

	// One that takes no ctrl+c, and one that does, at once, the daemon
	// restarting meanwhile.
	deafID, dir, deaf := start("e2e-deaf", codexDeaf)
	left := c.atWork(t, 2, deaf.PID, dir)
	otherID, dir, other := start("e2e-other")
	command = c.atWork(t, 3, other.PID, dir)
	busy(deafID)
	busy(otherID)
	pressed := len(ocLines[int](t, c.home, codexPresses))
	done(deafID)
	waitUntil(t, "its first ctrl+c", func() bool { return len(ocLines[int](t, c.home, codexPresses)) > pressed })
	done(otherID)
	c.restart(t)
	gone("the other to quit", other.PID)
	gone("the other's command to end with it", command)
	gone("the one that takes no ctrl+c to be hung up", deaf.PID)
	gone("the command that the hangup left", left)
	want := []codexEnd{{one.PID, codexQuit}, {asking.PID, codexQuit}, {other.PID, codexQuit}, {deaf.PID, syscall.SIGHUP.String()}}
	if ends := c.ends(t); !slices.Equal(ends, want) {
		t.Errorf("they ended as %+v\nwant %+v", ends, want)
	}
	waitUntil(t, "attn to end its tmux server", func() bool {
		agentsOf(t, c.bin, c.env)
		_, err := srv.List(t.Context())
		return errors.Is(err, tmux.ErrNoServer)
	})

	stopDaemon(t, c.bin, c.env, h, daemonPID(t, h))
	log, err := os.ReadFile(h.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	const hungUp = `"msg":"a run attn ends didn't quit on ctrl+c; hanging up"`
	if n := strings.Count(string(log), hungUp); n != 1 || !strings.Contains(string(log), hungUp+`,"run":"`+deaf.RunID+`","after":"5s"`) {
		t.Errorf("the log says %d times that one didn't quit, want once, of the one that takes no ctrl+c", n)
	}
	checkLog(t, h, []string{codexThread(1), codexThread(2), codexThread(3), "e2e task", "e2e-one", "e2e-asks", "e2e-deaf", "e2e-other"})
}

// TestCodexLeavesNothingRunning ends Codexes that ctrl+c never ends (the real
// tmux, a fake codex), which only a hangup does, and what they began, which that
// doesn't reach: one that asks whether to quit, another of its threads being in
// a turn, which done won't end unasked; one whose command takes no SIGTERM
// either, the daemon killed right after the hangup; and one that a restart ends,
// which first waits for a turn begun just before it was asked, as does one that
// takes ctrl+c, in its first turn. A command of another Codex's, and one of
// yours, that run the same run on.
func TestCodexLeavesNothingRunning(t *testing.T) {
	c, _, _ := codexHosting(t)
	h := c.attnHome
	c.installCodex(t, "0.180.0")
	c.restart(t)
	start := func(name string) (dir string, a model.Agent) {
		t.Helper()
		dir = c.folder(t, name)
		out, code := attn(t, c.bin, c.env, "new", "--harness", "codex", dir)
		id, _ := startedAgent(t, out, code)
		return dir, hostedAgent(t, c.bin, c.env, id)
	}
	deaf := func(dir string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, codexDeaf), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gone := func(what string, pid int) {
		t.Helper()
		waitUntil(t, what+" to end", func() bool { return !alive(pid) })
	}

	// What none of it may touch.
	dir, other := start("e2e-by")
	theirs := c.atWork(t, 1, other.PID, dir)
	running := filepath.Join(c.folder(t, "e2e-yours"), "running")
	if err := os.WriteFile(running, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	yours := exec.Command("/bin/sh", "-c", "while [ -e "+shellQuote(running)+" ]; do sleep 0.2; done")
	yours.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := yours.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(running); yours.Wait() })

	// A /new in a turn, which goes on behind the new thread's, done.
	dir, asks := start("e2e-new")
	command := c.atWork(t, 2, asks.PID, dir)
	c.tell(t, asks.PID, "open "+codexThread(3))
	c.write(t, 3, codexBegin(3, 0, dir), codexTurn, codexPrompt("e2e second task"), codexDone)
	waitUntil(t, "the new thread on its card", func() bool {
		return hostedAgent(t, c.bin, c.env, asks.ID).Busy == "has 1 other session running"
	})
	if out, code := attn(t, c.bin, c.env, "agent", "done", asks.ID); code == 0 || !strings.Contains(out, "has 1 other session running") {
		t.Errorf("attn agent done, another session of its at work: exit %d\n%s", code, out)
	}
	if out, code := attn(t, c.bin, c.env, "agent", "done", asks.ID, "--end"); code != 0 {
		t.Fatalf("attn agent done --end: exit %d\n%s", code, out)
	}
	gone("the one that asks", asks.PID)
	gone("what its other thread ran", command)
	if n := len(ocLines[int](t, c.home, codexPresses)); n < 4 {
		t.Errorf("it got %d ctrl+c, want its dialog opened and closed over again", n)
	}

	// The daemon dies as it ends what a hangup left.
	dir, stubborn := start("e2e-stubborn")
	deaf(dir)
	command = c.runs(t, stubborn.PID, dir, "trap '' TERM; ")
	if out, code := attn(t, c.bin, c.env, "agent", "done", stubborn.ID, "--end"); code != 0 {
		t.Fatalf("attn agent done --end: exit %d\n%s", code, out)
	}
	gone("the one whose command takes no SIGTERM", stubborn.PID)
	if err := syscall.Kill(daemonPID(t, h), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if !alive(command) {
		t.Error("its command ended before the daemon was killed: the next one has nothing to end")
	}
	waitUntil(t, "the daemon to die", func() bool { _, code := attn(t, c.bin, c.env, "status"); return code == 1 })
	c.restart(t)
	gone("its command, once another daemon started", command)

	// A restart, asked for as a turn begins.
	dir, old := start("e2e-restart")
	deaf(dir)
	c.write(t, 5, codexBegin(5, 0, dir), codexTurn, codexPrompt("e2e first task"), codexDone)
	c.installCodex(t, "0.181.0")
	waitUntil(t, "attn to see the new Codex, and the turn", func() bool {
		_, st := c.status(t)
		return st.Version == "0.181.0" && hostedAgent(t, c.bin, c.env, old.ID).Title == "e2e first task"
	})
	command = c.runs(t, old.PID, dir, "")
	c.looked(t)
	c.write(t, 5, codexTurn, codexPrompt("e2e next task"))
	if out, code := attn(t, c.bin, c.env, "agent", "restart", old.ID, "--no-save"); code != 0 {
		t.Fatalf("attn agent restart: exit %d\n%s", code, out)
	}
	for range 3 {
		c.looked(t)
		if a := hostedAgent(t, c.bin, c.env, old.ID); !alive(old.PID) || a.Restart == nil || a.Restart.Waits != "its turn to end" {
			t.Fatalf("a turn begun right before the restart: %+v, its Codex alive %v; want the restart to wait for it", a.Restart, alive(old.PID))
		}
	}
	c.write(t, 5, codexDone)
	next := awaitRestart(t, c.bin, c.env, old.ID, "the new Codex", func(a model.Agent) bool { return a.PID != 0 && a.PID != old.PID && a.Version == "0.181.0" })
	gone("the command of the one restarted", command)
	if next.RunID != old.RunID || next.SessionID != codexThread(5) || alive(old.PID) {
		t.Errorf("restarted: %+v, the old one alive %v", next, alive(old.PID))
	}

	// The same as its first turn begins, in a thread that a look met with no rollout.
	dir, first := start("e2e-first")
	unprompted := func() model.Agent { return hostedAgent(t, c.bin, c.env, first.ID) }
	waitUntil(t, "its thread on its card", func() bool { return unprompted().SessionID == codexThread(6) })
	c.installCodex(t, "0.182.0")
	waitUntil(t, "attn to see the newer Codex", func() bool { _, st := c.status(t); return st.Version == "0.182.0" })
	c.write(t, 6, codexBegin(6, 0, dir), codexTurn, codexPrompt("e2e newest task"))
	if out, code := attn(t, c.bin, c.env, "agent", "restart", first.ID, "--no-save"); code != 0 {
		t.Fatalf("attn agent restart: exit %d\n%s", code, out)
	}
	for range 3 {
		c.looked(t)
		if a := unprompted(); !alive(first.PID) || a.Restart == nil || a.Restart.Waits != "its turn to end" {
			t.Fatalf("its first turn begun right before the restart: %+v, its Codex alive %v; want the restart to wait for it", a.Restart, alive(first.PID))
		}
	}
	c.write(t, 6, codexDone)
	awaitRestart(t, c.bin, c.env, first.ID, "the newer Codex", func(a model.Agent) bool { return a.PID != 0 && a.PID != first.PID && a.Version == "0.182.0" })

	if !alive(other.PID) || !alive(theirs) || !alive(yours.Process.Pid) {
		t.Errorf("alive: another run's Codex %v, its command %v, one of yours %v; want each", alive(other.PID), alive(theirs), alive(yours.Process.Pid))
	}
	by := syscall.SIGHUP.String()
	if ends, want := c.ends(t), []codexEnd{{asks.PID, by}, {stubborn.PID, by}, {old.PID, by}, {first.PID, "quit"}}; !slices.Equal(ends, want) {
		t.Errorf("they ended as %+v\nwant %+v", ends, want)
	}

	stopDaemon(t, c.bin, c.env, h, daemonPID(t, h))
	log, err := os.ReadFile(h.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range []string{asks.RunID, stubborn.RunID, old.RunID} {
		if !regexp.MustCompile(`"msg":"ended what a run attn hung up left running","run":"` + run + `","processes":[1-9]`).Match(log) {
			t.Errorf("the log doesn't say that attn ended what %s left", run)
		}
	}
	if b, err := os.ReadFile(h.Hangups()); err != nil || strings.TrimSpace(string(b)) != "[]" {
		t.Errorf("%s, nothing being hung up: %q, %v", h.Hangups(), b, err)
	}
	checkLog(t, h, []string{codexThread(1), codexThread(2), codexThread(3), codexThread(5), codexThread(6), "e2e task", "e2e second task", "e2e first task", "e2e next task", "e2e newest task", "e2e-by", "e2e-new", "e2e-stubborn", "e2e-restart", "e2e-first"})
}

// deaf starts a Codex in a folder named name, which takes no ctrl+c there, on
// thread n, its turn done and a command of it running. With slow it takes its time
// to end on a signal, and its command takes no SIGTERM. It returns its agent and
// the command's process.
func (c codexTest) deaf(t *testing.T, name string, n int, slow bool) (model.Agent, int) {
	t.Helper()
	dir := c.folder(t, name)
	files, first := []string{codexDeaf}, ""
	if slow {
		files, first = append(files, codexSlow), "trap '' TERM; "
	}
	for _, file := range files {
		if err := os.WriteFile(filepath.Join(dir, file), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out, code := attn(t, c.bin, c.env, "new", "--harness", "codex", dir)
	id, _ := startedAgent(t, out, code)
	a := hostedAgent(t, c.bin, c.env, id)
	c.write(t, n, codexBegin(n, 0, dir), codexTurn, codexPrompt("e2e deaf task"), codexDone)
	return a, c.runs(t, a.PID, dir, first)
}

// ending has attn end a, or restart it on the Codex installed, and returns once
// it has pressed ctrl+c at it.
func (c codexTest) ending(t *testing.T, a model.Agent, restart bool) {
	t.Helper()
	args := []string{"agent", "done", a.ID, "--end"}
	if restart {
		args = []string{"agent", "restart", a.ID, "--no-save"}
	}
	before := len(ocLines[int](t, c.home, codexPresses))
	if out, code := attn(t, c.bin, c.env, args...); code != 0 {
		t.Fatalf("attn %s: exit %d\n%s", strings.Join(args, " "), code, out)
	}
	waitUntil(t, "its first ctrl+c", func() bool { return len(ocLines[int](t, c.home, codexPresses)) > before })
}

// onNew waits until agent was runs again, on the new Codex and its own thread n.
func (c codexTest) onNew(t *testing.T, was model.Agent, n int) model.Agent {
	t.Helper()
	next := awaitRestart(t, c.bin, c.env, was.ID, "it on the new Codex", func(a model.Agent) bool {
		return a.Hosted() && a.PID != 0 && a.PID != was.PID && a.Version == "0.181.0" && a.Restart == nil
	})
	if next.SessionID != codexThread(n) || next.State == model.StateEnded || alive(was.PID) {
		t.Errorf("back: %+v, the old one alive %v", next, alive(was.PID))
	}
	return next
}

// noted waits until the daemon has settled every hangup.
func (c codexTest) noted(t *testing.T) {
	t.Helper()
	waitUntil(t, "the notes of the hangups to go", func() bool {
		b, err := os.ReadFile(c.attnHome.Hangups())
		return err == nil && strings.TrimSpace(string(b)) == "[]"
	})
}

// unread reports whether a new process of run's has yet to read its file, which it
// does as it begins.
func (c codexTest) unread(t *testing.T, run string) bool {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(c.attnHome.Tmux(), "runs", run+"-*"))
	if err != nil {
		t.Fatal(err)
	}
	return len(files) > 0
}

// replacing reports whether a new process of run's waits in attn's tmux for the
// one that it replaces to end, or has yet to begin that. It reads its file as it
// begins; one that gave up shows no command line, though a frozen tmux hasn't heard.
func (c codexTest) replacing(t *testing.T, run string) bool {
	t.Helper()
	if c.unread(t, run) {
		return true
	}
	out, err := exec.CommandContext(t.Context(), "ps", "-axww", "-o", "command=").Output()
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(strings.Split(string(out), "\n"), func(line string) bool {
		f := strings.Fields(line)
		return len(f) == 3 && f[1] == "exec-run" && strings.HasPrefix(filepath.Base(f[2]), run+"-")
	})
}

// TestCodexHungUpLate has attn's tmux freeze as a Codex that takes no ctrl+c is
// ended, and as one is restarted. The daemon gives up on the hangup, which tmux
// carries out once it goes on, and only then is what that Codex began ended, and
// the restarted one, whose new Codex gave up waiting meanwhile, brought back.
func TestCodexHungUpLate(t *testing.T) {
	c, srv, _ := codexHosting(t)
	h := c.attnHome
	c.installCodex(t, "0.180.0")
	c.restart(t)
	done, first := c.deaf(t, "e2e-frozen", 1, false)
	again, second := c.deaf(t, "e2e-frozen-too", 2, false)
	c.installCodex(t, "0.181.0")
	waitUntil(t, "attn to see the new Codex", func() bool { _, st := c.status(t); return st.Version == "0.181.0" })
	server := serverPID(t, srv)
	t.Cleanup(func() { _ = syscall.Kill(server, syscall.SIGCONT) }) // for a test that fails; the server may have ended
	says := func(pattern string) func() bool {
		return func() bool {
			log, err := os.ReadFile(h.DaemonLog())
			return err == nil && regexp.MustCompile(pattern).Match(log)
		}
	}
	for _, tt := range []struct {
		agent   model.Agent
		command int
		restart bool
		unsaid  string // what the log says once the daemon gave up on its hangup
	}{
		{again, second, true, `"msg":"attn's tmux didn't answer as a restart hung up its Codex, [^"]*",[^}]*"run":"` + again.RunID + `"`},
		{done, first, false, `"msg":"can't hang up a run attn ends","run":"` + done.RunID + `"`},
	} {
		a, command := tt.agent, tt.command
		c.ending(t, a, tt.restart)
		// As it begins in a terminal, attn asks tmux for its colors (lipgloss, which
		// runs tmux info), and would wait for a frozen one before all else.
		waitUntil(t, "its new Codex to have begun waiting", func() bool { return !c.unread(t, a.RunID) })
		if err := syscall.Kill(server, syscall.SIGSTOP); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, "the hangup", says(`"msg":"a run attn ends didn't quit on ctrl\+c; hanging up","run":"`+a.RunID+`"`))
		waitUntil(t, "the daemon to give up on it", says(tt.unsaid))
		// The new Codex gives up some 5 s before, unless a busy machine began it that
		// late: waiting still, it would rightly take over in this run.
		waitUntil(t, "its new Codex to give up on it", func() bool { return !c.replacing(t, a.RunID) })
		if !alive(a.PID) || !alive(command) {
			t.Errorf("tmux frozen: the Codex alive %v, its command %v; want both", alive(a.PID), alive(command))
		}
		if err := syscall.Kill(server, syscall.SIGCONT); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, "the Codex to end", func() bool { return !alive(a.PID) })
		waitUntil(t, "its command to end", func() bool { return !alive(command) })
		if tt.restart {
			if next := c.onNew(t, a, 2); next.RunID == a.RunID {
				t.Errorf("back in run %s, as if its new Codex had waited for it all along", next.RunID)
			}
		}
	}
	c.noted(t)
	by := syscall.SIGHUP.String()
	if ends, want := c.ends(t), []codexEnd{{again.PID, by}, {done.PID, by}}; !slices.Equal(ends, want) {
		t.Errorf("they ended as %+v, want %+v", ends, want)
	}
	stopDaemon(t, c.bin, c.env, h, daemonPID(t, h))
	checkLog(t, h, []string{"e2e-frozen", "e2e deaf task", codexThread(1), codexThread(2)})
}

// TestCodexOutlivesItsDaemon kills the daemon right after it has hung up a Codex
// that takes 3 s to exit, as it ends one and as it restarts one: the next daemon
// finds that Codex running, and ends what it began once it has gone.
func TestCodexOutlivesItsDaemon(t *testing.T) {
	c, _, _ := codexHosting(t)
	h := c.attnHome
	c.installCodex(t, "0.180.0")
	c.restart(t)
	done, first := c.deaf(t, "e2e-slow", 1, true)
	again, second := c.deaf(t, "e2e-slow-too", 2, true)
	c.installCodex(t, "0.181.0")
	waitUntil(t, "attn to see the new Codex", func() bool { _, st := c.status(t); return st.Version == "0.181.0" })
	for _, tt := range []struct {
		agent   model.Agent
		command int
		restart bool
	}{{done, first, false}, {again, second, true}} {
		a := tt.agent
		c.ending(t, a, tt.restart)
		waitUntil(t, "the note of its hangup", func() bool {
			b, err := os.ReadFile(h.Hangups())
			return err == nil && strings.Contains(string(b), a.RunID)
		})
		time.Sleep(150 * time.Millisecond) // the hangup itself, a tmux command
		if err := syscall.Kill(daemonPID(t, h), syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		if !alive(a.PID) || !alive(tt.command) {
			t.Errorf("as the daemon died: the Codex alive %v, its command %v; want both", alive(a.PID), alive(tt.command))
		}
		waitUntil(t, "the daemon to die", func() bool { _, code := attn(t, c.bin, c.env, "status"); return code == 1 })
		c.restart(t)
		waitUntil(t, "the Codex to end", func() bool { return !alive(a.PID) })
		waitUntil(t, "its command to end", func() bool { return !alive(tt.command) })
		if tt.restart {
			c.onNew(t, a, 2)
		}
		c.noted(t)
	}
	stopDaemon(t, c.bin, c.env, h, daemonPID(t, h))
	checkLog(t, h, []string{"e2e-slow", "e2e deaf task", codexThread(1), codexThread(2)})
}

// TestCodexWhoseTmuxGoes kills attn's tmux as it has a Codex quit: that hangs the
// Codex up, and what it began ends all the same.
func TestCodexWhoseTmuxGoes(t *testing.T) {
	c, srv, _ := codexHosting(t)
	h := c.attnHome
	c.installCodex(t, "0.180.0")
	c.restart(t)
	a, command := c.deaf(t, "e2e-gone", 1, false)
	c.ending(t, a, false)
	if err := syscall.Kill(serverPID(t, srv), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the Codex to end", func() bool { return !alive(a.PID) })
	waitUntil(t, "its command to end", func() bool { return !alive(command) })
	c.noted(t)
	stopDaemon(t, c.bin, c.env, h, daemonPID(t, h))
	log, err := os.ReadFile(h.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	for msg, want := range map[string]bool{"attn's tmux went as attn ended a run": true, "ended what a run attn hung up left running": true, "a run quit on ctrl+c": false} {
		if got := strings.Contains(string(log), `"msg":"`+msg+`","run":"`+a.RunID+`"`); got != want {
			t.Errorf("the log says %q: %v, want %v", msg, got, want)
		}
	}
	checkLog(t, h, []string{"e2e-gone", "e2e deaf task", codexThread(1)})
}

// looked waits until the daemon has looked at Codex once more: with a client
// watching, the next look is some 2 s off then.
func (c codexTest) looked(t *testing.T) {
	t.Helper()
	_, before := c.status(t)
	waitUntil(t, "another look", func() bool {
		_, st := c.status(t)
		return st.Poll.LastSuccessAt.After(before.Poll.LastSuccessAt)
	})
}

// TestCodexMoves moves Codexes that you started, in panes of a tmux of yours,
// into attn's: one that runs its own thread, ended by a signal, which leaves its
// terminal's modes on, and resumed as attn resumes one, the same agent; one whose
// turn began just before, also its first one, in the thread it opened or in that of
// a /new, once that is done; one with another of its threads in a turn, once that is
// done too. One that shows the shared server's thread, one started with --worktree
// and one that runs codex agents are refused, and nothing of theirs ends.
func TestCodexMoves(t *testing.T) {
	c, _, installed := codexHosting(t)
	h := c.attnHome
	c.restart(t)
	yours := newYourTmux(t, installed, c.env)
	// open starts your Codex with args in a tab of its own, and returns its
	// folder and process.
	open := func(name string, args ...string) (string, int) {
		t.Helper()
		dir, before := c.folder(t, name), len(c.starts(t))
		yours.tabOf(t, name, dir, []string{venv}, c.codex, args...)
		waitUntil(t, "your Codex to start", func() bool { return len(c.starts(t)) > before })
		return dir, c.starts(t)[before].PID
	}
	on := func(n int) model.Agent {
		t.Helper()
		found := c.await(t, fmt.Sprintf("thread %d on the board", n), func(all map[string]model.Agent) bool {
			_, ok := all[codexThread(n)]
			return ok
		})
		return found[codexThread(n)]
	}
	hosted := func(id string) model.Agent {
		t.Helper()
		return awaitRestart(t, c.bin, c.env, id, "it hosted", func(a model.Agent) bool { return a.Hosted() && a.Move == nil })
	}
	const reset = "Codex leaves that terminal's modes on as it ends so: run reset there first"

	// At its prompt.
	dir, pid := open("e2e-mine", "-c", "a=1", "-s", "read-only", "--add-dir", "/tmp", "e2e my prompt")
	c.write(t, 1, codexBegin(1, 0, dir), codexTurn, codexPrompt("e2e my prompt"), codexDone)
	a := on(1)
	if a.PID != pid || a.Hosted() {
		t.Fatalf("your Codex: %+v", a)
	}
	out, code := attn(t, c.bin, c.env, "agent", "move", a.ID)
	if code != 0 || !strings.Contains(out, reset) || !strings.Contains(out, "VIRTUAL_ENV") || strings.Contains(out, venvValue) {
		t.Fatalf("attn agent move: exit %d\n%s", code, out)
	}
	moved, starts := hosted(a.ID), c.starts(t)
	last := starts[len(starts)-1]
	want := []string{"resume", codexThread(1), "--no-daemon", "-c", "check_for_update_on_startup=false", "-c", `tui.resume_cwd="session"`, "-c", "a=1", "-s", "read-only"}
	if moved.SessionID != codexThread(1) || moved.PID != last.PID || !slices.Equal(last.Args, want) || last.Cwd != dir || !last.TMUX {
		t.Errorf("moved: %+v\nwith %+v", moved, last)
	}
	if screen := yours.screen(t, "e2e-mine"); alive(pid) || !strings.Contains(screen, "SHELL BACK") {
		t.Errorf("your Codex alive: %v, its tab:\n%s", alive(pid), screen)
	}
	if mode, says := yours.bracketedPaste(t, "e2e-mine"); says && mode != "1" {
		t.Errorf("your tab's bracketed paste is %q; the fake ended by a signal leaves it on, as Codex does", mode)
	}

	// waits has attn move id, whose Codex is pid, and checks that nothing ends for
	// three looks, the move waiting for what says.
	waits := func(id string, pid int, says string) {
		t.Helper()
		if out, code := attn(t, c.bin, c.env, "agent", "move", id); code != 0 {
			t.Fatalf("attn agent move: exit %d\n%s", code, out)
		}
		for range 3 {
			c.looked(t)
			board := c.board(t)
			i := slices.IndexFunc(board, func(a model.Agent) bool { return a.ID == id })
			if i < 0 {
				t.Fatalf("%s isn't on the board", id)
			}
			if a := board[i]; a.Hosted() || !alive(pid) || a.Move == nil || a.Move.Waits != says {
				t.Fatalf("its Codex alive %v: %+v, its move %+v; want it waiting for %s", alive(pid), a, a.Move, says)
			}
		}
	}

	// A turn begun right before it: once that is done.
	dir, pid = open("e2e-busy", "--no-daemon")
	c.write(t, 2, codexBegin(2, 0, dir), codexTurn, codexPrompt("e2e busy task"), codexDone)
	busy := on(2)
	c.looked(t)
	c.write(t, 2, codexTurn, codexPrompt("e2e next task"))
	waits(busy.ID, pid, "its turn to end")
	c.write(t, 2, codexDone)
	if a := hosted(busy.ID); a.SessionID != codexThread(2) || alive(pid) {
		t.Errorf("moved once its turn was done: %+v, your Codex alive: %v", a, alive(pid))
	}

	// Its turn done, another of its threads in one: once that is done too.
	dir, several := open("e2e-several", "--no-daemon")
	c.write(t, 3, codexBegin(3, 0, dir), codexTurn, codexPrompt("e2e left task"))
	on(3)
	c.tell(t, several, "open "+codexThread(4))
	c.write(t, 4, codexBegin(4, 0, dir), codexTurn, codexPrompt("e2e shown task"), codexDone)
	shown := on(4)
	waits(shown.ID, several, "the other sessions in its Codex to end their turns")
	c.write(t, 3, codexDone)
	if a := hosted(shown.ID); a.SessionID != codexThread(4) || alive(several) {
		t.Errorf("moved once both turns were done: %+v, your Codex alive: %v", a, alive(several))
	}

	// Its first turn begun right before it, in a thread that a look met with no rollout:
	// nothing but the rollout, there since, tells of the turn.
	dir, first := open("e2e-first", "--no-daemon")
	unprompted := on(5)
	c.write(t, 5, codexBegin(5, 0, dir), codexTurn, codexPrompt("e2e first task"))
	waits(unprompted.ID, first, "its turn to end")
	c.write(t, 5, codexDone)
	if a := hosted(unprompted.ID); a.SessionID != codexThread(5) || alive(first) {
		t.Errorf("moved once its first turn was done: %+v, your Codex alive: %v", a, alive(first))
	}

	// The same in the thread of a /new, the one it showed until then done.
	dir, next := open("e2e-next", "--no-daemon")
	c.write(t, 6, codexBegin(6, 0, dir), codexTurn, codexPrompt("e2e old task"), codexDone)
	old := on(6)
	c.tell(t, next, "open "+codexThread(7))
	c.looked(t)
	c.write(t, 7, codexBegin(7, 0, dir), codexTurn, codexPrompt("e2e new task"))
	waits(old.ID, next, "its turn to end")
	c.write(t, 7, codexDone)
	if a := hosted(old.ID); a.SessionID != codexThread(7) || alive(next) {
		t.Errorf("moved once the new thread's turn was done: %+v, your Codex alive: %v", a, alive(next))
	}

	// What attn refuses to move, and leaves alone.
	server, send := c.startServer(t)
	send("open " + codexThread(8))
	c.write(t, 8, codexBegin(8, 0, c.folder(t, "e2e-shared")), codexTurn, codexPrompt("e2e shared task"), codexDone)
	_, shows := open("e2e-shared")
	dir, tree := open("e2e-tree", "--no-daemon", "--worktree")
	c.write(t, 9, codexBegin(9, 0, dir), codexTurn, codexPrompt("e2e tree task"), codexDone)
	dir, overview := open("e2e-agents", "agents", "--no-daemon")
	c.write(t, 10, codexBegin(10, 0, dir), codexTurn, codexPrompt("e2e agents task"), codexDone)
	for thread, says := range map[int]string{
		8:  "Codex's daemon runs it: quit it there, and once it has ended here, u resumes it in attn's tmux",
		9:  "it was started with --worktree, which attn starts no Codex with, so moving it would lose that",
		10: "it runs codex agents, where several sessions can be at work",
	} {
		id := on(thread).ID
		if out, code := attn(t, c.bin, c.env, "agent", "move", id); code == 0 || !strings.Contains(out, says) {
			t.Errorf("attn agent move: exit %d\n%s\nwant it refused, saying %q", code, out, says)
		}
	}
	if !alive(server.Process.Pid) || !alive(shows) || !alive(tree) || !alive(overview) {
		t.Errorf("alive: Codex's server %v, the one showing its thread %v, the one with a worktree %v, codex agents %v; want each",
			alive(server.Process.Pid), alive(shows), alive(tree), alive(overview))
	}
	by := syscall.SIGTERM.String()
	if ends := c.ends(t); len(ends) != 5 || ends[0].How != by || ends[1] != (codexEnd{pid, by}) || ends[2] != (codexEnd{several, by}) || ends[3] != (codexEnd{first, by}) || ends[4] != (codexEnd{next, by}) {
		t.Errorf("they ended as %+v, want the five moved alone, by %s", ends, by)
	}

	stopDaemon(t, c.bin, c.env, h, daemonPID(t, h))
	checkLog(t, h, []string{codexThread(1), codexThread(2), codexThread(3), codexThread(4), "e2e my prompt", "e2e busy task", "e2e left task", "e2e first task", "e2e new task", "e2e-mine", "e2e-several", venvValue})
}
