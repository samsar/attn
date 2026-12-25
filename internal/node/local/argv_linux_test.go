package local

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/platform"
)

// firstThreadEnds has a copy of this test end its first thread and run on.
const firstThreadEnds = "ATTN_TEST_FIRST_THREAD_ENDS"

func init() {
	if os.Getenv(firstThreadEnds) == "" {
		return
	}
	go func() {
		fmt.Println("runs")
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}()
	// The first thread runs every init.
	_, _, _ = syscall.Syscall(syscall.SYS_EXIT, 0, 0, 0)
}

// A process whose first thread has ended while others run is alive, and Linux has its
// command line read as empty, without an error: what it runs isn't known, so a hangup
// leaves it alone, and it isn't taken for one started with no options.
func TestAProcessWhoseFirstThreadHasEnded(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "--shared")
	cmd.Env = []string{firstThreadEnds + "=1"}
	in, err := cmd.StdinPipe()
	if err != nil {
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
		_ = in.Close()
		_ = cmd.Wait()
	})
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil {
		t.Fatalf("it said %q, %v", line, err)
	}
	pid := cmd.Process.Pid
	for began := time.Now(); ; time.Sleep(time.Millisecond) {
		if argv, err := platform.ProcArgs(pid); err == nil && len(argv) == 0 {
			break
		} else if time.Since(began) > 10*time.Second {
			t.Fatalf("its command line reads as %q, %v; want it empty, without an error", argv, err)
		}
	}
	n := newNode(&fakeObserver{}, Options{Processes: machine{}, Log: slog.New(slog.DiscardHandler),
		Shares: func(argv []string) bool { return slices.Contains(argv, "--shared") }})
	p, err := n.procs.Info(pid)
	if err != nil || p.Dead {
		t.Fatalf("it reads as %+v, %v; want it alive", p, err)
	}
	if ends, err := n.endsWithRun(p, nil); ends || !errors.Is(err, errNoArgs) {
		t.Errorf("ended with the run: %v, %v; want it left alone, as nothing says what it is", ends, err)
	}
	r := yours(pid, p.Start)
	r.Harness = n.harnesses.All()[0].ID()
	if a := n.argsOf(r); a.read || !a.again {
		t.Errorf("its arguments: %+v, want them unread, and asked for again", a)
	}
}
