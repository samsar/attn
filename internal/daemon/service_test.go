package daemon

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/launchd"
)

// The service tests also run this test binary as a fake launchctl: with
// fakeLaunchctlEnv naming a state directory, it answers launchctl's verbs
// for one agent and starts the fake daemon on bootstrap and kickstart
// (fakeProgramEnv's file, or this binary). Like launchd, it tracks only the
// daemon it started. lagEnv delays its noticing that daemon's exit, as
// launchd lags a moment behind the lock's release. It never touches the
// real launchd.
const (
	fakeLaunchctlEnv = "ATTN_FAKE_LAUNCHCTL"
	noGUIEnv         = "ATTN_FAKE_LAUNCHCTL_NO_GUI"
	// failPrintEnv makes print fail with an answer attn doesn't recognize.
	failPrintEnv = "ATTN_FAKE_LAUNCHCTL_FAIL_PRINT"
	// failBootEnv makes bootstrap load nothing.
	failBootEnv    = "ATTN_FAKE_LAUNCHCTL_FAIL_BOOTSTRAP"
	fakeProgramEnv = "ATTN_FAKE_LAUNCHD_PROGRAM"
	lagEnv         = "ATTN_FAKE_LAUNCHD_LAG"
)

func runFakeLaunchctl(dir string) int {
	args := os.Args[1:]
	if err := appendLine(filepath.Join(dir, "calls"), strings.Join(args, " ")); err != nil {
		fmt.Fprintln(os.Stderr, "fake launchctl:", err)
		return 1
	}
	loaded := filepath.Join(dir, "loaded")
	switch args[0] {
	case "print":
		switch {
		case os.Getenv(noGUIEnv) != "":
			return 112
		case os.Getenv(failPrintEnv) != "":
			fmt.Fprintln(os.Stderr, "Unrecognized target specifier.")
			return 1
		}
		if _, err := os.Stat(loaded); err != nil {
			return 113
		}
		fmt.Printf("%s = {\n\tactive count = 1\n", args[1])
		if pid, ok := launchdSees(dir); ok {
			fmt.Printf("\tpid = %d\n\tstate = running\n", pid)
		} else {
			fmt.Print("\tstate = not running\n")
		}
		fmt.Print("\tenvironment = {\n\t\tpid = 1\n\t}\n}\n")
	case "bootstrap":
		if os.Getenv(failBootEnv) != "" {
			fmt.Fprintln(os.Stderr, "Bootstrap failed: 5: Input/output error")
			return 5
		}
		if err := os.WriteFile(loaded, nil, 0o600); err != nil {
			return 1
		}
		return startFakeJob(dir)
	case "kickstart":
		if _, err := os.Stat(loaded); err != nil {
			return 113
		}
		if _, running := launchdSees(dir); running {
			return 0
		}
		return startFakeJob(dir)
	case "bootout":
		if err := os.Remove(loaded); err != nil {
			return 3
		}
		if pid, ok := fakeJob(dir); ok {
			_ = syscall.Kill(pid, syscall.SIGTERM) // launchd stops its job
		}
	}
	return 0
}

// launchdSees returns the daemon the fake launchd runs, as it sees it: with
// lagEnv set, an exited one still counts as running until that long after
// it was first found gone.
func launchdSees(dir string) (int, bool) {
	pid, running := fakeJob(dir)
	lag, err := time.ParseDuration(os.Getenv(lagEnv))
	if running || pid == 0 || err != nil {
		return pid, running
	}
	exited := filepath.Join(dir, "exited")
	info, err := os.Stat(exited)
	if errors.Is(err, fs.ErrNotExist) {
		return pid, os.WriteFile(exited, nil, 0o600) == nil
	}
	return pid, err == nil && time.Since(info.ModTime()) < lag
}

// startFakeJob starts the daemon as launchd would, recording its pid in
// dir.
func startFakeJob(dir string) int {
	program := os.Getenv(fakeProgramEnv)
	if program == "" {
		self, err := os.Executable()
		if err != nil {
			return 1
		}
		program = self
	}
	cmd := exec.Command(program, "daemon")
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, fakeLaunchctlEnv+"=") })
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "fake launchctl:", err)
		return 1
	}
	if err := os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(cmd.Process.Pid)), 0o600); err != nil {
		return 1
	}
	if err := os.Remove(filepath.Join(dir, "exited")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return 1
	}
	return 0
}

// fakeJob returns the daemon the fake launchctl started, while it runs.
func fakeJob(dir string) (int, bool) {
	b, err := os.ReadFile(filepath.Join(dir, "pid"))
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(string(b))
	return pid, err == nil && syscall.Kill(pid, 0) == nil
}

// fakeLaunchd is a launchd agent for h using the fake launchctl, with its
// state and plist in temporary directories.
func fakeLaunchd(t *testing.T, h home.Home) (*launchd.Agent, string) {
	t.Helper()
	state := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(fakeLaunchctlEnv, state)
	t.Setenv("ATTN_HOME", h.Path)
	agent, err := launchd.New(h.Path, "/Users/test/.attn", launchd.Options{Launchctl: exe, AgentsDir: t.TempDir(), UID: 501})
	if err != nil {
		t.Fatal(err)
	}
	return agent, state
}

func calls(t *testing.T, state string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(state, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

var spec = launchd.Spec{Program: "/opt/test/attn", Home: "/tmp/h", Log: "/tmp/h/logs/daemon.log", Dirs: []string{"/opt/test"}}

// Install hands the daemon to launchd: the one running outside it stops,
// and launchd's starts and answers. Uninstall stops it again.
func TestInstallHandsTheDaemonToLaunchd(t *testing.T) {
	h := shortHome(t)
	s := testStarter(t, "serve")
	stopFakes(t, h)
	if _, err := s.ensure(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	_, before, err := ProbeLock(h.PIDFile())
	if err != nil {
		t.Fatal(err)
	}
	agent, state := fakeLaunchd(t, h)

	pid, err := Install(t.Context(), h, agent, spec)
	if err != nil {
		t.Fatal(err)
	}
	if pid == 0 || pid == before {
		t.Errorf("launchd's daemon is pid %d; the one running before was %d", pid, before)
	}
	if err := syscall.Kill(before, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("the daemon running outside launchd is still alive: %v", err)
	}
	if _, err := os.Stat(agent.Path()); err != nil {
		t.Errorf("no plist: %v", err)
	}
	target := "gui/501/" + agent.Label()
	if want := []string{"print " + target, "print " + target, "enable " + target, "bootstrap gui/501 " + agent.Path()}; !slices.Equal(calls(t, state), want) {
		t.Errorf("launchctl calls %q, want %q", calls(t, state), want)
	}

	removed, err := Uninstall(t.Context(), h, agent)
	if err != nil || !removed {
		t.Fatalf("uninstall: %v, %v", removed, err)
	}
	if held, _, _ := ProbeLock(h.PIDFile()); held {
		t.Error("launchd's daemon still holds the lock after the uninstall")
	}
	if _, err := os.Stat(agent.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the plist is still there: %v", err)
	}
}

// An agent that can't be loaded leaves the home with a daemon as before, which
// an open board needs.
func TestInstallFailsWithADaemonLeft(t *testing.T) {
	h := shortHome(t)
	s := testStarter(t, "serve")
	stopFakes(t, h)
	if _, err := s.ensure(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	_, before, err := ProbeLock(h.PIDFile())
	if err != nil {
		t.Fatal(err)
	}
	agent, _ := fakeLaunchd(t, h)
	t.Setenv(failBootEnv, "1")
	_, failed := Install(t.Context(), h, agent, spec)
	if failed == nil {
		t.Fatal("no error")
	}
	if held, pid, err := ProbeLock(h.PIDFile()); err != nil || !held || pid == before {
		t.Errorf("a daemon runs: %v, pid %d (was %d), %v; install: %v", held, pid, before, err, failed)
	}
}

// Without a GUI session there's nowhere to load the agent: Install says
// so before stopping anything.
func TestInstallWithoutAGUISession(t *testing.T) {
	h := shortHome(t)
	s := testStarter(t, "serve")
	stopFakes(t, h)
	if _, err := s.ensure(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	_, before, err := ProbeLock(h.PIDFile())
	if err != nil {
		t.Fatal(err)
	}
	agent, _ := fakeLaunchd(t, h)
	t.Setenv(noGUIEnv, "1")
	if _, err := Install(t.Context(), h, agent, spec); !errors.Is(err, launchd.ErrNoGUISession) {
		t.Fatalf("err = %v, want ErrNoGUISession", err)
	}
	if held, pid, _ := ProbeLock(h.PIDFile()); !held || pid != before {
		t.Errorf("the running daemon was touched: held %v, pid %d (was %d)", held, pid, before)
	}
}

// A loaded agent whose daemon exited 0 runs none, and a command started
// one outside launchd. Uninstall boots the agent out and leaves that
// daemon alone without waiting for it.
func TestUninstallLeavesADaemonBesideALoadedAgentAlone(t *testing.T) {
	h := shortHome(t)
	s := testStarter(t, "serve")
	stopFakes(t, h)
	agent, state := fakeLaunchd(t, h)
	launchds, err := Install(t.Context(), h, agent, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(launchds, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := waitReleased(t.Context(), h, launchds); err != nil {
		t.Fatal(err)
	}
	// The daemon a command starts isn't the fake launchctl.
	t.Setenv(fakeLaunchctlEnv, "")
	if _, err := s.ensure(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	t.Setenv(fakeLaunchctlEnv, state)
	_, outside, err := ProbeLock(h.PIDFile())
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := contextWithTimeout(t, 5*time.Second)
	defer cancel()
	removed, err := Uninstall(ctx, h, agent)
	if err != nil || !removed {
		t.Fatalf("uninstall: %v, %v", removed, err)
	}
	if held, pid, _ := ProbeLock(h.PIDFile()); !held || pid != outside {
		t.Errorf("the daemon outside launchd was touched: held %v, pid %d (was %d)", held, pid, outside)
	}
}

// You deleted the home before uninstalling: its agent still goes.
func TestUninstallWithoutAHome(t *testing.T) {
	h := home.Home{Path: filepath.Join(t.TempDir(), "gone")}
	agent, _ := fakeLaunchd(t, h)
	if err := os.WriteFile(agent.Path(), []byte("<plist/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if removed, err := Uninstall(t.Context(), h, agent); err != nil || !removed {
		t.Errorf("uninstall: %v, %v", removed, err)
	}
	if _, err := os.Stat(h.Path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("it made the home again: %v", err)
	}
}

// An unloaded agent leaves a daemon running outside launchd alone:
// uninstall removes the plist and returns at once.
func TestUninstallLeavesAnotherDaemonAlone(t *testing.T) {
	h := shortHome(t)
	s := testStarter(t, "serve")
	stopFakes(t, h)
	if _, err := s.ensure(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	_, before, err := ProbeLock(h.PIDFile())
	if err != nil {
		t.Fatal(err)
	}
	agent, _ := fakeLaunchd(t, h)
	if err := os.MkdirAll(filepath.Dir(agent.Path()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agent.Path(), []byte("<plist/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	removed, err := Uninstall(t.Context(), h, agent)
	if err != nil || !removed {
		t.Fatalf("uninstall: %v, %v", removed, err)
	}
	if held, pid, _ := ProbeLock(h.PIDFile()); !held || pid != before {
		t.Errorf("the daemon outside launchd was touched: held %v, pid %d (was %d)", held, pid, before)
	}
}
