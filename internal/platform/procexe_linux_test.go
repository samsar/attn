package platform

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// A process that keeps its /proc from its own user, as a setuid program's is
// kept, reads as another user's. This runs where init is this user's too, as
// it is in the tests' container.
func TestProcExeOfAPrivateProcess(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root may read every process")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h := startHelper(t, self, "private")
	path, err := ProcExe(h.pid)
	wantOnly(t, path, err, ErrNotPermitted)
	h.answers(t)
}

// Half read as it was running another program, a process has the path of one
// and the file of the other. It is read again.
func TestExeFromAReadingOfTwoPrograms(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	skipEmulated(t, self)
	runs, err := readExe(startHelper(t, self, "wait").pid)
	if err != nil {
		t.Fatal(err)
	}
	pid := startHelper(t, self, "wait").pid
	for _, before := range []exe{{path: "/bin/sh", file: runs.file}, {path: "/no/such/program", file: runs.file}} {
		if path, err := exeFrom(pid, before); err != nil || path != self {
			t.Errorf("from %s: %q, %v; want %q", before.path, path, err, self)
		}
	}
	other, err := os.Stat("/bin/sh")
	if err != nil {
		t.Fatal(err)
	}
	if path, err := exeFrom(pid, exe{path: self, file: other}); err != nil || path != self {
		t.Errorf("from another file: %q, %v; want %q", path, err, self)
	}
}

// A process that ends once its deleted program was read is gone.
func TestExeFromAProcessEndedMidway(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	skipEmulated(t, self)
	program, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	agent := filepath.Join(t.TempDir(), "agent")
	if err := os.WriteFile(agent, program, 0o700); err != nil {
		t.Fatal(err)
	}
	h := startHelper(t, agent, "wait")
	if err := os.Remove(agent); err != nil {
		t.Fatal(err)
	}
	runs, err := readExe(h.pid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := exeFrom(h.pid, runs); !errors.Is(err, ErrExeGone) {
		t.Fatalf("while it runs: %v, want ErrExeGone", err)
	}
	if err := unix.Kill(h.pid, unix.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitUntilEnded(t, h.pid)
	path, err := exeFrom(h.pid, runs)
	wantOnly(t, path, err, ErrNoProcess)
}
