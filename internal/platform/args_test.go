//go:build darwin || linux

package platform

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// argsHelperEnv makes this test binary, re-run, act as one of the user's
// processes: it prints ready, then sleeps until killed.
const argsHelperEnv = "ATTN_PLATFORM_ARGS_HELPER"

func TestArgsHelper(t *testing.T) {
	if os.Getenv(argsHelperEnv) == "" {
		t.Skip("run by the tests below")
	}
	if _, err := fmt.Println("ready"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Minute)
}

// A child's record holds its arguments, empty ones included, and its whole
// environment in order; once it has ended there is none.
func TestProcArgsOfAChild(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"-test.run=^TestArgsHelper$", "", "a prompt with spaces", "--model=opus"}
	env := []string{argsHelperEnv + "=1", "VIRTUAL_ENV=/work/.venv", "EMPTY=", "OPTS=a=b"}
	child := exec.Command(self, args...)
	child.Env = env
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	})
	// Wait until the child's code runs: under an emulator (Rosetta running
	// amd64 Linux in Docker Desktop) the process shows the emulator's
	// arguments until it has set up the child's.
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("the child said %q, %v; want ready", line, err)
	}
	gotArgs, err := ProcArgs(child.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if want := append([]string{self}, args...); !slices.Equal(gotArgs, want) {
		t.Errorf("ProcArgs = %q, want %q", gotArgs, want)
	}
	gotEnv, err := ProcEnv(child.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(gotEnv, env) {
		t.Errorf("ProcEnv = %d variables, want %d, in order", len(gotEnv), len(env))
	}

	for name, want := range map[string]string{"OPTS": "a=b", "EMPTY": "", "OPT": ""} {
		if got, err := ProcVar(child.Process.Pid, name); err != nil || got != want {
			t.Errorf("ProcVar(%s) = %q, %v; want %q", name, got, err, want)
		}
	}

	_ = child.Process.Kill()
	_ = child.Wait()
	if _, err := ProcVar(child.Process.Pid, "OPTS"); !errors.Is(err, ErrNoProcess) {
		t.Errorf("ProcVar of an ended process: %v, want ErrNoProcess", err)
	}
	if _, err := ProcArgs(child.Process.Pid); !errors.Is(err, ErrNoProcess) {
		t.Errorf("ProcArgs of an ended process: %v, want ErrNoProcess", err)
	}
}

// A process that wrote a title over its arguments, as node does when a
// script sets process.title (Claude does), has neither arguments nor
// environment read, since the kernel no longer holds them where they were,
// but for one variable at a time. Skipped without node.
func TestProcArgsOfARetitledNode(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil || exec.Command(nodeBin, "--version").Run() != nil {
		t.Skip("no node runs here")
	}
	script := filepath.Join(t.TempDir(), "cli.js")
	// It prints its pid, since a version manager's shim may run it under
	// another, and exits when stdin closes.
	js := `process.title = "claude"; console.log(process.pid); process.stdin.on("end", () => process.exit()); process.stdin.resume();`
	if err := os.WriteFile(script, []byte(js), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	child := exec.CommandContext(ctx, nodeBin, script, "--model", "opus", "fix the flaky test")
	child.Env = append(os.Environ(), "ATTN_TITLED=a b")
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = child.Wait()
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("node said no pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatalf("node said %q, not its pid", line)
	}
	if _, err := ProcArgs(pid); !errors.Is(err, ErrArgsOverwritten) {
		t.Errorf("ProcArgs: %v, want ErrArgsOverwritten", err)
	}
	if _, err := ProcEnv(pid); !errors.Is(err, ErrNoEnv) {
		t.Errorf("ProcEnv: %v, want ErrNoEnv", err)
	}
	if got, err := ProcVar(pid, "ATTN_TITLED"); err != nil || got != "a b" {
		t.Errorf("ProcVar = %q, %v", got, err)
	}
}
