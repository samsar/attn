//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
)

// updates puts version in the place of the agy installed, as agy does under those that
// run: the file they run is renamed.
func (a agyTest) updates(t *testing.T, version string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Rename(a.agy, a.agy+"."+strings.ReplaceAll(version, ".", "")+".old"),
		os.WriteFile(filepath.Join(filepath.Dir(a.agy), agyUpdated), []byte(version), 0o600)); err != nil {
		t.Fatal(err)
	}
	copyFile(t, self, a.agy)
	waitUntil(t, "attn to see "+version+" installed", func() bool { return a.status(t).Version == version })
}

// TestAntigravityMoves moves agys of yours, in a tmux of your own, into attn's (the real
// tmux, a fake agy), and restarts one onto a new version: each once its turn is done, as
// the same agent on its conversation, with its options and its model, and only once the
// old one has exited: none starts where that takes longer than attn waits. The new one is the agy
// installed, not the renamed file the old one ran. Beside a second agy on the conversation
// neither ends anything. No two agys that attn runs come to one conversation.
func TestAntigravityMoves(t *testing.T) {
	a, _, installed := agyHosting(t)
	yours := newYourTmux(t, installed, a.env)
	// open starts your agy with args in a tab of its own.
	open := func(name string, args ...string) (dir string, pid int) {
		t.Helper()
		dir, before := a.folder(t, name), len(a.starts(t))
		yours.tabOf(t, name, dir, nil, a.agy, args...)
		waitUntil(t, "your agy to start", func() bool { return len(a.starts(t)) > before })
		return dir, a.starts(t)[before].PID
	}
	on := func(pid int, done func(model.Agent) bool) model.Agent {
		t.Helper()
		var found model.Agent
		waitUntil(t, "your agy on the board", func() bool { found = a.agents(t)[pid]; return found.ID != "" && done(found) })
		return found
	}
	talks := func(r model.Agent) bool { return r.SessionID != "" && isRunning(r) }
	show := func(id string) model.Agent {
		t.Helper()
		out, code := attn(t, a.bin, a.env, "agent", "show", id, "--json")
		var d model.AgentDetail
		if err := json.Unmarshal([]byte(out), &d); code != 0 || err != nil {
			t.Fatalf("attn agent show: exit %d, %v", code, err)
		}
		return d.Agent
	}
	// moves has attn move id, which waits for the end of its turn.
	moves := func(id string, pid int) {
		t.Helper()
		if out, code := attn(t, a.bin, a.env, "agent", "move", id); code != 0 {
			t.Fatalf("attn agent move: exit %d\n%s", code, out)
		}
		for range 3 {
			time.Sleep(time.Second)
			if r := show(id); !alive(pid) || r.Hosted() || r.Move == nil || r.Move.Waits != "its turn to end" {
				t.Fatalf("as it works: %+v, its move %+v, its agy alive %t", r, r.Move, alive(pid))
			}
		}
	}
	hosted := func(r model.Agent) bool { return r.Hosted() && r.Move == nil && r.PID != 0 }

	// Moved once its turn is done.
	dir, pid := open("e2e-mine", "--sandbox", "-i", "e2e planted task")
	mine := on(pid, talks)
	moves(mine.ID, pid)
	a.tell(t, pid, "stop")
	moved := awaitRestart(t, a.bin, a.env, mine.ID, "it hosted", hosted)
	resumed := []string{"--conversation", mine.SessionID, "--no-server", "--sandbox", "--model", "gemini-4-hydrogen-low"}
	starts := a.starts(t)
	last := starts[len(starts)-1]
	if len(starts) != 2 || last.PID != moved.PID || !slices.Equal(last.Args, resumed) || last.Dir != dir || moved.SessionID != mine.SessionID {
		t.Errorf("moved: %+v\nof the agys that started: %+v", moved, starts)
	}
	if screen := yours.screen(t, "e2e-mine"); alive(pid) || !strings.Contains(screen, "SHELL BACK") {
		t.Errorf("your agy alive: %t, its tab:\n%s", alive(pid), screen)
	}

	// One that takes longer to exit than attn waits for: attn starts none, and a resume
	// brings it back once it has gone.
	_, slow := open("e2e-slow", "-i", "e2e planted other")
	late := on(slow, talks)
	if err := os.WriteFile(filepath.Join(a.home, agyLingers), []byte("12s"), 0o600); err != nil {
		t.Fatal(err)
	}
	moves(late.ID, slow)
	a.tell(t, slow, "stop")
	awaitRestart(t, a.bin, a.env, late.ID, "its card to say that it hasn't exited", func(r model.Agent) bool {
		return r.Move != nil && r.Move.NotExited && alive(slow) && len(a.starts(t)) == 3
	})
	awaitRestart(t, a.bin, a.env, late.ID, "its card to say what became of the move", func(r model.Agent) bool {
		return r.Activity == model.ActivityEnded && strings.Contains(r.Detail, "took longer to exit than attn waits for it")
	})
	if alive(slow) || len(a.starts(t)) != 3 {
		t.Errorf("once the move is over: your agy alive %t, %d agys started", alive(slow), len(a.starts(t)))
	}
	if out, code := attn(t, a.bin, a.env, "agent", "resume", late.ID); code != 0 {
		t.Errorf("attn agent resume: exit %d\n%s", code, out)
	}
	if r := awaitRestart(t, a.bin, a.env, late.ID, "it hosted", hosted); r.SessionID != late.SessionID || len(a.starts(t)) != 4 {
		t.Errorf("resumed: %+v, %d agys started", r, len(a.starts(t)))
	}

	// Onto the agy installed since, once it has saved, where attn's tmux types replies.
	run := moved.RunID
	a.updates(t, "1.6.5")
	restarts := func() (string, int) {
		return attn(t, a.bin, a.env, "agent", "restart", mine.ID, "--no-save")
	}
	if installed.SaysPaste() {
		if out, code := attn(t, a.bin, a.env, "agent", "restart", mine.ID); code != 0 || !strings.Contains(out, "saving first") {
			t.Fatalf("attn agent restart: exit %d\n%s", code, out)
		}
		awaitRestart(t, a.bin, a.env, mine.ID, "it to save", func(r model.Agent) bool {
			return isRunning(r) && r.Restart != nil && r.Restart.Waits == "its save to end"
		})
		if !alive(moved.PID) || len(a.starts(t)) != 4 {
			t.Errorf("as it saves: its agy alive %t, %d agys started", alive(moved.PID), len(a.starts(t)))
		}
		a.tell(t, moved.PID, "stop")
	} else if out, code := restarts(); code != 0 || !strings.Contains(out, "restart on Antigravity 1.6.5, without saving") {
		t.Fatalf("attn agent restart --no-save: exit %d\n%s", code, out)
	}
	is := awaitRestart(t, a.bin, a.env, mine.ID, "it on 1.6.5", func(r model.Agent) bool { return r.Version == "1.6.5" && r.Restart == nil })
	starts = a.starts(t)
	last = starts[len(starts)-1]
	if is.RunID != run || is.SessionID != mine.SessionID || is.Detail != "restarted on Antigravity 1.6.5" || alive(moved.PID) ||
		len(starts) != 5 || last.PID != is.PID || !slices.Equal(last.Args, resumed) || last.Program != a.agy {
		t.Errorf("restarted: %+v\nof the agys that started: %+v", is, starts)
	}
	if b, err := os.ReadFile(filepath.Join(a.home, agyTwice)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("two agys came to one conversation: %v\n%s", err, b)
	}

	// Not while another agy is on its conversation.
	a.updates(t, "1.6.6")
	_, second := open("e2e-second", "--conversation", mine.SessionID)
	other := on(second, func(r model.Agent) bool { return r.SessionID == mine.SessionID })
	const taken = "its conversation runs already, as another agent"
	if out, code := restarts(); code == 0 || !strings.Contains(out, taken) {
		t.Errorf("attn agent restart beside another: exit %d\n%s", code, out)
	}
	if out, code := attn(t, a.bin, a.env, "agent", "move", other.ID); code == 0 || !strings.Contains(out, taken) {
		t.Errorf("attn agent move beside another: exit %d\n%s", code, out)
	}
	if !alive(is.PID) || !alive(second) || len(a.starts(t)) != 6 {
		t.Errorf("beside another: its agy alive %t, the other %t, %d agys started", alive(is.PID), alive(second), len(a.starts(t)))
	}
	// Once that has gone and the agent has had a turn, it is restarted.
	if err := syscall.Kill(second, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the other to exit", func() bool { return !alive(second) })
	a.tell(t, is.PID, "prompt e2e planted next")
	a.tell(t, is.PID, "stop")
	waitUntil(t, "a restart to be taken", func() bool { _, code := restarts(); return code == 0 })
	if r := awaitRestart(t, a.bin, a.env, mine.ID, "it on 1.6.6", func(r model.Agent) bool { return r.Version == "1.6.6" && r.Restart == nil }); r.SessionID != mine.SessionID || alive(is.PID) {
		t.Errorf("restarted once the other had gone: %+v, the old one alive %t", r, alive(is.PID))
	}

	stopDaemon(t, a.bin, a.env, a.attnHome, daemonPID(t, a.attnHome))
	checkLog(t, a.attnHome, []string{"planted", mine.SessionID, late.SessionID, dir})
}
