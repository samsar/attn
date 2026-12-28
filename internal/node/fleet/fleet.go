// Package fleet presents the local node and every remote host in
// config.yaml (reached over internal/node/wire) as one node.Node. Its
// snapshot holds every host's runs, keyed by host, and each call goes to
// the node of the run it names.
package fleet

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// madeByANode matches the run keys a node makes: a process's
// (node.ProcessKey), a background job's, an OpenCode session's and that of a
// thread of Codex's server. Any other key from a host is dropped. madeRunID matches the run ids attn makes (state.RunID); a host's
// run with any other is shown as one attn doesn't host.
var (
	madeByANode = regexp.MustCompile(`^(pid:[0-9]+:-?[0-9]+|bg:[A-Za-z0-9_-]{1,64}|opencode:ses_[A-Za-z0-9_]{1,100}|codex:[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12})$`)
	madeRunID   = regexp.MustCompile(`^r-[0-9a-f]{12}$`)
)

// hostRefreshWait bounds how long Refresh waits on a host. A host's view
// arrives on its watch anyway, so a slow or frozen host must not delay a
// read of this Mac's agents.
const hostRefreshWait = 500 * time.Millisecond

// Member is a remote host in the fleet: its node, name and connection
// status.
type Member interface {
	node.Node
	Name() string
	Status() model.Host
}

// hostState is an optional fast path on Member (implemented by wire.Remote and
// machineHost) that avoids cloning the full Status view when Fleet only needs
// connection or machine state.
type hostState interface {
	Connected() bool
	MachineInfo() (provider string, state model.MachineState, since time.Time)
}

// snapGenner is an optional fast path on Member reporting a monotonic
// generation counter for its shown snapshot so Fleet can cache sanitized runs.
type snapGenner interface {
	SnapGen() uint64
}

type cachedNamed struct {
	gen  uint64
	runs []node.Run
}

// logReader is a member that reads its node's log (wire.Remote). Shown's
// snapshot is held back until every record before it has been taken, so
// the board is never ahead of the log.
type logReader interface {
	Shown() (node.Host, node.Snapshot)
	Pending() []node.HostRecord
	Took(seq uint64)
	Refused(seq uint64, err error)
	Committed(pos node.Position)
}

// Fleet is the local node plus its remote hosts. Call Hold for every host
// before Run. Use Replace and Unhold for live changes, serializing
// changes to the same name.
type Fleet struct {
	local node.Node
	self  model.Host
	// takes is the ids of the harnesses attn takes from a host, those this Mac's
	// node runs unless Take says fewer: nothing of any other, one switched off
	// here included.
	takes   []string
	members []Member
	byName  map[string]Member
	log     *slog.Logger
	changed chan struct{} // cap 1; signalled when any node's Changed fires

	mu      sync.Mutex
	workers map[string]worker
	running *sync.WaitGroup
	ctx     context.Context
	watched bool
	// claims maps node id to the host that reaches it; known, node id to
	// the host attn.db reads its log through; odd records the dropped run
	// keys already logged, by host; namedCache caches sanitized remote runs by
	// host and snapshot generation.
	claims     map[string]string
	known      map[string]string
	odd        map[string]bool
	namedCache map[string]cachedNamed
}

// New returns a fleet of just the local node, which GET /v1/hosts shows
// as self.
func New(local node.Node, self model.Host, log *slog.Logger) *Fleet {
	return &Fleet{
		local: local, self: self, takes: local.Info().HarnessIDs(), byName: map[string]Member{}, log: log,
		changed: make(chan struct{}, 1), claims: map[string]string{}, known: map[string]string{}, odd: map[string]bool{},
		namedCache: map[string]cachedNamed{},
	}
}

// Take has attn take from hosts the harnesses ids alone. Call it before Run.
func (f *Fleet) Take(ids []string) { f.takes = ids }

// Know records that attn.db reads node id's log through host: of two
// hosts that reach that node, host keeps it. Call it before Run.
func (f *Fleet) Know(host, id string) {
	f.known[id] = host
}

// Hold adds m to the fleet. Call it before Run.
func (f *Fleet) Hold(m Member) {
	f.members = append(f.members, m)
	f.byName[m.Name()] = m
}

// Membership is published as immutable slices. No fleet lock is held
// across calls to a node, including shutdown.
type worker struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func (f *Fleet) current() []Member {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.members
}

func (f *Fleet) member(name string) (Member, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.byName[name]
	return m, ok
}

// Replace switches one host without ever publishing a fleet missing that
// host. Stop the old dial loop before building the new connection. The
// caller serializes membership changes for the same name.
func (f *Fleet) Replace(name string, build func() Member) {
	f.mu.Lock()
	old, started := f.workers[name]
	f.mu.Unlock()
	if started {
		old.cancel()
		<-old.done
	}
	m := build()
	// Initialize the private member outside the fleet lock. If the watch
	// state changed meanwhile, catch up before publishing it.
	watched := false
	f.mu.Lock()
	for watched != f.watched {
		watched = f.watched
		f.mu.Unlock()
		m.SetWatched(watched)
		f.mu.Lock()
	}
	defer f.mu.Unlock()
	members := slices.Clone(f.members)
	if i := slices.IndexFunc(members, func(x Member) bool { return x.Name() == name }); i >= 0 {
		members[i] = m
	} else {
		members = append(members, m)
	}
	f.members, f.byName[name] = members, m
	delete(f.namedCache, name)
	f.clearOddLocked(name)
	if f.running != nil {
		f.startLocked(m)
	}
	select {
	case f.changed <- struct{}{}:
	default:
	}
}

// Unhold stops routing to a removed host and waits for its dial loop to
// stop before the caller closes the SSH master. Repeated calls wait too.
func (f *Fleet) Unhold(ctx context.Context, name string) error {
	f.mu.Lock()
	if _, ok := f.byName[name]; ok {
		delete(f.byName, name)
		delete(f.namedCache, name)
		f.clearOddLocked(name)
		f.members = slices.DeleteFunc(slices.Clone(f.members), func(m Member) bool { return m.Name() == name })
	}
	w, started := f.workers[name]
	f.mu.Unlock()
	if started {
		w.cancel()
		select {
		case <-w.done:
			f.mu.Lock()
			delete(f.workers, name)
			f.mu.Unlock()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	select {
	case f.changed <- struct{}{}:
	default:
	}
	return nil
}

// Claim assigns node id to host, unless another host already reaches it,
// or is the one attn.db reads its log through (Know): a node belongs to
// one host so its runs show on the board once.
func (f *Fleet) Claim(host, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if other, ok := f.claims[id]; ok && other != host {
		return fmt.Errorf("%s reaches the node %s already, which %s reaches too: a node is one host's", other, id, host)
	}
	if other, ok := f.known[id]; ok && other != host && f.byName[other] != nil {
		return fmt.Errorf("%s reaches the node %s, which %s reaches too: a node is one host's, and attn follows it as %s", other, id, host, other)
	}
	f.claims[id] = host
	return nil
}

// Release drops host's claim.
func (f *Fleet) Release(host string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	maps.DeleteFunc(f.claims, func(_, h string) bool { return h == host })
}

// For returns host's node, including the local one; false for an
// unknown host.
func (f *Fleet) For(host string) (node.Node, bool) {
	if host == model.HostLocal {
		return f.local, true
	}
	m, ok := f.member(host)
	return m, ok
}

// Hosts returns every host, local first, as GET /v1/hosts shows them, each
// with the harnesses attn takes from it.
func (f *Fleet) Hosts() []model.Host {
	members := f.current()
	hosts := make([]model.Host, 0, 1+len(members))
	hosts = append(hosts, f.self)
	for _, m := range members {
		h := m.Status()
		h.Harnesses = slices.DeleteFunc(slices.Clone(h.Harnesses), func(hh model.HostHarness) bool { return !slices.Contains(f.takes, hh.ID) })
		hosts = append(hosts, h)
	}
	return hosts
}

// taken is those of ids that attn takes from a host.
func (f *Fleet) taken(ids []string) []string {
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !slices.Contains(f.takes, id) })
}

// Info returns the local node's handshake.
func (f *Fleet) Info() node.Info { return f.local.Info() }

// Snapshot returns the local node's snapshot plus the runs of every
// answering host, keys and run ids named with the host's prefix, so a
// call naming one goes to that host. Health and usage are the local
// node's. A host with a log answers only once its pending records have
// been taken, so its runs are never ahead of them. Each host is shown with
// the harnesses attn takes from it alone.
func (f *Fleet) Snapshot() node.Snapshot {
	snap := f.local.Snapshot()
	snap.Exits, snap.Prompts, snap.Replies = maps.Clone(snap.Exits), maps.Clone(snap.Prompts), maps.Clone(snap.Replies)
	if snap.Exits == nil {
		snap.Exits = map[string]model.Exit{}
	}
	if snap.Prompts == nil {
		snap.Prompts = map[string][]node.Prompt{}
	}
	if snap.Replies == nil {
		snap.Replies = map[string][]node.ReplyEnd{}
	}
	for _, m := range f.current() {
		h, theirs := f.shown(m)
		if h.Answering {
			snap.Runs = append(snap.Runs, f.namedMember(m, theirs.Runs)...)
			f.exitsOn(m.Name(), theirs.Exits, snap.Exits)
			for key, prompts := range theirs.Prompts {
				if f.made(m.Name(), key) {
					snap.Prompts[node.OnHost(m.Name(), key)] = prompts
				}
			}
			for key, ends := range theirs.Replies {
				if f.made(m.Name(), key) {
					snap.Replies[node.OnHost(m.Name(), key)] = ends
				}
			}
		}
		snap.Hosts = append(snap.Hosts, h)
	}
	return snap
}

// shown returns m's host view and, while it answers, its snapshot, from
// its log reader if it has one, else from its status and Snapshot. Its
// provider and machine are always its status's: a member that wraps a log
// reader may know the machine where the reader doesn't. Its harnesses are
// those attn takes from it.
func (f *Fleet) shown(m Member) (node.Host, node.Snapshot) {
	if l, ok := m.(logReader); ok {
		h, theirs := l.Shown()
		h.Harnesses, h.Queues, h.Replying, h.StaleIn = f.taken(h.Harnesses), f.taken(h.Queues), f.taken(h.Replying), f.taken(h.StaleIn)
		h.Hooked, h.Unhooked = f.taken(h.Hooked), f.unhooked(h.Unhooked)
		h.Unseen = f.unseenOn(m.Name(), theirs.Unseen)
		if hs, ok := m.(hostState); ok {
			h.Provider, h.Machine, h.MachineSince = hs.MachineInfo()
		} else {
			st := m.Status()
			h.Provider, h.Machine, h.MachineSince = st.Provider, st.MachineState, st.MachineSince
		}
		return h, theirs
	}
	st := m.Status()
	h := node.Host{Name: m.Name(), Answering: st.State == model.HostConnected, Since: st.Since, Why: st.Why, Provider: st.Provider,
		Machine: st.MachineState, MachineSince: st.MachineSince}
	if !h.Answering {
		return h, node.Snapshot{}
	}
	theirs := m.Snapshot()
	h.Stale, h.StaleIn = node.Stale(theirs.Health), f.taken(node.StaleIn(theirs.Health))
	h.Harnesses, h.Queues, h.Replying = f.taken(m.Info().HarnessIDs()), f.taken(m.Info().Queues()), f.taken(m.Info().Replying())
	h.Hooked, h.Unhooked = f.taken(theirs.Health.HookedIn()), f.unhooked(theirs.Health.Unhooked())
	h.Unseen = f.unseenOn(m.Name(), theirs.Unseen)
	return h, theirs
}

// unseenOn names keys, of runs host's node hasn't seen since it began, as
// Snapshot names its runs.
func (f *Fleet) unseenOn(host string, keys []string) []string {
	var out []string
	for _, key := range keys {
		if f.made(host, key) {
			out = append(out, node.OnHost(host, key))
		}
	}
	return out
}

// namedMember returns sanitized runs for m, reusing the cached result when m's
// snapshot generation has not changed.
func (f *Fleet) namedMember(m Member, runs []node.Run) []node.Run {
	name := m.Name()
	g, ok := m.(snapGenner)
	if !ok {
		return f.named(name, runs)
	}
	gen := g.SnapGen()
	if gen == 0 {
		return f.named(name, runs)
	}
	f.mu.Lock()
	if cached, hit := f.namedCache[name]; hit && cached.gen == gen {
		f.mu.Unlock()
		return cached.runs
	}
	f.mu.Unlock()
	named := f.named(name, runs)
	f.mu.Lock()
	f.namedCache[name] = cachedNamed{gen: gen, runs: named}
	f.mu.Unlock()
	return named
}

// named rewrites host's runs as Snapshot shows them: keys and run ids
// (including pane and StartedBy) prefixed with the host, fields about this
// Mac's terminals cleared, runs with keys no node makes, or of a harness attn
// doesn't take, dropped, and run ids attn doesn't make cleared, with where
// they were attached.
func (f *Fleet) named(host string, runs []node.Run) []node.Run {
	out := make([]node.Run, 0, len(runs))
	for _, r := range runs {
		if !slices.Contains(f.takes, r.Harness) || !f.made(host, r.Key) {
			continue
		}
		r.Key, r.Host = node.OnHost(host, r.Key), host
		r.RunID, r.Attached, r.AttachedIn = f.hostedOn(host, r.RunID, r.Attached, r.AttachedIn)
		r.TTY, r.Terminal, r.TerminalID = "", "", ""
		r.Pane.RunID, r.Pane.Attached, r.Pane.AttachedIn = f.hostedOn(host, r.Pane.RunID, r.Pane.Attached, r.Pane.AttachedIn)
		switch {
		case r.Pane.Key == "":
		case f.made(host, r.Pane.Key):
			r.Pane.Key = node.OnHost(host, r.Pane.Key)
		default:
			r.Pane = node.Pane{}
		}
		switch {
		case r.StartedBy == "":
		case f.made(host, r.StartedBy):
			r.StartedBy = node.OnHost(host, r.StartedBy)
		default:
			r.StartedBy = ""
		}
		out = append(out, cleanRun(r))
	}
	return out
}

// hostedOn names run, a run id host's node gave, as Snapshot shows it, with
// whether a terminal there shows it and where: run prefixed with the host
// where attn made it, else nothing (logged once), as for a run attn
// doesn't host.
func (f *Fleet) hostedOn(host, run string, attached bool, in model.Place) (string, bool, model.Place) {
	switch {
	case run == "":
		return "", false, ""
	case !madeRunID.MatchString(run):
		f.oddOnce(host, run, "left out a run id attn doesn't make")
		return "", false, ""
	case in != model.PlaceTab && in != model.PlaceSplit && in != model.PlaceBoard:
		in = ""
	}
	return node.OnHost(host, run), attached, in
}

// exitsOn copies host's exits into into, keyed with the host's prefix.
func (f *Fleet) exitsOn(host string, exits, into map[string]model.Exit) {
	for key, exit := range exits {
		if f.made(host, key) {
			into[node.OnHost(host, key)] = exit
		}
	}
}

// Pending returns each host's untaken log records, oldest first per host,
// with runs named as Snapshot names them.
func (f *Fleet) Pending() []node.HostRecord {
	var out []node.HostRecord
	for _, m := range f.current() {
		l, ok := m.(logReader)
		if !ok {
			continue
		}
		pending := l.Pending()
		if len(pending) == 0 {
			continue
		}
		harnesses, hooked := f.taken(m.Info().HarnessIDs()), f.taken(m.Snapshot().Health.HookedIn())
		for _, rec := range pending {
			exits := map[string]model.Exit{}
			f.exitsOn(m.Name(), rec.Exits, exits)
			rec.Host, rec.Harnesses, rec.Hooked, rec.StaleIn = m.Name(), harnesses, hooked, f.taken(rec.StaleIn)
			rec.Runs, rec.Exits = f.named(m.Name(), rec.Runs), exits
			out = append(out, rec)
		}
	}
	return out
}

// Took tells host the control plane took its record seq.
func (f *Fleet) Took(host string, seq uint64) {
	if l, ok := f.reader(host); ok {
		l.Took(seq)
	}
}

// Refused tells host the control plane couldn't commit its record seq.
func (f *Fleet) Refused(host string, seq uint64, err error) {
	if l, ok := f.reader(host); ok {
		l.Refused(seq, err)
	}
}

// Committed tells each host where the control plane stands in its log.
func (f *Fleet) Committed(positions map[string]node.Position) {
	for _, m := range f.current() {
		if l, ok := m.(logReader); ok {
			if pos, ok := positions[m.Name()]; ok {
				l.Committed(pos)
			}
		}
	}
}

// reader returns host's log reader; false if host is unknown or has none.
func (f *Fleet) reader(host string) (logReader, bool) {
	m, ok := f.member(host)
	if !ok {
		return nil, false
	}
	l, ok := m.(logReader)
	return l, ok
}

// made reports whether key is a run key a node makes, logging each
// rejected key once per host.
func (f *Fleet) made(host, key string) bool {
	if madeByANode.MatchString(key) {
		return true
	}
	f.oddOnce(host, key, "left out a run whose key no node makes")
	return false
}

// clearOddLocked drops odd-key suppression records for host. Callers hold mu.
func (f *Fleet) clearOddLocked(host string) {
	prefix := host + "\x00"
	for k := range f.odd {
		if strings.HasPrefix(k, prefix) {
			delete(f.odd, k)
		}
	}
}

// oddOnce logs msg for key, which host's node gave and attn doesn't take,
// once per host.
func (f *Fleet) oddOnce(host, key, msg string) {
	const maxOddKeys = 1024
	f.mu.Lock()
	defer f.mu.Unlock()
	k := host + "\x00" + key
	if f.odd[k] || len(f.odd) >= maxOddKeys {
		return
	}
	f.odd[k] = true
	f.log.Warn(msg, "host", host, "key_bytes", len(key))
}

// route returns the node a run key or id names and the key as that node
// knows it: a "host/" prefix picks a remote host, else the local node. ok
// is false for an unknown host.
func (f *Fleet) route(run string) (n node.Node, key string, ok bool) {
	host, key, prefixed := strings.Cut(run, "/")
	if !prefixed {
		return f.local, run, true
	}
	m, ok := f.member(host)
	return m, key, ok
}

func (f *Fleet) Changed() <-chan struct{} { return f.changed }

// SetWatched tells every node whether a client watches.
func (f *Fleet) SetWatched(watched bool) {
	f.mu.Lock()
	f.watched = watched
	members := f.members
	f.mu.Unlock()
	f.local.SetWatched(watched)
	for _, m := range members {
		m.SetWatched(watched)
	}
}

// Ingest hands a hook event from this Mac to the local node.
func (f *Fleet) Ingest(e model.HookEvent) { f.local.Ingest(e) }

// Refresh waits for the local node to observe, and for each connected
// host at most hostRefreshWait, so the board never waits on a host. A
// host's failure is only logged; the local node's error is returned.
func (f *Fleet) Refresh(ctx context.Context) error {
	var hosts sync.WaitGroup
	for _, m := range f.current() {
		if hs, ok := m.(hostState); ok {
			if !hs.Connected() {
				continue
			}
		} else if m.Status().State != model.HostConnected {
			continue
		}
		hosts.Go(func() {
			hctx, cancel := context.WithTimeout(ctx, hostRefreshWait)
			defer cancel()
			if err := m.Refresh(hctx); err != nil && ctx.Err() == nil {
				f.log.Debug("a host's refresh didn't finish", "host", m.Name(), "err", err)
			}
		})
	}
	err := f.local.Refresh(ctx)
	hosts.Wait()
	return err
}

// Run runs every node until ctx ends, signalling Changed whenever any
// node's Changed fires. It returns the local node's error.
func (f *Fleet) Run(ctx context.Context) error {
	var running sync.WaitGroup
	running.Go(func() { f.forward(ctx, f.local.Changed()) })
	f.mu.Lock()
	f.workers = make(map[string]worker)
	f.running, f.ctx = &running, ctx
	for _, m := range f.members {
		f.startLocked(m)
	}
	f.mu.Unlock()
	err := f.local.Run(ctx)
	f.mu.Lock()
	f.running, f.ctx = nil, nil
	f.mu.Unlock()
	running.Wait()
	return err
}

func (f *Fleet) startLocked(m Member) {
	child, cancel := context.WithCancel(f.ctx)
	done := make(chan struct{})
	f.workers[m.Name()] = worker{cancel, done}
	f.running.Go(func() { f.forward(child, m.Changed()) })
	f.running.Go(func() {
		defer close(done)
		defer cancel()
		if err := m.Run(child); err != nil && child.Err() == nil {
			f.log.Error("a host's node stopped", "host", m.Name(), "err", err)
		}
	})
}

func (f *Fleet) forward(ctx context.Context, changed <-chan struct{}) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-changed:
			select {
			case f.changed <- struct{}{}:
			default:
			}
		}
	}
}

func (f *Fleet) Process(ctx context.Context, run string) (model.Process, error) {
	n, key, ok := f.route(run)
	if !ok {
		return model.Process{}, fmt.Errorf("%w: no host holds %s", node.ErrNoProcess, run)
	}
	return n.Process(ctx, key)
}

func (f *Fleet) End(ctx context.Context, run string) error {
	n, key, ok := f.route(run)
	if !ok {
		return fmt.Errorf("%w: no host holds %s", node.ErrNoRun, run)
	}
	return n.End(ctx, key)
}

func (f *Fleet) LeftBehind(ctx context.Context, run string, env []string) ([]string, error) {
	n, key, ok := f.route(run)
	if !ok {
		return nil, fmt.Errorf("%w: no host holds %s", node.ErrNoProcess, run)
	}
	return n.LeftBehind(ctx, key, env)
}

func (f *Fleet) Send(ctx context.Context, run string, r node.Reply) error {
	n, key, ok := f.route(run)
	if !ok {
		return fmt.Errorf("%w: no host holds %s", node.ErrNoRun, run)
	}
	return n.Send(ctx, key, r)
}

// Stop of a run on an unknown host is a no-op.
func (f *Fleet) Stop(ctx context.Context, run string) error {
	n, key, ok := f.route(run)
	if !ok {
		return nil
	}
	return n.Stop(ctx, key)
}

// Transcript, Search, Work and Facts go to the local node: the API reads a
// host's agents through For.
func (f *Fleet) Transcript(ctx context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	return f.local.Transcript(ctx, q)
}

func (f *Fleet) Search(ctx context.Context, q node.SearchQuery) (model.Matches, error) {
	return f.local.Search(ctx, q)
}

func (f *Fleet) Work(ctx context.Context, q node.WorkQuery) (model.Work, error) {
	return f.local.Work(ctx, q)
}

func (f *Fleet) Facts(ctx context.Context, q node.FactsQuery) (model.Facts, error) {
	return f.local.Facts(ctx, q)
}

// Carried returns the arguments of harness id that a resume carries, as
// the local node's harness knows; false when it doesn't know the harness.
// Only this Mac's node starts runs.
func (f *Fleet) Carried(id string, argv []string) ([]string, bool) {
	c, ok := f.local.(node.Carrier)
	if !ok {
		return nil, false
	}
	return c.Carried(id, argv)
}

// Refuses asks the local node, as Carried does.
func (f *Fleet) Refuses(id string, argv []string) (string, bool) {
	c, ok := f.local.(node.Carrier)
	if !ok {
		return "", false
	}
	return c.Refuses(id, argv)
}

// Recall asks the local node: attn brings agents back by itself on this Mac alone.
func (f *Fleet) Recall(ctx context.Context, run node.LostRun) (node.Recalled, error) {
	r, ok := f.local.(node.Recaller)
	if !ok {
		return node.Recalled{}, fmt.Errorf("say what a %s that is gone was on: %w", run.Harness, errors.ErrUnsupported)
	}
	return r.Recall(ctx, run)
}

// Look has the local node look: only this Mac's runs are moved or restarted.
func (f *Fleet) Look(ctx context.Context, harness string) error {
	l, ok := f.local.(node.Looker)
	if !ok {
		return fmt.Errorf("look at %s again: %w", harness, errors.ErrUnsupported)
	}
	return l.Look(ctx, harness)
}

// ReadyEnd has the local node ready the end of run, for the same reason.
func (f *Fleet) ReadyEnd(ctx context.Context, run string) error {
	r, ok := f.local.(node.Readier)
	if !ok {
		return fmt.Errorf("ready the end of a run: %w", errors.ErrUnsupported)
	}
	return r.ReadyEnd(ctx, run)
}

// ReadyRestart has the local node ready a restart.
func (f *Fleet) ReadyRestart(ctx context.Context, spec node.RestartSpec) (func(context.Context) (node.Started, error), error) {
	r, ok := f.local.(node.Readier)
	if !ok {
		return nil, fmt.Errorf("ready a restart: %w", errors.ErrUnsupported)
	}
	return r.ReadyRestart(ctx, spec)
}

// Interrupt goes to the host holding spec.Run, else to this Mac's node.
func (f *Fleet) Interrupt(ctx context.Context, spec node.InterruptSpec) (bool, error) {
	n, key, ok := f.route(spec.Run)
	if !ok {
		n, key = f.local, spec.Run
	}
	spec.Run = key
	return n.Interrupt(ctx, spec)
}

// Start starts a run on the host its run id names (this Mac's where it
// names none), and answers with its run id and key named as Snapshot names
// them.
func (f *Fleet) Start(ctx context.Context, spec node.RunSpec) (node.Started, error) {
	n, host, id, err := f.runOn(spec.ID)
	if err != nil {
		return node.Started{}, err
	}
	spec.ID = id
	started, err := n.Start(ctx, spec)
	return f.startedOn(host, started), err
}

// Restart restarts a run on the host its run id names, as Start does; the
// process it replaces must be that host's.
func (f *Fleet) Restart(ctx context.Context, spec node.RestartSpec) (node.Started, error) {
	n, host, id, err := f.runOn(spec.ID)
	if err != nil {
		return node.Started{}, err
	}
	if host != "" {
		replace, onIt := strings.CutPrefix(spec.Replace, node.OnHost(host, ""))
		if !onIt {
			return node.Started{}, fmt.Errorf("%w: %s isn't a process of the host %s runs on", node.ErrNoRun, spec.Replace, spec.ID)
		}
		spec.Replace = replace
	}
	spec.ID = id
	started, err := n.Restart(ctx, spec)
	return f.startedOn(host, started), err
}

// runOn is the node run, a run id, names, the host's name ("" for this
// Mac), and the id as that node knows it.
func (f *Fleet) runOn(run string) (n node.Node, host, id string, err error) {
	host, id, prefixed := strings.Cut(run, "/")
	if !prefixed {
		return f.local, "", run, nil
	}
	m, ok := f.member(host)
	if !ok {
		return nil, "", "", fmt.Errorf("%w: attn holds no host %s", node.ErrNotAnswering, host)
	}
	return m, host, id, nil
}

// startedOn names s, a run host's node started ("" for this Mac's), as
// Snapshot names it: its run id and key prefixed, a key no node makes
// dropped.
func (f *Fleet) startedOn(host string, s node.Started) node.Started {
	switch {
	case host == "":
		return s
	case s.Key != "" && !f.made(host, s.Key):
		s.Key = ""
	case s.Key != "":
		s.Key = node.OnHost(host, s.Key)
	}
	if s.ID != "" {
		s.ID = node.OnHost(host, s.ID)
	}
	return s
}

// Hint, StatusLines, Hosting, ServerGone and EndIdle go to the local node:
// each host's runtime is reached through For, and only this Mac's runs
// show hints and status lines.
func (f *Fleet) Hint(ctx context.Context, hints map[string]string) error {
	return f.local.Hint(ctx, hints)
}

func (f *Fleet) StatusLines(ctx context.Context, setting model.StatusLine, view model.View) error {
	return f.local.StatusLines(ctx, setting, view)
}

func (f *Fleet) Hosting(ctx context.Context) (node.Hosting, error) { return f.local.Hosting(ctx) }

func (f *Fleet) ServerGone(server string) (bool, error) { return f.local.ServerGone(server) }

func (f *Fleet) EndIdle(ctx context.Context) (bool, error) { return f.local.EndIdle(ctx) }

var (
	_ node.Carrier  = (*Fleet)(nil)
	_ node.Looker   = (*Fleet)(nil)
	_ node.Readier  = (*Fleet)(nil)
	_ node.HostLogs = (*Fleet)(nil)
)
