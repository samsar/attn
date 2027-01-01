// Package api is the daemon's HTTP+JSON surface on its unix socket: the
// only way clients get data. Each route matches one operation in
// api/openapi.yaml; errors are RFC 7807 problems carrying the request id.
package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/samsar/attn/internal/chief"
	"github.com/samsar/attn/internal/library"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/provider"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/stats"
	"github.com/samsar/attn/internal/store"
)

// Server timeouts. The peers are local processes, so anything slow is a
// stuck client. There is no whole-response write timeout: watch streams
// live as long as their client, and bound each write instead.
const (
	readHeaderTimeout = 5 * time.Second
	idleTimeout       = 60 * time.Second
)

// Defaults for Options.
const (
	defaultMaxWatchers    = 64
	defaultPingInterval   = 15 * time.Second
	defaultWriteTimeout   = 5 * time.Second
	defaultRefreshTimeout = 2 * time.Second
)

// Keys is the key map the daemon serves and the changes to it it accepts:
// config.Keys.
type Keys interface {
	Map() model.KeyMap
	// StatusLine and View are parts of Map, which RunHints reads at every change.
	StatusLine() model.StatusLine
	View() model.View
	// AskStar is config.yaml's ask_star:, which every board reads.
	AskStar() bool
	Change(model.KeyChange) (model.KeyMap, error)
}

// Options configure a Server.
type Options struct {
	Node node.Node
	// Hosts is the nodes Node holds, its own among them, which a host's agents
	// are read from; nil for a Node that holds none. Machines is its
	// provider hosts; nil where it holds no host. Providers is the providers
	// built in, in the order to serve them.
	Hosts     Hosts
	Hold      func(context.Context, string) error
	Unhold    func(context.Context, string) error
	Machines  Machines
	Providers []*provider.Calls
	State     *state.State
	Keys      Keys
	// Health is the daemon's identity, served by /v1/healthz.
	Health model.Health
	Log    *slog.Logger
	// Now is the clock /v1/status ages the poll by; time.Now when nil.
	Now func() time.Time
	// LoginEnv reads your login shell's environment, which a resume starts
	// Claude in (shellenv.Login); nil fails every resume.
	LoginEnv func(context.Context) ([]string, error)
	// Chief is the chief of staff's desk, which /v1/chief starts and recovery
	// resumes with its recipe; nil hosts none. Terminals reports the terminals
	// showing a run, which a desk reload waits on; nil for none to ask.
	Chief     *chief.Desk
	Terminals node.Terminals
	// Build is the daemon's own build, which clients' X-Attn-Build is compared
	// with.
	Build model.Build
	// Stats answers /v1/stats/{name}, SQL answers /v1/sql, and Tokens reports
	// the token reader's state in /v1/status; each nil for none.
	Stats  *stats.Service
	SQL    SQL
	Tokens Tokens
	// Transcripts keeps copies of the transcripts Claude deletes, which a
	// resume puts back; nil keeps none.
	Transcripts Transcripts
	// Search finds conversations by what was said in them; nil finds none.
	Search Search
	// Memory keeps the chief's memory and desks; nil keeps none.
	Memory store.Memory
	// Instructions keeps the versions of the chief's instructions; nil keeps none,
	// and takes no change to them.
	Instructions store.Instructions
	// Library is your rules, workflows and notes.
	Library *library.Library
	// UserHome is the person's home folder, which attn mcp's tools write as
	// ~ in what they answer.
	UserHome string
	// Doctor runs attn doctor for /v1/doctor; its zero value runs none.
	Doctor Doctor
	// Usage has the harnesses here fetch their usage at your word; nil has none.
	Usage UsageRefresher

	// Limits; zero takes the default.
	MaxWatchers    int           // concurrent watch streams (64)
	PingInterval   time.Duration // between watch keepalives (15s)
	WriteTimeout   time.Duration // for each watch write (5s)
	RefreshTimeout time.Duration // a read waits this long for a fresh poll (2s)
}

// UsageRefresher has each harness that can fetch its usage do so, and waits for
// them (local.Node).
type UsageRefresher interface {
	RefreshUsage(ctx context.Context) []model.UsageFetch
}

// Server serves the API. Construct it with New, keep it in step with the
// node with Follow, serve with Serve, and stop with Shutdown.
type Server struct {
	opts    Options
	log     *slog.Logger
	hub     *hub
	handler http.Handler
	srv     *http.Server
	// stopping is canceled as Shutdown begins, so a waiting transcript read
	// answers then rather than holding up the shutdown.
	stopping context.Context

	syncMu sync.Mutex // one Sync at a time, so notices go out in order
	// listed is the hosts and their logins, ssh's and their harnesses', as
	// the last Sync had them (listedOf), which syncMu guards.
	listed string

	// starts holds each host's start lock (startLock), held shared while a
	// run starts in its runtime and exclusively while its hosted runs are
	// judged, so a judged listing has every started run, and a slow host
	// holds no start elsewhere. judgeSoon asks RunRecovery to judge them once
	// a run starts. stops is the runs being stopped, until they end, and
	// whether the last try failed; only RunRecovery uses it (recover.go).
	startsMu  sync.Mutex
	starts    map[string]*sync.RWMutex
	judgeSoon chan struct{}
	stops     map[string]bool
	// chiefMu serializes the desk's starts (chief.go) and a new desk asked for
	// while one runs (desk.go).
	chiefMu sync.Mutex
	// deskSoon asks RunDesk to look at the desk after a poll; keeper is what it
	// keeps between looks (desk.go).
	deskSoon chan struct{}
	keeper   deskKeeper
	// tasksSoon asks RunTasks to look at the chief's tasks, after a poll or a
	// change to config.yaml (tasks.go).
	tasksSoon chan struct{}
	// newsSoon asks RunNews to look at what the desk hasn't been told, after a
	// poll (news.go).
	newsSoon chan struct{}
	// working is how many of your changes, and of the steps of a restart or a
	// move, are under way now (Busy).
	working atomic.Int64
	// builds is the clients heard on a build other than the daemon's (builds.go).
	builds *clientBuilds
	// doctorRuns runs attn doctor for /v1/doctor (doctor.go).
	doctorRuns doctorRuns
	// mcp is attn mcp's tools, which the daemon runs for the relays (mcp.go).
	mcp mcpTools
	// memory is the chief's memory, nil without a chief or a store for it;
	// forgets is the last forget of a line the running desk's prompt held
	// (memory.go).
	memory  *chief.Memory
	forgets deskForgets
	// instructionsMu orders the writes of the chief's instructions: their file's,
	// and attn.db's versions of them (lessons.go).
	instructionsMu sync.Mutex
	// reviewLook is when RunNews next looks whether there is a week of what you
	// typed for the chief to go through (review.go).
	reviewLook time.Time
	// resumables is whether each earlier desk's transcript is there and what you
	// asked last in it, as last
	// read (desks.go).
	resumables struct {
		sync.Mutex
		m      map[string]resumableRead
		flight singleflight.Group
	}
	// misreads is when each failing read of the chief's records in attn.db
	// was last logged (desks.go).
	misreads struct {
		sync.Mutex
		at map[string]time.Time
	}
}

func New(opts Options) *Server {
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	opts.MaxWatchers = cmp.Or(opts.MaxWatchers, defaultMaxWatchers)
	opts.PingInterval = cmp.Or(opts.PingInterval, defaultPingInterval)
	opts.WriteTimeout = cmp.Or(opts.WriteTimeout, defaultWriteTimeout)
	opts.RefreshTimeout = cmp.Or(opts.RefreshTimeout, defaultRefreshTimeout)

	s := &Server{
		opts: opts, log: opts.Log, starts: map[string]*sync.RWMutex{}, judgeSoon: make(chan struct{}, 1), stops: map[string]bool{}, deskSoon: make(chan struct{}, 1),
		tasksSoon: make(chan struct{}, 1), newsSoon: make(chan struct{}, 1), builds: newClientBuilds(opts.Build, opts.Log),
	}
	s.hub = newHub(opts.State.Seq(), opts.MaxWatchers, opts.Node.SetWatched)
	s.handler = withRequestID(s.recoverPanics(s.newMux()))
	s.srv = &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          slog.NewLogLogger(opts.Log.Handler(), slog.LevelWarn),
	}
	var stop context.CancelFunc
	s.stopping, stop = context.WithCancel(context.Background())
	s.srv.RegisterOnShutdown(stop)
	s.memory = s.newMemory()
	s.resumables.m = map[string]resumableRead{}
	return s
}

// Busy reports whether something you asked for is under way that a stop would cut
// short: a change on its way to an agent, a start, or a restart's or a move's
// step. What only waits for its moment isn't: the next daemon goes on with it.
func (s *Server) Busy() bool { return s.working.Load() > 0 }

// Handler is the API's HTTP handler, for tests that serve it themselves.
func (s *Server) Handler() http.Handler { return s.handler }

// Sync applies the node's current snapshot to the state and tells the watch
// streams when that changed anything. For a node holding hosts whose logs it
// reads (node.HostLogs), each host's records are applied first, in order, so
// a host's snapshot shows its runs only once every earlier record is taken;
// then each host's node is told what was committed, which it acknowledges.
func (s *Server) Sync() {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	logs, holds := s.opts.Node.(node.HostLogs)
	changed := holds && s.takeRecords(logs)
	changed = s.opts.State.Apply(s.opts.Node.Snapshot(), s.opts.Now()) || changed
	was := s.listed
	s.listed = listedOf(s.hostList())
	switch {
	case changed:
		s.hub.publish(s.opts.State.Seq())
	case s.listed != was:
		// The state doesn't hold it, and Hosts shows it.
		s.hub.publish(s.opts.State.Touch())
	}
	if holds {
		logs.Committed(s.opts.State.Positions())
	}
}

// listedOf is which hosts attn holds and how it reaches them, which need you
// for ssh, to log in or for a key that changed, and how each harness on them
// stands for a start: there or not, signed in or not, the accounts it has
// connected, attn's hooks in it, its version and its server's; to tell one
// moment's from the next's.
func listedOf(hosts []model.Host) string {
	var b strings.Builder
	for _, h := range hosts {
		fmt.Fprintf(&b, "%s %s %q %q %q\n", h.Name, h.Kind, h.SSH, h.Provider, h.Machine)
		if h.NeedsLogin || h.KeyChanged {
			fmt.Fprintf(&b, "%s ssh %t %t\n", h.Name, h.TooManyKeys, h.KeyChanged)
		}
		for _, hh := range h.Harnesses {
			signedIn, accounts := "unknown", ""
			if hh.SignedIn != nil {
				signedIn = strconv.FormatBool(*hh.SignedIn)
			}
			if hh.Accounts != nil {
				accounts = hh.Accounts.Words()
			}
			fmt.Fprintf(&b, "%s %s %t %s %s %t %q %q %s %s\n", h.Name, hh.ID, hh.Missing, signedIn, accounts, hh.Hooks, hh.HooksWaiting, hh.HooksUnsure, hh.Version, hh.ServerVersion)
		}
	}
	return b.String()
}

// takeRecords applies each host's records the state hasn't taken, in order
// per host, and reports whether that changed anything a client shows. A
// record the state couldn't commit holds back that host's later ones until
// the next sync; logs skips it once it is given up on.
func (s *Server) takeRecords(logs node.HostLogs) bool {
	changed := false
	held := map[string]bool{}
	for _, rec := range logs.Pending() {
		if held[rec.Host] {
			continue
		}
		took, err := s.opts.State.ApplyHost(rec, s.opts.Now())
		if err != nil {
			held[rec.Host] = true
			logs.Refused(rec.Host, rec.Position.Seq, err)
			continue
		}
		changed = changed || took
		logs.Took(rec.Host, rec.Position.Seq)
	}
	return changed
}

// Notify tells the watch streams of a change outside the agents: your keys
// or config.yaml reloaded, the chief's memory changed, or the index of what
// was said ready or not. What config.yaml lets the chief start may be more now.
func (s *Server) Notify() {
	s.hub.publish(s.opts.State.Touch())
	signal(s.tasksSoon)
}

// Follow syncs after every node observation, then has RunDesk look at the
// chief's desk, RunTasks at its tasks, and RunNews at what the desk hasn't been
// told of them, until ctx ends.
func (s *Server) Follow(ctx context.Context) {
	changed := s.opts.Node.Changed()
	for {
		select {
		case <-ctx.Done():
			return
		case <-changed:
			s.Sync()
			signal(s.deskSoon)
			signal(s.tasksSoon)
			signal(s.newsSoon)
		}
	}
}

// maxTimerWait caps a wait for the next intent to end. Timers run on the
// monotonic clock, which stops while the Mac sleeps, so a long wait would
// end late by however long it slept; waking each minute rereads the wall
// clock.
const maxTimerWait = time.Minute

// RunTimers ends intents when their time comes (a pause until a time, a
// wait on a time) until ctx ends, and tells the watch streams. One whose
// time passed while the daemon was down ends at once.
func (s *Server) RunTimers(ctx context.Context) {
	for {
		if s.opts.State.Expire(s.opts.Now()) {
			s.hub.publish(s.opts.State.Seq())
		}
		wait := maxTimerWait
		if next := s.opts.State.NextTimer(); !next.IsZero() {
			// One still due after Expire couldn't be saved: retry at a walk, not in a
			// spin.
			wait = min(next.Sub(s.opts.Now()), maxTimerWait)
			if wait <= 0 {
				wait = time.Second
			}
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-s.opts.State.Timers():
			timer.Stop()
		case <-timer.C:
		}
	}
}

// Serve serves the API on ln until Shutdown.
func (s *Server) Serve(ln net.Listener) error {
	if err := s.srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Shutdown ends every watch stream with a shutdown event, and every waiting
// transcript read and held list of attn mcp's tools with what it has,
// none of which a graceful HTTP shutdown would wait out; then it waits for
// the other requests in flight until ctx ends, and ends the sessions of
// attn mcp's tools.
func (s *Server) Shutdown(ctx context.Context) error {
	s.hub.close()
	err := s.srv.Shutdown(ctx)
	return errors.Join(err, s.closeTools())
}
