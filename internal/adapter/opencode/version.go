package opencode

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/procutil"
)

// OpenCode's own installer puts one file on PATH, whose path names no version
// as Homebrew's does, so attn asks it: `opencode --version`, once for each
// file. That starts no server, but logs to OpenCode's data folder and makes its
// others, so it runs with a home of its own, removed after.
//
// On a busy host that can take many seconds, and a look, which the news of every
// agent there waits on, has only a moment. So one question at a time runs by itself,
// and what comes later the next look has.

const (
	// versionTimeout bounds asking for a version, and versionWait how long a look
	// waits for it, unless the last with that file ran out of time.
	versionTimeout = 20 * time.Second
	versionWait    = 2 * time.Second
	// commandWait bounds a command's asking: attn doctor --json has 9 s for all it
	// looks at on a host.
	commandWait = 3 * time.Second
	// versionSoon is how long a file goes unasked after a try that ran out of
	// time, twice as long after each more, and versionRetry how long one that
	// failed or said no version does, the most there is.
	versionSoon  = 30 * time.Second
	versionRetry = 10 * time.Minute
	// maxVersions caps the files whose versions are kept, the installed one
	// and those of servers still running an older.
	maxVersions = 8
)

type runner func(context.Context, procutil.Cmd) ([]byte, error)

// versions keeps what each OpenCode executable said its version is, by the
// file itself, so that a server running one since replaced still tells its
// own.
type versions struct {
	run runner
	now func() time.Time

	mu   sync.Mutex
	read []versionRead // oldest first
	// asking is closed once the question that is out, begun at asked, has ended; nil
	// where none is.
	asking chan struct{}
	asked  time.Time
}

// versionRead is what file said at at; version is "" where it didn't say, and it is
// asked again after wait. slow says that it ran out of time.
type versionRead struct {
	file    fs.FileInfo
	version string
	at      time.Time
	wait    time.Duration
	slow    bool
}

// of is the version of the OpenCode at path, asked for the first time its
// file is seen; "" where it doesn't say, or hasn't yet.
func (v *versions) of(path string) string {
	file, err := os.Stat(path)
	if err != nil {
		return ""
	}
	v.mu.Lock()
	last := v.readOf(file)
	if last.version != "" {
		v.mu.Unlock()
		return last.version
	}
	now := v.now()
	if v.asking == nil && now.Sub(last.at) >= last.wait {
		v.asking, v.asked = make(chan struct{}), now
		go v.ask(path, file)
	}
	asking, wait := v.asking, versionWait-now.Sub(v.asked)
	v.mu.Unlock()
	if asking == nil || last.slow || wait <= 0 {
		return ""
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-asking:
		return v.known(file)
	case <-timer.C:
		return ""
	}
}

// ask asks the OpenCode at path, which is file, its version, and keeps what it said.
func (v *versions) ask(path string, file fs.FileInfo) {
	version, err := versionOf(context.Background(), v.run, path, versionTimeout)
	v.mu.Lock()
	defer v.mu.Unlock()
	close(v.asking)
	v.asking = nil
	was := v.readOf(file)
	r := versionRead{file: file, version: version, at: v.now(), wait: versionRetry}
	if errors.Is(err, procutil.ErrTimeout) {
		r.slow, r.wait = true, versionSoon
		if was.slow {
			r.wait = min(2*was.wait, versionRetry)
		}
	}
	v.read = append(slices.DeleteFunc(v.read, func(r versionRead) bool { return sameFile(r.file, file) }), r)
	if len(v.read) > maxVersions {
		v.read = v.read[1:]
	}
}

// readOf is what is kept of file, zero for one never asked. Callers hold mu.
func (v *versions) readOf(file fs.FileInfo) versionRead {
	i := slices.IndexFunc(v.read, func(r versionRead) bool { return sameFile(r.file, file) })
	if i < 0 {
		return versionRead{}
	}
	return v.read[i]
}

// known is the version file said when asked, "" for one never asked.
func (v *versions) known(file fs.FileInfo) string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.readOf(file).version
}

// VersionOf is the version of the OpenCode at path, asked by a command, which waits
// commandWait at most.
func VersionOf(ctx context.Context, run runner, path string) (string, error) {
	return versionOf(ctx, run, path, commandWait)
}

// versionOf runs `opencode --version`, the OpenCode at path, in a home of
// its own, and reads the version it says within timeout.
func versionOf(ctx context.Context, run runner, path string, timeout time.Duration) (_ string, err error) {
	home, err := os.MkdirTemp("", "attn-opencode-")
	if err != nil {
		return "", fmt.Errorf("make a home to ask opencode its version in: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(home)) }()
	out, err := run(ctx, procutil.Cmd{
		Path: path, Args: []string{"--version"}, Dir: home,
		// Its own folder comes first: npm's opencode runs the node beside it.
		Env:     []string{"HOME=" + home, "PATH=" + filepath.Dir(path) + string(filepath.ListSeparator) + os.Getenv("PATH")},
		Timeout: timeout, MaxStdout: maxCmdStdout, MaxStderr: maxCmdStderr,
	})
	if err != nil {
		return "", failed("opencode --version", err)
	}
	words := strings.Fields(string(out))
	if len(words) == 0 {
		return "", errors.New("opencode --version said nothing")
	}
	if version := strings.TrimPrefix(words[len(words)-1], "v"); model.IsVersion(version) {
		return version, nil
	}
	return "", errors.New("opencode --version said no version attn reads")
}

// failed is err, of running command, without the words OpenCode said on
// stderr.
func failed(command string, err error) error {
	if exit, ok := errors.AsType[*procutil.ExitError](err); ok {
		return fmt.Errorf("%s exited with status %d", command, exit.Code)
	}
	return fmt.Errorf("%s: %w", command, err)
}
