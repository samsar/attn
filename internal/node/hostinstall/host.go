// Package hostinstall puts attn on a Linux host attn reaches by ssh, and
// takes it off again: the probe that says what the host is, the push of
// this Mac's Linux build, attn node install run there, and the removal.
// The scripts run on the host by /bin/sh; this side reads their answers
// as untrusted. attn host add, take and remove run it in your terminal;
// the daemon runs Upgrade when a host's node is of another build.
package hostinstall

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/sshconn"
	"github.com/samsar/attn/internal/node/wire"
)

// Bounds on each step on the host.
const (
	probeWait   = 30 * time.Second
	pushWait    = 10 * time.Minute
	pushStall   = 60 * time.Second
	installWait = 60 * time.Second
	hooksWait   = 30 * time.Second
	removeWait  = 60 * time.Second
	// roomFactor is how many times a build's size the host's home must
	// have free before a push: the push's copy, the build in place, and
	// the build before.
	roomFactor = 3
)

var (
	// ErrRefused means the host is one attn won't put itself on, as it is:
	// the error says why, and what to do. Nothing was touched.
	ErrRefused = errors.New("refused")
	// errStalled means a push's ssh took no byte for pushStall.
	errStalled = fmt.Errorf("the host took no byte for %s", pushStall)
)

// Conn is how attn reaches the host: sshconn's Conn.
type Conn interface {
	Exec(ctx context.Context, call sshconn.Call) ([]byte, error)
	Destination() string
}

// Host is a host attn puts itself on.
type Host struct {
	Name string
	Conn Conn
	// Builds are this Mac's Linux builds, as found; Self the commit this
	// attn was built from.
	Builds Builds
	Self   string
	// Attn is this attn's id; Version and Commit its build.
	Attn            string
	Version, Commit string
	Log             *slog.Logger
}

// Probe asks the host what it is and what its ~/.attn holds, and whether
// each of this Mac's builds is there already.
func (h *Host) Probe(ctx context.Context) (Probe, error) {
	var args []string
	for _, arch := range Arches {
		if b, ok := h.Builds.By[arch]; ok {
			args = append(args, b.Name(), b.Hash)
		}
	}
	out, err := h.Conn.Exec(ctx, sshconn.Call{Script: probeScript, Args: args, Timeout: probeWait})
	if err != nil {
		return Probe{}, err
	}
	return readProbe(out)
}

// Refusal is why attn won't put itself on the host as p finds it, or nil:
// another OS or architecture, a ~/.attn not attn's or a daemon's, a node
// of another attn's (unless take), no hash tool, or less than three times
// the build free.
func (h *Host) Refusal(p Probe, take bool) error {
	refuse := func(format string, a ...any) error {
		return fmt.Errorf("%w: %s %s", ErrRefused, h.Name, fmt.Sprintf(format, a...))
	}
	switch {
	case p.OS != "Linux":
		return refuse("runs %s; attn puts itself on Linux alone", p.OS)
	case p.GOArch == "":
		return refuse("is %s; attn has Linux builds for x86_64 and aarch64 alone", p.Arch)
	case p.Attn == HomeSymlink:
		return refuse("has a ~/.attn that is a symlink; attn puts itself only where ~/.attn is its own or absent")
	case p.Attn == HomeForeign:
		return refuse("has a ~/.attn that isn't attn's (no .attn-home in it): move it aside, and attn makes its own")
	case p.Daemon:
		return refuse("has an attn daemon's home in ~/.attn (attn.db): attn puts no node beside a daemon")
	case !take && p.Follows != "" && p.Follows != h.Attn:
		return refuse("runs a node that follows another attn (%s): attn host take %s follows it from this machine", p.Follows, h.Name)
	case !take && p.Owner() != "" && p.Owner() != h.Attn:
		return refuse("runs a node another attn put there (%s), which no attn follows yet: attn host take %s follows it from this machine", p.Owner(), h.Name)
	case p.Sum == "":
		return refuse("has neither sha256sum nor shasum to check the build attn pushes")
	}
	b, err := h.Builds.For(p.GOArch)
	if err != nil {
		return err
	}
	if need := (roomFactor*b.Size + 1023) >> 10; !p.Holds(b) && p.FreeKiB < need {
		return refuse("has %s free in its home, less than %d times the build (%s)", Megabytes(p.FreeKiB<<10), roomFactor, Megabytes(roomFactor*b.Size))
	}
	return nil
}

// Holds reports whether the probe found build b on the host, hashing
// right.
func (p Probe) Holds(b Build) bool { return slices.Contains(p.Has, b.Name()) }

// Pushed is a push's outcome: whether it made ~/.attn, and how many bytes
// went over the wire.
type Pushed struct {
	Made bool
	Sent int64
	Took time.Duration
}

// pushKeys are the push's answer's keys.
var pushKeys = map[string]*regexp.Regexp{
	"made": flag, "placed": regexp.MustCompile(`^(1|racer)$`), "refused": regexp.MustCompile(`^(symlink|foreign|daemon|corrupt)$`),
}

// Push streams b to the host, gzipped where it has gzip, hashing it as it
// goes, into builds/<name>/attn, checked there against b's hash. progress,
// if set, is told the bytes sent so far, about twice a second. A push that
// fails leaves nothing of it on the host, and no ~/.attn it made.
func (h *Host) Push(ctx context.Context, p Probe, b Build, progress func(sent int64)) (Pushed, error) {
	f, err := b.open(h.Self)
	if err != nil {
		return Pushed{}, err
	}
	defer f.Close()
	start := time.Now()
	pr, pw := io.Pipe()
	hash := sha256.New()
	// read is set once the whole file went through hash.
	var read bool
	produced := make(chan struct{})
	go func() {
		defer close(produced)
		var w io.WriteCloser = nopCloser{pw}
		if p.Gzip {
			w = gzip.NewWriter(pw)
		}
		_, err := io.Copy(w, io.TeeReader(f, hash))
		read = err == nil
		pw.CloseWithError(errors.Join(err, w.Close()))
	}()
	sent := &counter{r: pr}
	pctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go watch(pctx, sent, progress, cancel)
	how := "raw"
	if p.Gzip {
		how = "gz"
	}
	out, err := h.Conn.Exec(pctx, sshconn.Call{Script: pushScript, Args: []string{b.Name(), b.Hash, how}, Stdin: sent, Timeout: pushWait})
	_ = pr.CloseWithError(io.ErrClosedPipe) // always nil; ends the producer, if the host stopped reading
	<-produced
	pushed := Pushed{Sent: sent.n.Load(), Took: time.Since(start)}
	a, aerr := readAnswer(out, pushKeys)
	pushed.Made = aerr == nil && a.is("made")
	if cause := context.Cause(pctx); errors.Is(cause, errStalled) {
		err = cause
	}
	switch {
	case read && hex.EncodeToString(hash.Sum(nil)) != b.Hash:
		return pushed, &BuildChangedError{Path: b.Path, How: "changed as it was pushed"}
	case err == nil && aerr != nil:
		return pushed, aerr
	case a.get("refused") == "corrupt":
		return pushed, errors.New("the build arrived other than it left: its hash there isn't this machine's")
	case a.get("refused") != "":
		return pushed, fmt.Errorf("%w: %s's ~/.attn changed under the push (%s)", ErrRefused, h.Name, a.get("refused"))
	case err != nil:
		return pushed, err
	case a.get("placed") == "":
		return pushed, fmt.Errorf("%w: the push didn't say it placed the build", errAnswer)
	}
	return pushed, nil
}

// watch reports progress until ctx ends, and cancels it once the host
// takes no byte for pushStall.
func watch(ctx context.Context, sent *counter, progress func(int64), cancel context.CancelCauseFunc) {
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	last, since := int64(-1), time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		n := sent.n.Load()
		switch {
		case n != last:
			last, since = n, time.Now()
			if progress != nil {
				progress(n)
			}
		case time.Since(since) >= pushStall:
			cancel(errStalled)
			return
		}
	}
}

// counter counts the bytes read through it.
type counter struct {
	r io.Reader
	n atomic.Int64
}

func (c *counter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

// Install runs attn node install there, from build b: b made current, the
// node of another build stopped, older builds pruned, the install
// recorded. take stops a node another attn follows and drops its log;
// linger turns lingering on, where it can.
func (h *Host) Install(ctx context.Context, b Build, take, linger bool) (Installed, error) {
	args := []string{b.Name(), "--build", b.Hash, "--attn", h.Attn}
	if take {
		args = append(args, "--take")
	}
	if linger {
		args = append(args, "--linger")
	}
	out, err := h.Conn.Exec(ctx, sshconn.Call{Script: installScript, Args: args, Timeout: installWait})
	if err != nil {
		return Installed{}, err
	}
	var in Installed
	if err := strictJSON(out, &in); err != nil {
		return Installed{}, fmt.Errorf("%w: attn node install says: %w", errAnswer, err)
	}
	return in, nil
}

// HooksDo is what attn node hooks does there.
type HooksDo string

const (
	// HooksInstall puts attn's hooks in Claude's settings, and in each other
	// harness where that is there; HooksUninstall takes out what attn put in;
	// HooksStatus says how they stand, changing nothing.
	HooksInstall   HooksDo = "install"
	HooksUninstall HooksDo = "uninstall"
	HooksStatus    HooksDo = "status"
)

// Hooks has attn node hooks do as do says there for harnesses, and for Claude
// always, and reads its answer strictly. A harness beside OwnFields is named to
// it, so one whose attn doesn't know the harness refuses to install rather than
// leaving it out; an uninstall takes out the hooks of those that attn knows, and
// its answer leaves out the rest.
func (h *Host) Hooks(ctx context.Context, do HooksDo, harnesses []string) (HookedAll, error) {
	hooked, err := h.hooks(ctx, do, harnesses)
	if exit, ok := errors.AsType[*sshconn.ExitError](err); ok && exit.Code == usageExit && do == HooksUninstall {
		// An attn from before harnesses were named to it knows only OwnFields.
		own := slices.DeleteFunc(slices.Clone(harnesses), func(id string) bool { return !slices.Contains(OwnFields, id) })
		if len(own) < len(harnesses) {
			return h.hooks(ctx, do, own)
		}
	}
	return hooked, err
}

// hooks runs attn node hooks there once.
func (h *Host) hooks(ctx context.Context, do HooksDo, harnesses []string) (HookedAll, error) {
	args := []string{string(do)}
	if !slices.Contains(harnesses, model.HarnessOpenCode) {
		args = append(args, "--claude")
	}
	for _, id := range harnesses {
		if !slices.Contains(OwnFields, id) {
			args = append(args, "--with", id)
		}
	}
	out, err := h.Conn.Exec(ctx, sshconn.Call{Script: hooksScript, Args: args, Timeout: hooksWait})
	if err != nil {
		return HookedAll{}, err
	}
	var hooked HookedAll
	if err := strictJSON(out, &hooked); err != nil {
		return HookedAll{}, fmt.Errorf("%w: attn node hooks says: %w", errAnswer, err)
	}
	if err := hooked.valid(); err != nil {
		return HookedAll{}, fmt.Errorf("%w: attn node hooks says: %w", errAnswer, err)
	}
	return hooked, nil
}

// Removed is what the removal did on the host.
type Removed struct {
	// Gone reports that no ~/.attn is left; Stopped that it stopped a node.
	Gone, Stopped bool
	// Linger is "off" where it turned lingering off, "left" where it
	// couldn't, else "".
	Linger string
	// NodeLeft is the pid of a node it left running, as no build of the
	// home's.
	NodeLeft string
}

var removeKeys = map[string]*regexp.Regexp{
	"gone": flag, "stopped": flag, "linger": regexp.MustCompile(`^(off|left)$`), "node_left": digits, "straggler": flag,
	"home_left": flag, "refused": regexp.MustCompile(`^(symlink|foreign|daemon|sessions|unlisted)$`),
}

// Remove takes attn off the host: its node, its idle tmux server and its
// servers' scopes, lingering where attn turned it on, and ~/.attn. It
// refuses while attn's tmux there holds a session, or runs but won't list
// them. Run again, it finishes a removal cut off.
func (h *Host) Remove(ctx context.Context) (Removed, error) {
	out, err := h.Conn.Exec(ctx, sshconn.Call{Script: removeScript, Timeout: removeWait})
	a, aerr := readAnswer(out, removeKeys, "straggler")
	switch refused := a.get("refused"); refused {
	case "":
	case "sessions":
		return Removed{}, fmt.Errorf("%w: attn's tmux on %s holds a session again: end its agents there, then remove %s", ErrRefused, h.Name, h.Name)
	case "unlisted":
		return Removed{}, fmt.Errorf("%w: %s", ErrRefused, UnlistedWords(h.Name))
	default:
		return Removed{}, fmt.Errorf("%w: %s's ~/.attn is %s, which attn doesn't remove", ErrRefused, h.Name, map[string]string{
			"symlink": "a symlink", "foreign": "not attn's (no .attn-home)", "daemon": "an attn daemon's home (attn.db)",
		}[refused])
	}
	if err != nil {
		return Removed{}, err
	}
	if aerr != nil {
		return Removed{}, aerr
	}
	r := Removed{Gone: a.is("gone"), Stopped: a.is("stopped"), Linger: a.get("linger"), NodeLeft: a.get("node_left")}
	if !r.Gone {
		return r, errors.New("~/.attn is still there after the removal")
	}
	return r, nil
}

// UnlistedWords says why attn won't remove host while its tmux there runs
// but won't list its sessions (Probe.Unlisted): it can't tell whether
// agents run there.
func UnlistedWords(host string) string {
	return fmt.Sprintf("attn's tmux on %s runs, but the tmux there won't list its sessions, so attn can't tell whether agents run there: end them there, then remove %s",
		host, host)
}

// noAttn is wire.ErrNoAttn in words of its own: errors.Is matches it,
// and its words don't begin with ErrNoAttn's, which say the same.
type noAttn string

func (e noAttn) Error() string { return string(e) }

func (noAttn) Is(target error) bool { return target == wire.ErrNoAttn }

// Megabytes says n bytes as a person reads them: 9.8 MB.
func Megabytes(n int64) string {
	return strconv.FormatFloat(float64(n)/1e6, 'f', 1, 64) + " MB"
}

// Upgrade puts this Mac's build on the host for the daemon, saying each
// step from the push on: the probe, the push where the build isn't there,
// and attn node install. It repairs and upgrades only an install of attn's
// own, never a node of another attn's; with nothing of attn's there it
// returns wire.ErrNoAttn, saying how to put attn there, having said no
// step.
func (h *Host) Upgrade(ctx context.Context, step func(string)) error {
	start := time.Now()
	p, err := h.Probe(ctx)
	if err != nil {
		return err
	}
	if p.Attn != HomeAttn || p.Record == nil {
		return noAttn(fmt.Sprintf("attn isn't on %s: attn host add %s ssh %s puts it there", h.Name, h.Name, h.Conn.Destination()))
	}
	if err := h.Refusal(p, false); err != nil {
		return err
	}
	b, err := h.Builds.For(p.GOArch)
	if err != nil {
		return err
	}
	var pushed Pushed
	if !p.Holds(b) {
		step("pushing the build")
		if pushed, err = h.Push(ctx, p, b, nil); err != nil {
			return err
		}
	}
	step("installing it")
	in, err := h.Install(ctx, b, false, false)
	if err != nil {
		return err
	}
	if in.Left > 0 {
		return fmt.Errorf("a node attn didn't start serves ~/.attn there (pid %d), so the new build can't until it stops: kill %d there", in.Left, in.Left)
	}
	step("starting the new node")
	h.Log.Info("host upgraded", "host", h.Name, "version", h.Version, "commit", h.Commit, "hash", b.Name(),
		"bytes", pushed.Sent, "took", time.Since(start).Round(time.Millisecond).String())
	return nil
}
