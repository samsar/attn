package codex

import (
	"cmp"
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

// helperFlag begins the first argument of a Codex that another runs as its own
// helper, to read files in the sandbox for one.
const helperFlag = "--codex-run-as-"

// ProgramOf says what argv, a process's command line, runs.
func ProgramOf(argv []string) Program {
	if len(argv) == 0 || !executable.MatchString(filepath.Base(argv[0])) ||
		len(argv) > 1 && strings.HasPrefix(argv[1], helperFlag) {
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

// held returns the threads that process pid runs, by the lock files it holds
// open, in the order it opened them: a TUI's own and its subagents' and
// reviewers', all of the daemon's, and none for a TUI whose threads run in
// the daemon. Who each is for is left out: its rollout says. It is
// platform.ErrNoProcess for a process that is gone, and
// platform.ErrNotPermitted for one this user has no permission for.
//
// As platform.OpenFiles, it can block on a stalled volume, so a caller needs a
// time limit and one call at a time for pid; and a live process can read as
// gone, or now and then as holding nothing, so neither ends anything by itself.
// Any other error is that it couldn't look.
func (r *Reader) held(pid int) ([]heldThread, error) {
	files, err := r.openFiles(pid)
	for _, known := range []error{platform.ErrNoProcess, platform.ErrNotPermitted} {
		if errors.Is(err, known) {
			return nil, known
		}
	}
	if err != nil {
		return nil, pathless(err)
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
	var threads []heldThread
	for _, f := range files {
		id, isLock := strings.CutSuffix(filepath.Base(f.Path), lockExt)
		if !isLock || !f.Write || !threadID.MatchString(id) ||
			slices.ContainsFunc(threads, func(t heldThread) bool { return t.id == id }) {
			continue
		}
		dir, err := os.Stat(filepath.Dir(f.Path))
		if err == nil && !os.SameFile(dir, locks) {
			continue
		}
		// Codex writes nothing in a lock file, and clears away those left
		// behind before it makes its first, so its time is when it was made.
		var lock fs.FileInfo
		if err == nil {
			lock, err = os.Stat(f.Path)
		}
		if errors.Is(err, fs.ErrNotExist) {
			continue // let go since
		}
		if err != nil {
			return nil, pathless(err)
		}
		threads = append(threads, heldThread{id: id, since: lock.ModTime()})
	}
	slices.SortFunc(threads, func(a, b heldThread) int {
		return cmp.Or(a.since.Compare(b.since), strings.Compare(a.id, b.id)) // ids are in the order made
	})
	return threads, nil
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

// yours are the threads you began among those a process holds, in the order
// it opened them: none that is a subagent's, a reviewer's or Codex's own. A
// silent thread that began just after another is taken for that one's
// reviewer, so a /new within reviewerWithin of a thread that has none goes
// unseen until its first prompt; any other is yours.
func yours(threads []heldThread) []heldThread {
	var out []heldThread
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
		if !t.kind.subagent {
			out = append(out, t)
		}
	}
	return out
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
