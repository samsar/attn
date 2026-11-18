// Package fleet presents the local node and every remote host in
// config.yaml (reached over internal/node/wire) as one node.Node. Its
// snapshot holds every host's runs, keyed by host, and each call goes to
// the node of the run it names.
package fleet

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// madeByANode matches the run keys a node makes: a process's
// (node.ProcessKey) and a background job's. Any other key from a host is
// dropped.
var madeByANode = regexp.MustCompile(`^(pid:[0-9]+:-?[0-9]+|bg:[A-Za-z0-9_-]{1,64})$`)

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
// before Run; every other method is safe for concurrent use.
type Fleet struct {
	local   node.Node
	self    model.Host
	members []Member
	byName  map[string]Member
	log     *slog.Logger
	changed chan struct{} // cap 1; signalled when any node's Changed fires

	mu sync.Mutex
	// claims maps node id to the host that reaches it; known, node id to
	// the host attn.db reads its log through; odd records the dropped run
	// keys already logged, by host.
	claims map[string]string
	known  map[string]string
	odd    map[string]bool
}

// New returns a fleet of just the local node, which GET /v1/hosts shows
// as self.
func New(local node.Node, self model.Host, log *slog.Logger) *Fleet {
	return &Fleet{
		local: local, self: self, byName: map[string]Member{}, log: log,
		changed: make(chan struct{}, 1), claims: map[string]string{}, known: map[string]string{}, odd: map[string]bool{},
	}
}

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
	m, ok := f.byName[host]
	return m, ok
}

// Hosts returns every host, local first, as GET /v1/hosts shows them.
func (f *Fleet) Hosts() []model.Host {
	hosts := make([]model.Host, 0, 1+len(f.members))
	hosts = append(hosts, f.self)
	for _, m := range f.members {
		hosts = append(hosts, m.Status())
	}
	return hosts
}

// Info returns the local node's handshake.
func (f *Fleet) Info() node.Info { return f.local.Info() }

// Snapshot returns the local node's snapshot plus the runs of every
// answering host, keyed with the host's prefix and marked as not hosted by
// attn so recovery, Enter's tab and replies stay local. Health and usage
// are the local node's. A host with a log answers only once its pending
// records have been taken, so its runs are never ahead of them.
func (f *Fleet) Snapshot() node.Snapshot {
	snap := f.local.Snapshot()
	snap.Exits, snap.Prompts = maps.Clone(snap.Exits), maps.Clone(snap.Prompts)
	if snap.Exits == nil {
		snap.Exits = map[string]model.Exit{}
	}
	if snap.Prompts == nil {
		snap.Prompts = map[string][]node.Prompt{}
	}
	for _, m := range f.members {
		h, theirs := shown(m)
		if h.Answering {
			snap.Runs = append(snap.Runs, f.named(m.Name(), theirs.Runs)...)
			f.exitsOn(m.Name(), theirs.Exits, snap.Exits)
			for key, prompts := range theirs.Prompts {
				if f.made(m.Name(), key) {
					snap.Prompts[node.OnHost(m.Name(), key)] = prompts
				}
			}
		}
		snap.Hosts = append(snap.Hosts, h)
	}
	return snap
}

// shown returns m's host view and, while it answers, its snapshot, from
// its log reader if it has one, else from its status and Snapshot.
func shown(m Member) (node.Host, node.Snapshot) {
	if l, ok := m.(logReader); ok {
		return l.Shown()
	}
	st := m.Status()
	h := node.Host{Name: m.Name(), Answering: st.State == model.HostConnected, Since: st.Since, Why: st.Why}
	if !h.Answering {
		return h, node.Snapshot{}
	}
	theirs := m.Snapshot()
	h.Stale, h.Harnesses = node.Stale(theirs.Health), m.Info().HarnessIDs()
	return h, theirs
}

// named rewrites host's runs as Snapshot shows them: keys (including
// pane and StartedBy) prefixed with the host, local-only fields cleared,
// and runs with keys no node makes dropped.
func (f *Fleet) named(host string, runs []node.Run) []node.Run {
	out := make([]node.Run, 0, len(runs))
	for _, r := range runs {
		if !f.made(host, r.Key) {
			continue
		}
		r.Key, r.Host = node.OnHost(host, r.Key), host
		r.RunID, r.Attached, r.AttachedIn = "", false, ""
		r.TTY, r.Terminal, r.TerminalID = "", "", ""
		r.Pane.RunID, r.Pane.Attached, r.Pane.AttachedIn = "", false, ""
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
	for _, m := range f.members {
		l, ok := m.(logReader)
		if !ok {
			continue
		}
		harnesses := m.Info().HarnessIDs()
		for _, rec := range l.Pending() {
			exits := map[string]model.Exit{}
			f.exitsOn(m.Name(), rec.Exits, exits)
			rec.Host, rec.Harnesses, rec.Runs, rec.Exits = m.Name(), harnesses, f.named(m.Name(), rec.Runs), exits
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
	for _, m := range f.members {
		if l, ok := m.(logReader); ok {
			if pos, ok := positions[m.Name()]; ok {
				l.Committed(pos)
			}
		}
	}
}

// reader returns host's log reader; false if host is unknown or has none.
func (f *Fleet) reader(host string) (logReader, bool) {
	m, ok := f.byName[host]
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
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.odd[host+"\x00"+key] {
		f.odd[host+"\x00"+key] = true
		f.log.Warn("left out a run whose key no node makes", "host", host, "key_bytes", len(key))
	}
	return false
}

// route returns the node a run key or id names and the key as that node
// knows it: a "host/" prefix picks a remote host, else the local node. ok
// is false for an unknown host.
func (f *Fleet) route(run string) (n node.Node, key string, ok bool) {
	host, key, prefixed := strings.Cut(run, "/")
	if !prefixed {
		return f.local, run, true
	}
	m, ok := f.byName[host]
	return m, key, ok
}

func (f *Fleet) Changed() <-chan struct{} { return f.changed }

// SetWatched tells every node whether a client watches.
func (f *Fleet) SetWatched(watched bool) {
	f.local.SetWatched(watched)
	for _, m := range f.members {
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
	for _, m := range f.members {
		if m.Status().State != model.HostConnected {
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
	for _, m := range f.members {
		running.Go(func() { f.forward(ctx, m.Changed()) })
		running.Go(func() {
			if err := m.Run(ctx); err != nil && ctx.Err() == nil {
				f.log.Error("a host's node stopped", "host", m.Name(), "err", err)
			}
		})
	}
	err := f.local.Run(ctx)
	running.Wait()
	return err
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

func (f *Fleet) Send(ctx context.Context, run, text string) error {
	n, key, ok := f.route(run)
	if !ok {
		return fmt.Errorf("%w: no host holds %s", node.ErrNoRun, run)
	}
	return n.Send(ctx, key, text)
}

// Stop of a run on an unknown host is a no-op.
func (f *Fleet) Stop(ctx context.Context, run string) error {
	n, key, ok := f.route(run)
	if !ok {
		return nil
	}
	return n.Stop(ctx, key)
}

// Transcript, Work and Facts go to the local node: the API reads a
// host's agents through For.
func (f *Fleet) Transcript(ctx context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	return f.local.Transcript(ctx, q)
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

// Start, Restart, Hint, StatusLines, Hosting, ServerGone and EndIdle go
// to the local node: attn starts and hosts agents only on this Mac.
func (f *Fleet) Start(ctx context.Context, spec node.RunSpec) (node.Started, error) {
	return f.local.Start(ctx, spec)
}

func (f *Fleet) Restart(ctx context.Context, spec node.RestartSpec) (node.Started, error) {
	return f.local.Restart(ctx, spec)
}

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
	_ node.HostLogs = (*Fleet)(nil)
)
