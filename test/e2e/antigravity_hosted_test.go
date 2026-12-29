//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// agyHosting is an agyTest whose attn hosts Antigravity, in the real tmux.
func agyHosting(t *testing.T) (agyTest, *tmux.Server, tmux.Binary) {
	t.Helper()
	a := agySetup(t)
	srv := tmux.New(a.attnHome.Tmux(), tmux.Options{Env: os.Environ()})
	installed, err := srv.Find(t.Context())
	if err != nil {
		t.Skipf("no tmux to test with: %v", err)
	}
	a.env = append(slices.DeleteFunc(a.env, func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return name == "TMUX" || name == "TMUX_PANE"
	}), "TERM=xterm-256color")
	a.turnOn(t)
	return a, srv, installed
}

// starts are the agys attn ran, the last one last.
func (a agyTest) starts(t *testing.T) []agyStart {
	t.Helper()
	return ocLines[agyStart](t, a.home, agyStarts)
}

// tell hands line to the agy attn ran in process pid, and waits until it did it.
func (a agyTest) tell(t *testing.T, pid int, line string) {
	t.Helper()
	path := filepath.Join(a.home, agyDriven+strconv.Itoa(pid))
	acked := func() []string {
		b, err := os.ReadFile(path + ".acks")
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return slices.Collect(strings.Lines(string(b)))
	}
	before := len(acked())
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
	waitUntil(t, "agy to do as told", func() bool { return len(acked()) > before })
	if last := acked()[before]; !strings.HasSuffix(last, "exit=<nil> output=\"\"\n") {
		t.Errorf("agy, told to %s: %s", line, last)
	}
}

// now is agent id as the board has it, which says after it, with 3, where it can't tell
// of one.
func (a agyTest) now(t *testing.T, id string) model.Agent {
	t.Helper()
	out, code := attn(t, a.bin, a.env, "agents", "--json")
	var board model.Board
	if err := json.NewDecoder(strings.NewReader(out)).Decode(&board); err != nil || code != 0 && code != 3 {
		t.Fatalf("attn agents --json: exit %d, %v", code, err)
	}
	for _, c := range board.Columns {
		if i := slices.IndexFunc(c.Rows, func(r model.Agent) bool { return r.ID == id }); i >= 0 {
			return c.Rows[i]
		}
	}
	return model.Agent{}
}

// resumesLogged is the last lines of h's daemon's log that say how a resume went, or a
// run that didn't start.
func resumesLogged(t *testing.T, h home.Home) string {
	t.Helper()
	b, err := os.ReadFile(h.DaemonLog())
	if err != nil {
		t.Error(err)
	}
	lines := slices.DeleteFunc(slices.Collect(strings.Lines(string(b))), func(l string) bool {
		return !strings.Contains(l, "resum") && !strings.Contains(l, "a run didn't start")
	})
	return strings.Join(lines[max(len(lines)-20, 0):], "")
}

// folder makes a folder of the user's, called name.
func (a agyTest) folder(t *testing.T, name string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(a.home)
	if err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(dir, "projects", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestAntigravityThatEndsLate has attn's tmux go while the agy it ran takes a while to
// exit, its conversation still its own. attn waits for that, and brings the agent back on
// its conversation, once. Another daemon that starts meanwhile sees that agy in no pane
// of attn's, so it takes the agent to run on, and brings nothing back by itself. The card
// says once that agy has gone that it ended, and u brings it back, once. While it still
// exits, u changes nothing, as on any agent that runs. One with no conversation yet says
// nothing of how it ended, and leaves the board: Archived has it, and nothing brings it
// back.
//
// Linux takes a process's terminal away as its tmux goes, a Mac doesn't. An agy in none is
// nobody's agent to a daemon that hasn't seen it before, so there that daemon brings the
// agent back by itself: it waits as long as an agy may take to exit, and then says which
// process has the conversation. u brings it back once that has gone.
func TestAntigravityThatEndsLate(t *testing.T) {
	for _, tt := range []struct {
		name     string
		lingers  time.Duration
		restarts bool
		talks    bool
	}{
		{"the daemon runs on", 2 * time.Second, false, true},
		{"another daemon since", 8 * time.Second, true, true},
		{"another daemon since, and no conversation yet", 8 * time.Second, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			noTerminal := tt.restarts && runtime.GOOS != "darwin"
			if noTerminal && !tt.talks {
				t.Skip("with no terminal and no conversation, nothing ties it to its agent, which starts afresh")
			}
			if noTerminal {
				tt.lingers = 2 * time.Minute // more than the daemon ever waits: it is let go below
			}
			a, srv, installed := agyHosting(t)
			h := a.attnHome
			letGo := func() {
				if err := os.WriteFile(filepath.Join(a.home, agyLetsGo), nil, 0o600); err != nil {
					t.Error(err)
				}
			}
			t.Cleanup(letGo) // a test that fails leaves none behind
			args := []string{"new", "--harness", "antigravity", a.folder(t, "e2e-late")}
			if tt.talks {
				args = append(args, "--", "-i", "e2e planted task")
			}
			out, code := attn(t, a.bin, a.env, args...)
			id, run := startedAgent(t, out, code)
			if tt.talks {
				waitUntil(t, "its conversation", func() bool { return a.now(t, id).SessionID != "" })
				a.tell(t, a.now(t, id).PID, "stop")
			}
			waitUntil(t, "its turn to end", func() bool { return isTurnDone(a.now(t, id)) })
			was := a.now(t, id)

			lingers := filepath.Join(a.home, agyLingers)
			if err := os.WriteFile(lingers, []byte(tt.lingers.String()), 0o600); err != nil {
				t.Fatal(err)
			}
			went := time.Now()
			if out, err := exec.Command(installed.Path, "-S", srv.Socket(), "kill-server").CombinedOutput(); err != nil {
				t.Fatalf("kill attn's tmux server: %v: %s", err, out)
			}
			waitUntil(t, "its agy to begin to end", func() bool { _, err := os.Stat(lingers); return errors.Is(err, os.ErrNotExist) })
			detail := "resumed after a restart"
			switch {
			case noTerminal:
				detail = "turn done"
				restart(t, a.bin, a.env)
				has := fmt.Sprintf("its conversation is open in another process: in an agy with no terminal (process %d)", was.PID)
				waitUntil(t, "its card to name that agy", func() bool { return strings.Contains(a.now(t, id).Detail, has) })
				if r := a.now(t, id); !alive(was.PID) || len(a.starts(t)) != 1 || r.State != model.StateNeedsYou {
					t.Errorf("as it exits: %+v\nits agy still there: %t; the agys attn ran: %+v", r, alive(was.PID), a.starts(t))
				}
				letGo()
				waitUntil(t, "that agy to exit", func() bool { return !alive(was.PID) })
				if out, code := attn(t, a.bin, a.env, "agent", "resume", id); code != 0 {
					t.Errorf("attn agent resume: exit %d\n%s", code, out)
				}
			case tt.restarts:
				detail = "turn done"
				restart(t, a.bin, a.env)
				waitUntil(t, "it on the board again", func() bool { return a.now(t, id).PID == was.PID })
				out, code := attn(t, a.bin, a.env, "agent", "resume", id)
				if code != 0 || !strings.HasSuffix(out, "(unchanged)\n") || !alive(was.PID) || len(a.starts(t)) != 1 {
					t.Errorf("u as it exits: exit %d, %s\nits agy still there: %t; the agys attn ran: %+v", code, out, alive(was.PID), a.starts(t))
				}
				if !tt.talks {
					waitUntil(t, "it off the board", func() bool { return a.now(t, id).ID == "" })
					time.Sleep(3 * time.Second) // for one to come by itself
					out, code := attn(t, a.bin, a.env, "agent", "resume", id)
					if code == 0 || !strings.Contains(out, "it has no session attn can resume") {
						t.Errorf("attn agent resume: exit %d\n%s", code, out)
					}
					if ids := archivedOf(t, a.bin, a.env); !slices.Equal(ids, []string{id}) || len(a.starts(t)) != 1 || a.now(t, id).ID != "" {
						t.Errorf("once it has gone: archived %q; the agys attn ran: %+v", ids, a.starts(t))
					}
					stopDaemon(t, a.bin, a.env, h, daemonPID(t, h))
					return
				}
				waitUntil(t, "its card to say so", func() bool {
					return a.now(t, id).Detail == "ended · its terminal closed, or it was stopped"
				})
				time.Sleep(3 * time.Second) // for one to come by itself
				if r := a.now(t, id); len(a.starts(t)) != 1 || r.PID != 0 || !slices.Contains(r.Actions, model.ActionResume) {
					t.Errorf("once it has gone: %+v; the agys attn ran: %+v", r, a.starts(t))
				}
				if out, code := attn(t, a.bin, a.env, "agent", "resume", id); code != 0 {
					t.Errorf("attn agent resume: exit %d\n%s", code, out)
				}
			}
			waitUntil(t, "it back", func() bool { r := a.now(t, id); return r.RunID != "" && r.RunID != run && r.PID != 0 })
			if alive(was.PID) || !noTerminal && time.Since(went) < tt.lingers {
				t.Errorf("back %s after attn's tmux went, with its agy still there: %t", time.Since(went), alive(was.PID))
			}
			time.Sleep(3 * time.Second) // for a second one to come
			r, starts := a.now(t, id), a.starts(t)
			if r.SessionID != was.SessionID || r.Detail != detail || len(starts) != 2 ||
				!slices.Equal(starts[1].Args, []string{"--conversation", was.SessionID, "--no-server", "--model", "gemini-4-hydrogen-low"}) || starts[1].PID != r.PID {
				t.Errorf("back: %+v\nof the agys attn ran: %+v", r, starts)
			}
			stopDaemon(t, a.bin, a.env, h, daemonPID(t, h))
			if b, err := os.ReadFile(filepath.Join(a.home, agyTwice)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("two agys came to one conversation: %v\n%s", err, b)
			}
		})
	}
}

// TestAntigravityHosted starts agys in attn's tmux (the real tmux, a fake agy) and takes
// them through what attn does with an agent it hosts: on the board before its first
// prompt, in an environment that names no other session of agy's; found again once the
// daemon restarted; lost with attn's tmux, and back as the same agent, afresh with no
// conversation and never with its first prompt a second time, or on the one it had, also
// where attn never saw it; done, and back with u; not brought back while another agy has
// its conversation, in words that give no command; and the refusals. No two agys come to
// one conversation in all that. The log names no conversation, title, prompt or folder.
func TestAntigravityHosted(t *testing.T) {
	a, srv, installed := agyHosting(t)
	h := a.attnHome
	now := func(id string) model.Agent { t.Helper(); return a.now(t, id) }
	start := func(dir string, args ...string) (id string, r model.Agent, s agyStart) {
		t.Helper()
		out, code := attn(t, a.bin, a.env, append([]string{"new", "--harness", "antigravity", dir, "--"}, args...)...)
		id, run := startedAgent(t, out, code)
		if r = now(id); r.Harness != model.HarnessAntigravity || r.RunID != run || r.Runtime != model.RuntimeTmux {
			t.Fatalf("the agent attn new started: %+v", r)
		}
		// The board may show its process before it has noted its start.
		var starts []agyStart
		noted := func(s agyStart) bool { return s.PID == r.PID }
		waitUntil(t, "agy to note its start", func() bool {
			r, starts = now(id), a.starts(t)
			return slices.ContainsFunc(starts, noted)
		})
		return id, r, starts[slices.IndexFunc(starts, noted)]
	}
	// back waits until id is back in another run of attn's tmux, gives its card a while
	// to say says, and returns it with the agy that runs it.
	back := func(what, id, run, says string) (model.Agent, agyStart) {
		t.Helper()
		came := false
		defer func() {
			if !came {
				t.Logf("%s: its card is %+v\nand the daemon's log of resumes ends\n%s", what, now(id), resumesLogged(t, h))
			}
		}()
		waitUntil(t, what, func() bool { r := now(id); return r.RunID != "" && r.RunID != run && r.PID != 0 })
		came = true
		for range 50 {
			if says == "" || now(id).Detail == says {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		r, starts := now(id), a.starts(t)
		if says != "" && r.Detail != says {
			t.Errorf("%s: its card says %q, want %q", what, r.Detail, says)
		}
		i := slices.IndexFunc(starts, func(s agyStart) bool { return s.PID == r.PID })
		if i < 0 {
			t.Fatalf("%s: %+v, none of the agys attn ran", what, r)
		}
		return r, starts[i]
	}
	// done ends id, whose agy is pid, and waits until that has gone.
	done := func(id string, pid int) {
		t.Helper()
		if out, code := attn(t, a.bin, a.env, "agent", "done", id); code != 0 || !strings.Contains(out, "attn is ending its Antigravity") {
			t.Errorf("attn agent done: exit %d\n%s", code, out)
		}
		waitUntil(t, "its process to end", func() bool { return !alive(pid) })
	}
	// resume asks for id until attn no longer says to ask again.
	resume := func(id string) (out string, code int) {
		t.Helper()
		waitUntil(t, "an answer to resume", func() bool {
			out, code = attn(t, a.bin, a.env, "agent", "resume", id)
			return code == 0 || !strings.Contains(out, "try again in a moment")
		})
		return out, code
	}

	// On the board before its first prompt, from inside another agy.
	yours := a.env
	a.env = append(slices.Clone(yours), "ANTIGRAVITY_CONVERSATION_ID=planted", "ANTIGRAVITY_CSRF_TOKEN=planted-token")
	work := a.folder(t, "e2e-work")
	never, r, s := start(work, "--sandbox")
	a.env = yours
	if r.PID != s.PID || !isTurnDone(r) || r.State != model.StateNeedsYou || r.Title != "e2e-work" || r.SessionID != "" {
		t.Errorf("before its first prompt: %+v", r)
	}
	if !slices.Equal(s.Args, []string{"--no-server", "--sandbox"}) || s.Dir != work || len(s.Session) != 0 {
		t.Errorf("agy started: %+v", s)
	}
	// One that asks whether you trust the folder has none either, whatever you gave it.
	asks := a.folder(t, "e2e-asks")
	if err := os.WriteFile(filepath.Join(asks, agyAsks), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	asked, r2, s2 := start(asks, "-i", "e2e planted first", "--sandbox")
	if !slices.Equal(s2.Args, []string{"--no-server", "-i", "e2e planted first", "--sandbox"}) || r2.Title != "e2e-asks" || r2.SessionID != "" {
		t.Errorf("agy started with a first prompt: %+v\nwith %+v", r2, s2)
	}

	// The daemon restarted: both run on, the same agents.
	restart(t, a.bin, a.env)
	for id, was := range map[string]model.Agent{never: r, asked: r2} {
		waitUntil(t, "it on the board again", func() bool { n := now(id); return n.RunID == was.RunID && n.PID == was.PID })
	}

	// attn's tmux lost: both start afresh, and the prompt isn't given again.
	killTmux(t, h, srv, installed)
	r, s = back("one never prompted started again", never, r.RunID, "started again after a restart")
	if !slices.Equal(s.Args, []string{"--no-server", "--sandbox"}) || s.Dir != work || r.SessionID != "" {
		t.Errorf("one never prompted: %+v\nwith %+v", r, s)
	}
	r2, s2 = back("one given a prompt started again", asked, r2.RunID, "its first prompt may have been sent: look before you send it again")
	if !slices.Equal(s2.Args, []string{"--no-server", "--sandbox"}) || r2.SessionID != "" {
		t.Errorf("one given a prompt: %+v\nwith %+v", r2, s2)
	}

	// Done with no conversation: there is nothing to have back.
	done(never, s.PID)
	if out, code := resume(never); code == 0 || !strings.Contains(out, "it has no session attn can resume") || strings.Contains(out, "agy ") {
		t.Errorf("attn agent resume of one with no conversation: exit %d\n%s", code, out)
	}

	// Its first turn, which attn's tmux cuts short.
	a.tell(t, s2.PID, "trust")
	a.tell(t, s2.PID, "prompt e2e planted task, of many words")
	waitUntil(t, "its turn", func() bool { n := now(asked); return isRunning(n) && n.SessionID != "" })
	r2 = now(asked)
	on := r2.SessionID
	resumed := []string{"--conversation", on, "--no-server", "--sandbox"}
	time.Sleep(1200 * time.Millisecond) // so that the agy after it can't have begun it
	killTmux(t, h, srv, installed)
	r2, s2 = back("it resumed with attn's tmux gone", asked, r2.RunID, "its turn was cut short")
	if !slices.Equal(s2.Args, resumed) || s2.Dir != asks || r2.SessionID != on {
		t.Errorf("resumed: %+v\nwith %+v", r2, s2)
	}

	// A conversation attn never saw, as its daemon was gone, is the agent's all the same.
	unseen, r3, s3 := start(a.folder(t, "e2e-unseen"), "-i", "e2e planted unseen")
	if waitUntil(t, "its conversation", func() bool { return now(unseen).SessionID != "" }); t.Failed() {
		t.FailNow()
	}
	a.tell(t, s3.PID, "stop")
	fresh, r4, s4 := start(a.folder(t, "e2e-fresh"), "--model", "Gemini Helium (Low)")
	stopDaemon(t, a.bin, a.env, h, daemonPID(t, h))
	a.tell(t, s4.PID, "prompt e2e planted while attn was gone")
	a.tell(t, s4.PID, "stop")
	killTmux(t, h, srv, installed)
	r4, s4 = back("one whose conversation attn never saw", fresh, r4.RunID, "resumed after a restart")
	helium := []string{"--conversation", r4.SessionID, "--no-server", "--model", "gemini-helium-low"}
	if r4.SessionID == "" || !slices.Equal(s4.Args, helium) {
		t.Errorf("one whose conversation attn never saw: %+v\nwith %+v", r4, s4)
	}
	r3, s3 = back("the other", unseen, r3.RunID, "resumed after a restart")
	if !slices.Equal(s3.Args, []string{"--conversation", r3.SessionID, "--no-server", "--model", "gemini-4-hydrogen-low"}) {
		t.Errorf("the other: %+v\nwith %+v", r3, s3)
	}

	// D ends it. While the shared server has its conversation u doesn't have it back,
	// and gives no command that would; once that has gone it does.
	r2, s2 = back("it", asked, "", "")
	done(asked, s2.PID)
	server, tellServer := a.start(t, "server", nil, "server", "start")
	tellServer("open " + on)
	before := len(a.starts(t))
	out, code := resume(asked)
	if code == 0 || !strings.Contains(out, "its conversation is open in another process: in Antigravity's shared server; end it there, then resume it here") || strings.Contains(out, "--conversation") || strings.Contains(out, on) {
		t.Errorf("attn agent resume, its conversation open elsewhere: exit %d\n%s", code, out)
	}
	if n := len(a.starts(t)); n != before {
		t.Errorf("%d agys started, want none", n-before)
	}
	if err := server.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := server.Wait(); err != nil {
		t.Fatal(err)
	}
	if out, code := resume(asked); code != 0 {
		t.Errorf("attn agent resume, once it is free: exit %d\n%s", code, out)
	}
	waitUntil(t, "it back", func() bool { n := now(asked); return n.PID != 0 && n.Intent == model.IntentActive })
	if starts := a.starts(t); !slices.Equal(starts[len(starts)-1].Args, resumed) {
		t.Errorf("back with %q", starts[len(starts)-1].Args)
	}

	// Opened in a window of yours with no model named, agy is on its default there. Back
	// in attn's tmux it is on the one that the conversation's last reply came from.
	done(fresh, s4.PID)
	waitUntil(t, "attn to see its end", func() bool {
		var list model.Archived
		if out, code := attn(t, a.bin, a.env, "agents", "--archived", "--json"); code != 0 || json.Unmarshal([]byte(out), &list) != nil {
			t.Fatalf("attn agents --archived --json: exit %d\n%s", code, out)
		}
		i := slices.IndexFunc(list.Agents, func(r model.Agent) bool { return r.ID == fresh })
		return i >= 0 && list.Agents[i].PID == 0
	})
	window, _ := a.start(t, "e2e-fresh", nil, "--conversation", r4.SessionID)
	waitUntil(t, "it in your window", func() bool { return now(fresh).PID == window.Process.Pid })
	if err := window.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := window.Wait(); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "your window's end", func() bool { return now(fresh).PID == 0 || now(fresh).Activity == model.ActivityEnded })
	if out, code := resume(fresh); code != 0 {
		t.Errorf("attn agent resume, after a window of yours: exit %d\n%s", code, out)
	}
	if _, s4 = back("it after a window of yours", fresh, "", ""); !slices.Equal(s4.Args, helium) {
		t.Errorf("after a window of yours: %+v", s4)
	}

	// What attn starts no agy with, in a line each.
	before = len(a.starts(t))
	for _, r := range []struct {
		args []string
		says string
	}{
		{[]string{"-p", "e2e planted"}, "leave out -p"},
		{[]string{"--conversation", on}, "attn chooses the conversation Antigravity opens: leave out --conversation"},
		{[]string{"--server"}, "leave out --server"},
		{[]string{"--dream"}, "attn doesn't know this option of Antigravity's: leave out --dream"},
	} {
		if out, code := attn(t, a.bin, a.env, append([]string{"new", "--harness", "antigravity", work, "--"}, r.args...)...); code == 0 || !strings.Contains(out, r.says) || strings.Contains(out, "planted") || strings.Count(out, "\n") > 1 {
			t.Errorf("attn new with %q: exit %d\n%s", r.args, code, out)
		}
	}
	if n := len(a.starts(t)); n != before {
		t.Errorf("%d agys started, want none for what is refused", n-before)
	}

	// You quit one: it leaves the board, and isn't started again.
	if err := syscall.Kill(s4.PID, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "one you quit to end", func() bool { return !alive(s4.PID) })
	waitUntil(t, "the board to say so", func() bool { return now(fresh).PID == 0 || now(fresh).Activity == model.ActivityEnded })

	stopDaemon(t, a.bin, a.env, h, daemonPID(t, h))
	if b, err := os.ReadFile(filepath.Join(a.home, agyTwice)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("two agys came to one conversation: %v\n%s", err, b)
	}
	checkLog(t, h, []string{on, r3.SessionID, r4.SessionID, "planted", "projects/", "e2e-work", "e2e-asks"})
}
