package tmux

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/platform"
)

// Respawn restarts a run in its own pane: the old process gets only a
// hangup, the new one starts after it exits, with the new folder, args and
// env, and the attached terminal keeps showing the same session. A stale
// process, an unknown run and no server are refused without ending anything.
func TestRespawn(t *testing.T) {
	s, _ := server(t)
	const id = "r-00000000000c"
	dir := create(t, s, id, envOf("lingering"))
	old := readReport(t, dir)
	tm := runIn(t, mustAttach(t, s, id), []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "TERM=xterm-256color"})
	waitFor(t, "the agent's screen", func() bool { return tm.shows(agentMark) })
	began, err := platform.ProcStart(old.PID)
	if err != nil {
		t.Fatal(err)
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	next := t.TempDir()
	spec := Spec{ID: id, Dir: next, Argv: []string{self, "--resume", "s-1"}, Env: agentEnv(), Replaces: Process{PID: old.PID, Start: began}}
	if _, err := s.Respawn(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	// The server's only run (as the chief's desk may be) is still hosted
	// while the new process waits, so EndIdle must not end the server.
	if ended, err := s.EndIdle(t.Context()); err != nil || ended {
		t.Errorf("EndIdle as the run started again = %v, %v; want the server left, hosting it", ended, err)
	}
	now := readReport(t, next)
	if got, err := os.ReadFile(filepath.Join(dir, signalsName)); err != nil || string(got) != "hangup\nended\n" {
		t.Errorf("the process it replaced got %q (%v); want a hangup alone, which it ended on before the new one began", got, err)
	}
	ended, err := os.Stat(filepath.Join(dir, signalsName))
	if err != nil {
		t.Fatal(err)
	}
	reported, err := os.Stat(filepath.Join(next, reportName))
	if err != nil {
		t.Fatal(err)
	}
	if reported.ModTime().Before(ended.ModTime()) {
		t.Errorf("the new process began at %v, before the one it replaced ended at %v", reported.ModTime(), ended.ModTime())
	}
	if now.PID == old.PID || !samePath(now.Cwd, next) || strings.Join(now.Args, " ") != "--resume s-1" {
		t.Errorf("the new process: pid %d (the old %d), in %q, with %q", now.PID, old.PID, now.Cwd, now.Args)
	}
	if tm.wrote("[exited]") || !tm.wrote("attn: restarting Claude") {
		t.Errorf("the terminal showing it: exited %v, saw the wait %v; want it on the run still, through the wait",
			tm.wrote("[exited]"), tm.wrote("attn: restarting Claude"))
	}
	waitFor(t, "the new process on the terminal's screen", func() bool { return tm.shows(agentMark) })
	if l, err := s.List(t.Context()); err != nil || len(l.Sessions) != 1 || l.Sessions[0].ID != id || l.Sessions[0].PID != now.PID || !l.Sessions[0].Attached {
		t.Errorf("the server after: %+v, %v; want the run, its pane the new process, still attached", l.Sessions, err)
	}

	// Refusals, each ending nothing: the replaced process is gone, the run
	// is unknown, there is no server.
	if _, err := s.Respawn(t.Context(), spec); !errors.Is(err, ErrReplaced) {
		t.Errorf("replacing a process the pane no longer runs: %v, want ErrReplaced", err)
	}
	other := spec
	other.ID = "r-00000000000d"
	if _, err := s.Respawn(t.Context(), other); !errors.Is(err, ErrNoSession) {
		t.Errorf("a run the server lacks: %v, want ErrNoSession", err)
	}
	if alive := alive(now.PID); !alive {
		t.Errorf("the run's process ended as a respawn was refused")
	}
	empty := New(shortDir(t), Options{Env: os.Environ(), Exec: []string{self, execRun}})
	if _, err := empty.Respawn(t.Context(), spec); !errors.Is(err, ErrNoServer) {
		t.Errorf("no server: %v, want ErrNoServer", err)
	}
	if _, err := s.Respawn(t.Context(), Spec{ID: id, Dir: next, Argv: []string{self}}); err == nil {
		t.Error("a respawn that names no process to replace was taken")
	}
}

// awaitExit waits until the replaced pid is gone or reused, gives up after
// its wait, and reports why a process can't be read. Start times under a
// second apart (Linux jitter, a clock change) count as the same process;
// two seconds apart is another.
func TestAwaitExit(t *testing.T) {
	began := time.Unix(1791858682, 123456000)
	p := replaced{PID: 42, Start: began.UnixMicro()}
	for _, tt := range []struct {
		name  string
		after time.Duration // when the process goes
		skew  time.Duration // how far its read start time is off until then
		other bool          // the pid is then reused
		err   error
		want  time.Duration
		fails string
	}{
		{name: "gone at once", want: 0},
		{name: "gone a second on", after: time.Second, want: time.Second},
		{name: "read a hundredth apart, gone a second on", after: time.Second, skew: -10 * time.Millisecond, want: time.Second},
		{name: "read 0.9 s apart, gone a second on", after: time.Second, skew: 900 * time.Millisecond, want: time.Second},
		{name: "read 2 s apart, another's", after: time.Hour, skew: 2 * time.Second, want: 0},
		{name: "its pid another's", after: 2 * time.Second, other: true, want: 2 * time.Second},
		{name: "never gone", after: time.Hour, want: 75 * time.Second, fails: "hasn't exited in 1m15s"},
		{name: "can't look", err: errors.New("sysctl: EPERM"), fails: "look at the Claude this one replaces"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				look := func(pid int) (time.Time, error) {
					switch {
					case pid != 42:
						return time.Time{}, fmt.Errorf("asked of pid %d", pid)
					case tt.err != nil:
						return time.Time{}, tt.err
					case time.Since(start) < tt.after:
						return began.Add(tt.skew), nil
					case tt.other:
						return began.Add(time.Minute), nil
					}
					return time.Time{}, platform.ErrNoProcess
				}
				var said bytes.Buffer
				err := awaitExit(p, "Claude", 75*time.Second, look, &said)
				if tt.fails == "" && err != nil || tt.fails != "" && (err == nil || !strings.Contains(err.Error(), tt.fails)) {
					t.Errorf("awaitExit = %v, want %q", err, tt.fails)
				}
				if waited := time.Since(start); tt.err == nil && (waited < tt.want || waited > tt.want+replacedPace) {
					t.Errorf("waited %v, want %v", waited, tt.want)
				}
				if said.String() != "attn: restarting Claude; waiting for the one before to exit\n" {
					t.Errorf("said %q", said.String())
				}
			})
		})
	}
}
