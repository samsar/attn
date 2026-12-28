package daemon

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store/sqlite"
)

// build puts a new file at path as go build does, writing beside it and
// renaming over it, so path leads to a new inode while a process running
// the old one keeps it. Each build stands for a running attn, so it is
// held open until the test ends: Linux file systems reuse a freed inode
// for the next new file, which would make a later build the same file as
// a replaced one.
func build(t *testing.T, path string, content []byte) model.Executable {
	t.Helper()
	tmp := path + ".new"
	if err := os.WriteFile(tmp, content, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	held, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { held.Close() })
	exe, err := executable.At(path)
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

// buildAttn puts a new copy of this test binary at path, which runs as a
// fake daemon like the original.
func buildAttn(t *testing.T, path string) model.Executable {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return build(t, path, b)
}

func healthOfBuild(version string, exe *model.Executable, schema int64) model.Health {
	return model.Health{Status: "ok", PID: 4242, Version: version, Executable: exe, Schema: schema}
}

// A client replaces only a daemon whose path now holds the client's file,
// or an old daemon that names no file when the client is in a lasting
// place; an attn.db newer than it knows prevents either.
func TestJudge(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin", "attn")
	if err := os.MkdirAll(filepath.Dir(bin), 0o700); err != nil {
		t.Fatal(err)
	}
	older := build(t, bin, []byte("old build"))
	newer := build(t, bin, []byte("new build"))
	elsewhere := build(t, filepath.Join(dir, "go-run-attn"), []byte("new build, from another checkout"))
	gone := elsewhere
	gone.Path = filepath.Join(dir, "removed")
	unknown := model.Executable{Path: bin}
	// A go run daemon: its file is in the temporary place, or already gone.
	tmp := filepath.Join(dir, "tmp")
	if err := os.MkdirAll(filepath.Join(tmp, "go-build1"), 0o700); err != nil {
		t.Fatal(err)
	}
	goRun := build(t, filepath.Join(tmp, "go-build1", "attn"), []byte("old build, from go run"))
	goRunGone := goRun
	goRunGone.Path = filepath.Join(tmp, "go-build2", "attn")

	self := Build{Version: "v5", Exe: newer, Schema: 3, temporary: func(path string) bool { return strings.HasPrefix(path, tmp) }}
	tests := []struct {
		name      string
		client    model.Executable
		temporary bool
		daemon    model.Health
		want      verdict
	}{
		{"this build", newer, false, healthOfBuild("v5", &newer, 3), keep},
		{"an older build at its path", newer, false, healthOfBuild("v4", &older, 3), replace},
		{"an older build of the same version (a dirty tree)", newer, false, healthOfBuild("v5", &older, 3), replace},
		{"an older build, but attn.db is newer than this attn", newer, false, healthOfBuild("v4", &older, 4), newerSchema},
		{"another build's path", newer, false, healthOfBuild("v4", &elsewhere, 3), other},
		{"a path that's gone", newer, false, healthOfBuild("v4", &gone, 3), other},
		{"a client from elsewhere (go run, a board open since before)", elsewhere, false, healthOfBuild("v4", &older, 3), other},
		{"a daemon that names no file, another version", newer, false, healthOfBuild("v3", nil, 0), replace},
		{"a daemon that names no file, the same version", newer, false, healthOfBuild("v5", nil, 0), keep},
		{"a daemon that names no file, for a temporary build (go run)", elsewhere, true, healthOfBuild("v3", nil, 0), other},
		{"a temporary build, over the daemon's path", newer, true, healthOfBuild("v4", &older, 3), replace},
		{"a daemon that couldn't identify its file", newer, false, healthOfBuild("v4", &unknown, 3), other},
		{"a daemon that couldn't identify its file, the same version", newer, false, healthOfBuild("v5", &unknown, 3), keep},
		{"a client that couldn't identify its file", model.Executable{}, false, healthOfBuild("v4", &older, 3), other},
		{"a client that couldn't identify its file, to a daemon that names none", model.Executable{}, false, healthOfBuild("v3", nil, 0), other},
		{"a temporary build's daemon", newer, false, healthOfBuild("v4", &goRun, 3), replace},
		{"a temporary build's daemon, its file gone", newer, false, healthOfBuild("v4", &goRunGone, 3), replace},
		{"a temporary build's daemon, of this version", newer, false, healthOfBuild("v5", &goRun, 3), replace},
		{"a temporary build's daemon, but attn.db is newer than this attn", newer, false, healthOfBuild("v4", &goRun, 4), newerSchema},
		{"a temporary build's daemon, for another temporary build", elsewhere, true, healthOfBuild("v4", &goRun, 3), other},
	}
	for _, tt := range tests {
		b := self
		b.Exe, b.Temporary = tt.client, tt.temporary
		if got := b.judge(tt.daemon); got != tt.want {
			t.Errorf("%s: %d, want %d", tt.name, got, tt.want)
		}
	}
}

// A board is the old build once the daemon runs the file that replaced
// the board's own.
func TestOutdated(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "attn")
	board := build(t, bin, []byte("old build"))
	if Outdated(board, &board) {
		t.Error("a daemon of the board's build is newer")
	}
	upgraded := build(t, bin, []byte("new build"))
	elsewhere := build(t, filepath.Join(dir, "go-run-attn"), []byte("new build, from go run"))
	tests := []struct {
		name   string
		board  model.Executable
		daemon *model.Executable
		want   bool
	}{
		{"the build that replaced the board's", board, &upgraded, true},
		{"the board's own build", board, &board, false},
		{"another path's build", board, &elsewhere, false},
		{"a daemon that names no file", board, nil, false},
		{"a daemon that couldn't identify its file", board, &model.Executable{Path: bin}, false},
		{"a board that couldn't identify its file", model.Executable{Path: bin}, &upgraded, false},
	}
	for _, tt := range tests {
		if got := Outdated(tt.board, tt.daemon); got != tt.want {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
}

// runningBuild starts a fake daemon for h from bin, a fresh copy of this
// test binary, and returns its pid.
func runningBuild(t *testing.T, h home.Home, bin string) int {
	t.Helper()
	buildAttn(t, bin)
	stopFakes(t, h)
	if _, err := testStarterOf(t, "serve", bin).ensure(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	_, pid, err := ProbeLock(h.PIDFile())
	if err != nil || pid == 0 {
		t.Fatalf("no daemon: pid %d, %v", pid, err)
	}
	return pid
}

// gone reports whether process pid has exited, waiting up to 5s.
func gone(pid int) bool {
	deadline := time.Now().Add(5 * time.Second)
	for !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
	return true
}

// alive reports whether process pid is running.
func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func thisSchema(t *testing.T) int64 {
	t.Helper()
	v, err := sqlite.Schema()
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// The upgrade: a new build at the daemon's path replaces the daemon the
// next time a client starts, and only then; a build from elsewhere doesn't.
func TestEnsureReplacesAnOlderBuild(t *testing.T) {
	h := shortHome(t)
	bin := filepath.Join(t.TempDir(), "attn")
	before := runningBuild(t, h, bin)

	buildAttn(t, bin) // make build
	s := testStarterOf(t, "serve", bin)
	up, err := s.ensure(t.Context(), h)
	if err != nil {
		t.Fatal(err)
	}
	if up.Outcome != Replaced || up.Daemon.PID != before || up.PID == before || up.By != "" {
		t.Fatalf("upgrade = %+v, want pid %d replaced", up, before)
	}
	if !gone(before) {
		t.Errorf("the old daemon (pid %d) still runs", before)
	}
	d, err := healthOf(t.Context(), h)
	if err != nil || d.PID != up.PID || !d.Executable.SameFile(s.build.Exe) {
		t.Errorf("the daemon serving is %+v (%v), want pid %d running %+v", d, err, up.PID, s.build.Exe)
	}

	// Done once: the next command finds its own build.
	if up, err := s.ensure(t.Context(), h); err != nil || up.Outcome != Kept || up.PID != d.PID {
		t.Errorf("a second ensure: %+v, %v", up, err)
	}
	// A build from elsewhere leaves it running.
	elsewhere := filepath.Join(t.TempDir(), "attn")
	buildAttn(t, elsewhere)
	if up, err := testStarterOf(t, "serve", elsewhere).ensure(t.Context(), h); err != nil || up.Outcome != OtherBuild || up.PID != d.PID {
		t.Errorf("a build from elsewhere: %+v, %v", up, err)
	}
	if n := spawns(t, h); n != 2 {
		t.Errorf("%d daemons started, want 2", n)
	}
}

// A go run daemon is replaced by the next attn in a lasting place, and
// its successor by nothing a temporary build does.
func TestEnsureReplacesATemporaryBuildsDaemon(t *testing.T) {
	h := shortHome(t)
	goRun := filepath.Join(t.TempDir(), "go-build", "attn")
	if err := os.MkdirAll(filepath.Dir(goRun), 0o700); err != nil {
		t.Fatal(err)
	}
	before := runningBuild(t, h, goRun)

	bin := filepath.Join(t.TempDir(), "attn")
	buildAttn(t, bin)
	s := testStarterOf(t, "serve", bin)
	s.build.temporary = func(path string) bool { return path == goRun }
	up, err := s.ensure(t.Context(), h)
	if err != nil || up.Outcome != Replaced || up.Daemon.PID != before {
		t.Fatalf("upgrade = %+v, %v; want pid %d replaced", up, err, before)
	}
	if !gone(before) {
		t.Errorf("go run's daemon (pid %d) still runs", before)
	}
	// go run again, over the installed build's daemon: left running.
	buildAttn(t, goRun)
	again := testStarterOf(t, "serve", goRun)
	again.build.Temporary = true
	if up2, err := again.ensure(t.Context(), h); err != nil || up2.Outcome != OtherBuild || up2.PID != up.PID {
		t.Errorf("a temporary build after: %+v, %v", up2, err)
	}
}

// Two clients of the new build starting at once replace the daemon once,
// and both end up talking to its successor.
func TestEnsureReplacesOnceForConcurrentClients(t *testing.T) {
	h := shortHome(t)
	bin := filepath.Join(t.TempDir(), "attn")
	before := runningBuild(t, h, bin)
	buildAttn(t, bin)
	s := testStarterOf(t, "serve", bin)

	var wg sync.WaitGroup
	ups := make([]Upgrade, 4)
	errs := make([]error, len(ups))
	for i := range ups {
		wg.Go(func() { ups[i], errs[i] = s.ensure(t.Context(), h) })
	}
	wg.Wait()
	replaced := 0
	for i, up := range ups {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if up.Outcome == Replaced {
			replaced++
		}
		if up.PID == before || up.PID != ups[0].PID {
			t.Errorf("client %d talks to pid %d; the others to %d, the old daemon was %d", i, up.PID, ups[0].PID, before)
		}
	}
	if replaced != 1 {
		t.Errorf("%d clients replaced the daemon, want 1", replaced)
	}
	if n := spawns(t, h); n != 2 {
		t.Errorf("%d daemons started, want 2", n)
	}
}

// An old daemon names no file: a client of another version replaces it,
// once.
func TestEnsureReplacesADaemonThatNamesNoFile(t *testing.T) {
	h := shortHome(t)
	stopFakes(t, h)
	if _, err := testStarter(t, "old").ensure(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	_, before, err := ProbeLock(h.PIDFile())
	if err != nil {
		t.Fatal(err)
	}
	s := testStarter(t, "serve")
	up, err := s.ensure(t.Context(), h)
	if err != nil {
		t.Fatal(err)
	}
	if up.Outcome != Replaced || up.Daemon.PID != before || up.Daemon.Version != "old" || !gone(before) {
		t.Fatalf("upgrade = %+v, want the daemon that names no file (pid %d) replaced", up, before)
	}
	if up, err := s.ensure(t.Context(), h); err != nil || up.Outcome != Kept {
		t.Errorf("a second ensure: %+v, %v", up, err)
	}
}

// A temporary build (go run's) leaves an old daemon that names no file
// alone: its successor would name a file soon gone, which every later
// build would take for another's.
func TestEnsureLeavesADaemonThatNamesNoFileToATemporaryBuild(t *testing.T) {
	h := shortHome(t)
	stopFakes(t, h)
	if _, err := testStarter(t, "old").ensure(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	_, before, err := ProbeLock(h.PIDFile())
	if err != nil {
		t.Fatal(err)
	}
	s := testStarter(t, "serve")
	s.build.Temporary = true
	up, err := s.ensure(t.Context(), h)
	if err != nil || up.Outcome != OtherBuild || up.PID != before || !alive(before) {
		t.Errorf("upgrade = %+v, %v; want the daemon that names no file (pid %d) left running", up, err, before)
	}
	if n := spawns(t, h); n != 1 {
		t.Errorf("%d daemons started, want 1", n)
	}
}

// Only the daemon judged is stopped: when another holds the lock by the
// time the client would stop it, the client leaves it and says so.
func TestEnsureStopsOnlyTheDaemonItJudged(t *testing.T) {
	h := shortHome(t)
	bin := filepath.Join(t.TempDir(), "attn")
	// The daemon reports a pid that can't exist, as if another daemon took
	// the lock after this one answered.
	t.Setenv(fakePIDEnv, strconv.Itoa(1<<30))
	before := runningBuild(t, h, bin)
	buildAttn(t, bin)
	up, err := testStarterOf(t, "serve", bin).ensure(t.Context(), h)
	if err != nil {
		t.Fatal(err)
	}
	if up.Outcome != NotReplaced || up.Err == nil || !strings.Contains(up.Err.Error(), fmt.Sprintf("another daemon (pid %d) took the home", before)) {
		t.Errorf("upgrade = %+v, want it left running for pid %d", up, before)
	}
	if !alive(before) || spawns(t, h) != 1 {
		t.Errorf("the daemon was touched: alive %v, %d daemons started", alive(before), spawns(t, h))
	}
}

// Never a downgrade: a client whose file replaced the daemon's but that
// knows an older schema than attn.db's stops nothing and says why.
func TestEnsureNeverDowngrades(t *testing.T) {
	h := shortHome(t)
	bin := filepath.Join(t.TempDir(), "attn")
	t.Setenv(fakeSchemaEnv, strconv.FormatInt(thisSchema(t)+1, 10))
	before := runningBuild(t, h, bin)
	buildAttn(t, bin) // an older commit, built into the daemon's path
	s := testStarterOf(t, "serve", bin)

	up, err := s.ensure(t.Context(), h)
	if err != nil {
		t.Fatal(err)
	}
	downgrade, ok := errors.AsType[*DowngradeError](up.Err)
	if up.Outcome != NotReplaced || up.PID != before || !ok || downgrade.Schema != s.build.Schema+1 || downgrade.Knows != s.build.Schema {
		t.Errorf("upgrade = %+v, want pid %d left running for a newer attn.db", up, before)
	}
	if !alive(before) || spawns(t, h) != 1 {
		t.Errorf("the daemon was touched: alive %v, %d daemons started", alive(before), spawns(t, h))
	}
}

// Under launchd, the client stops launchd's daemon and has launchd start
// its job again, which runs the new build at the same path, never a
// daemon of its own beside launchd's. launchd notices the old daemon's
// exit a moment after it releases its lock, and the client waits for
// that, since an earlier kickstart would start nothing.
func TestEnsureReplacesThroughLaunchd(t *testing.T) {
	h := shortHome(t)
	bin := filepath.Join(t.TempDir(), "attn")
	buildAttn(t, bin)
	agent, state := fakeLaunchd(t, h)
	t.Setenv(fakeProgramEnv, bin)
	t.Setenv(lagEnv, "300ms")
	useFakes(t, "serve")
	stopFakes(t, h)
	before, err := Install(t.Context(), h, agent, spec)
	if err != nil {
		t.Fatal(err)
	}

	buildAttn(t, bin)
	s := testStarterOf(t, "serve", bin)
	s.jobs = agent
	up, err := s.ensure(t.Context(), h)
	if err != nil {
		t.Fatal(err)
	}
	launchds, running := fakeJob(state)
	if up.Outcome != Replaced || up.By == "" || up.Daemon.PID != before || !running || up.PID != launchds || !gone(before) {
		t.Fatalf("upgrade = %+v; launchd runs pid %d (%v); want pid %d replaced through launchd", up, launchds, running, before)
	}
	target := "gui/501/" + agent.Label()
	if got := calls(t, state); !slices.Equal(got[len(got)-2:], []string{"print " + target, "kickstart " + target}) {
		t.Errorf("launchctl calls %q, want print and kickstart last", got)
	}
	if n := spawns(t, h); n != 2 {
		t.Errorf("%d daemons started, want 2, both by launchd", n)
	}
}

// A launchd that never notices its daemon's exit is never kickstarted;
// the client says so once the start times out.
func TestEnsureThroughLaunchdThatNeverNotices(t *testing.T) {
	h := shortHome(t)
	bin := filepath.Join(t.TempDir(), "attn")
	buildAttn(t, bin)
	agent, state := fakeLaunchd(t, h)
	t.Setenv(fakeProgramEnv, bin)
	t.Setenv(lagEnv, "1m")
	useFakes(t, "serve")
	stopFakes(t, h)
	before, err := Install(t.Context(), h, agent, spec)
	if err != nil {
		t.Fatal(err)
	}

	buildAttn(t, bin)
	s := testStarterOf(t, "serve", bin)
	s.jobs, s.timeout = agent, 300*time.Millisecond
	_, err = s.ensure(t.Context(), h)
	if !errors.Is(err, ErrStartFailed) || !strings.Contains(err.Error(), fmt.Sprintf("launchd still names the stopped daemon (pid %d) as running", before)) {
		t.Fatalf("err = %v, want ErrStartFailed naming pid %d", err, before)
	}
	if got := calls(t, state); slices.Contains(got, "kickstart gui/501/"+agent.Label()) {
		t.Errorf("launchctl calls %q: kickstarted", got)
	}
}

// launchctl failing before anything is stopped leaves the daemon running,
// and the Upgrade says why.
func TestEnsureLeavesTheDaemonWhenLaunchctlFails(t *testing.T) {
	h := shortHome(t)
	bin := filepath.Join(t.TempDir(), "attn")
	before := runningBuild(t, h, bin)
	agent, state := fakeLaunchd(t, h)
	t.Setenv(failPrintEnv, "1")

	buildAttn(t, bin)
	s := testStarterOf(t, "serve", bin)
	s.jobs = agent
	up, err := s.ensure(t.Context(), h)
	if err != nil {
		t.Fatal(err)
	}
	if up.Outcome != NotReplaced || up.PID != before || up.Err == nil || !strings.Contains(up.Err.Error(), "ask launchd about the daemon") {
		t.Errorf("upgrade = %+v, want pid %d left running, saying launchd failed", up, before)
	}
	if !alive(before) || spawns(t, h) != 1 {
		t.Errorf("the daemon was touched: alive %v, %d daemons started", alive(before), spawns(t, h))
	}
	if got := calls(t, state); !slices.Equal(got, []string{"print gui/501/" + agent.Label()}) {
		t.Errorf("launchctl calls %q, want one print", got)
	}
}

// An old launchd daemon doesn't say which file it runs, so a kickstart
// might start the same build again: the client leaves it running and says
// how to restart it.
func TestEnsureLeavesLaunchdsDaemonThatNamesNoFile(t *testing.T) {
	h := shortHome(t)
	agent, state := fakeLaunchd(t, h)
	useFakes(t, "old")
	stopFakes(t, h)
	before, err := Install(t.Context(), h, agent, spec)
	if err != nil {
		t.Fatal(err)
	}
	s := testStarter(t, "serve")
	s.jobs = agent
	up, err := s.ensure(t.Context(), h)
	if err != nil {
		t.Fatal(err)
	}
	if up.Outcome != NotReplaced || up.By == "" || !errors.Is(up.Err, errPredates) || up.PID != before || !alive(before) {
		t.Errorf("upgrade = %+v, want launchd's pid %d left running", up, before)
	}
	if got := calls(t, state); slices.ContainsFunc(got, func(c string) bool { return c == "kickstart gui/501/"+agent.Label() }) {
		t.Errorf("launchctl calls %q: kickstarted", got)
	}
}

// Stop stops whatever daemon runs and touches nothing when none does;
// Restart stops it and starts this attn.
func TestStopAndRestart(t *testing.T) {
	h := shortHome(t)
	s := testStarter(t, "serve")
	stopFakes(t, h)
	if pid, err := Stop(t.Context(), h); err != nil || pid != 0 {
		t.Fatalf("stop with no daemon: %d, %v", pid, err)
	}
	if _, err := os.Stat(h.Path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stop made the home: %v", err)
	}

	r, err := s.restart(t.Context(), h)
	if err != nil || r.Stopped != 0 || r.Daemon.PID == 0 || !r.This {
		t.Fatalf("restart with no daemon: %+v, %v", r, err)
	}
	first := r.Daemon.PID
	r, err = s.restart(t.Context(), h)
	if err != nil || r.Stopped != first || r.Daemon.PID == first || r.By != "" || !r.This || !gone(first) {
		t.Fatalf("restart: %+v, %v; want pid %d replaced", r, err, first)
	}
	pid, err := Stop(t.Context(), h)
	if err != nil || pid != r.Daemon.PID || !gone(pid) {
		t.Fatalf("stop: %d, %v; want pid %d gone", pid, err, r.Daemon.PID)
	}
	if held, _, _ := ProbeLock(h.PIDFile()); held {
		t.Error("the lock is still held")
	}
}

// Stop signals only attn's own daemon: in a directory that isn't an attn
// home, whatever holds daemon.pid is someone else's.
func TestStopOnlyInAnAttnHome(t *testing.T) {
	h := shortHome(t)
	stopFakes(t, h)
	if _, err := testStarter(t, "serve").ensure(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	_, before, err := ProbeLock(h.PIDFile())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(h.Path, ".attn-home")); err != nil {
		t.Fatal(err)
	}
	if pid, err := Stop(t.Context(), h); !errors.Is(err, home.ErrForeignHome) || pid != 0 {
		t.Errorf("stop: %d, %v; want ErrForeignHome", pid, err)
	}
	if !alive(before) {
		t.Errorf("pid %d was stopped", before)
	}
}

// Under launchd, launchd restarts: it stops the daemon and starts the job
// again once it has noticed the old one exit.
func TestRestartThroughLaunchd(t *testing.T) {
	h := shortHome(t)
	agent, state := fakeLaunchd(t, h)
	t.Setenv(lagEnv, "300ms")
	s := testStarter(t, "serve")
	s.jobs = agent
	stopFakes(t, h)
	before, err := Install(t.Context(), h, agent, spec)
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.restart(t.Context(), h)
	launchds, running := fakeJob(state)
	if err != nil || r.Stopped != before || r.By != "launchd" || !running || r.Daemon.PID != launchds || !r.This || !gone(before) {
		t.Fatalf("restart: %+v, %v; launchd runs pid %d (%v)", r, err, launchds, running)
	}
	if n := spawns(t, h); n != 2 {
		t.Errorf("%d daemons started, want 2, both by launchd", n)
	}
}

// With the agent loaded, restart starts launchd's job whatever runs: none
// (after attn daemon stop), or a daemon started outside launchd, which
// launchd then takes back.
func TestRestartWithTheAgentLoaded(t *testing.T) {
	h := shortHome(t)
	agent, state := fakeLaunchd(t, h)
	s := testStarter(t, "serve")
	s.jobs = agent
	stopFakes(t, h)
	installed, err := Install(t.Context(), h, agent, spec)
	if err != nil {
		t.Fatal(err)
	}
	if pid, err := Stop(t.Context(), h); err != nil || pid != installed || !gone(installed) {
		t.Fatalf("stop: %d, %v; want launchd's pid %d gone", pid, err, installed)
	}

	r, err := s.restart(t.Context(), h)
	launchds, running := fakeJob(state)
	if err != nil || r.Stopped != 0 || r.By != "launchd" || !running || r.Daemon.PID != launchds || !r.This {
		t.Fatalf("restart after stop: %+v, %v; launchd runs pid %d (%v)", r, err, launchds, running)
	}

	// launchd's daemon exits 0, and a command starts one outside launchd.
	if pid, err := Stop(t.Context(), h); err != nil || pid != launchds {
		t.Fatalf("stop: %d, %v", pid, err)
	}
	t.Setenv(fakeLaunchctlEnv, "")
	if _, err := s.ensure(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	t.Setenv(fakeLaunchctlEnv, state)
	_, outside, err := ProbeLock(h.PIDFile())
	if err != nil {
		t.Fatal(err)
	}
	r, err = s.restart(t.Context(), h)
	launchds, running = fakeJob(state)
	if err != nil || r.Stopped != outside || r.By != "launchd" || !running || r.Daemon.PID != launchds || !gone(outside) {
		t.Fatalf("restart beside the agent: %+v, %v; launchd runs pid %d (%v); the daemon outside was %d", r, err, launchds, running, outside)
	}
	if n := spawns(t, h); n != 4 {
		t.Errorf("%d daemons started, want 4: one by the command, the rest by launchd", n)
	}
}

// Restart and install stop nothing when attn.db is newer than this attn
// knows, since the daemon they'd start would refuse it.
func TestRestartAndInstallNeverDowngrade(t *testing.T) {
	h := shortHome(t)
	s := testStarter(t, "serve")
	t.Setenv(fakeSchemaEnv, strconv.FormatInt(thisSchema(t)+1, 10))
	stopFakes(t, h)
	if _, err := s.ensure(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	_, before, err := ProbeLock(h.PIDFile())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.restart(t.Context(), h); !isDowngrade(err) {
		t.Errorf("restart: %v, want a DowngradeError", err)
	}
	agent, _ := fakeLaunchd(t, h)
	if _, err := Install(t.Context(), h, agent, spec); !isDowngrade(err) {
		t.Errorf("install: %v, want a DowngradeError", err)
	}
	if !alive(before) || spawns(t, h) != 1 {
		t.Errorf("the daemon was touched: alive %v, %d daemons started", alive(before), spawns(t, h))
	}
}

func isDowngrade(err error) bool {
	_, ok := errors.AsType[*DowngradeError](err)
	return ok
}
