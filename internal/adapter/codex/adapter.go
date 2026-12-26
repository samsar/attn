package codex

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/looks"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/shellenv"
	"github.com/samsar/attn/internal/terminal/locate"
)

// Name is Codex's display name.
const Name = "Codex"

// keyPrefix begins the key of a run that is a thread of Codex's daemon, not a
// process.
const keyPrefix = "codex:"

// RunKey is the run key of a thread the daemon runs.
func RunKey(thread string) string { return keyPrefix + thread }

var (
	_ harness.Harness     = (*Adapter)(nil)
	_ harness.Hooked      = (*Adapter)(nil)
	_ harness.Approved    = (*Adapter)(nil)
	_ harness.Listens     = (*Adapter)(nil)
	_ harness.Served      = (*Adapter)(nil)
	_ harness.HostsAlone  = (*Adapter)(nil)
	_ harness.Versioned   = (*Adapter)(nil)
	_ harness.Transcripts = (*Adapter)(nil)
	_ harness.Tokens      = (*Adapter)(nil)
	_ harness.Metered     = (*Adapter)(nil)
	_ harness.SignIns     = (*Adapter)(nil)
	_ harness.Refreshes   = (*Adapter)(nil)
	_ harness.Homed       = (*Adapter)(nil)
	_ harness.Arguments   = (*Adapter)(nil)
	_ harness.InLogin     = (*Adapter)(nil)
	_ harness.Queues      = (*Adapter)(nil)
	_ harness.Restarts    = (*Adapter)(nil)
	_ harness.Quits       = (*Adapter)(nil)
	_ harness.Ending      = (*Adapter)(nil)
	_ harness.Moves       = (*Adapter)(nil)
	_ harness.Relists     = (*Adapter)(nil)
)

// Config configures an Adapter. The function fields are test seams; New fills
// in the real ones when nil.
type Config struct {
	// Bin is Codex's executable (ATTN_CODEX_BIN, else config.yaml's path:);
	// empty looks it up on PATH.
	Bin string
	// Home is Codex's, CODEX_HOME or ~/.codex.
	Home string
	// Env is the environment Codex is asked things in, cleaned.
	Env []string
	// User is whose processes are looked at.
	User int
	// OnHost says a host's node runs it: Codex is then where the login shell
	// finds it, and is asked things in that shell's environment (Login). UserHome
	// is the home folder there, and WorkDir a folder of attn's to ask in.
	OnHost            bool
	UserHome, WorkDir string
	Log               *slog.Logger

	LookPath  func(string) (string, error)
	Processes func() ([]platform.Proc, error)
	ProcArgs  func(int) ([]string, error)
	ProcEnv   func(int) ([]string, error)
	ProcVar   func(int, string) (string, error)
	ProcExe   func(int) (string, error)
	ProcDir   func(int) (string, error)
	OpenFiles func(int) ([]platform.OpenFile, error)
	// Stat says what is at a folder's path, following links.
	Stat func(string) (fs.FileInfo, error)
	// Locate finds a TUI's tty and terminal app.
	Locate func(int) (locate.Place, error)
	Now    func() time.Time
	// Run runs codex login status.
	Run func(context.Context, procutil.Cmd) ([]byte, error)
}

// Adapter is Codex behind the harness interface. Take is called as hook events
// arrive, Observe at each poll, the rest from anywhere.
type Adapter struct {
	cfg   Config
	read  *Reader
	trust trust
	meter metering
	// login is a host's login shell's environment as last read, nil before.
	login atomic.Pointer[loginEnv]
	// whole bounds a look at all of Codex, each one at the locks of a process,
	// about one at the file it runs or its folder, begun one at a process it has
	// begun, and dirs one at the folder a session or a TUI works in.
	whole, each, about, begun, dirs *looks.Looks
	// late are the questions about a process that were answered too late when last
	// asked, those of a look that failed since included. Only a look uses it, and
	// one goes on at a time.
	late map[string]lateAnswer

	// mu guards what the hooks said and the last look's view.
	mu   sync.Mutex
	told told
	seen view
}

// told is what the hooks said that a look needs, by thread.
type told struct {
	// closed is when Codex said it let a thread go (SessionEnd), and asked
	// when a subagent last asked you for something.
	closed, asked map[string]time.Time
	// prompted is when you last prompted a thread, or steered it.
	prompted map[string]time.Time
	// list is when there was last reason to list the rollouts anew: a thread was
	// prompted, so one may have a rollout that had none, or a session may be ended
	// by what the next look says.
	list time.Time
}

func (t told) clone() told {
	return told{closed: maps.Clone(t.closed), asked: maps.Clone(t.asked), prompted: maps.Clone(t.prompted), list: t.list}
}

// New returns an adapter for cfg.
func New(cfg Config) *Adapter {
	if cfg.LookPath == nil {
		cfg.LookPath = exec.LookPath
	}
	if cfg.Processes == nil {
		cfg.Processes = platform.Processes
	}
	if cfg.ProcArgs == nil {
		cfg.ProcArgs = platform.ProcArgs
	}
	if cfg.ProcEnv == nil {
		cfg.ProcEnv = platform.ProcEnv
	}
	if cfg.ProcVar == nil {
		cfg.ProcVar = platform.ProcVar
	}
	if cfg.ProcExe == nil {
		cfg.ProcExe = platform.ProcExe
	}
	if cfg.Stat == nil {
		cfg.Stat = os.Stat
	}
	if cfg.ProcDir == nil {
		cfg.ProcDir = platform.ProcDir
	}
	if cfg.OpenFiles == nil {
		cfg.OpenFiles = platform.OpenFiles
	}
	if cfg.Locate == nil {
		cfg.Locate = func(pid int) (locate.Place, error) { return locate.Process(pid, platform.ProcInfo) }
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Run == nil {
		cfg.Run = procutil.Run
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if dir, err := filepath.Abs(cfg.Home); err == nil {
		cfg.Home = dir // Codex is asked about it from inside it
	}
	read := NewReader(cfg.Home, cfg.Log)
	read.openFiles, read.now = cfg.OpenFiles, cfg.Now
	return &Adapter{
		cfg: cfg, read: read, trust: trust{onHost: cfg.OnHost}, whole: looks.New(cfg.Log, observeLimit, 1), each: looks.New(cfg.Log, lookLimit, maxStuck),
		meter: metering{looks: looks.New(cfg.Log, usageLimit, 1)},
		about: looks.New(cfg.Log, lookLimit, maxStuck), begun: looks.New(cfg.Log, lookLimit, maxStuck), dirs: looks.New(cfg.Log, lookLimit, maxStuck),
		late: map[string]lateAnswer{},
		told: told{closed: map[string]time.Time{}, asked: map[string]time.Time{}, prompted: map[string]time.Time{}},
	}
}

func (*Adapter) ID() string { return ID }

func (*Adapter) Name() string { return Name }

// Matches reports whether argv is a Codex TUI.
func (*Adapter) Matches(argv []string) bool { return Matches(argv) }

func (*Adapter) Interpret(e model.HookEvent) harness.Signal { return Interpret(e) }

// Rules are that events match by session, since the hooks of a thread on the
// daemon run there, and that a thread's rollout says when its turns begin and
// end, though nothing of a request that waits on you.
func (*Adapter) Rules() harness.Rules { return harness.Rules{RecordsTurns: true} }

// Recheck does nothing: every look reads what changed.
func (*Adapter) Recheck(string) {}

// HooksInstalled reports whether Codex runs attn's hooks: they are in its
// hooks.json, and you trust them.
func (a *Adapter) HooksInstalled() bool {
	said, _ := a.standing()
	return said == HooksTrusted
}

// HooksWaiting is what you do for Codex to run attn's hooks, "" unless they
// wait for it.
func (a *Adapter) HooksWaiting() string {
	switch said, _ := a.standing(); {
	case said != HooksUntrusted:
		return ""
	case a.cfg.OnHost:
		return TrustThere
	}
	return Trust
}

// HooksUnsure is why nothing tells that Codex runs attn's hooks, which are in
// its hooks.json; "" where something does, or they aren't.
func (a *Adapter) HooksUnsure() string {
	_, unsure := a.standing()
	return unsure
}

// HostsAlone: a Codex attn starts runs its own threads (noDaemon).
func (*Adapter) HostsAlone() {}

// Restarts: a Codex attn hosts exits as it is asked to, and a resume goes on with
// its thread.
func (*Adapter) Restarts() {}

// Quits: ctrl+c closes a dialog, clears a draft or stops the turn, and then quits,
// which ends the thread's commands and runs its last hooks, where a hangup ends
// Codex at once and leaves a running command. It asks first, and never quits,
// while another of its sessions is in a turn.
func (*Adapter) Quits() {}

// Shares reports whether argv is one of Codex's shared servers: its daemon and
// what updates that, which on Linux stay children of the TUI that started them, or
// any other app-server.
func Shares(argv []string) bool {
	switch ProgramOf(argv) {
	case ProgramDaemon, ProgramUpdater, ProgramServer:
		return true
	case NotCodex, ProgramTUI, ProgramExec, ProgramCommand:
	}
	return false
}

// End is SIGTERM, which ends a TUI at once, with the terminal's modes left on
// (model.HarnessWords' LeavesModes): only its terminal could have it quit.
func (*Adapter) End() (syscall.Signal, time.Duration) {
	return syscall.SIGTERM, model.HarnessWordsOf(ID).ExitWait(nil)
}

// Moves says why a TUI started as argv can't be moved, as by an option that a
// resume wouldn't give back (Loses).
func (*Adapter) Moves(argv []string) string {
	if !Matches(argv) {
		return "attn can't tell how its Codex was started"
	}
	if commandOf(argv[1:]) == "agents" {
		return "it runs codex agents, where several sessions can be at work, and attn would move one alone: quit it there, and u resumes a session of it in attn's tmux"
	}
	if option := Loses(argv[1:]); option != "" {
		return "it was started with " + option + ", which attn starts no Codex with, so moving it would lose that"
	}
	return ""
}

// InstalledVersion is the version of the Codex at path: of the one the last look
// found, as it found it, since following a path's links can block.
func (a *Adapter) InstalledVersion(path string) string {
	a.mu.Lock()
	seen := a.seen
	a.mu.Unlock()
	if path != "" && path == seen.path {
		return seen.version
	}
	return InstalledVersion(path)
}

// Read reads a thread's transcript, a subagent's, or a command's output.
func (a *Adapter) Read(ctx context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	return a.read.Read(ctx, q)
}

// Search finds the records of a thread, or of q.Item, a piece of its work, that
// hold every word of q.Search.
func (a *Adapter) Search(ctx context.Context, q node.SearchQuery) (model.Matches, error) {
	return a.read.Search(ctx, q)
}

// Facts is what a thread says since q.Since.
func (a *Adapter) Facts(ctx context.Context, q node.FactsQuery) (model.Facts, error) {
	return a.read.Facts(ctx, q)
}

// Running is nothing: a look reads each session's work with it.
func (*Adapter) Running(node.WorkQuery) (model.WorkCounts, []string) { return model.WorkCounts{}, nil }

// KeepWork does nothing: a look keeps what it read of the sessions it shows.
func (*Adapter) KeepWork(int) {}

// Work lists a thread's background work, less the commands that the last look
// found no process for.
func (a *Adapter) Work(ctx context.Context, q node.WorkQuery) (model.Work, error) {
	w, err := a.read.Work(ctx, q)
	if err != nil {
		return w, err
	}
	a.mu.Lock()
	seen := a.seen
	a.mu.Unlock()
	seen.settle(&w, q.SessionID)
	return w, nil
}

// Path is the configured Codex executable, else, on a host, the first on the
// login shell's PATH as last read, else codex on attn's own; "" if none.
func (a *Adapter) Path() string {
	if a.cfg.Bin != "" {
		return a.cfg.Bin
	}
	if login := a.login.Load(); login != nil {
		if path := shellenv.Find(login.path, "codex"); path != "" {
			return path
		}
	}
	path, err := a.cfg.LookPath("codex")
	if err != nil {
		return ""
	}
	return path
}

// Take notes what e, as it arrives, says that the next look needs, and leaves
// it for the node to link by its session, the root thread's.
func (a *Adapter) Take(e model.HookEvent) (model.HookEvent, bool) {
	a.trust.heard.Store(true)
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case e.Event == HookSessionEnd:
		a.told.closed[e.SessionID] = e.At
	case e.Event == HookSessionStart, e.Event == HookUserPromptSubmit:
		a.told.list = a.cfg.Now()
		if e.Event == HookUserPromptSubmit && !e.Subagent {
			a.told.prompted[e.SessionID] = latest(a.told.prompted[e.SessionID], e.At)
		}
	case e.Event == HookPermissionRequest && e.Agent != "" && e.Kind != ReviewerCodex:
		a.told.asked[e.Agent] = e.At
	case e.Event == HookSubagentStop:
		delete(a.told.asked, e.Agent)
	case e.Event == HookPreModelRequest && !e.Subagent && a.sleepsOn(e.SessionID):
		e.Kind = kindAwake
	case e.Event == HookStop && !e.Subagent && a.seen.leaves(e.SessionID):
		// Whatever you typed since: it may have answered another.
		e.Kind = kindLeaves
	}
	return e, true
}

// sleepsOn reports whether thread was last seen sleeping on a question, and you
// have typed nothing in it since it began to. Callers hold mu.
func (a *Adapter) sleepsOn(thread string) bool {
	s := a.seen.cards[thread].status
	return s.sleepsOn() && !a.told.prompted[thread].After(s.Slept)
}

// Shows reports whether a TUI or the daemon ran session at the last look. One
// of codex exec's, or of an editor's, has no run by design.
func (a *Adapter) Shows(session string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.seen.holds(session)
}

// Server is the daemon that runs session, as last seen; false for a session of
// a TUI's own.
func (a *Adapter) Server(session string) (int, time.Time, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, ok := a.seen.runs[RunKey(session)]
	if !ok {
		return 0, time.Time{}, false
	}
	return r.by.pid, r.by.start, true
}

// Observe reports Codex's sessions as runs, in one bounded look whose late
// answer counts for nothing.
func (a *Adapter) Observe(ctx context.Context) (harness.Observation, error) {
	a.mu.Lock()
	was, heard := a.seen, a.told.clone()
	a.mu.Unlock()
	now, err := looks.Do(ctx, a.whole, "codex", func() (view, error) {
		ctx, cancel := context.WithTimeout(ctx, observeLimit)
		defer cancel()
		return a.look(ctx, was, heard)
	})
	if err != nil {
		return harness.Observation{Path: was.path}, fmt.Errorf("look at Codex: %w", err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.seen = now
	a.forget(now)
	return now.observation(), nil
}

// Relist has the next look list the rollouts anew (harness.Relists).
func (a *Adapter) Relist() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.told.list = a.cfg.Now()
}

// forget drops what the hooks said that now has settled. Callers hold mu.
func (a *Adapter) forget(now view) {
	gone := func(thread string, at time.Time) bool {
		return !now.holds(thread) && now.at.Sub(at) > forgetSaid
	}
	maps.DeleteFunc(a.told.closed, gone)
	maps.DeleteFunc(a.told.prompted, gone)
	maps.DeleteFunc(a.told.asked, func(thread string, at time.Time) bool {
		return now.stopped[thread].After(at) || now.at.Sub(at) > forgetSaid && !now.holds(thread)
	})
}
