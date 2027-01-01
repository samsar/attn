// Package daemon runs the attn daemon, one per ATTN_HOME, and starts it
// for clients that find none running.
package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/samsar/attn/internal/api"
	"github.com/samsar/attn/internal/chief"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/library"
	"github.com/samsar/attn/internal/mcpserver"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/search"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/stats"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite"
	"github.com/samsar/attn/internal/tokens"
	"github.com/samsar/attn/internal/transcripts"
	"github.com/samsar/attn/internal/version"
)

const (
	// firstPollWait bounds the wait for the first observation before
	// serving: the poll's own 5s timeout plus slack.
	firstPollWait = 6 * time.Second
	// shutdownWait bounds the graceful end of in-flight requests.
	shutdownWait = 5 * time.Second
	// maintainEvery paces the daily backup check and old-event pruning.
	// Hourly, so a Mac that slept through a day backs up soon after waking.
	maintainEvery = time.Hour
	// configEvery is how often the daemon checks config.yaml; a save takes
	// effect within two checks, once it has held still for one.
	configEvery = 500 * time.Millisecond
)

// Options configure Run.
type Options struct {
	Home    home.Home
	Version string
	// Log is the daemon's JSON log (NewLogger). Everything the daemon
	// says goes there, so a log captured by launchd or a starting client
	// is JSON lines only.
	Log *slog.Logger
	// NewNode builds the node the daemon serves, logging to log.
	NewNode func(log *slog.Logger) node.Node
	// ClaudeConfigDir is the Claude config directory the node reads,
	// reported by /v1/status.
	ClaudeConfigDir string
	// DefaultHarness is the harness a run starts on when none is asked
	// for: config.yaml's; empty for the first the node finds installed.
	DefaultHarness string
	// HostsTake is the ids of the harnesses attn takes from hosts; nil for all
	// those NewNode's node runs.
	HostsTake []string
	// HarnessesRead means that config.yaml said which harnesses are on: else those
	// NewNode's node has are attn's defaults.
	HarnessesRead bool
	// UserHome is the user's home directory, which cards show as ~.
	UserHome string
	// Executable is the file the daemon runs, as started, which clients
	// compare with their own to replace an older build (Build.judge).
	// Unreadable parts are left out.
	Executable model.Executable

	// Started, if set, is run once the daemon serves, for as long as it does.
	Started func(ctx context.Context, log *slog.Logger)

	// LockWait is how long to retry a held lock; zero means 2s.
	LockWait time.Duration

	// upgrades counts the hosts' nodes being upgraded now.
	upgrades *working
}

// Refusal is the daemon refusing to start for a lasting cause: a directory
// that isn't an attn home, a socket path too long or occupied, attn.db
// from a newer attn. Retrying would fail the same way, so `attn daemon`
// exits 0, which launchd leaves stopped rather than relaunching every 10s.
type Refusal struct{ Err error }

func (r *Refusal) Error() string { return r.Err.Error() }
func (r *Refusal) Unwrap() error { return r.Err }

// refusal wraps err in a Refusal if it is kind.
func refusal(err, kind error) error {
	if errors.Is(err, kind) {
		return &Refusal{Err: err}
	}
	return err
}

// errNotASocket means something other than a socket is at the socket path.
var errNotASocket = errors.New("not a socket")

// Run runs the daemon until ctx ends, then shuts it down gracefully. It
// fails with ErrAlreadyRunning when another daemon holds the home, and a
// *Refusal when it won't start until the cause is fixed. It ends with ErrRenew
// for another build at its path to go on in its place (Renew).
//
// It binds the socket before the first poll, so clients arriving during
// the poll queue on the socket instead of starting another daemon, and
// serves once that poll is done (or has taken too long).
func Run(ctx context.Context, opts Options) error {
	log := opts.Log
	if err := run(ctx, opts, log); err != nil {
		_, refused := errors.AsType[*Refusal](err)
		switch {
		case errors.Is(err, ErrRenew):
			log.Info("daemon stopped, for the new build")
		case errors.Is(err, ErrAlreadyRunning):
			log.Info("another daemon serves this home", "err", err)
		case refused:
			log.Error("daemon refuses to start, and stays down until the cause is fixed", "err", err)
		default:
			log.Error("daemon failed", "err", err)
		}
		return err
	}
	// Only now is the lock released: anyone reading this line may start
	// another daemon.
	log.Info("daemon stopped")
	return nil
}

func run(ctx context.Context, opts Options, log *slog.Logger) error {
	h := opts.Home
	if err := h.Ensure(log); err != nil {
		return refusal(err, home.ErrForeignHome)
	}
	socket := h.Socket()
	if err := home.ValidateSocketPath(socket); err != nil {
		return &Refusal{Err: err}
	}
	lock, err := acquireLock(h.PIDFile(), cmp.Or(opts.LockWait, lockWait))
	if err != nil {
		return err
	}
	defer func() {
		if err := lock.Release(); err != nil {
			log.Error("release daemon lock", "err", err)
		}
	}()
	switch held, pid, err := ProbeLock(h.NodePIDFile()); {
	case err != nil:
		return err
	case held:
		return &Refusal{Err: fmt.Errorf("%w (pid %d): %s", ErrNodeServes, pid, apart)}
	}
	// Work in the home, not the starting directory, which the daemon would
	// otherwise keep busy for its whole life.
	if err := os.Chdir(h.Path); err != nil {
		return fmt.Errorf("enter attn home: %w", err)
	}
	started := time.Now()
	db, err := sqlite.Open(ctx, h.DB(), h.BackupsDir(), started)
	if err != nil {
		return refusal(err, sqlite.ErrNewerSchema)
	}
	defer func() {
		if err := db.Close(); err != nil {
			log.Error("close attn.db", "err", err)
		}
	}()
	// Open has migrated attn.db to this attn's schema, or refused it.
	schema, err := sqlite.Schema()
	if err != nil {
		return err
	}
	adoptChildren(log)
	local := opts.NewNode(log)
	ks := config.Load(h.Config(), keys.Defaults(state.Actions()), log, time.Now)
	// The chief's desk runs on this Mac's node and starts agents through its
	// harnesses, never a host's; the fleet's starts are the local node's.
	desk := newChief(opts, local, ks)
	// Before any agent of its tasks starts again.
	if err := desk.RenewTaskTools(); err != nil {
		log.Warn("attn couldn't write again what gives the chief's agents their cards", "err", err)
	}
	opts.upgrades = &working{}
	n, hosts, providers, err := withHosts(ctx, local, opts, db, started, log)
	if err != nil {
		return err
	}
	st, err := newState(opts, db, started, n, desk.Home(), ks.Chief, log)
	if err != nil {
		return err
	}
	sql, err := db.NewStatsSQL(h.Stats(), desk.Home(), log)
	if err != nil {
		return err
	}
	counts := stats.New(stats.Options{Store: db, ChiefHome: desk.Home(), HomeDir: opts.UserHome})
	reader := tokens.New(tokens.Options{Store: db, Harnesses: tokenHarnesses(local), Host: model.HostLocal, Log: log})
	// Nothing between here and Serve can fail, and Serve closes the listener
	// when it returns, which removes the socket.
	ln, err := listen(ctx, socket)
	if err != nil {
		return refusal(err, errNotASocket)
	}

	var srv *api.Server
	keeper := newKeeper(h, local, st, ks, db, func(notes map[string]state.TranscriptNote) {
		if st.NoteTranscripts(notes) {
			srv.Notify()
		}
	}, log)
	var kept api.Transcripts
	if keeper != nil {
		if err := keeper.Tidy(ctx); err != nil {
			log.Warn("can't tidy attn's copies of transcripts", "err", err)
		}
		kept = keeper
	}
	index := newSearch(h, local, opts.HarnessesRead, saidOnHosts(hosts, providers), st, ks, db, keeper, func() { srv.Notify() }, log)
	var found api.Search
	if index != nil {
		found = index
	}
	yours := library.Open(h.Library(), time.Now)
	srv = api.New(api.Options{
		Node:      n,
		Hosts:     hosts,
		Hold:      func(ctx context.Context, name string) error { return providers.change(ctx, name, true) },
		Unhold:    func(ctx context.Context, name string) error { return providers.change(ctx, name, false) },
		Machines:  providers,
		Providers: providers.set.BuiltIn(),
		State:     st,
		Keys:      ks,
		Health: model.Health{
			Status: "ok", PID: os.Getpid(), Home: h.Path, Version: opts.Version, StartedAt: started,
			Executable: &opts.Executable, Schema: schema,
		},
		LoginEnv:     loginEnv,
		Chief:        desk,
		Terminals:    terminalsOf(local),
		Build:        desk.Build(),
		Stats:        counts,
		SQL:          sql,
		Tokens:       reader,
		Transcripts:  kept,
		Search:       found,
		Memory:       db,
		Instructions: db,
		Library:      yours,
		UserHome:     opts.UserHome,
		Doctor:       api.Doctor{Path: opts.Executable.Path, Env: spawnEnv(os.Environ(), h.Path), Dir: h.Path, Run: procutil.Run},
		Usage:        refresherOf(local),
		Log:          log,
	})

	// The node, timers and backups outlive ctx: they stop only after the API
	// has, and the store closes after them.
	nodeCtx, stopNode := context.WithCancel(context.WithoutCancel(ctx))
	defer stopNode()
	var background sync.WaitGroup
	background.Go(func() {
		if err := n.Run(nodeCtx); !errors.Is(err, context.Canceled) {
			log.Error("node stopped", "err", err)
		}
	})
	// The providers are listed once the hosts are held, so none sits on the
	// start path, and once the calls an attn that died left running are
	// killed, so none runs beside its like.
	background.Go(func() {
		killLeftCalls(nodeCtx, log)
		providers.Run(nodeCtx, srv.Notify)
	})
	background.Go(func() { srv.Follow(nodeCtx) })
	background.Go(func() { srv.RunTimers(nodeCtx) })
	background.Go(func() {
		maintain(nodeCtx, db, func() (library.Backup, error) { return yours.DailyBackup(h.BackupsDir()) }, counts, desk.Home(), log)
	})
	background.Go(func() { ks.Watch(nodeCtx, configEvery, srv.Notify) })

	if err := firstPoll(ctx, n); err != nil && ctx.Err() == nil {
		log.Warn("first poll didn't finish; serving anyway", "err", err)
	}
	srv.Sync()
	// Recovery checks the runs attn hosts against the agents a poll observed
	// live: right away if the first poll worked, else once one does (the
	// state waits for it).
	background.Go(func() { srv.RunRecovery(nodeCtx) })
	// Restarts onto the installed Claude advance as their agents reach safe
	// points, including those a previous daemon left in progress.
	background.Go(func() { srv.RunRestarts(nodeCtx) })
	// The agents of the chief's tasks start as their turns come, including those
	// a previous daemon left starting.
	background.Go(func() { srv.RunTasks(nodeCtx) })
	// The chief's desk hears of those agents, including what a previous daemon
	// hadn't told it.
	background.Go(func() { srv.RunNews(nodeCtx) })
	// Moves of user-started sessions into attn's tmux advance as their agents
	// reach safe points, including those a previous daemon left in progress.
	background.Go(func() { srv.RunMoves(nodeCtx) })
	// What needs attention, on the status line of an agent a board shows in
	// its own tab, from the first poll's agents on.
	background.Go(func() { srv.RunHints(nodeCtx) })
	// Conversation tokens, from the first poll's conversations on.
	background.Go(func() { reader.Run(nodeCtx) })
	// Copies of the transcripts Claude is about to delete, from the first
	// poll's agents on.
	if keeper != nil {
		background.Go(func() { keeper.Run(nodeCtx) })
	}
	// The index of what was said in every conversation, which opens and builds
	// itself: nothing waits on it.
	if index != nil {
		background.Go(func() { index.Run(nodeCtx) })
	}
	// The chief's desk kept current, reloaded in place when attn's build, its
	// recipe or Claude changes, from the first poll's desk on.
	background.Go(func() { srv.RunDesk(nodeCtx) })
	// attn.db's write-ahead log emptied after a forget a reader held up.
	background.Go(func() { srv.RunMemory(nodeCtx) })

	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	if opts.Started != nil {
		background.Go(func() { opts.Started(nodeCtx, log) })
	}
	renew := make(chan struct{})
	background.Go(func() {
		r := renewer{
			started: opts.Executable, every: renewEvery, check: checkBuild(schema, h.Path), log: log,
			busy: func() bool { return srv.Busy() || opts.upgrades.any() },
			say: func(why string) {
				st.NoteUpgrade(why)
				srv.Notify()
			},
		}
		if r.wait(nodeCtx) {
			close(renew)
		}
	})
	log.Info("daemon ready", append([]any{"pid", os.Getpid(), "version", opts.Version, "binary", opts.Executable.Path,
		"socket", socket}, harnessPaths(n.Snapshot().Health)...)...)

	var serveErr error
	renewed := false
	select {
	case <-renew:
		renewed = true
		serveErr = shutdown(srv, served, log)
	case <-ctx.Done():
		// The cause is the signal (main's context ends with it), which tells a
		// client's stop apart from anything else in the log.
		log.Info("daemon stopping", "cause", context.Cause(ctx))
		serveErr = shutdown(srv, served, log)
	case serveErr = <-served:
		// Serve failed on its own; shut down whatever it left open.
		if err := shutdown(srv, nil, log); err != nil {
			log.Warn("shutdown after serve failed", "err", err)
		}
	}
	stopNode()
	background.Wait()
	if err := sql.Remove(); err != nil {
		log.Warn("remove the sql copy", "err", err)
	}
	if serveErr != nil {
		return fmt.Errorf("serve: %w", serveErr)
	}
	if renewed && ctx.Err() == nil {
		return ErrRenew
	}
	return nil
}

// shutdown ends the watch streams and waits up to shutdownWait for other
// requests, then, if served is set, for Serve to return; only then is the
// socket gone.
func shutdown(srv *api.Server, served <-chan error, log *slog.Logger) error {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownWait)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Warn("requests still open at shutdown", "err", err)
	}
	if served == nil {
		return nil
	}
	return <-served
}

// harnessPaths returns each harness's executable path in h as log
// attributes, keyed by id (claude_path for Claude).
func harnessPaths(h node.Health) []any {
	attrs := make([]any, 0, 2*len(h.Harnesses))
	for _, hh := range h.Harnesses {
		attrs = append(attrs, hh.Harness+"_path", hh.Path)
	}
	return attrs
}

// newState builds the daemon's state over db, following the node whose
// handshake is info, with the chief of staff's desk in chiefHome and its tasks
// under chiefSetting's limits.
func newState(opts Options, db *sqlite.DB, started time.Time, n node.Node, chiefHome string, chiefSetting func() model.ChiefSetting, log *slog.Logger) (*state.State, error) {
	info := n.Info()
	var carried func(string, []string) ([]string, bool)
	if c, ok := n.(node.Carrier); ok {
		carried = c.Carried
	}
	return state.New(state.Options{
		Start:   started,
		NodeID:  "local",
		HomeDir: opts.UserHome,
		Daemon: model.DaemonInfo{
			PID: os.Getpid(), Version: opts.Version, StartedAt: started, Home: opts.Home.Path, Socket: opts.Home.Socket(),
			Executable: &opts.Executable,
		},
		ClaudeConfigDir: opts.ClaudeConfigDir,
		Hosts:           slices.Contains(info.Capabilities, "start"),
		Harnesses:       info.Harnesses,
		DefaultHarness:  opts.DefaultHarness,
		Carried:         carried,
		ChiefHome:       chiefHome,
		ChiefSetting:    chiefSetting,
		Scrub:           chief.Scrub,
		Store:           db,
		Log:             log,
	})
}

// maintain makes the daily backups, attn.db's and the library's, rolls up closed days' numbers, and
// prunes old events and idempotency keys, at once and then every
// maintainEvery until ctx ends, keeping the runs that mark agents as the
// chief's, in chiefHome. The roll-up comes first, so a day's numbers are
// kept before its events go. Failures are logged and retried next time;
// none stops the daemon.
func maintain(ctx context.Context, db *sqlite.DB, backUp func() (library.Backup, error), counts *stats.Service, chiefHome string, log *slog.Logger) {
	tick := time.NewTicker(maintainEvery)
	defer tick.Stop()
	for {
		now := time.Now()
		switch name, err := db.DailyBackup(ctx, now); {
		case err != nil && ctx.Err() == nil:
			log.Warn("daily backup failed", "err", err)
		case name != "":
			log.Info("backed up attn.db", "backup", filepath.Base(name))
		}
		backUpLibrary(ctx, backUp, log)
		switch days, err := counts.RollUp(ctx); {
		case err != nil && ctx.Err() == nil:
			log.Warn("rolling up the days' numbers failed", "err", err, "rolled_up", len(days))
		case len(days) > 0:
			log.Info("rolled up the days' numbers", "days", len(days))
		}
		if err := db.Prune(ctx, now, chiefHome); err != nil && ctx.Err() == nil {
			log.Warn("pruning old events failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// backUpLibrary makes the library's daily backup, where one is due.
func backUpLibrary(ctx context.Context, backUp func() (library.Backup, error), log *slog.Logger) {
	made, err := backUp()
	if err != nil && ctx.Err() == nil {
		log.Warn("the library's daily backup failed", "err", err)
	}
	if made.Without > 0 {
		log.Warn("the library's daily backup is without the files attn doesn't read", "files", made.Without)
	}
	if made.Path != "" {
		log.Info("backed up the library", "backup", filepath.Base(made.Path))
	}
}

// newChief returns the chief of staff's desk in the daemon's home, on n's
// harnesses, as config.yaml's chief: says (ks, read live), else on the
// daemon's default harness (harnesses: default:, as read at startup), its
// recipe taking what the chief's attn mcp tools tell the harness.
func newChief(opts Options, n node.Node, ks *config.Keys) *chief.Desk {
	return chief.New(chief.Options{
		Home: opts.Home, Attn: opts.Executable.Path, Harness: harnessesOf(n), Setting: ks.Chief, DefaultHarness: opts.DefaultHarness,
		Build: model.Build{Version: opts.Version, Commit: version.Commit, Executable: opts.Executable},
		Tools: chief.Tools{Instructions: mcpserver.ChiefInstructions, Ask: mcpserver.Asked()},
	})
}

// harnessesOf returns the harnesses n starts agents through, by id. Only
// the local node, which runs on this Mac as the chief does, has them; any
// other node hosts no chief.
func harnessesOf(n node.Node) func(id string) (harness.Harness, bool) {
	if local, ok := n.(interface{ Harnesses() *harness.Registry }); ok {
		return local.Harnesses().Get
	}
	return func(string) (harness.Harness, bool) { return nil, false }
}

// terminalsOf returns what the local node n knows of the terminals showing
// its runs, which the desk's reloads wait on; nil if n doesn't say.
func terminalsOf(n node.Node) node.Terminals {
	if t, ok := n.(node.Terminals); ok {
		return t
	}
	return nil
}

// refresherOf is the local node n as what has its harnesses fetch their usage;
// nil if n can't.
func refresherOf(n node.Node) api.UsageRefresher {
	if r, ok := n.(api.UsageRefresher); ok {
		return r
	}
	return nil
}

// tokenHarnesses returns, by id, the local node's harnesses that record
// their conversations' tokens (harness.Tokens); none for other nodes.
func tokenHarnesses(n node.Node) map[string]harness.Tokens {
	out := map[string]harness.Tokens{}
	local, ok := n.(interface{ Harnesses() *harness.Registry })
	if !ok {
		return out
	}
	for _, h := range local.Harnesses().All() {
		if t, ok := h.(harness.Tokens); ok {
			out[h.ID()] = t
		}
	}
	return out
}

// newKeeper returns the keeper of the transcripts that n's harness deletes
// (harness.Deletes; Claude Code does), which reads its copies through it
// from then on, noting what cards say of them with note; nil for a node with
// no such harness.
func newKeeper(h home.Home, n node.Node, st *state.State, ks *config.Keys, db *sqlite.DB, note func(map[string]state.TranscriptNote), log *slog.Logger) *transcripts.Keeper {
	local, ok := n.(interface{ Harnesses() *harness.Registry })
	if !ok {
		return nil
	}
	for _, hr := range local.Harnesses().All() {
		files, ok := hr.(harness.Deletes)
		if !ok {
			continue
		}
		k := transcripts.New(transcripts.Options{
			Store: db, Harness: hr.ID(), Files: files, Dir: h.Transcripts(), OpenDir: h.OpenTranscripts(),
			Conversations: st.LocalConversations, Note: note, Setting: ks.Transcripts, Log: log,
		})
		files.ReadCopies(k.Open)
		return k
	}
	return nil
}

// newSearch returns the index of what was said in the conversations of those of n's
// harnesses, all of them on, that attn can read them of (harness.Searched), those one
// deleted from keeper's copies of them (nil for none), telling changed as it comes to
// stand otherwise; nil for a node with no such harness. read says that config.yaml
// said which are on, and hosts gives those whose conversations it has too.
func newSearch(h home.Home, n node.Node, read bool, hosts func() ([]search.Host, bool), st *state.State, ks *config.Keys, db *sqlite.DB, keeper *transcripts.Keeper, changed func(), log *slog.Logger) *search.Index {
	local, ok := n.(interface{ Harnesses() *harness.Registry })
	if !ok {
		return nil
	}
	var sources []search.Source
	for _, hr := range local.Harnesses().All() {
		files, ok := hr.(harness.Searched)
		if !ok {
			continue
		}
		s := search.Source{Harness: hr.ID(), Files: files}
		if _, deletes := hr.(harness.Deletes); deletes && keeper != nil {
			s.Copies = keptCopies{KeptTranscripts: db, Keeper: keeper}
		}
		sources = append(sources, s)
	}
	if len(sources) == 0 {
		return nil
	}
	return search.New(search.Options{
		Path:   h.SearchDB(),
		Open:   func(ctx context.Context, path string) (store.SearchIndex, error) { return sqlite.OpenSearch(ctx, path) },
		Remove: sqlite.RemoveSearch, Sources: sources, HarnessesRead: read, Hosts: hosts, LeaveOut: st.ChiefFolder, Setting: ks.Search, Changed: changed, Log: log,
	})
}

// keptCopies is attn's copies of transcripts, listed by the store and read
// through their keeper.
type keptCopies struct {
	store.KeptTranscripts
	*transcripts.Keeper
}

func firstPoll(ctx context.Context, n node.Node) error {
	ctx, cancel := context.WithTimeout(ctx, firstPollWait)
	defer cancel()
	return n.Refresh(ctx)
}

// listen binds the socket, mode 0600. A socket file left by a dead daemon
// is removed first; anything else at that path is refused, never deleted.
func listen(ctx context.Context, path string) (net.Listener, error) {
	info, err := os.Lstat(path)
	switch {
	case err == nil && info.Mode()&fs.ModeSocket != 0:
		if err := os.Remove(path); err != nil {
			return nil, fmt.Errorf("remove stale socket: %w", err)
		}
	case err == nil:
		return nil, fmt.Errorf("%w: %s exists and isn't a socket; attn won't replace it", errNotASocket, path)
	case !errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("check socket path: %w", err)
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("bind %s: %w", path, err)
	}
	// The socket is created with the umask's mode (0755 under 022).
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, errors.Join(fmt.Errorf("restrict socket mode: %w", err), ln.Close())
	}
	return ln, nil
}
