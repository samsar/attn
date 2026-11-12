package wire

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/textutil"
)

// ErrRefused means the node answers but the Mac won't use it: another
// build of attn, an unsupported protocol, a node another host already
// reaches, or one whose log follows another attn.
var ErrRefused = errors.New("refused")

// Defaults for RemoteOptions.
const (
	defaultMinBackoff  = time.Second
	defaultMaxBackoff  = time.Minute
	defaultRefusedWait = time.Minute
	// callWait bounds calls that have no deadline of their own: the
	// handshake, a snapshot read, ServerGone.
	callWait = 10 * time.Second
	// maxWhyRunes caps why a host isn't connected; maxWordRunes caps each
	// one-word handshake field (machine, OS, hash, ...).
	maxWhyRunes  = 200
	maxWordRunes = 64
)

var servedID = regexp.MustCompile(`^n-[0-9a-f]{12}$`)

// Connection is a host's way in: Dial opens a stream to `attn node
// dial-stdio` there. A stream whose command can say why it ended
// (EndedBecause, once closed) reports that instead of the HTTP/2 error.
type Connection interface {
	Dial(ctx context.Context) (io.ReadWriteCloser, error)
}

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
	// Name is the host's name, Kind how it is reached, Conn its way in.
	Name string
	Kind model.HostKind
	Conn Connection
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
	// After a dropped stream the host is redialed after MinBackoff,
	// doubling up to MaxBackoff, and reset once it connected and caught
	// up; after a refused handshake, after RefusedWait. Zero means 1s, 60s
	// and 60s.
	MinBackoff, MaxBackoff, RefusedWait time.Duration
}

// Remote is a host's node reached over a stream, as a node.Node on the
// Mac. It keeps the latest snapshot and, for a node that keeps a log,
// catches up on the log (catchup.go). While the host doesn't answer, every
// call fails at once. Run keeps it connected; every other method is safe
// for concurrent use.
type Remote struct {
	opts    RemoteOptions
	log     *slog.Logger
	changed chan struct{} // cap 1, signalled after each snapshot read, record read and change of state
	rewatch chan struct{} // cap 1: SetWatched changed
	catch   chan struct{} // cap 1: the records held were taken, or a snapshot read outside the watch
	ackDue  chan struct{} // cap 1: the control plane committed more of the log
	reads   sync.Mutex    // one snapshot read at a time

	mu sync.Mutex
	// conn is the connection while the host answers, else nil. switched
	// is closed and replaced whenever conn changes.
	conn     *Conn
	switched chan struct{}
	snap     node.Snapshot
	state    model.HostState
	since    time.Time
	why      string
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
}

// NewRemote returns a Remote in the connecting state; Run connects it.
func NewRemote(opts RemoteOptions) *Remote {
	opts.MinBackoff = cmp.Or(opts.MinBackoff, defaultMinBackoff)
	opts.MaxBackoff = cmp.Or(opts.MaxBackoff, defaultMaxBackoff)
	opts.RefusedWait = cmp.Or(opts.RefusedWait, defaultRefusedWait)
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
		switched:  make(chan struct{}),
		state:     model.HostConnecting,
		since:     now,
		heldSince: now,
		why:       "connecting",
	}
}

func (r *Remote) Name() string { return r.opts.Name }

func (r *Remote) Status() model.Host {
	r.mu.Lock()
	defer r.mu.Unlock()
	h := model.Host{Name: r.opts.Name, Kind: r.opts.Kind, State: r.state, Since: r.since}
	if r.state != model.HostConnected {
		h.Why = r.why
	}
	if r.hello != nil {
		h.Node = &model.HostNode{
			ID: r.hello.Info.ID, Machine: r.hello.Info.Host, OS: r.hello.OS, Arch: r.hello.Arch,
			Version: r.hello.Version, Commit: r.hello.Commit, Hash: r.hello.Hash, SkewMS: r.skew.Milliseconds(),
		}
	}
	if r.gap != nil {
		gap := *r.gap
		h.Gap = &gap
	}
	return h
}

// Run keeps the host connected until ctx ends, redialing after a backoff
// whenever the stream drops. Only a host that connected and caught up
// resets the backoff, so a node that shakes hands and then always fails
// (an answer past its cap, a refused watch, a log page that never arrives)
// is dialed less and less often.
func (r *Remote) Run(ctx context.Context) error {
	backoff := r.opts.MinBackoff
	for {
		err := r.session(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if r.caughtUp() {
			backoff = r.opts.MinBackoff
		}
		wait := backoff
		if errors.Is(err, ErrRefused) {
			wait = r.opts.RefusedWait
			r.drop(model.HostRefused, err)
		} else {
			backoff = min(2*backoff, r.opts.MaxBackoff)
			r.drop(model.HostOffline, err)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// session dials the host once and follows its node until the stream
// drops or ctx ends, returning why it ended.
func (r *Remote) session(ctx context.Context) error {
	stream, err := r.opts.Conn.Dial(ctx)
	if err != nil {
		return err
	}
	conn, err := Connect(ctx, stream)
	if err != nil {
		return endedBecause(stream, err)
	}
	err = r.shake(ctx, conn)
	_ = conn.Close() // the stream is done, however it ended
	if errors.Is(err, ErrRefused) {
		return err
	}
	return endedBecause(stream, err)
}

// shake takes the node's handshake on conn, then follows the node until
// the stream drops.
func (r *Remote) shake(ctx context.Context, conn *Conn) error {
	hctx, cancel := context.WithTimeout(ctx, callWait)
	hello, err := conn.Hello(hctx)
	cancel()
	if err != nil {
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
// build, has a valid id, follows no other attn and no other host has
// claimed it. Status shows the node that answered either way.
func (r *Remote) accept(hello Hello) error {
	hello = cleaned(hello)
	r.mu.Lock()
	r.hello = &hello
	r.mu.Unlock()
	name := r.opts.Name
	switch {
	case hello.MinProto > Proto || hello.Proto < MinProto:
		return fmt.Errorf("%w: %s speaks /node/v%d to v%d, and this Mac v%d", ErrRefused, name, hello.MinProto, hello.Proto, Proto)
	case hello.Version != r.opts.Version || hello.Commit != r.opts.Commit:
		return fmt.Errorf("%w: %s runs attn %s (%s), this Mac %s (%s): /node/v0 needs the same build", ErrRefused, name,
			hello.Version, shortCommit(hello.Commit), r.opts.Version, shortCommit(r.opts.Commit))
	case !servedID.MatchString(hello.Info.ID):
		return fmt.Errorf("%w: %s's node has no id attn reads (%q)", ErrRefused, name, hello.Info.ID)
	case hello.Log != nil && hello.Log.Follows != "" && hello.Log.Follows != r.opts.Attn:
		return followedBy(name, hello.Log.Follows)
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

// cleaned strips control characters from the node's handshake fields and
// cuts each short, since they are shown and logged.
func cleaned(h Hello) Hello {
	words := []*string{&h.Version, &h.Commit, &h.Date, &h.Hash, &h.OS, &h.Arch, &h.Info.ID, &h.Info.Host}
	if h.Log != nil {
		log := *h.Log
		h.Log = &log
		words = append(words, &log.Epoch, &log.Follows)
	}
	for _, word := range words {
		*word = textutil.Clean(*word, maxWordRunes)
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

// followedBy returns the refusal for host's node whose log follows attn,
// with how to release it.
func followedBy(host, attn string) error {
	return fmt.Errorf("%w: %s's node follows another attn (%s); to follow it from this Mac, stop that node and remove node/log in its home",
		ErrRefused, host, textutil.Clean(attn, maxWordRunes))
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
	w, err := conn.Watch(ctx, r.isWatched())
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
			again, err := conn.Watch(ctx, r.isWatched())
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
		r.connChanged()
		r.log.Info("host connected")
	default:
		r.mu.Unlock()
		return nil
	}
	r.snap, r.skew = snap, t.Skew()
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
	was := r.state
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
	case state == model.HostOffline:
		r.since = r.heldSince
	case was != state:
		r.since = now
	}
	r.state, r.why, r.logs = state, why, logs{}
	r.mu.Unlock()
	switch {
	case was == model.HostConnected:
		r.log.Warn("host stopped answering", "why", why)
	case was != state:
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
	snap.Exits, snap.Prompts = maps.Clone(snap.Exits), maps.Clone(snap.Prompts)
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
// loop catch up on the log to it.
func (r *Remote) Refresh(ctx context.Context) error {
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
// id once. If ctx ends first it returns the run without its key, per the
// contract, which says nothing of whether it started.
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

// Send is never retried: a call whose answer was lost may have typed,
// which ErrMaybeTyped says and the prompt's hash settles. A host that
// doesn't answer typed nothing.
func (r *Remote) Send(ctx context.Context, run, text string) error {
	conn, err := r.current()
	if err != nil {
		return err
	}
	err = conn.Send(ctx, run, text)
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
