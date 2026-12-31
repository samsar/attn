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

// respawnFormat reads a pane's run id and process id, and replacedFormat its
// own id too.
const (
	respawnFormat  = "#{" + runOption + "} #{pane_pid}"
	replacedFormat = respawnFormat + " #{pane_id}"
)

// Respawn restarts spec's run in its own pane, replacing spec.Replaces,
// which gets a hangup as its terminal closes. The new process waits for the
// old one to exit before it becomes the run (ExecRun), so the two never run
// at once. The session and attached terminals stay. It returns
// ErrNoSession or ErrReplaced, ending nothing, when the pane isn't the
// expected one, and ErrNoServer when no server answers.
//
// A process that quits on ctrl+c (spec.Quits) is left running for the caller
// to end (Interrupt, then HangUp). The new one waits in a pane of its own
// behind it, which the terminals show once the old one's closes. So nothing is
// lost if the caller dies meanwhile: the new process starts once the old one
// has quit, or gives up waiting and leaves the run as it was.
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
	pane, err := s.replaces(ctx, c.Path, spec)
	if err != nil {
		return Host{}, err
	}
	file, err := s.writeLaunch(spec)
	if err != nil {
		return Host{}, fmt.Errorf("write run %s's file: %w", spec.ID, err)
	}
	args := []string{"respawn-pane", "-k", "-t", paneTarget(spec.ID), "--"}
	if spec.Quits {
		// One left waiting by a caller that died goes first, or both would
		// start. With the old pane gone, kill-window fails and nothing starts.
		args = []string{"kill-window", "-a", "-t", pane, ";", "new-window", "-d", "-t", paneTarget(spec.ID), "--"}
	}
	for _, a := range append(slices.Clone(s.opts.Exec), file) {
		args = append(args, literal(a))
	}
	if spec.Quits {
		args = append(args, setQuits(spec.ID)...)
	}
	if spec.Typing {
		args = append(args, noteTyping(spec.ID)...)
	}
	if _, err := s.tmux(ctx, c.Path, args...); err != nil {
		return Host{}, errors.Join(fmt.Errorf("start run %s again in attn's tmux: %w", spec.ID, err), removeFile(file))
	}
	if spec.Typing {
		// What was typed went with the old process. A terminal this misses is taken
		// to have typed something, until its next Enter.
		if t, err := s.typing(ctx, c.Path, spec.ID); err == nil && t.paste != "" && len(t.terminals) > 0 {
			_ = s.restAll(ctx, c.Path, spec.ID, t.terminals, []string{"set-option", "-u", "-t", paneTarget(spec.ID), draftOption})
		}
	}
	return host, nil
}

// replaces returns the pane of run spec.ID that still runs spec.Replaces,
// ErrNoSession if the session isn't the run (it may have ended) and
// ErrReplaced if another process runs there.
func (s *Server) replaces(ctx context.Context, bin string, spec Spec) (string, error) {
	out, err := s.tmux(ctx, bin, "display-message", "-p", "-t", paneTarget(spec.ID), replacedFormat)
	if err != nil {
		return "", fmt.Errorf("look at run %s in attn's tmux: %w", spec.ID, err)
	}
	f := strings.Fields(string(out))
	switch {
	case len(f) != 3 || f[0] != spec.ID:
		return "", fmt.Errorf("%w: %s", ErrNoSession, spec.ID)
	case f[1] != strconv.Itoa(spec.Replaces.PID):
		return "", fmt.Errorf("%w: run %s runs pid %s, not %d", ErrReplaced, spec.ID, f[1], spec.Replaces.PID)
	}
	return f[2], nil
}
