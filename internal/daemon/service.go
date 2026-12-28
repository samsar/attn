package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"syscall"
	"time"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/loginitem"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store/sqlite"
)

// stopWait bounds the wait for a stopped daemon to release its lock: its
// shutdown takes up to 5s, and launchd allows it 15s.
const stopWait = 20 * time.Second

// Agent is what starts a home's daemon at login, as it is put in place and
// taken out: a launchd agent, or a systemd user service (Unit).
type Agent interface {
	Jobs
	// Label is its name there, and Path its file.
	Label() string
	Path() string
	// Preflight refuses what Install would, changing nothing.
	Preflight(ctx context.Context, spec loginitem.Spec) error
	Install(ctx context.Context, spec loginitem.Spec) error
	// Uninstall stops its daemon and removes its file; removed is false when
	// there was nothing to undo.
	Uninstall(ctx context.Context) (removed bool, err error)
}

// Install hands h's daemon to agent, which starts it at every login and after
// a crash. A daemon running outside it is stopped first so the agent's is the
// one that runs; Install returns its pid once it answers. The start lock is
// held throughout, so no client starts a rival, and what the agent can't run
// (Preflight) or a newer attn.db (DowngradeError) is refused before anything
// is stopped.
func Install(ctx context.Context, h home.Home, agent Agent, spec loginitem.Spec) (int, error) {
	if err := h.Ensure(slog.Default()); err != nil {
		return 0, err
	}
	if err := agent.Preflight(ctx, spec); err != nil {
		return 0, err
	}
	knows, err := sqlite.Schema()
	if err != nil {
		return 0, err
	}
	startLock, err := lockStart(ctx, h.StartLockFile())
	if err != nil {
		return 0, err
	}
	defer startLock.Close()
	if err := refuseDowngrade(ctx, h, knows); err != nil {
		return 0, err
	}
	stopped, err := stop(ctx, h)
	if err != nil {
		return 0, err
	}
	if err := agent.Install(ctx, spec); err != nil {
		if stopped != 0 {
			err = errors.Join(err, startAgain(ctx, h))
		}
		return 0, err
	}
	d, err := keptAnswers(ctx, h, startTimeout, agent.By()+" loaded the daemon")
	return d.PID, err
}

// startAgain starts a daemon as any command does, in the place of one stopped
// for nothing: an open board starts none. The start lock is held.
func startAgain(ctx context.Context, h home.Home) error {
	s, err := newStarter(nil)
	if err != nil {
		return err
	}
	_, err = s.start(ctx, h, false, 0)
	return err
}

// Stop stops the daemon serving h, if any, and returns its pid (0 if none
// ran). The start lock is held meanwhile, so a client replacing the daemon
// finishes first. The daemon exits 0, which launchd and systemd leave stopped
// until the next login.
func Stop(ctx context.Context, h home.Home) (int, error) {
	// A home without a daemon is left alone, even a missing one.
	if held, _, err := ProbeLock(h.PIDFile()); err != nil || !held {
		return 0, err
	}
	// Only attn's own daemon is signalled: a lock in a directory that isn't
	// an attn home is someone else's.
	if err := h.Check(); err != nil {
		return 0, err
	}
	startLock, err := lockStart(ctx, h.StartLockFile())
	if err != nil {
		return 0, err
	}
	defer startLock.Close()
	return stop(ctx, h)
}

// Restarted is what Restart did.
type Restarted struct {
	// Stopped is the daemon stopped, 0 if none ran.
	Stopped int
	// Daemon is the daemon serving now.
	Daemon model.Health
	// By is what starts the home's daemon at login, and started the one
	// serving now: launchd, systemd, or "" for neither.
	By string
	// This reports that the daemon runs this attn. One launchd or systemd
	// started runs the attn it was installed with.
	This bool
}

// Restart stops the daemon serving h, if any, and starts one in its place:
// by what starts it at login where that is loaded, else this attn. It holds the
// start lock throughout, so it races no client, and stops nothing when
// attn.db is newer than this attn knows (DowngradeError). jobs is what starts
// h's daemon at login, nil for nothing.
func Restart(ctx context.Context, h home.Home, jobs Jobs) (Restarted, error) {
	s, err := newStarter(jobs)
	if err != nil {
		return Restarted{}, err
	}
	return s.restart(ctx, h)
}

func (s starter) restart(ctx context.Context, h home.Home) (Restarted, error) {
	if err := h.Ensure(s.log); err != nil {
		return Restarted{}, err
	}
	if err := home.ValidateSocketPath(h.Socket()); err != nil {
		return Restarted{}, err
	}
	startLock, err := lockStart(ctx, h.StartLockFile())
	if err != nil {
		return Restarted{}, err
	}
	defer startLock.Close()
	if err := refuseDowngrade(ctx, h, s.build.Schema); err != nil {
		return Restarted{}, err
	}
	// With a loaded agent, its daemon is the one to start, whatever runs now:
	// its own, none (attn daemon stop left it down), or one started outside
	// it, which it then takes back.
	job, err := jobOf(ctx, s.jobs)
	if err != nil {
		return Restarted{}, err
	}
	var r Restarted
	if job.Loaded {
		r.By = s.jobs.By()
	}
	if r.Stopped, err = stop(ctx, h); err != nil {
		return Restarted{}, err
	}
	if r.Daemon, err = s.start(ctx, h, job.Loaded, r.Stopped); err != nil {
		return Restarted{}, err
	}
	r.This = r.Daemon.Executable != nil && r.Daemon.Executable.SameFile(s.build.Exe)
	return r, nil
}

// refuseDowngrade fails when the daemon serving h reports an attn.db
// schema newer than knows, since a replacement would refuse to open it. A
// daemon that doesn't answer reports nothing; its replacement will refuse
// on its own if it must.
func refuseDowngrade(ctx context.Context, h home.Home, knows int64) error {
	if d, err := healthOf(ctx, h); err == nil && d.Schema > knows {
		return &DowngradeError{Schema: d.Schema, Knows: knows}
	}
	return nil
}

// Uninstall takes h's daemon back from agent: taking out a loaded agent stops
// its daemon, which Uninstall waits for, and the next command starts one as
// before. A daemon running outside it is left alone, even beside a loaded
// agent (one started after the agent's exited 0, say).
// removed is false when no agent was installed.
func Uninstall(ctx context.Context, h home.Home, agent Agent) (removed bool, err error) {
	startLock, err := lockStart(ctx, h.StartLockFile())
	switch {
	case errors.Is(err, fs.ErrNotExist): // the home is gone; its agent may not be
	case err != nil:
		return false, err
	default:
		defer startLock.Close()
	}
	job, err := agent.Status(ctx)
	if err != nil {
		return false, err
	}
	held, pid, err := ProbeLock(h.PIDFile())
	if err != nil {
		return false, err
	}
	if removed, err = agent.Uninstall(ctx); err != nil || !held || job.PID == 0 || job.PID != pid {
		return removed, err
	}
	return removed, waitReleased(ctx, h, pid)
}

// stop ends the daemon holding h's lock, if any, and returns its pid (0 if
// none).
func stop(ctx context.Context, h home.Home) (int, error) {
	held, pid, err := ProbeLock(h.PIDFile())
	if err != nil || !held {
		return 0, err
	}
	return pid, terminate(ctx, h, pid)
}

// terminate sends SIGTERM to pid, the daemon recorded in h's lock, then
// waits for it to release the lock.
func terminate(ctx context.Context, h home.Home, pid int) error {
	if pid <= 0 {
		return fmt.Errorf("a daemon holds %s without recording its pid; stop it by hand", h.PIDFile())
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("stop the daemon (pid %d): %w", pid, err)
	}
	return waitReleased(ctx, h, pid)
}

// waitReleased waits for the daemon pid to release h's lock.
func waitReleased(ctx context.Context, h home.Home, pid int) error {
	return poll(ctx, stopWait, func() (bool, error) {
		held, _, err := ProbeLock(h.PIDFile())
		return !held, err
	}, func() error {
		return fmt.Errorf("the daemon (pid %d) still holds its lock %s after being stopped", pid, stopWait)
	})
}

// keptAnswers waits up to wait for the daemon launchd or systemd just loaded
// or started, as did says, to answer.
func keptAnswers(ctx context.Context, h home.Home, wait time.Duration, did string) (model.Health, error) {
	return answers(ctx, h, wait, func() error {
		return fmt.Errorf("%w: %s, but nothing answered within %s; see %s", ErrStartFailed, did, wait, h.DaemonLog())
	})
}

// poll checks done every startProbeEvery until it reports true, for up to
// wait, then returns timedOut's error.
func poll(ctx context.Context, wait time.Duration, done func() (bool, error), timedOut func() error) error {
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	tick := time.NewTicker(startProbeEvery)
	defer tick.Stop()
	for {
		ok, err := done()
		if ok || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return timedOut()
		case <-tick.C:
		}
	}
}
