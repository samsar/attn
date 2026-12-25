package tmux

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Ending a run whose program quits on ctrl+c (Spec.Quits), which ends what it
// began as well, where a hangup would leave a command running. The caller
// presses ctrl+c (Interrupt) every QuitEvery until the program is gone, and
// after QuitWithin hangs up: Kill for a run that ends, HangUp for a process
// that a Respawn replaces.

const (
	// QuitEvery and QuitWithin are how often, and for how long, ctrl+c is
	// pressed at a program that quits on it: once may only close a dialog, clear
	// a draft or stop a turn.
	QuitEvery  = 500 * time.Millisecond
	QuitWithin = 5 * time.Second
)

// quitsOption is the session option that marks a run whose program quits on
// ctrl+c. It is kept there so that whoever ends the run knows, whatever has
// become of the daemon that started it.
const quitsOption = "@attn_quits"

// setQuits is the tmux command, after another, that marks run id so.
func setQuits(id string) []string {
	return []string{";", "set-option", "-t", paneTarget(id), quitsOption, "1"}
}

// Ending is what to end a run by: the server that hosts it, the process of its
// pane, a child of that server's, and whether its program quits on ctrl+c.
type Ending struct {
	Host  Host
	PID   int
	Quits bool
}

// Ending is what to end run id by. It returns ErrNoSession for a run that isn't
// hosted and ErrNoServer when no server answers.
func (s *Server) Ending(ctx context.Context, id string) (Ending, error) {
	f, err := s.ofPane(ctx, id, "#{"+runOption+"} #{?"+quitsOption+",1,0} #{pane_pid} "+serverFormat)
	if err != nil {
		return Ending{}, err
	}
	if len(f) < 3 {
		return Ending{}, fmt.Errorf("look at run %s in attn's tmux: it said %q of it", id, f)
	}
	pid, err := strconv.Atoi(f[2])
	if err != nil {
		return Ending{}, fmt.Errorf("look at run %s in attn's tmux: read its process: %w", id, err)
	}
	host, err := hostOf([]byte(strings.Join(f[3:], " ")))
	return Ending{Host: host, PID: pid, Quits: f[1] == "1"}, err
}

// Interrupt presses ctrl+c once at run id. With a pid it does so only while
// the run's pane runs that process (else ErrReplaced), and the pane takes what
// you type as before. With none the run is ending, whatever it runs: from then
// on the pane takes nothing but the next Interrupt, so that no key of yours
// begins again what the last one stopped. It returns ErrNoSession for a run
// that isn't hosted, and ErrNoServer when no server answers.
func (s *Server) Interrupt(ctx context.Context, id string, pid int) error {
	keys := "send-keys -t " + paneTarget(id) + " C-c"
	if pid == 0 {
		// A pane whose input is off takes no keys of tmux's either.
		input := "select-pane -t " + paneTarget(id)
		keys = input + " -e ; " + keys + " ; " + input + " -d"
	}
	return s.toPane(ctx, id, pid, keys)
}

// HangUp closes run id's pane while it runs process pid, which gets a hangup,
// as from a closing terminal; the run goes on in the pane that waits for it
// (Respawn). One that no longer runs it is ErrReplaced.
func (s *Server) HangUp(ctx context.Context, id string, pid int) error {
	return s.toPane(ctx, id, pid, "kill-pane -t "+paneTarget(id))
}

// toPane has the server run command, in tmux's syntax, while run id's pane is
// that run's and runs process pid, or, for 0, any. The server checks and runs
// it at once, so it reaches no other pane or process.
func (s *Server) toPane(ctx context.Context, id string, pid int, command string) error {
	is := "#{==:#{" + runOption + "}," + id + "}"
	if pid != 0 {
		is = "#{&&:" + is + ",#{==:#{pane_pid}," + strconv.Itoa(pid) + "}}"
	}
	f, err := s.ofPane(ctx, id, respawnFormat, ";", "if-shell", "-F", "-t", paneTarget(id), is, command)
	switch {
	case err != nil:
		return err
	case pid != 0 && (len(f) != 2 || f[1] != strconv.Itoa(pid)):
		return fmt.Errorf("%w: run %s no longer runs pid %d", ErrReplaced, id, pid)
	}
	return nil
}

// ofPane is what run id's pane says for format, which begins with the run's own
// id, in fields, read before the commands of then run.
func (s *Server) ofPane(ctx context.Context, id, format string, then ...string) ([]string, error) {
	if !runIDPattern.MatchString(id) {
		return nil, fmt.Errorf("run id %q: letters, digits and dashes only", id)
	}
	if !s.alive(ctx) {
		return nil, noServer(ctx)
	}
	c, err := s.client(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.tmux(ctx, c.Path, append([]string{"display-message", "-p", "-t", paneTarget(id), format}, then...)...)
	if err != nil {
		// A server with no session left says so in words of its own.
		switch _, has, herr := s.hosting(ctx, c.Path, id); {
		case errors.Is(herr, ErrNoServer):
			return nil, herr
		case herr == nil && !has:
			return nil, notHosted(id)
		}
		return nil, fmt.Errorf("reach run %s in attn's tmux: %w", id, err)
	}
	f := strings.Fields(string(out))
	if len(f) == 0 || f[0] != id {
		return nil, notHosted(id)
	}
	return f, nil
}

func notHosted(id string) error { return fmt.Errorf("%w: %s", ErrNoSession, id) }
