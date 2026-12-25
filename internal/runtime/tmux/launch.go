package tmux

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/samsar/attn/internal/platform"
)

// A run's folder, command and environment reach its pane through a private
// file, never tmux's command line: on macOS a tmux server keeps its
// starting client's command line as its own, visible to any user in ps, and
// a tmux client refuses commands over 16 KiB, which an environment can
// exceed. The pane runs Options.Exec (attn exec-run) on the file, which
// execs the run in its place (ExecRun).

const (
	// launchesName is the run files' directory, inside the server's.
	launchesName = "runs"
	// staleAfter is the age at which an unread run file is abandoned; a
	// pane reads its file within milliseconds of starting.
	staleAfter = time.Minute
	// replacedPace is how often a respawned run checks whether the process
	// it replaces has exited.
	replacedPace = 50 * time.Millisecond
)

// launch is a run file's content. Env excludes what tmux sets for the pane.
// For a Respawn, Replaces is the process to wait out first; Note is a line
// to print on the pane before the run starts (e.g. why attn began or
// reloaded the chief's desk).
type launch struct {
	Harness  string    `json:"harness,omitempty"`
	Dir      string    `json:"dir"`
	Argv     []string  `json:"argv"`
	Env      []string  `json:"env"`
	Replaces *replaced `json:"replaces,omitempty"`
	Note     string    `json:"note,omitempty"`
}

// replaced is the process a respawned run replaces. Start (Unix
// microseconds) keeps a later process that reused the pid from being
// waited for. Quits says ctrl+c is pressed at it first, for QuitWithin.
type replaced struct {
	PID   int   `json:"pid"`
	Start int64 `json:"start"`
	Quits bool  `json:"quits,omitempty"`
}

func (s *Server) launchesDir() string { return filepath.Join(s.dir, launchesName) }

// SweepLaunches removes run files a pane never read, older than
// staleAfter, so their environment doesn't stay on disk. It takes the
// server's lock, which serializes it with Create and a run file written
// for the same id; Create's own sweep calls the unexported one under that
// lock. The node also sweeps at startup and periodically.
func (s *Server) SweepLaunches() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sweepLaunches()
}

// sweepLaunches removes run files older than staleAfter from a pane that
// never read them, so the environment in one doesn't stay on disk. Create
// calls it whenever a run starts, including one already hosted.
func (s *Server) sweepLaunches() error {
	dir := s.launchesDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create the runs directory: %w", err)
	}
	if err := sweep(dir, time.Now()); err != nil {
		return fmt.Errorf("sweep abandoned run files: %w", err)
	}
	return nil
}

// writeLaunch writes spec's file (0600, in a 0700 directory) and returns
// its path, first sweeping abandoned files. Each start has a file of its own,
// named by its run: one of the same run that is still starting, and that a
// Respawn is about to end, would take the new one's with it.
func (s *Server) writeLaunch(spec Spec) (string, error) {
	dir := s.launchesDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if err := sweep(dir, time.Now()); err != nil {
		return "", err
	}
	l := launch{Harness: spec.Harness, Dir: spec.Dir, Argv: spec.Argv, Env: paneEnv(spec.Env), Note: spec.Note}
	if p := spec.Replaces; p.PID > 0 {
		l.Replaces = &replaced{PID: p.PID, Start: p.Start.UnixMicro(), Quits: spec.Quits}
	}
	b, err := json.Marshal(l)
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, spec.ID+"-"+strings.ToLower(rand.Text()))
	return path, writeFile(path, b)
}

// sweep removes files in dir older than staleAfter, left by panes that
// never started (attn's binary gone, say), so their environment doesn't
// stay on disk.
func sweep(dir string, now time.Time) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if e.IsDir() {
			continue // a run is a file
		}
		info, err := e.Info()
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue // its pane took it meanwhile
		case err != nil:
			errs = append(errs, err)
			continue
		}
		if now.Sub(info.ModTime()) > staleAfter {
			errs = append(errs, removeFile(filepath.Join(dir, e.Name())))
		}
	}
	return errors.Join(errs...)
}

// removeFile removes path, ignoring that it may be gone already.
func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Shutdown says how harness's process ends, for a run that replaces one:
// the harness's name, for words, and how long its shutdown may take given
// env, the environment the run starts in.
type Shutdown func(harness string, env []string) (name string, wait time.Duration)

// ExecRun is what each pane runs, through Options.Exec. It takes the run
// file at path, waits as shutdown says for any replaced process to exit (a file
// from before they named their harness gives it ""), prints the note on w (the
// pane), then execs the run in its folder with its environment plus tmux's pane
// variables. It returns only on failure.
func ExecRun(path string, shutdown Shutdown, w io.Writer, exec func(argv0 string, argv, env []string) error) error {
	l, err := takeLaunch(path)
	if err != nil {
		return err
	}
	if p := l.Replaces; p != nil {
		name, wait := shutdown(l.Harness, l.Env)
		if p.Quits {
			wait += QuitWithin
		}
		if err := awaitExit(*p, name, wait, platform.ProcStart, w); err != nil {
			return err
		}
	}
	if l.Note != "" {
		// A pane that can't be written to starts the run all the same.
		_, _ = fmt.Fprintln(w, l.Note)
	}
	if err := os.Chdir(l.Dir); err != nil {
		return fmt.Errorf("start the run: %w", err)
	}
	if err := exec(l.Argv[0], l.Argv, l.env(os.Environ())); err != nil {
		return fmt.Errorf("run %s: %w", l.Argv[0], err)
	}
	return nil
}

// awaitExit waits until p, a process of the harness name, is gone: no
// process has its pid, or that pid's start time differs by more than
// platform.StartSlack (a looser match could start a second one on the same
// conversation). It reports on w and fails after wait, so the run never
// starts.
func awaitExit(p replaced, name string, wait time.Duration, start func(int) (time.Time, error), w io.Writer) error {
	// A pane that can't be written to waits all the same.
	_, _ = fmt.Fprintf(w, "attn: restarting %s; waiting for the one before to exit\n", name)
	deadline := time.Now().Add(wait)
	for {
		began, err := start(p.PID)
		switch {
		case errors.Is(err, platform.ErrNoProcess), err == nil && began.Sub(time.UnixMicro(p.Start)).Abs() > platform.StartSlack:
			return nil
		case err != nil:
			return fmt.Errorf("look at the %s this one replaces: %w", name, err)
		case !time.Now().Before(deadline):
			return fmt.Errorf("the %s this one replaces (pid %d) hasn't exited in %s, so attn didn't start this one", name, p.PID, wait)
		}
		time.Sleep(replacedPace)
	}
}

// takeLaunch reads and removes the run file at path, so its values stay on
// disk only until the pane starts. Only a file named by a run id in a runs
// directory is read, and only a valid one is removed.
func takeLaunch(path string) (launch, error) {
	if !filepath.IsAbs(path) || filepath.Base(filepath.Dir(path)) != launchesName || !runIDPattern.MatchString(filepath.Base(path)) {
		return launch{}, fmt.Errorf("%s isn't a run's file", path)
	}
	path = filepath.Clean(path)
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0) //nolint:gosec // G703: checked above to be a run's file, by its name and directory
	if err != nil {
		return launch{}, fmt.Errorf("read the run's file: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return launch{}, fmt.Errorf("read the run's file: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return launch{}, fmt.Errorf("%s isn't a private regular run file", path)
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return launch{}, fmt.Errorf("read the run's file: %w", err)
	}
	var l launch
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&l); err != nil {
		return launch{}, fmt.Errorf("%s isn't a run's file: %w", path, err)
	}
	if !filepath.IsAbs(l.Dir) || len(l.Argv) == 0 || !filepath.IsAbs(l.Argv[0]) {
		return launch{}, fmt.Errorf("%s isn't a run's file: it names no absolute folder and command", path)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) { //nolint:gosec // G703: checked above, and read as a run's file
		return launch{}, fmt.Errorf("remove the run's file: %w", err)
	}
	return l, nil
}

// env is the run's environment plus PWD and the variables tmux set for the
// pane, taken from own.
func (l launch) env(own []string) []string {
	env := append(slices.Clone(l.Env), "PWD="+l.Dir)
	for _, kv := range own {
		if name, _, _ := strings.Cut(kv, "="); tmuxSets[name] {
			env = append(env, kv)
		}
	}
	return env
}
