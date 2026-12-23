package opencode

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/procutil"
)

// On a host, OpenCode is most often one file its installer put on PATH,
// whose path names no version, so attn asks it: `opencode --version`, once
// for each file. That starts no server, but logs to OpenCode's data folder
// and makes its others, so it runs with a home of its own, removed after.

const (
	// versionTimeout bounds asking for a version: an observation waits on
	// it, and so do the other harnesses'.
	versionTimeout = 2 * time.Second
	// versionRetry is how long a file that didn't say its version goes
	// without being asked again.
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
}

// versionRead is what file said at at; version is "" where it didn't say.
type versionRead struct {
	file    fs.FileInfo
	version string
	at      time.Time
}

// of is the version of the OpenCode at path, asked for the first time its
// file is seen; "" where it doesn't say.
func (v *versions) of(path string) string {
	file, err := os.Stat(path)
	if err != nil {
		return ""
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	for i, r := range v.read {
		if !sameExecutable(r.file, file) {
			continue
		}
		if r.version != "" || v.now().Sub(r.at) < versionRetry {
			return r.version
		}
		v.read = append(v.read[:i], v.read[i+1:]...)
		break
	}
	version, err := VersionOf(context.Background(), v.run, path)
	if err != nil {
		version = ""
	}
	v.read = append(v.read, versionRead{file: file, version: version, at: v.now()})
	if len(v.read) > maxVersions {
		v.read = v.read[1:]
	}
	return version
}

// known is the version file said when asked, "" for one never asked.
func (v *versions) known(file fs.FileInfo) string {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, r := range v.read {
		if sameExecutable(r.file, file) {
			return r.version
		}
	}
	return ""
}

// sameExecutable reports whether a and b are one file, not written since.
func sameExecutable(a, b fs.FileInfo) bool { return os.SameFile(a, b) && sameFile(a, b) }

// VersionOf runs `opencode --version`, the OpenCode at path, in a home of
// its own, and reads the version it says.
func VersionOf(ctx context.Context, run runner, path string) (_ string, err error) {
	home, err := os.MkdirTemp("", "attn-opencode-")
	if err != nil {
		return "", fmt.Errorf("make a home to ask opencode its version in: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(home)) }()
	out, err := run(ctx, procutil.Cmd{
		Path: path, Args: []string{"--version"}, Dir: home,
		// Its own folder comes first: npm's opencode runs the node beside it.
		Env:     []string{"HOME=" + home, "PATH=" + filepath.Dir(path) + string(filepath.ListSeparator) + os.Getenv("PATH")},
		Timeout: versionTimeout, MaxStdout: maxCmdStdout, MaxStderr: maxCmdStderr,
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
