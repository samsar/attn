package antigravity

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/looks"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/procutil"
)

var (
	_ harness.Readies   = (*Adapter)(nil)
	_ harness.Replaces  = (*Adapter)(nil)
	_ harness.HearsEnds = (*Adapter)(nil)
)

// readyPace is how often a resume looks again at an agy that attn has ended and that
// still has the conversation.
const readyPace = 100 * time.Millisecond

// readyWithin is how long after its call a resume goes on asking what didn't answer: a
// Mac with much to do can be slow for a moment, and what attn starts by itself isn't
// started again. With the 3 s that reading its models can take before (readLimit), it
// ends within the 6 s a run has to be got ready in, or the words would be lost. That
// holds for two at a time: a third, which waits its turn behind them, can run out of it.
// It asks as long of an agy whose command line reads as empty, as while it starts or exits.
const readyWithin = 2 * time.Second

// readying is what a look before a resume goes by. It keeps nothing of what the looks
// at the agys that run have found (observe.go), nor leaves them anything.
type readying struct {
	// turn is held by the one that looks: two at once would keep each other's calls
	// from being asked (looks.ErrStuck).
	turn chan struct{}
	// programs, homes, files and steps bound its calls, apart from those of the other
	// looks, which may ask the same just then: steps those about a conversation's own
	// file, which agys that hang leave alone.
	programs, homes, files, steps *looks.Looks

	mu sync.Mutex
	// ended is when attn ended each process.
	ended map[int]time.Time
}

func newReadying(cfg Config) readying {
	return readying{
		turn:     make(chan struct{}, 1),
		programs: looks.New(cfg.Log, cfg.lookLimit, maxStuck),
		homes:    looks.New(cfg.Log, cfg.lookLimit, maxStuck),
		files:    looks.New(cfg.Log, cfg.lookLimit, maxStuck),
		steps:    looks.New(cfg.Log, cfg.lookLimit, maxStuck),
		ended:    map[int]time.Time{},
	}
}

// Ends is told that attn ends pids (harness.HearsEnds): an agy among them, or below one,
// can have its conversation open for a moment longer.
func (a *Adapter) Ends(pids ...int) {
	now := a.cfg.Now()
	a.readying.mu.Lock()
	defer a.readying.mu.Unlock()
	for other, at := range a.readying.ended {
		if now.Sub(at) > exitWait() {
			delete(a.readying.ended, other)
		}
	}
	for _, pid := range pids {
		a.readying.ended[pid] = now
	}
}

// exitWait is how long an agy that attn ends may take to exit.
func exitWait() time.Duration { return model.HarnessWordsOf(ID).ExitWait(nil) }

// endsBy is when the wait for proc is over, where attn ended it or what started it; zero
// where it didn't. One begun since only has the pid of one that has gone.
func (a *Adapter) endsBy(proc platform.Proc) time.Time {
	a.readying.mu.Lock()
	defer a.readying.mu.Unlock()
	for _, pid := range []int{proc.PID, proc.PPID} {
		if at, ok := a.readying.ended[pid]; ok && !proc.Start.After(at) {
			return at.Add(exitWait())
		}
	}
	return time.Time{}
}

// Ready says whether the conversation that spec resumes can be opened now. agy opens it
// all the same where another agy has it: both then go on with it, each its own way, and
// neither shows what the other does. So it looks anew at every agy of yours, those for
// one prompt and the shared server too. It refuses with node.ErrInUse where one has it,
// and with node.ErrMayBeInUse where that can't be told or is about to pass. An agy that
// attn itself has ended is waited for, as long as one may take to exit, and so is one
// with no terminal of the kind that attn starts, which is on its way out: Linux takes a
// process's terminal away as its tmux goes, and a node begun since doesn't know it.
//
// Between this look and the moment the new agy has the conversation another can open
// it: agy has no way to be started only if none has.
func (a *Adapter) Ready(ctx context.Context, spec node.RunSpec) error {
	return a.free(ctx, spec, 0)
}

// Replace is Ready for a restart or a move, whose own agy, process pid, still has the
// conversation and ends next: the new one starts once it has gone, and until then another
// could open it. The node's look at that agy, which comes after, marks it as unsure or
// unknown where one has by then. It refuses too where attn has no agy to start.
func (a *Adapter) Replace(ctx context.Context, spec node.RunSpec, pid int) error {
	if err := a.cantRun(a.Path()); err != nil {
		return err
	}
	return a.free(ctx, spec, pid)
}

// free is Ready, passing over process its, 0 for none.
func (a *Adapter) free(ctx context.Context, spec node.RunSpec, its int) error {
	id := spec.Resume
	if id == "" {
		return nil
	}
	until, began := time.Now().Add(readyWithin), a.cfg.Now()
	select {
	case a.readying.turn <- struct{}{}:
		defer func() { <-a.readying.turn }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := a.there(ctx, id, until); err != nil {
		return err
	}
	for failed := false; ; {
		has, miss := a.whoHas(ctx, id, its, began)
		switch {
		case has == nil && miss == nil:
			return nil
		case has == nil && ctx.Err() == nil && (!failed || (looks.Unanswered(miss.err) || errors.Is(miss.err, errNoArgs)) && time.Now().Before(until)):
			failed = true
		case has == nil:
			a.cfg.Log.Warn("not resuming an Antigravity conversation: attn can't tell whether another agy has it", "run", spec.ID, "pid", miss.pid, "err", whyNot(miss.err))
			return fmt.Errorf("%w: %s", node.ErrMayBeInUse, a.unlooked(miss.pid))
		case has.by.IsZero(), has.stray && !a.cfg.Now().Before(has.by):
			return has.refuse()
		case !a.cfg.Now().Before(has.by):
			a.cfg.Log.Warn("an agy that attn ended still has its conversation", "run", spec.ID, "pid", has.proc.PID, "after", exitWait())
			return fmt.Errorf("%w: the agy that attn ended there hasn't exited yet", node.ErrMayBeInUse)
		}
		select {
		case <-ctx.Done():
		case <-time.After(readyPace):
		}
	}
}

// there refuses a conversation that is gone: agy would open with none, and warn in its
// window alone.
// It asks until then where nothing answers.
func (a *Adapter) there(ctx context.Context, id string, until time.Time) error {
	file := a.stepsFile(id)
	look := func() error {
		_, err := looks.Do(ctx, a.readying.steps, id, func() (fs.FileInfo, error) { return a.cfg.Stat(file) })
		return err
	}
	err := look()
	for looks.Unanswered(err) && ctx.Err() == nil && time.Now().Before(until) {
		select {
		case <-ctx.Done():
		case <-time.After(readyPace):
		}
		err = look()
	}
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%w: Antigravity keeps no file of it any more", node.ErrNoConversation)
	case err != nil:
		a.cfg.Log.Warn("not resuming an Antigravity conversation: attn can't look at it", "err", whyNot(err))
		return fmt.Errorf("%w: attn couldn't look at what Antigravity keeps of it", node.ErrMayBeInUse)
	}
	return nil
}

// occupant is an agy that has a conversation, or may have.
type occupant struct {
	proc  platform.Proc
	args  start
	dir   string
	where string // its terminal, "" for none
	quits bool   // its log says that it ends
	opens bool   // it is about to open its last one, which this can be
	stray bool   // of the kind attn starts, in no terminal, and attn didn't end it
	by    time.Time
}

// missed is a process that couldn't be looked at, 0 for the list of them all, and why.
type missed struct {
	pid int
	err error
}

// unlooked says which agy attn couldn't look at, as far as it knows, so that you can end
// one it never can; pid is 0 where that was the list of them all.
func (a *Adapter) unlooked(pid int) string {
	if pid == 0 {
		return "attn couldn't read which processes run"
	}
	which := fmt.Sprintf("an agy (process %d)", pid)
	if where, err := a.terminalOf(pid); err == nil && where != "" {
		which = "the agy in " + where
	}
	return "attn couldn't look at " + which + ", which you can end if this goes on"
}

// terminalOf is the terminal that process pid is in, "" for none.
func (a *Adapter) terminalOf(pid int) (string, error) {
	place, err := a.cfg.Locate(pid)
	if err != nil || place.TTY == "" {
		return "", err
	}
	return cmp.Or(place.App.Name(), "a terminal") + " (" + strings.TrimPrefix(place.TTY, "/dev/") + ")", nil
}

// whyNot is why a look failed, in words that name no file, which would hold a
// conversation's id.
func whyNot(err error) string {
	if looks.Unanswered(err) {
		return noAnswer
	}
	return procutil.ExitCause(cause(err))
}

// whoHas is an agy that has conversation id, or nil: one that is waited for only where no
// other has it. Where it found none, it returns one that it couldn't look at, if any. It
// passes over process its. began is when these looks began.
func (a *Adapter) whoHas(ctx context.Context, id string, its int, began time.Time) (*occupant, *missed) {
	listed, err := a.cfg.Processes()
	if err != nil {
		return nil, &missed{err: err}
	}
	var ends *occupant
	var untold *missed
	for _, proc := range listed {
		if proc.UID != a.cfg.UID || proc.Dead || proc.PID == its {
			continue
		}
		has, err := a.occupantOf(ctx, proc, id, began)
		switch {
		case err != nil:
			// One there was no place left to ask about is named only for want of another.
			if untold == nil || errors.Is(untold.err, looks.ErrTooMany) && !errors.Is(err, looks.ErrTooMany) {
				untold = &missed{proc.PID, err}
			}
		case has == nil:
		case has.by.IsZero():
			return has, nil
		default:
			ends = has
		}
	}
	if ends != nil {
		return ends, nil
	}
	return nil, untold
}

// occupantOf is proc as an agy that has conversation id, or nil: by any lock or database it
// holds open, by what its log says it shows, or by its command line while its log names
// none. Whatever says that the process has ended, its files too, is asked of the
// process table.
func (a *Adapter) occupantOf(ctx context.Context, proc platform.Proc, id string, began time.Time) (*occupant, error) {
	if !a.isAgy(ctx, proc) {
		return nil, nil //nolint:nilnil // one that doesn't have it is no error
	}
	argv, err := a.cfg.ProcArgs(proc.PID)
	if err == nil && len(argv) == 0 {
		err = errNoArgs
	}
	if err != nil {
		return nil, a.unlessEnded(proc, err)
	}
	h := &occupant{proc: proc, args: readArgs(argv), by: a.endsBy(proc)}
	if platform.TestAgent(argv) || saysVersion(argv) {
		return nil, nil //nolint:nilnil // one that doesn't have it is no error
	}
	// A subcommand can have a conversation too, as acp may: it counts by what it holds,
	// not by its options, and one that can't be looked at refuses nothing.
	other := h.args.use == useOther
	held, err := a.heldBy(ctx, proc)
	if err != nil && other {
		return nil, nil //nolint:nilnil // it isn't known to have it
	}
	if err != nil {
		return nil, a.unlessEnded(proc, err)
	}
	h.dir, h.quits = held.dir, held.log.quits
	on := (&agy{args: h.args, held: held}).on()
	if h.quits {
		on = held.locks // it lets them go as it exits
	}
	switch none := !h.quits && held.log.shows == "" && len(held.locks) == 0; {
	case slices.Contains(on, id):
	case other, !none || h.args.conversation != id && !h.args.goesOn, a.isElsewhere(ctx, h.args.home):
		return nil, nil //nolint:nilnil // one that doesn't have it is no error
	case h.args.conversation == id:
	case a.cfg.Now().Sub(proc.Start) < opensWithin:
		h.opens = true
	default:
		return nil, nil //nolint:nilnil // one that doesn't have it is no error
	}
	h.where, err = a.terminalOf(proc.PID)
	if err != nil && a.unlessEnded(proc, err) == nil {
		return nil, nil //nolint:nilnil // it has let the conversation go since
	}
	if h.by.IsZero() && err == nil && h.where == "" && h.args.use == useSession && h.args.noServer {
		h.stray, h.by = true, began.Add(exitWait())
	}
	return h, nil
}

// isAgy reports whether proc is an agy: by its name, by the file it runs, or, where
// that can't be told, by what it was started as.
func (a *Adapter) isAgy(ctx context.Context, proc platform.Proc) bool {
	if isAgy(proc.Comm) {
		return true
	}
	path, err := looks.Do(ctx, a.readying.programs, node.ProcessKey(proc.PID, proc.Start), func() (string, error) { return a.cfg.ProcExe(proc.PID) })
	if err != nil {
		argv, err := a.cfg.ProcArgs(proc.PID)
		return err == nil && len(argv) > 0 && isAgy(filepath.Base(argv[0]))
	}
	return agyFile.MatchString(filepath.Base(path))
}

// unlessEnded is err, a look at proc that failed, or nil where that process has ended.
func (a *Adapter) unlessEnded(proc platform.Proc, err error) error {
	now, gone := a.cfg.ProcInfo(proc.PID)
	if errors.Is(gone, platform.ErrNoProcess) || gone == nil && (now.Dead || now.Start.Sub(proc.Start).Abs() > platform.StartSlack) {
		return nil
	}
	return err
}

// heldBy is what proc holds open, its log read to its end, each part of it a call of its
// own: a long one takes more than one may.
func (a *Adapter) heldBy(ctx context.Context, proc platform.Proc) (files, error) {
	key := node.ProcessKey(proc.PID, proc.Start)
	held, err := looks.Do(ctx, a.readying.files, key, func() (files, error) { return a.filesOf(proc.PID) })
	path := filepath.Join(a.cfg.Home, stateDir, logDir, held.log.name)
	for err == nil && held.log.name != "" && !held.log.whole {
		was, reads := held.log, 0
		held.log, err = looks.Do(ctx, a.readying.files, key, func() (logRead, error) {
			return was.on(path, proc.Start, func() bool { reads++; return reads == 1 })
		})
	}
	return held, err
}

// isElsewhere reports whether home, which an agy's command line names, is known to be
// another than the one attn follows.
func (a *Adapter) isElsewhere(ctx context.Context, home string) bool {
	other, err := a.elsewhere(ctx, a.readying.homes, home)
	return other && err == nil || errors.Is(err, fs.ErrNotExist)
}

// refuse is why the conversation that h has isn't resumed, and where h is, as far as
// attn knows. It names no conversation, and gives no command.
func (h *occupant) refuse() error {
	at := h.at()
	switch {
	case h.opens:
		return fmt.Errorf("%w: an agy told to go on with its last one has just started %s", node.ErrMayBeInUse, at)
	case h.quits:
		return fmt.Errorf("%w: an agy that has it is ending %s", node.ErrMayBeInUse, at)
	}
	return fmt.Errorf("%w: %s", node.ErrInUse, at)
}

// at is where h is: its terminal and its folder, or what it is with no terminal.
func (h *occupant) at() string {
	at := "in " + h.where
	switch {
	case h.where != "":
	case h.args.use == useServer:
		return "in Antigravity's shared server"
	case h.args.use == usePrint:
		at = fmt.Sprintf("in an agy that answers one prompt (process %d)", h.proc.PID)
	case h.args.use == useOther, h.args.noServer:
		at = fmt.Sprintf("in an agy with no terminal (process %d)", h.proc.PID)
	default:
		// agy can start its shared server as it starts a session.
		at = fmt.Sprintf("in an agy with no terminal, perhaps Antigravity's shared server (process %d)", h.proc.PID)
	}
	if h.dir != "" {
		at += ", in " + h.dir
	}
	return at
}
