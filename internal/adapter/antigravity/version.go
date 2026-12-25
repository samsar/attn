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
//
// That takes 0.3 s, and many times as long where a file first runs on a busy Mac,
// since macOS checks new programs one after another. So one question at a time runs
// by itself, and each that needs the answer waits as long as it can: a look, which
// the news of every agent waits on, a moment; the question for the usage, to its end.
// It ends with the context of the one that began it, a node's or a command's.

const (
	// versionTimeout bounds asking for a version, and versionDrain the wait for
	// what a child it left behind holds open.
	versionTimeout = 20 * time.Second
	versionDrain   = 200 * time.Millisecond
	// versionWait is how long looks wait for a question, unless the last with that
	// file ran out of time.
	versionWait = 2 * time.Second
	// commandWait is how long a command waits, which ends its question then: attn
	// doctor --json has 9 s for all it looks at, of which a sign-in that hangs takes
	// 5. An agy killed so has versionEnds to go.
	commandWait = 3 * time.Second
	versionEnds = time.Second
	// versionSoon is how long a file goes unasked after a try that ran out of
	// time, twice as long after each more, and versionRetry how long one that
	// failed or said no version does, the most there is.
	versionSoon      = 30 * time.Second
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

	log  *slog.Logger
	mu   sync.Mutex
	last versionRead
	// asking is closed once the question that is out has ended; nil where none is. The
	// last was begun at asked, to end with until.
	asking  chan struct{}
	asked   time.Time
	until   context.Context
	trouble trouble
}

// versionRead is what is known of the version of file: "" where the try that ended
// at at brought none, and the next is due after wait. slow says that it ran out of
// time.
type versionRead struct {
	file    fs.FileInfo
	version string
	at      time.Time
	wait    time.Duration
	slow    bool
}

// when is when an agy whose version isn't known is asked.
type when int

const (
	ifDue  when = iota // unless the last try was too short a time ago
	atOnce             // whatever came of the last try, as at the user's word
	never
)

func newVersions(cfg Config) *versions {
	return &versions{
		run: cfg.Run, stat: cfg.Stat, now: cfg.Now, log: cfg.Log, trouble: trouble{atOnce: true},
		files: looks.New(cfg.Log, cfg.lookLimit, 1), asks: looks.New(cfg.Log, versionTimeout+versionDrain+cfg.lookLimit, 1),
	}
}

// of is the version of the agy at path, "" where it isn't known, for a look: it
// waits until versionWait after the question began, and what comes later the next
// look has. ctx is the node's, with which a question begun here ends.
func (v *versions) of(ctx context.Context, path string) string {
	version, asking, wait := v.know(ctx, path, ifDue)
	if asking == nil || wait <= 0 {
		return version
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-asking:
		v.mu.Lock()
		defer v.mu.Unlock()
		return v.last.version
	case <-timer.C:
		return ""
	}
}

// await is of for one that can wait: until agy has said it, the try has failed or ctx
// has ended. A file that took its place meanwhile is asked as well, but no third.
func (v *versions) await(ctx context.Context, path string, first when) string {
	for _, w := range []when{first, ifDue} {
		version, asking, _ := v.know(ctx, path, w)
		if asking == nil {
			return version
		}
		select {
		case <-asking:
		case <-ctx.Done():
			v.cut(asking)
			return ""
		}
	}
	version, _, _ := v.know(ctx, path, never)
	return version
}

// cut waits until asking is over, where its context is: its agy is killed then, and its
// folder goes, which a process that ends first would leave behind.
func (v *versions) cut(asking <-chan struct{}) {
	v.mu.Lock()
	over := v.until.Err() != nil
	v.mu.Unlock()
	if !over {
		return
	}
	select {
	case <-asking:
	case <-time.After(versionEnds):
	}
}

// retries reports whether agy, whose version isn't known, is asked again sooner than
// one that failed: it ran out of time, or has just taken another's place.
func (v *versions) retries() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.last.file != nil && v.last.wait < versionRetry
}

// know is the version of the agy at path where it is known. Where it isn't, asking is
// the question that is out, begun here if w says so, to end with ctx, and nil if there
// is none; wait is how long a look may still wait for it.
func (v *versions) know(ctx context.Context, path string, w when) (version string, asking <-chan struct{}, wait time.Duration) {
	if path == "" {
		return "", nil, 0
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	file, err := looks.Do(context.Background(), v.files, path, func() (fs.FileInfo, error) { return v.stat(path) })
	switch {
	case looks.Unanswered(err):
		return v.last.version, nil, 0
	case err != nil:
		v.last = versionRead{}
		return "", nil, 0
	}
	if v.last.file == nil || !sameFile(v.last.file, file) {
		v.last = versionRead{file: file}
	}
	if v.last.version != "" {
		return v.last.version, nil, 0
	}
	now := v.now()
	if v.asking == nil && (w == atOnce || w == ifDue && now.Sub(v.last.at) >= v.last.wait) {
		v.asking, v.asked, v.until = make(chan struct{}), now, ctx
		go v.ask(ctx, path, file, w) //nolint:gosec // G118: it ends with ctx; only the bound on asking doesn't
	}
	if !v.last.slow {
		wait = versionWait - now.Sub(v.asked)
	}
	return "", v.asking, wait
}

// ask asks the agy at path, which is file, its version. One cut short as ctx ends says
// nothing of that agy.
func (v *versions) ask(ctx context.Context, path string, file fs.FileInfo, w when) {
	version, err := looks.Do(context.Background(), v.asks, path, func() (string, error) {
		return versionOf(ctx, v.run, path)
	})
	v.mu.Lock()
	defer v.mu.Unlock()
	close(v.asking)
	v.asking = nil
	if err != nil && ctx.Err() != nil {
		return // cut short
	}
	if !sameFile(v.last.file, file) {
		return // it was replaced meanwhile, and this is the version of the one before
	}
	v.trouble.note(v.log, "the version of the agy installed", err)
	was := v.last
	v.last = versionRead{file: file, version: version, at: v.now(), wait: versionRetry}
	if looks.Unanswered(err) || errors.Is(err, procutil.ErrTimeout) {
		v.last.slow, v.last.wait = true, versionSoon
		switch {
		case was.slow && w == atOnce:
			v.last.wait = was.wait
		case was.slow:
			v.last.wait = min(2*was.wait, versionRetry)
		}
	}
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
