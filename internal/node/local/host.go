package local

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/looks"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// startPace is how often Start checks again for the run it started.
const startPace = 250 * time.Millisecond

const (
	// listTimeout bounds each tmux listing at an observation. tmux answers
	// in milliseconds, so a slower one is stuck; every read of agent state
	// waits on the observation, which mustn't wait out tmux's own 5 s.
	// The runs and terminals listings each get their own timeout.
	listTimeout = time.Second
	// stuckPause is how long attn's tmux goes unlisted after a listing
	// times out, so a stuck server slows one observation, not every poll.
	stuckPause = 10 * time.Second
)

// Runtime hosts the runs the node starts: attn's own tmux server
// (internal/runtime/tmux), or a test's fake.
type Runtime interface {
	Create(ctx context.Context, spec tmux.Spec) (tmux.Host, error)
	Has(ctx context.Context, id string) (tmux.Host, bool, error)
	List(ctx context.Context) (tmux.Listing, error)
	Clients(ctx context.Context) ([]tmux.Viewer, error)
	Send(ctx context.Context, id, text string) error
	SendGuarded(ctx context.Context, id, text string, look func(ctx context.Context, pasted bool) error) error
	Took(ctx context.Context, id string) error
	Respawn(ctx context.Context, spec tmux.Spec) (tmux.Host, error)
	Kill(ctx context.Context, id string) error
	Ending(ctx context.Context, id string) (tmux.Ending, error)
	Interrupt(ctx context.Context, id string, pid int) error
	HangUp(ctx context.Context, id string, pid int) error
	EndIdle(ctx context.Context) (bool, error)
	SetHints(ctx context.Context, hints map[string]string) error
	SetStatusLines(ctx context.Context, setting model.StatusLine, view model.View) error
	LastKey(ctx context.Context, id string) (time.Time, error)
	SetNote(ctx context.Context, id, note string) error
	AtRest(ctx context.Context, id string, rest tmux.Rest) error
	SendAtRest(ctx context.Context, id, text string, rest tmux.Rest) error
	Empty(ctx context.Context, id string, prompted, since time.Time) (bool, error)
	Answered(ctx context.Context, id string, since time.Time) error
}

// Start launches spec's harness in the runtime and waits for its process
// to show in an observation, which happens once the harness has
// registered the session. A harness that begins conversations under an id
// of its own shape (harness.Begins) is given one where spec names none,
// and one whose runs need something running first (harness.Readies) gets
// it ready once its command is known, all within readyIn.
func (n *Node) Start(ctx context.Context, spec node.RunSpec) (node.Started, error) {
	if n.runtime == nil {
		return node.Started{}, fmt.Errorf("%w: this node has no runtime", node.ErrCantStart)
	}
	began := time.Now()
	readying, done := readyIn(ctx)
	spec, run, says, err := n.ready(readying, spec)
	late := err != nil && readying.Err() != nil && ctx.Err() == nil
	done()
	if err != nil && (run.ID != "" || late) {
		// Asked for again under its id, as after a stream that dropped, it runs already, and can
		// itself be what has its conversation: nothing more is started.
		if host, hosted, herr := n.runtime.Has(ctx, spec.ID); herr == nil && hosted {
			n.log.Info("a run asked for again is there already", "run", spec.ID, "harness", spec.Harness)
			started, err := n.awaitRun(ctx, spec.ID, host, "", n.nameOf(spec.Harness))
			if err == nil {
				started.Says = says
			}
			return started, err
		}
	}
	switch {
	case late:
		took := time.Since(began).Round(time.Second)
		n.log.Warn("a run didn't start: its harness took too long to get ready", "run", spec.ID, "harness", spec.Harness, "took", took)
		return node.Started{}, fmt.Errorf("%w: %s wasn't ready to start after %s: try again in a moment", node.ErrCantStart, n.nameOf(spec.Harness), took)
	case err != nil:
		n.log.Debug("a run didn't start: its harness wasn't ready", "run", spec.ID, "harness", spec.Harness)
		return node.Started{}, err
	}
	host, err := n.runtime.Create(ctx, run)
	switch {
	case errors.Is(err, tmux.ErrNotInstalled), errors.Is(err, tmux.ErrTooOld), errors.Is(err, procutil.ErrNoScope):
		return node.Started{}, fmt.Errorf("%w: %w", node.ErrCantStart, err)
	case err != nil:
		return node.Started{}, err
	}
	n.log.Info("started a run in attn's tmux", "run", spec.ID, "harness", spec.Harness, "resume", spec.Resume != "", "afresh", spec.Begin != "")
	started, err := n.awaitRun(ctx, spec.ID, host, "", n.nameOf(spec.Harness))
	if err == nil {
		started.Says = says
	}
	return started, err
}

// readyIn is ctx with three quarters of the time it has left, for a run to be
// got ready in, so that one that takes too long is refused, and the caller
// hears it, before anything starts in the runtime; ctx itself with no
// deadline.
func readyIn(ctx context.Context) (context.Context, context.CancelFunc) {
	by, ok := ctx.Deadline()
	if !ok {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, time.Until(by)*3/4)
}

// ready gets spec's run ready to start in the runtime: what it starts as, and what its
// agent's card says of it (harness.Command.Says), both also where its harness then says it
// can't start now (harness.Readies).
func (n *Node) ready(ctx context.Context, spec node.RunSpec) (_ node.RunSpec, _ tmux.Spec, says string, _ error) {
	placed, err := n.inPlace(ctx, spec)
	if err != nil {
		return spec, tmux.Spec{}, "", err
	}
	spec = placed
	if b, ok := part[harness.Begins](n, spec.Harness); ok && spec.Resume == "" && spec.Begin == "" {
		spec.Begin = b.NewSession()
	}
	if err := n.putHooks(ctx, spec); err != nil {
		return spec, tmux.Spec{}, "", err
	}
	run, says, err := n.runSpec(spec)
	if err != nil {
		return spec, tmux.Spec{}, "", err
	}
	return spec, run, says, n.readies(ctx, spec)
}

// runSpec builds the runtime spec from the command spec's harness launches, and
// returns what that says for the agent's card.
func (n *Node) runSpec(spec node.RunSpec) (_ tmux.Spec, says string, _ error) {
	h, err := n.harnessOf(spec.Harness)
	if err != nil {
		return tmux.Spec{}, "", fmt.Errorf("%w: %w", node.ErrCantStart, err)
	}
	cmd, err := h.Launch(spec)
	if err != nil {
		return tmux.Spec{}, "", err
	}
	_, quits := h.(harness.Quits)
	return tmux.Spec{ID: spec.ID, Harness: spec.Harness, Dir: spec.Dir, Argv: cmd.Argv, Env: n.completed(spec.Harness, cmd.Env), Quits: quits, Typing: spec.Typing, Note: spec.Note}, cmd.Says, nil
}

// Restart replaces the process spec.Replace names with a new one in the
// same run (tmux.Server.Respawn), so a terminal showing the run keeps
// showing it, and waits for the new process to show. One that quits on ctrl+c
// (harness.Quits) is had to quit first, as Stop has a run. A run the runtime
// doesn't host, or whose process is another, is node.ErrNoRun and ends
// nothing, as does one its harness says can't start now (harness.Replaces).
func (n *Node) Restart(ctx context.Context, spec node.RestartSpec) (node.Started, error) {
	restart, err := n.ReadyRestart(ctx, spec)
	if err != nil {
		return node.Started{}, err
	}
	return restart(ctx)
}

// ReadyRestart has the harness launch spec, which can read a file for it, and say
// whether it can start now.
func (n *Node) ReadyRestart(ctx context.Context, spec node.RestartSpec) (func(context.Context) (node.Started, error), error) {
	if n.runtime == nil {
		return nil, fmt.Errorf("%w: this node has no runtime", node.ErrCantStart)
	}
	pid, start, ok := node.ParseProcessKey(spec.Replace)
	if !ok {
		return nil, fmt.Errorf("%w: %q names no process", node.ErrNoRun, spec.Replace)
	}
	var err error
	if spec.RunSpec, err = n.inPlace(ctx, spec.RunSpec); err != nil {
		return nil, err
	}
	run, says, err := n.runSpec(spec.RunSpec)
	if err != nil {
		return nil, err
	}
	if err := n.readyToReplace(ctx, spec.RunSpec, pid); err != nil {
		return nil, err
	}
	run.Replaces = tmux.Process{PID: pid, Start: start}
	return func(ctx context.Context) (node.Started, error) { return n.replace(ctx, spec, run, says) }, nil
}

// readyToReplace has spec's harness say whether spec can go on in a new process
// once pid has ended, in its own look for that where it has one
// (harness.Replaces), else as before any start (harness.Readies).
func (n *Node) readyToReplace(ctx context.Context, spec node.RunSpec, pid int) error {
	if r, ok := part[harness.Replaces](n, spec.Harness); ok {
		return r.Replace(ctx, spec, pid)
	}
	return n.readies(ctx, spec)
}

// readies has spec's harness ready what its runs need (harness.Readies).
func (n *Node) readies(ctx context.Context, spec node.RunSpec) error {
	r, ok := part[harness.Readies](n, spec.Harness)
	if !ok {
		return nil
	}
	spec.Env = n.completed(spec.Harness, spec.Env)
	if err := r.Ready(ctx, spec); err != nil {
		return err
	}
	n.log.Debug("its harness is ready", "run", spec.ID, "harness", spec.Harness)
	return nil
}

// replace is Restart once it is ready: run replaces the process it names.
func (n *Node) replace(ctx context.Context, spec node.RestartSpec, run tmux.Spec, says string) (node.Started, error) {
	pid, start := run.Replaces.PID, run.Replaces.Start
	if !run.Quits { // one that does is told of as it is hung up
		n.tellEnds(ctx, spec.ID, pid)
	}
	host, err := n.runtime.Respawn(ctx, run)
	switch {
	case errors.Is(err, tmux.ErrNotInstalled), errors.Is(err, tmux.ErrTooOld):
		return node.Started{}, fmt.Errorf("%w: %w", node.ErrCantStart, err)
	case errors.Is(err, tmux.ErrNoSession), errors.Is(err, tmux.ErrReplaced):
		return node.Started{}, fmt.Errorf("%w: %w", node.ErrNoRun, err)
	case err != nil:
		return node.Started{}, err
	}
	if run.Quits {
		err := n.quit(ctx, quitting{run: spec.ID, host: host, program: tree{pid: pid, start: start}}, pid, func() error {
			err := n.runtime.HangUp(ctx, spec.ID, pid)
			if errors.Is(err, context.DeadlineExceeded) {
				err = fmt.Errorf("%w: %w", node.ErrMaybeHungUp, err)
			}
			return err
		})
		switch {
		case errors.Is(err, errTmuxWent):
			// The new process went with it: the run is lost, as the next look at it says.
			return node.Started{ID: spec.ID, Server: serverName(host)}, nil
		case errors.Is(err, node.ErrMaybeHungUp), err != nil && ctx.Err() == nil:
			return node.Started{}, err
		}
		// Cut short, the new process begins all the same if the old one quits.
	}
	n.log.Info("started a run again in its own pane in attn's tmux", "run", spec.ID, "replaced", pid, "afresh", spec.Begin != "")
	started, err := n.awaitRun(ctx, spec.ID, host, spec.Replace, n.nameOf(spec.Harness))
	if errors.Is(err, node.ErrExited) {
		// The new process gave up waiting for the old one to exit
		// (tmux.ExecRun), or its harness exited at start.
		if n.same(pid, start) == nil {
			return started, fmt.Errorf("%w: pid %d", node.ErrNotExited, pid)
		}
	}
	if err == nil {
		started.Says = says
	}
	return started, err
}

// Send gives reply to a hosted run: on its harness's queue where it keeps one
// (enqueue), else typed at its prompt (tmux.Server.Send), between two looks where
// the harness needs them (sendGuarded), mapping the runtime's refusals to the node
// contract's errors. A run the last observation didn't see is refused where it
// could be of a harness with a queue or one that needs looks: typed there, the
// text could answer a dialog.
func (n *Node) Send(ctx context.Context, run string, reply node.Reply) error {
	if n.runtime == nil {
		return fmt.Errorf("%w: this node has no runtime", node.ErrNoRun)
	}
	if r, ok := n.runOf(run); ok {
		if h, ok := part[harness.Queues](n, r.Harness); ok {
			return n.enqueue(ctx, h, r, reply)
		}
		if h, ok := part[harness.Guards](n, r.Harness); ok {
			return sendError(n.sendGuarded(ctx, h, r, reply.Text))
		}
	} else if n.answersDialogs() {
		return fmt.Errorf("%w: attn didn't see %s at its last look", node.ErrNoRun, run)
	}
	return sendError(n.runtime.Send(ctx, run, reply.Text))
}

// sendError is err, the runtime's, as the node contract has it.
func sendError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, tmux.ErrNoEnter): // whatever else it wraps
		return fmt.Errorf("%w: %w", node.ErrNoEnter, err)
	case errors.Is(err, tmux.ErrNoServer), errors.Is(err, tmux.ErrNoSession):
		return fmt.Errorf("%w: %w", node.ErrNoRun, err)
	case errors.Is(err, tmux.ErrAttached):
		return fmt.Errorf("%w: %w", node.ErrAttached, err)
	case errors.Is(err, tmux.ErrTyped):
		return fmt.Errorf("%w: %w", node.ErrTyped, err)
	case errors.Is(err, tmux.ErrLeft):
		return fmt.Errorf("%w: %w", node.ErrLeft, err)
	case errors.Is(err, tmux.ErrNotReady):
		return fmt.Errorf("%w: %w", node.ErrNotReady, err)
	case errors.Is(err, tmux.ErrMaybeTyped):
		return fmt.Errorf("%w: %w", node.ErrMaybeTyped, err)
	}
	return err
}

// answersDialogs reports whether a reply typed at a run whose harness isn't known
// could answer a dialog there: a harness of the node's keeps a queue, or needs looks.
func (n *Node) answersDialogs() bool {
	return slices.ContainsFunc(n.watches, func(w *watch) bool {
		_, queues := w.h.(harness.Queues)
		_, guards := w.h.(harness.Guards)
		return queues || guards
	})
}

// Stop ends a hosted run: with a hangup (tmux.Server.Kill), or, where its
// harness quits on ctrl+c, by having it quit first, which goes on after Stop
// returns (quit.go).
func (n *Node) Stop(ctx context.Context, run string) error {
	if n.runtime == nil || n.quits.has(run) {
		return nil
	}
	e, err := n.runtime.Ending(ctx, run)
	switch {
	case errors.Is(err, tmux.ErrNoSession):
		return nil
	case err != nil:
		return err
	case !e.Quits:
		n.tellEnds(ctx, run, e.PID)
		return n.runtime.Kill(ctx, run)
	}
	program, err := n.programOf(e)
	n.quits.begin(quitting{run: run, host: e.Host, program: program, unknown: err})
	return nil
}

// tellWithin is how long the harnesses have to take in that a run ends, and maxTells how
// many of those calls may be out at once.
const (
	tellWithin = 250 * time.Millisecond
	maxTells   = 4
)

// tells are the harnesses being told that attn ends something (tellEnds).
type tells struct{ *looks.Looks }

func newTells(log *slog.Logger) *tells { return &tells{looks.New(log, tellWithin, maxTells)} }

// tellEnds tells each harness that wants to know (harness.HearsEnds) that attn ends pids,
// processes of run. They end whatever comes of it: a harness that hangs costs them
// tellWithin, and one that panics nothing.
func (n *Node) tellEnds(ctx context.Context, run string, pids ...int) {
	ctx, cancel := context.WithTimeout(ctx, tellWithin)
	defer cancel()
	for _, w := range n.watches {
		h, ok := w.h.(harness.HearsEnds)
		if !ok {
			continue
		}
		if _, err := looks.Do(ctx, n.tells.Looks, w.h.ID()+" "+run, func() (struct{}, error) { h.Ends(pids...); return struct{}{}, nil }); err != nil {
			n.log.Warn("couldn't tell a harness that attn ends a run of its", "harness", w.h.ID(), "run", run, "err", err)
		}
	}
}

// Hint sets each run's hint, by run id (tmux.Server.SetHints). With no server there is no run to tell.
func (n *Node) Hint(ctx context.Context, hints map[string]string) error {
	if n.runtime == nil {
		return nil
	}
	if err := n.runtime.SetHints(ctx, hints); err != nil && !errors.Is(err, tmux.ErrNoServer) {
		return err
	}
	return nil
}

// StatusLines sets the status line of every terminal showing a hosted run
// (tmux.Server.SetStatusLines). With no server there is no terminal to tell.
func (n *Node) StatusLines(ctx context.Context, setting model.StatusLine, view model.View) error {
	if n.runtime == nil {
		return nil
	}
	if err := n.runtime.SetStatusLines(ctx, setting, view); err != nil && !errors.Is(err, tmux.ErrNoServer) {
		return err
	}
	return nil
}

// Hosting reports the runtime's server and its runs.
func (n *Node) Hosting(ctx context.Context) (node.Hosting, error) {
	if n.runtime == nil {
		return node.Hosting{}, fmt.Errorf("%w: this node has no runtime", node.ErrCantStart)
	}
	l, err := n.runtime.List(ctx)
	switch {
	case errors.Is(err, tmux.ErrNoServer):
		return node.Hosting{}, nil
	case err != nil:
		return node.Hosting{}, err
	}
	h := node.Hosting{Server: serverName(l.Host)}
	for _, s := range l.Sessions {
		h.Runs = append(h.Runs, s.ID)
	}
	return h, nil
}

// serverName names a server as pid@start (Unix seconds); the start time
// keeps a later process reusing the pid from sharing the name.
func serverName(server tmux.Host) string {
	return strconv.Itoa(server.PID) + "@" + strconv.FormatInt(server.Started.Unix(), 10)
}

// ServerGone reports whether the server serverName named no longer runs:
// no process has its pid, that process is dead, though its parent hasn't
// collected it, or it began after the server's noted start, so the pid was
// reused. tmux notes its start after its process begins, so its own process
// never looks later; a pid reused within the same second counts as the server,
// which only delays judging its runs.
func (n *Node) ServerGone(server string) (bool, error) {
	pid, started, ok := parseServerName(server)
	if !ok {
		return true, nil
	}
	p, err := n.procs.Info(pid)
	switch {
	case errors.Is(err, platform.ErrNoProcess):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("look for attn's tmux server %s: %w", server, err)
	}
	return p.Dead || p.Start.Unix() > started, nil
}

// parseServerName parses a name serverName made.
func parseServerName(name string) (pid int, started int64, ok bool) {
	p, s, found := strings.Cut(name, "@")
	pid, perr := strconv.Atoi(p)
	started, serr := strconv.ParseInt(s, 10, 64)
	return pid, started, found && perr == nil && serr == nil && pid > 0
}

var (
	_ node.Carrier   = (*Node)(nil)
	_ node.Looker    = (*Node)(nil)
	_ node.Readier   = (*Node)(nil)
	_ node.Terminals = (*Node)(nil)
)

// LastKey is when a terminal showing a hosted run last had a key
// (tmux.Server.LastKey), or zero when none shows it or no server runs.
func (n *Node) LastKey(ctx context.Context, run string) (time.Time, error) {
	if n.runtime == nil {
		return time.Time{}, nil
	}
	at, err := n.runtime.LastKey(ctx, run)
	if errors.Is(err, tmux.ErrNoServer) || errors.Is(err, tmux.ErrNoSession) {
		return time.Time{}, nil
	}
	return at, err
}

// Note sets the note on run's status line (tmux.Server.SetNote). With no
// server there is no run to tell.
func (n *Node) Note(ctx context.Context, run, note string) error {
	if n.runtime == nil {
		return nil
	}
	if err := n.runtime.SetNote(ctx, run, note); err != nil && !errors.Is(err, tmux.ErrNoServer) {
		return err
	}
	return nil
}

// AtRest says why what attn types at run's prompt could go with words of yours
// (tmux.Server.AtRest).
func (n *Node) AtRest(ctx context.Context, run string, rest node.Rest) error {
	if n.runtime == nil {
		return fmt.Errorf("%w: this node has no runtime", node.ErrNoRun)
	}
	return sendError(n.runtime.AtRest(ctx, run, tmux.Rest(rest)))
}

// SendAtRest types text at run's prompt while it is at rest
// (tmux.Server.SendAtRest).
func (n *Node) SendAtRest(ctx context.Context, run, text string, rest node.Rest) error {
	if n.runtime == nil {
		return fmt.Errorf("%w: this node has no runtime", node.ErrNoRun)
	}
	return sendError(n.runtime.SendAtRest(ctx, run, text, tmux.Rest(rest)))
}

// Empty reports whether surely nothing is typed at run's prompt
// (tmux.Server.Empty).
func (n *Node) Empty(ctx context.Context, run string, prompted, since time.Time) (bool, error) {
	if n.runtime == nil {
		return false, nil
	}
	empty, err := n.runtime.Empty(ctx, run, prompted, since)
	return empty, sendError(err)
}

// Answered takes in that what run asked was answered by since
// (tmux.Server.Answered).
func (n *Node) Answered(ctx context.Context, run string, since time.Time) error {
	if n.runtime == nil {
		return nil
	}
	return sendError(n.runtime.Answered(ctx, run, since))
}

// EndIdle ends the runtime's server when it hosts nothing, and reports
// whether it did.
func (n *Node) EndIdle(ctx context.Context) (bool, error) {
	if n.runtime == nil {
		return false, nil
	}
	// Noted first: a run that has just quit may be told of its server's end at once
	// (tmuxWent).
	if l, err := n.runtime.List(ctx); err == nil {
		n.emptied.Store(serverName(l.Host))
	}
	ended, err := n.runtime.EndIdle(ctx)
	if !ended {
		n.emptied.Store("")
		return false, err
	}
	n.log.Info("ended attn's tmux server: it hosts nothing")
	return true, err
}

// awaitRun waits until ctx ends for run id's process to show in an
// observation, ignoring replaced, the process it was started in place of,
// which may still show as it exits. Only server itself saying it no
// longer hosts the run counts as an exit: an error, no answer, or another
// server since started on the socket says nothing, and waiting goes on.
func (n *Node) awaitRun(ctx context.Context, id string, server tmux.Host, replaced, name string) (node.Started, error) {
	started := node.Started{ID: id, Server: serverName(server)}
	pace := time.NewTicker(startPace)
	defer pace.Stop()
	for {
		// Refresh fails only as ctx ends: the run hasn't shown by then.
		if n.Refresh(ctx) != nil {
			return started, nil
		}
		if key := n.hostedRun(id, replaced); key != "" {
			started.Key = key
			return started, nil
		}
		on, has, err := n.runtime.Has(ctx, id)
		switch {
		case ctx.Err() != nil:
			return started, nil
		case err == nil && !has && serverName(on) == started.Server:
			return node.Started{}, fmt.Errorf("%w: run %s ended before %s showed it", node.ErrExited, id, name)
		}
		select {
		case <-ctx.Done():
			return started, nil
		case <-pace.C:
		}
	}
}

// runOf is the run the last observation saw as run id.
func (n *Node) runOf(id string) (node.Run, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	runs := n.runs()
	i := slices.IndexFunc(runs, func(r node.Run) bool { return r.RunID == id })
	if i < 0 {
		return node.Run{}, false
	}
	return runs[i], true
}

// hostedRun is the key of the run the last observation saw as run id, in
// another process than but, or "".
func (n *Node) hostedRun(id, but string) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, r := range n.runs() {
		if r.RunID == id && cmp.Or(r.Process(), r.Key) != but {
			return r.Key
		}
	}
	return ""
}

// host sets the run id and attached terminal of each run whose process is
// a pane of attn's tmux, and of each background job's pane (the session
// that parked it). A job's own process is never hosted: it runs on
// Claude's own pty. A process never moves between panes, so each is
// placed once; the runtime is listed while one is unplaced, and at each
// observation while a hosted run lives, for its terminals. A failed
// listing places nothing and keeps the last terminals seen. Only the
// observation loop calls it. The log names runs by run id and pid only.
func (n *Node) host(ctx context.Context, runs []node.Run) {
	live := make(map[string]bool, len(runs))
	unplaced, hosting := false, false
	for _, r := range runs {
		for _, p := range hostings(r) {
			live[p.key] = true
			id, placed := n.hosted[p.key]
			unplaced = unplaced || (!placed && p.hostable)
			hosting = hosting || id != ""
		}
	}
	for key, id := range n.hosted {
		if live[key] {
			continue
		}
		if id != "" {
			n.log.Info("a run attn hosts ended", "run", id)
		}
		delete(n.hosted, key)
	}
	if (unplaced || hosting) && n.runtime != nil && !time.Now().Before(n.listAfter) {
		n.place(ctx, runs, unplaced)
	}
	for i := range runs {
		id := n.hosted[runs[i].Key]
		runs[i].RunID = id
		runs[i].AttachedIn, runs[i].Attached = n.shown[id]
		if pane := &runs[i].Pane; pane.Key != "" {
			pane.RunID = n.hosted[pane.Key]
			pane.AttachedIn, pane.Attached = n.shown[pane.RunID]
			// A run with no process of its own (a session of OpenCode's
			// server) is the hosted run its pane shows on screen.
			if runs[i].PID == 0 && pane.Screen {
				runs[i].RunID, runs[i].AttachedIn, runs[i].Attached = pane.RunID, pane.AttachedIn, pane.Attached
			}
		}
	}
}

// hosting is a process host places: a run's own, or its pane's.
// hostable says whether it may be a run of attn's tmux.
type hosting struct {
	key      string
	pid      int
	hostable bool
}

// hostings is r's own process, where it has one, and its pane's.
func hostings(r node.Run) []hosting {
	var h []hosting
	if r.PID != 0 {
		h = append(h, hosting{key: r.Key, pid: r.PID, hostable: hostable(r)})
	}
	if r.Pane.Key != "" {
		h = append(h, hosting{key: r.Pane.Key, pid: r.Pane.PID, hostable: r.Terminal == model.TerminalTmux})
	}
	return h
}

// listerWithClients is implemented by *tmux.Server so place() fetches sessions
// and attached clients in a single tmux subprocess instead of two.
type listerWithClients interface {
	ListWithClients(context.Context) (tmux.Listing, []tmux.Viewer, error)
}

// place lists the runtime, places every unplaced run in tmux, and records
// where terminals show sessions. If only the terminals listing fails, runs
// are still placed, shown in no known place. unplaced says a run waits to
// be placed, which picks the warning a failed runs listing logs.
func (n *Node) place(ctx context.Context, runs []node.Run, unplaced bool) {
	listing, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	var (
		l        tmux.Listing
		viewers  []tmux.Viewer
		gotViews bool
		err      error
	)
	if lc, ok := n.runtime.(listerWithClients); ok {
		l, viewers, err = lc.ListWithClients(listing)
		gotViews = err == nil
	} else {
		l, err = n.runtime.List(listing)
	}
	switch {
	case errors.Is(err, tmux.ErrNoServer):
	case err != nil:
		cost := "the agents it hosts keep the terminals last seen on them until it can"
		if unplaced {
			cost = "the agents it hosts show as agents in tmux until it can"
		}
		n.listFailed(ctx, err, cost)
		return
	case l.Client.Gone != "" && l.Client.Gone != n.goneTmux:
		n.goneTmux = l.Client.Gone
		n.log.Warn("the tmux that started attn's tmux server can't be used; its clients run the one installed now",
			"recorded", l.Client.Gone, "tmux", l.Client.Path)
	}
	if l.PID != 0 && l.PID != n.tmuxPID {
		n.tmuxPID = l.PID
		n.log.Info("attn's tmux server", "pid", l.PID, "tmux", l.Version, "runs", len(l.Sessions))
	}
	panes := make(map[int]string, len(l.Sessions))
	for _, s := range l.Sessions {
		panes[s.PID] = s.ID
	}
	unsure := n.launched(panes, runs)
	if unsure != nil {
		n.log.Debug("can't tell yet which runs the panes of attn's tmux launched", "err", unsure)
	}
	for _, r := range runs {
		for _, p := range hostings(r) {
			id := panes[p.pid]
			if _, placed := n.hosted[p.key]; placed || !p.hostable || id == "" && unsure != nil {
				continue
			}
			n.hosted[p.key] = id
			if id != "" {
				n.log.Info("found a run attn hosts", "run", id, "pid", p.pid)
				for _, in := range runs { // launched in it, and placed while the node didn't look at r's harness
					if in.Harness != r.Harness && n.hosted[in.Key] == id {
						n.hosted[in.Key] = ""
					}
				}
			}
		}
	}
	if gotViews {
		n.shown = shownFrom(l.Sessions, viewers)
	} else {
		n.shown, err = n.shownIn(ctx, l.Sessions)
		if err != nil {
			n.listFailed(ctx, err, "the agents a terminal shows say so, not where, until it can")
			return
		}
	}
	if n.listErr != "" {
		n.listErr = ""
		n.log.Info("can list attn's tmux again")
	}
}

// launched adds to panes, the run id of each pane by its process, each of runs
// that a pane's process launched rather than became, itself or through others,
// as an npm install of Codex does: its codex is a script that runs the real one.
// A pane whose process is a run, or shows one, has no other, and what a run
// launched isn't its pane's. An error leaves panes as they were.
func (n *Node) launched(panes map[int]string, runs []node.Run) error {
	free, waiting, running := maps.Clone(panes), map[int]bool{}, map[int]bool{}
	for _, r := range runs {
		running[r.PID], running[r.Pane.PID] = true, true
		delete(free, r.PID)
		delete(free, r.Pane.PID)
		if _, placed := n.hosted[r.Key]; !placed && r.PID != 0 && hostable(r) && panes[r.PID] == "" {
			waiting[r.PID] = true
		}
	}
	if len(waiting) == 0 || len(free) == 0 {
		return nil
	}
	all, err := n.procs.List()
	if err != nil {
		return fmt.Errorf("list the processes: %w", err)
	}
	parents := make(map[int]int, len(all))
	for _, p := range all {
		parents[p.PID] = p.PPID
	}
	for pid := range waiting {
		by := parents[pid]
		// Bounded, as a pid used again while they were listed could make a loop.
		for range all {
			if by <= 1 || panes[by] != "" || running[by] {
				break
			}
			by = parents[by]
		}
		if id := free[by]; id != "" {
			panes[pid] = id
		}
	}
	return nil
}

// shownIn maps each attached session's run id to where it shows: a
// board's tab, a board's split, or any other terminal (a tab). If the
// clients can't be listed, each maps to "" and the error is returned.
func (n *Node) shownIn(ctx context.Context, sessions []tmux.Session) (map[string]model.Place, error) {
	shown := map[string]model.Place{}
	for _, s := range sessions {
		if s.Attached {
			shown[s.ID] = model.PlaceTab
		}
	}
	if len(shown) == 0 {
		return shown, nil
	}
	listing, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	viewers, err := n.runtime.Clients(listing)
	switch {
	case errors.Is(err, tmux.ErrNoServer):
		return map[string]model.Place{}, nil // it ended since, with every run
	case err != nil:
		for id := range shown {
			shown[id] = ""
		}
		return shown, err
	}
	return shownFrom(sessions, viewers), nil
}

func shownFrom(sessions []tmux.Session, viewers []tmux.Viewer) map[string]model.Place {
	shown := map[string]model.Place{}
	for _, s := range sessions {
		if s.Attached {
			shown[s.ID] = model.PlaceTab
		}
	}
	for _, v := range viewers {
		if _, ok := shown[v.Run]; !ok {
			continue
		}
		if p := v.Place(); p != model.PlaceTab {
			shown[v.Run] = p
		}
	}
	return shown
}

// listFailed handles a failed runtime listing: a timeout while ctx lasts
// pauses listing for stuckPause. Each distinct error is logged once, with
// what it costs until a listing answers.
func (n *Node) listFailed(ctx context.Context, err error, cost string) {
	stuck := errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil
	if stuck {
		n.listAfter = time.Now().Add(stuckPause)
	}
	msg := err.Error()
	if msg == n.listErr {
		return
	}
	n.listErr = msg
	args := []any{"err", err}
	if stuck {
		args = append(args, "pause", stuckPause.String())
	}
	n.log.Warn("can't list attn's tmux; "+cost, args...)
}

// hostable reports whether r can be a hosted run: an interactive session
// in tmux. A background job runs on Claude's own pty, wherever its
// session is.
func hostable(r node.Run) bool {
	return r.Kind == model.KindInteractive && r.Terminal == model.TerminalTmux
}
