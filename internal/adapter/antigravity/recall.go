package antigravity

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/looks"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
)

var _ harness.Recalls = (*Adapter)(nil)

// logsWithin is how long after its process an agy's log can begin. It takes a
// fraction of a second, and longer where macOS first checks a new program.
const logsWithin = 10 * time.Second

// recallWithin is how long in all a folder that doesn't answer is asked of what a lost
// agy left, again after each recallPace. That can pass by itself, unlike a log that is
// missing, or two that could be the agy's.
const (
	recallWithin = 5 * time.Second
	recallPace   = 250 * time.Millisecond
)

// logPID comes before the number of the process whose log it is.
var logPID = []byte("] Starting language server process with pid ")

// Recall says which conversation the agy of run was on as it went, by its own log,
// which names each as it opens it, and stays once it has gone; and whether it was
// started with a first prompt. It fails where no log names that process, or can't be
// read: attn never takes another agy's conversation for its.
func (a *Adapter) Recall(ctx context.Context, run node.LostRun) (node.Recalled, error) {
	got := node.Recalled{Prompted: Prompted(run.Args)}
	pid, start, ok := node.ParseProcessKey(run.Key)
	if !ok {
		return got, errors.New("attn never saw its process")
	}
	ctx, cancel := context.WithTimeout(ctx, recallWithin)
	defer cancel()
	var id string
	var err error
	for {
		id, err = looks.Do(ctx, a.recalls, run.Key, func() (string, error) { return a.lastShown(ctx, pid, start) })
		if !looks.Unanswered(err) || ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(recallPace):
		}
	}
	if err != nil {
		return got, fmt.Errorf("read what its agy left: %w", cause(err))
	}
	got.Session = id
	return got, nil
}

// lastShown is the conversation that the agy of process pid, begun at start, showed
// last, "" where it opened none.
func (a *Adapter) lastShown(ctx context.Context, pid int, start time.Time) (string, error) {
	dir := filepath.Join(a.cfg.Home, stateDir, logDir)
	if _, err := a.cfg.Stat(dir); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	var its []string
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if !logFile.MatchString(e.Name()) {
			continue
		}
		info, err := e.Info()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if info.ModTime().Before(start.Add(-platform.StartSlack)) {
			continue // the last of it is from before that process
		}
		path := filepath.Join(dir, e.Name())
		is, err := isLogOf(path, pid, start)
		if err != nil {
			return "", err
		}
		if is {
			its = append(its, path)
		}
	}
	if len(its) != 1 {
		return "", fmt.Errorf("%d logs could be its", len(its))
	}
	r, err := logRead{}.on(its[0], start, func() bool { return ctx.Err() == nil })
	if err = cmp.Or(err, ctx.Err()); err != nil {
		return "", err
	}
	if r.shows == "" {
		return "", nil
	}
	if _, err := os.Stat(a.stepsFile(r.shows)); err != nil {
		return "", errors.New("the conversation it showed is gone")
	}
	return r.shows, nil
}

// isLogOf reports whether the log at path is that of process pid, begun at start: it
// names that process, and begins with it, as an earlier one can have had the number. A
// log that names none is nobody's: agys begun in the same seconds each write one.
func isLogOf(path string, pid int, start time.Time) (is bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	head, err := readAt(f, 0, versionWithin)
	if err != nil {
		return false, err
	}
	for said := range linesSaying(head, logPID) {
		if n, err := strconv.Atoi(string(bytes.TrimSpace(said.more))); err != nil || n != pid {
			return false, nil
		}
		c, err := clockOf(f, nil, time.Time{}) // by the log alone, as start is what is asked
		if err != nil {
			return false, err
		}
		// Where the time can't be told the number is enough: it was written since the start.
		began := c.read(firstTime(head))
		return began.IsZero() || !began.Before(start.Add(-platform.StartSlack)) && !began.After(start.Add(logsWithin)), nil
	}
	return false, nil
}

// firstTime is the time of the first line of agy's own in b, a log's start.
func firstTime(b []byte) string {
	for line := range bytes.Lines(b) {
		if at := timeOf(line); at != "" {
			return at
		}
	}
	return ""
}
