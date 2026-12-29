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
	// askLateAgain is how long a process that answered too late what it runs, or
	// in which folder, isn't asked that again: every look waits for the answer,
	// and every other harness for the look. After that it is asked once the others
	// have been, or one that is always late would leave no look any time for them.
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
	// asksAfter is how long a TUI that runs its own threads goes without one
	// before it is taken to ask you something first: whether to trust the folder
	// or your hooks, or to sign in. One that asks nothing opens its thread within
	// a second or two.
	asksAfter = 5 * time.Second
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
	// found gone, zero for never.
	version  string
	filed    bool
	fileGone time.Time
	// threads are those it runs. A TUI that ran any runs its own (own), and
	// any other shows the daemon's.
	threads []heldThread
	own     bool
	// children are the processes it has begun, that still run and may be
	// commands, the first begun first.
	children []child
	// met: what it holds was seen, once or more. bare is since when a TUI was
	// seen to hold no thread, and never one.
	met  bool
	bare time.Time
	// unseen is since when what it holds couldn't be looked at, zero when it
	// was; threads are then the last seen.
	unseen time.Time
	tui    tui
}

// args are what p was run with, after its executable.
func (p process) args() []string { return p.argv[1:] }

func (p process) key() string { return node.ProcessKey(p.pid, p.start) }

// asksFrom is when p, unless it opens a thread by then, is taken to ask you
// something before its first, by a look that can read it; zero for never. One
// look can read a process that runs one as holding none, so another has to agree.
func (p process) asksFrom() time.Time {
	if p.bare.IsZero() || !embeds(p.args()) {
		return time.Time{}
	}
	from, agreed := p.start.Add(asksAfter), p.bare.Add(agreeAfter)
	if agreed.After(from) {
		return agreed
	}
	return from
}

// sighting is a run as a look has it: a thread, and what runs it.
type sighting struct {
	thread heldThread // the zero one for a TUI that asks you something first
	by     process
	// work is what ran behind its turn. One look that didn't find it, or its
	// threads, leaves it as the last one had it.
	work model.WorkCounts
	// missed counts the looks in a row that didn't find it, since gone.
	missed int
	gone   time.Time
}

// miss counts one more look, at, that didn't find r.
func (r *sighting) miss(at time.Time) {
	if r.missed == 0 {
		r.gone = at
	}
	r.missed++
}

// seen reports whether the look found r, and the threads of what runs it, which
// now and then reads as running none (held).
func (r sighting) seen() bool { return r.missed == 0 && len(r.by.threads) > 0 }

// agreed reports whether the looks that missed r, the last at at, agree that it
// is gone.
func (r sighting) agreed(at time.Time) bool { return r.missed >= 2 && at.Sub(r.gone) >= agreeAfter }

// card is what a thread's rollout says of it, as last read from file.
type card struct {
	file fs.FileInfo
	// kind is who it is for, and root the conversation's thread; silent when it
	// has no rollout to say so.
	kind   kind
	root   string
	silent bool
	// followed: status is as file has it.
	followed bool
	// cwd is the folder it began in, prompt its first, and version that of the
	// Codex that began it.
	cwd, prompt, version string
	status               Status
	// commands are those one of yours, or a subagent's, began since it was
	// opened.
	commands commands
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
	// openings are the TUIs that ask you something before their first thread, by
	// process key.
	openings map[string]sighting
	// due is when the next look is wanted, zero for whenever: once a TUI would be
	// taken to ask you something, or two looks can agree that a run is gone.
	due     time.Time
	cards   map[string]card // by thread
	names   names
	folders *folders
	// families are the rollouts of the threads that work for each of yours, and
	// used what the responses in each, and in yours, used, by its id.
	families map[string][]kin
	used     map[string]usedIn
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
	// detached records the disappearance of a known TUI, by run key. The
	// daemon keeps an idle thread open for about a minute after that.
	detached map[string]time.Time
	// skipped counts what couldn't be read and was never seen before.
	skipped int
	// unseen: what a process runs couldn't be told, and never was.
	unseen bool
	// late: a process answered too late what it runs, or in which folder. No
	// other is asked such a thing in the same look, as many that do would leave
	// it no time.
	late bool
	// again is the one question the look asks still, one answered too late a while
	// ago; "" while it asks the others.
	again string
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

// leaves reports whether the look saw thread in a turn that would leave a
// question open if it ended now. Of one it couldn't see it says nothing, as the
// next look may not either.
func (v view) leaves(thread string) bool {
	if c := v.cards[thread]; !c.status.Leaves || !c.unread.IsZero() {
		return false
	}
	for _, r := range v.runs {
		if r.thread.id == thread {
			return r.by.unseen.IsZero()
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
	a.readSpent(ctx, &now, was)
	if err := ctx.Err(); err != nil {
		return view{}, err
	}
	now.names = a.namesAfter(was.names)
	now.sight(was, heard)
	now.sightOpenings(was)
	now.partings(was)
	now.shown = now.place()
	now.trackDetached(was)
	for thread := range heard.asked {
		if ended := now.cards[thread].status.Turn.Ended; !ended.IsZero() {
			now.stopped[thread] = ended
		}
	}
	return now, nil
}

// errNoArgs is that of a process that lives, on Linux, though its first thread has
// ended, or that is only starting or ending.
var errNoArgs = errors.New("its command line reads as empty")

// processes finds into now the user's TUIs and daemons in this home, and the
// threads each runs. One met before keeps what doesn't change, and what it held
// where that can't be seen.
func (a *Adapter) processes(ctx context.Context, now *view, was view) error {
	all, err := a.cfg.Processes()
	if err != nil {
		return fmt.Errorf("list the processes: %w", err)
	}
	// One that has ended runs and shows nothing, whenever its parent collects it.
	all = slices.DeleteFunc(all, func(p platform.Proc) bool { return p.Dead })
	argvs, ending, children := map[int][]string{}, map[int]bool{}, map[int][]platform.Proc{}
	for _, p := range all {
		children[p.PPID] = append(children[p.PPID], p)
	}
	all = slices.DeleteFunc(all, func(found platform.Proc) bool {
		if found.UID != a.cfg.User || !strings.HasPrefix(found.Comm, "codex") {
			return true
		}
		argv, err := a.cfg.ProcArgs(found.PID)
		if err == nil && len(argv) == 0 {
			err = errNoArgs
		}
		ending[found.PID] = errors.Is(err, platform.ErrNoProcess)
		if p, known := was.process(found); err != nil && known {
			argv, err = p.argv, nil
		}
		if err != nil && !errors.Is(err, platform.ErrNoProcess) {
			a.cfg.Log.Debug("a Codex process couldn't be read", "pid", found.PID, "err", err)
			now.skipped++
			now.unseen = true
		}
		if platform.TestAgent(argv) {
			return true
		}
		argvs[found.PID] = argv
		return err != nil
	})
	now.procs = map[string]process{}
	answers := map[string]bool{} // by process key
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
			switch {
			case p.own || p.program != ProgramTUI:
				p.bare = time.Time{}
			case p.bare.IsZero():
				p.bare = now.at
			}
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
			answers[p.key()] = true
			a.askAbout(ctx, now, &p, children[p.pid])
		}
		now.procs[p.key()] = p
	}
	for _, what := range a.askAgain(now.at) {
		key := a.late[what].by
		p, lives := now.procs[key]
		if lives && !answers[key] {
			continue
		}
		if lives {
			now.again = what
			a.askAbout(ctx, now, &p, children[p.pid])
			now.procs[key] = p
		}
		if ctx.Err() != nil || now.late {
			break
		}
		delete(a.late, what)
	}
	return ctx.Err()
}

// askAbout asks what else there is to know of p, a process that has begun
// children, as far as the look may ask it.
func (a *Adapter) askAbout(ctx context.Context, now *view, p *process, children []platform.Proc) {
	a.identify(ctx, now, p)
	if p.program == ProgramTUI {
		a.settle(ctx, now, p)
	}
	a.readChildren(ctx, now, p, children)
}

// process is found as the last look had it, or, where that one missed it, as the
// last that did, while a run or a question of its is kept. Two readings of one
// process's start may differ a little (platform.StartSlack).
func (v view) process(found platform.Proc) (process, bool) {
	is := func(p process) bool {
		return p.pid == found.PID && p.start.Sub(found.Start).Abs() <= platform.StartSlack
	}
	for _, p := range v.procs {
		if is(p) {
			return p, true
		}
	}
	for _, kept := range []map[string]sighting{v.runs, v.openings} {
		for _, r := range kept {
			if is(r.by) {
				return r.by, true
			}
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

// lateAnswer is a question answered too late at at: by which Codex process, or
// one it has begun.
type lateAnswer struct {
	by string
	at time.Time
}

// askAgain are the questions answered too late that can be asked again at at,
// the one asked longest ago first, so that each has its turn.
func (a *Adapter) askAgain(at time.Time) []string {
	again := slices.DeleteFunc(slices.Collect(maps.Keys(a.late)), func(what string) bool { return at.Sub(a.late[what].at) < askLateAgain })
	slices.SortFunc(again, func(x, y string) int { return a.late[x].at.Compare(a.late[y].at) })
	return again
}

// mayAsk reports whether the look may ask what, something about one process: not
// once a process answered such a question too late in it, and one that was itself
// answered too late when last asked only in its turn (view.again).
func (a *Adapter) mayAsk(now *view, what string) bool {
	_, late := a.late[what]
	return !now.late && (what == now.again || now.again == "" && !late)
}

// answered notes whether what, asked of by in the look, was answered too late.
func (a *Adapter) answered(now *view, what, by string, err error) {
	if errors.Is(err, looks.ErrSlow) {
		a.late[what], now.late = lateAnswer{by, now.at}, true
	}
}

// identify finds the version of the file p runs, which its arguments name only
// where it was started by its path. Until it is read, or can't be, each look
// asks: a live process can read as gone, or its file as replaced, for a moment.
func (a *Adapter) identify(ctx context.Context, now *view, p *process) {
	what := "file of " + p.key()
	if p.filed || !a.mayAsk(now, what) {
		return
	}
	exe, err := looks.Do(ctx, a.about, p.key(), func() (string, error) { return a.cfg.ProcExe(p.pid) })
	gone := errors.Is(err, platform.ErrExeGone) || errors.Is(err, platform.ErrNoProcess)
	switch {
	case !gone:
		p.filed, p.fileGone = err == nil || errors.Is(err, platform.ErrNotPermitted), time.Time{}
	case p.fileGone.IsZero():
		p.fileGone = now.at
	default:
		p.filed = now.at.Sub(p.fileGone) >= agreeAfter
	}
	a.answered(now, what, p.key(), err)
	if err != nil {
		a.cfg.Log.Debug("can't tell which file a Codex process runs", "pid", p.pid, "err", pathless(err))
	}
	p.version = cmp.Or(VersionOfPath(exe), p.version)
}

// readCards reads into now the rollout of each thread a run may be of, or
// that a subagent asked you for something in, as far as it changed.
func (a *Adapter) readCards(ctx context.Context, now *view, was view, heard told) error {
	now.all, now.walked, now.cards = was.all, was.walked, map[string]card{}
	need, fresh := map[string]time.Time{}, false // when each was opened
	for thread := range heard.asked {
		need[thread] = time.Time{}
	}
	for _, r := range was.runs {
		need[r.thread.id] = r.thread.since
	}
	for _, p := range now.procs {
		for _, t := range p.threads {
			_, met := was.cards[t.id]
			need[t.id], fresh = t.since, fresh || !met
		}
	}
	walk := func() (err error) {
		now.all, err = a.read.rollouts()
		now.walked = now.at
		return err
	}
	if fresh || !heard.list.Before(was.walked) || now.at.Sub(was.walked) >= walkEvery {
		if err := walk(); err != nil {
			return err
		}
	}
	for thread, opened := range need {
		_, asked := heard.asked[thread]
		c, err := now.all.card(ctx, thread, opened, was.cards[thread], asked)
		if errors.Is(err, fs.ErrNotExist) && was.cards[thread].file != nil && now.walked != now.at {
			// Archived or reverted since.
			if err := walk(); err != nil {
				return err
			}
			c, err = now.all.card(ctx, thread, opened, was.cards[thread], asked)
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

// card is what the rollout of thread, opened at opened, says of it, last while
// its file is as it was then; fs.ErrNotExist when it has none where it was
// found. What a thread is doing is read for one of yours, for a subagent's, and
// for another only to follow it.
func (all rollouts) card(ctx context.Context, thread string, opened time.Time, last card, follow bool) (card, error) {
	if last.file != nil && !last.kind.root && !last.kind.subagent && !follow {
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
	c := card{file: info, kind: last.kind, root: last.root, cwd: last.cwd, prompt: last.prompt, version: last.version}
	if last.file == nil || last.kind.root && last.prompt == "" {
		if err := all.introduce(thread, &c); err != nil {
			return card{}, err
		}
	}
	if c.kind.root || c.kind.subagent || follow {
		c.status, err = all.status(ctx, thread)
	}
	if (c.kind.root || c.kind.subagent) && err == nil {
		c.commands, err = all.commands(ctx, thread, opened, last.commands)
	}
	c.followed = err == nil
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
	c.kind, c.root, c.cwd, c.version = kindOf(m.Thread, m.Source), m.Session, m.Cwd, versionOf(m.Version)
	if c.kind.root || c.kind.subagent {
		c.prompt, _, err = h.firstPrompt()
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
			v.runs[key] = sighting{thread: t, by: p, work: was.runs[key].work}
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
		r.miss(v.at)
		if exit, ended := v.ended(r, heard); ended {
			if exit != "" {
				v.exits[key] = exit
			}
			continue
		}
		if p, lives := v.procs[r.by.key()]; lives {
			r.by = p // as it is without r, should the next look miss it
		} else if r.by.program == ProgramDaemon {
			if since, ok := v.unseenDaemon(); ok {
				r.by.unseen = since // its threads are that one's now, or nobody's
			}
		}
		v.wantAgreed(r)
		v.runs[key] = r
	}
	for key, r := range v.runs {
		switch {
		case r.missed > 0:
		case !r.seen() && was.runs[key].seen():
			v.wantBy(v.at.Add(agreeAfter)) // read as holding none: as a rule the next isn't
		default:
			r.work = v.work(r)
			v.runs[key] = r
		}
	}
}

// wantAgreed asks for the look that can agree that r is gone, unless those that
// missed it do. That one either finds r or agrees, and neither asks for another,
// so a run that comes and goes brings one look more each time, not one after
// another.
func (v *view) wantAgreed(r sighting) {
	if !r.agreed(v.at) {
		v.wantBy(r.gone.Add(agreeAfter))
	}
}

// wantBy asks for the next look at at, if none is wanted sooner.
func (v *view) wantBy(at time.Time) {
	if v.due.IsZero() || at.Before(v.due) {
		v.due = at
	}
}

// sightOpenings has v hold the TUIs that ask you something before they open, and
// those of the last look that this one didn't find but may have missed.
func (v *view) sightOpenings(was view) {
	v.openings = map[string]sighting{}
	for key, p := range v.procs {
		from := p.asksFrom()
		_, asked := was.openings[key]
		switch {
		case from.IsZero():
			continue
		case asked || p.unseen.IsZero() && !from.After(v.at):
			v.openings[key] = sighting{by: p}
			continue
		}
		// Until then it may run a thread, one shown before attn started too.
		v.unseen = true
		if !from.After(v.at) {
			// Due, but it can't be read: once more soon, then as often as any.
			if p.unseen.After(from) {
				from = p.unseen
			}
			from = from.Add(agreeAfter)
		}
		if from.After(v.at) {
			v.wantBy(from)
		}
	}
	for key, r := range was.openings {
		if _, lives := v.procs[key]; lives {
			continue
		}
		if r.miss(v.at); !r.agreed(v.at) {
			v.wantAgreed(r)
			v.openings[key] = r
		}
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
	case !r.agreed(v.at):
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
	obs := harness.Observation{Path: v.path, Skipped: v.skipped, Unseen: v.unseen, Exits: v.exits, Stopped: v.stopped, Due: v.due}
	for _, key := range slices.Sorted(maps.Keys(v.runs)) {
		r := v.runOf(key)
		if since, ok := v.detached[key]; ok && v.at.Sub(since) >= agreeAfter && !v.unseen && v.skipped == 0 && !r.Unsure &&
			r.Activity == model.ActivityNeedsYou && r.Because == model.BecauseTurnDone && !r.Work.Any() {
			obs.Exits[key] = model.ExitOnPurpose
			continue
		}
		obs.Runs = append(obs.Runs, r)
	}
	for _, key := range slices.Sorted(maps.Keys(v.openings)) {
		obs.Runs = append(obs.Runs, v.openings[key].by.opening())
	}
	return obs
}

// opening is p, which asks you something before it opens, as the node takes it.
func (p process) opening() node.Run {
	r := node.Run{
		Key: p.key(), Harness: ID, Kind: model.KindInteractive, PID: p.pid, StartedAt: p.start,
		Cwd: textutil.Clean(p.tui.folder, maxCwdRunes), Version: p.version, Opening: true,
		Activity: model.ActivityNeedsYou, Because: model.BecauseDialog, Detail: detailOpening, ChangedAt: p.start, By: node.ByPoll,
	}
	p.tui.put(&r)
	return r
}

// put says in r which terminal t runs in.
func (t tui) put(r *node.Run) {
	r.TTY, r.Terminal = t.place.TTY, t.place.App
	if r.Terminal.NamesTab(t.terminalID) {
		r.TerminalID = t.terminalID
	}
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
		Unsure: v.unsure(of),
	}
	if used := c.status.Context; used != nil {
		r.Conversation.Context = node.Context{Tokens: used.UsedTokens, Window: used.WindowTokens}
	}
	if !c.silent {
		spent := v.spent(of.thread.id)
		r.Conversation.Spent = &spent
	}
	if r.Activity != model.ActivityUnknown {
		r.Work = of.work
		r.ShellLeft = r.Because == model.BecauseTurnDone && r.Work.Any()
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
		in.tui.put(&r)
	}
	return r
}

// The card's words for a Codex that opens no thread, and for a thread that can't
// be seen.
const (
	detailOpening = "Codex asks something before it opens: answer it there"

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
	case s.open() && !c.midTurn(r.thread.since):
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
