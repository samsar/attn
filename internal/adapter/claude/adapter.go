// Package claude is attn's Claude Code adapter, implementing the harness
// interfaces. Each observation runs `claude agents --json`, Claude's
// documented read interface, and enriches the runs from two optional
// internal sources: the session registry (when a status began, which
// sessions are print, SDK or spare workers, which session parked a job)
// and the transcripts (titles and context use). It sends nothing to a
// session, and writes one thing of Claude's: a transcript Claude deleted,
// put back so its conversation can be resumed (PutBack).
package claude

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/terminal/locate"
	"github.com/samsar/attn/internal/textutil"
)

// ErrClaudeNotFound: no claude on the daemon's PATH, and ATTN_CLAUDE_BIN
// isn't set.
var ErrClaudeNotFound = errors.New("claude not found on PATH")

// Bounds on one `claude agents --json` run. It takes about 0.1s and prints
// about 250 bytes per session, so 1 MiB covers thousands.
const (
	pollTimeout   = 5 * time.Second
	maxPollStdout = 1 << 20
	maxPollStderr = 64 << 10
)

// Config is what an Adapter observes with. The function fields are test
// seams; New fills in the real ones when nil.
type Config struct {
	// ClaudeBin is ATTN_CLAUDE_BIN, an absolute path to run instead of claude
	// on PATH. When empty, PATH is searched on every attempt, so an upgrade or
	// PATH fix is picked up without a restart.
	ClaudeBin string
	// ConfigDir is Claude's config directory: CLAUDE_CONFIG_DIR, or ~/.claude.
	ConfigDir string
	// WorkDir is where claude runs: the attn home, never a project.
	WorkDir string
	// Env is the daemon's environment; claude gets it scrubbed (ScrubEnv).
	Env []string
	// Settings is Claude's settings file, which says whether attn's hooks are
	// installed; empty for none.
	Settings string
	// UsageFile is Claude's global config, where it caches the account's
	// usage; empty for none.
	UsageFile string

	// ManagedDir holds the settings an administrator manages
	// (managed-settings.json); this system's own when empty.
	ManagedDir string

	// Self is the daemon's pid (zero for this process). A session whose
	// process is its child, or in a process group its child leads, is attn's
	// own work, which attn never shows.
	Self int

	Run      func(context.Context, procutil.Cmd) ([]byte, error)
	LookPath func(string) (string, error)
	// ProcInfo returns a pid's start time, which keys its run, and its parent.
	ProcInfo func(int) (platform.Proc, error)
	// Locate returns where a pid runs: its tty and terminal app.
	Locate func(int) (locate.Place, error)
	Now    func() time.Time
	Log    *slog.Logger
}

// Adapter is Claude Code behind the harness interfaces, for one config
// directory. Observations ignore print and SDK sessions, other kinds, and
// attn's own.
type Adapter struct {
	cfg      Config
	env      []string
	registry registry
	reader   *TranscriptReader

	// mu serializes observations; the caches below belong to one at a time.
	mu          sync.Mutex
	transcripts *transcripts
	statuses    map[string]runStatus
	places      map[string]placed
	// versions holds each run's Claude Code version from its registry record,
	// by run key, read once per process.
	versions map[string]string
	// unlisted holds registry records of sessions Claude doesn't list, by pid,
	// as last read while a job was listed (parked.go).
	unlisted map[int]unlistedRecord
	// jobs holds what blocked jobs need, from their state files, by job id
	// (jobs.go).
	jobs map[string]jobNeeds
	// lone says the last look listed a job with no process of its own, which no
	// record of a running session says is there.
	lone bool

	// recheck holds runs whose registry records the next observation rereads,
	// because a hook reported a change the poll may not show.
	recheckMu sync.Mutex
	recheck   map[string]bool

	// installed says whether Claude's settings, as last seen (settingsSeen),
	// run attn's hooks. usageSeen is the usage file as of the last good read.
	filesMu      sync.Mutex
	installed    bool
	settingsSeen fs.FileInfo
	usageSeen    fs.FileInfo

	// cacheMu guards cached LookPath and InstalledVersion lookups so repeated
	// polls and CanRunErrands checks avoid walking PATH and reading package.json.
	defaultLookPath bool
	cacheMu         sync.Mutex
	cachedPath      string
	cachedPathErr   error
	cachedPathAt    time.Time
	cachedVer       versionCache
}

type versionCache struct {
	path      string
	version   string
	at        time.Time
	lstatMod  time.Time
	lstatSize int64
	statMod   time.Time
	statSize  int64
}

type placed struct {
	pid   int
	place locate.Place
}

// runStatus is what the registry said about a run, read when the run was
// first seen or its activity last changed.
type runStatus struct {
	activity model.Activity
	because  model.Because
	since    time.Time // zero without a trustworthy hint
	// excluded: a print or SDK session, or a spare (an idle worker Claude's
	// background host keeps ready), per the process's own record.
	excluded bool
	// shell: the session's own turn is over and it runs on only for a
	// background shell command.
	shell bool
	spare bool
}

func New(cfg Config) *Adapter {
	if cfg.Run == nil {
		cfg.Run = procutil.Run
	}
	defaultLookPath := false
	if cfg.LookPath == nil {
		cfg.LookPath = exec.LookPath
		defaultLookPath = true
	}
	if cfg.ManagedDir == "" {
		cfg.ManagedDir = ManagedDir()
	}
	if cfg.Self == 0 {
		cfg.Self = os.Getpid()
	}
	if cfg.ProcInfo == nil {
		cfg.ProcInfo = platform.ProcBasic
	}
	if cfg.Locate == nil {
		cfg.Locate = locate.Local
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	reader := NewTranscriptReader(cfg.ConfigDir, cfg.Log)
	tr := newTranscripts(cfg.ConfigDir, cfg.Now, cfg.Log)
	tr.reader = reader
	return &Adapter{
		cfg:             cfg,
		env:             ScrubEnv(cfg.Env),
		registry:        registry{dir: filepath.Join(cfg.ConfigDir, "sessions")},
		reader:          reader,
		transcripts:     tr,
		statuses:        map[string]runStatus{},
		places:          map[string]placed{},
		versions:        map[string]string{},
		unlisted:        map[int]unlistedRecord{},
		jobs:            map[string]jobNeeds{},
		recheck:         map[string]bool{},
		defaultLookPath: defaultLookPath,
	}
}

// Recheck makes the next observation reread run key's registry record, as
// if its activity had changed: when the poll still shows the state from
// before a hook, the record says whether the poll is behind the hook or
// ahead of it. Safe to call during an observation.
func (a *Adapter) Recheck(key string) {
	a.recheckMu.Lock()
	defer a.recheckMu.Unlock()
	a.recheck[key] = true
}

func (a *Adapter) takeRechecks() map[string]bool {
	a.recheckMu.Lock()
	defer a.recheckMu.Unlock()
	keys := a.recheck
	a.recheck = map[string]bool{}
	return keys
}

// Observe looks at Claude's sessions once. An error means nothing in the
// observation is usable.
func (a *Adapter) Observe(ctx context.Context) (harness.Observation, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	path, err := a.ClaudePath()
	switch {
	case errors.Is(err, exec.ErrNotFound) && !a.lone && !a.sessionsOpen():
		// Not installed, which is no failure.
		a.forget(nil)
		return harness.Observation{}, nil
	case err != nil:
		return harness.Observation{}, err
	}
	out, err := a.cfg.Run(ctx, procutil.Cmd{
		Path:      path,
		Args:      []string{"agents", "--json"},
		Env:       a.env,
		Dir:       a.cfg.WorkDir,
		Timeout:   pollTimeout,
		MaxStdout: maxPollStdout,
		MaxStderr: maxPollStderr,
	})
	if err != nil {
		return harness.Observation{}, fmt.Errorf("claude agents --json: %w", err)
	}
	entries, skipped, err := parseEntries(out)
	if err != nil {
		return harness.Observation{}, err
	}

	obs := harness.Observation{Skipped: skipped, Path: path}
	recheck := a.takeRechecks()
	panes := a.panes(entries)
	a.reader.handedOver(sessionsOf(panes))
	jobs := map[string]jobNeeds{}
	live := map[string]bool{}
	for _, e := range entries {
		if !e.shown() {
			obs.Ignored++
			continue
		}
		key, proc, err := runKey(e, a.cfg.ProcInfo)
		switch {
		case errors.Is(err, errNoKey):
			obs.Skipped++
			continue
		case err != nil:
			return harness.Observation{}, fmt.Errorf("key %s session (pid %d): %w", e.Kind, e.PID, err)
		case a.startedBySelf(proc):
			// attn's own claude -p /usage, which Claude lists until it exits. Its
			// registry record says print too, but may be gone before it is read.
			obs.Ignored++
			continue
		}
		if live[key] {
			continue // a duplicate: the first entry stands
		}
		live[key] = true

		start := proc.Start
		run := node.Run{Key: key, Harness: ID, PID: e.PID, StartedAt: start, Kind: e.Kind, Cwd: e.Cwd, Name: e.Name, By: node.ByPoll}
		if e.Kind == model.KindBackground && e.State == stateBlocked && e.WaitingFor == "" {
			e.Needs = a.needs(e.ID, jobs)
		}
		var detail string
		run.Activity, run.Because, detail = Map(e)
		run.Detail = textutil.Clean(detail, maxDetailRunes)
		st := a.status(key, e, start, run.Activity, run.Because, recheck[key])
		if st.excluded {
			obs.Ignored++
			continue
		}
		run.ChangedAt, run.Background = st.since, st.shell
		run.Version = a.version(key, e.PID, start)
		// A background session runs on its own pty, which no terminal tab shows;
		// only a client of Claude's background host does. attn can find the
		// session that parked it, whose pane shows it, so Enter goes there. A job
		// no pane shows (as after `claude attach`) gets its own pty and no
		// terminal app, whatever its process ancestry leads to.
		shownBy := e.PID
		if e.Kind == model.KindBackground {
			run.Pane = panes[e.ID]
		}
		if run.Pane.Key != "" {
			shownBy = run.Pane.PID
		}
		place := a.place(key, shownBy)
		run.TTY, run.Terminal = place.TTY, place.App
		if e.Kind == model.KindBackground && run.Pane.Key == "" {
			run.Terminal = ""
		}
		title, used := a.transcripts.Read(key, e.RawCwd, e.SessionID)
		run.Conversation = node.Conversation{
			SessionID: e.SessionID, Title: title, Model: textutil.Clean(used.model, maxIDRunes),
			Context: node.Context{Tokens: used.tokens, Window: ContextWindow(used.model)},
		}
		obs.Runs = append(obs.Runs, run)
	}
	a.jobs = jobs
	a.lone = slices.ContainsFunc(obs.Runs, func(r node.Run) bool { return r.PID == 0 })
	a.forget(live)
	return obs, nil
}

// sessionsOpen reports whether the registry has a session whose process runs, or
// can't say. Only claude lists them, so with one open a claude gone from PATH, as
// while it updates itself, must not read as one with no sessions, which would end
// them on the board.
func (a *Adapter) sessionsOpen() bool {
	entries, err := os.ReadDir(a.registry.dir)
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist)
	}
	for _, d := range entries {
		pid, ok := recordPID(d.Name())
		if !ok {
			continue
		}
		proc, err := a.cfg.ProcInfo(pid)
		if errors.Is(err, platform.ErrNoProcess) {
			continue
		}
		if err != nil {
			return true
		}
		rec, err := a.registry.Read(pid)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if _, unsaid := time.Parse(procStartLayout, rec.ProcStart); err != nil || unsaid != nil || rec.of(pid, proc.Start) {
			return true // caught as Claude writes it, or in a form attn doesn't know, among them
		}
	}
	return false
}

// panes returns the panes of listed background jobs that a session parked,
// by job id. The registry is read only while a job is listed.
func (a *Adapter) panes(entries []Entry) map[string]node.Pane {
	listed := make(map[int]bool, len(entries))
	jobs := false
	for _, e := range entries {
		if e.PID > 0 {
			listed[e.PID] = true
		}
		jobs = jobs || (e.Kind == model.KindBackground && jobID.MatchString(e.ID))
	}
	if !jobs {
		return nil
	}
	return a.parkers(listed)
}

// sessionsOf maps each job id to the conversation of the session that
// parked it.
func sessionsOf(panes map[string]node.Pane) map[string]string {
	out := make(map[string]string, len(panes))
	for job, p := range panes {
		if p.SessionID != "" {
			out[job] = p.SessionID
		}
	}
	return out
}

// startedBySelf reports whether the daemon started proc: it is the
// daemon's child, or in a process group a daemon child leads. Every command
// attn runs leads its own group (procutil.Run), and a claude that a wrapper
// forks rather than execs stays in it.
func (a *Adapter) startedBySelf(proc platform.Proc) bool {
	if proc.PPID == a.cfg.Self {
		return true
	}
	if proc.PGID <= 0 || proc.PGID == proc.PID {
		return false
	}
	leader, err := a.cfg.ProcInfo(proc.PGID)
	if err != nil && !errors.Is(err, platform.ErrNoProcess) {
		a.cfg.Log.Debug("process group leader unreadable", "pid", proc.PGID, ErrAttr(err))
	}
	return err == nil && leader.PPID == a.cfg.Self
}

// ClaudePath returns the claude to run now: ATTN_CLAUDE_BIN, or claude on
// PATH, looked up afresh each time.
const (
	claudePathTTL    = 5 * time.Second
	claudeVersionTTL = 30 * time.Second
)

func (a *Adapter) ClaudePath() (string, error) {
	if bin := a.cfg.ClaudeBin; bin != "" {
		if !filepath.IsAbs(bin) {
			return "", fmt.Errorf("ATTN_CLAUDE_BIN must be an absolute path, not %q", bin)
		}
		return bin, nil
	}
	if a.defaultLookPath {
		now := a.cfg.Now()
		a.cacheMu.Lock()
		fresh := !a.cachedPathAt.IsZero() && now.Sub(a.cachedPathAt) < claudePathTTL
		cachedPath, cachedErr := a.cachedPath, a.cachedPathErr
		a.cacheMu.Unlock()
		if fresh {
			if cachedErr != nil {
				return "", cachedErr
			}
			if _, err := os.Stat(cachedPath); err == nil {
				return cachedPath, nil
			}
		}
		path, err := a.cfg.LookPath("claude")
		if err != nil {
			err = fmt.Errorf("%w: %w", ErrClaudeNotFound, err)
		}
		a.cacheMu.Lock()
		a.cachedPath, a.cachedPathErr, a.cachedPathAt = path, err, now
		a.cacheMu.Unlock()
		return path, err
	}
	path, err := a.cfg.LookPath("claude")
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrClaudeNotFound, err)
	}
	return path, nil
}

// cachedInstalledVersion caches InstalledVersion(path) gated on lstat/stat
// metadata and a short TTL.
func (a *Adapter) cachedInstalledVersion(path string) string {
	if path == "" {
		return ""
	}
	now := a.cfg.Now()
	lfi, lerr := os.Lstat(path)
	sfi, serr := os.Stat(path)
	if lerr == nil && serr == nil {
		a.cacheMu.Lock()
		c := a.cachedVer
		a.cacheMu.Unlock()
		if c.path == path && now.Sub(c.at) < claudeVersionTTL &&
			c.lstatMod.Equal(lfi.ModTime()) && c.lstatSize == lfi.Size() &&
			c.statMod.Equal(sfi.ModTime()) && c.statSize == sfi.Size() {
			return c.version
		}
	}
	v := InstalledVersion(path)
	if lerr == nil && serr == nil {
		a.cacheMu.Lock()
		a.cachedVer = versionCache{
			path: path, version: v, at: now,
			lstatMod: lfi.ModTime(), lstatSize: lfi.Size(),
			statMod: sfi.ModTime(), statSize: sfi.Size(),
		}
		a.cacheMu.Unlock()
	}
	return v
}

// status rereads run key's registry record only when the run is new, its
// activity changed, or a hook asked: the registry rewrites its timestamp
// on every write, so it means something only at a change. Shell records
// are reread every time (a new turn looks the same in the poll), as are
// spares until their worker takes a session; a failed read keeps a spare
// a spare, so it never shows.
func (a *Adapter) status(key string, e Entry, start time.Time, activity model.Activity, because model.Because, recheck bool) runStatus {
	prev, seen := a.statuses[key]
	if seen && prev.activity == activity && prev.because == because && !recheck && !prev.shell && !prev.spare {
		return prev
	}
	st := runStatus{activity: activity, because: because}
	if e.PID > 0 {
		rec, err := a.registry.Read(e.PID)
		switch {
		case err == nil:
			st.spare = spare(rec, e, start)
			st.excluded = NonInteractive(rec.Entrypoint) || st.spare
			st.since = sinceHint(rec, e.PID, start, e.Status, a.cfg.Now())
			st.shell = rec.Status == statusShell && activity == model.ActivityRunning
			a.keepVersion(key, rec, e.PID, start)
		case seen && prev.spare:
			st.spare, st.excluded = true, true
		case !errors.Is(err, fs.ErrNotExist):
			a.cfg.Log.Debug("session registry unreadable", "run", key, ErrAttr(err))
		}
	}
	a.statuses[key] = st
	return st
}

// version returns run key's Claude Code version from its registry record,
// read once per process ("" for an older Claude without one). Callers hold
// mu.
func (a *Adapter) version(key string, pid int, start time.Time) string {
	if v, ok := a.versions[key]; ok || pid <= 0 {
		return v
	}
	rec, err := a.registry.Read(pid)
	switch {
	case err == nil:
		a.keepVersion(key, rec, pid, start)
	case !errors.Is(err, fs.ErrNotExist):
		a.cfg.Log.Debug("session registry unreadable", "run", key, ErrAttr(err))
	}
	return a.versions[key]
}

// keepVersion keeps rec's version once rec is that process's own, not one
// left by an earlier process with the same pid. Callers hold mu.
func (a *Adapter) keepVersion(key string, rec registryRecord, pid int, start time.Time) {
	if rec.of(pid, start) {
		a.versions[key] = textutil.Clean(rec.Version, maxIDRunes)
	}
}

// place looks up where run key's process runs, once per process, since a
// process keeps its terminal for life. A failed lookup is retried at the
// next observation.
func (a *Adapter) place(key string, pid int) locate.Place {
	if p, ok := a.places[key]; ok && p.pid == pid {
		return p.place
	}
	if pid <= 0 {
		return locate.Place{}
	}
	place, err := a.cfg.Locate(pid)
	if err != nil {
		a.cfg.Log.Debug("can't tell where a run is", "run", key, ErrAttr(err))
		return locate.Place{}
	}
	a.places[key] = placed{pid: pid, place: place}
	return place
}

func (a *Adapter) forget(live map[string]bool) {
	for key := range a.statuses {
		if !live[key] {
			delete(a.statuses, key)
		}
	}
	for key := range a.places {
		if !live[key] {
			delete(a.places, key)
		}
	}
	for key := range a.versions {
		if !live[key] {
			delete(a.versions, key)
		}
	}
	a.transcripts.Forget(live)
}
