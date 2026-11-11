package tmux

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// The chief's desk reloads itself only once nobody is typing in it: LastKey
// tells when a terminal showing a run last had a key, and SetNote puts a
// note on the run's status line to say why a reload is waiting.

// noteOption is the session option holding a run's status-line note (see
// statusLine).
const noteOption = "@attn_note"

// activityFormat is list-clients' per-client last activity, in Unix
// seconds; tmux sets it on attach and on each key.
const activityFormat = "#{client_activity}"

// LastKey returns when any terminal showing run id last had a key or
// attached; zero when none shows it. It returns ErrNoServer when no server
// answers and ErrNoSession when the server doesn't host the run.
func (s *Server) LastKey(ctx context.Context, id string) (time.Time, error) {
	if !runIDPattern.MatchString(id) {
		return time.Time{}, fmt.Errorf("run id %q: letters, digits and dashes only", id)
	}
	if !s.alive(ctx) {
		return time.Time{}, noServer(ctx)
	}
	c, err := s.client(ctx)
	if err != nil {
		return time.Time{}, err
	}
	out, err := s.tmux(ctx, c.Path, "list-clients", "-t", sessionTarget(id), "-F", activityFormat)
	if err != nil {
		if _, has, herr := s.hosting(ctx, c.Path, id); herr == nil && !has {
			return time.Time{}, fmt.Errorf("%w: %s", ErrNoSession, id)
		}
		return time.Time{}, fmt.Errorf("look at the terminals showing run %s: %w", id, err)
	}
	var last time.Time
	for line := range strings.FieldsSeq(string(out)) {
		secs, err := strconv.ParseInt(line, 10, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("look at the terminals showing run %s: tmux said %q", id, line)
		}
		if at := time.Unix(secs, 0); at.After(last) {
			last = at
		}
	}
	return last, nil
}

// SetNote shows note on run id's status line in every terminal, in place
// of its usual text; "" clears it. "#" is escaped so it never reads as a
// tmux style. It returns ErrNoServer when no server answers.
func (s *Server) SetNote(ctx context.Context, id, note string) error {
	if !runIDPattern.MatchString(id) {
		return fmt.Errorf("run id %q: letters, digits and dashes only", id)
	}
	if !s.alive(ctx) {
		return noServer(ctx)
	}
	c, err := s.client(ctx)
	if err != nil {
		return err
	}
	args := []string{"set-option", "-u", "-t", paneTarget(id), noteOption}
	if note != "" {
		args = []string{"set-option", "-t", paneTarget(id), noteOption, literal(strings.ReplaceAll(note, "#", "##"))}
	}
	if _, err := s.tmux(ctx, c.Path, args...); err != nil {
		return fmt.Errorf("say on run %s's status line: %w", id, err)
	}
	return nil
}
