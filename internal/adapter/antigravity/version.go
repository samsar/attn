package antigravity

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/samsar/attn/internal/looks"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/procutil"
)

// The version installed is what `agy --version` says, asked once for each file:
// agy replaces its executable in place as it updates. The version an agy runs
// is another matter, and comes from its own log (log.go).

const (
	// versionTimeout bounds asking for a version, and versionDrain the wait for
	// what a child it left behind holds open: the node's looks wait on it. It
	// takes 0.3 s.
	versionTimeout = 2 * time.Second
	versionDrain   = 200 * time.Millisecond
	// versionRetry is how long a file that didn't say goes unasked.
	versionRetry     = 10 * time.Minute
	maxVersionOutput = 4 << 10
)

// versions keeps what the installed agy said its version is.
type versions struct {
	run  func(context.Context, procutil.Cmd) ([]byte, error)
	stat func(string) (fs.FileInfo, error)
	now  func() time.Time
	// files and asks bound looking at the file, and asking it.
	files, asks *looks.Looks

	log     *slog.Logger
	mu      sync.Mutex
	last    versionRead
	trouble trouble
}

// versionRead is what file said at at; version is "" where it didn't.
type versionRead struct {
	file    fs.FileInfo
	version string
	at      time.Time
}

func newVersions(cfg Config) *versions {
	return &versions{
		run: cfg.Run, stat: cfg.Stat, now: cfg.Now, log: cfg.Log, trouble: trouble{atOnce: true},
		files: looks.New(cfg.Log, cfg.lookLimit, 1), asks: looks.New(cfg.Log, versionTimeout+versionDrain+cfg.lookLimit, 1),
	}
}

// of is the version of the agy at path, "" where it doesn't say.
func (v *versions) of(path string) string {
	if path == "" {
		return ""
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	file, err := looks.Do(context.Background(), v.files, path, func() (fs.FileInfo, error) { return v.stat(path) })
	switch {
	case looks.Unanswered(err):
		return v.last.version
	case err != nil:
		return ""
	}
	if v.last.file != nil && sameFile(v.last.file, file) && (v.last.version != "" || v.now().Sub(v.last.at) < versionRetry) {
		return v.last.version
	}
	// First, so that one that never answers isn't started again at each look.
	v.last = versionRead{file: file, at: v.now()}
	version, err := looks.Do(context.Background(), v.asks, path, func() (string, error) {
		return versionOf(context.Background(), v.run, path)
	})
	v.trouble.note(v.log, "the version of the agy installed", err)
	if err == nil {
		v.last.version = version
	}
	return v.last.version
}

// sameFile reports whether a and b are one file, not written since.
func sameFile(a, b fs.FileInfo) bool {
	return os.SameFile(a, b) && a.ModTime().Equal(b.ModTime()) && a.Size() == b.Size()
}

// versionOf runs `agy --version`, the agy at path, with its updates off and in
// a home of its own, where anything it writes, a log too, goes when it is done.
func versionOf(ctx context.Context, run func(context.Context, procutil.Cmd) ([]byte, error), path string) (_ string, err error) {
	home, err := os.MkdirTemp("", "attn-agy-")
	if err != nil {
		return "", fmt.Errorf("make a home to ask agy its version in: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(home)) }()
	out, err := run(ctx, procutil.Cmd{
		Path: path, Args: []string{"--version"}, Dir: home,
		Env:     []string{"HOME=" + home, "PATH=" + filepath.Dir(path) + string(filepath.ListSeparator) + os.Getenv("PATH"), "AGY_CLI_DISABLE_AUTO_UPDATE=1"},
		Timeout: versionTimeout, WaitDelay: versionDrain, MaxStdout: maxVersionOutput, MaxStderr: maxVersionOutput,
	})
	if err != nil {
		return "", err
	}
	if version := string(bytes.TrimSpace(out)); model.IsVersion(version) {
		return version, nil
	}
	return "", errors.New("agy --version said no version attn reads")
}
