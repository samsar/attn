package codex

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/looks"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/textutil"
)

// A look at Codex goes from its processes to the threads each holds the lock
// file of, and from there to those threads' rollouts. No one look ends
// anything: a process, or a file, can be missed once and be there still.
const (
	// observeLimit is how long a whole look may take, most of it for a volume
	// that is stalled: one takes a few milliseconds.
	observeLimit = 2 * time.Second
	// lookLimit is how long a call about one process or file in it may take:
	// one takes well under a millisecond, 80 ms for a process with thousands of
	// files open. maxStuck is how many may be out at once, all of them stuck,
	// of a kind, since a look makes them one after another. Each goes by its
	// process's key, so that one stuck takes one place.
	lookLimit = 500 * time.Millisecond
	maxStuck  = 4
	// askLateAgain is how long a process that answered too late which file it
	// runs, or in which folder, is left alone: every look waits for the answer,
	// and every other harness for the look.
	askLateAgain = 15 * time.Second
	// walkEvery is how often the home is looked through for new rollouts when
	// nothing says that there is one.
	walkEvery = 5 * time.Second
	// restartWithin is how long the threads of a daemon that has ended wait
	// for the next: it restarts itself onto a new version, and goes on with
	// them.
	restartWithin = 20 * time.Second
	// agreeAfter is how far apart two looks must be to agree that something is
	// gone: a hook can have one follow another at once.
	agreeAfter = time.Second
	// forgetSaid is how long what a hook said of a thread nothing runs is kept.
	forgetSaid = time.Minute
	// maxCwdRunes bounds a folder's name on the board.
	maxCwdRunes = 1024
)

// process is a TUI or daemon of Codex's, in this home.
type process struct {
	pid     int
	start   time.Time
	argv    []string
	program Program
	// version is that of the file it runs, once found or given up on (filed),
	// else of the path it was started by. fileGone is when that file was first
	// found gone, and fileLate when it last answered too late, each zero for
	// never.
	version            string
	filed              bool
	fileGone, fileLate time.Time
	// threads are those it runs. A TUI that ran any runs its own (own), and
	// any other shows the daemon's.
	threads []heldThread
	own     bool
	// met: what it holds was seen, once or more.
	met bool
	// unseen is since when what it holds couldn't be looked at, zero when it
	// was; threads are then the last seen.
	unseen time.Time
	tui    tui
}

// args are what p was run with, after its executable.
func (p process) args() []string { return p.argv[1:] }

func (p process) key() string { return node.ProcessKey(p.pid, p.start) }

// sighting is a run as a look has it: a thread, and what runs it.
type sighting struct {
	thread heldThread
	by     process
	// missed counts the looks in a row that didn't find it, since gone.
	missed int
	gone   time.Time
}

// card is what a thread's rollout says of it, as last read from file.
type card struct {
	file fs.FileInfo
	// kind is who it is for; silent when it has no rollout to say so.
	kind   kind
	silent bool
	// followed: status is as file has it.
	followed bool
	// cwd is the folder it began in, prompt its first, and version that of the
	// Codex that began it.
	cwd, prompt, version string
	status               Status
	// unread is since when its rollout couldn't be read, zero when it was.
	unread time.Time
}

// names are the names Codex's threads were given, as last read from file.
type names struct {
	file fs.FileInfo
	byID map[string]string
}

// view is what one look found, and what the next goes on from. A look changes
// nothing of the last one's.
type view struct {
	at time.Time
	// path is Codex's executable, "" for none, and version its version, "" where
	// its path doesn't say.
	path, version string
	procs         map[string]process // by process key
	runs          map[string]sighting
	cards         map[string]card // by thread
	names         names
	folders       *folders
	// all are the home's rollouts, as of walked.
	all    rollouts
	walked time.Time
	// exits are how the runs the last look had, and this one hasn't, ended,
	// and stopped when each subagent that asked you for something ended its
	// turn.
	exits   map[string]model.Exit
	stopped map[string]time.Time
	// shown is the TUI that shows each thread of the daemon, where that is
	// certain.
	shown map[string]process
	// left is when a TUI that may have shown a run's thread was last found
	// gone.
	left map[string]time.Time
	// skipped counts what couldn't be read and was never seen before.
	skipped int
	// unseen: what a process runs couldn't be told, and never was.
	unseen bool
}

// holds reports whether a process ran thread at the look.
func (v view) holds(thread string) bool {
	for _, p := range v.procs {
		if slices.ContainsFunc(p.threads, func(t heldThread) bool { return t.id == thread }) {
			return true
		}
	}
	for _, r := range v.runs {
		if r.thread.id == thread {
			return true
		}
	}
	return false
}

// look looks at Codex once, going on from the last view.
func (a *Adapter) look(ctx context.Context, was view, heard told) (view, error) {
	now := view{at: a.cfg.Now(), path: a.Path(), exits: map[string]model.Exit{}, stopped: map[string]time.Time{}}
	now.folders = a.foldersAfter(ctx, was.folders)
	if now.path != "" {
		now.version = InstalledVersion(now.path)
	}
	if err := a.processes(ctx, &now, was); err != nil {
		return view{}, err
	}
	if err := a.readCards(ctx, &now, was, heard); err != nil {
		return view{}, err
	}
	if err := ctx.Err(); err != nil {
		return view{}, err
	}
	now.names = a.namesAfter(was.names)
	now.sight(was, heard)
	now.partings(was)
	now.shown = now.place()
	for thread := range heard.asked {
		if ended := now.cards[thread].status.Turn.Ended; !ended.IsZero() {
			now.stopped[thread] = ended
		}
	}
	return now, nil
}

// processes finds into now the user's TUIs and daemons in this home, and the
// threads each runs. One met before keeps what doesn't change, and what it held
// where that can't be seen.
func (a *Adapter) processes(ctx context.Context, now *view, was view) error {
	all, err := a.cfg.Processes()
	if err != nil {
		return fmt.Errorf("list the processes: %w", err)
	}
	argvs, ending := map[int][]string{}, map[int]bool{}
	all = slices.DeleteFunc(all, func(found platform.Proc) bool {
		if found.UID != a.cfg.User || !strings.HasPrefix(found.Comm, "codex") {
			return true
		}
		argv, err := a.cfg.ProcArgs(found.PID)
		ending[found.PID] = errors.Is(err, platform.ErrNoProcess)
		if p, known := was.process(found); err != nil && known {
			argv, err = p.argv, nil
		}
		if err != nil && !errors.Is(err, platform.ErrNoProcess) {
			a.cfg.Log.Debug("a Codex process couldn't be read", "pid", found.PID, "err", err)
			now.skipped++
			now.unseen = true
		}
		argvs[found.PID] = argv
		return err != nil
	})
	now.procs = map[string]process{}
	for _, found := range all {
		argv := argvs[found.PID]
		if slices.Equal(argv, argvs[found.PPID]) {
			continue // a copy of its parent, about to run something else
		}
		p, known := was.process(found)
		if !known || !slices.Equal(argv, p.argv) {
			if p = a.meet(now, found, argv); p.program == NotCodex {
				continue
			}
		}
		threads, err := looks.Do(ctx, a.each, p.key(), func() ([]heldThread, error) { return a.read.held(p.pid) })
		if ctx.Err() != nil {
			return ctx.Err()
		}
		gone := errors.Is(err, platform.ErrNoProcess)
		switch {
		case gone && ending[p.pid]:
			continue // listed, but nothing else of it is left
		case err == nil:
			p.threads, p.unseen, p.met = threads, time.Time{}, true
			p.own = p.program == ProgramTUI && (p.own || len(threads) > 0)
		case p.unseen.IsZero():
			if !gone { // else it may be ending: the next list of processes tells
				a.cfg.Log.Warn("can't see which threads a Codex process runs", "pid", p.pid, "program", p.program, "err", err)
			}
			p.unseen = now.at
		}
		if !p.unseen.IsZero() && len(p.threads) == 0 {
			now.skipped++
		}
		now.unseen = now.unseen || !p.met
		// What else there is to ask of it waits until it answers, so that one
		// that hangs costs a look no more than this.
		if !looks.Unanswered(err) {
			a.identify(ctx, &p, now.at)
			if p.program == ProgramTUI {
				a.settle(ctx, &p, now.at)
			}
		}
		now.procs[p.key()] = p
	}
	return nil
}

// process is found as the last look had it. Two readings of one process's
// start may differ a little (platform.StartSlack).
func (v view) process(found platform.Proc) (process, bool) {
	for _, p := range v.procs {
		if p.pid == found.PID && p.start.Sub(found.Start).Abs() <= platform.StartSlack {
			return p, true
		}
	}
	return process{}, false
}

// meet is found, run with argv; the zero process, NotCodex, for one that
// neither runs nor shows threads of this home for you, or can't be told to yet,
// which now then counts.
func (a *Adapter) meet(now *view, found platform.Proc, argv []string) process {
	p := process{pid: found.PID, start: found.Start, argv: argv, program: ProgramOf(argv), version: VersionOfPath(argv[0])}
	if p.program == ProgramTUI {
		var here bool
		if p.tui, here = a.meetTUI(now, p); !here {
			return process{}
		}
	} else if p.program != ProgramDaemon {
		return process{}
	}
	return p
}

// identify finds the version of the file p runs, which its arguments name only
// where it was started by its path. Until it is read, or can't be, each look
// asks: a live process can read as gone, or its file as replaced, for a moment.
func (a *Adapter) identify(ctx context.Context, p *process, at time.Time) {
	if p.filed || at.Sub(p.fileLate) < askLateAgain {
		return
	}
	exe, err := looks.Do(ctx, a.about, p.key(), func() (string, error) { return a.cfg.ProcExe(p.pid) })
	gone := errors.Is(err, platform.ErrExeGone) || errors.Is(err, platform.ErrNoProcess)
	switch {
	case !gone:
		p.filed, p.fileGone = err == nil || errors.Is(err, platform.ErrNotPermitted), time.Time{}
	case p.fileGone.IsZero():
		p.fileGone = at
	default:
		p.filed = at.Sub(p.fileGone) >= agreeAfter
	}
	if errors.Is(err, looks.ErrSlow) {
		p.fileLate = at
	}
	if err != nil {
		a.cfg.Log.Debug("can't tell which file a Codex process runs", "pid", p.pid, "err", pathless(err))
	}
	p.version = cmp.Or(VersionOfPath(exe), p.version)
}

// readCards reads into now the rollout of each thread a run may be of, or
// that a subagent asked you for something in, as far as it changed.
func (a *Adapter) readCards(ctx context.Context, now *view, was view, heard told) error {
	now.all, now.walked, now.cards = was.all, was.walked, map[string]card{}
	need, fresh := map[string]bool{}, false
	for _, p := range now.procs {
		for _, t := range p.threads {
			_, met := was.cards[t.id]
			need[t.id], fresh = true, fresh || !met
		}
	}
	for _, r := range was.runs {
		need[r.thread.id] = true
	}
	for thread := range heard.asked {
		need[thread] = true
	}
	walk := func() (err error) {
		now.all, err = a.read.rollouts()
		now.walked = now.at
		return err
	}
	if fresh || heard.began || now.at.Sub(was.walked) >= walkEvery {
		if err := walk(); err != nil {
			return err
		}
	}
	for thread := range need {
		_, asked := heard.asked[thread]
		c, err := now.all.card(ctx, thread, was.cards[thread], asked)
		if errors.Is(err, fs.ErrNotExist) && was.cards[thread].file != nil && now.walked != now.at {
			// Archived or reverted since.
			if err := walk(); err != nil {
				return err
			}
			c, err = now.all.card(ctx, thread, was.cards[thread], asked)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, fs.ErrNotExist) {
			c, err = card{silent: true}, nil
		}
		if err != nil {
			if c = was.cards[thread]; c.unread.IsZero() {
				a.cfg.Log.Warn("can't read a Codex thread's rollout", "err", err)
				c.unread = now.at
			}
			if c.file == nil {
				now.skipped++
				now.unseen = true
			}
		}
		now.cards[thread] = c
	}
	for key, p := range now.procs {
		p.threads = slices.Clone(p.threads)
		for i, t := range p.threads {
			c := now.cards[t.id]
			p.threads[i].kind, p.threads[i].silent = c.kind, c.silent
		}
		now.procs[key] = p
	}
	return nil
}

// card is what thread's rollout says of it, last while its file is as it was
// then; fs.ErrNotExist when it has none where it was found. What a thread is
// doing is read for one of yours, and for another only to follow it.
func (all rollouts) card(ctx context.Context, thread string, last card, follow bool) (card, error) {
	if last.file != nil && !last.kind.root && !follow {
		return last, nil
	}
	f, ok := all.byThread[thread]
	if !ok {
		return card{}, fs.ErrNotExist
	}
	info, err := f.stat()
	if err != nil {
		return card{}, err
	}
	if last.followed && last.unread.IsZero() && sameFile(last.file, info) {
		return last, nil
	}
	c := card{file: info, kind: last.kind, cwd: last.cwd, prompt: last.prompt, version: last.version}
	if last.file == nil || last.prompt == "" {
		if err := all.introduce(thread, &c); err != nil {
			return card{}, err
		}
	}
	if c.kind.root || follow {
		c.status, err = all.status(ctx, thread)
		c.followed = err == nil
	}
	return c, err
}

// introduce reads into c what the beginning of thread's rollout says of it.
func (all rollouts) introduce(thread string, c *card) (err error) {
	h, err := all.open(thread)
	if errors.Is(err, errNoMeta) {
		return fs.ErrNotExist // still being written
	}
	if err != nil {
		return pathless(err)
	}
	defer func() { err = errors.Join(err, h.close()) }()
	m := h.own().meta
	c.kind, c.cwd, c.version = kindOf(m.Thread, m.Source), m.Cwd, versionOf(m.Version)
	if c.kind.root {
		c.prompt, err = h.firstPrompt()
	}
	return pathless(err)
}

// namesAfter are the threads' names now, last while the file is as it was
// then or can't be read.
func (a *Adapter) namesAfter(last names) names {
	info := a.stat("session_index.jsonl")
	if last.byID != nil && sameFile(info, last.file) {
		return last
	}
	byID, err := a.read.names()
	if err != nil {
		a.cfg.Log.Debug("can't read the names of Codex's threads", "err", err)
		return last
	}
	return names{file: info, byID: byID}
}

// sight has v hold the runs there are: a thread of yours on the daemon, a TUI
// that runs its own, and those of the last look that this one didn't find but
// that can't be said to have ended.
func (v *view) sight(was view, heard told) {
	v.runs = map[string]sighting{}
	for key, p := range v.procs {
		if p.program == ProgramDaemon {
			for _, t := range p.threads {
				// One without a rollout may be a reviewer's; its first prompt tells.
				if t.kind.root && !t.silent && (p.unseen.IsZero() || !heard.let(t)) {
					v.runs[RunKey(t.id)] = sighting{thread: t, by: p}
				}
			}
			continue
		}
		if !p.own {
			continue
		}
		if t, ok := v.shownBy(p, was.runs[key]); ok {
			v.runs[key] = sighting{thread: t, by: p}
			continue
		}
		v.unseen = true
		if !slices.ContainsFunc(p.threads, func(t heldThread) bool { return !v.cards[t.id].unread.IsZero() }) {
			v.skipped++ // else its thread is counted
		}
	}
	running := map[string]bool{}
	for _, r := range v.runs {
		running[r.thread.id] = true
	}
	for key, r := range was.runs {
		_, found := v.runs[key]
		if found || running[r.thread.id] { // or it goes on elsewhere, as another run
			continue
		}
		if r.missed == 0 {
			r.gone = v.at
		}
		r.missed++
		if exit, ended := v.ended(r, heard); ended {
			if exit != "" {
				v.exits[key] = exit
			}
			continue
		}
		if _, lives := v.procs[r.by.key()]; !lives && r.by.program == ProgramDaemon {
			if since, ok := v.unseenDaemon(); ok {
				r.by.unseen = since // its threads are that one's now, or nobody's
			}
		}
		v.runs[key] = r
	}
}

// unseenDaemon is since when a daemon runs whose threads can't be seen, and
// never were; false for none.
func (v *view) unseenDaemon() (time.Time, bool) {
	for _, p := range v.procs {
		if p.program == ProgramDaemon && !p.unseen.IsZero() && !p.met {
			return p.unseen, true
		}
	}
	return time.Time{}, false
}

// let reports whether Codex said it let thread go since it was opened.
func (t told) let(thread heldThread) bool { return t.closed[thread.id].After(thread.since) }

// ended reports whether r, which this look didn't find, has ended, and how:
// "" when nothing says. A thread the daemon let go had no terminal showing it
// left, and no turn running. Those of a daemon that is gone may run in one that
// can't be seen.
func (v *view) ended(r sighting, heard told) (model.Exit, bool) {
	_, lives := v.procs[r.by.key()]
	_, unseen := v.unseenDaemon()
	switch {
	case heard.let(r.thread):
		return model.ExitOnPurpose, true
	case r.missed < 2 || v.at.Sub(r.gone) < agreeAfter:
		return "", false
	case r.by.program == ProgramTUI:
		return "", true
	case lives:
		return model.ExitOnPurpose, true
	case unseen:
		return "", false
	}
	return model.ExitClosed, v.at.Sub(r.gone) >= restartWithin
}

// shownBy is the thread of yours that p, a TUI that runs its own, shows, last
// being the run it was at the last look. After a /new it runs the thread you
// left for about a minute more, and the one shown is then the one you prompted
// last, if that was after both were opened; until you do, it is taken for the
// one it was. False when nothing tells.
func (v *view) shownBy(p process, last sighting) (heldThread, bool) {
	mine := yours(p.threads)
	if len(mine) == 1 {
		return mine[0], true
	}
	var opened, prompted time.Time
	shown, ok := last.thread, last.thread.id != ""
	for _, t := range mine {
		if t.since.After(opened) {
			opened = t.since
		}
	}
	for _, t := range mine {
		if began := v.cards[t.id].status.Turn.Began; began.After(opened) && began.After(prompted) {
			shown, ok, prompted = t, true, began
		}
	}
	return shown, ok
}

// observation is v as the node takes it.
func (v view) observation() harness.Observation {
	obs := harness.Observation{Path: v.path, Skipped: v.skipped, Unseen: v.unseen, Exits: v.exits, Stopped: v.stopped}
	for _, key := range slices.Sorted(maps.Keys(v.runs)) {
		obs.Runs = append(obs.Runs, v.runOf(key))
	}
	return obs
}

// runOf is run key as the node takes it.
func (v view) runOf(key string) node.Run {
	of := v.runs[key]
	c := v.cards[of.thread.id]
	doing, since := v.doing(of)
	r := node.Run{
		Key: key, Harness: ID, Kind: model.KindInteractive, StartedAt: of.thread.since,
		Cwd: textutil.Clean(c.cwd, maxCwdRunes), Version: cmp.Or(of.by.version, c.version),
		Conversation: node.Conversation{SessionID: of.thread.id, Title: titleFrom(v.names.byID[of.thread.id], c.prompt), Model: c.status.Model},
		Activity:     doing.Activity, Because: doing.Because, Detail: doing.Detail, Pending: doing.Pending, ChangedAt: since, By: node.ByPoll,
	}
	in, ok := v.shown[of.thread.id]
	if of.by.program == ProgramTUI {
		in, ok = of.by, true
		r.PID, r.StartedAt = in.pid, in.start
		r.Cwd = cmp.Or(r.Cwd, textutil.Clean(in.tui.folder, maxCwdRunes))
	} else if ok {
		r.Pane = node.Pane{Key: in.key(), PID: in.pid, StartedAt: in.start, Screen: true}
	}
	if ok {
		r.TTY, r.Terminal = in.tui.place.TTY, in.tui.place.App
		if r.Terminal.NamesTab(in.tui.terminalID) {
			r.TerminalID = in.tui.terminalID
		}
	}
	return r
}

// The card's words for a thread that can't be seen.
const (
	detailUnseen = "unknown: attn can't see which sessions this Codex runs"
	detailUnread = "unknown: attn can't read its transcript"
)

// doing is what r is doing, and since when, as far as the files say. What one
// look couldn't see is as the last one had it, and unknown from the second on.
func (v view) doing(r sighting) (harness.Signal, time.Time) {
	c := v.cards[r.thread.id]
	unknown := harness.Signal{Activity: model.ActivityUnknown}
	switch s := c.status; {
	case r.by.unseen.Before(v.at) && !r.by.unseen.IsZero():
		unknown.Detail = detailUnseen
		return unknown, r.by.unseen
	case c.unread.Before(v.at) && !c.unread.IsZero():
		unknown.Detail = detailUnread
		return unknown, c.unread
	case c.silent:
		return turnDone, r.thread.since
	case s.Turn.Ended.IsZero() && s.Signal.Because != model.BecauseTurnDone && s.Turn.unfinished(c.file, r.thread.since):
		return interrupted, c.file.ModTime()
	default:
		return s.Signal, s.Since
	}
}

// unfinished reports whether t, which has no end, was cut short with the
// process that ran it: it began before opened, when the thread was opened
// again. Of one that began too far back to read, file tells.
func (t Turn) unfinished(file fs.FileInfo, opened time.Time) bool {
	if t.Began.IsZero() {
		return file.ModTime().Before(opened)
	}
	return t.Began.Before(opened)
}
