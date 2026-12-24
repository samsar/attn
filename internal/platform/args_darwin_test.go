package platform

import (
	"errors"
	"os"
	"os/exec"
	"slices"
	"testing"
)

// Another user's process (launchd, root's) is never read.
func TestProcArgsOfAnotherUser(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root's processes are this user's")
	}
	if _, err := ProcArgs(1); !errors.Is(err, ErrNotPermitted) {
		t.Errorf("ProcArgs(1): %v, want ErrNotPermitted", err)
	}
	if _, err := ProcEnv(1); !errors.Is(err, ErrNotPermitted) {
		t.Errorf("ProcEnv(1): %v, want ErrNotPermitted", err)
	}
}

// The kernel hides Apple programs' environments, which read as missing,
// not empty; their arguments still read.
func TestProcEnvOfApplesProgram(t *testing.T) {
	child := exec.Command("/bin/sleep", "60")
	child.Env = []string{"VIRTUAL_ENV=/work/.venv"}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	})
	if argv, err := ProcArgs(child.Process.Pid); err != nil || !slices.Equal(argv, []string{"/bin/sleep", "60"}) {
		t.Errorf("ProcArgs = %q, %v", argv, err)
	}
	if _, err := ProcEnv(child.Process.Pid); !errors.Is(err, ErrNoEnv) {
		t.Errorf("ProcEnv: %v, want ErrNoEnv", err)
	}
	if got, err := ProcVar(child.Process.Pid, "VIRTUAL_ENV"); !errors.Is(err, ErrNoEnv) || got != "" {
		t.Errorf("ProcVar = %q, %v, want ErrNoEnv", got, err)
	}
}
