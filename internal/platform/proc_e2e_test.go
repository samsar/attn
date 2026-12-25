//go:build e2e

package platform

import (
	"bufio"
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
)

// What the end-to-end tests build finds this process and those it began, and one
// that nothing of theirs began only once its program is said to be theirs, with the
// script that launched it and all that it began, or once it is itself, with all that
// it began. Without that word every other is left out. Once the tests are over it finds none, whoever has their pid.
func TestProcessesAreTheTestsOwn(t *testing.T) {
	was := testRun
	t.Cleanup(func() { testRun = was })
	program := filepath.Join(t.TempDir(), "agent")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("cp", self, program).CombinedOutput(); err != nil {
		t.Fatalf("copy this test: %v: %s", err, out)
	}
	child := exec.Command("/bin/sleep", "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })

	// The shell that begins the script ends, and leaves it to the system.
	begin := exec.Command("/bin/sh", "-c", `sh -c '"$0" -test.run="^TestAsAnAgent$"; exit' "$0" >"$1" 2>&1 & echo $!`, program, filepath.Join(t.TempDir(), "said"))
	begin.Env = append(os.Environ(), "ATTN_AS_AN_AGENT=1")
	begin.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	said, err := begin.Output()
	if err != nil {
		t.Fatal(err)
	}
	script, err := strconv.Atoi(strings.TrimSpace(string(said)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-begin.Process.Pid, syscall.SIGKILL) }) // its group
	var agent, itsChild int
	for began := time.Now(); itsChild == 0; time.Sleep(20 * time.Millisecond) {
		all, err := processes()
		if err != nil {
			t.Fatal(err)
		}
		if i := slices.IndexFunc(all, func(p Proc) bool { return p.PPID == script }); i >= 0 {
			agent = all[i].PID
		}
		// Go's first start of a program clones a child that is gone at once, to try
		// CLONE_PIDFD: that one runs the agent's own program.
		if i := slices.IndexFunc(all, func(p Proc) bool {
			return agent != 0 && p.PPID == agent && !slices.Contains([]string{"", programOf(agent)}, programOf(p.PID))
		}); i >= 0 {
			itsChild = all[i].PID
		}
		if time.Since(began) > 10*time.Second {
			t.Fatal("the agent has begun no child in 10 s")
		}
	}
	if p, err := ProcInfo(script); err != nil || p.PPID == os.Getpid() || p.PPID == begin.Process.Pid {
		t.Fatalf("the script wasn't left to the system: %+v, %v", p, err)
	}

	list := func() (pids []int) {
		t.Helper()
		found, err := Processes()
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range found {
			pids = append(pids, p.PID)
		}
		slices.Sort(pids)
		return pids
	}
	want := func(when string, pids ...int) {
		t.Helper()
		slices.Sort(pids)
		if got := list(); !slices.Equal(got, pids) {
			t.Errorf("%s: found %d, want %d", when, got, pids)
		}
	}
	mine := []int{os.Getpid(), child.Process.Pid}
	testRun = ""
	want("with no list of the tests' programs", mine...)
	testRun = filepath.Join(t.TempDir(), "ours")
	say := func(lines ...string) {
		t.Helper()
		if err := os.WriteFile(testRun, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	start, err := ProcStart(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	tests := fmt.Sprint(os.Getpid(), " ", start.UnixMicro())
	say(tests)
	want("before its program is said to be theirs", mine...)
	named, err := filepath.EvalSymlinks(program)
	if err != nil {
		t.Fatal(err)
	}
	say(tests, named)
	want("once it is", slices.Concat(mine, []int{script, agent, itsChild})...)
	p, err := ProcInfo(agent)
	if err != nil {
		t.Fatal(err)
	}
	say(tests, fmt.Sprint(agent, " ", p.Start.UnixMicro()))
	want("once it is itself", slices.Concat(mine, []int{agent, itsChild})...)
	say(tests, fmt.Sprint(agent, " ", p.Start.Add(-time.Minute).UnixMicro()))
	want("with one named that had its pid before", mine...)
	over := func(when string) {
		t.Helper()
		if found, err := Processes(); err == nil {
			t.Errorf("%s: found %d, want an error", when, len(found))
		}
	}
	if err := os.Remove(program); err != nil {
		t.Fatal(err)
	}
	say(tests, "")
	want("with an empty line, and a program that can't be told", mine...)
	say(fmt.Sprint(os.Getpid(), " ", start.Add(-time.Minute).UnixMicro()), named)
	over("another process has the pid of tests that are over")
	if err := os.Remove(testRun); err != nil {
		t.Fatal(err)
	}
	over("once the tests are over")
}

// What Rosetta runs is known by its argv[0], where that is a path. A copy of this
// test called rosetta stands in for it, but where Rosetta runs the tests themselves:
// there TestProcessesAreTheTestsOwn finds a program by it.
func TestTheProgramUnderRosetta(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only on Linux is a process's file Rosetta's own")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	skipEmulated(t, self)
	rosetta, program, link := filepath.Join(dir, "rosetta"), filepath.Join(dir, "agent"), filepath.Join(dir, "link")
	if out, err := exec.Command("cp", self, rosetta).CombinedOutput(); err != nil {
		t.Fatalf("copy this test: %v: %s", err, out)
	}
	if err := errors.Join(os.WriteFile(program, nil, 0o700), os.Symlink(program, link)); err != nil {
		t.Fatal(err)
	}
	for argv0, want := range map[string]string{program: program, link: program, "agent": ""} {
		cmd := &exec.Cmd{Path: rosetta, Args: []string{argv0, "-test.run=^TestArgsHelper$"}, Env: append(os.Environ(), argsHelperEnv+"=1")}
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
		// Its arguments aren't all there until its own code runs.
		if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "ready\n" {
			t.Fatalf("begun as %q, it said %q, %v; want ready", argv0, line, err)
		}
		if got := programOf(cmd.Process.Pid); got != want {
			t.Errorf("begun as %q: %q, want %q", argv0, got, want)
		}
	}
}

// TestAsAnAgent is the agent of TestProcessesAreTheTestsOwn, with a child.
func TestAsAnAgent(t *testing.T) {
	if os.Getenv("ATTN_AS_AN_AGENT") == "" {
		t.Skip("only for TestProcessesAreTheTestsOwn")
	}
	_ = exec.Command("/bin/sleep", "60").Run()
}
