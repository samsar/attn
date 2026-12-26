// Package antigravity is attn's adapter for Antigravity's CLI, agy: it finds
// the agys running in terminals and says what each is doing. Each holds its
// session itself, so a run is a process. The conversation it is on comes from
// the files it holds open (observe.go), what that conversation is doing from
// agy's own databases, read-only (db.go, step.go, status.go), and its hooks
// (hooks.go) say the start and the end of a turn at once. What was said, what runs
// behind it and what it spent come from its transcripts (transcript.go, work.go,
// tokens.go), which never say what it is doing. It says how attn starts one
// (launch.go, args.go), looks before it resumes a conversation whether another agy has
// it (ready.go), and runs one itself only to ask for its version (version.go), for the
// usage of your limits (usage.go) and, on a host, whether it is signed in (signin.go). It
// never opens a file that holds a sign-in or a token.
package antigravity

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/looks"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/shellenv"
	"github.com/samsar/attn/internal/terminal/locate"
)

// ID is Antigravity's harness id.
const ID = "antigravity"

// Name is Antigravity's display name.
const Name = "Antigravity"

var (
	_ harness.Harness     = (*Adapter)(nil)
	_ harness.Hooked      = (*Adapter)(nil)
	_ harness.Listens     = (*Adapter)(nil)
	_ harness.Versioned   = (*Adapter)(nil)
	_ harness.Transcripts = (*Adapter)(nil)
	_ harness.Finds       = (*Adapter)(nil)
	_ harness.Searched    = (*Adapter)(nil)
	_ harness.Tokens      = (*Adapter)(nil)
	_ harness.InLogin     = (*Adapter)(nil)
	_ harness.Authed      = (*Adapter)(nil)
	_ harness.Completes   = (*Adapter)(nil)
	_ harness.Remembers   = (*Adapter)(nil)
	_ harness.Guards      = (*Adapter)(nil)
)

// Config configures an Adapter. The function fields are test seams; New
// fills in the real ones when nil.
type Config struct {
	// Bin is agy's executable (ATTN_AGY_BIN, else config.yaml's path:); empty
	// looks it up on PATH.
	Bin string
	// Home is the folder agy keeps everything in, ~/.gemini unless it is told
	// otherwise (--gemini_dir). An agy that uses another is unknown.
	Home string
	// UID is the user whose agys are looked at.
	UID int
	// Env is the environment agy is asked for its usage in, and UsageHome the
	// home, one of attn's own.
	Env       []string
	UsageHome string
	// OS is the system attn runs on, as runtime.GOOS has it.
	OS string
	// OnHost says a host's node runs it: agy is then where the login shell finds it
	// (Login), and its sign-in can be in a file. WorkDir is a folder of attn's there to
	// ask about that in.
	OnHost  bool
	WorkDir string

	LookPath  func(string) (string, error)
	Processes func() ([]platform.Proc, error)
	ProcInfo  func(int) (platform.Proc, error)
	ProcArgs  func(int) ([]string, error)
	// ProcExe, ProcDir and OpenFiles ask the volumes that hold the files, as
	// does LookPath, so each is called through a looks.Looks.
	ProcExe   func(int) (string, error)
	ProcDir   func(int) (string, error)
	OpenFiles func(int) ([]platform.OpenFile, error)
	// Stat looks at agy's folders and files, and at its executable, by one too.
	Stat func(string) (fs.FileInfo, error)
	// Locate finds a process's tty and terminal app.
	Locate func(int) (locate.Place, error)
	// Run runs agy to ask its version (procutil.Run).
	Run func(context.Context, procutil.Cmd) ([]byte, error)
	Now func() time.Time
	Log *slog.Logger
	// Statements, for tests, sees each database statement run.
	Statements func(query string)

	// lookLimit and observeLimit bound the calls that can hang (observe.go), and
	// searchLimit the reading of agy's logs (log.go); zero means the constants there.
	lookLimit, observeLimit, searchLimit time.Duration
}

// Adapter is agy behind the harness interface. Observe is called at each
// poll, the rest from anywhere.
type Adapter struct {
	cfg      Config
	db       reader
	versions *versions
	plugin   plugin
	// transcripts reads what its conversations said, within bounds of its own.
	transcripts *transcripts
	// programs, files, searches, reads and homes bound the calls that can hang, apart,
	// so that one kind stuck doesn't stop the others: which file a process runs, what it
	// holds open, agy's logs, its databases, and which home it was told to keep them in.
	// path and hooks have their own.
	programs, files, searches, reads, homes *looks.Looks
	path                                    kept[string]
	hooks                                   kept[bool]
	// starts bounds what a start looks at, apart from the looks, and recalls the
	// reads of what a lost agy left.
	starts, recalls *looks.Looks
	replies         *looks.Looks       // what a reply looks at (reply.go), apart too
	starting        singleflight.Group // has a start wait for the answer to another's look
	readying        readying
	signIn          *signIn

	// node is the context of the node that looks at agys through this adapter, whose
	// news of every harness's agents waits for each look; nil in a command.
	node atomic.Pointer[context.Context]
	// loginPath is the PATH of a host's login shell, as last read.
	loginPath atomic.Pointer[string]
	// onBoard are the conversations of the runs at the last look.
	onBoard atomic.Pointer[[]string]
	// observing guards what one observation leaves the next.
	observing sync.Mutex
	// agys are agy's processes at the last look, by key. ran is what the user's
	// other processes were found to run, by pid.
	agys map[string]*agy
	ran  map[int]program
	// passing are the agys the last look left out: another's own (isPassing), and, as
	// true, those whose command line read as empty.
	passing map[string]bool
	// look counts the looks, and began is when this adapter was made.
	look  int
	began time.Time
	// logs is what agy's logs say, by name, nil before the first look at them that
	// worked. listed is the last that did, searched when the last began that read them
	// all, and unsearched counts those since. words are the versions of agy that attn
	// has seen name a conversation in a log.
	logs       map[string]logRead
	listed     int
	searched   time.Time
	unsearched int
	words      map[string]bool
	// company says that at the last look there was an agy that attn can't tell the
	// conversation of from its log (mute).
	company bool
	late    map[string]steps // what the last look read of the late steps where an agy is
	// list and folder tell of the looks at agy's list of conversations and its logs, and
	// unread of the agys whose command line, home or terminal couldn't be read.
	list, folder, unread trouble

	meter metering
}

// kept is an answer asked for each time, and the last one there was for when
// none comes.
type kept[T any] struct {
	looks *looks.Looks

	mu      sync.Mutex // held while it asks, so that it asks once at a time
	last    T
	trouble trouble
}

func (k *kept[T]) ask(ctx context.Context, log *slog.Logger, what string, call func() (T, error)) T {
	k.mu.Lock()
	defer k.mu.Unlock()
	got, err := looks.Do(ctx, k.looks, what, call)
	k.trouble.note(log, what, err)
	if !looks.Unanswered(err) {
		k.last = got
	}
	return k.last
}

// New returns an adapter for cfg.
func New(cfg Config) *Adapter {
	if cfg.LookPath == nil {
		cfg.LookPath = exec.LookPath
	}
	if cfg.Processes == nil {
		cfg.Processes = platform.Processes
	}
	if cfg.ProcInfo == nil {
		cfg.ProcInfo = platform.ProcInfo
	}
	if cfg.ProcArgs == nil {
		cfg.ProcArgs = platform.ProcArgs
	}
	if cfg.ProcExe == nil {
		cfg.ProcExe = platform.ProcExe
	}
	if cfg.ProcDir == nil {
		cfg.ProcDir = platform.ProcDir
	}
	if cfg.OpenFiles == nil {
		cfg.OpenFiles = platform.OpenFiles
	}
	if cfg.Stat == nil {
		cfg.Stat = os.Stat
	}
	if cfg.Locate == nil {
		cfg.Locate = func(pid int) (locate.Place, error) { return locate.Process(pid, platform.ProcInfo) }
	}
	if cfg.Run == nil {
		cfg.Run = procutil.Run
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	cfg.OS = cmp.Or(cfg.OS, runtime.GOOS)
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.lookLimit == 0 {
		cfg.lookLimit = lookLimit
	}
	if cfg.observeLimit == 0 {
		cfg.observeLimit = observeLimit
	}
	if cfg.searchLimit == 0 {
		cfg.searchLimit = searchLimit
	}
	return &Adapter{
		cfg:      cfg,
		db:       reader{log: cfg.Statements},
		versions: newVersions(cfg),
		plugin:   plugin{dir: filepath.Join(cfg.Home, "config", "plugins", pluginName)},
		programs: looks.New(cfg.Log, cfg.lookLimit, maxStuck),
		files:    looks.New(cfg.Log, cfg.lookLimit, maxStuck),
		searches: looks.New(cfg.Log, cfg.lookLimit, 1),
		reads:    looks.New(cfg.Log, cfg.lookLimit, maxStuck),
		homes:    looks.New(cfg.Log, cfg.lookLimit, maxStuck),
		path:     kept[string]{looks: looks.New(cfg.Log, cfg.lookLimit, 1)},
		hooks:    kept[bool]{looks: looks.New(cfg.Log, cfg.lookLimit, 1)},
		starts:   looks.New(cfg.Log, cfg.lookLimit, maxStuck),
		recalls:  looks.New(cfg.Log, cfg.observeLimit, maxStuck),
		replies:  looks.New(cfg.Log, replyLimit, maxStuck),
		readying: newReadying(cfg),
		signIn:   newSignIn(cfg),
		agys:     map[string]*agy{},
		ran:      map[int]program{},
		passing:  map[string]bool{},
		words:    map[string]bool{},
		began:    cfg.Now(),

		transcripts: newTranscripts(cfg),
	}
}

func (*Adapter) ID() string { return ID }

func (*Adapter) Name() string { return Name }

// Matches reports whether argv is an agy with a session in a terminal.
func (*Adapter) Matches(argv []string) bool { return Matches(argv) }

// Login takes where agy is from env, a host's login shell's environment as just read
// (harness.InLogin), so that one installed or moved since attn started is found.
func (a *Adapter) Login(env []string) {
	if a.cfg.OnHost {
		path := shellenv.Value(env, "PATH")
		a.loginPath.Store(&path)
	}
}

// Path is the configured agy, else the one on PATH, on a host the login shell's first; ""
// for none.
func (a *Adapter) Path() string { return a.found(context.Background()) }

func (a *Adapter) found(ctx context.Context) string {
	if a.cfg.Bin != "" {
		return a.cfg.Bin
	}
	return a.path.ask(ctx, a.cfg.Log, "the folders on PATH", func() (string, error) {
		if on := a.loginPath.Load(); on != nil {
			if path := shellenv.Find(*on, command); path != "" {
				return path, nil
			}
		}
		path, err := a.cfg.LookPath(command)
		if errors.Is(err, exec.ErrNotFound) {
			return "", nil
		}
		return path, err
	})
}

// InstalledVersion is the version of the agy at path, as it says itself, "" where it
// takes too long: a node that observes waits only a moment, and has it later.
func (a *Adapter) InstalledVersion(path string) string {
	if ctx := a.node.Load(); ctx != nil {
		return a.versions.of(*ctx, path)
	}
	ctx, cancel := context.WithTimeout(context.Background(), commandWait)
	defer cancel()
	return a.versions.await(ctx, path, ifDue)
}

// HooksInstalled reports whether attn's plugin folder in agy runs attn's hook
// for each event it takes.
func (a *Adapter) HooksInstalled() bool {
	return a.hooks.ask(context.Background(), a.cfg.Log, "attn's plugin in Antigravity", a.plugin.installed)
}

// Recheck has nothing to do: each look reads anew all it goes by.
func (*Adapter) Recheck(string) {}
