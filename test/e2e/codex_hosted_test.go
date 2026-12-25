//go:build e2e

package e2e

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// codexStart is what a fake Codex that attn runs records as it starts, in
// Codex's home (codexStarts): its arguments, its folder, its process, and those
// of its variables that name a Codex session or that one sets for its commands;
// and whether it has a host's login shell's environment, or this Mac's.
type codexStart struct {
	Args    []string `json:"args"`
	Cwd     string   `json:"cwd"`
	PID     int      `json:"pid"`
	Session []string `json:"session"`
	TMUX    bool     `json:"tmux"`
	Login   bool     `json:"login"`
	Mac     bool     `json:"mac"`
}

const (
	codexStarts = "e2e-starts"
	// codexAsks is the file of a folder this Codex asks you about before it
	// opens a thread there.
	codexAsks = "asks"
)

// openHosted has this TUI, held its, open its thread, as Codex does at once: the
// one it resumes, whose rollout must be there, or a new one, the next of
// codexThread's. In a folder codexAsks is in it opens none, nor does one that
// shows the shared server's (runsItsOwn). It returns the lines of the FIFO it is
// driven over, in dir, and where it says it did one.
func openHosted(dir string, args []string, held codexHeld) (lines *bufio.Scanner, acks string, err error) {
	start := codexStart{Args: args, PID: os.Getpid(), TMUX: os.Getenv("TMUX") != "", Login: os.Getenv(loginMark) == "1", Mac: os.Getenv(macOnly) != ""}
	if start.Cwd, err = os.Getwd(); err != nil {
		return nil, "", err
	}
	for _, name := range []string{"CODEX_THREAD_ID", "NO_COLOR", "PAGER"} {
		if os.Getenv(name) != "" {
			start.Session = append(start.Session, name)
		}
	}
	if err := appendLine(filepath.Join(dir, codexStarts), start); err != nil {
		return nil, "", err
	}
	path := filepath.Join(dir, fmt.Sprintf("e2e-%d", start.PID))
	if lines, err = commandsAt(path); err != nil {
		return nil, "", err
	}
	fmt.Print("fake Codex\r\n")
	if _, err := os.Stat(codexAsks); err == nil || !runsItsOwn(args) {
		return lines, path + ".acks", nil
	}
	thread := ""
	if len(args) > 1 && args[0] == "resume" {
		thread = args[1]
		if at, err := filepath.Glob(filepath.Join(dir, "sessions", "*", "*", "*", "*-"+thread+".jsonl")); err != nil || len(at) == 0 {
			return nil, "", errors.Join(errors.New("no saved session with that id"), err)
		}
	} else {
		locks, err := filepath.Glob(filepath.Join(dir, "thread-writer-locks", "*.lock"))
		if err != nil {
			return nil, "", err
		}
		thread = codexThread(len(locks) + 1)
	}
	if held.tui != nil {
		held.tui.shows(thread)
	}
	held.threads[thread], err = openLock(dir, thread)
	return lines, path + ".acks", err
}

// codexHosting is a codexTest whose attn hosts Codex, in the real tmux.
func codexHosting(t *testing.T) (codexTest, *tmux.Server, tmux.Binary) {
	t.Helper()
	c := codexSetup(t)
	srv := tmux.New(c.attnHome.Tmux(), tmux.Options{Env: os.Environ()})
	installed, err := srv.Find(t.Context())
	if err != nil {
		t.Skipf("no tmux to test with: %v", err)
	}
	t.Cleanup(func() { killTmux(t, c.attnHome, srv, installed) })
	c.env = append(slices.DeleteFunc(c.env, func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return name == "TMUX" || name == "TMUX_PANE" || strings.HasPrefix(name, "CODEX_") && name != "CODEX_HOME"
	}), "TERM=xterm-256color")
	return c, srv, installed
}

// starts are the Codexes attn ran, the last one last.
func (c codexTest) starts(t *testing.T) []codexStart {
	t.Helper()
	return ocLines[codexStart](t, c.home, codexStarts)
}

// tell hands line to the Codex attn ran in process pid, and waits until it did
// it.
func (c codexTest) tell(t *testing.T, pid int, line string) {
	t.Helper()
	path := filepath.Join(c.home, fmt.Sprintf("e2e-%d", pid))
	acked := func() int {
		b, err := os.ReadFile(path + ".acks")
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return strings.Count(string(b), "\n")
	}
	before := acked()
	// It can be on the board before it has got so far.
	waitUntil(t, "Codex to listen", func() bool { _, err := os.Stat(path); return err == nil })
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintln(f, line); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "Codex to do as told", func() bool { return acked() > before })
}

// TestCodexHosted starts Codex in attn's tmux (the real tmux, a fake codex) and
// takes it through what attn does with an agent it hosts: on the board before its
// first prompt, in an environment that names no other session of Codex's; found
// again once the daemon restarted; its turn cut short with attn's tmux, and
// resumed with the settings Codex loses; done, and back with u; started again
// where it was never prompted, the same agent; asking something before it opens
// a thread; the refusals; an npm install, whose codex launches the real one; and
// default: codex. The log names no thread, title or folder.
func TestCodexHosted(t *testing.T) {
	c, srv, installed := codexHosting(t)
	h := c.attnHome
	config := func(more string) {
		t.Helper()
		if err := os.WriteFile(h.Config(), []byte("harnesses:\n"+more+"  codex:\n    enabled: true\n"+fullView), 0o600); err != nil {
			t.Fatal(err)
		}
		c.restart(t)
	}
	config("")
	agent := func(id string) model.Agent { t.Helper(); return hostedAgent(t, c.bin, c.env, id) }
	// now is id as the board has it, nothing while it is off it: Codex runs no
	// hooks here, so an agent leaves as its process ends, until attn has found
	// that its tmux went too.
	now := func(id string) model.Agent {
		t.Helper()
		agents := agentsOf(t, c.bin, c.env)
		if i := slices.IndexFunc(agents, func(a model.Agent) bool { return a.ID == id }); i >= 0 {
			return agents[i]
		}
		return model.Agent{}
	}
	start := func(dir string, args ...string) (id string, a model.Agent, s codexStart) {
		t.Helper()
		out, code := attn(t, c.bin, c.env, append([]string{"new", "--harness", "codex", dir, "--"}, args...)...)
		id, run := startedAgent(t, out, code)
		if a = agent(id); a.Harness != model.HarnessCodex || a.RunID != run || a.Runtime != model.RuntimeTmux || a.Title != filepath.Base(dir) {
			t.Fatalf("the agent attn new started: %+v", a)
		}
		starts := c.starts(t)
		return id, a, starts[len(starts)-1]
	}
	first := []string{"--no-daemon", "-c", "check_for_update_on_startup=false"}
	resumes := func(n int, again ...string) []string {
		return slices.Concat([]string{"resume", codexThread(n)}, first, []string{"-c", `tui.resume_cwd="session"`}, again)
	}
	// back waits until id is back in another run of attn's tmux, and returns it
	// with the Codex that runs it.
	back := func(what, id, run string) (model.Agent, codexStart) {
		t.Helper()
		waitUntil(t, what, func() bool { a := now(id); return a.RunID != "" && a.RunID != run && a.PID != 0 })
		a, starts := agent(id), c.starts(t)
		i := slices.IndexFunc(starts, func(s codexStart) bool { return s.PID == a.PID })
		if i < 0 {
			t.Fatalf("%s: %+v, none of the Codexes attn ran", what, a)
		}
		return a, starts[i]
	}

	// On the board before its first prompt, from inside another Codex.
	work, lib := c.folder(t, "e2e-work"), c.folder(t, "e2e-lib")
	yours := c.env
	c.env = append(slices.Clone(yours), "CODEX_THREAD_ID="+codexThread(99), "NO_COLOR=1", "PAGER=cat")
	args := []string{"-s", "workspace-write", "-m", "gpt-e2e", "--add-dir", lib}
	id, a, s := start(work, args...)
	c.env = yours
	if a.SessionID != codexThread(1) || a.PID != s.PID || a.Because != model.BecauseTurnDone {
		t.Errorf("before its first prompt: %+v", a)
	}
	if !slices.Equal(s.Args, slices.Concat(first, args)) || s.Cwd != work || !s.TMUX || len(s.Session) != 0 {
		t.Errorf("Codex started: %+v", s)
	}

	// The daemon restarted: it runs on, the same agent.
	run := a.RunID
	c.restart(t)
	waitUntil(t, "it on the board again", func() bool { a := now(id); return a.RunID == run && a.PID == s.PID })

	// Its first turn, which attn's tmux cuts short.
	c.write(t, 1, codexBegin(1, 0, work), codexTurn, codexPrompt("e2e hosted task"))
	waitUntil(t, "its turn", func() bool {
		a := now(id)
		return a.Activity == model.ActivityRunning && a.Title == "e2e hosted task"
	})
	killTmux(t, h, srv, installed)
	a, s = back("it resumed with attn's tmux gone", id, run)
	if !slices.Equal(s.Args, resumes(1, "-s", "workspace-write")) || s.Cwd != work || a.SessionID != codexThread(1) || a.Detail != "its turn was cut short" {
		t.Errorf("resumed: %+v\nwith %+v", a, s)
	}

	// What attn refuses of it, in words, a line each.
	for _, r := range []struct {
		args []string
		says string
	}{
		{[]string{"reply", id, "hello"}, "attn's hooks aren't installed, and they are how Codex says it took a reply: run attn install hooks"},
		{[]string{"agent", "restart", id}, "attn can't tell which Codex is installed"},
		{[]string{"agent", "move", id}, "attn hosts it already: it runs in attn's tmux"},
		{[]string{"new", "--harness", "codex", work, "--", "-C", "/tmp"}, "give the folder to attn new, not to codex: leave out -C"},
		{[]string{"new", "--harness", "codex", work, "--", "exec", "hi"}, "attn starts Codex's TUI, not codex exec: leave it out"},
		{[]string{"new", "--harness", "codex", work, "--", "--worktree"}, "leave out --worktree"},
		{[]string{"new", "--harness", "codex", work, "--", "--dream"}, "attn doesn't know this option of Codex's: leave out --dream"},
	} {
		var out string
		var code int
		waitUntil(t, "its resume to be over", func() bool {
			out, code = attn(t, c.bin, c.env, r.args...)
			return !strings.Contains(out, "try again in a moment")
		})
		if code == 0 || !strings.Contains(out, r.says) || strings.Count(out, "\n") > 1 {
			t.Errorf("attn %q: exit %d\n%s\nwant it refused in a line saying %q", r.args, code, out, r.says)
		}
	}
	if n := len(c.starts(t)); n != 2 {
		t.Errorf("%d Codexes started, want none for what is refused", n)
	}

	// D ends it, and u has it back.
	out, code := attn(t, c.bin, c.env, "agent", "done", id)
	if code != 0 || !strings.Contains(out, "attn is ending its Codex, "+a.RunID) {
		t.Errorf("attn agent done: exit %d\n%s", code, out)
	}
	waitUntil(t, "its process to end", func() bool { return !alive(s.PID) })
	waitUntil(t, "resume to go", func() bool {
		out, code := attn(t, c.bin, c.env, "agent", "resume", id)
		if code != 0 && !strings.Contains(out, "try again in a moment") {
			t.Fatalf("attn agent resume: exit %d\n%s", code, out)
		}
		return code == 0
	})
	waitUntil(t, "it back", func() bool { a := now(id); return a.PID != 0 && a.Intent == model.IntentActive })
	if starts := c.starts(t); !slices.Equal(starts[len(starts)-1].Args, resumes(1, "-s", "workspace-write")) {
		t.Errorf("back with %q", starts[len(starts)-1].Args)
	}

	// One that asks something before it opens needs you, and is the same agent
	// once answered.
	asks := c.folder(t, "e2e-asks")
	if err := os.WriteFile(filepath.Join(asks, codexAsks), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	asking, a, s := start(asks)
	if a.State != model.StateNeedsYou || a.Because != model.BecauseDialog || a.Detail != "Codex asks something before it opens: answer it there" || a.SessionID != "" {
		t.Errorf("as it asks: %+v", a)
	}
	askingRun := a.RunID
	c.restart(t)
	waitUntil(t, "the daemon to know that it asks, which takes two looks", func() bool {
		_, code := attn(t, c.bin, c.env, "agents")
		return code == 0
	})
	waitUntil(t, "it to ask still", func() bool {
		a := now(asking)
		return a.RunID == askingRun && a.PID == s.PID && a.Because == model.BecauseDialog
	})
	c.tell(t, s.PID, "open "+codexThread(2))
	waitUntil(t, "its thread", func() bool { return now(asking).SessionID == codexThread(2) })
	c.write(t, 2, codexBegin(2, 0, asks), codexTurn, codexPrompt("e2e asked task"), codexDone)
	waitUntil(t, "its title", func() bool { return now(asking).Title == "e2e asked task" })

	// Its tmux lost, one never prompted starts afresh, the same agent, with all
	// it was started with but its prompt; one prompted that asks first keeps its
	// conversation.
	fresh, a, _ := start(c.folder(t, "e2e-fresh"), args...)
	if a.SessionID != codexThread(3) {
		t.Errorf("a third: %+v", a)
	}
	run = a.RunID
	killTmux(t, h, srv, installed)
	a, s = back("one never prompted started again", fresh, run)
	if !slices.Equal(s.Args, slices.Concat(first, args)) || a.SessionID != codexThread(4) || a.Detail != "started again after a restart" {
		t.Errorf("started again: %+v\nwith %+v", a, s)
	}
	a, s = back("one that asks again", asking, askingRun)
	if a.SessionID != codexThread(2) || a.Because != model.BecauseDialog || a.Title != "e2e asked task" || !slices.Equal(s.Args, resumes(2)) {
		t.Errorf("as it asks again: %+v\nwith %+v", a, s)
	}
	if n := countAgents(t, c.bin, c.env); n != 4 { // Claude's is the other
		t.Errorf("%d agents, want 4", n)
	}

	// You quit one: it leaves the board, and isn't started again.
	c.tell(t, s.PID, "quit")
	waitUntil(t, "one you quit to leave the board", func() bool { return countAgents(t, c.bin, c.env) == 3 })

	// An npm install's codex launches the real one, here in a shell of its own;
	// and Codex by default.
	launcher := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(launcher, []byte("#!/bin/sh\n(\n'"+c.codex+"' \"$@\"\nexit $?\n)\nexit $?\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	c.env = append(c.env, "ATTN_CODEX_BIN="+launcher)
	config("  default: codex\n")
	out, code = attn(t, c.bin, c.env, "new", c.folder(t, "e2e-npm"))
	npm, _ := startedAgent(t, out, code)
	if a := agent(npm); a.Harness != model.HarnessCodex || a.SessionID != codexThread(5) || a.PID == 0 {
		t.Errorf("attn new with default: codex, from an npm install, started %+v", a)
	}
	if out, code := attn(t, c.bin, c.env, "agent", "done", npm); code != 0 {
		t.Errorf("attn agent done: exit %d\n%s", code, out)
	}
	waitUntil(t, "it to end", func() bool { starts := c.starts(t); return !alive(starts[len(starts)-1].PID) })

	stopDaemon(t, c.bin, c.env, h, daemonPID(t, h))
	checkLog(t, h, []string{codexThread(1), codexThread(2), codexThread(3), codexThread(4), "e2e hosted task", "e2e asked task", work, "e2e-fresh"})
}
