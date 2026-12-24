package daemon

import (
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/adapter/adaptertest"
	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/hostinstall"
	"github.com/samsar/attn/internal/node/wire"
)

// hostHome is a home attn put on a host, with builds in it, and the
// process table and signals its install sees.
type hostHome struct {
	h      home.Home
	builds map[string]string // build name to its hash
	mu     sync.Mutex
	procs  map[int]string
	sent   []string // "pid SIG"
	// stubborn pids ignore SIGTERM; lock is the node lock the test holds
	// for the node running, released as it is killed.
	stubborn map[int]bool
	lock     *Lock
}

func newHostHome(t *testing.T) *hostHome {
	t.Helper()
	h := home.Home{Path: filepath.Join(t.TempDir(), ".attn")}
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	return &hostHome{h: h, builds: map[string]string{}, procs: map[int]string{}, stubborn: map[int]bool{}}
}

// build places a build whose contents are body, returning its name.
func (x *hostHome) build(t *testing.T, body string) string {
	t.Helper()
	if err := os.MkdirAll(x.h.BuildsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(x.h.BuildsDir(), ".tmp")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "attn")
	writeFile(t, path, body)
	hash, err := wire.HashFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir, filepath.Join(x.h.BuildsDir(), hash[:16])); err != nil {
		t.Fatal(err)
	}
	x.builds[hash[:16]] = hash
	return hash[:16]
}

func (x *hostHome) path(name string) string {
	resolved, err := filepath.EvalSymlinks(x.h.BuildsDir())
	if err != nil {
		panic(err)
	}
	return filepath.Join(resolved, name, "attn")
}

// options installs build name, as attn c-0123456789ab, on Linux, with sd
// as the user's manager.
func (x *hostHome) options(name string, sd *systemd) NodeInstallOptions {
	return NodeInstallOptions{
		Home: x.h, Executable: x.path(name), Build: x.builds[name], Attn: "c-0123456789ab",
		goos: "linux", systemd: sd, stopWait: 50 * time.Millisecond,
		procs: func() map[int][]string {
			x.mu.Lock()
			defer x.mu.Unlock()
			out := map[int][]string{}
			for pid, exe := range x.procs {
				out[pid] = []string{"/run/rosetta/rosetta", exe}
			}
			return out
		},
		kill: func(pid int, sig syscall.Signal) error {
			x.mu.Lock()
			defer x.mu.Unlock()
			if _, ok := x.procs[pid]; !ok {
				return syscall.ESRCH
			}
			if sig != 0 {
				x.sent = append(x.sent, strings.Fields(sig.String())[0])
			}
			if sig == syscall.SIGKILL || (sig == syscall.SIGTERM && !x.stubborn[pid]) {
				delete(x.procs, pid)
				if x.lock != nil {
					_ = x.lock.Release() // the node is gone
					x.lock = nil
				}
			}
			return nil
		},
		now: func() time.Time { return time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC) },
	}
}

// runNode has the test hold the home's node lock, as a node running exe,
// until it is killed.
func (x *hostHome) runNode(t *testing.T, exe string) int {
	t.Helper()
	lock, err := takeLock(x.h.NodePIDFile(), time.Second, ErrNodeRunning)
	if err != nil {
		t.Fatal(err)
	}
	pid := os.Getpid()
	x.mu.Lock()
	x.procs[pid], x.lock = exe, lock
	x.mu.Unlock()
	t.Cleanup(func() {
		x.mu.Lock()
		defer x.mu.Unlock()
		if x.lock != nil {
			_ = x.lock.Release() // the test's end
		}
	})
	return pid
}

func (x *hostHome) record(t *testing.T) hostinstall.Record {
	t.Helper()
	r := readRecord(x.h)
	if r == nil {
		t.Fatal("no install.json")
	}
	return *r
}

// An install makes its build current by a symlink renamed into place,
// records itself, and answers how the node will be kept. The next stops the
// node of the build before, detached, only as one of the home's builds, and
// keeps that build; the next prunes builds other than the current and the
// one before unless a process runs them, and push folders an hour old. Run
// again, it changes nothing.
func TestNodeInstall(t *testing.T) {
	x := newHostHome(t)
	first := x.build(t, "one")
	f := &fakeSystemd{}
	sd := f.systemd(t, false, false)
	in, err := InstallNode(t.Context(), x.options(first, sd))
	if err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(x.h.Bin()); err != nil || target != "../builds/"+first+"/attn" {
		t.Errorf("bin/attn -> %q, %v", target, err)
	}
	if in.Kept != (model.HostKept{By: model.KeptDetached}) || in.Linger != hostinstall.LingerOff ||
		!slices.Equal(in.Changed, []string{"made " + first + " current"}) {
		t.Errorf("answered %+v", in)
	}
	if r := x.record(t); r.Build != x.builds[first] || r.By != "c-0123456789ab" || r.Linger != hostinstall.LingerOff || r.Previous != "" ||
		fileMode(t, x.h.NodeInstallFile()) != 0o600 {
		t.Errorf("install.json %+v", r)
	}
	if entries, _ := os.ReadDir(filepath.Dir(x.h.Bin())); len(entries) != 1 {
		t.Errorf("bin/ holds %v", entries)
	}

	pid := x.runNode(t, x.path(first))
	second := x.build(t, "two")
	in, err = InstallNode(t.Context(), x.options(second, sd))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(x.sent, []string{"terminated"}) || !slices.Contains(in.Changed, "stopped the node (pid "+strconv.Itoa(pid)+")") {
		t.Errorf("the node of the build before: sent %q, %+v", x.sent, in)
	}
	if r := x.record(t); r.Previous != first {
		t.Errorf("install.json %+v", r)
	}

	stale := filepath.Join(x.h.BuildsDir(), ".push-cut")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Date(2026, 11, 17, 8, 0, 0, 0, time.UTC)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	running, third := x.build(t, "running"), x.build(t, "three")
	x.mu.Lock()
	x.procs[4242] = x.path(running)
	x.mu.Unlock()
	if in, err = InstallNode(t.Context(), x.options(third, sd)); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(x.h.BuildsDir())
	left := make([]string, 0, len(entries))
	for _, e := range entries {
		left = append(left, e.Name())
	}
	slices.Sort(left)
	want := []string{second, third, running}
	slices.Sort(want)
	if !slices.Equal(left, want) || !slices.Contains(in.Changed, "pruned "+first) || !slices.Contains(in.Changed, "removed .push-cut, a push cut off") {
		t.Errorf("builds left %q, want %q; %+v", left, want, in)
	}

	x.runNode(t, x.path(third))
	before := x.record(t)
	if in, err = InstallNode(t.Context(), x.options(third, sd)); err != nil || len(in.Changed) != 0 {
		t.Errorf("run again: %+v, %v", in, err)
	}
	if r := x.record(t); !reflect.DeepEqual(r, before) {
		t.Errorf("install.json rewritten: %+v, was %+v", r, before)
	}
}

// A node the home's builds don't run is left, its pid said; one that
// ignores SIGTERM is killed after the wait; under systemd, the unit is
// stopped, and the node is said to be kept by it with lingering theirs.
func TestNodeInstallStopsOnlyItsOwn(t *testing.T) {
	x := newHostHome(t)
	first := x.build(t, "one")
	sd := (&fakeSystemd{}).systemd(t, false, false)
	if _, err := InstallNode(t.Context(), x.options(first, sd)); err != nil {
		t.Fatal(err)
	}
	second := x.build(t, "two")
	pid := x.runNode(t, "/usr/local/bin/attn")
	in, err := InstallNode(t.Context(), x.options(second, sd))
	if err != nil || in.Left != pid || len(x.sent) != 0 {
		t.Errorf("a node of another file: %+v, %v, sent %q", in, err, x.sent)
	}
	x.mu.Lock()
	x.procs[pid], x.stubborn[pid] = x.path(second), true
	x.mu.Unlock()
	if in, err = InstallNode(t.Context(), x.options(first, sd)); err != nil || !slices.Equal(x.sent, []string{"terminated", "killed"}) {
		t.Errorf("a node ignoring SIGTERM: %+v, %v, sent %q", in, err, x.sent)
	}

	x.runNode(t, x.path(first))
	f := &fakeSystemd{state: "active"}
	unit := f.systemd(t, true, true)
	in, err = InstallNode(t.Context(), x.options(second, unit))
	if err != nil {
		t.Fatal(err)
	}
	stopped := slices.ContainsFunc(f.ran(), func(c []string) bool { return slices.Equal(c, []string{"systemctl", "--user", "stop", nodeUnit(x.h)}) })
	if !stopped || in.Kept != (model.HostKept{By: model.KeptBySystemd, Unit: nodeUnit(x.h)}) || in.Linger != hostinstall.LingerTheirs {
		t.Errorf("under systemd: %+v; ran %q", in, f.ran())
	}
}

// --linger turns lingering on where the user may, recorded as attn's;
// lingering on already is theirs, and stays attn's where attn turned it
// on before.
func TestNodeInstallLingers(t *testing.T) {
	x := newHostHome(t)
	first := x.build(t, "one")
	f := &fakeSystemd{}
	sd := f.systemd(t, false, false)
	o := x.options(first, sd)
	o.Linger = true
	in, err := InstallNode(t.Context(), o)
	if err != nil || in.Linger != hostinstall.LingerAttn || !slices.Contains(in.Changed, "turned lingering on") ||
		!slices.ContainsFunc(f.ran(), func(c []string) bool {
			return slices.Equal(c, []string{"loginctl", "enable-linger", "--no-ask-password"})
		}) {
		t.Errorf("--linger: %+v, %v; ran %q", in, err, f.ran())
	}
	writeFile(t, filepath.Join(sd.lingerDir, "dev"), "")
	if in, err = InstallNode(t.Context(), x.options(first, sd)); err != nil || in.Linger != hostinstall.LingerAttn {
		t.Errorf("lingering attn turned on: %+v, %v", in, err)
	}
	y := newHostHome(t)
	if in, err = InstallNode(t.Context(), y.options(y.build(t, "one"), (&fakeSystemd{}).systemd(t, true, false))); err != nil || in.Linger != hostinstall.LingerTheirs {
		t.Errorf("lingering on already: %+v, %v", in, err)
	}
}

// Two installs at once are serialized by node/install.lock.
func TestNodeInstallsSerialized(t *testing.T) {
	x := newHostHome(t)
	first := x.build(t, "one")
	if err := os.MkdirAll(x.h.NodeDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := takeLock(x.h.NodeInstallLock(), time.Second, ErrNodeRunning)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := InstallNode(t.Context(), x.options(first, (&fakeSystemd{}).systemd(t, false, false)))
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("an install ran beside another: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Errorf("after the other: %v", err)
	}
}

// --take stops a node of another attn's and removes its log, then
// installs as usual.
func TestNodeInstallTakes(t *testing.T) {
	x := newHostHome(t)
	first := x.build(t, "one")
	writeFile(t, filepath.Join(x.h.NodeLogDir(), "log.json"), `{"format":1,"node":"n-0123456789ab","epoch":"e","follows":"c-ba9876543210","began":"2026-11-17T10:00:00Z"}`)
	pid := x.runNode(t, "/opt/other/attn")
	o := x.options(first, (&fakeSystemd{}).systemd(t, false, false))
	o.Take = true
	in, err := InstallNode(t.Context(), o)
	if err != nil || !slices.Contains(in.Changed, "stopped the node (pid "+strconv.Itoa(pid)+")") || !slices.Contains(in.Changed, "removed the log of another attn's node") {
		t.Errorf("--take: %+v, %v", in, err)
	}
	if _, err := os.Stat(x.h.NodeLogDir()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("node/log is there: %v", err)
	}
}

// It refuses a daemon's home, macOS, another file than --build's, and a
// node of another attn's: one its log follows, or, with a log no attn
// follows yet, the one that installed it; each touching nothing.
func TestNodeInstallRefuses(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(t *testing.T, x *hostHome, o *NodeInstallOptions)
		says   string
	}{
		{"a daemon's home", func(t *testing.T, x *hostHome, _ *NodeInstallOptions) { writeFile(t, x.h.DB(), "") }, "a daemon's home"},
		{"macOS", func(_ *testing.T, _ *hostHome, o *NodeInstallOptions) { o.goos = "darwin" }, "on a Mac"},
		{"another file", func(_ *testing.T, _ *hostHome, o *NodeInstallOptions) { o.Executable = os.Args[0] }, "run it from"},
		{"another hash", func(t *testing.T, _ *hostHome, o *NodeInstallOptions) {
			writeFile(t, o.Executable, "changed since")
		}, "hashes to"},
		{"another attn's node", func(t *testing.T, x *hostHome, _ *NodeInstallOptions) {
			writeFile(t, filepath.Join(x.h.NodeLogDir(), "log.json"), `{"format":1,"node":"n-0123456789ab","epoch":"e","follows":"c-ba9876543210","began":"2026-11-17T10:00:00Z"}`)
		}, "another attn's (c-ba9876543210)"},
		{"a node another attn installed", func(t *testing.T, x *hostHome, _ *NodeInstallOptions) {
			writeFile(t, x.h.NodeInstallFile(), `{"build":"`+strings.Repeat("0", 64)+`","at":"2026-11-17T10:00:00Z","by":"c-ba9876543210","linger":"off"}`)
			writeFile(t, filepath.Join(x.h.NodeLogDir(), "log.json"), `{"format":1,"node":"n-0123456789ab","epoch":"e","began":"2026-11-17T10:00:00Z"}`)
		}, "another attn's (c-ba9876543210)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newHostHome(t)
			o := x.options(x.build(t, "one"), (&fakeSystemd{}).systemd(t, false, false))
			c.change(t, x, &o)
			if _, err := InstallNode(t.Context(), o); !errors.Is(err, ErrInstallRefused) || !strings.Contains(err.Error(), c.says) {
				t.Errorf("InstallNode = %v; want refused, saying %q", err, c.says)
			}
			if _, err := os.Lstat(x.h.Bin()); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("bin/attn made: %v", err)
			}
		})
	}
}

// An install keeps what attn node hooks recorded, and brings the plugin attn
// put in OpenCode up to the new build, saying so.
func TestNodeInstallKeepsTheHooks(t *testing.T) {
	x := newHostHome(t)
	sd := (&fakeSystemd{}).systemd(t, false, false)
	if _, err := InstallNode(t.Context(), x.options(x.build(t, "one"), sd)); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "opencode")
	files, err := opencode.PluginFiles(x.h.Bin())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := opencode.InstallPlugin(config, files); err != nil {
		t.Fatal(err)
	}
	before := x.record(t)
	before.Hooks, before.Settings, before.Plugin, before.PluginIn = hostinstall.HooksAttn, "/home/dev/.claude/settings.json", hostinstall.HooksAttn, config
	if err := writeRecord(x.h, before); err != nil {
		t.Fatal(err)
	}
	server := filepath.Join(opencode.PluginDir(config), "server.js")
	b, err := os.ReadFile(server)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, server, string(b)+"// an older build's\n")

	in, err := InstallNode(t.Context(), x.options(x.build(t, "two"), sd))
	if err != nil || !slices.Contains(in.Changed, "brought attn's plugin in OpenCode up to this build") {
		t.Errorf("install = %+v, %v", in, err)
	}
	if now, err := os.ReadFile(server); err != nil || string(now) != string(b) {
		t.Errorf("the plugin's server.js isn't this build's: %v", err)
	}
	if r := x.record(t); r.Hooks != before.Hooks || r.Settings != before.Settings || r.Plugin != before.Plugin || r.PluginIn != config {
		t.Errorf("install.json %+v; want its hooks as %+v", r, before)
	}
}

// An install keeps the record of a harness's hooks beside Claude's and
// OpenCode's, and leaves its shared file as it is. One by an attn that didn't
// know the harness drops that part: the next records the hooks again where they
// still run this home's attn, so a removal takes them out.
func TestNodeInstallKeepsAThirdHarnesssHooks(t *testing.T) {
	k := adaptertest.Add(t)
	x := newHostHome(t)
	sd := (&fakeSystemd{}).systemd(t, false, false)
	thirdHome := t.TempDir()
	t.Setenv(adaptertest.HomeEnv, thirdHome)
	path := filepath.Join(thirdHome, "hooks.json")
	if _, err := InstallNode(t.Context(), x.options(x.build(t, "one"), sd)); err != nil || x.record(t).Harnesses != nil {
		t.Fatalf("with no hooks: %+v, %v", x.record(t), err)
	}
	if _, err := k.Hooks.Put(hostSite(x.h, path, time.Unix(1, 0))); err != nil {
		t.Fatal(err)
	}
	want := map[string]hostinstall.HooksRecord{adaptertest.ID: {Hooks: hostinstall.HooksAttn, In: path}}
	before := files(t, thirdHome)
	for _, body := range []string{"two", "three"} { // recorded by one install, kept by the next
		in, err := InstallNode(t.Context(), x.options(x.build(t, body), sd))
		if err != nil || !maps.Equal(x.record(t).Harnesses, want) || !maps.Equal(files(t, thirdHome), before) {
			t.Errorf("build %s: %+v, install.json %+v, %v", body, in, x.record(t), err)
		}
	}
	rec := x.record(t)
	rec.SetHooks(adaptertest.ID, hostinstall.HooksRecord{Hooks: hostinstall.HooksOff, In: path})
	if err := writeRecord(x.h, rec); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallNode(t.Context(), x.options(x.build(t, "four"), sd)); err != nil || x.record(t).HooksOf(adaptertest.ID).Hooks != hostinstall.HooksOff {
		t.Errorf("recorded off, then installed: %+v, %v", x.record(t), err)
	}
}

// A plugin of this home's that install.json doesn't name, as one written by
// an attn that knew no OpenCode doesn't, is recorded and brought up to the
// build; another attn's is not this one's to record.
func TestNodeInstallRecordsItsPlugin(t *testing.T) {
	x := newHostHome(t)
	sd := (&fakeSystemd{}).systemd(t, false, false)
	config := filepath.Join(t.TempDir(), "opencode")
	t.Setenv("OPENCODE_CONFIG_DIR", config)
	if _, _, err := opencode.PutPlugin(config, "/opt/other/attn"); err != nil {
		t.Fatal(err)
	}
	one := x.build(t, "one")
	if _, err := InstallNode(t.Context(), x.options(one, sd)); err != nil || x.record(t).Plugin != "" {
		t.Fatalf("another attn's: %+v, %v", x.record(t), err)
	}
	if _, err := opencode.UninstallPlugin(config); err != nil {
		t.Fatal(err)
	}
	if _, _, err := opencode.PutPlugin(config, x.h.Bin()); err != nil {
		t.Fatal(err)
	}
	server := filepath.Join(opencode.PluginDir(config), "server.js")
	b, err := os.ReadFile(server)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, server, string(b)+"// an older build's\n")
	in, err := InstallNode(t.Context(), x.options(one, sd))
	if err != nil || !slices.Contains(in.Changed, "brought attn's plugin in OpenCode up to this build") {
		t.Errorf("install = %+v, %v", in, err)
	}
	if r := x.record(t); r.Plugin != hostinstall.HooksAttn || r.PluginIn != config {
		t.Errorf("install.json %+v; want attn's plugin in %s", r, config)
	}
}
