package daemon

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/hostinstall"
	"github.com/samsar/attn/internal/node/nodelog"
	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/procutil"
)

// ErrInstallRefused means attn node install won't install a node here as things
// are: the error says why.
var ErrInstallRefused = errors.New("attn node install refused")

const (
	// installLockWait bounds the wait for another install to finish.
	installLockWait = 60 * time.Second
	// nodeStopWait is how long a detached node gets after SIGTERM before
	// SIGKILL, as the unit's TimeoutStopSec gives one it keeps.
	nodeStopWait = 15 * time.Second
	// stalePush is how old a push's folder is before an install takes it
	// for one cut off.
	stalePush = time.Hour
)

var (
	buildHash = regexp.MustCompile(`^[0-9a-f]{64}$`)
	buildName = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

// NodeInstallOptions configure InstallNode.
type NodeInstallOptions struct {
	Home home.Home
	// Executable is the file this attn runs; it must be the home's build
	// named by Build, and hash to it.
	Executable string
	// Build is the SHA-256 of the build to make current; Attn the attn
	// installing it, whose node it must be (ownedBy), or none.
	Build, Attn string
	// Take stops a node of another attn's and drops its log; Linger turns
	// lingering on, where the user may.
	Take, Linger bool

	goos    string
	systemd *systemd
	// procs is the process table, the files each process runs by pid, as
	// far as they can be read; kill signals a process.
	procs func() map[int][]string
	kill  func(pid int, sig syscall.Signal) error
	now   func() time.Time
	// stopWait is how long a detached node gets after SIGTERM; zero means
	// nodeStopWait.
	stopWait time.Duration
}

func (o NodeInstallOptions) withDefaults() NodeInstallOptions {
	if o.goos == "" {
		o.goos = runtime.GOOS
	}
	if o.systemd == nil {
		o.systemd = thisSystemd()
	}
	if o.procs == nil {
		o.procs = platform.RunFiles
	}
	if o.kill == nil {
		o.kill = syscall.Kill
	}
	if o.now == nil {
		o.now = time.Now
	}
	o.stopWait = cmp.Or(o.stopWait, nodeStopWait)
	return o
}

// InstallNode makes this build the home's current one (attn node install, run
// on a host from the build being installed): bin/attn swapped to it by
// rename, the node of another build stopped (its next dial starts this
// one), builds other than the current and the one before pruned unless a
// process runs them, lingering turned on where asked and allowed, and
// node/install.json written whole. It does nothing for a build already
// current whose node runs it. One install runs at a time
// (node/install.lock). It refuses on macOS, in a daemon's home, from
// another file than the home's build of Build, and for a node of another
// attn's, unless Take.
func InstallNode(ctx context.Context, o NodeInstallOptions) (hostinstall.Installed, error) {
	o = o.withDefaults()
	h := o.Home
	if err := o.check(); err != nil {
		return hostinstall.Installed{}, err
	}
	if err := os.MkdirAll(h.NodeDir(), 0o700); err != nil {
		return hostinstall.Installed{}, fmt.Errorf("make the node's directory: %w", err)
	}
	lock, err := takeLock(h.NodeInstallLock(), installLockWait, fmt.Errorf("%w: another install runs here", ErrInstallRefused))
	if err != nil {
		return hostinstall.Installed{}, err
	}
	defer lock.Release() //nolint:errcheck // releasing a lock about to close; the kernel drops it anyway
	var in hostinstall.Installed
	note := func(format string, a ...any) { in.Changed = append(in.Changed, fmt.Sprintf(format, a...)) }
	builds, err := filepath.EvalSymlinks(h.BuildsDir())
	if err != nil {
		return hostinstall.Installed{}, fmt.Errorf("read the home's builds: %w", err)
	}
	name := o.Build[:16]
	rec := readRecord(h)
	if owner := ownedBy(h, rec); owner != "" && owner != o.Attn {
		if !o.Take {
			return hostinstall.Installed{}, fmt.Errorf("%w: this node is another attn's (%s); attn host take follows it from the Mac that runs it", ErrInstallRefused, owner)
		}
		if err := o.stopNode(ctx, builds, true, note); err != nil {
			return hostinstall.Installed{}, err
		}
		if err := os.RemoveAll(h.NodeLogDir()); err != nil {
			return hostinstall.Installed{}, fmt.Errorf("remove the node's log: %w", err)
		}
		note("removed the log of another attn's node")
	}
	previous := currentBuild(h)
	if previous != name {
		if err := swapBin(h, name); err != nil {
			return hostinstall.Installed{}, err
		}
		note("made %s current", name)
	} else if rec != nil {
		previous = rec.Previous
	}
	if err := o.stopOther(ctx, builds, name, &in, note); err != nil {
		return hostinstall.Installed{}, err
	}
	o.prune(builds, []string{name, previous}, note)
	linger := o.linger(ctx, rec, note)
	next := hostinstall.Record{Build: o.Build, Previous: previous, At: o.now().UTC(), By: o.Attn, Linger: linger}
	if rec != nil {
		// attn node hooks keeps these; an install leaves them as they are.
		next.Hooks, next.Settings, next.Plugin, next.PluginIn = rec.Hooks, rec.Settings, rec.Plugin, rec.PluginIn
	}
	if folder := o.unrecordedPlugin(next); folder != "" {
		next.Plugin, next.PluginIn = hostinstall.HooksAttn, folder
	}
	if rec == nil || rec.PluginIn != next.PluginIn || rec.Build != next.Build || rec.Previous != next.Previous || rec.By != next.By || rec.Linger != next.Linger {
		if err := writeRecord(h, next); err != nil {
			return hostinstall.Installed{}, err
		}
	}
	switch changed, err := refreshPlugin(h, &next); {
	case err != nil:
		note("couldn't bring attn's plugin in OpenCode up to this build: %v", err)
	case changed:
		note("brought attn's plugin in OpenCode up to this build")
	}
	in.Linger, in.Kept = linger, model.HostKept{By: model.KeptDetached}
	if o.systemd.keeps() {
		in.Kept = model.HostKept{By: model.KeptBySystemd, Unit: nodeUnit(h)}
	}
	if in.Changed == nil {
		in.Changed = []string{}
	}
	return in, nil
}

// unrecordedPlugin is the config folder of the user's OpenCode where it holds
// a plugin that runs this home's attn and r says nothing of one, as an
// install by an attn that knew no OpenCode leaves it; "" for none. It looks
// where this command's environment puts that folder.
func (o NodeInstallOptions) unrecordedPlugin(r hostinstall.Record) string {
	if r.Plugin != "" {
		return ""
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	if folder := opencode.ConfigDir(os.Getenv, userHome); opencode.PluginRuns(folder, o.Home.Bin()) {
		return folder
	}
	return ""
}

// check refuses what Install won't install: on macOS, a daemon's home or
// one without attn's marker, and a file that isn't the home's build of
// o.Build or doesn't hash to it.
func (o NodeInstallOptions) check() error {
	h := o.Home
	switch {
	case o.goos == "darwin":
		return fmt.Errorf("%w: on a Mac, attn's daemon is the node", ErrInstallRefused)
	case !buildHash.MatchString(o.Build):
		return fmt.Errorf("%w: --build is a build's SHA-256", ErrInstallRefused)
	case o.Attn != "" && !attnIDs.MatchString(o.Attn):
		return fmt.Errorf("%w: --attn is an attn's id", ErrInstallRefused)
	}
	if err := h.Check(); err != nil {
		return fmt.Errorf("%w: %w", ErrInstallRefused, err)
	}
	if _, err := os.Stat(h.DB()); err == nil {
		return fmt.Errorf("%w: %s is a daemon's home (attn.db): attn puts no node beside a daemon", ErrInstallRefused, h.Path)
	}
	want, err := filepath.EvalSymlinks(filepath.Join(h.BuildsDir(), o.Build[:16], "attn"))
	if err != nil {
		return fmt.Errorf("%w: build %s isn't in this home: %w", ErrInstallRefused, o.Build[:16], err)
	}
	self, err := filepath.EvalSymlinks(o.Executable)
	if err != nil || self != want {
		return fmt.Errorf("%w: run it from %s, the build it installs", ErrInstallRefused, want)
	}
	hash, err := wire.HashFile(self)
	if err != nil {
		return err
	}
	if hash != o.Build {
		return fmt.Errorf("%w: %s hashes to %s, not %s", ErrInstallRefused, self, hash[:16], o.Build[:16])
	}
	return nil
}

// ownedBy is the attn whose node the home's is: the one its log follows,
// else, while no attn has acknowledged the log, the one that installed it
// (rec, nil for none); "" for none.
func ownedBy(h home.Home, rec *hostinstall.Record) string {
	b, err := os.ReadFile(filepath.Join(h.NodeLogDir(), "log.json"))
	var m nodelog.Meta
	if err == nil && json.Unmarshal(b, &m) == nil && attnIDs.MatchString(m.Follows) {
		return m.Follows
	}
	if rec != nil && attnIDs.MatchString(rec.By) {
		return rec.By
	}
	return ""
}

// installedBy is the attn that installed the home's node (install.json's
// by), "" for none or one it can't read.
func installedBy(h home.Home) string {
	if rec := readRecord(h); rec != nil && attnIDs.MatchString(rec.By) {
		return rec.By
	}
	return ""
}

// Installed reports whether attn put itself in h, a host's home, as
// install.json records.
func Installed(h home.Home) bool { return readRecord(h) != nil }

// readRecord is the home's install.json; nil for none, or one it can't
// read, which the install then writes anew.
func readRecord(h home.Home) *hostinstall.Record {
	b, err := os.ReadFile(h.NodeInstallFile())
	if err != nil {
		return nil
	}
	var r hostinstall.Record
	if json.Unmarshal(b, &r) != nil {
		return nil
	}
	return &r
}

// writeRecord writes install.json whole: synced, then renamed into place.
func writeRecord(h home.Home, r hostinstall.Record) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(h.NodeDir(), 0o700); err != nil {
		return fmt.Errorf("make the node's directory: %w", err)
	}
	temp := h.NodeInstallFile() + ".tmp"
	f, err := os.OpenFile(temp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("write install.json: %w", err)
	}
	_, werr := f.Write(append(b, '\n'))
	if err := errors.Join(werr, f.Sync(), f.Close()); err != nil {
		return fmt.Errorf("write install.json: %w", err)
	}
	if err := os.Rename(temp, h.NodeInstallFile()); err != nil {
		return fmt.Errorf("write install.json: %w", err)
	}
	return nil
}

// currentBuild is the name of the build bin/attn names, "" for none.
func currentBuild(h home.Home) string {
	target, err := os.Readlink(h.Bin())
	if err != nil {
		return ""
	}
	name := filepath.Base(filepath.Dir(target))
	if target != binTarget(name) || !buildName.MatchString(name) {
		return ""
	}
	return name
}

// binTarget is what bin/attn names for build name: a relative path, so the
// home can move.
func binTarget(name string) string { return filepath.Join("..", "builds", name, "attn") }

// swapBin makes bin/attn name build name: a symlink made beside it, then
// renamed over it.
func swapBin(h home.Home, name string) error {
	dir := filepath.Dir(h.Bin())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("make %s: %w", dir, err)
	}
	raw := make([]byte, 6)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	temp := filepath.Join(dir, ".attn-"+hex.EncodeToString(raw))
	if err := os.Symlink(binTarget(name), temp); err != nil {
		return fmt.Errorf("make bin/attn: %w", err)
	}
	if err := os.Rename(temp, h.Bin()); err != nil {
		return errors.Join(fmt.Errorf("make bin/attn: %w", err), os.Remove(temp))
	}
	return nil
}

// stopOther stops the home's node unless it runs build name: by its
// unit, else by SIGTERM when it runs one of the home's builds. A node
// running something else is left, in.Left its pid.
func (o NodeInstallOptions) stopOther(ctx context.Context, builds, name string, in *hostinstall.Installed, note func(string, ...any)) error {
	held, pid, err := ProbeLock(o.Home.NodePIDFile())
	if err != nil || !held || pid <= 0 {
		return err
	}
	files := o.procs()[pid]
	switch {
	case slices.Contains(files, filepath.Join(builds, name, "attn")):
		return nil
	case homeBuildOf(builds, files) == "" && o.systemd.unitState(ctx, nodeUnit(o.Home)) == "":
		in.Left = pid
		return nil
	}
	return o.stopNode(ctx, builds, false, note)
}

// stopNode stops the home's node: its unit where it has one, else the
// detached node by node.pid, SIGTERM then SIGKILL after nodeStopWait, when
// it runs one of the home's builds, or anything with anyFile.
func (o NodeInstallOptions) stopNode(ctx context.Context, builds string, anyFile bool, note func(string, ...any)) error {
	if unit := nodeUnit(o.Home); o.systemd.unitState(ctx, unit) != "" {
		if err := o.systemd.stopUnit(ctx, unit); err != nil {
			return fmt.Errorf("stop %s: %w", unit, err)
		}
		note("stopped %s", unit)
		return nil
	}
	held, pid, err := ProbeLock(o.Home.NodePIDFile())
	if err != nil || !held || pid <= 0 {
		return err
	}
	if !anyFile && homeBuildOf(builds, o.procs()[pid]) == "" {
		return nil
	}
	if err := o.kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("stop the node (pid %d): %w", pid, err)
	}
	deadline := time.NewTimer(o.stopWait)
	defer deadline.Stop()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for o.kill(pid, 0) == nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			if err := o.kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
				return fmt.Errorf("kill the node (pid %d): %w", pid, err)
			}
			note("killed the node (pid %d) after %s", pid, o.stopWait)
			return nil
		case <-tick.C:
		}
	}
	note("stopped the node (pid %d)", pid)
	return nil
}

// prune removes the builds in builds other than keep that no process
// runs, and push folders older than stalePush.
func (o NodeInstallOptions) prune(builds string, keep []string, note func(string, ...any)) {
	entries, err := os.ReadDir(builds)
	if err != nil {
		return
	}
	running := map[string]bool{}
	for _, files := range o.procs() {
		running[homeBuildOf(builds, files)] = true
	}
	for _, e := range entries {
		path := filepath.Join(builds, e.Name())
		switch {
		case strings.HasPrefix(e.Name(), ".push-"):
			if info, err := e.Info(); err == nil && o.now().Sub(info.ModTime()) > stalePush && os.RemoveAll(path) == nil {
				note("removed %s, a push cut off", e.Name())
			}
		case buildName.MatchString(e.Name()) && !slices.Contains(keep, e.Name()) && !running[e.Name()]:
			if os.RemoveAll(path) == nil {
				note("pruned %s", e.Name())
			}
		}
	}
}

// linger is lingering as the install leaves it: theirs where it was on
// already (attn's, where attn turned it on before), else turned on where
// o.Linger asks and the user may, else off.
func (o NodeInstallOptions) linger(ctx context.Context, rec *hostinstall.Record, note func(string, ...any)) string {
	switch {
	case o.systemd.lingers() && rec != nil && rec.Linger == hostinstall.LingerAttn:
		return hostinstall.LingerAttn
	case o.systemd.lingers():
		return hostinstall.LingerTheirs
	case !o.Linger || o.systemd.user == "":
		return hostinstall.LingerOff
	}
	path, err := o.systemd.lookPath("loginctl")
	if err != nil {
		return hostinstall.LingerOff
	}
	if _, err := o.systemd.run(ctx, procutil.Cmd{Path: path, Args: []string{"enable-linger", "--no-ask-password"}, Env: o.systemd.env,
		Timeout: systemctlWait, MaxStdout: 4 << 10, MaxStderr: 4 << 10}); err != nil {
		return hostinstall.LingerOff
	}
	note("turned lingering on")
	return hostinstall.LingerAttn
}

// homeBuildOf is the name of the build in builds that one of files is, ""
// for none.
func homeBuildOf(builds string, files []string) string {
	for _, f := range files {
		if rel, err := filepath.Rel(builds, f); err == nil && !strings.HasPrefix(rel, "..") && rel != "." {
			return strings.SplitN(rel, string(filepath.Separator), 2)[0]
		}
	}
	return ""
}

// ensureHome makes h an attn home, as Home.Ensure does, except that a node
// run from one of h's builds never makes h: attn host remove took it away
// meanwhile, and a node there would bring it back.
func ensureHome(h home.Home, exe string, log *slog.Logger) error {
	if rel, err := filepath.Rel(h.BuildsDir(), exe); err == nil && !strings.HasPrefix(rel, "..") {
		if err := h.Check(); err != nil {
			return err
		}
	}
	return h.Ensure(log)
}
