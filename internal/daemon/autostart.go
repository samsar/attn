package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/loginitem"
	"github.com/samsar/attn/internal/model"
)

// ErrStartFailed means a started daemon didn't come up. The error carries
// why: its exit status and log tail, or the timeout.
var ErrStartFailed = errors.New("attn daemon failed to start")

// NotAnsweringError means a daemon holds the home's lock but hasn't
// answered on its socket within a start's time: it is wedged or stuck
// starting, and its log says which.
type NotAnsweringError struct {
	PID int
}

func (e *NotAnsweringError) Error() string {
	return fmt.Sprintf("attn daemon: pid %d holds the lock but is not answering", e.PID)
}

const (
	startProbeEvery = 50 * time.Millisecond
	startTimeout    = 10 * time.Second
	// maxLogBytes is the size past which daemon.log is rotated to
	// daemon.log.1 at the next start.
	maxLogBytes = 10 << 20
	// logTailLines and logTailBytes bound the log tail a start failure
	// quotes.
	logTailLines = 20
	logTailBytes = 16 << 10
)

// starter starts, replaces, stops and restarts daemons for a client of
// one build; tests shorten its timeout.
type starter struct {
	exe     string // the attn binary, run as `exe daemon`
	build   Build  // this attn, compared against the daemon's
	jobs    Jobs   // what starts the home's daemon at login; nil where nothing does
	timeout time.Duration
	log     *slog.Logger
}

// Jobs is what starts a home's daemon at login, and may run it: its launchd
// agent, or its systemd user service.
type Jobs interface {
	// By names it in a sentence: launchd, or systemd.
	By() string
	Status(ctx context.Context) (loginitem.Job, error)
	Kickstart(ctx context.Context) error
}

// Outcome is what a starting client did about the daemon's build.
type Outcome int

const (
	// Kept: the daemon runs this build or one indistinguishable from it,
	// or this client just started it.
	Kept Outcome = iota
	// Replaced: the daemon ran an older build of this attn, which this
	// client stopped and replaced with itself, through launchd or systemd
	// when that ran it.
	Replaced
	// OtherBuild: the daemon runs another attn build, which isn't this
	// client's to replace (see Build.judge).
	OtherBuild
	// NotReplaced: the daemon runs an older build of this attn and was
	// left running; Err says why.
	NotReplaced
)

// Upgrade is what Ensure found and did.
type Upgrade struct {
	Outcome Outcome
	// Daemon is the daemon that answered; for Replaced, the one stopped.
	Daemon model.Health
	// PID is the daemon serving now.
	PID int
	// By is what runs the daemon that answered, as it runs its successor
	// after a replacement: launchd, systemd, or "" for neither.
	By string
	// Err is why an older build wasn't replaced.
	Err error
}

// DowngradeError means attn.db's schema is newer than this attn knows, so
// a daemon this attn started would refuse to open it. Nothing is stopped.
type DowngradeError struct {
	Schema, Knows int64
}

func (e *DowngradeError) Error() string {
	return fmt.Sprintf("attn.db is at schema %d, newer than this attn knows (%d)", e.Schema, e.Knows)
}

// errPredates means launchd or systemd runs a daemon too old to report which
// file it runs, so a kickstart might start the same build again and every
// later command would restart it.
var errPredates = errors.New("an attn that old doesn't say which file it runs; attn daemon restart restarts it")

// Ensure returns once a daemon answers on h's socket, starting one if none
// does and replacing one running an older build of this attn (see
// Build.judge), through what starts it at login when that runs it. Concurrent callers
// start or replace a single daemon between them. Only starting clients
// call it; an open board never starts or stops a daemon. jobs is what starts
// h's daemon at login, nil for nothing.
func Ensure(ctx context.Context, h home.Home, jobs Jobs) (Upgrade, error) {
	s, err := newStarter(jobs)
	if err != nil {
		return Upgrade{}, err
	}
	return s.ensure(ctx, h)
}

func newStarter(jobs Jobs) (starter, error) {
	exe, err := executable.Path()
	if err != nil {
		return starter{}, fmt.Errorf("find the attn binary to start the daemon: %w", err)
	}
	build, err := buildOf(exe)
	if err != nil {
		return starter{}, err
	}
	return starter{exe: exe, build: build, jobs: jobs, timeout: startTimeout, log: slog.Default()}, nil
}

func (s starter) ensure(ctx context.Context, h home.Home) (Upgrade, error) {
	if d, err := healthOf(ctx, h); err == nil {
		if up, left := s.leave(d); left {
			return up, nil
		}
	}
	if err := h.Ensure(s.log); err != nil {
		return Upgrade{}, err
	}
	if err := home.ValidateSocketPath(h.Socket()); err != nil {
		return Upgrade{}, err
	}
	startLock, err := lockStart(ctx, h.StartLockFile())
	if err != nil {
		return Upgrade{}, err
	}
	defer startLock.Close()
	// Another client may have started or replaced one meanwhile.
	if d, err := healthOf(ctx, h); err == nil {
		return s.settle(ctx, h, d)
	}
	// A daemon holding the lock is starting (launchd's, or one run by hand)
	// or wedged. Another would only lose the lock to it, so wait for it.
	held, pid, err := ProbeLock(h.PIDFile())
	if err != nil {
		return Upgrade{}, err
	}
	if held {
		d, err := s.waitForHolder(ctx, h, pid)
		if err != nil {
			return Upgrade{}, err
		}
		return s.settle(ctx, h, d)
	}
	d, err := s.start(ctx, h, false, 0)
	if err != nil {
		return Upgrade{}, err
	}
	return Upgrade{Daemon: d, PID: d.PID}, nil
}

// leave returns the Upgrade for leaving d running, or false if d should be
// replaced.
func (s starter) leave(d model.Health) (Upgrade, bool) {
	up := Upgrade{Daemon: d, PID: d.PID}
	switch s.build.judge(d) {
	case keep:
		return up, true
	case other:
		up.Outcome = OtherBuild
		return up, true
	case newerSchema:
		up.Outcome, up.Err = NotReplaced, &DowngradeError{Schema: d.Schema, Knows: s.build.Schema}
		return up, true
	case replace:
	}
	return Upgrade{}, false
}

// settle leaves d running, or replaces it if it runs an older build of
// this attn. The caller holds the start lock.
func (s starter) settle(ctx context.Context, h home.Home, d model.Health) (Upgrade, error) {
	if up, left := s.leave(d); left {
		return up, nil
	}
	return s.replace(ctx, h, d)
}

// replace stops d, an older build of this attn, and starts this one in its
// place, by launchd or systemd when that ran d, which so keeps running it.
// The caller holds the start lock, so no client starts a daemon in the
// gap. Anything preventing d's stop leaves it running and is reported in
// the Upgrade; once d is stopped, failing to start its successor is an
// error, as for any start.
func (s starter) replace(ctx context.Context, h home.Home, d model.Health) (Upgrade, error) {
	left := Upgrade{Outcome: NotReplaced, Daemon: d, PID: d.PID}
	job, err := jobOf(ctx, s.jobs)
	if err != nil {
		left.Err = err
		return left, nil //nolint:nilerr // d runs on, and the client with it: the Upgrade says why it wasn't replaced
	}
	kept := job.PID != 0 && job.PID == d.PID
	if kept && d.Executable == nil {
		left.By = s.jobs.By()
		left.Err = fmt.Errorf("%s runs it, and %w", left.By, errPredates)
		return left, nil
	}
	// Stop only the daemon judged. One that has released the lock since needs
	// no stopping; another holding it now (restarted by launchd, say) wasn't
	// judged.
	held, pid, err := ProbeLock(h.PIDFile())
	switch {
	case err != nil:
		return Upgrade{}, err
	case held && pid != d.PID:
		left.Err = fmt.Errorf("another daemon (pid %d) took the home while this attn looked; the next command looks again", pid)
		return left, nil
	case held:
		if err := terminate(ctx, h, pid); err != nil {
			return Upgrade{}, err
		}
	}
	now, err := s.start(ctx, h, kept, d.PID)
	if err != nil {
		return Upgrade{}, err
	}
	up := Upgrade{Outcome: Replaced, Daemon: d, PID: now.PID}
	if kept {
		up.By = s.jobs.By()
	}
	return up, nil
}

// Loaded reports whether jobs, what starts a home's daemon at login (nil for
// nothing), is loaded, which is how Restart decides whether that starts the
// daemon. It is false where this user has none. It only asks.
func Loaded(ctx context.Context, jobs Jobs) (bool, error) {
	job, err := jobOf(ctx, jobs)
	return job.Loaded, err
}

// jobOf returns how jobs, what starts a home's daemon at login, stands.
func jobOf(ctx context.Context, jobs Jobs) (loginitem.Job, error) {
	if jobs == nil {
		return loginitem.Job{}, nil
	}
	job, err := jobs.Status(ctx)
	switch {
	case errors.Is(err, loginitem.ErrNoSession):
		return loginitem.Job{}, nil
	case err != nil:
		return loginitem.Job{}, fmt.Errorf("ask %s about the daemon: %w", jobs.By(), err)
	}
	return job, nil
}

// start starts a daemon for h in place of stopped, the daemon the caller
// just stopped (0 for none), and returns its health once it answers. It
// has what starts it at login do so where kept, or spawns this attn detached.
func (s starter) start(ctx context.Context, h home.Home, kept bool, stopped int) (model.Health, error) {
	if !kept {
		exited, err := s.spawn(h)
		if err != nil {
			return model.Health{}, err
		}
		return s.wait(ctx, h, exited)
	}
	if err := s.letGo(ctx, stopped); err != nil {
		return model.Health{}, err
	}
	if err := s.jobs.Kickstart(ctx); err != nil {
		return model.Health{}, err
	}
	return keptAnswers(ctx, h, s.timeout, s.jobs.By()+" started the daemon")
}

// letGo waits until launchd or systemd no longer reports pid as its daemon,
// normally milliseconds. pid releases its lock as it exits, just before they
// notice; a kickstart in between would find it running and start nothing.
func (s starter) letGo(ctx context.Context, pid int) error {
	if pid == 0 {
		return nil
	}
	return poll(ctx, s.timeout, func() (bool, error) {
		job, err := jobOf(ctx, s.jobs)
		return job.PID != pid, err
	}, func() error {
		return fmt.Errorf("%w: %s still names the stopped daemon (pid %d) as running after %s; the next command starts one",
			ErrStartFailed, s.jobs.By(), pid, s.timeout)
	})
}

// waitForHolder waits until the daemon holding the lock answers. One still
// silent at the timeout is reported as attn status reports it.
func (s starter) waitForHolder(ctx context.Context, h home.Home, pid int) (model.Health, error) {
	return answers(ctx, h, s.timeout, func() error {
		return fmt.Errorf("%w; see %s", &NotAnsweringError{PID: pid}, h.DaemonLog())
	})
}

// answers polls until a daemon for h answers, for up to wait, then returns
// timedOut's error.
func answers(ctx context.Context, h home.Home, wait time.Duration, timedOut func() error) (model.Health, error) {
	c := client.New(h.Socket())
	defer c.CloseIdleConnections()
	var d model.Health
	err := poll(ctx, wait, func() (bool, error) {
		var err error
		d, err = healthWith(ctx, c, h)
		return err == nil, nil
	}, timedOut)
	return d, err
}

// healthOf asks the socket's daemon who it is, failing unless it serves h.
func healthOf(ctx context.Context, h home.Home) (model.Health, error) {
	c := client.New(h.Socket())
	defer c.CloseIdleConnections()
	return healthWith(ctx, c, h)
}

func healthWith(ctx context.Context, c *client.Client, h home.Home) (model.Health, error) {
	d, err := c.Healthz(ctx)
	if err != nil {
		return model.Health{}, err
	}
	if !sameDir(d.Home, h.Path) {
		return model.Health{}, fmt.Errorf("the daemon on %s serves %s, not %s", h.Socket(), d.Home, h.Path)
	}
	return d, nil
}

func sameDir(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	return err == nil && os.SameFile(ai, bi)
}

// spawn starts `attn daemon` detached for h, appending its output to
// daemon.log, and reaps it in the background.
func (s starter) spawn(h home.Home) (<-chan error, error) {
	if err := rotateLog(h.DaemonLog()); err != nil {
		return nil, err
	}
	logFile, err := os.OpenFile(h.DaemonLog(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open daemon log: %w", err)
	}
	defer logFile.Close() // the child has its own descriptor once started

	// Not CommandContext: the daemon outlives this command.
	cmd := exec.Command(s.exe, "daemon") //nolint:gosec,noctx // G204: our own binary, without a shell; noctx: it must outlive ctx
	cmd.Env = spawnEnv(os.Environ(), h.Path)
	cmd.Dir = h.Path
	cmd.Stdout, cmd.Stderr = logFile, logFile
	// Its own session, so the terminal's hangup and ctrl-c don't reach it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s daemon: %w", s.exe, err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	return exited, nil
}

// wait polls until the daemon answers. A child exiting 0 either lost the
// lock to a daemon started elsewhere (so keep waiting) or refused to
// start; any other exit failed. The log says why.
func (s starter) wait(ctx context.Context, h home.Home, exited <-chan error) (model.Health, error) {
	c := client.New(h.Socket())
	defer c.CloseIdleConnections()
	deadline := time.NewTimer(s.timeout)
	defer deadline.Stop()
	tick := time.NewTicker(startProbeEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return model.Health{}, ctx.Err()
		case err := <-exited:
			exited = nil
			if err != nil {
				return model.Health{}, startFailed(h, err)
			}
			if err := refused(ctx, h); err != nil {
				return model.Health{}, err
			}
		case <-deadline.C:
			return model.Health{}, fmt.Errorf("%w: no answer on %s within %s; see %s", ErrStartFailed, h.Socket(), s.timeout, h.DaemonLog())
		case <-tick.C:
			if d, err := healthWith(ctx, c, h); err == nil {
				return d, nil
			}
		}
	}
}

// refused tells a child that exited 0 because it refused to start from one
// that lost the lock: a refusal leaves the lock free and nothing
// answering.
func refused(ctx context.Context, h home.Home) error {
	held, _, err := ProbeLock(h.PIDFile())
	switch {
	case err != nil:
		return err
	case held:
		return nil
	}
	if _, err := healthOf(ctx, h); err == nil {
		return nil
	}
	return startFailed(h, errors.New("it refused to start"))
}

// startFailed builds the error for a daemon that exited, quoting its log
// tail, where a failing daemon explains itself.
func startFailed(h home.Home, cause error) error {
	tail, err := logTail(h.DaemonLog())
	if err != nil {
		return fmt.Errorf("%w: %w (log %s unreadable: %w)", ErrStartFailed, cause, h.DaemonLog(), err)
	}
	return fmt.Errorf("%w: %w\nlast lines of %s:\n%s", ErrStartFailed, cause, h.DaemonLog(), tail)
}

// logTail returns the last lines of the log, from at most its last 16 KiB.
func logTail(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	offset := max(0, info.Size()-logTailBytes)
	b, err := io.ReadAll(io.NewSectionReader(f, offset, info.Size()-offset))
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-logTailLines):], "\n"), nil
}

// rotateLog moves a log over maxLogBytes to <log>.1, replacing the old
// one. Only a starting client rotates, never a running daemon, which keeps
// writing to the file it was given.
func rotateLog(path string) error {
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("check daemon log: %w", err)
	case info.Size() <= maxLogBytes:
		return nil
	}
	if err := os.Rename(path, path+".1"); err != nil {
		return fmt.Errorf("rotate daemon log: %w", err)
	}
	return nil
}
