package wire

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/textutil"
)

var (
	// ErrRefused means the node answers but the Mac won't use it: another
	// build of attn, an unsupported protocol, a node another host already
	// reaches, or one whose log follows another attn.
	ErrRefused = errors.New("refused")
	// ErrNeedsYou means a connection can't reach its host without a person:
	// a login or host key ssh won't use by itself. The host is asked again
	// only after RemoteOptions.NeedsYouWait.
	ErrNeedsYou = errors.New("needs you")
	// ErrLogin means ssh can't log in to the host by itself, as it could
	// were it to ask you: for a password, a key's passphrase, a one-time
	// code. A failure that is one is ErrNeedsYou too.
	ErrLogin = errors.New("ssh can't log in by itself")
	// ErrTooManyKeys means the host cut ssh off as it offered one key after
	// another, before it could be let in or ask you: only a login that offers
	// none gets as far. A failure that is one is ErrLogin too.
	ErrTooManyKeys = errors.New("ssh offers the host more keys than it allows")
	// ErrKeyChanged means ssh refuses the host's key as another than the one
	// you trust: attn host key shows both, and replaces it where you say so. A
	// failure that is one is ErrNeedsYou too.
	ErrKeyChanged = errors.New("the host's key changed")
	// ErrNoAttn means attn isn't where a connection looks for it on its
	// host. A host attn puts itself on is repaired where its install says
	// attn was there; else it stays offline, saying so.
	ErrNoAttn = errors.New("attn isn't there")
	// ErrBusy means attn on this Mac is changing the host already (attn
	// host add, take or remove): an upgrade waits for it, the host offline
	// meanwhile.
	ErrBusy = errors.New("attn is changing this host already")
	// errUpgraded ends a session whose node was upgraded: the host is
	// dialed again at once.
	errUpgraded = errors.New("upgraded")
)

// Defaults for RemoteOptions.
const (
	defaultMinBackoff   = time.Second
	defaultMaxBackoff   = time.Minute
	defaultRefusedWait  = time.Minute
	defaultNeedsYouWait = 15 * time.Minute
	defaultUpgradeRetry = 10 * time.Minute
	// upgradeWait bounds an upgrade: a push of a build over a slow uplink,
	// its install, and the old node's stop.
	upgradeWait = 12 * time.Minute
	// callWait bounds calls that have no deadline of their own: the
	// handshake, a snapshot read, ServerGone.
	callWait = 10 * time.Second
	// freshFor is how recent a remote snapshot read must be for Refresh to
	// skip issuing another wire round-trip, matching local.Node.
	freshFor = 2 * time.Second
	// maxWhyRunes caps why a host isn't connected, what hooks wait for, and why
	// they may not run; maxWordRunes caps each one-word handshake field
	// (machine, OS, hash, ...).
	maxWhyRunes  = 200
	maxWordRunes = 64
)

var servedID = regexp.MustCompile(`^n-[0-9a-f]{12}$`)

// Connection is a host's way in: Dial opens a stream to `attn node
// dial-stdio` there, or declines with a *HeldError. A stream whose command
// can say why it ended (EndedBecause, once closed) reports that instead of
// the HTTP/2 error.
type Connection interface {
	Dial(ctx context.Context) (io.ReadWriteCloser, error)
}

// HeldError is a dial attn declines: the host isn't to be reached until
// Until closes (never, for a nil Until), for the reason Why gives. A
// session that ends in one, from its dial or from an upgrade's own calls,
// drops the host offline with Why, as any failed dial does, then waits for
// Until or Run's ctx, never the backoff, which it leaves as it was: a
// machine that isn't to be woken is dialed again only once that changes.
type HeldError struct {
	Why   string
	Until <-chan struct{}
}

func (e *HeldError) Error() string { return e.Why }

// Claims keeps two hosts from reaching the same node: a node belongs to
// the host that claimed it until Release.
type Claims interface {
	Claim(host, id string) error
	Release(host string)
}

// Positions reports where the control plane stands in each host's log:
// the last record of host's node it committed, ok false for none.
type Positions interface {
	Position(ctx context.Context, host string) (pos node.Position, ok bool, err error)
}

type RemoteOptions struct {
	// Name is the host's name, Kind how it is reached, Conn its way in, and
	// SSH an ssh host's destination, shown in Status, as are a provider
	// host's Provider and Machine, and MachineState, the machine's.
	Name         string
	Kind         model.HostKind
	Conn         Connection
	SSH          string
	Provider     string
	Machine      string
	MachineState model.MachineState
	// Takes is the ids of the harnesses this Mac takes from the host, told to
	// its node, which asks no other for its sign-in.
	Takes []string
	// Version and Commit are this Mac's build, which the node's must match.
	Version, Commit string
	// Claims may be nil, to claim nothing.
	Claims Claims
	// Attn is this Mac's attn id, used to ack a node's log; a node that
	// follows another attn refuses it. With nil Positions each node's log
	// is read from its present.
	Attn      string
	Positions Positions
	Log       *slog.Logger
	// Upgrade, for a host attn puts itself on, puts this Mac's build there,
	// reporting each step once it found an install of attn's to upgrade:
	// with it set, a node of another build is upgraded rather than
	// refused, if it follows this attn or none. Expect gives this Mac's
	// build for a node's system and architecture, its hash and path; ok is
	// false where it has none. An Upgrade that finds nothing of attn's to
	// upgrade returns ErrNoAttn, having reported no step.
	Upgrade func(ctx context.Context, step func(string)) error
	Expect  func(os, arch string) (hash, path string, ok bool)
	// PutsItself, where set, says whether attn puts itself on the host as
	// it was reached last: a provider's machine reached by a command isn't,
	// so its node is taken as an exec host's is, never upgraded. Unset,
	// attn puts itself on any host it has an Upgrade for.
	PutsItself func() bool
	// After a dropped stream the host is redialed after MinBackoff,
	// doubling up to MaxBackoff, and reset once it connected and caught
	// up; after a refused handshake, after RefusedWait; after a connection
	// that needs a person, or an Upgrade that found nothing of attn's
	// there (which attn host add puts right), after NeedsYouWait. A failed
	// upgrade isn't tried again for UpgradeRetry. Zero means 1s, 60s, 60s,
	// 15 minutes and 10 minutes.
	MinBackoff, MaxBackoff, RefusedWait, NeedsYouWait, UpgradeRetry time.Duration
}

// Remote is a host's node reached over a stream, as a node.Node on the
// Mac. It keeps the latest snapshot and, for a node that keeps a log,
// catches up on the log (catchup.go). While the host doesn't answer, every
// call fails at once. Run keeps it connected; every other method is safe
// for concurrent use.
type Remote struct {
	opts       RemoteOptions
	log        *slog.Logger
	changed    chan struct{} // cap 1, signalled after each snapshot read, record read and change of state
	rewatch    chan struct{} // cap 1: SetWatched changed
	catch      chan struct{} // cap 1: the records held were taken, or a snapshot read outside the watch
	ackDue     chan struct{} // cap 1: the control plane committed more of the log
	wake       chan struct{} // cap 1: Redial asked, while the host isn't connected
	reads      sync.Mutex    // one snapshot read at a time
	refreshing sync.Mutex    // coalesces concurrent Refresh calls

	mu sync.Mutex
	// conn is the connection while the host answers, else nil. switched
	// is closed and replaced whenever conn changes.
	conn     *Conn
	switched chan struct{}
	// snap is the node's last snapshot, asked for at snapRead by the wall
	// clock, which runs on while the Mac sleeps. snapAt is monotonic for
	// freshFor gating, and snapGen increments whenever the shown snapshot changes.
	snap     node.Snapshot
	snapRead time.Time
	snapAt   time.Time
	snapGen  uint64
	state    model.HostState
	since    time.Time
	why      string
	needs    needs  // what the last dial failed for the want of
	hello    *Hello // the last handshake, refused or not, cleaned
	skew     time.Duration
	watched  bool
	// heldSince is when the control plane last stopped being shown the
	// host's runs (or when attn began to reach it): the time its agents
	// show as offline since, including while a reconnected stream catches
	// up.
	heldSince time.Time
	// logs is the catch-up state on this connection; gap is the last gap
	// read in the log, kept until the next.
	logs logs
	gap  *model.HostGap
	// upgrade is the upgrade under way, or the last that failed; upgraded
	// is set once one succeeded, until the host connects.
	upgrade  *model.HostUpgrade
	upgraded bool
}

// needs is what only you can do for a dial that failed: log ssh in
// (ErrLogin), offering no key (ErrTooManyKeys), or replace the host's key
// (ErrKeyChanged).
type needs struct{ login, noKeys, newKey bool }

func needsOf(err error) needs {
	return needs{login: errors.Is(err, ErrLogin), noKeys: errors.Is(err, ErrTooManyKeys), newKey: errors.Is(err, ErrKeyChanged)}
}

// NewRemote returns a Remote in the connecting state; Run connects it.
func NewRemote(opts RemoteOptions) *Remote {
	opts.MinBackoff = cmp.Or(opts.MinBackoff, defaultMinBackoff)
	opts.MaxBackoff = cmp.Or(opts.MaxBackoff, defaultMaxBackoff)
	opts.RefusedWait = cmp.Or(opts.RefusedWait, defaultRefusedWait)
	opts.NeedsYouWait = cmp.Or(opts.NeedsYouWait, defaultNeedsYouWait)
	opts.UpgradeRetry = cmp.Or(opts.UpgradeRetry, defaultUpgradeRetry)
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	now := time.Now()
	return &Remote{
		opts:      opts,
		log:       opts.Log.With("host", opts.Name),
		changed:   make(chan struct{}, 1),
		rewatch:   make(chan struct{}, 1),
		catch:     make(chan struct{}, 1),
		ackDue:    make(chan struct{}, 1),
		wake:      make(chan struct{}, 1),
		switched:  make(chan struct{}),
		state:     model.HostConnecting,
		since:     now,
		heldSince: now,
		why:       "connecting",
	}
}

func (r *Remote) Name() string { return r.opts.Name }

// Connected reports whether the remote host is currently connected without
// cloning its full Status view.
func (r *Remote) Connected() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state == model.HostConnected
}

// MachineInfo returns the remote host's provider and machine state without
// cloning its full Status view.
func (r *Remote) MachineInfo() (string, model.MachineState, time.Time) {
	return r.opts.Provider, r.opts.MachineState, time.Time{}
}

// SnapGen returns a generation counter incremented whenever the shown snapshot
// changes.
func (r *Remote) SnapGen() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snapGen
}

func (r *Remote) Status() model.Host {
	r.mu.Lock()
	defer r.mu.Unlock()
	h := model.Host{Name: r.opts.Name, Kind: r.opts.Kind, State: r.state, Since: r.since, SSH: r.opts.SSH, Provider: r.opts.Provider,
		Machine: r.opts.Machine, MachineState: r.opts.MachineState}
	if r.state != model.HostConnected {
		h.Why, h.NeedsLogin, h.TooManyKeys, h.KeyChanged = r.why, r.needs.login, r.needs.noKeys, r.needs.newKey
	}
	if r.hello != nil {
		h.Node = &model.HostNode{
			ID: r.hello.Info.ID, Machine: r.hello.Info.Host, OS: r.hello.OS, Arch: r.hello.Arch,
			Version: r.hello.Version, Commit: r.hello.Commit, Hash: r.hello.Hash, SkewMS: r.skew.Milliseconds(),
		}
		h.Kept, h.Tmux, h.Home = r.hello.Kept, r.hello.Tmux, r.hello.Home
	}
	if r.state == model.HostConnected {
		h.Harnesses = r.harnesses()
	}
	if r.gap != nil {
		gap := *r.gap
		h.Gap = &gap
	}
	if r.upgrade != nil {
		upgrade := *r.upgrade
		h.Upgrade = &upgrade
	}
	return h
}

// harnesses is each harness the node's handshake names, as its last
// snapshot's health says, its words cleaned. Callers hold mu.
func (r *Remote) harnesses() []model.HostHarness {
	out := make([]model.HostHarness, 0, len(r.hello.Info.Harnesses))
	for _, hi := range r.hello.Info.Harnesses {
		health := r.snap.Health.Harness(hi.ID)
		hh := model.HostHarness{ID: hi.ID, Name: hi.Name, Version: textutil.Clean(health.Version, maxWordRunes),
			ServerVersion: textutil.Clean(health.ServerVersion, maxWordRunes), Missing: health.Missing(),
			Method: textutil.Clean(health.Method, maxWordRunes), Accounts: accounts(health.Accounts), Hooks: health.Hooks.Installed,
			HooksWaiting: textutil.Clean(health.Hooks.Waiting, maxWhyRunes), HooksUnsure: textutil.Clean(health.Hooks.Unsure, maxWhyRunes)}
		if health.SignedIn != nil {
			signedIn := *health.SignedIn
			hh.SignedIn = &signedIn
		}
		out = append(out, hh)
	}
	return out
}

// maxConnectedTo caps what a host's accounts are said to be connected to.
const maxConnectedTo = 32

// accounts is a, as a node said, its words cleaned; nil for none said.
func accounts(a *model.HostAccounts) *model.HostAccounts {
	if a == nil {
		return nil
	}
	out := &model.HostAccounts{Count: max(a.Count, 0)}
	for _, to := range a.To[:min(len(a.To), maxConnectedTo)] {
		if to = textutil.Clean(to, maxWordRunes); to != "" {
			out.To = append(out.To, to)
		}
	}
	return out
}

// Run keeps the host connected until ctx ends, redialing after a backoff
// whenever the stream drops. Only a host that connected and caught up
// resets the backoff, so a node that shakes hands and then always fails
// (an answer past its cap, a refused watch, a log page that never arrives)
// is dialed less and less often. A host whose node was just upgraded is
// dialed again at once, as is one waiting to be once Redial asks, and one
// held (HeldError) once its hold ends, whatever Redial asks.
func (r *Remote) Run(ctx context.Context) error {
	backoff := r.opts.MinBackoff
	for {
		drain(r.wake) // this dial is the one asked for
		dialed := time.Now()
		err := r.session(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if held, ok := errors.AsType[*HeldError](err); ok {
			r.drop(model.HostOffline, err)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-held.Until:
			}
			continue
		}
		if r.caughtUp() {
			backoff = r.opts.MinBackoff
		}
		wait := backoff
		switch {
		case errors.Is(err, errUpgraded):
			continue
		case errors.Is(err, ErrRefused):
			wait = r.opts.RefusedWait
			r.drop(model.HostRefused, err)
		case errors.Is(err, ErrNeedsYou), errors.Is(err, ErrNoAttn) && r.putsItself():
			wait = r.opts.NeedsYouWait
			r.drop(model.HostOffline, err)
		default:
			backoff = min(2*backoff, r.opts.MaxBackoff)
			r.drop(model.HostOffline, err)
		}
		if err := r.waitToDial(ctx, wait, dialed); err != nil {
			return err
		}
	}
}

// waitToDial waits out wait, or, once Redial asks, only until MinBackoff
// after the last dial began (dialed), so however often it asks, the host
// isn't dialed over and over.
func (r *Remote) waitToDial(ctx context.Context, wait time.Duration, dialed time.Time) error {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	case <-r.wake:
		timer.Reset(time.Until(dialed.Add(r.opts.MinBackoff)))
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Redial has Run dial the host at once where it waits to, as once you
// logged ssh in to it, though no sooner than MinBackoff after the last dial
// began. Asked while a dial is under way, it dials once more where that one
// fails; a connected host is left as it is.
func (r *Remote) Redial() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.conn == nil {
		signal(r.wake)
	}
}

// putsItself reports whether attn puts itself on the host as it was
// reached last: it has an Upgrade, and PutsItself, where set, says so.
func (r *Remote) putsItself() bool {
	return r.opts.Upgrade != nil && (r.opts.PutsItself == nil || r.opts.PutsItself())
}

// session dials the host once and follows its node until the stream
// drops or ctx ends, returning why it ended. A host attn puts itself on
// whose node is of another build, or missing, is upgraded instead.
func (r *Remote) session(ctx context.Context) error {
	stream, err := r.opts.Conn.Dial(ctx)
	if err != nil {
		if errors.Is(err, ErrNoAttn) && r.putsItself() {
			return r.upgradeNode(ctx, err)
		}
		return err
	}
	conn, err := Connect(ctx, stream)
	if err != nil {
		return endedBecause(stream, err)
	}
	err = r.shake(ctx, conn)
	_ = conn.Close() // the stream is done, however it ended
	switch {
	case errors.Is(err, errAnotherBuild):
		return r.upgradeNode(ctx, err)
	case errors.Is(err, ErrRefused):
		return err
	}
	return endedBecause(stream, err)
}

// errAnotherBuild means a host attn puts itself on runs a node it would
// upgrade: of another build, or with a handshake it can't read.
var errAnotherBuild = errors.New("its node is another build")

// shake takes the node's handshake on conn, then follows the node until
// the stream drops.
func (r *Remote) shake(ctx context.Context, conn *Conn) error {
	hctx, cancel := context.WithTimeout(ctx, callWait)
	hello, err := conn.Hello(hctx)
	cancel()
	if err != nil {
		if r.putsItself() && !errors.Is(err, ErrDropped) {
			return fmt.Errorf("%w: attn can't read its handshake: %w", errAnotherBuild, err)
		}
		return err
	}
	if err := r.accept(hello); err != nil {
		return err
	}
	defer r.release()
	if err := r.beginLog(ctx, cleaned(hello)); err != nil {
		return err
	}
	return r.follow(ctx, conn)
}

// accept accepts hello's node if it speaks this protocol, runs this Mac's
// build, has a valid id, is no other attn's (anothers) and no other host
// has claimed it. Status shows the node that answered either way. On a
// host attn puts itself on, a node of another build is to be upgraded
// (errAnotherBuild), unless it is another attn's.
func (r *Remote) accept(hello Hello) error {
	hello = cleaned(hello)
	r.mu.Lock()
	r.hello = &hello
	r.mu.Unlock()
	if r.putsItself() {
		if err := r.ours(hello); err != nil {
			return err
		}
	}
	name := r.opts.Name
	switch {
	case hello.MinProto > Proto || hello.Proto < MinProto:
		return fmt.Errorf("%w: %s speaks /node/v%d to v%d, and this machine v%d", ErrRefused, name, hello.MinProto, hello.Proto, Proto)
	case hello.Version != r.opts.Version || hello.Commit != r.opts.Commit:
		return fmt.Errorf("%w: %s runs attn %s (%s), this machine %s (%s): /node/v0 needs the same build", ErrRefused, name,
			hello.Version, shortCommit(hello.Commit), r.opts.Version, shortCommit(r.opts.Commit))
	case !servedID.MatchString(hello.Info.ID):
		return fmt.Errorf("%w: %s's node has no id attn reads (%q)", ErrRefused, name, hello.Info.ID)
	}
	if err := r.anothers(hello); err != nil {
		return err
	}
	if r.opts.Claims != nil {
		if err := r.opts.Claims.Claim(name, hello.Info.ID); err != nil {
			return fmt.Errorf("%w: %w", ErrRefused, err)
		}
	}
	r.log.Info("host's node answers", "node", hello.Info.ID, "version", hello.Version, "commit", hello.Commit,
		"hash", hello.Hash, "os", hello.OS, "arch", hello.Arch)
	return nil
}

// ours checks a node on a host attn puts itself on against this Mac's
// build for its system and architecture, by hash: another hash or
// protocol is upgraded, unless the node is another attn's (anothers). A
// node of the right hash but another version runs a Linux build left from
// another make build, which this daemon found as it started: refused, as
// pushing it again would change nothing. The remedy comes before the
// versions, which may be long, so the why's cut never takes it.
func (r *Remote) ours(hello Hello) error {
	name := r.opts.Name
	hash, path, ok := r.opts.Expect(hello.OS, hello.Arch)
	switch {
	case !ok:
		return fmt.Errorf("%w: %s's node runs on %s/%s, for which this machine has no build of attn", ErrRefused, name, hello.OS, hello.Arch)
	case hello.Hash == hash && hello.Proto == Proto && (hello.Version != r.opts.Version || hello.Commit != r.opts.Commit):
		return fmt.Errorf("%w: %s's node runs another make build's %s: make build writes both, then attn daemon restart (attn %s (%s) there, this machine's %s (%s))",
			ErrRefused, name, filepath.Base(path), hello.Version, shortCommit(hello.Commit), r.opts.Version, shortCommit(r.opts.Commit))
	case hello.Hash == hash && hello.Proto == Proto:
		return nil
	}
	if err := r.anothers(hello); err != nil {
		return err
	}
	return fmt.Errorf("%w: attn %s (%s), sha256 %s", errAnotherBuild, hello.Version, shortCommit(hello.Commit), shortHash(hello.Hash))
}

// anothers refuses hello's node if it is another attn's, as attn host add
// judges a host (hostinstall.Probe.Owner): the one its log follows, else,
// while no attn follows it, the one that installed it. Such a node is
// that attn's to follow and upgrade; two attns holding one would take
// turns at it.
func (r *Remote) anothers(hello Hello) error {
	switch attn, followed := hello.Owner(); {
	case attn == "" || attn == r.opts.Attn:
		return nil
	case followed:
		return r.followedBy(attn)
	default:
		return r.installedBy(attn)
	}
}

// upgradeNode puts this Mac's build on the host and returns errUpgraded
// once it is there. From the Upgrade's first step the host is upgrading,
// its agents offline; one that finds nothing of attn's to upgrade leaves
// the host as it was, saying nothing. One that failed isn't tried again
// for UpgradeRetry: the host is refused, saying so.
func (r *Remote) upgradeNode(ctx context.Context, cause error) error {
	if err := r.upgradeHeld(); err != nil {
		return err
	}
	r.mu.Lock()
	again := r.upgraded
	r.mu.Unlock()
	var err error
	if again {
		// An upgrade that succeeded left a node of another build, or none:
		// another would too, at every dial.
		r.beginUpgrade(cause)
		r.upgradeStep("starting the new node")
		err = fmt.Errorf("the node there is still another build after its upgrade (%s)", textutil.Clean(cause.Error(), maxWhyRunes))
	} else {
		begun := false
		step := func(s string) {
			if !begun {
				begun = true
				r.beginUpgrade(cause)
			}
			r.upgradeStep(s)
		}
		uctx, cancel := context.WithTimeout(ctx, upgradeWait)
		err = r.opts.Upgrade(uctx, step)
		cancel()
		if !begun && err != nil && !quiet(ctx, err) {
			r.beginUpgrade(cause)
		}
	}
	switch {
	case err == nil:
		r.mu.Lock()
		r.upgraded = true
		r.mu.Unlock()
		return errUpgraded
	case quiet(ctx, err):
		r.mu.Lock()
		r.upgrade = nil
		r.mu.Unlock()
		return err
	}
	why := textutil.Clean(err.Error(), maxWhyRunes)
	r.mu.Lock()
	r.upgrade.Failed, r.upgrade.Since = why, time.Now()
	step := r.upgrade.Step
	r.mu.Unlock()
	r.log.Warn("upgrading attn on the host failed", "step", step, "why", why)
	return fmt.Errorf("%w: upgrading attn on %s failed %s: %s", ErrRefused, r.opts.Name, step, why)
}

// quiet reports whether an upgrade's err leaves the host to Run's usual
// handling, no failure of its own: ctx ended, nothing of attn's there, a
// login that needs you, another change of the host under way, or a host
// held, which an upgrade's own calls mustn't wake.
func quiet(ctx context.Context, err error) bool {
	_, held := errors.AsType[*HeldError](err)
	return ctx.Err() != nil || errors.Is(err, ErrNoAttn) || errors.Is(err, ErrNeedsYou) || errors.Is(err, ErrBusy) || held
}

// upgradeHeld refuses an upgrade within UpgradeRetry of one that failed.
func (r *Remote) upgradeHeld() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	u := r.upgrade
	if u == nil || u.Failed == "" || time.Since(u.Since) >= r.opts.UpgradeRetry {
		return nil
	}
	return fmt.Errorf("%w: upgrading attn on %s failed %s: %s; attn tries again at %s", ErrRefused, r.opts.Name, u.Step, u.Failed,
		u.Since.Add(r.opts.UpgradeRetry).Local().Format(time.TimeOnly))
}

// beginUpgrade marks the host upgrading, saying why: its runs are held
// offline, as in any drop.
func (r *Remote) beginUpgrade(cause error) {
	r.log.Info("upgrading attn on the host", "why", textutil.Clean(cause.Error(), maxWhyRunes))
	r.drop(model.HostUpgrading, errors.New("upgrading attn there"))
	r.mu.Lock()
	r.upgrade = &model.HostUpgrade{To: r.opts.Version + " (" + shortCommit(r.opts.Commit) + ")", Step: "looking at the host", Since: time.Now()}
	r.mu.Unlock()
	signal(r.changed)
}

// upgradeStep records the step an upgrade is on.
func (r *Remote) upgradeStep(step string) {
	r.mu.Lock()
	if r.upgrade != nil {
		r.upgrade.Step = textutil.Clean(step, maxWhyRunes)
	}
	r.mu.Unlock()
	signal(r.changed)
}

// cleaned strips control characters from the node's handshake fields and
// cuts each short, since they are shown and logged.
func cleaned(h Hello) Hello {
	words := []*string{&h.Version, &h.Commit, &h.Date, &h.Hash, &h.OS, &h.Arch, &h.Info.ID, &h.Info.Host, &h.InstalledBy}
	if h.Home = textutil.Clean(h.Home, maxWhyRunes); !filepath.IsAbs(h.Home) {
		h.Home = ""
	}
	if h.Log != nil {
		log := *h.Log
		h.Log = &log
		words = append(words, &log.Epoch, &log.Follows)
	}
	for _, word := range words {
		*word = textutil.Clean(*word, maxWordRunes)
	}
	if h.Kept != nil {
		h.Kept = &model.HostKept{By: textutil.Clean(h.Kept.By, maxWordRunes), Unit: textutil.Clean(h.Kept.Unit, maxWordRunes)}
	}
	if h.Tmux != nil {
		h.Tmux = &model.HostTmux{Version: textutil.Clean(h.Tmux.Version, maxWordRunes), Starts: h.Tmux.Starts, Why: textutil.Clean(h.Tmux.Why, maxWhyRunes),
			Own: textutil.Clean(h.Tmux.Own, maxWhyRunes)}
	}
	if len(h.Info.Harnesses) > maxHarnesses {
		// A node names the harnesses it runs, a handful; the rest is not a
		// handshake attn copies and reallocates on every status.
		h.Info.Harnesses = h.Info.Harnesses[:maxHarnesses]
	}
	if len(h.Info.Harnesses) > 0 {
		harnesses := make([]node.HarnessInfo, len(h.Info.Harnesses))
		for i, hh := range h.Info.Harnesses {
			hh.ID = textutil.Clean(hh.ID, maxWordRunes)
			hh.Name = textutil.Clean(hh.Name, maxWordRunes)
			caps := make([]string, len(hh.Capabilities))
			for j, c := range hh.Capabilities {
				caps[j] = textutil.Clean(c, maxWordRunes)
			}
			hh.Capabilities = caps
			harnesses[i] = hh
		}
		h.Info.Harnesses = harnesses
	}
	return h
}

// followedBy returns the refusal for the host's node whose log follows
// attn, with how to release it: attn host take for a host attn puts
// itself on, else by hand.
func (r *Remote) followedBy(attn string) error {
	how := "to follow it from this machine, stop that node and remove node/log in its home"
	if r.putsItself() {
		how = "attn host take " + r.opts.Name + " follows it from this machine"
	}
	return fmt.Errorf("%w: %s's node follows another attn (%s); %s", ErrRefused, r.opts.Name, textutil.Clean(attn, maxWordRunes), how)
}

// installedBy returns the refusal for the host's node that attn installed
// and no attn follows yet, in attn host add's words, with how to take it:
// attn host take for a host attn puts itself on, else by hand.
func (r *Remote) installedBy(attn string) error {
	how := "to follow it from this machine, stop that node and remove node/log and node/install.json in its home"
	if r.putsItself() {
		how = "attn host take " + r.opts.Name + " follows it from this machine"
	}
	return fmt.Errorf("%w: %s runs a node another attn put there (%s), which no attn follows yet: %s", ErrRefused, r.opts.Name, textutil.Clean(attn, maxWordRunes), how)
}

// release releases the node's claim for another host to take.
func (r *Remote) release() {
	if r.opts.Claims != nil {
		r.opts.Claims.Release(r.opts.Name)
	}
}

// follow reads the node's snapshot on each watch signal (the first marks
// the host connected) and catches up on its log, until the stream drops
// or ctx ends. It also acks the control plane's commits, and reopens the
// watch when SetWatched changes.
func (r *Remote) follow(ctx context.Context, conn *Conn) error {
	w, err := conn.Watch(ctx, r.isWatched(), r.opts.Takes)
	if err != nil {
		return err
	}
	// Closing an already closed watch is a no-op.
	defer func() { w.Close() }()
	// ack is armed while an ack waits out ackEvery since the last.
	ack := time.NewTimer(time.Hour)
	ack.Stop()
	defer ack.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-conn.Lost():
			return fmt.Errorf("%w: the connection was lost", ErrDropped)
		case <-w.Ended():
			return w.Err()
		case <-r.rewatch:
			w.Close()
			again, err := conn.Watch(ctx, r.isWatched(), r.opts.Takes)
			if err != nil {
				return err
			}
			w = again
		case <-w.Changed():
			if err := r.read(ctx, conn, true); err != nil {
				return err
			}
			err = r.catchUp(ctx, conn)
		case <-r.catch:
			err = r.catchUp(ctx, conn)
		case <-r.ackDue:
			err = r.acknowledge(ctx, conn, ack)
		case <-ack.C:
			err = r.acknowledge(ctx, conn, ack)
		}
		if err != nil {
			return err
		}
	}
}

// read reads and keeps the node's snapshot and clock skew if conn is the
// host's connection. With connect (the follow loop's first read), it makes
// conn the host's connection. A read on a since-dropped connection keeps
// nothing.
func (r *Remote) read(ctx context.Context, conn *Conn, connect bool) error {
	r.reads.Lock()
	defer r.reads.Unlock()
	ctx, cancel := context.WithTimeout(ctx, callWait)
	defer cancel()
	snap, t, err := conn.Snapshot(ctx)
	if err != nil {
		return err
	}
	r.mu.Lock()
	switch {
	case r.conn == conn:
	case connect:
		r.conn, r.state, r.since, r.why = conn, model.HostConnected, time.Now(), ""
		r.needs, r.upgrade, r.upgraded = needs{}, nil, false
		drain(r.wake)
		r.connChanged()
		r.log.Info("host connected")
	default:
		r.mu.Unlock()
		return nil
	}
	r.snap, r.snapRead, r.snapAt, r.skew = snap, t.Sent.Round(0), time.Now(), t.Skew()
	r.snapGen++
	r.updateShown()
	r.mu.Unlock()
	signal(r.changed)
	return nil
}

// drop marks the host offline or refused, err saying why, and discards
// the catch-up state. An offline host is offline since its runs were last
// shown, so the time holds across repeated failures and across a stream
// that drops again while catching up.
func (r *Remote) drop(state model.HostState, err error) {
	why := "it stopped answering"
	if err != nil {
		why = textutil.Clean(err.Error(), maxWhyRunes)
	}
	r.mu.Lock()
	was, asked, asks := r.state, r.needs, needsOf(err)
	if r.conn != nil {
		r.conn = nil
		r.connChanged()
	}
	r.endPassed()
	now := time.Now()
	if was == model.HostConnected && (!r.logs.on || r.logs.shown != nil) {
		r.heldSince = now
	}
	switch {
	case state == model.HostOffline, state == model.HostUpgrading:
		r.since = r.heldSince
	case was != state:
		r.since = now
	}
	r.state, r.why, r.needs, r.logs = state, why, asks, logs{}
	if r.upgrade != nil && r.upgrade.Failed == "" && state != model.HostUpgrading {
		r.upgrade, r.upgraded = nil, false
	}
	r.mu.Unlock()
	switch {
	case was == model.HostConnected:
		r.log.Warn("host stopped answering", "why", why)
	case was != state, asks != asked && asks != needs{}:
		r.log.Warn("host isn't answering", "state", state, "why", why)
	default:
		r.log.Debug("host still isn't answering", "state", state, "why", why)
	}
	signal(r.changed)
}

// connChanged wakes whoever waits for a new connection. Callers hold mu.
func (r *Remote) connChanged() {
	close(r.switched)
	r.switched = make(chan struct{})
}

// caughtUp reports whether the host is connected and, for a node that
// keeps a log, has caught up on it on this connection.
func (r *Remote) caughtUp() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.conn != nil && (!r.logs.on || r.logs.caughtUp)
}

func (r *Remote) isWatched() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.watched
}

// current returns the connection while the host answers, or a
// node.ErrNotAnswering worded as its agents' detail shows it.
func (r *Remote) current() (*Conn, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.conn != nil {
		return r.conn, nil
	}
	return nil, unanswered(fmt.Sprintf("%s offline since %s (%s)", r.opts.Name, r.since.Local().Format(time.TimeOnly), r.why))
}

// next waits for the host's next connection after old, or ctx's end.
func (r *Remote) next(ctx context.Context, old *Conn) (*Conn, error) {
	for {
		r.mu.Lock()
		conn, switched := r.conn, r.switched
		r.mu.Unlock()
		if conn != nil && conn != old {
			return conn, nil
		}
		select {
		case <-switched:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// retried runs call, and once more on the next connection if the stream
// drops under it while ctx lasts. Only for calls the node makes idempotent
// (a start per run id, an end per run key).
func (r *Remote) retried(ctx context.Context, call func(*Conn) error) error {
	conn, err := r.current()
	if err != nil {
		return err
	}
	if err = call(conn); !errors.Is(err, ErrDropped) || ctx.Err() != nil {
		return err
	}
	r.log.Info("the stream dropped under a call; asking again once it answers", "err", err)
	if conn, err = r.next(ctx, conn); err != nil {
		return fmt.Errorf("%w: it didn't answer again: %w", ErrDropped, err)
	}
	return call(conn)
}

// Info is the Info from the last handshake, refused or not; zero before
// any.
func (r *Remote) Info() node.Info {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hello == nil {
		return node.Info{}
	}
	return r.hello.Info
}

// Snapshot returns a copy of the node's view as last read, from the last
// time the host answered.
func (r *Remote) Snapshot() node.Snapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	return copied(r.snap)
}

// copied returns snap with its slices and maps cloned.
func copied(snap node.Snapshot) node.Snapshot {
	snap.Runs, snap.Usage, snap.Health.Harnesses = slices.Clone(snap.Runs), slices.Clone(snap.Usage), slices.Clone(snap.Health.Harnesses)
	snap.Exits, snap.Prompts, snap.Replies = maps.Clone(snap.Exits), maps.Clone(snap.Prompts), maps.Clone(snap.Replies)
	snap.Unseen = slices.Clone(snap.Unseen)
	return snap
}

func (r *Remote) Changed() <-chan struct{} { return r.changed }

// SetWatched reopens the node's watch when whether a client watches
// changes.
func (r *Remote) SetWatched(watched bool) {
	r.mu.Lock()
	changed := r.watched != watched
	r.watched = watched
	r.mu.Unlock()
	if changed {
		signal(r.rewatch)
	}
}

// Ingest does nothing: hooks reach a node on its own host.
func (*Remote) Ingest(model.HookEvent) {}

// Refresh has the node observe, rereads its snapshot, and has the follow
// loop catch up on the log to it. If a snapshot was read within freshFor,
// it returns at once; concurrent callers coalesce through refreshing.
func (r *Remote) Refresh(ctx context.Context) error {
	if r.isFresh() {
		return nil
	}
	r.refreshing.Lock()
	defer r.refreshing.Unlock()
	if r.isFresh() {
		return nil
	}
	conn, err := r.current()
	if err != nil {
		return err
	}
	if err := conn.Refresh(ctx); err != nil {
		return err
	}
	if err := r.read(ctx, conn, false); err != nil {
		return err
	}
	signal(r.catch)
	return nil
}

func (r *Remote) isFresh() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.conn != nil && !r.snapAt.IsZero() && time.Since(r.snapAt) < freshFor
}

// AskSignIn has the node ask harness, by id, whether it is signed in now, and
// rereads its snapshot, for Status to say the answer.
func (r *Remote) AskSignIn(ctx context.Context, harness string) error {
	conn, err := r.current()
	if err != nil {
		return err
	}
	if err := conn.AskSignIn(ctx, harness); err != nil {
		return err
	}
	if err := r.read(ctx, conn, false); err != nil {
		return err
	}
	signal(r.catch)
	return nil
}

func (r *Remote) Process(ctx context.Context, run string) (model.Process, error) {
	conn, err := r.current()
	if err != nil {
		return model.Process{}, err
	}
	return conn.Process(ctx, run)
}

func (r *Remote) Transcript(ctx context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	conn, err := r.current()
	if err != nil {
		return model.Transcript{}, err
	}
	return conn.Transcript(ctx, q)
}

func (r *Remote) Search(ctx context.Context, q node.SearchQuery) (model.Matches, error) {
	conn, err := r.current()
	if err != nil {
		return model.Matches{}, err
	}
	return conn.Search(ctx, q)
}

func (r *Remote) Spoken(ctx context.Context, q node.SpokenQuery) (node.SpokenList, error) {
	conn, err := r.current()
	if err != nil {
		return node.SpokenList{}, err
	}
	return conn.Spoken(ctx, q)
}

func (r *Remote) ReadSaid(ctx context.Context, q node.SaidQuery, take func(node.SaidPart) error) error {
	conn, err := r.current()
	if err != nil {
		return err
	}
	return conn.ReadSaid(ctx, q, take)
}

func (r *Remote) Work(ctx context.Context, q node.WorkQuery) (model.Work, error) {
	conn, err := r.current()
	if err != nil {
		return model.Work{}, err
	}
	return conn.Work(ctx, q)
}

func (r *Remote) Facts(ctx context.Context, q node.FactsQuery) (model.Facts, error) {
	conn, err := r.current()
	if err != nil {
		return model.Facts{}, err
	}
	return conn.Facts(ctx, q)
}

// Start is retried once if the stream drops, since the node starts a run
// id once. The node answers a little before ctx ends, with the run as far as
// it is; an answer lost all the same returns the run with neither key nor
// server, which says nothing of whether it started.
func (r *Remote) Start(ctx context.Context, spec node.RunSpec) (node.Started, error) {
	var s node.Started
	err := r.retried(ctx, func(c *Conn) error {
		var err error
		s, err = c.Start(ctx, spec)
		return err
	})
	return keyless(ctx, spec.ID, s, err)
}

// Restart is retried and answered like Start.
func (r *Remote) Restart(ctx context.Context, spec node.RestartSpec) (node.Started, error) {
	var s node.Started
	err := r.retried(ctx, func(c *Conn) error {
		var err error
		s, err = c.Restart(ctx, spec)
		return err
	})
	return keyless(ctx, spec.ID, s, err)
}

// keyless returns s and err, or the run without its key when ctx ended
// before the answer came.
func keyless(ctx context.Context, id string, s node.Started, err error) (node.Started, error) {
	if errors.Is(err, ErrDropped) && ctx.Err() != nil {
		return node.Started{ID: id}, nil //nolint:nilerr // the contract's answer to a start whose ctx ends first
	}
	return s, err
}

// End is retried once if the stream drops; ending an ended process
// returns nil.
func (r *Remote) End(ctx context.Context, run string) error {
	return r.retried(ctx, func(c *Conn) error { return c.End(ctx, run) })
}

func (r *Remote) LeftBehind(ctx context.Context, run string, env []string) ([]string, error) {
	conn, err := r.current()
	if err != nil {
		return nil, err
	}
	return conn.LeftBehind(ctx, run, env)
}

// Interrupt is never retried: a turn stopped whose answer was lost would
// read as one that wasn't running.
func (r *Remote) Interrupt(ctx context.Context, spec node.InterruptSpec) (bool, error) {
	conn, err := r.current()
	if err != nil {
		return false, err
	}
	return conn.Interrupt(ctx, spec)
}

// Send is never retried: a call whose answer was lost may have typed,
// which ErrMaybeTyped says and the prompt's hash settles, or, for one put on a
// queue, the node's next snapshot. A host that doesn't answer typed nothing.
func (r *Remote) Send(ctx context.Context, run string, reply node.Reply) error {
	conn, err := r.current()
	if err != nil {
		return err
	}
	err = conn.Send(ctx, run, reply)
	if _, answered := errors.AsType[*Error](err); err != nil && !answered {
		return fmt.Errorf("%w: its answer was lost: %w", node.ErrMaybeTyped, err)
	}
	return err
}

func (r *Remote) Stop(ctx context.Context, run string) error {
	conn, err := r.current()
	if err != nil {
		return err
	}
	return conn.Stop(ctx, run)
}

func (r *Remote) Hint(ctx context.Context, hints map[string]string) error {
	conn, err := r.current()
	if err != nil {
		return err
	}
	return conn.Hint(ctx, hints)
}

func (r *Remote) StatusLines(ctx context.Context, setting model.StatusLine, view model.View) error {
	conn, err := r.current()
	if err != nil {
		return err
	}
	return conn.StatusLines(ctx, setting, view)
}

func (r *Remote) Hosting(ctx context.Context) (node.Hosting, error) {
	conn, err := r.current()
	if err != nil {
		return node.Hosting{}, err
	}
	return conn.Hosting(ctx)
}

func (r *Remote) ServerGone(server string) (bool, error) {
	conn, err := r.current()
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), callWait)
	defer cancel()
	return conn.ServerGone(ctx, server)
}

func (r *Remote) EndIdle(ctx context.Context) (bool, error) {
	conn, err := r.current()
	if err != nil {
		return false, err
	}
	return conn.EndIdle(ctx)
}

// endedBecause returns why stream's command ended, when it can say,
// instead of err: an exec connection's exit and last stderr lines say
// more than a broken pipe.
func endedBecause(stream io.ReadWriteCloser, err error) error {
	e, ok := stream.(interface{ EndedBecause() error })
	if !ok {
		return err
	}
	if closeErr := stream.Close(); closeErr != nil && err == nil {
		err = closeErr
	}
	if why := e.EndedBecause(); why != nil {
		return why
	}
	return err
}

// shortCommit returns the first seven characters of a commit.
func shortCommit(c string) string {
	if len(c) > 7 {
		return c[:7]
	}
	return c
}

// shortHash returns the first sixteen characters of a hash.
func shortHash(h string) string {
	if len(h) > 16 {
		return h[:16]
	}
	return h
}
