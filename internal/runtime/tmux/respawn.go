package tmux

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// ErrReplaced means the run's pane no longer runs the process Respawn was
// to replace; nothing was ended.
var ErrReplaced = errors.New("its pane runs another process")

// respawnFormat reads a pane's run id and process id.
const respawnFormat = "#{" + runOption + "} #{pane_pid}"

// Respawn restarts spec's run in its own pane, replacing spec.Replaces,
// which gets a hangup as its terminal closes. The new process waits for the
// old one to exit before it becomes the run (ExecRun), so the two never run
// at once. The session and attached terminals stay. It returns
// ErrNoSession or ErrReplaced, ending nothing, when the pane isn't the
// expected one, and ErrNoServer when no server answers.
func (s *Server) Respawn(ctx context.Context, spec Spec) (Host, error) {
	if err := spec.check(); err != nil {
		return Host{}, err
	}
	if spec.Replaces.PID <= 0 {
		return Host{}, fmt.Errorf("start run %s again: it names no process to replace", spec.ID)
	}
	if len(s.opts.Exec) == 0 || !filepath.IsAbs(s.opts.Exec[0]) {
		return Host{}, fmt.Errorf("start run %s again: attn's tmux has no command to start runs with", spec.ID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.alive(ctx) {
		return Host{}, noServer(ctx)
	}
	c, err := s.client(ctx)
	if err != nil {
		return Host{}, err
	}
	host, has, err := s.hosting(ctx, c.Path, spec.ID)
	switch {
	case err != nil:
		return Host{}, err
	case !has:
		return Host{}, fmt.Errorf("%w: %s", ErrNoSession, spec.ID)
	}
	if err := s.replaces(ctx, c.Path, spec); err != nil {
		return Host{}, err
	}
	file, err := s.writeLaunch(spec)
	if err != nil {
		return Host{}, fmt.Errorf("write run %s's file: %w", spec.ID, err)
	}
	args := []string{"respawn-pane", "-k", "-t", paneTarget(spec.ID), "--"}
	for _, a := range append(slices.Clone(s.opts.Exec), file) {
		args = append(args, literal(a))
	}
	if _, err := s.tmux(ctx, c.Path, args...); err != nil {
		return Host{}, errors.Join(fmt.Errorf("start run %s again in attn's tmux: %w", spec.ID, err), removeFile(file))
	}
	return host, nil
}

// replaces checks that run spec.ID's pane still runs spec.Replaces,
// returning ErrNoSession if the session isn't the run (it may have ended)
// and ErrReplaced if another process runs there.
func (s *Server) replaces(ctx context.Context, bin string, spec Spec) error {
	out, err := s.tmux(ctx, bin, "display-message", "-p", "-t", paneTarget(spec.ID), respawnFormat)
	if err != nil {
		return fmt.Errorf("look at run %s in attn's tmux: %w", spec.ID, err)
	}
	f := strings.Fields(string(out))
	switch {
	case len(f) != 2 || f[0] != spec.ID:
		return fmt.Errorf("%w: %s", ErrNoSession, spec.ID)
	case f[1] != strconv.Itoa(spec.Replaces.PID):
		return fmt.Errorf("%w: run %s runs pid %s, not %d", ErrReplaced, spec.ID, f[1], spec.Replaces.PID)
	}
	return nil
}
