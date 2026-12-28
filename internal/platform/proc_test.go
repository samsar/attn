//go:build darwin || linux

package platform

import (
	"errors"
	"os"
	"os/exec"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/creack/pty"
)

func TestProcStartSelf(t *testing.T) {
	start, err := ProcStart(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if !start.Before(time.Now()) {
		t.Errorf("this process started at %s, after now", start)
	}
}

// The wall clock hasn't moved since the boot time was measured, nor inside
// a synctest bubble, whose time.Now is fake but whose process starts are
// real.
func TestClockMoved(t *testing.T) {
	if moved, err := ClockMoved(); err != nil || moved.Abs() > 10*time.Millisecond {
		t.Errorf("ClockMoved = %v, %v; want within a hundredth of a second", moved, err)
	}
	synctest.Test(t, func(t *testing.T) {
		if moved, err := ClockMoved(); err != nil || moved.Abs() > 10*time.Millisecond {
			t.Errorf("in a bubble, ClockMoved = %v, %v; want within a hundredth of a second", moved, err)
		}
	})
}

func TestProcStartChild(t *testing.T) {
	before := time.Now()
	child := exec.Command("/bin/sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	after := time.Now()
	t.Cleanup(func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	})

	start, err := ProcStart(child.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	// macOS keeps starts to the microsecond; Linux truncates to the hundredth
	// after boot and rounds the boot time to the hundredth, so up to 15ms
	// early and 5ms late.
	if start.Before(before.Add(-20*time.Millisecond)) || start.After(after.Add(10*time.Millisecond)) {
		t.Errorf("child started at %s, outside [%s, %s], less 20ms, plus 10ms", start, before, after)
	}
}

func TestProcStartGone(t *testing.T) {
	child := exec.Command("/usr/bin/true")
	if err := child.Run(); err != nil {
		t.Fatal(err)
	}
	if _, err := ProcStart(child.Process.Pid); !errors.Is(err, ErrNoProcess) {
		t.Errorf("err = %v for a reaped child, want ErrNoProcess", err)
	}
}

// A child that has ended and isn't waited for keeps its pid and its start, and
// reads as dead; one that is stopped, or runs, doesn't.
func TestProcInfoDead(t *testing.T) {
	child := exec.Command("/bin/sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	pid := child.Process.Pid
	t.Cleanup(func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	})
	was, err := ProcInfo(pid)
	if err != nil || was.Dead {
		t.Fatalf("running: %+v, %v", was, err)
	}
	if err := child.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	if p, err := ProcInfo(pid); err != nil || p.Dead {
		t.Errorf("stopped: %+v, %v; want it alive", p, err)
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	waitUntilEnded(t, pid)
	if p, err := ProcInfo(pid); err != nil || !p.Dead || p.Start.Sub(was.Start).Abs() > StartSlack {
		t.Errorf("ended, not waited for: %+v, %v; want it dead, begun at %s", p, err, was.Start)
	}
}

// ProcInfo reads parent, process group, executable name and controlling
// terminal of a child started as its group's leader on its own
// pseudo-terminal, as a terminal app starts a shell.
func TestProcInfo(t *testing.T) {
	ptm, tty, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer ptm.Close()
	defer tty.Close()
	child := exec.Command("/bin/sleep", "30")
	child.Stdin, child.Stdout, child.Stderr = tty, tty, tty
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	})
	// Under emulation (Rosetta, in an amd64 container on Apple silicon) the
	// child's name is the emulator's until sleep loads, just after exec, so
	// retry for up to 2s. A wrong name that persists fails below.
	var p Proc
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if p, err = ProcInfo(child.Process.Pid); err != nil {
			t.Fatal(err)
		}
		if p.Comm == "sleep" || time.Now().After(deadline) {
			break
		}
	}
	pid := child.Process.Pid
	if p.PID != pid || p.PPID != os.Getpid() || p.UID != os.Getuid() || p.PGID != pid || p.TPGID != pid || p.Comm != "sleep" || p.TTY != tty.Name() {
		t.Errorf("child: %+v, want pid, pgid and its terminal's foreground group %d, ppid %d, uid %d, comm sleep, tty %s",
			p, pid, os.Getpid(), os.Getuid(), tty.Name())
	}
	if self, err := ProcInfo(os.Getpid()); err != nil || self.PGID != syscall.Getpgrp() {
		t.Errorf("this process: %+v, %v; want pgid %d", self, err, syscall.Getpgrp())
	}
	start, err := ProcStart(child.Process.Pid)
	if err != nil || !start.Equal(p.Start) {
		t.Errorf("ProcStart = %s, %v; ProcInfo's start %s", start, err, p.Start)
	}

	detached := exec.Command("/bin/sleep", "30")
	detached.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := detached.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = detached.Process.Kill()
		_ = detached.Wait()
	})
	if p, err := ProcInfo(detached.Process.Pid); err != nil || p.TTY != "" || p.TPGID != 0 {
		t.Errorf("a process in a session of its own: %+v, %v", p, err)
	}
}

func TestProcInfoGone(t *testing.T) {
	child := exec.Command("/usr/bin/true")
	if err := child.Run(); err != nil {
		t.Fatal(err)
	}
	if _, err := ProcInfo(child.Process.Pid); !errors.Is(err, ErrNoProcess) {
		t.Errorf("err = %v for a reaped child, want ErrNoProcess", err)
	}
}

// Processes lists each process's parent, name and start as ProcInfo does,
// without its terminal.
func TestProcesses(t *testing.T) {
	child := exec.Command("/bin/sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	})
	procs, err := Processes()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(procs, func(p Proc) bool { return p.PID == child.Process.Pid })
	if i < 0 {
		t.Fatalf("the child isn't among %d processes", len(procs))
	}
	want, err := ProcInfo(child.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	want.TTY = ""
	if procs[i] != want {
		t.Errorf("listed %+v, ProcInfo %+v", procs[i], want)
	}
}

// ProcUsage counts CPU, including waited-for children, as the kernel's
// rusage does, which checks clock ticks convert to time correctly on any
// machine.
func TestProcUsageSelf(t *testing.T) {
	before, err := ProcUsage(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		u, err := ProcUsage(os.Getpid())
		if err != nil {
			t.Fatal(err)
		}
		if u.CPU-before.CPU > 50*time.Millisecond {
			break
		}
	}
	u, err := ProcUsage(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	own := rusageCPU(t, syscall.RUSAGE_SELF) + rusageCPU(t, syscall.RUSAGE_CHILDREN)
	if diff := (u.CPU - own).Abs(); diff > 100*time.Millisecond {
		t.Errorf("CPU %s, the kernel's rusage %s", u.CPU, own)
	}
	if u.CPU-before.CPU <= 50*time.Millisecond || u.Memory == 0 {
		t.Errorf("after spinning: %+v, before %+v", u, before)
	}
}

func rusageCPU(t *testing.T, who int) time.Duration {
	t.Helper()
	var ru syscall.Rusage
	if err := syscall.Getrusage(who, &ru); err != nil {
		t.Fatal(err)
	}
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}

func TestProcUsageGone(t *testing.T) {
	child := exec.Command("/usr/bin/true")
	if err := child.Run(); err != nil {
		t.Fatal(err)
	}
	if _, err := ProcUsage(child.Process.Pid); !errors.Is(err, ErrNoProcess) {
		t.Errorf("err = %v for a reaped child, want ErrNoProcess", err)
	}
}

func TestShareProcesses(t *testing.T) {
	orig := list
	defer func() { list = orig }()
	var calls atomic.Int32
	list = func() ([]Proc, error) {
		calls.Add(1)
		return []Proc{{PID: 10, Comm: "a"}, {PID: 20, Comm: "b"}}, nil
	}
	release := ShareProcesses()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			got, err := Processes()
			if err != nil {
				t.Errorf("Processes: %v", err)
				return
			}
			if len(got) != 2 || got[0].PID != 10 {
				t.Errorf("got %+v", got)
				return
			}
			// Mutating the returned slice must not affect other callers.
			got[0].PID = 999
		})
	}
	wg.Wait()
	release()
	if got := calls.Load(); got != 1 {
		t.Fatalf("list called %d times inside ShareProcesses, want 1", got)
	}
	// After release, a new call invokes list again.
	if _, err := Processes(); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("list called %d times after release, want 2", got)
	}
}
