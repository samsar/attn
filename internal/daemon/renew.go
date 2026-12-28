package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/store/sqlite"
	"github.com/samsar/attn/internal/textutil"
)

// Renewal.
//
// An upgrade puts another file at the path the daemon runs from. The daemon
// notices, has the new build say that it can serve this home, waits until
// nothing it does for you is under way, and stops with ErrRenew; its process
// then becomes the new build (Renew). The pid stays, so launchd and systemd see
// no stop, and one that neither keeps goes on too. Agents attn hosts run on in
// tmux meanwhile. A build that can't serve the home is never run: the daemon
// stays as it is, and says why.

// ErrRenew means Run ended for the build now at its path to go on in its place.
var ErrRenew = errors.New("a new build of attn is at the daemon's path")

const (
	renewEvery = 3 * time.Second
	// renewAgain is how long a build that couldn't serve the home is left alone,
	// unless another takes its place.
	renewAgain = 2 * time.Minute
	// checkTimeout bounds a new build's answer: a first run of a file can be slow
	// where macOS or a scanner looks at it first.
	checkTimeout = 30 * time.Second
)

// renewer watches the daemon's path for another build.
type renewer struct {
	started model.Executable
	every   time.Duration
	// check has the build at path say whether it can serve this home; busy is
	// whether something is under way that a restart would cut short; say notes
	// why the build there isn't run, "" for nothing in the way.
	check func(ctx context.Context, path string) error
	busy  func() bool
	say   func(why string)
	log   *slog.Logger
}

// wait returns true once the daemon is to end for another build at its path,
// false as ctx ends.
func (r renewer) wait(ctx context.Context) bool {
	if !r.started.Known() {
		return false // which file it runs is unknown, so every other would look new
	}
	tick := time.NewTicker(r.every)
	defer tick.Stop()
	var (
		seen, checked, refused model.Executable
		refusedAt              time.Time
		waits                  bool
	)
	for {
		select {
		case <-ctx.Done():
			return false
		case <-tick.C:
		}
		now, err := executable.At(r.started.Path)
		switch {
		case err != nil:
			seen = model.Executable{} // on its way, or gone for good
			continue
		case now.SameFile(r.started):
			if refused.Known() {
				refused = model.Executable{}
				r.say("")
			}
			continue
		case !now.SameFile(seen):
			seen = now // let it settle for one look
			continue
		case now.SameFile(refused) && time.Since(refusedAt) < renewAgain:
			continue
		}
		if !now.SameFile(checked) {
			if err := r.check(ctx, now.Path); err != nil {
				if ctx.Err() != nil {
					return false
				}
				if !now.SameFile(refused) {
					r.log.Warn("the new build of attn can't serve this home; this one goes on", "binary", now.Path, "err", err)
				}
				refused, refusedAt = now, time.Now()
				r.say(textutil.Clean(err.Error(), maxRefusal))
				continue
			}
			checked, refused = now, model.Executable{}
			r.say("")
		}
		if r.busy() {
			if !waits {
				r.log.Info("a new build of attn is here; the daemon moves to it once what is under way has ended", "binary", now.Path)
			}
			waits = true
			continue
		}
		r.log.Info("a new build of attn is here; the daemon moves to it", "binary", now.Path)
		return true
	}
}

// maxRefusal caps why a build isn't run, in runes.
const maxRefusal = 300

// CheckArgs are what a daemon asks the build at its path before it lets it take
// its place: whether it can serve a home whose attn.db has schema.
func CheckArgs(schema int64) []string {
	return []string{"daemon", "check", "--schema", strconv.FormatInt(schema, 10)}
}

// Check fails where this attn can't serve a home whose attn.db has schema.
func Check(schema int64) error {
	knows, err := sqlite.Schema()
	if err != nil {
		return err
	}
	if schema > knows {
		return &DowngradeError{Schema: schema, Knows: knows}
	}
	return nil
}

// checkBuild runs the attn at path as CheckArgs says, for the home at dir.
func checkBuild(schema int64, dir string) func(ctx context.Context, path string) error {
	return func(ctx context.Context, path string) error {
		_, err := procutil.Run(ctx, procutil.Cmd{
			Path: path, Args: CheckArgs(schema), Env: spawnEnv(os.Environ(), dir), Dir: dir,
			Timeout: checkTimeout, MaxStdout: 4 << 10, MaxStderr: 4 << 10,
		})
		if exit, ok := errors.AsType[*procutil.ExitError](err); ok && exit.Stderr != "" {
			return errors.New(strings.TrimPrefix(exit.Stderr, "attn: "))
		}
		if err != nil {
			return fmt.Errorf("it doesn't run: %w", err)
		}
		return nil
	}
}

// Renew makes this process the attn at path, as its daemon, with exec
// (syscall.Exec). It returns only where that fails.
func Renew(path string, exec func(argv0 string, argv, envv []string) error) error {
	if err := exec(path, []string{path, "daemon"}, os.Environ()); err != nil {
		return fmt.Errorf("run %s in this daemon's place: %w", path, err)
	}
	return nil
}

// adoptChildren collects, as they end, the processes that the build this
// process ran before started: they are its children still, and would stay as
// ended ones that nothing collects.
func adoptChildren(log *slog.Logger) {
	procs, err := platform.Processes()
	if err != nil {
		log.Warn("can't look for the processes an earlier build left", "err", err)
		return
	}
	for _, p := range procs {
		if p.PPID != os.Getpid() {
			continue
		}
		if child, err := os.FindProcess(p.PID); err == nil {
			go func() { _, _ = child.Wait() }() // how it ended is no one's question any more
		}
	}
}
