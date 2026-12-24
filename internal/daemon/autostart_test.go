package daemon

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
)

// testStarter starts this test binary as a fake daemon in mode, for a
// client of the fake's own build.
func testStarter(t *testing.T, mode string) starter {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return testStarterOf(t, mode, exe)
}

// testStarterOf starts exe, a copy of this test binary, as a fake daemon
// in mode, for a client of exe's build as it is now. Each copy lives in a
// temporary directory, which the client treats as an installed attn's
// place, its own and the daemon's, unless a test says otherwise
// (Build.Temporary, Build.temporary).
func testStarterOf(t *testing.T, mode, exe string) starter {
	t.Helper()
	useFakes(t, mode)
	b, err := buildOf(exe)
	if err != nil {
		t.Fatal(err)
	}
	b.Version, b.Temporary, b.temporary = fakeVersion, false, func(string) bool { return false }
	return starter{exe: exe, build: b, timeout: 5 * time.Second, log: slog.New(slog.DiscardHandler)}
}

// useFakes makes this test binary run as a fake daemon in mode wherever
// attn would be started.
func useFakes(t *testing.T, mode string) {
	t.Helper()
	t.Setenv(fakeDaemonEnv, mode)
	// Under -race a Go binary sleeps a second at a clean exit to let late
	// races report; the fakes have nothing to report.
	t.Setenv("GORACE", "atexit_sleep_ms=0")
}

// stopFakes stops the fake daemon holding h's lock when the test ends.
func stopFakes(t *testing.T, h home.Home) {
	t.Cleanup(func() {
		held, pid, err := ProbeLock(h.PIDFile())
		if err != nil || !held || pid == 0 {
			return
		}
		if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
			t.Errorf("stop fake daemon %d: %v", pid, err)
			return
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if held, _, _ := ProbeLock(h.PIDFile()); !held {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Errorf("fake daemon %d still holds the lock", pid)
	})
}

func spawns(t *testing.T, h home.Home) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(h.Path, spawnLog))
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), "\n")
}

func TestEnsureRunningColdHome(t *testing.T) {
	h := shortHome(t)
	s := testStarter(t, "serve")
	stopFakes(t, h)
	if _, err := s.ensure(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	if n := spawns(t, h); n != 1 {
		t.Errorf("%d spawns, want 1", n)
	}
	// Already running: no spawn.
	if _, err := s.ensure(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	if n := spawns(t, h); n != 1 {
		t.Errorf("%d spawns after a second ensure, want still 1", n)
	}
}

func TestEnsureRunningConcurrent(t *testing.T) {
	h := shortHome(t)
	s := testStarter(t, "serve")
	stopFakes(t, h)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Go(func() { _, errs[i] = s.ensure(t.Context(), h) })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := spawns(t, h); n != 1 {
		t.Errorf("two concurrent ensures spawned %d daemons, want 1", n)
	}
}

func TestEnsureRunningStartFailure(t *testing.T) {
	h := shortHome(t)
	s := testStarter(t, "fail")
	_, err := s.ensure(t.Context(), h)
	if !errors.Is(err, ErrStartFailed) {
		t.Fatalf("err = %v, want ErrStartFailed", err)
	}
	if !strings.Contains(err.Error(), "boom, the config is broken") || !strings.Contains(err.Error(), "exit status 1") {
		t.Errorf("err = %v, want the exit status and the daemon's last log line", err)
	}
}

// A daemon that refuses to start exits 0 so launchd leaves it down; the
// client tells this from losing the lock by the lock being free, and
// reports it at once rather than at the timeout.
func TestEnsureRunningRefusal(t *testing.T) {
	h := shortHome(t)
	s := testStarter(t, "refuse")
	start := time.Now()
	_, err := s.ensure(t.Context(), h)
	if !errors.Is(err, ErrStartFailed) || !strings.Contains(err.Error(), "it refused to start") || !strings.Contains(err.Error(), "attn.db is from a newer attn") {
		t.Fatalf("err = %v, want ErrStartFailed quoting the refusal", err)
	}
	if waited := time.Since(start); waited >= s.timeout {
		t.Errorf("waited %s, the whole timeout", waited)
	}
}

// The daemon gets the client's environment without Claude's session
// variables, plus the home it must serve.
func TestEnsureRunningScrubsTheEnvironment(t *testing.T) {
	h := shortHome(t)
	s := testStarter(t, "serve")
	t.Setenv("CLAUDECODE", "1")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "00000000-0000-4000-8000-000000000001")
	t.Setenv("CLAUDE_CODE_MESSAGING_TOKEN", "secret")
	t.Setenv("CLAUDE_CONFIG_DIR", "/Users/test/.claude-work")
	t.Setenv("ATTN_HOME", "/somewhere/else")
	stopFakes(t, h)
	if _, err := s.ensure(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(h.Path, envDump))
	if err != nil {
		t.Fatal(err)
	}
	env := strings.Split(string(b), "\n")
	for _, kv := range env {
		if strings.HasPrefix(kv, "CLAUDECODE=") || strings.HasPrefix(kv, "CLAUDE_CODE_") {
			t.Errorf("the daemon inherited %s", kv)
		}
	}
	if !slices.Contains(env, "CLAUDE_CONFIG_DIR=/Users/test/.claude-work") || !slices.Contains(env, "ATTN_HOME="+h.Path) || slices.Contains(env, "ATTN_HOME=/somewhere/else") {
		t.Errorf("env = %q", env)
	}
}

func TestSpawnEnv(t *testing.T) {
	got := spawnEnv([]string{"PATH=/bin", "ATTN_HOME=/old", "CLAUDE_PID=1", "CLAUDE_CODE_X=y", "OPENCODE_SESSION_ID=ses_1", "OSC7577_TOKEN=dummy-token-replace-me", "HOME=/Users/test"}, "/new")
	if want := []string{"PATH=/bin", "HOME=/Users/test", "ATTN_HOME=/new"}; !slices.Equal(got, want) {
		t.Errorf("spawnEnv = %q, want %q", got, want)
	}
}

// A harness attn has an adapter for has its environment read by all that
// starts a daemon or a node: a node takes the variables that say where it
// keeps its things, and neither keeps those of one of its sessions.
func TestAThirdHarnesssEnvironment(t *testing.T) {
	kinds := adapter.Kinds
	t.Cleanup(func() { adapter.Kinds = kinds })
	adapter.Kinds = append(slices.Clip(kinds), harness.Kind{ID: "third", Env: harness.Env{
		Places:  []string{"THIRD_HOME", "XDG_CONFIG_HOME"},
		Session: func(name string) bool { return name == "THIRD_THREAD_ID" },
	}})
	env := []string{"PATH=/bin", "THIRD_HOME=/third", "THIRD_THREAD_ID=1", "XDG_CONFIG_HOME=/x", "CLAUDECODE=1", "HOME=/Users/test"}
	if got, want := pick(env, nodeVars()), []string{"PATH=/bin", "XDG_CONFIG_HOME=/x", "THIRD_HOME=/third"}; !slices.Equal(got, want) {
		t.Errorf("a node takes %q, want %q", got, want)
	}
	if got, want := spawnEnv(env, "/h"), []string{"PATH=/bin", "THIRD_HOME=/third", "XDG_CONFIG_HOME=/x", "HOME=/Users/test", "ATTN_HOME=/h"}; !slices.Equal(got, want) {
		t.Errorf("a daemon starts in %q, want %q", got, want)
	}
	if got, want := HostEnv(env), []string{"PATH=/bin", "THIRD_HOME=/third", "XDG_CONFIG_HOME=/x", "HOME=/Users/test"}; !slices.Equal(got, want) {
		t.Errorf("a host is reached in %q, want %q", got, want)
	}
}

func TestRotateLogAndTail(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "daemon.log")
	if err := rotateLog(path); err != nil {
		t.Fatalf("no log yet: %v", err)
	}
	lines := make([]string, 0, 30)
	for i := range 30 {
		lines = append(lines, strings.Repeat("x", 10)+" line "+string(rune('a'+i%26)))
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tail, err := logTail(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Split(tail, "\n"); !slices.Equal(got, lines[10:]) {
		t.Errorf("tail = %q, want the last 20 lines", got)
	}
	if err := rotateLog(path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".1"); err == nil {
		t.Error("a small log was rotated")
	}

	if err := os.Truncate(path, maxLogBytes+1); err != nil {
		t.Fatal(err)
	}
	if err := rotateLog(path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".1"); err != nil {
		t.Errorf("a big log wasn't rotated: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the rotated log is still at %s", path)
	}
}

// A daemon holding the lock is waited for, never raced: another would
// only lose the lock and log so.
func TestEnsureRunningWaitsForTheLockHolder(t *testing.T) {
	h := shortHome(t)
	s := testStarter(t, "serve")
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	lock, err := acquireLock(h.PIDFile(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()

	// It answers only from the third probe on: the first two, before ensure
	// finds the lock held, fail as against a daemon still starting.
	ln, err := listen(t.Context(), h.Socket())
	if err != nil {
		t.Fatal(err)
	}
	var probes atomic.Int32
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if probes.Add(1) <= 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"status":"ok","pid":%d,"home":%q,"version":"fake","started_at":"2026-10-02T12:00:00Z"}`, os.Getpid(), h.Path)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	if _, err := s.ensure(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	if n := spawns(t, h); n != 0 {
		t.Errorf("%d spawns while a daemon held the lock, want 0", n)
	}
	if n := probes.Load(); n < 3 {
		t.Errorf("%d probes: ensure didn't wait for the holder", n)
	}
}

// One that holds the lock and never answers is reported as attn status
// reports it.
func TestEnsureRunningReportsASilentLockHolder(t *testing.T) {
	h := shortHome(t)
	s := testStarter(t, "serve")
	s.timeout = 300 * time.Millisecond
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	lock, err := acquireLock(h.PIDFile(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()

	_, err = s.ensure(t.Context(), h)
	silent, ok := errors.AsType[*NotAnsweringError](err)
	if !ok || silent.PID != os.Getpid() {
		t.Fatalf("err = %v, want a NotAnsweringError for this process", err)
	}
	want := fmt.Sprintf("attn daemon: pid %d holds the lock but is not answering; see %s", os.Getpid(), h.DaemonLog())
	if err.Error() != want {
		t.Errorf("err = %q, want %q", err, want)
	}
	if n := spawns(t, h); n != 0 {
		t.Errorf("%d spawns, want 0", n)
	}
}
