package antigravity

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
)

// kindEnv has this program, run to hold files (holdsEnv), be a process that Linux
// gives as root's by the files in its /proc: private, as ssh-agent keeps itself, or
// headless, its first thread ended while others run on.
const kindEnv = "ATTN_TEST_KIND"

func init() {
	switch os.Getenv(kindEnv) {
	case "private":
		if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "headless":
		go func() {
			for {
				if _, err := platform.OpenFiles(os.Getpid()); errors.Is(err, platform.ErrNoProcess) {
					break
				}
				time.Sleep(time.Millisecond)
			}
			os.Exit(hold(os.Getenv(holdsEnv)))
		}()
		// The first thread's own end, which only an init is sure to run on.
		_, _, errno := unix.Syscall(unix.SYS_EXIT, 0, 0, 0)
		fmt.Fprintln(os.Stderr, "the first thread runs on:", errno)
		os.Exit(1)
	}
}

// A process of yours that attn may not look into is asked for its program, and left at
// that: it is in no count, and in the way of no resume. An agy that can't be looked at,
// for that reason or as its first thread has ended, may have any conversation: none is
// resumed beside it. The latter is counted from the second look on, since one that is
// ending looks the same. All of it by the real process table.
func TestYourProcessesThatCantBeLookedAt(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root may read every process")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, program, kind string
		skipped             int
		ready               error
	}{
		{"an agent of ssh's", "ssh-agent", "private", 0, nil},
		{"an agy that keeps itself private", "agy", "private", 0, node.ErrMayBeInUse},
		{"an agy whose first thread has ended", "agy", "headless", 1, node.ErrMayBeInUse},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			w.steps(convA)
			lock := w.path(locksDir, convA+lockEnd)
			w.write(lock, "")
			bin := filepath.Join(t.TempDir(), tt.program)
			if err := os.WriteFile(bin, program, 0o700); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(bin)
			cmd.Env = []string{holdsEnv + "=" + lock, kindEnv + "=" + tt.kind}
			cmd.Stderr = t.Output()
			if _, err := cmd.StdinPipe(); err != nil {
				t.Fatal(err)
			}
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			})
			if _, err := out.Read(make([]byte, 1)); err != nil {
				t.Fatal(err)
			}

			asked := 0
			a := New(Config{
				Bin: "/opt/agy", Home: w.home, UID: os.Getuid(), lookLimit: time.Minute, observeLimit: 5 * time.Minute,
				Processes: func() ([]platform.Proc, error) {
					procs, err := platform.Processes()
					return slices.DeleteFunc(procs, func(p platform.Proc) bool { return p.PID != cmd.Process.Pid }), err
				},
				ProcExe: func(pid int) (string, error) { asked++; return platform.ProcExe(pid) },
			})
			for look := range 2 * programLooks {
				obs, err := a.Observe(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if want := min(look, tt.skipped); len(obs.Runs) != 0 || obs.Ignored != 0 || obs.Skipped != want {
					t.Errorf("look %d: %d runs, %d ignored and %d skipped; want 0, 0 and %d", look, len(obs.Runs), obs.Ignored, obs.Skipped, want)
				}
			}
			if tt.program != "agy" && asked != programLooks {
				t.Errorf("asked %d times which program it is, want %d", asked, programLooks)
			}
			if err := a.Ready(t.Context(), node.RunSpec{ID: "r-1", Harness: ID, Resume: convA}); !errors.Is(err, tt.ready) {
				t.Errorf("a resume beside it: %v, want %v", err, tt.ready)
			}
		})
	}
}
