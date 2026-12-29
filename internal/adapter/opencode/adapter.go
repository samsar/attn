// Package opencode is attn's OpenCode 2 adapter. OpenCode's sessions live
// in a shared server, not in the TUIs that show them, so a run is a session
// (opencode:<id>) and its pane is the TUI showing it. attn's two plugins
// (plugin.go) report TUIs, servers and events (events.go); session state and
// transcripts come from OpenCode's database, read-only (db.go, messages.go,
// transcripts.go). It starts TUIs in attn's tmux (launch.go), and runs no
// other opencode but `service start` before each and `api` to interrupt a
// turn or take a reply back, and, on a host, what tells its version and which
// accounts are connected (version.go, accounts.go). Replies go through attn's
// plugin (queue.go). It writes nothing of OpenCode's but attn's plugin folder,
// and never opens a credential.
package opencode

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/shellenv"
	"github.com/samsar/attn/internal/terminal/locate"
	"github.com/samsar/attn/internal/textutil"
)

// ID is OpenCode's harness id.
const ID = model.HarnessOpenCode

// Name is OpenCode's display name.
const Name = "OpenCode"

// keyPrefix begins an OpenCode run's key, which names a session, not a
// process.
const keyPrefix = "opencode:"

// RunKey is the run key of OpenCode session id.
func RunKey(session string) string { return keyPrefix + session }

var (
	_ harness.Harness     = (*Adapter)(nil)
	_ harness.Hooked      = (*Adapter)(nil)
	_ harness.Reported    = (*Adapter)(nil)
	_ harness.Served      = (*Adapter)(nil)
	_ harness.Transcripts = (*Adapter)(nil)
	_ harness.Finds       = (*Adapter)(nil)
	_ harness.Searched    = (*Adapter)(nil)
	_ harness.Versioned   = (*Adapter)(nil)
	_ harness.Connected   = (*Adapter)(nil)
	_ harness.InLogin     = (*Adapter)(nil)
)

// Config configures an Adapter. The function fields are test seams; New
// fills in the real ones when nil.
type Config struct {
	// Bin is OpenCode's executable (ATTN_OPENCODE_BIN, else config.yaml's
	// path:); empty looks it up on PATH.
	Bin string
	// Attn is this attn's executable, which attn's plugin in OpenCode must
	// run for a run attn starts to report.
	Attn string
	// Env is the daemon's environment, which an interrupt runs in, cleaned.
	Env []string
	// Database is from DatabasePath; ConfigDir from ConfigDir.
	Database  string
	ConfigDir string
	// Warmup is how long after start the adapter waits for the plugins to
	// report before saying what sessions are doing. Zero waits for none.
	Warmup time.Duration
	// OnHost says attn serves a host's agents here: its OpenCode is the one
	// the login shell finds (Login), and what a start lacks is for the Mac to
	// say how to put right. UserHome is the user's home there, under which OpenCode keeps what
	// the login shell doesn't place.
	OnHost   bool
	UserHome string
	// Scope, where set, is the scope OpenCode's shared server starts in, so
	// that it outlives the unit attn runs in.
	Scope *procutil.Scope
	// WorkDir is a folder of attn's, which commands not about a project run
	// in.
	WorkDir string
	// Replies is the folder of attn's where attn's plugin looks for a reply to
	// put on a session's queue.
	Replies string

	LookPath func(string) (string, error)
	// ProcInfo tells whether a reporting TUI or server is still alive, by
	// its start time.
	ProcInfo func(int) (platform.Proc, error)
	// ProcArgs reads a command line; a server's executable path gives its
	// version.
	ProcArgs func(int) ([]string, error)
	// Locate finds a TUI's tty and terminal app.
	Locate func(int) (locate.Place, error)
	Now    func() time.Time
	Log    *slog.Logger
	// Statements, for tests, sees each database statement run.
	Statements func(query string)
	// Run runs one of OpenCode's commands (procutil.Run).
	Run func(context.Context, procutil.Cmd) ([]byte, error)
	// ProcFile is the file a process runs, wherever its path leads now.
	ProcFile func(int) (fs.FileInfo, error)
}

// Adapter is OpenCode behind the harness interface. Take is called as hook
// events arrive, Observe at each poll, the rest from anywhere.
type Adapter struct {
	cfg      Config
	db       reader
	versions versions
	// placed is what the login shell last said of OpenCode here; on this Mac,
	// what Config says.
	placed atomic.Pointer[places]

	// mu guards what the plugins reported and the last observation's view
	// of it.
	mu sync.Mutex
	// warm is when the plugins in OpenCode as the adapter started have had
	// time to report; zero once a look found none in it, since a TUI that
	// loads one later reports as it starts.
	warm time.Time
	// tuis and servers are the reporting processes still alive at the last
	// look, by process key.
	tuis    map[string]*tui
	servers map[string]*server
	// gone is how each TUI that exited since the last observation went: on
	// purpose if it said it was closing, else vanished.
	gone map[string]model.Exit
	// parents maps each subagent session to its parent; learned holds what
	// events said since the last read began, which that read may miss.
	parents map[string]string
	learned map[string]string
	// runs is the last observation's runs by session; work counts the
	// claimed sessions under each.
	runs map[string]run
	work map[string]model.WorkCounts
	// answers is where the plugin's word on each reply it was left goes, by the
	// reply's id.
	answers map[string]chan string
	// windows is each model's context window as a TUI last reported it;
	// servedBy is the server that passed each root session's latest event.
	windows  map[string]int64
	servedBy map[string]string

	// waiting counts transcript reads waiting for something new. warned
	// and lockWarned (Unix nanoseconds) rate-limit the log's warnings about
	// refused reads and a locked database.
	waiting    atomic.Int32
	warned     atomic.Int64
	lockWarned atomic.Int64
	// swept: the first look has dropped the replies an earlier node left.
	swept sync.Once
	// facts caches the last read of each session's facts (transcripts.go).
	factsMu sync.Mutex
	facts   map[string]factsRead

	// obsCache caches the last Observe database read (and verified V2 status)
	// keyed by dbStamp so unchanged polls skip opening SQLite.
	obsCacheMu sync.Mutex
	obsV2Stamp dbStamp
	obsStamp   dbStamp
	obsWant    []string
	obsGot     sessions

	// followEnds caches each followed session's end position keyed by dbStamp
	// so unchanged followOnce ticks skip opening SQLite and scanning tables.
	followMu   sync.Mutex
	followEnds map[followKey]followEnd

	// spokenLast is what there was to index as it was last listed.
	spokenMu   sync.Mutex
	spokenLast spokenSessions

	// pluginSeen and its answers cache the last look at attn's plugin:
	// installed that OpenCode's config holds one, of any attn; current that
	// it is this attn's (pluginCurrent).
	pluginMu   sync.Mutex
	pluginSeen []fs.FileInfo
	installed  bool
	current    bool

	// mintedAt and minted are the millisecond and counter of the last
	// session id minted (NewSession).
	mintMu   sync.Mutex
	mintedAt int64
	minted   uint64
}

// tui is an OpenCode TUI that reports its tabs. terminalID is its iTerm2
// session or Rex pane. A TUI also says closing when attn's plugin reloads,
// so its tabs stand until its process goes. missed means an observation
// found it gone without a closing report. waiting is the session it waits
// on its home screen to begin, under the id it was started with, since
// waitingSince. replies says that its plugin puts replies on a session's queue,
// hosted that it runs in attn's tmux.
type tui struct {
	key          string
	pid          int
	start        time.Time
	at           time.Time
	tabs         []model.HookTab
	screen       string
	waiting      *model.HookWaiting
	waitingSince time.Time
	version      string
	terminalID   string
	closing      bool
	missed       bool
	replies      bool
	hosted       bool
	place        *locate.Place
}

// server is an OpenCode server that reported; version is read once.
type server struct {
	key     string
	pid     int
	start   time.Time
	version *string
}

// run is a run of the last observation: its TUI's key ("" for a background
// run) and, for a background run, how its last TUI let it go. waiting says
// it was a session its TUI waited to begin, which the database doesn't hold
// yet.
type run struct {
	pane    string
	left    model.Exit
	waiting bool
}

// places is where OpenCode is and keeps what attn reads: the PATH it is
// looked for on first ("" for none but the daemon's own), its config folder
// and database, and the environment its commands run in.
type places struct {
	path, config, database string
	env                    []string
}

// New returns an adapter for cfg.
func New(cfg Config) *Adapter {
	if cfg.LookPath == nil {
		cfg.LookPath = exec.LookPath
	}
	if cfg.ProcInfo == nil {
		cfg.ProcInfo = platform.ProcBasic
	}
	if cfg.ProcArgs == nil {
		cfg.ProcArgs = platform.ProcArgs
	}
	if cfg.Locate == nil {
		cfg.Locate = locate.Local
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Run == nil {
		cfg.Run = procutil.Run
	}
	if cfg.ProcFile == nil {
		cfg.ProcFile = func(pid int) (fs.FileInfo, error) { return os.Stat(fmt.Sprintf("/proc/%d/exe", pid)) }
	}
	a := &Adapter{
		cfg:      cfg,
		versions: versions{run: cfg.Run, now: cfg.Now},
		db:       reader{path: cfg.Database, log: cfg.Statements},
		warm:     cfg.Now().Add(cfg.Warmup),
		tuis:     map[string]*tui{},
		servers:  map[string]*server{},
		gone:     map[string]model.Exit{},
		parents:  map[string]string{},
		learned:  map[string]string{},
		runs:     map[string]run{},
		work:     map[string]model.WorkCounts{},
		answers:  map[string]chan string{},
		windows:  map[string]int64{},
		servedBy: map[string]string{},
		facts:    map[string]factsRead{},
	}
	a.placed.Store(&places{config: cfg.ConfigDir, database: cfg.Database, env: cfg.Env})
	return a
}

func (*Adapter) ID() string { return ID }

func (*Adapter) Name() string { return Name }

// Matches reports whether argv is an OpenCode TUI.
func (*Adapter) Matches(argv []string) bool { return Matches(argv) }

func (*Adapter) Interpret(e model.HookEvent) harness.Signal { return Interpret(e) }

// Rules: events match by session, its database keeps no wait on you, the
// adapter reports how each run ended, and an event names each prompt taken off
// a session's queue.
func (*Adapter) Rules() harness.Rules { return harness.Rules{NamesQueued: true} }

// Recheck does nothing: every observation reads the database afresh.
func (*Adapter) Recheck(string) {}

// InstalledVersion is the version the path of the OpenCode at path names, as
// Homebrew's does, else what it says itself.
func (a *Adapter) InstalledVersion(path string) string {
	if v := InstalledVersion(path); v != "" {
		return v
	}
	return a.versions.of(path)
}

// Path is the configured OpenCode executable, else, on a host, the first on
// the login shell's PATH as last read, else opencode on attn's own; "" if
// none.
func (a *Adapter) Path() string {
	if a.cfg.Bin != "" {
		return a.cfg.Bin
	}
	if path := shellenv.Find(a.placed.Load().path, "opencode"); path != "" {
		return path
	}
	path, err := a.cfg.LookPath("opencode")
	if err != nil {
		return ""
	}
	return path
}

// Login takes where OpenCode is and keeps its files from env, the login
// shell's environment on a host as just read (harness.InLogin), which may have
// changed since attn started.
func (a *Adapter) Login(env []string) {
	if !a.cfg.OnHost {
		return
	}
	getenv := func(name string) string { return shellenv.Value(env, name) }
	now := &places{path: getenv("PATH"), config: ConfigDir(getenv, a.cfg.UserHome), database: DatabasePath(getenv, a.cfg.UserHome), env: env}
	was := a.placed.Swap(now)
	if was.config != now.config || was.database != now.database {
		a.cfg.Log.Info("the login shell keeps OpenCode's files elsewhere now", "config_moved", was.config != now.config, "database_moved", was.database != now.database)
	}
}

// database reads OpenCode's database where it is now.
func (a *Adapter) database() reader {
	r := a.db
	r.path = a.placed.Load().database
	return r
}

// HooksInstalled reports whether OpenCode's config holds attn's plugin, from
// any attn; on a host, this attn's, since a start there puts it in where it
// isn't.
func (a *Adapter) HooksInstalled() bool {
	installed, current := a.plugin()
	return installed && (current || !a.cfg.OnHost)
}

// plugin reports whether OpenCode's config holds attn's plugin, and whether
// that is this attn's, rereading the files only when they change.
func (a *Adapter) plugin() (installed, current bool) {
	a.pluginMu.Lock()
	defer a.pluginMu.Unlock()
	dir := PluginDir(a.placed.Load().config)
	seen := make([]fs.FileInfo, len(pluginNames))
	for i, name := range pluginNames {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				a.cfg.Log.Debug("can't read attn's plugin in OpenCode", "err", err)
			}
			a.pluginSeen, a.installed, a.current = nil, false, false
			return false, false
		}
		seen[i] = info
	}
	if slices.EqualFunc(seen, a.pluginSeen, sameFile) {
		return a.installed, a.current
	}
	a.installed = true
	for _, name := range pluginNames {
		a.installed = a.installed && beginsAsAttns(filepath.Join(dir, name))
	}
	a.current = a.installed && a.pluginCurrent() == nil
	a.pluginSeen = seen
	return a.installed, a.current
}

// sameFile reports whether a and b are one file, not written since.
func sameFile(a, b fs.FileInfo) bool {
	return os.SameFile(a, b) && a.ModTime().Equal(b.ModTime()) && a.Size() == b.Size()
}

// Take takes e as it arrives (harness.Reported). Plugin reports are kept
// and return false. Any other event also marks its server as running, and
// comes back for the node to link: a subagent's event under its root's
// session, with Subagent set.
func (a *Adapter) Take(e model.HookEvent) (model.HookEvent, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch e.Event {
	case ReportTabs:
		a.reportTabs(e)
		return e, false
	case ReportServer:
		a.noteServer(e)
		return e, false
	case ReportReply:
		a.answered(e)
		return e, false
	}
	server, served := a.noteServer(e)
	if e.Event == EventCreated && e.Parent != "" && e.Parent != e.SessionID {
		a.parents[e.SessionID], a.learned[e.SessionID] = e.Parent, e.Parent
	}
	if e.SessionID == globalSession {
		return e, false
	}
	if root := a.rootOf(e.SessionID); root != e.SessionID {
		e.SessionID, e.Subagent = root, true
	}
	if served {
		a.servedBy[e.SessionID] = server
	}
	return e, true
}

// reportTabs keeps a TUI's report unless it is older than the last one
// (their hooks race). A closing TUI keeps its tabs until its process goes,
// since its plugin also says closing when it reloads. Callers hold mu.
func (a *Adapter) reportTabs(e model.HookEvent) {
	t := a.tuiOf(e)
	if t == nil || e.At.Before(t.at) {
		return
	}
	t.at = e.At
	t.closing, t.replies, t.hosted = e.Kind == kindClosing, e.Replies, e.Hosted
	if !t.closing {
		t.tabs, t.screen = e.Tabs, e.Screen
		if e.Waiting != nil && (t.waiting == nil || *t.waiting != *e.Waiting) {
			t.waitingSince = e.At
		}
		t.waiting = e.Waiting
	}
	const maxModelWindows = 256
	for _, tab := range e.Tabs {
		if tab.Model != "" && tab.Window > 0 {
			if _, exists := a.windows[tab.Model]; !exists && len(a.windows) >= maxModelWindows {
				rebuilt := make(map[string]int64, len(a.tuis))
				for _, known := range a.tuis {
					for _, kt := range known.tabs {
						if kt.Model != "" && kt.Window > 0 && len(rebuilt) < maxModelWindows-1 {
							rebuilt[kt.Model] = kt.Window
						}
					}
				}
				a.windows = rebuilt
			}
			a.windows[tab.Model] = tab.Window
		}
	}
	if e.Version != "" {
		t.version = e.Version
	}
	if model.ValidTerminalID(e.TerminalID) {
		t.terminalID = e.TerminalID
	}
}

// tuiOf is the TUI that made e: the process in the hook's ancestry that the
// report names (the hook's parent if it names none); else a known TUI with
// that pid, which may have exited as its hook began, as after a closing
// report, leaving the hook to launchd. A pid no ancestry has named is never
// trusted on the report's word. Callers hold mu.
func (a *Adapter) tuiOf(e model.HookEvent) *tui {
	for _, key := range e.Ancestry {
		pid, start, ok := node.ParseProcessKey(key)
		if !ok || (e.PID != 0 && pid != e.PID) {
			continue
		}
		key = knownAs(a.tuis, key, pid, start)
		t := a.tuis[key]
		if t == nil {
			t = &tui{key: key, pid: pid, start: start}
			a.tuis[key] = t
		}
		return t
	}
	for _, t := range a.tuis {
		if e.PID != 0 && t.pid == e.PID {
			return t
		}
	}
	return nil
}

// noteServer records the server that ran e's hook, and returns its key;
// false if e names none. Callers hold mu.
func (a *Adapter) noteServer(e model.HookEvent) (string, bool) {
	key, pid, start, ok := reporter(e)
	if !ok {
		return "", false
	}
	key = knownAs(a.servers, key, pid, start)
	if _, known := a.servers[key]; !known {
		a.servers[key] = &server{key: key, pid: pid, start: start}
	}
	return key, true
}

// knownAs maps key, the process pid begun at start as a hook named it, to
// the key known holds that process under, if any: the same pid, its start
// within platform.StartSlack. Each hook reads the start itself, and on Linux
// two readings of one process can differ by a hundredth of a second. A
// process given the pid since began later than that: the first had begun,
// reported and ended, and every other pid had been used.
func knownAs[P any](known map[string]P, key string, pid int, start time.Time) string {
	if _, ok := known[key]; ok {
		return key
	}
	for k := range known {
		if p, s, ok := node.ParseProcessKey(k); ok && p == pid && s.Sub(start).Abs() <= platform.StartSlack {
			return k
		}
	}
	return key
}

// reporter is the hook's parent process: the OpenCode TUI or server that
// spawned attn hook opencode.
func reporter(e model.HookEvent) (string, int, time.Time, bool) {
	if len(e.Ancestry) == 0 {
		return "", 0, time.Time{}, false
	}
	pid, start, ok := node.ParseProcessKey(e.Ancestry[0])
	return e.Ancestry[0], pid, start, ok
}

// rootOf is session's root as far as parents knows. Callers hold mu.
func (a *Adapter) rootOf(session string) string {
	for range maxDepth {
		parent, ok := a.parents[session]
		if !ok {
			break
		}
		session = parent
	}
	return session
}

// Shows reports whether a TUI shows session or its root, or it was a run
// at the last observation (harness.Reported). A session no TUI shows (from
// opencode run) is no run.
func (a *Adapter) Shows(session string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	root := a.rootOf(session)
	if _, ok := a.runs[root]; ok {
		return true
	}
	for _, t := range a.tuis {
		if slices.ContainsFunc(t.sessions(), func(id string) bool { return a.rootOf(id) == root }) {
			return true
		}
	}
	return false
}

// Server is the server running session (harness.Served): the live one that
// passed its root's latest event, else the only one; false if none is known
// or several run and none passed its events.
func (a *Adapter) Server(session string) (int, time.Time, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.servers[a.servedBy[a.rootOf(session)]]
	if !ok && len(a.servers) == 1 {
		for _, only := range a.servers {
			s, ok = only, true
		}
	}
	if !ok {
		return 0, time.Time{}, false
	}
	return s.pid, s.start, true
}

// Reporting counts the live reporting servers and TUIs at the last look.
func (a *Adapter) Reporting() model.Reporting {
	a.mu.Lock()
	defer a.mu.Unlock()
	return model.Reporting{Servers: len(a.servers), TUIs: len(a.tuis)}
}

// Observe reports OpenCode's sessions as runs. A root session a live TUI
// shows is an interactive run there; one whose turn continues after its
// last TUI let it go is a background run until the turn ends. A session no
// TUI showed (from opencode run) is never a run; a subagent's belongs to
// its root. Without attn's plugin it sees nothing, and while warm is ahead it
// returns harness.NotYet. A missing database is empty unless sessions were
// expected; then, or if it isn't OpenCode 2's or stays locked, Observe fails.
func (a *Adapter) Observe(ctx context.Context) (harness.Observation, error) {
	a.swept.Do(a.dropReplies)
	obs := harness.Observation{Path: a.Path()}
	if installed, _ := a.plugin(); !installed {
		a.mu.Lock()
		a.runs, a.warm = map[string]run{}, time.Time{}
		a.mu.Unlock()
		return obs, nil
	}
	a.mu.Lock()
	if a.cfg.Now().Before(a.warm) {
		defer a.mu.Unlock()
		return obs, &harness.NotYet{Why: "waiting for attn's plugins in OpenCode to report, as attn has just started", Until: a.warm}
	}
	a.prune()
	want, expected := a.wanted(), a.expects()
	a.learned = map[string]string{}
	a.mu.Unlock()

	db := a.database()
	var (
		got    sessions
		err    error
		before dbStamp
		cached bool
	)
	if db.log == nil {
		before = db.stamp()
		if before.valid {
			a.obsCacheMu.Lock()
			switch {
			case len(want) == 0 && !expected && before == a.obsV2Stamp:
				got = sessions{rows: map[string]session{}, root: map[string]string{}, usage: map[string]usage{}}
				cached = true
			case len(want) > 0 && before == a.obsStamp && slices.Equal(want, a.obsWant):
				got = sessions{rows: maps.Clone(a.obsGot.rows), root: a.obsGot.root, usage: a.obsGot.usage}
				cached = true
			}
			a.obsCacheMu.Unlock()
		}
	}
	if !cached {
		got, err = db.read(ctx, want)
		if err == nil && before.valid && db.stamp() == before {
			a.obsCacheMu.Lock()
			a.obsV2Stamp = before
			if len(want) > 0 {
				a.obsStamp = before
				a.obsWant = slices.Clone(want)
				a.obsGot = sessions{rows: maps.Clone(got.rows), root: got.root, usage: got.usage}
			}
			a.obsCacheMu.Unlock()
		}
	}
	switch {
	case errors.Is(err, ErrNoDatabase) && expected:
		// The database moved or went while TUIs show sessions; that
		// says nothing of how they ended.
		return obs, fmt.Errorf("%w at %s, though attn's plugins in OpenCode report sessions", err, a.placed.Load().database)
	case errors.Is(err, ErrNoDatabase):
		got = sessions{rows: map[string]session{}, root: map[string]string{}, usage: map[string]usage{}}
	case err != nil:
		return obs, err
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	a.learn(got)
	obs.Runs, obs.Exits = a.place(got)
	obs.ServerVersion = a.serverVersion()
	return obs, nil
}

// prune drops TUIs and servers whose processes have gone. A TUI that didn't
// say it was closing gets one more observation, for a closing report its
// hook may still be delivering, before it counts as vanished. Callers hold
// mu.
func (a *Adapter) prune() {
	for key, t := range a.tuis {
		switch {
		case a.alive(t.pid, t.start):
			t.missed = false
		case !t.closing && !t.missed:
			t.missed = true
		default:
			delete(a.tuis, key)
			// Dropped at a look whose read failed, then named by another
			// start in its closing report, it is still the TUI that went.
			key = knownAs(a.gone, key, t.pid, t.start)
			a.gone[key] = model.ExitVanished
			if t.closing {
				a.gone[key] = model.ExitOnPurpose
			}
		}
	}
	for key, s := range a.servers {
		if !a.alive(s.pid, s.start) {
			delete(a.servers, key)
		}
	}
}

// alive reports whether pid is still the process that began at start, not
// a later one reusing the pid, nor dead, though its parent hasn't collected it.
func (a *Adapter) alive(pid int, start time.Time) bool {
	p, err := a.cfg.ProcInfo(pid)
	return err == nil && !p.Dead && p.Start.Sub(start).Abs() <= platform.StartSlack
}

// wanted is the sessions to read: those the TUIs show and the last
// observation's runs, sorted. Callers hold mu.
func (a *Adapter) wanted() []string {
	var ids []string
	for _, t := range a.tuis {
		ids = append(ids, t.sessions()...)
	}
	for session := range a.runs {
		ids = append(ids, session)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// expects reports whether the database should hold a session: one a TUI
// shows in its tabs or on its screen, or a run of the last observation that
// wasn't waiting to begin. Callers hold mu.
func (a *Adapter) expects() bool {
	for _, t := range a.tuis {
		if len(t.tabs) > 0 || t.screen != "" {
			return true
		}
	}
	for _, r := range a.runs {
		if !r.waiting {
			return true
		}
	}
	return false
}

// sessions is the sessions t shows in its tabs and on its screen, and the
// one it waits to begin.
func (t *tui) sessions() []string {
	out := make([]string, 0, len(t.tabs)+2)
	for _, tab := range t.tabs {
		out = append(out, tab.SessionID)
	}
	if t.screen != "" {
		out = append(out, t.screen)
	}
	if t.waiting != nil {
		out = append(out, t.waiting.SessionID)
	}
	return out
}

// onScreen is the session on t's screen, or the one its home screen waits
// to begin; "" for neither.
func (t *tui) onScreen() string {
	if t.waiting != nil && t.screen == "" {
		return t.waiting.SessionID
	}
	return t.screen
}

// learn replaces parents with got's, plus what events said since the read
// began. Callers hold mu.
func (a *Adapter) learn(got sessions) {
	parents := maps.Clone(got.root)
	for _, s := range got.rows {
		if s.Parent != "" {
			parents[s.ID] = s.Parent
		}
	}
	maps.Copy(parents, a.learned)
	a.parents = parents
}

// place is the runs got shows, and how each of the last observation's runs
// that is gone ended, by run key. Callers hold mu.
func (a *Adapter) place(got sessions) ([]node.Run, map[string]model.Exit) {
	served := len(a.servers) > 0
	a.work = workOf(got, served)
	waiting := a.awaitBegin(got)
	shows := a.shows(got)
	spentByRoot := allSpent(got)
	next := map[string]run{}
	runs := make([]node.Run, 0, len(shows))
	for root, ts := range shows {
		pane := a.paneOf(root, ts)
		runs = append(runs, a.runOf(got, root, served, pane, spentByRoot[root]))
		next[root] = run{pane: pane.key, waiting: waiting[root]}
	}
	exits := map[string]model.Exit{}
	for root, prev := range a.runs {
		if _, shown := next[root]; shown {
			continue
		}
		left := prev.left
		if prev.pane != "" {
			left = a.letGo(prev.pane)
		}
		if row, ok := got.rows[root]; ok && isRoot(row) && !row.Suspended.IsZero() {
			runs = append(runs, a.runOf(got, root, served, nil, spentByRoot[root]))
			next[root] = run{left: left}
			continue
		}
		exits[RunKey(root)] = left
	}
	slices.SortFunc(runs, func(x, y node.Run) int { return cmp.Compare(x.Key, y.Key) })
	a.runs, a.gone = next, map[string]model.Exit{}
	// servedBy matters only while a session is a run.
	maps.DeleteFunc(a.servedBy, func(session, _ string) bool {
		_, ok := next[session]
		return !ok
	})
	return runs, exits
}

// awaitBegin adds to got a row for each session a TUI waits to begin that
// neither the database nor another TUI's tabs or screen holds, as OpenCode
// shows a session never prompted: in its folder, untitled, since the TUI
// began to wait. It returns those sessions. Once the first prompt writes
// the session's row, it is the same run, read from the database. Callers
// hold mu.
func (a *Adapter) awaitBegin(got sessions) map[string]bool {
	out := map[string]bool{}
	for _, key := range slices.Sorted(maps.Keys(a.tuis)) {
		w := a.tuis[key].waiting
		if w == nil || out[w.SessionID] || a.shownElsewhere(w.SessionID) {
			continue
		}
		if _, ok := got.rows[w.SessionID]; ok {
			continue
		}
		got.rows[w.SessionID] = session{ID: w.SessionID, Directory: w.Folder, Created: a.tuis[key].waitingSince}
		out[w.SessionID] = true
	}
	return out
}

// shownElsewhere reports whether a TUI shows session in its tabs or on its
// screen, which only a session the database holds can be. Callers hold mu.
func (a *Adapter) shownElsewhere(session string) bool {
	for _, t := range a.tuis {
		if t.screen == session || slices.ContainsFunc(t.tabs, func(tab model.HookTab) bool { return tab.SessionID == session }) {
			return true
		}
	}
	return false
}

// shows maps each root session in got to the TUIs showing it, in key order;
// showing a subagent's session shows its root. Callers hold mu.
func (a *Adapter) shows(got sessions) map[string][]*tui {
	keys := make([]string, 0, len(a.tuis))
	for key := range a.tuis {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	shows := map[string][]*tui{}
	for _, key := range keys {
		t := a.tuis[key]
		for _, id := range t.sessions() {
			root := a.rootOf(id)
			row, ok := got.rows[root]
			if ok && isRoot(row) && !slices.Contains(shows[root], t) {
				shows[root] = append(shows[root], t)
			}
		}
	}
	return shows
}

// isRoot reports whether s can be a run: not a subagent's, not archived.
func isRoot(s session) bool { return s.Parent == "" && s.Archived.IsZero() }

// paneOf picks root's pane from ts: the TUI attn hosts with root on screen, whatever
// TUIs of yours show it too, else one with root in front or on screen, else the
// first. Callers hold mu.
func (a *Adapter) paneOf(root string, ts []*tui) *tui {
	for _, t := range ts {
		if t.hosted && a.rootOf(t.onScreen()) == root {
			return t
		}
	}
	for _, t := range ts {
		if a.rootOf(t.onScreen()) == root {
			return t
		}
		for _, tab := range t.tabs {
			if tab.Active && tab.SessionID == root {
				return t
			}
		}
	}
	return ts[0]
}

// tabOf is root's 1-based place among t's tabs: the first tab showing root,
// else one showing a subagent under it. Nil if t has fewer than two tabs or
// shows root only on screen. Callers hold mu.
func (a *Adapter) tabOf(root string, t *tui) *model.Tab {
	if len(t.tabs) < 2 {
		return nil
	}
	i := slices.IndexFunc(t.tabs, func(tab model.HookTab) bool { return tab.SessionID == root })
	if i < 0 {
		i = slices.IndexFunc(t.tabs, func(tab model.HookTab) bool { return a.rootOf(tab.SessionID) == root })
	}
	if i < 0 {
		return nil
	}
	return &model.Tab{N: i + 1, Of: len(t.tabs)}
}

// letGo is how TUI key let go of a session: on purpose if it lives (its
// tab closed) or said it was closing, else vanished. Callers hold mu.
func (a *Adapter) letGo(key string) model.Exit {
	if exit, ok := a.gone[key]; ok {
		return exit
	}
	return model.ExitOnPurpose
}

// runOf is root's run in pane (nil for a background run), including its
// subagents' work and spend. A turn done while a subagent still runs sets
// ShellLeft. Callers hold mu.
func (a *Adapter) runOf(got sessions, root string, served bool, pane *tui, spent model.Spent) node.Run {
	s := got.rows[root]
	d := mapSession(s, served)
	u := got.usage[root]
	r := node.Run{
		Key: RunKey(s.ID), Harness: ID, Kind: model.KindBackground, StartedAt: s.Created, Cwd: textutil.Clean(s.Directory, maxCwdRunes),
		Conversation: node.Conversation{
			SessionID: textutil.Clean(s.ID, maxIDRunes), Title: titleOf(s), Model: textutil.Clean(cmp.Or(u.model, s.Model), maxModelRunes),
			Context: node.Context{Tokens: u.tokens, Window: a.windows[u.model]},
			Spent:   &spent,
		},
		Activity: d.activity, Because: d.because, Detail: textutil.Clean(d.detail, maxDetailRunes), ChangedAt: d.since, By: node.ByPoll,
		Work: a.work[root],
	}
	r.ShellLeft = r.Because == model.BecauseTurnDone && r.Work.Any()
	if pane != nil {
		place := a.placeOf(pane)
		r.Kind = model.KindInteractive
		r.Pane = node.Pane{Key: pane.key, PID: pane.pid, StartedAt: pane.start, Screen: a.rootOf(pane.onScreen()) == root}
		r.Tab = a.tabOf(root, pane)
		r.TTY, r.Terminal, r.Version = place.TTY, place.App, textutil.Clean(pane.version, maxVerRunes)
		if r.Terminal.NamesTab(pane.terminalID) {
			r.TerminalID = pane.terminalID
		}
	}
	if r.Version == "" {
		r.Version = textutil.Clean(a.serverVersion(), maxVerRunes)
	}
	return r
}

// allSpent sums each root's spend with every session under it in one pass;
// OpenCode records each session's own only.
func allSpent(got sessions) map[string]model.Spent {
	out := make(map[string]model.Spent, len(got.rows))
	for id, s := range got.rows {
		if s.Parent == "" {
			out[id] = addSpent(out[id], s.Spent)
		}
	}
	for id, root := range got.root {
		out[root] = addSpent(out[root], got.rows[id].Spent)
	}
	return out
}

func addSpent(a, b model.Spent) model.Spent {
	a.Input += b.Input
	a.Output += b.Output
	a.Reasoning += b.Reasoning
	a.CacheRead += b.CacheRead
	a.CacheWrite += b.CacheWrite
	a.CostUSD += b.CostUSD
	return a
}

// workOf counts each root's claimed subagent sessions; none count while no
// server runs to hold the claims.
func workOf(got sessions, served bool) map[string]model.WorkCounts {
	out := map[string]model.WorkCounts{}
	if !served {
		return out
	}
	for id, root := range got.root {
		if !got.rows[id].Suspended.IsZero() {
			c := out[root]
			c.Add(model.WorkSubagent)
			out[root] = c
		}
	}
	return out
}

// placeOf is where t runs, read once since a TUI never moves. Callers hold
// mu.
func (a *Adapter) placeOf(t *tui) locate.Place {
	if t.place == nil {
		place, err := a.cfg.Locate(t.pid)
		if err != nil {
			a.cfg.Log.Debug("can't tell where an OpenCode TUI runs", "pid", t.pid, "err", err)
		}
		t.place = &place
	}
	return *t.place
}

// serverVersion is the first version a running server's executable path
// names, or that attn read of the file it runs, read once per server.
// Callers hold mu.
func (a *Adapter) serverVersion() string {
	keys := make([]string, 0, len(a.servers))
	for key := range a.servers {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		s := a.servers[key]
		if s.version == nil {
			var v string
			if argv, err := a.cfg.ProcArgs(s.pid); err == nil && len(argv) > 0 {
				v = VersionOfPath(argv[0])
			}
			if v == "" {
				if info, err := a.cfg.ProcFile(s.pid); err == nil {
					v = a.versions.known(info)
				}
			}
			s.version = &v
		}
		if *s.version != "" {
			return *s.version
		}
	}
	return ""
}
