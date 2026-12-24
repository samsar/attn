package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/procutil"
)

// NodeUnit is the transient systemd user unit that keeps the node of a
// host's ~/.attn: started by attn node dial-stdio, never installed or
// enabled, so no file of attn's lives outside its home.
const NodeUnit = "attn-node.service"

// nodeUnit is the unit that keeps h's node: NodeUnit for ~/.attn, the home
// attn puts on a host; another home's is named by its path, so two homes
// of one user never share a unit.
func nodeUnit(h home.Home) string {
	return homeUnit(h, strings.TrimSuffix(NodeUnit, ".service")) + ".service"
}

// homeUnit is the name of h's unit called base: base for ~/.attn, base
// and 8 hex characters of another home's path.
func homeUnit(h home.Home, base string) string {
	if def, err := home.Default(); err == nil && def.Path == h.Path {
		return base
	}
	sum := sha256.Sum256([]byte(h.Path))
	return base + "-" + hex.EncodeToString(sum[:4])
}

// TmuxScopes matches the transient scopes attn's tmux servers run in on a
// host whose node a systemd unit keeps, one for each server: its own
// cgroup, so stopping the node's unit, which ends every process in the
// unit's, never ends an agent.
const TmuxScopes = tmuxUnit + "-*.scope"

// tmuxUnit begins the name of each scope of TmuxScopes.
const tmuxUnit = "attn-tmux"

// TmuxScope is the scope each of h's tmux servers starts in where kept
// says a systemd unit keeps its node: attn-tmux-<8 random characters>, for
// another home than ~/.attn with 8 hex characters of its path before them,
// as nodeUnit names units. nil elsewhere: the server then runs detached,
// as the node does.
func TmuxScope(h home.Home, kept model.HostKept) *procutil.Scope {
	return keptScope(h, kept, tmuxUnit)
}

// openCodeUnit begins the name of the scope OpenCode's shared server starts
// in, which TmuxScopes doesn't match: the server is OpenCode's, your own
// sessions' too, and outlives attn's node, its upgrades and its removal.
const openCodeUnit = "attn-opencode"

// OpenCodeScope is the scope OpenCode's shared server starts in where kept
// says a systemd unit keeps h's node, named as TmuxScope's is; nil elsewhere.
func OpenCodeScope(h home.Home, kept model.HostKept) *procutil.Scope {
	return keptScope(h, kept, openCodeUnit)
}

// keptScope is this machine's scope of h's called base, nil where no systemd
// unit keeps h's node.
func keptScope(h home.Home, kept model.HostKept, base string) *procutil.Scope {
	sd := thisSystemd()
	if kept.By != model.KeptBySystemd || sd.lookPath == nil {
		return nil
	}
	return sd.scope(h, base)
}

// scope is the scope each of h's servers called base starts in, by s. Each
// has a name of its own: a process a server left running keeps its scope
// after the server ends, and systemd starts no second unit of that name
// meanwhile.
func (s *systemd) scope(h home.Home, base string) *procutil.Scope {
	run, err := s.lookPath("systemd-run")
	if err != nil {
		run = "/usr/bin/systemd-run" // the start then fails, naming it
	}
	unit := homeUnit(h, base)
	return &procutil.Scope{
		Argv: func() []string {
			return []string{run, "--user", "--scope", "--collect", "--quiet", "--unit", unit + "-" + strings.ToLower(rand.Text()[:8]), "--"}
		},
		Env: []string{"XDG_RUNTIME_DIR=" + s.runtimeDir},
	}
}

// systemctlWait bounds each systemctl, systemd-run or loginctl call.
const systemctlWait = 10 * time.Second

// systemd is the user's systemd manager, as attn reaches it over a
// non-interactive ssh: lingering keeps it running without a login, and its
// private socket answers systemctl and systemd-run once XDG_RUNTIME_DIR
// is set, which an ssh session often lacks. The zero value keeps nothing,
// as on a machine without systemd.
type systemd struct {
	user, lingerDir, runtimeDir string
	// env is what its commands run in, XDG_RUNTIME_DIR set.
	env      []string
	run      func(context.Context, procutil.Cmd) ([]byte, error)
	lookPath func(string) (string, error)
}

// thisSystemd is this machine's user manager: on Linux, the running
// user's; elsewhere none.
func thisSystemd() *systemd {
	u, err := user.Current()
	if runtime.GOOS != "linux" || err != nil {
		return &systemd{}
	}
	return userSystemd(u.Username, os.Getuid(), os.Environ())
}

// userSystemd is the manager of user (uid), reached from environ, with
// XDG_RUNTIME_DIR defaulted to /run/user/<uid>, as an ssh session may
// leave it unset.
func userSystemd(name string, uid int, environ []string) *systemd {
	s := &systemd{user: name, lingerDir: "/var/lib/systemd/linger", env: environ, run: procutil.Run, lookPath: exec.LookPath}
	if s.runtimeDir = s.getenv("XDG_RUNTIME_DIR"); s.runtimeDir == "" {
		s.runtimeDir = "/run/user/" + strconv.Itoa(uid)
		s.env = append(slices.Clone(environ), "XDG_RUNTIME_DIR="+s.runtimeDir)
	}
	return s
}

// lingers reports whether the user's manager runs without a login.
func (s *systemd) lingers() bool {
	if s.user == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(s.lingerDir, s.user))
	return err == nil
}

// keeps reports whether the user's manager can keep the node: it
// lingers, its private socket is there, and systemd-run is installed.
func (s *systemd) keeps() bool {
	if !s.lingers() {
		return false
	}
	info, err := os.Stat(filepath.Join(s.runtimeDir, "systemd", "private"))
	if err != nil || info.Mode().Type() != fs.ModeSocket {
		return false
	}
	_, err = s.lookPath("systemd-run")
	return err == nil
}

// startNode starts h's node as its unit, running exe, or h's current
// build where it has one, with env's variables (nodeEnv), or the dial's
// where env is nil, unless the unit is there already, starting or
// restarting, which the caller then waits for. It says which unit and file
// it ran when it fails. A unit keeps the variables it started with through
// systemd's restarts; an upgrade stops it, so the next dial starts it anew.
func (s *systemd) startNode(ctx context.Context, h home.Home, exe string, env []string) error {
	unit := nodeUnit(h)
	if s.unitState(ctx, unit) != "" {
		return nil
	}
	if _, err := os.Lstat(h.Bin()); err == nil {
		exe = h.Bin()
	}
	run, err := s.lookPath("systemd-run")
	if err != nil {
		return err
	}
	if env == nil {
		env = pick(s.env, nodeVars())
	}
	if _, err := s.run(ctx, procutil.Cmd{Path: run, Args: unitArgs(h, exe, env), Env: s.env, Timeout: systemctlWait,
		MaxStdout: 4 << 10, MaxStderr: 4 << 10}); err != nil {
		return fmt.Errorf("systemd-run --unit %s %s node serve: %w", strings.TrimSuffix(unit, ".service"), exe, err)
	}
	return nil
}

// unitArgs is systemd-run's argv after its name for h's node: its unit,
// restarted when the node fails, given 15 s to stop, with env's variables.
func unitArgs(h home.Home, exe string, env []string) []string {
	args := []string{"--user", "--unit", strings.TrimSuffix(nodeUnit(h), ".service"), "--collect",
		"-p", "Restart=on-failure", "-p", "RestartSec=5s", "-p", "TimeoutStopSec=15s", "--setenv", "ATTN_HOME=" + h.Path}
	for _, kv := range env {
		args = append(args, "--setenv", kv)
	}
	return append(args, "--", exe, "node", "serve")
}

// unitState is unit's state while it is there and running or about to
// (active, activating, reloading, deactivating), else "".
func (s *systemd) unitState(ctx context.Context, unit string) string {
	out, err := s.systemctl(ctx, "show", unit, "-p", "ActiveState", "--value")
	switch state := string(bytes.TrimSpace(out)); {
	case err != nil:
		return ""
	case state == "active", state == "activating", state == "reloading", state == "deactivating":
		return state
	}
	return ""
}

// stopUnit stops unit, which stops its node within TimeoutStopSec, and
// clears it if it failed.
func (s *systemd) stopUnit(ctx context.Context, unit string) error {
	if _, err := s.systemctl(ctx, "stop", unit); err != nil {
		return err
	}
	_, _ = s.systemctl(ctx, "reset-failed", unit) // fails for a unit gone, as a stopped one is
	return nil
}

// systemctl runs systemctl --user with args.
func (s *systemd) systemctl(ctx context.Context, args ...string) ([]byte, error) {
	path, err := s.lookPath("systemctl")
	if err != nil {
		return nil, err
	}
	return s.run(ctx, procutil.Cmd{Path: path, Args: append([]string{"--user"}, args...), Env: s.env,
		Timeout: systemctlWait + 10*time.Second, MaxStdout: 4 << 10, MaxStderr: 4 << 10})
}

func (s *systemd) getenv(key string) string {
	for _, kv := range s.env {
		if v, ok := strings.CutPrefix(kv, key+"="); ok {
			return v
		}
	}
	return ""
}

// keptBy says how this node is kept, for its handshake: by the systemd
// unit whose invocation it runs in (INVOCATION_ID, and the unit its
// cgroup names), else detached.
func keptBy(getenv func(string) string, cgroup []byte) model.HostKept {
	if getenv("INVOCATION_ID") == "" {
		return model.HostKept{By: model.KeptDetached}
	}
	lines := strings.Split(strings.TrimSpace(string(cgroup)), "\n")
	unit := filepath.Base(lines[len(lines)-1])
	if !strings.HasSuffix(unit, ".service") {
		return model.HostKept{By: model.KeptDetached}
	}
	return model.HostKept{By: model.KeptBySystemd, Unit: unit}
}

// Keeping is how systemd keeps a home's node on this machine, as its
// doctor says it: the account; whether systemd-run is there, the user's
// manager lingers, and it can keep a node (it lingers and answers); and
// whether the home's unit runs now.
type Keeping struct {
	User                    string
	Systemd, Lingers, Keeps bool
	Running                 bool
}

// KeepingOf is how this machine's systemd keeps h's node.
func KeepingOf(ctx context.Context, h home.Home) Keeping {
	return thisSystemd().keeping(ctx, h)
}

func (s *systemd) keeping(ctx context.Context, h home.Home) Keeping {
	k := Keeping{User: s.user}
	if s.lookPath == nil {
		return k
	}
	_, err := s.lookPath("systemd-run")
	k.Systemd, k.Lingers, k.Keeps = err == nil, s.lingers(), s.keeps()
	k.Running = k.Keeps && s.unitState(ctx, nodeUnit(h)) != ""
	return k
}
