package tmux

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/procutil"
)

// quitting starts the fake agent that quits on its second ctrl+c as run id,
// and returns its folder and report.
func quitting(t *testing.T, s *Server, id string) (string, report) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, err := s.Create(t.Context(), Spec{ID: id, Dir: dir, Argv: []string{self}, Env: envOf("quits"), Quits: true}); err != nil {
		t.Fatal(err)
	}
	return dir, readReport(t, dir)
}

func signalsOf(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, signalsName))
	if err != nil {
		return ""
	}
	return string(b)
}

// A run that is ending gets ctrl+c and nothing else, so what you type between
// two of them isn't taken; once its program has quit, the run is gone. No other
// run is touched.
func TestInterrupt(t *testing.T) {
	s, b := server(t)
	const id, other = "r-0000000000c1", "r-0000000000c10"
	otherDir := create(t, s, other, agentEnv())
	pids := map[string]int{other: readReport(t, otherDir).PID}
	dir, r := quitting(t, s, id)
	pids[id] = r.PID
	for run, want := range map[string]bool{id: true, other: false} {
		host, _, err := s.Has(t.Context(), run)
		if err != nil {
			t.Fatal(err)
		}
		if e, err := s.Ending(t.Context(), run); err != nil || e != (Ending{Host: host, PID: pids[run], Quits: want}) {
			t.Errorf("Ending(%s) = %+v, %v; want %v, pid %d on %+v", run, e, err, want, pids[run], host)
		}
	}

	if err := s.Interrupt(t.Context(), id, 0); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "ctrl+c to reach the agent", func() bool { return inputOf(dir) == "\x03" })
	ctl(t, s, b.Path, "send-keys", "-t", paneTarget(id), "-l", "go on")
	if err := s.Interrupt(t.Context(), id, 0); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the run to go", func() bool {
		_, has, err := s.Has(t.Context(), id)
		return err == nil && !has
	})
	if in, signals := inputOf(dir), signalsOf(dir); in != "\x03\x03" || signals != "quit\n" {
		t.Errorf("the agent read %q and ended on %q; want two ctrl+c, then quit", in, signals)
	}
	if err := s.Interrupt(t.Context(), id, 0); !errors.Is(err, ErrNoSession) {
		t.Errorf("a run that quit: %v, want ErrNoSession", err)
	}
	if _, err := s.Ending(t.Context(), id); !errors.Is(err, ErrNoSession) {
		t.Errorf("Ending of one that quit: %v, want ErrNoSession", err)
	}
	if got := inputOf(otherDir); got != "" {
		t.Errorf("another run read %q, want nothing", got)
	}
}

// With a pid, only that process gets ctrl+c or a hangup, and its pane takes
// what you type as before.
func TestInterruptAProcess(t *testing.T) {
	s, b := server(t)
	const id = "r-0000000000c2"
	dir, r := quitting(t, s, id)
	for name, do := range map[string]func(pid int) error{
		"Interrupt": func(pid int) error { return s.Interrupt(t.Context(), id, pid) },
		"HangUp":    func(pid int) error { return s.HangUp(t.Context(), id, pid) },
	} {
		if err := do(r.PID + 1); !errors.Is(err, ErrReplaced) {
			t.Errorf("%s of another process: %v, want ErrReplaced", name, err)
		}
	}
	ctl(t, s, b.Path, "send-keys", "-t", paneTarget(id), "-l", "a")
	if err := s.Interrupt(t.Context(), id, r.PID); err != nil {
		t.Fatal(err)
	}
	ctl(t, s, b.Path, "send-keys", "-t", paneTarget(id), "-l", "b")
	waitFor(t, "the keys to reach the agent", func() bool { return inputOf(dir) == "a\x03b" })
	if err := s.HangUp(t.Context(), id, r.PID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the hangup", func() bool { return signalsOf(dir) == "hangup\n" })
}

func TestInterruptNothing(t *testing.T) {
	s, _ := server(t)
	for name, do := range map[string]func(id string) error{
		"Ending":    func(id string) error { _, err := s.Ending(t.Context(), id); return err },
		"Interrupt": func(id string) error { return s.Interrupt(t.Context(), id, 0) },
		"HangUp":    func(id string) error { return s.HangUp(t.Context(), id, 7) },
	} {
		if err := do("r-0000000000c3"); !errors.Is(err, ErrNoServer) {
			t.Errorf("%s with no server: %v, want ErrNoServer", name, err)
		}
		if err := do("a; kill-server"); err == nil {
			t.Errorf("%s took what is no run id", name)
		}
	}
	const last = "r-0000000000c4"
	readReport(t, create(t, s, last, agentEnv()))
	if err := s.Kill(t.Context(), last); err != nil {
		t.Fatal(err)
	}
	if err := s.Interrupt(t.Context(), last, 0); !errors.Is(err, ErrNoSession) {
		t.Errorf("a server that hosts nothing: %v, want ErrNoSession", err)
	}
}

// A run restarted whose program quits on ctrl+c goes on until it has quit,
// with no hangup, and only then does the new one begin, on the terminal that
// showed it. Of two asked for, as by a daemon that died and the next, one
// begins.
func TestRespawnWaitsForItToQuit(t *testing.T) {
	s, _ := server(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const id = "r-0000000000c5"
	for _, hangsUp := range []bool{false, true} {
		dir, old := quitting(t, s, id)
		began, err := platform.ProcStart(old.PID)
		if err != nil {
			t.Fatal(err)
		}
		tm := runIn(t, mustAttach(t, s, id), []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "TERM=xterm-256color"})
		waitFor(t, "the agent's screen", func() bool { return tm.shows(agentMark) })

		dropped, next := t.TempDir(), t.TempDir()
		for _, to := range []string{dropped, next} {
			spec := Spec{ID: id, Dir: to, Argv: []string{self}, Env: envOf("quits"), Quits: true, Replaces: Process{PID: old.PID, Start: began}}
			if _, err := s.Respawn(t.Context(), spec); err != nil {
				t.Fatal(err)
			}
		}
		if l, err := s.List(t.Context()); err != nil || len(l.Sessions) != 1 || l.Sessions[0].PID != old.PID {
			t.Errorf("while the old one runs: %+v, %v; want the run on it still", l.Sessions, err)
		}
		if in, signals := inputOf(dir), signalsOf(dir); in != "" || signals != "" {
			t.Errorf("the respawn alone gave the old one %q and %q, want nothing", in, signals)
		}

		ends := "quit\n"
		if hangsUp {
			ends = "hangup\n"
			if err := s.HangUp(t.Context(), id, old.PID); err != nil {
				t.Fatal(err)
			}
		} else {
			for range 2 {
				if err := s.Interrupt(t.Context(), id, old.PID); err != nil {
					t.Fatal(err)
				}
			}
		}
		now := readReport(t, next)
		if got := signalsOf(dir); got != ends {
			t.Errorf("the old one ended on %q, want %q", got, ends)
		}
		if err := s.Interrupt(t.Context(), id, old.PID); !errors.Is(err, ErrReplaced) {
			t.Errorf("ctrl+c for the old one, now gone: %v, want ErrReplaced", err)
		}
		waitFor(t, "the new one on the terminal's screen", func() bool { return tm.shows(agentMark) })
		if tm.wrote("[exited]") {
			t.Error("the terminal showing the run exited")
		}
		if l, err := s.List(t.Context()); err != nil || len(l.Sessions) != 1 || l.Sessions[0].PID != now.PID || !l.Sessions[0].Attached {
			t.Errorf("after: %+v, %v; want the run on the new one, attached", l.Sessions, err)
		}
		if e, err := s.Ending(t.Context(), id); err != nil || !e.Quits || e.PID != now.PID {
			t.Errorf("Ending of the new one = %+v, %v; want it to quit, pid %d", e, err, now.PID)
		}
		time.Sleep(2 * replacedPace)
		if _, err := os.Stat(filepath.Join(dropped, reportName)); err == nil {
			t.Error("the one asked for first began too")
		}
		if in := inputOf(next); in != "" {
			t.Errorf("the new one read %q, want nothing", in)
		}
		if err := s.Kill(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
}

// A run asked for again while the one asked for first is still starting begins:
// each reads a file of its own, so the first, which goes, doesn't take the
// other's with it.
func TestRespawnTwiceAtOnce(t *testing.T) {
	s, _ := server(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const id = "r-0000000000c6"
	_, old := quitting(t, s, id)
	began, err := platform.ProcStart(old.PID)
	if err != nil {
		t.Fatal(err)
	}
	respawn := func(to string) {
		t.Helper()
		spec := Spec{ID: id, Dir: to, Argv: []string{self}, Env: envOf("quits"), Quits: true, Replaces: Process{PID: old.PID, Start: began}}
		if _, err := s.Respawn(t.Context(), spec); err != nil {
			t.Fatal(err)
		}
	}

	// The first one starts as slowly as on a busy machine: it reads its file only
	// once the second one's is written, right before tmux is told to end it.
	run, exec := s.opts.Run, s.opts.Exec
	dir := t.TempDir()
	begin, read := filepath.Join(dir, "begin"), filepath.Join(dir, "read")
	s.opts.Exec = []string{"/bin/sh", "-c", `until [ -e "$0" ]; do sleep 0.01; done; cat "$3" >"$0.of"; rm "$3"; mv "$0.of" "$1"; exec sleep 60`, begin, read, "file"}
	first, next := t.TempDir(), t.TempDir()
	respawn(first)
	s.opts.Exec = exec
	s.opts.Run = func(ctx context.Context, c procutil.Cmd) ([]byte, error) {
		if slices.Contains(c.Args, "kill-window") {
			if err := os.WriteFile(begin, nil, 0o600); err != nil {
				t.Error(err)
			}
			waitFor(t, "the first one to read its file", func() bool { _, err := os.Stat(read); return err == nil })
		}
		return run(ctx, c)
	}
	respawn(next)
	if err := s.HangUp(t.Context(), id, old.PID); err != nil {
		t.Fatal(err)
	}
	readReport(t, next)
}

// lateContext is one whose deadline has passed and that doesn't say so yet, as
// when a dial fails on that deadline before the context's own timer has run.
type lateContext struct{ context.Context }

func (lateContext) Deadline() (time.Time, bool) { return time.Now().Add(-time.Millisecond), true }

// A ctrl+c that the caller's limit cuts short as it dials says that, and not that
// attn's tmux isn't running.
func TestACutDialIsNoServerGone(t *testing.T) {
	if err := noServer(lateContext{t.Context()}); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrNoServer) {
		t.Errorf("past the deadline: %v, want that it passed", err)
	}
	soon, cancel := context.WithTimeout(t.Context(), time.Hour)
	defer cancel()
	for _, ctx := range []context.Context{t.Context(), soon} {
		if err := noServer(ctx); !errors.Is(err, ErrNoServer) {
			t.Errorf("before any deadline: %v, want %v", err, ErrNoServer)
		}
	}
}
