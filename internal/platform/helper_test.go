//go:build darwin || linux

package platform

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"unsafe"
)

const helperReady = "ready"

// helper is a copy of this test run as a process of its own, which repeats
// what it is told until the test ends.
type helper struct {
	pid int
	in  io.Writer
	out io.Reader
}

// startHelper starts program, a copy of this test, as a helper of kind how,
// and returns once it runs.
func startHelper(t *testing.T, program, how string) helper {
	t.Helper()
	cmd := exec.Command(program, "-test.run=^TestHelperProcess$")
	cmd.Env = append(os.Environ(), "ATTN_TEST_HELPER="+how)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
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
	h := helper{pid: cmd.Process.Pid, in: stdin, out: stdout}
	h.hears(t, helperReady)
	return h
}

// answers fails unless the helper still runs.
func (h helper) answers(t *testing.T) {
	t.Helper()
	const word = "still here"
	if _, err := io.WriteString(h.in, word); err != nil {
		t.Fatalf("the helper has ended: %v", err)
	}
	h.hears(t, word)
}

func (h helper) hears(t *testing.T, want string) {
	t.Helper()
	got := make([]byte, len(want))
	if _, err := io.ReadFull(h.out, got); err != nil || string(got) != want {
		t.Fatalf("the helper said %q, %v; want %q", got, err, want)
	}
}

// helperSetup prepares a helper of each kind; a system can add its own.
var helperSetup = map[string]func() error{"wait": func() error { return nil }}

// TestHelperProcess is no test: it is the process startHelper runs.
func TestHelperProcess(t *testing.T) {
	setup, ok := helperSetup[os.Getenv("ATTN_TEST_HELPER")]
	if !ok {
		t.Skip("run by startHelper")
	}
	if err := setup(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stdout.WriteString(helperReady); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(os.Stdout, os.Stdin); err != nil {
		t.Fatal(err)
	}
}

// waitUntilEnded returns once the child pid has exited, leaving it to be
// reaped (waitid's WNOWAIT).
func waitUntilEnded(t *testing.T, pid int) {
	t.Helper()
	const byPID = 1 // P_PID
	var info [16]uint64
	for {
		_, _, errno := syscall.Syscall6(syscall.SYS_WAITID, byPID, uintptr(pid), uintptr(unsafe.Pointer(&info[0])),
			syscall.WEXITED|syscall.WNOWAIT, 0, 0)
		if errno == 0 {
			return
		}
		if errno != syscall.EINTR {
			t.Fatal(errno)
		}
	}
}

// lookWhileKilled starts child, kills it as look looks at it over and over,
// and returns once look says it has ended. look fails the test itself on any
// answer that isn't true of the whole process, and any error but
// ErrNoProcess fails it here. Once the test has failed it does nothing. The
// child is reaped last, so its pid is its own throughout.
func lookWhileKilled(t *testing.T, child *exec.Cmd, look func(pid int) error) {
	t.Helper()
	if t.Failed() {
		return
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	killed := make(chan error, 1)
	var err error
	for looks := 0; err == nil && !t.Failed(); looks++ {
		if err = look(child.Process.Pid); looks == 0 {
			go func() { killed <- child.Process.Kill() }()
		}
	}
	if err != nil && !errors.Is(err, ErrNoProcess) {
		t.Errorf("of a process being killed: %v, want ErrNoProcess", err)
	}
	if err := <-killed; err != nil {
		t.Fatal(err)
	}
	_ = child.Wait() // it was killed
}
