package local

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// Moving a session you started into attn's tmux. The node reads each
// unhosted interactive run's arguments when it first sees it (readArgs), since
// an ended process can't be read; ends a run by signalling its verified
// process; and reports which environment variables a resume here would
// lack. The resume itself is an ordinary Start.

// endPace is how often End checks whether the process has exited.
const endPace = 100 * time.Millisecond

// perShell are variables a shell, or macOS launching the terminal app,
// sets per process, so any process started elsewhere differs in them.
// Leaving them behind doesn't matter, so LeftBehind skips them, as it does
// those a tmux pane sets itself (tmux.PaneKeeps).
var perShell = map[string]bool{
	"TERMINFO": true, "OLDPWD": true, "SHLVL": true, "_": true,
	"__CFBundleIdentifier": true, "__CF_USER_TEXT_ENCODING": true, "XPC_SERVICE_NAME": true, "XPC_FLAGS": true,
	"LaunchInstanceID": true, "SECURITYSESSIONID": true, "COMMAND_MODE": true,
}

// runArgs is the part of a run's process arguments that a resume carries,
// whether the node could read them, and why they keep the run from being moved.
type runArgs struct {
	args     []string
	read     bool
	again    bool // to be read at the next look, as errNoArgs may pass
	cantMove string
}

// startedAs is the key of the process whose arguments and environment r goes by: its
// own, or, for a session that a move opens beside the client showing it
// (model.HarnessFacts' MovesBeside), that client's.
func startedAs(r node.Run) string {
	if r.PID == 0 && r.Pane.Key != "" && model.HarnessFactsOf(r.Harness).MovesBeside {
		return r.Pane.Key
	}
	return r.Key
}

// readArgs sets each unhosted interactive run's carried arguments, read
// when its process is first seen, and again only while they read as empty, then kept; a
// prompt among them is left out. Only the observation loop calls it.
func (n *Node) readArgs(runs []node.Run) {
	live := make(map[string]bool, len(runs))
	for _, r := range runs {
		live[startedAs(r)] = true
	}
	for key := range n.args {
		if !live[key] {
			delete(n.args, key)
		}
	}
	for i := range runs {
		r := &runs[i]
		if r.RunID != "" || r.Kind != model.KindInteractive {
			continue
		}
		key := startedAs(*r)
		a, read := n.args[key]
		if !read || a.again {
			a = n.argsOf(*r)
			n.args[key] = a
		}
		r.Args, r.ArgsRead, r.CantMove = a.args, a.read, a.cantMove
	}
}

// argsOf reads the arguments of r's process that a resume carries
// (harness.Arguments.Carried). The pid and start are checked before the
// read, so no other process is read, and after, so a pid reused mid-read
// isn't taken for r's. A process that wrote a title over its arguments
// (npm's install of Claude, run by node) has none read, and a move refuses
// rather than lose them; its harness may say why too.
func (n *Node) argsOf(r node.Run) runArgs {
	pid, start, ok := node.ParseProcessKey(startedAs(r))
	arguments, has := part[harness.Arguments](n, r.Harness)
	if !ok || !has {
		return runArgs{}
	}
	err := n.same(pid, start)
	var argv []string
	if err == nil {
		argv, err = n.argv(pid)
	}
	if err == nil {
		err = n.same(pid, start)
	}
	var a runArgs
	switch {
	case errors.Is(err, platform.ErrArgsOverwritten):
		n.log.Info("can't read the arguments a session you started was started with: its process wrote over them", "pid", pid)
		argv = nil
	case err != nil:
		n.log.Debug("can't read the arguments a session was started with", "pid", pid, "err", err)
		argv, a.again = nil, errors.Is(err, errNoArgs)
	default:
		a = runArgs{args: arguments.Carried(argv), read: true}
	}
	if m, ok := part[harness.Moves](n, r.Harness); ok {
		a.cantMove = m.Moves(argv)
	}
	return a
}

// same returns nil if pid is still the process that began at start, and
// ErrNoProcess once it has ended (its pid perhaps reused, or it not collected by
// its parent yet).
func (n *Node) same(pid int, start time.Time) error {
	p, err := n.procs.Info(pid)
	switch {
	case errors.Is(err, platform.ErrNoProcess), err == nil && p.Dead:
		return fmt.Errorf("pid %d: %w", pid, node.ErrNoProcess)
	case err != nil:
		return fmt.Errorf("look at process %d: %w", pid, err)
	case !p.Start.Equal(start):
		return fmt.Errorf("pid %d is another process's now: %w", pid, node.ErrNoProcess)
	}
	return nil
}

// End ends run, a process you started, after verifying its pid and start:
// it sends the signal the harness takes as its terminal closing (Claude's
// SIGTERM restores the terminal's modes and saves the conversation), then
// waits as long as the harness's shutdown may take. A process already gone
// counts as ended, so End can be retried. A failed check after the signal says
// nothing of whether it exited, so End keeps checking until the wait ends, then
// returns ErrNotExited.
func (n *Node) End(ctx context.Context, run string) error {
	pid, start, ok := node.ParseProcessKey(run)
	if !ok {
		return fmt.Errorf("%w: %q names no process", node.ErrNoRun, run)
	}
	h, _ := n.harnessOfRun(run)
	ender, ok := h.(harness.Ending)
	if !ok {
		return fmt.Errorf("%s can't end its processes: %w", h.Name(), errors.ErrUnsupported)
	}
	switch err := n.same(pid, start); {
	case errors.Is(err, node.ErrNoProcess):
		return nil
	case err != nil:
		return err
	}
	sig, wait := ender.End()
	n.tellEnds(ctx, run, pid)
	err := n.same(pid, start) // it can have ended as the harnesses were told
	if err == nil {
		err = n.procs.Signal(pid, sig)
	}
	switch {
	case errors.Is(err, node.ErrNoProcess), errors.Is(err, platform.ErrNoProcess):
		return nil
	case err != nil:
		return err
	}
	n.log.Info("asked "+model.HarnessWordsOf(h.ID()).A()+" you started to end, to move it into attn's tmux", "harness", h.ID(), "pid", pid)
	deadline := time.Now().Add(wait)
	pace := time.NewTicker(endPace)
	defer pace.Stop()
	for {
		switch err := n.same(pid, start); {
		case errors.Is(err, node.ErrNoProcess):
			return nil
		case !time.Now().Before(deadline) && err != nil:
			return fmt.Errorf("%w: pid %d, %s after attn asked it to end, the last look failing: %w", node.ErrNotExited, pid, wait, err)
		case !time.Now().Before(deadline):
			return fmt.Errorf("%w: pid %d, %s after attn asked it to end", node.ErrNotExited, pid, wait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-pace.C:
		}
	}
}

// ReadyEnd asks run's harness whether its conversation can go on in a new process
// (harness.Replaces), where it has a say.
func (n *Node) ReadyEnd(ctx context.Context, run string) error {
	pid, _, ok := node.ParseProcessKey(run)
	if !ok {
		return fmt.Errorf("%w: %q names no process", node.ErrNoRun, run)
	}
	h, session := n.harnessOfRun(run)
	r, ok := h.(harness.Replaces)
	if !ok {
		return nil
	}
	return r.Replace(ctx, node.RunSpec{Harness: h.ID(), Resume: session}, pid)
}

// LeftBehind is the sorted names of the variables run's process (startedAs) began with
// that env lacks or sets differently, skipping leftBehind's exceptions. The
// pid and start are checked before and after the read. The values are
// compared here and never returned. A process whose environment can't be
// found is ErrNoEnv, never taken for one with none.
func (n *Node) LeftBehind(_ context.Context, run string, env []string) ([]string, error) {
	pid, start, ok := node.ParseProcessKey(n.startedAs(run))
	if !ok {
		return nil, fmt.Errorf("%q names no process: %w", run, node.ErrNoProcess)
	}
	if err := n.same(pid, start); err != nil {
		return nil, err
	}
	own, err := n.procs.Env(pid)
	switch {
	case errors.Is(err, platform.ErrNoProcess):
		return nil, fmt.Errorf("pid %d: %w", pid, node.ErrNoProcess)
	case errors.Is(err, platform.ErrNoEnv):
		return nil, fmt.Errorf("pid %d: %w", pid, node.ErrNoEnv)
	case err != nil:
		return nil, fmt.Errorf("read the environment of process %d: %w", pid, err)
	}
	if err := n.same(pid, start); err != nil {
		return nil, err
	}
	var inherited []string
	h, _ := n.harnessOfRun(run)
	if arguments, ok := h.(harness.Arguments); ok {
		inherited = arguments.Inherited(own)
	}
	return leftBehind(own, env, inherited), nil
}

// leftBehind is the sorted, unique names of own's variables that env lacks
// or sets differently, skipping perShell, those a pane sets itself, and
// inherited, which tie the process to the harness run that started it.
func leftBehind(own, env, inherited []string) []string {
	given := make(map[string]string, len(env))
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		given[name] = value
	}
	var names []string
	for _, kv := range own {
		name, value, _ := strings.Cut(kv, "=")
		if name == "" || perShell[name] || !tmux.PaneKeeps(name) || slices.Contains(inherited, name) {
			continue
		}
		if v, ok := given[name]; !ok || v != value {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// Carried returns the arguments of harness id that a resume carries, and
// whether the harness knows. It lets the state record only what a resume
// needs, never a positional prompt.
func (n *Node) Carried(id string, argv []string) ([]string, bool) {
	a, ok := part[harness.Arguments](n, id)
	if !ok {
		return nil, false
	}
	return a.CarriedArgs(argv), true
}

// Refuses says why harness id can't start with argv, its arguments after
// its executable, and whether the harness knows.
func (n *Node) Refuses(id string, argv []string) (string, bool) {
	a, ok := part[harness.Arguments](n, id)
	if !ok {
		return "", false
	}
	return a.Refuses(argv), true
}

// Recall says what conversation run, which is gone, was on (harness.Recalls).
func (n *Node) Recall(ctx context.Context, run node.LostRun) (node.Recalled, error) {
	r, ok := part[harness.Recalls](n, run.Harness)
	if !ok {
		return node.Recalled{}, fmt.Errorf("%w: %s can't say what a run that is gone was on", node.ErrNoHarness, n.nameOf(run.Harness))
	}
	return r.Recall(ctx, run)
}

// Interrupt asks spec's harness to stop the turn in spec's conversation
// (harness.Interrupts).
func (n *Node) Interrupt(ctx context.Context, spec node.InterruptSpec) (bool, error) {
	i, ok := part[harness.Interrupts](n, spec.Harness)
	if !ok {
		return false, fmt.Errorf("%w: %s can't stop a turn apart from its client", node.ErrNoHarness, n.nameOf(spec.Harness))
	}
	return i.Interrupt(ctx, spec.Session)
}

// harnessOfRun is the harness of the run keyed run, shown or held, and the
// conversation it was last seen on; the first harness for a run the node
// doesn't know.
func (n *Node) harnessOfRun(run string) (h harness.Harness, session string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, w := range n.watches {
		if i := slices.IndexFunc(w.runs, func(r node.Run) bool { return r.Key == run }); i >= 0 {
			return w.h, w.runs[i].Conversation.SessionID
		}
		if held, ok := w.ending[run]; ok {
			return w.h, held.run.Conversation.SessionID
		}
	}
	return n.watches[0].h, ""
}

// startedAs is startedAs of the run keyed run as last seen, or run itself.
func (n *Node) startedAs(run string) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, r := range n.runs() {
		if r.Key == run {
			return startedAs(r)
		}
	}
	return run
}

// part is harness id as the optional interface P, if it implements it.
func part[P any](n *Node, id string) (P, bool) {
	var none P
	w := n.watchOf(id)
	if w == nil {
		return none, false
	}
	p, ok := w.h.(P)
	return p, ok
}
