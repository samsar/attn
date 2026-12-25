package procutil

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/creack/pty"
)

// The fakes are this test binary re-executed with fakeModeEnv set; TestMain
// hands such a run to runFake before flags are parsed, so no scripts or
// shell are needed.
const (
	fakeModeEnv    = "ATTN_PROCUTIL_FAKE"
	fakePIDFileEnv = "ATTN_PROCUTIL_PIDFILE" // the grandchild mode writes its grandchild's pid here
)

func TestMain(m *testing.M) {
	if mode := os.Getenv(fakeModeEnv); mode != "" {
		os.Exit(runFake(mode))
	}
	os.Exit(m.Run())
}

func runFake(mode string) int {
	switch mode {
	case "terminal":
		if f, err := os.Open("/dev/tty"); err == nil {
			f.Close()
			fmt.Print("a terminal")
			return 0
		}
		fmt.Print("no terminal")
		return 0
	case "under-a-terminal":
		// Run, in a terminal, of a command asking for one, with NoTerminal and
		// without.
		self, err := os.Executable()
		if err != nil {
			return 2
		}
		for _, alone := range []bool{false, true} {
			out, err := Run(context.Background(), Cmd{Path: self, Env: []string{fakeModeEnv + "=terminal"}, Timeout: 10 * time.Second,
				MaxStdout: 1 << 10, MaxStderr: 1 << 10, NoTerminal: alone})
			if err != nil {
				return 2
			}
			fmt.Printf("%v: %s\n", alone, out)
		}
		return 0
	case "echo":
		fmt.Print("hello from the fake")
		return 0
	case "cat":
		b, err := io.ReadAll(os.Stdin)
		if err != nil {
			return 2
		}
		fmt.Printf("read %q", b)
		return 0
	case "fail":
		fmt.Fprint(os.Stdout, `{"is_error":true}`)
		fmt.Fprint(os.Stderr, "\x1b[31mboom\x1b[0m\nsecond line")
		return 3
	case "verbose":
		fmt.Fprint(os.Stderr, strings.Repeat("é", 3000)+" the why")
		return 4
	case "flood":
		chunk := bytes.Repeat([]byte("x"), 32<<10)
		for {
			if _, err := os.Stdout.Write(chunk); err != nil {
				return 1
			}
		}
	case "grandchild":
		// A helper inherits the output pipes, as a Node child process would,
		// then the fake hangs.
		self, err := os.Executable()
		if err != nil {
			return 2
		}
		helper := exec.Command(self)
		helper.Env = append(os.Environ(), fakeModeEnv+"=sleep")
		helper.Stdout, helper.Stderr = os.Stdout, os.Stderr
		if err := helper.Start(); err != nil {
			return 2
		}
		if err := os.WriteFile(os.Getenv(fakePIDFileEnv), []byte(strconv.Itoa(helper.Process.Pid)), 0o600); err != nil {
			return 2
		}
		time.Sleep(time.Minute)
		return 0
	case "leave":
		// Prints and exits 0, leaving a helper holding the output open, like
		// a command that starts its own background job.
		return leave(true, 0)
	case "leave-failing":
		// The same, exiting 1.
		return leave(true, 1)
	case "leave-quietly":
		// Exits 0, leaving a helper whose output goes elsewhere.
		return leave(false, 0)
	case "sleep":
		time.Sleep(time.Minute)
		return 0
	}
	fmt.Fprintln(os.Stderr, "unknown fake mode", mode)
	return 2
}

// leave prints, starts a sleeping helper that holds the output or not,
// records its pid, and returns code.
func leave(holdOutput bool, code int) int {
	fmt.Println("printed before it left")
	self, err := os.Executable()
	if err != nil {
		return 2
	}
	helper := exec.Command(self)
	helper.Env = append(os.Environ(), fakeModeEnv+"=sleep")
	if holdOutput {
		helper.Stdout, helper.Stderr = os.Stdout, os.Stderr
	}
	if err := helper.Start(); err != nil {
		return 2
	}
	if err := os.WriteFile(os.Getenv(fakePIDFileEnv), []byte(strconv.Itoa(helper.Process.Pid)), 0o600); err != nil {
		return 2
	}
	return code
}

func fake(t *testing.T, mode string, extraEnv ...string) Cmd {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// Under -race a Go binary sleeps a second at a clean exit to let late
	// races report; the fakes have nothing to report.
	env := append([]string{fakeModeEnv + "=" + mode, "GORACE=atexit_sleep_ms=0"}, extraEnv...)
	return Cmd{Path: bin, Env: env, Timeout: 10 * time.Second, MaxStdout: 1 << 20, MaxStderr: 64 << 10}
}

func TestRunReturnsStdout(t *testing.T) {
	out, err := Run(t.Context(), fake(t, "echo"))
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "hello from the fake" {
		t.Errorf("stdout = %q", out)
	}
}

// Without Stdin, the command reads /dev/null.
func TestRunStdin(t *testing.T) {
	c := fake(t, "cat")
	c.Stdin = []byte(`{"session_id":"s"}` + "\n")
	if out, err := Run(t.Context(), c); err != nil || string(out) != `read "{\"session_id\":\"s\"}\n"` {
		t.Errorf("with stdin: %q, %v", out, err)
	}
	if out, err := Run(t.Context(), fake(t, "cat")); err != nil || string(out) != `read ""` {
		t.Errorf("without: %q, %v", out, err)
	}
}

func TestRunExitError(t *testing.T) {
	_, err := Run(t.Context(), fake(t, "fail"))
	exitErr, ok := errors.AsType[*ExitError](err)
	if !ok {
		t.Fatalf("err = %v, want *ExitError", err)
	}
	if exitErr.Code != 3 {
		t.Errorf("code = %d, want 3", exitErr.Code)
	}
	if want := "[31mboom[0m second line"; exitErr.Stderr != want {
		t.Errorf("stderr = %q, want %q (cleaned)", exitErr.Stderr, want)
	}
	if want := `{"is_error":true}`; string(exitErr.Stdout) != want {
		t.Errorf("stdout = %q, want %q as written", exitErr.Stdout, want)
	}
}

// Joined, a command's stderr comes with its stdout, in the order it wrote them,
// under the one cap.
func TestRunJoined(t *testing.T) {
	c := fake(t, "fail")
	c.Joined = true
	_, err := Run(t.Context(), c)
	exitErr, ok := errors.AsType[*ExitError](err)
	if want := "{\"is_error\":true}\x1b[31mboom\x1b[0m\nsecond line"; !ok || string(exitErr.Stdout) != want || exitErr.Stderr != "" || exitErr.Tail != "" {
		t.Errorf("err = %#v, want stdout %q", err, want)
	}
	c = fake(t, "verbose")
	c.Joined, c.MaxStdout = true, 1<<10
	if _, err := Run(t.Context(), c); !errors.Is(err, ErrOutputTooLarge) {
		t.Errorf("past the cap: %v", err)
	}
}

// A command that says why last, after more than the head holds, keeps it
// in Tail: its last 4 KiB, cut on a rune.
func TestRunExitErrorTail(t *testing.T) {
	_, err := Run(t.Context(), fake(t, "verbose"))
	exitErr, ok := errors.AsType[*ExitError](err)
	if !ok {
		t.Fatalf("err = %v, want *ExitError", err)
	}
	if strings.Contains(exitErr.Stderr, "the why") || !strings.HasSuffix(exitErr.Tail, "é the why") || len(exitErr.Tail) > 4<<10 ||
		!utf8.ValidString(exitErr.Tail) {
		t.Errorf("head %d bytes, tail %d bytes ending %q", len(exitErr.Stderr), len(exitErr.Tail), exitErr.Tail[max(len(exitErr.Tail)-20, 0):])
	}
}

func TestRunCapsStdout(t *testing.T) {
	c := fake(t, "flood")
	c.MaxStdout = 100 << 10
	start := time.Now()
	_, err := Run(t.Context(), c)
	if !errors.Is(err, ErrOutputTooLarge) {
		t.Fatalf("err = %v, want ErrOutputTooLarge", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Run took %s: the flood wasn't killed at the cap", d)
	}
}

func TestRunMissingBinary(t *testing.T) {
	c := Cmd{Path: filepath.Join(t.TempDir(), "no-such-claude"), Timeout: time.Second}
	_, err := Run(t.Context(), c)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("err = %v, want fs.ErrNotExist", err)
	}
	c.Path = "attn-no-such-tool-on-path"
	if _, err := Run(t.Context(), c); !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("err = %v, want exec.ErrNotFound", err)
	}
}

func TestRunCancelledParent(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := Run(ctx, fake(t, "sleep"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if errors.Is(err, ErrTimeout) {
		t.Errorf("a cancelled parent is reported as a timeout: %v", err)
	}
}

// A timeout kills the whole process group, so a grandchild holding the
// pipes dies too and Run doesn't wait for it.
func TestRunTimeoutKillsTheGroup(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	c := fake(t, "grandchild", fakePIDFileEnv+"="+pidFile)
	c.Timeout = time.Second

	start := time.Now()
	_, err := Run(t.Context(), c)
	if !errors.Is(err, ErrTimeout) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want ErrTimeout and context.DeadlineExceeded", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Run took %s after a 1s timeout", d)
	}

	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("the fake never recorded its grandchild: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	waitGone(t, pid)
}

// Whatever a command leaves running in its group is killed once it ends,
// however it ended. One that exits 0 leaving its output held open returns
// its output after WaitDelay with ErrOutputLeftOpen; one that fails
// returns its exit status.
func TestRunKillsWhatTheCommandLeft(t *testing.T) {
	tests := map[string]struct {
		mode  string
		check func(out []byte, err error) bool
	}{
		"holding its output, exiting 0": {
			mode: "leave",
			check: func(out []byte, err error) bool {
				return errors.Is(err, ErrOutputLeftOpen) && string(out) == "printed before it left\n"
			},
		},
		"holding its output, exiting 1": {
			mode: "leave-failing",
			check: func(_ []byte, err error) bool {
				exitErr, ok := errors.AsType[*ExitError](err)
				return ok && exitErr.Code == 1
			},
		},
		"its output elsewhere, exiting 0": {
			mode: "leave-quietly",
			check: func(out []byte, err error) bool {
				return err == nil && string(out) == "printed before it left\n"
			},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			pidFile := filepath.Join(t.TempDir(), "helper.pid")
			c := fake(t, tt.mode, fakePIDFileEnv+"="+pidFile)
			c.WaitDelay = 100 * time.Millisecond

			start := time.Now()
			out, err := Run(t.Context(), c)
			took := time.Since(start)
			b, readErr := os.ReadFile(pidFile)
			if readErr != nil {
				t.Fatalf("the fake never recorded its helper: %v", readErr)
			}
			pid, convErr := strconv.Atoi(strings.TrimSpace(string(b)))
			if convErr != nil {
				t.Fatal(convErr)
			}
			t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

			if !tt.check(out, err) {
				t.Errorf("out %q, err %v", out, err)
			}
			if took > 5*time.Second {
				t.Errorf("Run took %s: it waited for the helper", took)
			}
			waitGone(t, pid)
		})
	}
}

// waitGone fails t unless pid is gone within 2s.
func waitGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("process %d still exists 2s on (kill: %v)", pid, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// ExitCause names an exit by its status, never the stderr that can quote
// the user's settings; an error that isn't an exit keeps its words.
func TestExitCause(t *testing.T) {
	if got := ExitCause(&ExitError{Code: 2, Stderr: "secret settings"}); got != "exit status 2" {
		t.Errorf("ExitCause = %q, want exit status 2", got)
	}
	if got := ExitCause(fmt.Errorf("claude agents --json: %w", &ExitError{Code: 2, Stderr: "secret settings"})); got != "exit status 2" {
		t.Errorf("wrapped ExitCause = %q, want exit status 2", got)
	}
	if got := ExitCause(errors.New("boom")); got != "boom" {
		t.Errorf("ExitCause = %q, want boom", got)
	}
}

// A command Run runs from a terminal keeps it as its controlling terminal,
// unless NoTerminal: in a session of its own, it has none to take over.
func TestRunWithoutATerminal(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self)
	cmd.Env = append(os.Environ(), fakeModeEnv+"=under-a-terminal")
	ptm, err := pty.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer ptm.Close()
	var out bytes.Buffer
	read := make(chan struct{})
	go func() {
		defer close(read)
		_, _ = io.Copy(&out, ptm) // ends as the command's terminal closes
	}()
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	<-read
	if got := strings.ReplaceAll(out.String(), "\r", ""); got != "false: a terminal\ntrue: no terminal\n" {
		t.Errorf("under a terminal: %q", got)
	}
}
