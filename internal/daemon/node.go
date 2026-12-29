package daemon

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/nodelog"
	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/textutil"
)

var (
	// ErrNodeRunning means another attn node already serves the home.
	ErrNodeRunning = errors.New("attn node already serves this home")
	// ErrNodeServes means a daemon won't serve a home a node serves.
	ErrNodeServes = errors.New("an attn node serves this home")
	// ErrDaemonServes means a node won't serve a home a daemon serves.
	ErrDaemonServes = errors.New("an attn daemon serves this home")
)

// apart explains why a daemon and a node never serve one home.
const apart = "a daemon and a node never serve one home: each would take half the hooks its spool holds"

// Shapes of the ids a home keeps: a served node's (n- and 12 hex
// characters) and this attn's (c- and 12).
var (
	servedID = regexp.MustCompile(`^n-[0-9a-f]{12}$`)
	attnIDs  = regexp.MustCompile(`^c-[0-9a-f]{12}$`)
)

// NodeOptions configure ServeNode.
type NodeOptions struct {
	Home home.Home
	// Log is the node's logger (NewLogger), writing to the home's node.log.
	Log *slog.Logger
	// NewNode builds the node to serve, logging to log; kept is how the
	// node is kept running, which decides where its tmux server starts
	// (TmuxScope).
	NewNode func(log *slog.Logger, kept model.HostKept) node.Node
	// Executable is the file this attn runs, whose SHA-256 the handshake
	// carries.
	Executable string
	// Tmux says what the node's runtime makes of the tmux it would run,
	// asked at each handshake; nil says nothing.
	Tmux func(ctx context.Context) model.HostTmux

	// LockWait is how long to retry a held lock; zero means 2s.
	LockWait time.Duration
}

// ServeNode serves the home's node on its socket until ctx ends; its tmux
// and agents keep running after. There is one node per home (its lock,
// node.pid), never in a home a daemon serves, nor a daemon in a node's.
// Each takes its own lock before checking the other's, so the two never
// both start. The node keeps its log in the home (node/log,
// internal/node/nodelog), which the Mac reads after a dropped stream. It
// fails with ErrNodeRunning when another node serves the home, and a
// *Refusal when it won't serve until the cause is fixed.
func ServeNode(ctx context.Context, opts NodeOptions) error {
	log, h := opts.Log, opts.Home
	if err := ensureHome(h, opts.Executable, log); err != nil {
		return refusal(err, home.ErrForeignHome)
	}
	socket := h.NodeSocket()
	if err := home.ValidateSocketPath(socket); err != nil {
		return &Refusal{Err: err}
	}
	lock, err := takeLock(h.NodePIDFile(), cmp.Or(opts.LockWait, lockWait), ErrNodeRunning)
	if err != nil {
		return err
	}
	defer func() {
		if err := lock.Release(); err != nil {
			log.Error("release the node's lock", "err", err)
		}
	}()
	switch held, pid, err := ProbeLock(h.PIDFile()); {
	case err != nil:
		return err
	case held:
		return &Refusal{Err: fmt.Errorf("%w (pid %d): %s", ErrDaemonServes, pid, apart)}
	}
	if err := os.Chdir(h.Path); err != nil {
		return fmt.Errorf("enter attn home: %w", err)
	}
	id, err := nodeID(h)
	if err != nil {
		return err
	}
	// Before the node reads any start: a restarted node must key its runs as
	// its predecessor did, since its log compares its first view against them.
	if err := platform.KeepBootTime(h.NodeBootFile()); err != nil {
		log.Warn("can't keep the boot time process starts are read from: a node restarted may key its runs anew", "err", err)
	}
	hash, err := wire.HashFile(opts.Executable)
	if err != nil {
		log.Warn("can't hash the node's binary; its handshake says no hash", "err", err)
	}
	kept := keptBy(os.Getenv, ownCgroup())
	n := opts.NewNode(log, kept)
	info := n.Info()
	info.ID = id
	logged, err := nodelog.Open(n, nodelog.Options{Dir: h.NodeLogDir(), Node: id, Log: log})
	if err != nil {
		return err
	}
	defer func() {
		if err := logged.Close(); err != nil {
			log.Error("close the node's log", "err", err)
		}
	}()
	hello := wire.Self(info, hash)
	hello.Kept = &kept
	if hello.Home, err = os.UserHomeDir(); err != nil {
		log.Warn("can't find the home folder; the handshake names none", "err", err)
	}
	srv := wire.NewServer(logged, hello, log)
	// The handshake names who installed the node, so an attn whose daemon
	// still dials it after attn host take moved it to another is refused.
	srv.SetInstaller(func() string { return installedBy(h) })
	if opts.Tmux != nil {
		srv.SetSurvey(tellTmux(opts.Tmux, log, hello.Home))
	}
	if s, ok := n.(interface{ LookAtSignIn() }); ok {
		srv.SetSignedIn(s.LookAtSignIn)
	}
	if s, ok := n.(interface {
		AskSignIn(ctx context.Context, harness string) error
	}); ok {
		srv.SetAsksSignIn(s.AskSignIn)
	}
	if s, ok := n.(interface{ SetTakes(ids []string) }); ok {
		srv.SetTakes(s.SetTakes)
	}
	if s, ok := n.(node.Speaks); ok {
		srv.SetSpeaks(s)
	}
	ln, err := listen(ctx, socket)
	if err != nil {
		return refusal(err, errNotASocket)
	}
	nodeCtx, stopNode := context.WithCancel(context.WithoutCancel(ctx))
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		if err := logged.Run(nodeCtx); !errors.Is(err, context.Canceled) {
			log.Error("node stopped", "err", err)
		}
	}()
	log.Info("node ready", "pid", os.Getpid(), "node", id, "version", hello.Version, "commit", hello.Commit,
		"hash", hash, "socket", socket, "kept", kept.By, "unit", kept.Unit)
	err = srv.Serve(ctx, ln)
	stopNode()
	<-ran
	if err == nil {
		log.Info("node stopped serving", "cause", context.Cause(ctx))
	}
	return err
}

// tellTmux is survey, telling log which tmux the node's agents start in, or
// why none will do: as it is first asked, then each time its answer
// changes. One cut off, its handshake gone, tells nothing: it says only
// that each tmux didn't answer. user, the user's home, is written ~.
func tellTmux(survey func(context.Context) model.HostTmux, log *slog.Logger, user string) func(context.Context) model.HostTmux {
	var mu sync.Mutex
	var told model.HostTmux
	return func(ctx context.Context) model.HostTmux {
		t := survey(ctx)
		mu.Lock()
		defer mu.Unlock()
		if ctx.Err() != nil || t == told {
			return t
		}
		told = t
		switch {
		case !t.Starts:
			log.Warn("no tmux here will do for agents", "tmux", t.Version, "why", textutil.Tilde(t.Why, user))
		case t.Own != "":
			log.Info("agents start in attn's own tmux", "tmux", t.Version, "why", t.Own)
		default:
			log.Info("agents start in the system's tmux", "tmux", t.Version)
		}
		return t
	}
}

// ownCgroup is this process's cgroup on Linux; nothing elsewhere, which
// keptBy reads as a node no systemd unit keeps.
func ownCgroup() []byte {
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return nil
	}
	return b
}

// OpenNodeLog opens h's node.log for appending, rotating it first once
// past 10 MiB. The node logs there, whoever started it.
func OpenNodeLog(h home.Home) (*os.File, error) {
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		return nil, err
	}
	if err := rotateLog(h.NodeLog()); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(h.NodeLog(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open the node's log: %w", err)
	}
	return f, nil
}

// nodeID returns the home's node id, minted when a node first serves it
// and kept in node/id (0600). Two hosts reaching one node tell it apart by
// it, and its log is numbered by it. The caller holds the node's lock, so
// no one else mints it meanwhile.
func nodeID(h home.Home) (string, error) {
	if err := os.MkdirAll(h.NodeDir(), 0o700); err != nil {
		return "", fmt.Errorf("make the node's directory: %w", err)
	}
	return keptID(h.NodeIDFile(), "n-", servedID, "node")
}

// AttnID returns this attn's id, minted as the daemon first starts in the
// home and kept in its id file (0600). A host's node follows the attn that
// first acknowledges its log, by this id, and refuses others; a provider
// tells the machines this attn made by it.
func AttnID(h home.Home) (string, error) {
	return keptID(h.AttnIDFile(), "c-", attnIDs, "attn")
}

// keptID returns the id at path matching shape, or mints prefix plus 12
// hex characters there. A minted id is written whole beside path, then
// linked into place, which fails where another process kept one first:
// that one is read back, so two minting at once keep one id, and one
// stopped mid-write never leaves half an id. what names whose id it is.
func keptID(path, prefix string, shape *regexp.Regexp, what string) (string, error) {
	if id, err := readID(path, shape, what); !errors.Is(err, fs.ErrNotExist) {
		return id, err
	}
	raw := make([]byte, 6)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("mint the %s's id: %w", what, err)
	}
	id := prefix + hex.EncodeToString(raw)
	temp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return "", fmt.Errorf("keep the %s's id: %w", what, err)
	}
	_, werr := temp.WriteString(id + "\n")
	err = errors.Join(werr, temp.Close())
	if err == nil {
		err = os.Link(temp.Name(), path)
	}
	_ = os.Remove(temp.Name()) // linked or failed, it is done with; one left over is harmless
	switch {
	case errors.Is(err, fs.ErrExist):
		return readID(path, shape, what)
	case err != nil:
		return "", fmt.Errorf("keep the %s's id: %w", what, err)
	}
	return id, nil
}

// readID reads the id at path, which must match shape; fs.ErrNotExist
// where there is none.
func readID(path string, shape *regexp.Regexp, what string) (string, error) {
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", err
	case err != nil:
		return "", fmt.Errorf("read the %s's id: %w", what, err)
	}
	id := string(bytes.TrimSpace(b))
	if !shape.MatchString(id) {
		return "", fmt.Errorf("%s holds no %s id attn wrote; remove it, and attn mints another", path, what)
	}
	return id, nil
}
