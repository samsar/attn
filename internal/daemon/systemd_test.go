package daemon

import (
	"context"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/hostinstall"
	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/procutil"
)

// fakeSystemd is a user's systemd manager that lingers and answers
// (where lingering and manager say so), recording each command it runs;
// start runs for systemd-run, or as the unit is shown starting, and fail
// fails systemd-run.
type fakeSystemd struct {
	mu    sync.Mutex
	calls [][]string
	envs  [][]string
	state string // what systemctl show answers for the unit
	start func()
	fail  bool
}

// systemd returns f as the manager of user dev, its private socket
// listening where manager is set, lingering where linger is.
func (f *fakeSystemd) systemd(t *testing.T, linger, manager bool) *systemd {
	t.Helper()
	dir, err := os.MkdirTemp("", "sd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	s := userSystemd("dev", 1000, []string{"PATH=/usr/bin:/bin", "XDG_RUNTIME_DIR=" + filepath.Join(dir, "run")})
	s.lingerDir = filepath.Join(dir, "linger")
	if linger {
		writeFile(t, filepath.Join(s.lingerDir, "dev"), "")
	}
	if manager {
		if err := os.MkdirAll(filepath.Join(s.runtimeDir, "systemd"), 0o700); err != nil {
			t.Fatal(err)
		}
		ln, err := net.Listen("unix", filepath.Join(s.runtimeDir, "systemd", "private"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
	}
	s.lookPath = func(name string) (string, error) { return "/fake/" + name, nil }
	s.run = func(_ context.Context, c procutil.Cmd) ([]byte, error) {
		f.mu.Lock()
		f.calls, f.envs = append(f.calls, append([]string{filepath.Base(c.Path)}, c.Args...)), append(f.envs, c.Env)
		state, start, fail := f.state, f.start, f.fail
		f.mu.Unlock()
		switch {
		case c.Path == "/fake/systemctl" && slices.Contains(c.Args, "show"):
			if state == "activating" && start != nil {
				start()
			}
			return []byte(state + "\n"), nil
		case c.Path == "/fake/systemd-run" && fail:
			return nil, &procutil.ExitError{Code: 1, Stderr: "Failed to start transient service unit"}
		case c.Path == "/fake/systemd-run" && start != nil:
			start()
		}
		return nil, nil
	}
	return s
}

func (f *fakeSystemd) ran() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// XDG_RUNTIME_DIR, unset over ssh, defaults to /run/user/<uid> for the
// manager's commands; a value given is kept.
func TestTheUserManagersRuntimeDir(t *testing.T) {
	s := userSystemd("dev", 1000, []string{"PATH=/usr/bin"})
	if s.runtimeDir != "/run/user/1000" || !slices.Equal(s.env, []string{"PATH=/usr/bin", "XDG_RUNTIME_DIR=/run/user/1000"}) {
		t.Errorf("defaulted: %q, %q", s.runtimeDir, s.env)
	}
	s = userSystemd("dev", 1000, []string{"XDG_RUNTIME_DIR=/run/user/77"})
	if s.runtimeDir != "/run/user/77" || len(s.env) != 1 {
		t.Errorf("given: %q, %q", s.runtimeDir, s.env)
	}
	if (&systemd{}).keeps() {
		t.Error("no manager keeps the node")
	}
}

// dialWith runs DialStdio for h with manager sd and login as the user's
// login shell, returning its handshake's node id, or the dial's error.
func dialWith(t *testing.T, h home.Home, sd *systemd, login func(context.Context) ([]string, error)) (string, error) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- DialStdio(t.Context(), DialOptions{Home: h, Executable: os.Args[0], Stdin: inR, Stdout: outW,
			Log: slog.New(slog.DiscardHandler), StartTimeout: 5 * time.Second, systemd: sd, loginEnv: login})
		outW.Close()
	}()
	stream, _, err := wire.AfterLine(t.Context(), pipeStream{Reader: outR, WriteCloser: inW}, 10*time.Second)
	if err != nil {
		return "", err
	}
	conn, err := wire.Connect(t.Context(), stream)
	if err != nil {
		return "", <-done
	}
	defer conn.Close()
	hello, err := conn.Hello(t.Context())
	if err != nil {
		return "", <-done
	}
	return hello.Info.ID, nil
}

// The node of ~/.attn, the home attn puts on a host, is kept by
// attn-node.service; another home's by a unit named by its path, the
// same each time, so two homes of one user never share one.
func TestTheNodesUnit(t *testing.T) {
	t.Setenv("HOME", "/home/dev")
	if got := nodeUnit(home.Home{Path: "/home/dev/.attn"}); got != NodeUnit {
		t.Errorf("~/.attn: %s", got)
	}
	other := nodeUnit(home.Home{Path: "/srv/attn"})
	if !regexp.MustCompile(`^attn-node-[0-9a-f]{8}\.service$`).MatchString(other) || other != nodeUnit(home.Home{Path: "/srv/attn"}) ||
		other == nodeUnit(home.Home{Path: "/srv/attn2"}) {
		t.Errorf("another home: %s", other)
	}
	if args := unitArgs(home.Home{Path: "/srv/attn"}, "/srv/attn/bin/attn", []string{"PATH=/usr/bin"}); !slices.Equal(args[:3], []string{"--user", "--unit", strings.TrimSuffix(other, ".service")}) {
		t.Errorf("systemd-run %q", args)
	}
}

// Where lingering is on and the user's manager answers, a dial with no
// node answering starts it by systemd-run as the transient unit, in the
// login shell's PATH and Claude home (the dial's PATH where the shell
// can't be read), XDG_RUNTIME_DIR set; a unit there already, starting, is
// waited for. Elsewhere, and when systemd-run fails (said in node.log), it
// starts the node detached.
func TestDialStdioKeepsTheNode(t *testing.T) {
	t.Setenv(fakeNodeEnv, "1")
	for _, c := range []struct {
		name            string
		linger, manager bool
		fail            bool
		unit            bool
		login           func(context.Context) ([]string, error)
		env             []string
	}{
		{name: "by systemd", linger: true, manager: true, unit: true},
		{name: "by systemd, no login shell", linger: true, manager: true, unit: true, login: noLogin, env: []string{"PATH=/usr/bin:/bin"}},
		{name: "not lingering", manager: true},
		{name: "no manager", linger: true},
		{name: "systemd-run failing", linger: true, manager: true, fail: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := shortHome(t)
			stopNodeAtEnd(t, h)
			f := &fakeSystemd{state: "inactive", fail: c.fail}
			f.start = func() {
				if _, err := spawnNode(h, os.Args[0], nil); err != nil {
					t.Error(err)
				}
			}
			sd := f.systemd(t, c.linger, c.manager)
			login, env := c.login, c.env
			if login == nil {
				login, env = testLogin, []string{"PATH=" + loginPath, "CLAUDE_CONFIG_DIR=" + loginClaudeHome}
			}
			if id, err := dialWith(t, h, sd, login); err != nil || id == "" {
				t.Fatalf("dial: %q, %v", id, err)
			}
			var run []string
			for _, call := range f.ran() {
				if call[0] == "systemd-run" {
					run = call[1:]
				}
			}
			switch {
			case c.unit && !slices.Equal(run, unitArgs(h, os.Args[0], env)):
				t.Errorf("systemd-run %q", run)
			case !c.unit && !c.fail && run != nil:
				t.Errorf("systemd-run ran: %q", run)
			}
			if c.unit && !slices.Contains(f.envs[0], "XDG_RUNTIME_DIR="+sd.runtimeDir) {
				t.Errorf("env %q", f.envs[0])
			}
			if c.fail {
				if b, err := os.ReadFile(h.NodeLog()); err != nil || !strings.Contains(string(b), "can't start the node by systemd; starting it detached") ||
					!strings.Contains(string(b), "systemd-run --unit "+strings.TrimSuffix(nodeUnit(h), ".service")) {
					t.Errorf("node.log: %s, %v", b, err)
				}
			}
		})
	}
	h := shortHome(t)
	stopNodeAtEnd(t, h)
	f := &fakeSystemd{state: "activating", start: func() {
		if _, err := spawnNode(h, os.Args[0], nil); err != nil {
			t.Error(err)
		}
	}}
	sd := f.systemd(t, true, true)
	if id, err := dialWith(t, h, sd, testLogin); err != nil || id == "" {
		t.Fatalf("a unit starting: %q, %v", id, err)
	}
	if slices.ContainsFunc(f.ran(), func(call []string) bool { return call[0] == "systemd-run" }) {
		t.Errorf("systemd-run ran beside a unit starting: %q", f.ran())
	}
}

// The handshake says how the node runs: by the systemd unit whose
// invocation it runs in, else detached; and the tmux its runtime found.
func TestTheHandshakeSaysKeptAndTmux(t *testing.T) {
	env := func(id string) func(string) string { return func(string) string { return id } }
	unit := []byte("0::/user.slice/user-1000.slice/user@1000.service/app.slice/attn-node.service\n")
	for _, c := range []struct {
		name   string
		getenv func(string) string
		cgroup []byte
		want   model.HostKept
	}{
		{"by the unit", env("ed3967c5"), unit, model.HostKept{By: model.KeptBySystemd, Unit: "attn-node.service"}},
		{"no invocation", env(""), unit, model.HostKept{By: model.KeptDetached}},
		{"an ssh session's scope", env("ed3967c5"), []byte("0::/user.slice/user-1000.slice/session-3.scope\n"), model.HostKept{By: model.KeptDetached}},
		{"no cgroup", env(""), nil, model.HostKept{By: model.KeptDetached}},
	} {
		if got := keptBy(c.getenv, c.cgroup); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
	h := shortHome(t)
	serveNode(t, h)
	hello := helloOn(t, h.NodeSocket())
	if hello.Kept == nil || hello.Kept.By != model.KeptDetached || hello.Tmux == nil || *hello.Tmux != testTmux {
		t.Errorf("handshake kept %+v, tmux %+v", hello.Kept, hello.Tmux)
	}
}

// The handshake names the attn install.json says installed the node, read
// at each answer: attn host take rewrites it, and the node it took may be
// one a dial started meanwhile.
func TestTheHandshakeSaysWhoInstalledIt(t *testing.T) {
	h := shortHome(t)
	serveNode(t, h)
	if hello := helloOn(t, h.NodeSocket()); hello.InstalledBy != "" {
		t.Errorf("no install.json: installed by %q", hello.InstalledBy)
	}
	for _, by := range []string{"c-0123456789ab", "c-ba9876543210"} {
		rec := hostinstall.Record{Build: strings.Repeat("ab", 32), At: time.Now(), By: by, Linger: hostinstall.LingerOff}
		if err := writeRecord(h, rec); err != nil {
			t.Fatal(err)
		}
		if hello := helloOn(t, h.NodeSocket()); hello.InstalledBy != by {
			t.Errorf("installed by %q, want %q", hello.InstalledBy, by)
		}
	}
	if err := os.WriteFile(h.NodeInstallFile(), []byte(`{"by":"not an attn"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if hello := helloOn(t, h.NodeSocket()); hello.InstalledBy != "" {
		t.Errorf("an install.json naming no attn: installed by %q", hello.InstalledBy)
	}
}

// testTmux is what serveNode's node makes of its tmux.
var testTmux = model.HostTmux{Version: "3.4", Why: "too old for attn to start agents (3.5 or later)"}

// A node a unit keeps starts each tmux server in a scope of its own,
// named as its unit is (attn-tmux for ~/.attn, another home's by its path)
// and then by 8 characters of its own, the user's manager reached through
// XDG_RUNTIME_DIR. TmuxScopes matches every home's; the scopes attn host
// remove stops, ~/.attn's alone. A detached node starts it as it is.
func TestTheTmuxScope(t *testing.T) {
	var f fakeSystemd
	s := f.systemd(t, true, true)
	t.Setenv("HOME", t.TempDir())
	def, err := home.Default()
	if err != nil {
		t.Fatal(err)
	}
	other := home.Home{Path: "/srv/attn-home"}
	for h, unit := range map[home.Home]string{def: "attn-tmux-", other: "attn-tmux-" + strings.TrimPrefix(strings.TrimSuffix(nodeUnit(other), ".service"), "attn-node-") + "-"} {
		sc := s.scope(h, tmuxUnit)
		first, second := sc.Argv(), sc.Argv()
		want := []string{"/fake/systemd-run", "--user", "--scope", "--collect", "--quiet", "--unit", first[6], "--"}
		if !slices.Equal(first, want) || !slices.Equal(sc.Env, []string{"XDG_RUNTIME_DIR=" + s.runtimeDir}) {
			t.Errorf("%s: %q in %q; want %q", h.Path, first, sc.Env, want)
		}
		for _, name := range []string{first[6], second[6]} {
			if own, ok := strings.CutPrefix(name, unit); !ok || !regexp.MustCompile(`^[a-z2-7]{8}$`).MatchString(own) {
				t.Errorf("%s: a scope named %q, want %s and 8 characters", h.Path, name, unit)
			}
		}
		if first[6] == second[6] {
			t.Errorf("%s: two servers' scopes are both %s", h.Path, first[6])
		}
		if matched, err := filepath.Match(TmuxScopes, first[6]+".scope"); err != nil || !matched {
			t.Errorf("%s doesn't match %s", first[6], TmuxScopes)
		}
		if removed, err := filepath.Match(hostinstall.HomeTmuxScopes, first[6]+".scope"); err != nil || removed != (h == def) {
			t.Errorf("%s: attn host remove stops %s: %v, %v", h.Path, first[6], removed, err)
		}
	}
	detached := model.HostKept{By: model.KeptDetached}
	if tm, oc := TmuxScope(def, detached), OpenCodeScope(def, detached); tm != nil || oc != nil {
		t.Errorf("a detached node's scopes: %+v, %+v", tm, oc)
	}

	// OpenCode's server is no attn's to stop: remove leaves its scope.
	name := s.scope(def, openCodeUnit).Argv()[6]
	for _, pattern := range []string{TmuxScopes, hostinstall.HomeTmuxScopes} {
		if matched, err := filepath.Match(pattern, name+".scope"); err != nil || matched || !strings.HasPrefix(name, "attn-opencode-") {
			t.Errorf("OpenCode's scope %s, which %s matches: %v, %v", name, pattern, matched, err)
		}
	}
}

// A node's doctor says whether systemd is there, lingers, keeps a node,
// and runs the home's unit now.
func TestKeeping(t *testing.T) {
	h := home.Home{Path: "/srv/attn-home"}
	f := &fakeSystemd{state: "active"}
	if got := f.systemd(t, true, true).keeping(t.Context(), h); got != (Keeping{User: "dev", Systemd: true, Lingers: true, Keeps: true, Running: true}) {
		t.Errorf("kept: %+v", got)
	}
	f = &fakeSystemd{}
	if got := f.systemd(t, false, true).keeping(t.Context(), h); got != (Keeping{User: "dev", Systemd: true}) {
		t.Errorf("lingering off: %+v", got)
	}
	if got := (&systemd{}).keeping(t.Context(), h); got != (Keeping{}) {
		t.Errorf("no systemd: %+v", got)
	}
}
