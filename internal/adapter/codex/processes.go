package codex

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
)

// Program is what a Codex process is, by its command line.
type Program string

const (
	// NotCodex is any other program.
	NotCodex Program = ""
	// ProgramTUI is a session in a terminal: codex, codex resume, codex fork,
	// and codex agents, which shows one after another.
	ProgramTUI Program = "tui"
	// ProgramDaemon is the server that a plain codex starts, and that its
	// threads, and those of every other plain codex, run in.
	ProgramDaemon Program = "daemon"
	// ProgramUpdater replaces the daemon when a new version comes.
	ProgramUpdater Program = "updater"
	// ProgramServer is any other app-server, such as an editor's.
	ProgramServer Program = "server"
	// ProgramExec is a run without a terminal: codex exec, codex review.
	ProgramExec Program = "exec"
	// ProgramCommand is any other command of Codex's, such as codex login.
	ProgramCommand Program = "command"
)

// executable is Codex's own name, or the one its release gives the file for
// a platform.
var executable = regexp.MustCompile(`^codex(?:-(?:aarch64|x86_64)-[a-z0-9_-]+)?$`)

// ProgramOf says what argv, a process's command line, runs.
func ProgramOf(argv []string) Program {
	if len(argv) == 0 || !executable.MatchString(filepath.Base(argv[0])) {
		return NotCodex
	}
	switch commandOf(argv[1:]) {
	case "", "resume", "fork", "agents":
		return ProgramTUI
	case "exec", "e", "review":
		return ProgramExec
	case "app-server":
		switch {
		case slices.Contains(argv, "--managed-daemon"):
			return ProgramDaemon
		case slices.Contains(argv, "pid-update-loop"):
			return ProgramUpdater
		}
		return ProgramServer
	}
	return ProgramCommand
}

// Matches reports whether argv is a Codex TUI's command line.
func Matches(argv []string) bool { return ProgramOf(argv) == ProgramTUI }

// locksDir holds a lock file for each thread a process runs. The process
// holds the file open to write, and leaves it behind if it is killed.
const (
	locksDir = "thread-writer-locks"
	lockExt  = ".lock"
)

// HeldThreads returns the ids of the threads that process pid runs, by the
// lock files it holds open: a TUI's own and its subagents' and reviewers',
// all of the daemon's, and none for a TUI whose threads run in the daemon.
// It is platform.ErrNoProcess for a process that is gone, and
// platform.ErrNotPermitted for another user's.
//
// As platform.OpenFiles, it can block on a stalled volume, so a caller needs a
// time limit and one call at a time for pid; and a live process can now and
// then read as gone or holding nothing, so one such answer ends nothing. Any
// other error is that it couldn't look.
func (r *Reader) HeldThreads(pid int) ([]string, error) {
	files, err := platform.OpenFiles(pid)
	if err != nil {
		return nil, err
	}
	// The system names a held file its own way, links followed and each folder
	// as the disk spells it, so folders are compared by what they are.
	locks, err := os.Stat(filepath.Join(r.home, locksDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil // no thread has run in this home
	}
	if err != nil {
		return nil, pathless(err)
	}
	var threads []string
	for _, f := range files {
		id, isLock := strings.CutSuffix(filepath.Base(f.Path), lockExt)
		if !isLock || !f.Write || !threadID.MatchString(id) || slices.Contains(threads, id) {
			continue
		}
		dir, err := os.Stat(filepath.Dir(f.Path))
		switch {
		case errors.Is(err, fs.ErrNotExist): // gone since
		case err != nil:
			return nil, pathless(err)
		case os.SameFile(dir, locks):
			threads = append(threads, id)
		}
	}
	slices.Sort(threads)
	return threads, nil
}

// ThreadOf returns the thread that TUI pid shows, by those it holds: the one
// that is neither a subagent's nor a reviewer's (shown); "" when it holds
// none, or more than one such, as it does for a while after /new.
func (r *Reader) ThreadOf(ctx context.Context, pid int) (string, error) {
	held, err := r.HeldThreads(pid)
	if err != nil || len(held) == 0 {
		return "", err
	}
	all, err := r.rollouts()
	if err != nil {
		return "", err
	}
	threads := make([]heldThread, 0, len(held))
	for _, id := range held {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		// Codex writes nothing in a lock file, and clears away those left
		// behind before it makes its first, so its time is when it was made.
		lock, err := os.Stat(filepath.Join(r.home, locksDir, id+lockExt))
		if errors.Is(err, fs.ErrNotExist) {
			continue // let go since
		}
		if err != nil {
			return "", pathless(err)
		}
		t := heldThread{id: id, since: lock.ModTime()}
		if t.kind, t.silent, err = all.kind(id); err != nil {
			return "", pathless(err)
		}
		threads = append(threads, t)
	}
	return shown(threads), nil
}

// kind is who thread id is for, as its rollout says; silent when it has
// none yet.
func (all rollouts) kind(id string) (_ kind, silent bool, _ error) {
	h, err := all.open(id)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errNoMeta) {
		return kind{}, true, nil
	}
	if err != nil {
		return kind{}, false, err
	}
	m := h.own().meta
	return kindOf(m.Thread, m.Source), false, h.close()
}

// heldThread is a thread a process runs, since when, and who it is for;
// silent when it has no rollout to say so, as one of yours before its first
// prompt and a reviewer's before its first review.
type heldThread struct {
	id     string
	since  time.Time
	kind   kind
	silent bool
}

// reviewerWithin is how long after a thread its reviewer's may begin. Codex
// makes one as soon as the thread is ready, unless you answer its requests.
const reviewerWithin = 10 * time.Second

// shown is the thread of yours among those a TUI holds; "" for none, or more
// than one. A silent thread that began just after another is taken for that
// one's reviewer, so a /new within reviewerWithin of a thread that has none
// goes unseen until the first is let go; any other is yours.
func shown(threads []heldThread) string {
	slices.SortFunc(threads, func(a, b heldThread) int {
		return cmp.Or(a.since.Compare(b.since), strings.Compare(a.id, b.id)) // ids are in the order made
	})
	yours := ""
	var unreviewed []time.Time // when each thread whose reviewer hasn't come began
	for _, t := range threads {
		if t.silent || t.kind.reviewer {
			of := slices.IndexFunc(unreviewed, func(began time.Time) bool { return t.since.Sub(began) <= reviewerWithin })
			if of >= 0 {
				unreviewed = slices.Delete(unreviewed, of, of+1)
				continue
			}
		}
		if !t.silent && !t.kind.root && !t.kind.subagent {
			continue // Codex's own
		}
		unreviewed = append(unreviewed, t.since)
		if t.kind.subagent {
			continue
		}
		if yours != "" {
			return ""
		}
		yours = t.id
	}
	return yours
}

// release is the folder an install of Codex keeps a version in.
var release = regexp.MustCompile(`^(?:rust-v)?(\d+\.\d+\.\d+(?:-(?:alpha|beta|rc)(?:\.\d+)*)?)-(?:aarch64|x86_64)`)

// InstalledVersion is the version of the Codex at path, by where its links
// lead; "" for an install whose path doesn't say. Codex is never run.
func InstalledVersion(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	return VersionOfPath(resolved)
}

// VersionOfPath is the version that a path of Codex's names: its own
// installer's (…/releases/0.180.0-aarch64-apple-darwin/bin/codex), or
// Homebrew's (…/Caskroom/codex/0.180.0/…). A running process's executable
// gives the version it runs, whatever has been installed since.
func VersionOfPath(path string) string {
	parent := ""
	for name := range strings.SplitSeq(path, "/") {
		if m := release.FindStringSubmatch(name); m != nil && parent == "releases" {
			return m[1]
		}
		if parent == ID && model.IsVersion(name) {
			return name
		}
		parent = name
	}
	return ""
}

// DaemonVersion is the version of the daemon this home has installed, which
// may not be the one that runs until it restarts; "" for none.
func (r *Reader) DaemonVersion() string {
	return InstalledVersion(filepath.Join(r.home, "packages", "app-server-daemon", "current"))
}
