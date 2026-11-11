// Package hook carries Claude's hook events from `attn hook` to the node,
// over the daemon's socket or, when that fails, through an append-only
// spool the node reads at its next poll.
package hook

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/samsar/attn/internal/model"
)

// ErrSpoolFull means the spool is at its cap and the event is dropped:
// hooks lose events rather than hold up a session.
var ErrSpoolFull = errors.New("the hook spool is full")

const (
	// maxSpoolBytes caps the spool at roughly ten thousand events, more than
	// a day of sessions with no daemon reading.
	maxSpoolBytes = 4 << 20
	// drainingSuffix marks the spool while the node reads it.
	drainingSuffix = ".draining"
)

// Spool holds hook events, one JSON line each, while the daemon is down
// or slow.
type Spool struct {
	Path string
}

// Append adds e to the spool with a single write to a file opened for
// appending, so concurrent hooks' lines never interleave. A full spool
// returns ErrSpoolFull.
//
// What a permission request wants is dropped: the spool is on disk and a
// command can carry a token. The request still shows, by its tool.
func (s Spool) Append(e model.HookEvent) error {
	e.Wants = ""
	line, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("encode the hook event: %w", err)
	}
	line = append(line, '\n')
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		return fmt.Errorf("create the hook spool: %w", err)
	}
	f, err := os.OpenFile(s.Path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("open the hook spool: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("open the hook spool: %w", err)
	}
	if info.Size()+int64(len(line)) > maxSpoolBytes {
		return ErrSpoolFull
	}
	if _, err := f.Write(line); err != nil {
		return fmt.Errorf("append to the hook spool: %w", err)
	}
	return nil
}

// Drain removes and returns every event, oldest first, with a count of
// unreadable lines. It renames the spool aside first so hooks append to a
// new one meanwhile, and reads one left aside by an unfinished drain
// first.
func (s Spool) Drain() ([]model.HookEvent, int, error) {
	aside := s.Path + drainingSuffix
	events, unreadable, err := drainFile(aside)
	if err != nil {
		return nil, 0, err
	}
	switch err := os.Rename(s.Path, aside); {
	case errors.Is(err, fs.ErrNotExist):
		return events, unreadable, nil
	case err != nil:
		return events, unreadable, fmt.Errorf("set the hook spool aside: %w", err)
	}
	more, bad, err := drainFile(aside)
	if err != nil {
		return events, unreadable, err
	}
	events = append(events, more...)
	slices.SortStableFunc(events, func(a, b model.HookEvent) int { return a.At.Compare(b.At) })
	return events, unreadable + bad, nil
}

// drainFile reads up to maxSpoolBytes of events from path and removes it.
// A missing file holds none.
func drainFile(path string) ([]model.HookEvent, int, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("read the hook spool: %w", err)
	}
	defer f.Close()
	events, unreadable, err := readEvents(io.LimitReader(f, maxSpoolBytes))
	if err != nil {
		return nil, 0, fmt.Errorf("read the hook spool: %w", err)
	}
	if err := os.Remove(path); err != nil {
		return nil, 0, fmt.Errorf("remove the read hook spool: %w", err)
	}
	return events, unreadable, nil
}

// readEvents reads one event per line, counting and skipping lines that
// aren't events.
func readEvents(r io.Reader) ([]model.HookEvent, int, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, 0, err
	}
	var (
		events     []model.HookEvent
		unreadable int
	)
	for line := range bytes.SplitSeq(b, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var e model.HookEvent
		if json.Unmarshal(line, &e) != nil || e.V != model.HookEventVersion || e.Event == "" {
			unreadable++
			continue
		}
		events = append(events, e)
	}
	return events, unreadable, nil
}
