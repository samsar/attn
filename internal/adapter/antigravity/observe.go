package antigravity

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/looks"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/terminal/locate"
	"github.com/samsar/attn/internal/textutil"
)

// Which conversation an agy is on is read from the files it holds open. The
// first agy to open a conversation holds its lock for as long as it is on it;
// a second one never gets it, not even once the first is gone, and marks the
// first's unfinished steps canceled as it opens it. So the steps say what the
// agy with the lock is doing, and only while no other has been there (shared.go).
//
// What a look says is gone is believed at the second look in a row that says
// so: a process no longer there, a lock no longer held. A look that failed says
// neither. These alone are believed at once, being seen rather than missed:
//   - the process table says that the process is dead, only not collected yet;
//   - it is no longer there, and attn has ended it: the one that goes on with its
//     conversation would else show beside it, as another agent;
//   - another process has the pid, or this one runs another program;
//   - it holds another conversation's lock, or says in its log that it shows
//     another;
//   - its log, among the files it holds open, was read whole and names no
//     conversation, which it does as it opens one: it has none yet.

// Whatever asks the system about a file can block for as long as the volume
// that holds it is stalled, and can't be cancelled. Every such call is made
// through a looks.Looks.
const (
	// lookLimit is how long one call may take. One takes well under a
	// millisecond, 80 ms for a process with thousands of files open.
	lookLimit = 500 * time.Millisecond
	// maxStuck is how many calls of a kind may be out at once.
	maxStuck = 4
	// observeLimit is how long one observation may take: the node looks at its
	// harnesses in turn, and past some 4 s the agents of the others would read
	// as not looked at. Each kind of call has a quarter of it, so that one that
	// is slow doesn't take the others' time.
	observeLimit = 3 * time.Second
)

const (
	// goneAgain is how soon after a look that no longer found an agy that attn may host
	// the next is wanted, which can say that it has ended.
	goneAgain = time.Second
	// opensWithin is how long after it starts an agy told to go on with a
	// conversation may not have opened it: it took 0.1 s.
	opensWithin = 5 * time.Second
	maxCwd      = 4096
)

// agy is one agy process, as the looks so far show it.
type agy struct {
	key   string
	proc  platform.Proc
	args  start
	place locate.Place
	// foreign says that the home its command line names isn't known to be this one,
	// and away that it is another (elsewhere) and that it has held nothing of this one's.
	foreign, away bool
	// untold is why the last look, one of asked, couldn't tell that home, nil once one
	// could or attn asks no more.
	untold error
	asked  int

	// held is what it held open at the last look that worked, begun at heldAt,
	// zero for none yet; failed counts those since that didn't, and files tells
	// of them. bare says that look no longer found the lock held names.
	held   files
	heldAt time.Time
	failed int
	files  trouble
	bare   bool
	// seen is when it came to each conversation it is on, as the looks show it.
	seen map[string]stay
	// past is what attn knows of other agys on conversation pastOf, and other why one
	// keeps it from telling what this one does now, "" for none.
	pastOf string
	past   past
	other  string
	// locked says it has held a conversation's lock, and opened is the one it
	// last had open without: agy closes a database it leaves alone. had is those
	// it held or had open at the last look that found any, and unnamed says it has
	// held one, either way, that its log didn't name.
	locked, unnamed bool
	opened          string
	had             []string
	// gone says the last look found no such process.
	gone bool
	// run is what the last observation said of it; nil for one that is none.
	// unread counts the looks at its conversation in a row that brought no
	// answer, since the one at readAt; steps tells of those that failed.
	run    *node.Run
	unread int
	readAt time.Time
	steps  trouble
}

// files is what an agy holds open.
type files struct {
	// locks and open are the conversations whose lock it holds, and whose
	// database it has open, its subagents' among them; sorted.
	locks, open []string
	log         logRead
	// dir is the folder it works in, "" where that isn't known.
	dir string
}

// conversation is the one it is on, as far as it is known: the one it holds the
// lock of; else, for an agy without one, what its log says it shows, the
// database it has or had open, or what its command line names. Its log and its
// command line don't say in which home that is, and another can have the same id:
// where its own isn't known to be this one, its log counts for one it had here alone.
func (p *agy) conversation() string {
	switch {
	case len(p.held.locks) > 0:
		return p.held.locks[0]
	case p.held.log.shows != "" && (!p.foreign || slices.Contains(p.had, p.held.log.shows)):
		return p.held.log.shows
	case p.opened != "":
		return p.opened
	case p.foreign:
		return ""
	}
	return p.args.conversation
}

// on is every conversation it has a hand in, its subagents' among them, and one
// it is leaving or coming to. Of those it has open it has left one that its log
// named and names no longer, and it isn't on one yet that only its command line
// names. One that is about to end is on none.
func (p *agy) on() []string {
	log := p.held.log
	if log.quits {
		return nil
	}
	ids := slices.Clone(p.held.locks)
	for _, id := range p.held.open {
		if _, was := log.named[id]; !was {
			ids = append(ids, id)
		}
	}
	if id := cmp.Or(log.shows, p.opened); id != "" {
		ids = append(ids, id)
	}
	return ids
}

// session reports whether p is a session of its own in a terminal: a run.
func (p *agy) session() bool { return p.args.use == useSession && p.place.TTY != "" }

// heldBack reports whether p is a run that attn can't show yet, as it can't tell its
// home, nor sees it on a conversation here. With no id it would be an agent of its own
// at once, with the one its command line names another's. It can be a second agy on
// one all the same (meet).
func (p *agy) heldBack() bool {
	return p.untold != nil && p.run == nil && p.session() && p.conversation() == ""
}

// serves reports whether p is this home's shared server: one with no terminal that
// isn't there for one prompt, or that was started as the server and holds
// conversations.
func (p *agy) serves() bool {
	if p.away {
		return false
	}
	switch p.args.use {
	case useServer:
		return p.place.TTY == "" || len(p.held.locks) > 0
	case useSession:
		return p.place.TTY == "" && !p.args.noServer
	case usePrint, useOther:
	}
	return false
}

// program is what a process whose name isn't agy's was found to run, for as
// long as it is the same process under the same name. known is false while no
// look at it worked, after so many that failed.
type program struct {
	start      time.Time
	comm       string
	agy, known bool
	failed     int
}

// programLooks is how many looks at a process's program may fail before attn
// asks no more: one can fail only because the process was starting another.
const programLooks = 3

// homeLooks is how many looks may not tell an agy's home, whatever keeps them from it,
// before attn asks no more: its run is held back until then, and has to be seen.
const homeLooks = 5

// Observe reports the user's agys in terminals as runs. Print sessions and
// others with no terminal are counted as ignored, but an agy of any kind makes
// a conversation it opens one that two are on. ctx is the node's own, and must outlive
// the look: agy may be asked its version until ctx ends, over many looks.
func (a *Adapter) Observe(ctx context.Context) (harness.Observation, error) {
	nodes := ctx // which outlives this look, as its own below doesn't
	a.node.Store(&nodes)
	a.observing.Lock()
	defer a.observing.Unlock()
	ctx, cancel := context.WithTimeout(ctx, a.cfg.observeLimit)
	defer cancel()
	obs := harness.Observation{Path: a.found(ctx), Exits: map[string]model.Exit{}}
	a.look++
	listed, err := a.cfg.Processes()
	if err != nil {
		a.late = nil
		for _, p := range a.agys {
			p.gone, p.bare = false, false
			p.past.holds(a.cfg.Now())
		}
		return obs, fmt.Errorf("list the processes: %w", err)
	}
	ended, unread, all := a.follow(ctx, listed)
	obs.Skipped = unread
	a.lookAtAll(ctx, ended)
	a.meet(all)
	told := a.readAll(ctx)
	for _, key := range slices.Sorted(maps.Keys(a.agys)) {
		p := a.agys[key]
		switch {
		case !p.session():
			if !p.serves() && !p.away {
				obs.Ignored++
			}
			continue
		case p.heldBack():
			obs.Skipped++
			// It may have been on the board before attn started, which tells that by
			// another clock than its own.
			obs.Unseen = obs.Unseen || !p.proc.Start.After(a.began.Add(platform.StartSlack))
			continue
		case !p.gone || p.run == nil:
			run := a.runOf(p, told)
			p.run = &run
		}
		if p.gone && p.args.noServer {
			obs.Due = a.cfg.Now().Add(goneAgain)
		}
		run := *p.run
		run.Unsure = run.Unsure || p.gone
		obs.Runs = append(obs.Runs, run)
	}
	for _, p := range ended {
		if p.run == nil {
			continue
		}
		if exit := a.exitOf(ctx, p); exit != "" {
			obs.Exits[p.key] = exit
		}
	}
	shown := make([]string, 0, len(obs.Runs))
	for _, r := range obs.Runs {
		shown = append(shown, r.Conversation.SessionID)
	}
	a.onBoard.Store(&shown)
	// Last, as how an agy ended is asked but once, and this again at every look.
	a.use(ctx, obs.Runs)
	return obs, nil
}

// share is ctx for one kind of call in an observation.
func (a *Adapter) share(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, a.cfg.observeLimit/4)
}

// errNoArgs is that of a process that lives, on Linux, though its first thread has
// ended, or that is only starting or ending.
var errNoArgs = errors.New("its command line reads as empty")

// follow takes in listed, every process there is: it adds the user's agys that
// weren't there, and drops and returns those that have ended. unread counts the
// agys whose command line or terminal couldn't be read, an empty command line only
// from the second look in a row on. all says that it took in every agy there is.
func (a *Adapter) follow(ctx context.Context, listed []platform.Proc) (ended []*agy, unread int, all bool) {
	ctx, cancel := a.share(ctx)
	defer cancel()
	byPID := make(map[int]platform.Proc, len(listed))
	for _, proc := range listed {
		if proc.UID == a.cfg.UID && !proc.Dead {
			byPID[proc.PID] = proc
		}
	}
	maps.DeleteFunc(a.ran, func(pid int, _ program) bool { _, there := byPID[pid]; return !there })
	for key, p := range a.agys {
		home := p.args.home
		switch {
		case a.hasEnded(ctx, p, byPID):
			delete(a.agys, key)
			ended = append(ended, p)
		case p.args.home != home:
			if p.away { // what a look found of it was in that other home
				p.heldAt = time.Time{}
			}
			p.asked = 0
			a.lookHome(ctx, p)
		case p.untold != nil, p.foreign && !p.away: // agy makes a home that isn't there itself
			a.lookHome(ctx, p)
		}
	}
	passing, all := map[string]bool{}, true
	var why error
	var which int
	// A map's order is another each time, so it isn't always the same ones that
	// the time runs out for.
	for pid, proc := range byPID {
		key := node.ProcessKey(pid, proc.Start)
		if a.agys[key] != nil || !a.runsAgy(ctx, proc) {
			continue
		}
		argv, err := a.cfg.ProcArgs(pid)
		if err == nil && len(argv) == 0 {
			err, passing[key] = errNoArgs, true
		}
		if err == nil && (platform.TestAgent(argv) || saysVersion(argv)) {
			continue
		}
		p := &agy{key: key, proc: proc, args: readArgs(argv)}
		if err == nil {
			a.lookHome(ctx, p)
		}
		wasEmpty, was := a.passing[key]
		if err == nil && a.isPassing(ctx, proc, argv, byPID) {
			if passing[key] = false; !was {
				continue
			}
		}
		if err == nil {
			p.place, err = a.cfg.Locate(pid)
		}
		switch {
		case errors.Is(err, platform.ErrNoProcess):
		case errors.Is(err, errNoArgs) && !wasEmpty:
			all = false
		case err != nil && (!p.away || p.args.use == useSession):
			all = false
			unread++
			if why, which = err, pid; wasEmpty { // so the last look failed too, which may not have been noted
				a.unread.failed = max(a.unread.failed, 1)
			}
		default:
			a.agys[key] = p
		}
	}
	a.passing = passing
	for _, p := range a.agys {
		if why == nil && p.heldBack() {
			why, which = p.untold, p.proc.PID
		}
	}
	if why == nil {
		a.unread.note(a.cfg.Log, "every agy that runs", nil)
	} else {
		a.unread.note(a.cfg.Log, "every agy that runs", why, "pid", which)
	}
	return ended, unread, all
}

// hasEnded reports whether p has ended, by processes, your living ones by pid. Only
// the process table can say so, by p's pid and start: a look at its files or its
// program that finds no process never does. One that its parent hasn't collected
// has ended.
func (a *Adapter) hasEnded(ctx context.Context, p *agy, processes map[int]platform.Proc) bool {
	proc, there := processes[p.proc.PID]
	if !there {
		// One that couldn't be listed isn't in it either, so p is asked about.
		var err error
		switch proc, err = a.cfg.ProcInfo(p.proc.PID); {
		case errors.Is(err, platform.ErrNoProcess):
			was := p.gone || !a.endsBy(p.proc).IsZero()
			p.gone = true
			return was
		case err != nil:
			p.gone = false
			return false
		}
	}
	p.gone = false
	if proc.Dead || proc.Start.Sub(p.proc.Start).Abs() > platform.StartSlack {
		return true // or another process has its pid
	}
	if proc.Comm != p.proc.Comm && a.runsOther(ctx, proc) {
		return true
	}
	// It can start itself anew, with other arguments.
	if argv, err := a.cfg.ProcArgs(p.proc.PID); err == nil && len(argv) > 0 {
		p.args = readArgs(argv)
	}
	return false
}

// lookHome tells p's home from the one attn follows. While it can't, p is foreign, so
// that it gets no conversation it isn't seen on, but not away, so that it can still be
// a second agy on one.
func (a *Adapter) lookHome(ctx context.Context, p *agy) {
	if p.asked++; p.asked > homeLooks {
		p.untold = nil
		return
	}
	other, err := a.elsewhere(ctx, a.homes, p.args.home)
	p.foreign = other || err != nil
	p.away = other && !p.locked && p.opened == "" && len(p.held.open) == 0
	if p.untold = err; errors.Is(err, fs.ErrNotExist) {
		p.untold = nil
	}
}

// elsewhere reports whether home, which an agy's command line names, is another
// than the one attn follows, sharing neither agy's folder with it nor those of the
// locks and the databases in that: each can be a link to this one's. Such an agy is
// on no conversation of this one, as attn's own, which it asks for your usage, is on
// none, unless it is seen to hold one (lookAt). "" is none, or one not named by its
// full path, and passes for this one. in bounds the call.
func (a *Adapter) elsewhere(ctx context.Context, in *looks.Looks, home string) (bool, error) {
	if home == "" {
		return false, nil
	}
	return looks.Do(ctx, in, "home "+home, func() (bool, error) {
		for _, dir := range []string{"", stateDir, filepath.Join(stateDir, locksDir), filepath.Join(stateDir, stepsDir)} {
			its, err := a.cfg.Stat(filepath.Join(home, dir))
			if dir != "" && errors.Is(err, fs.ErrNotExist) {
				continue // agy hasn't made it yet, though it can have made the next
			}
			if err != nil {
				return false, err
			}
			ours, err := a.cfg.Stat(filepath.Join(a.cfg.Home, dir))
			switch {
			case errors.Is(err, fs.ErrNotExist):
			case err != nil:
				return false, err
			case os.SameFile(its, ours):
				return false, nil
			}
		}
		return true, nil
	})
}

// runsAgy reports whether proc is known to run agy: by its name, else by the
// file it runs.
func (a *Adapter) runsAgy(ctx context.Context, proc platform.Proc) bool {
	if isAgy(proc.Comm) {
		return true
	}
	ran, sure := a.programOf(ctx, proc)
	return sure && ran
}

// runsOther reports whether proc is known to run something else than agy.
func (a *Adapter) runsOther(ctx context.Context, proc platform.Proc) bool {
	if isAgy(proc.Comm) {
		return false
	}
	ran, sure := a.programOf(ctx, proc)
	return sure && !ran
}

// programOf reports whether the file proc runs is agy, asked once for each name
// the process has had. It isn't sure when that couldn't be told.
func (a *Adapter) programOf(ctx context.Context, proc platform.Proc) (agys, sure bool) {
	was := a.ran[proc.PID]
	if was.comm != proc.Comm || !was.start.Equal(proc.Start) {
		was = program{start: proc.Start, comm: proc.Comm}
	}
	if was.known || was.failed >= programLooks {
		return was.agy, was.known
	}
	path, err := looks.Do(ctx, a.programs, node.ProcessKey(proc.PID, proc.Start), func() (string, error) { return a.cfg.ProcExe(proc.PID) })
	if looks.Unanswered(err) || errors.Is(err, platform.ErrNoProcess) {
		return false, false
	}
	if err != nil {
		was.failed++
	} else {
		was.known, was.agy = true, agyFile.MatchString(filepath.Base(path))
	}
	a.ran[proc.PID] = was
	return was.agy, was.known
}

// isPassing reports whether proc is a child of another agy that may be gone at
// once: agy runs itself for a tenth of a second as it starts (seen on 1.6.3,
// Linux), and for the moment before it runs a command, the command's process is
// a copy of agy. One still there at the next look is an agy of its own.
func (a *Adapter) isPassing(ctx context.Context, proc platform.Proc, argv []string, processes map[int]platform.Proc) bool {
	parent, ok := processes[proc.PPID]
	if !ok || !a.runsAgy(ctx, parent) {
		return false
	}
	if readArgs(argv).conversation == "" {
		return true
	}
	its, err := a.cfg.ProcArgs(parent.PID)
	return err == nil && slices.Equal(its, argv)
}

// lookAtAll takes in what each agy holds open now, looked at in another order each
// time, as in follow, and what the logs say, those of the ones that have ended too.
func (a *Adapter) lookAtAll(ctx context.Context, ended []*agy) {
	found, began, locked := map[*agy]files{}, map[*agy]time.Time{}, map[string]bool{}
	in, cancel := a.share(ctx)
	defer cancel()
	for _, p := range a.agys {
		if p.gone {
			continue
		}
		began[p] = a.cfg.Now()
		got, err := looks.Do(in, a.files, p.key, func() (files, error) { return a.filesOf(p.proc.PID) })
		if !p.away || p.args.use == useSession { // attn's own can end meanwhile
			p.files.note(a.cfg.Log, "what an agy holds open", err, "pid", p.proc.PID)
		}
		if err != nil {
			p.failed, p.bare = p.failed+1, false
			continue
		}
		found[p] = got
		for _, id := range got.locks {
			locked[id] = true
		}
	}
	a.readLogs(ctx, found, ended)
	for _, p := range a.agys {
		got, ok := found[p]
		if !ok {
			p.held.log = a.logOf(p.held.log)
			continue
		}
		got.log = a.logOf(got.log)
		a.takes(p, got, began[p], locked)
	}
}

// logOf is what the logs say now of the one that was is of.
func (a *Adapter) logOf(was logRead) logRead {
	if now, ok := a.logs[was.name]; ok {
		return now
	}
	return was
}

// takes takes in got, what p was found to hold open by a look begun at began. locked
// says which conversations' locks any agy held.
func (a *Adapter) takes(p *agy, got files, began time.Time, locked map[string]bool) {
	last, was := p.heldAt, p.held
	p.failed, p.heldAt = 0, began
	got.dir = cmp.Or(got.dir, was.dir)
	p.unnamed = p.unnamed || got.log.shows == "" && len(got.locks)+len(got.open) > 0
	// Where its log doesn't tell, one it has newly open can be where it is now.
	moved := a.mute(got.log) && slices.ContainsFunc(got.open, func(id string) bool { return !slices.Contains(was.open, id) })
	p.bare = !p.bare && len(was.locks) > 0 && len(got.locks) == 0 && !got.showsOther(was.locks[0]) && !locked[was.locks[0]] && !moved
	if p.bare {
		got.locks, got.open = was.locks, sorted(append(got.open, was.open...))
	}
	p.held, p.locked = got, p.locked || len(got.locks) > 0
	if here := slices.Concat(got.locks, got.open); len(here) > 0 {
		p.had = here
	}
	p.away = p.away && len(got.locks) == 0 && len(got.open) == 0
	switch {
	case len(got.locks) > 0:
		p.opened = ""
	case len(got.open) == 1:
		p.opened = got.open[0]
	}
	p.see(last, a.cfg.Now(), a.look)
}

// showsOther reports whether f's log says that its agy shows another
// conversation than id.
func (f files) showsOther(id string) bool { return f.log.shows != "" && f.log.shows != id }

// agy's folders for what it keeps of its conversations, in its home, and the
// names of the files there.
const (
	stateDir  = "antigravity-cli"
	locksDir  = "presence"
	stepsDir  = "conversations"
	logDir    = "log"
	lockEnd   = ".lock"
	stepsEnd  = ".db"
	summaries = "conversation_summaries.db"
)

// filesOf looks at what pid holds open, its log only by name. It asks the volumes that
// hold the files, so it can hang (looks).
func (a *Adapter) filesOf(pid int) (files, error) {
	open, err := a.cfg.OpenFiles(pid)
	if err != nil {
		return files{}, err
	}
	in, err := a.folders()
	if err != nil {
		return files{}, err
	}
	var got files
	for _, f := range open {
		dir, name := filepath.Split(f.Path)
		id, isLock := strings.CutSuffix(name, lockEnd)
		if !isLock {
			id, _ = strings.CutSuffix(name, stepsEnd)
		}
		switch {
		case isLock && f.Write && conversationID.MatchString(id) && in(dir, locksDir):
			got.locks = append(got.locks, id)
		case strings.HasSuffix(name, stepsEnd) && conversationID.MatchString(id) && in(dir, stepsDir):
			got.open = append(got.open, id)
		case f.Write && logFile.MatchString(name) && in(dir, logDir):
			got.log.name = name
		}
	}
	got.locks, got.open = sorted(got.locks), sorted(got.open)
	if dir, err := a.cfg.ProcDir(pid); err == nil {
		got.dir = dir
	}
	return got, nil
}

// folders tells whether a path is one of agy's folders in its home, whatever
// links either goes through.
func (a *Adapter) folders() (func(dir, name string) bool, error) {
	named := map[string]fs.FileInfo{}
	for _, name := range []string{locksDir, stepsDir, logDir} {
		info, err := a.cfg.Stat(filepath.Join(a.cfg.Home, stateDir, name))
		switch {
		case errors.Is(err, fs.ErrNotExist): // agy hasn't made it
		case err != nil:
			return nil, err
		default:
			named[name] = info
		}
	}
	seen := map[string]fs.FileInfo{}
	return func(dir, name string) bool {
		want, ok := named[name]
		if !ok {
			return false
		}
		info, ok := seen[dir]
		if !ok {
			// One that can't be looked at isn't one of those that just were.
			info, _ = a.cfg.Stat(dir)
			seen[dir] = info
		}
		return info != nil && os.SameFile(info, want)
	}, nil
}

func sorted(ids []string) []string { return slices.Compact(slices.Sorted(slices.Values(ids))) }

// told is what one observation read of agy's databases: the summaries, or why
// they couldn't be read, and the steps of each conversation of theirs.
type told struct {
	family family
	err    error
	steps  map[string]conversation
}

// readAll reads the conversations the runs are on, and those of their
// subagents at work.
func (a *Adapter) readAll(ctx context.Context) told {
	ctx, cancel := a.share(ctx)
	defer cancel()
	got, was := told{steps: map[string]conversation{}}, a.late
	a.late = map[string]steps{}
	var ids, open, judged []string
	asks := map[string]wanted{}
	for _, p := range a.agys {
		id := p.conversation()
		if !p.session() || p.gone || id == "" {
			continue
		}
		ids, open = append(ids, id), append(open, p.held.open...)
		if why := a.blind(p); why == "" || why == unknownLast {
			judged, asks[id] = append(judged, id), wanted{p.stay(id), p.past.unsettled(), p.past.asks, p.past.over, was[id], a.cfg.Now()}
		}
	}
	if len(ids) == 0 {
		return got
	}
	got.family, got.err = looks.Do(ctx, a.reads, summaries, func() (family, error) {
		return a.db.summaries(ctx, filepath.Join(a.cfg.Home, stateDir, summaries), sorted(ids), sorted(open))
	})
	a.list.note(a.cfg.Log, "Antigravity's list of conversations", got.err)
	// In the order of a.agys, another each time, as follow's.
	for _, id := range judged {
		if _, done := got.steps[id]; !done {
			got.steps[id] = a.read(ctx, id, asks[id], got.family)
			s := got.steps[id].steps
			a.late[id] = steps{newest: s.newest, spoke: s.spoke, files: s.files, seen: asks[id].now}
		}
		for _, child := range got.family.under(id) {
			if _, done := got.steps[child.id]; !done {
				got.steps[child.id] = a.read(ctx, child.id, wanted{came: asks[id].came}, got.family)
			}
		}
	}
	return got
}

// failed is why conversation id, or one of its subagents', couldn't be read,
// nil where all were.
func (t told) failed(id string) error {
	err := t.steps[id].err
	for _, child := range t.family.under(id) {
		err = cmp.Or(err, t.steps[child.id].err)
	}
	return err
}

// read reads of conversation id's steps what of asks.
func (a *Adapter) read(ctx context.Context, id string, of wanted, in family) conversation {
	c := conversation{id: id}
	if row, ok := in.rows[id]; ok {
		c.row = &row
	}
	c.steps, c.err = looks.Do(ctx, a.reads, id, func() (steps, error) {
		return a.db.steps(ctx, a.stepsFile(id), of)
	})
	return c
}

func (a *Adapter) stepsFile(id string) string {
	return filepath.Join(a.cfg.Home, stateDir, stepsDir, id+stepsEnd)
}

// under is the subagents under conversation id, theirs included, by id.
func (f family) under(id string) []summary {
	var out []summary
	for _, key := range slices.Sorted(maps.Keys(f.rows)) {
		row := f.rows[key]
		up := row.parent
		for range maxDepth {
			if up == id || up == "" {
				break
			}
			up = f.rows[up].parent
		}
		if up == id && key != id {
			out = append(out, row)
		}
	}
	return out
}

// blind is why what p is doing can't be read from its conversation's steps, or
// "" when it can.
func (a *Adapter) blind(p *agy) string {
	id := p.conversation()
	switch {
	case p.heldAt.IsZero():
		return unknownFiles
	case p.failed > 1:
		return lastSeen(unknownFiles, p.heldAt)
	case p.failed > 0 && len(p.held.locks) > 0 && p.held.showsOther(p.held.locks[0]):
		return lastSeen(unknownFiles, p.heldAt) // it has gone elsewhere since
	case len(p.held.locks) > 1:
		return unknownMany
	case p.foreign && id == "":
		return unknownLog
	case len(p.held.locks) == 0 && (p.args.onServer || !p.args.noServer && a.serving()):
		return unknownServer
	case p.other != "":
		return p.other
	case len(p.held.locks) == 0 && (id != "" || len(p.held.open) > 0):
		return unknownUnheld
	case len(p.held.locks) > 0:
	case p.locked:
		return unknownLock
	case !p.held.log.whole:
		return unknownLog
	case p.args.goesOn && a.cfg.Now().Sub(p.proc.Start) < opensWithin:
		return unknownOpening
	}
	return ""
}

// lastSeen is why, with when it was last known otherwise.
func lastSeen(why string, at time.Time) string {
	if at.IsZero() {
		return why
	}
	return fmt.Sprintf("%s (last seen at %s)", why, at.Local().Format(time.TimeOnly))
}

// serving reports whether a shared server runs.
func (a *Adapter) serving() bool {
	for _, p := range a.agys {
		if p.serves() {
			return true
		}
	}
	return false
}

// runOf is p as a run, by what was read.
func (a *Adapter) runOf(p *agy, got told) node.Run {
	if run, same := a.asBefore(p, got); same {
		return run
	}
	id := p.conversation()
	run := node.Run{
		Key: p.key, Harness: ID, PID: p.proc.PID, StartedAt: p.proc.Start, Kind: model.KindInteractive,
		Cwd: textutil.Clean(p.held.dir, maxCwd), TTY: p.place.TTY, Terminal: p.place.App,
		Version: p.held.log.version, By: node.ByPoll,
		Unsure: p.failed > 0 || p.bare, // what it holds open is from an earlier look
	}
	var d doing
	switch why := a.blind(p); {
	case why != "":
		d = unknown(why)
		if why == unknownServer {
			id = ""
		}
	case id == "":
		d = doing{activity: model.ActivityNeedsYou, because: model.BecauseTurnDone, detail: detailTurnDone, since: p.proc.Start}
	default:
		d = a.judged(p, id, got, &run)
		failed := got.failed(id)
		p.steps.note(a.cfg.Log, "the conversation of an agy", failed, "pid", p.proc.PID)
		if p.past.doubt != "" || d.activity != model.ActivityUnknown || !looks.Unanswered(cmp.Or(failed, got.err)) {
			p.unread, p.readAt = 0, a.cfg.Now()
			break
		}
		if p.unread++; p.unread == 1 && p.run != nil && p.run.Conversation.SessionID == id {
			kept := *p.run
			kept.Unsure = true
			return kept
		}
		d = unknown(lastSeen(unknownRead, p.readAt))
	}
	run.Activity, run.Because, run.Detail, run.Pending, run.ChangedAt = d.activity, d.because, d.detail, d.pending, d.since
	run.Conversation.SessionID = id
	if row, ok := got.family.rows[id]; ok {
		run.Conversation.Title = textutil.Clean(row.title, maxTitle)
		run.Cwd = cmp.Or(run.Cwd, textutil.Clean(row.folder(), maxCwd))
	}
	return run
}

// judged is what p is doing in conversation id, whose lock it alone holds, by
// that conversation's steps and its subagents'. It sets run's background work.
func (a *Adapter) judged(p *agy, id string, got told, run *node.Run) doing {
	now, came := a.cfg.Now(), p.stay(id)
	if a.takeIn(p, id, got); p.past.doubt != "" {
		return unknown(p.past.doubt)
	}
	c := p.past.latest(p.past.live(got.steps[id]), now)
	d := judge(c, came, now)
	run.TurnAt = c.turnAt(came)
	switch {
	case d.waits():
		return d
	case got.err != nil:
		return unknown(unknownList)
	}
	var asks *doing
	unsure := ""
	if got.family.more {
		unsure = unknownAgents
	}
	for _, child := range got.family.under(id) {
		sub := p.past.live(got.steps[child.id])
		switch c, its := judgeAgent(sub, came, now); {
		case !its:
		case c.waits():
			asks = cmp.Or(asks, &c)
		case c.activity == model.ActivityUnknown && sub.noSteps() && d.because != model.BecauseTurnDone:
			// Nothing in it can wait, and only once the turn is over does it matter
			// whether it works.
		case c.activity == model.ActivityUnknown:
			unsure = cmp.Or(unsure, unknownAgent)
		case c.activity == model.ActivityRunning:
			run.Work.Subagents++
		}
	}
	switch {
	case asks != nil:
		return *asks
	case unsure != "" && (d.because != model.BecauseError || !c.steps.last.at.After(p.past.over)):
		// An error of its own needs you whatever they do. One from before another was gone
		// can be the other's.
		run.Work = model.WorkCounts{}
		return unknown(unsure)
	case d.because == model.BecauseError:
		run.Unsure = run.Unsure || unsure != "" || got.steps[id].mayWork(came)
	case d.because != model.BecauseTurnDone:
	case run.Work.Any():
		d.activity, d.because, d.detail, run.Background = model.ActivityRunning, "", detailBackground, true
	case got.steps[id].leftWork(came, now):
		run.ShellLeft = true
	default:
		run.Unsure = run.Unsure || got.steps[id].mayWork(came)
	}
	return d
}

// mayWork reports whether agy's list has something of c's run on since its agy came: a
// command its last turn left, or, as the list is late, only that turn.
func (c conversation) mayWork(came stay) bool {
	last := c.steps.last
	return c.row != nil && c.row.busy && last != nil && !came.maybeBefore(last.at)
}

// exitOf is how p, a run that has ended, went; "" where nothing says. An agy
// that ended in order, on a quit and a closed terminal alike, says so in its
// log. One that was killed doesn't, and leaves its database's WAL, unless
// another agy has the database open and takes the WAL away. Neither sign is
// enough alone: attn's own read can leave a WAL, and a later agy may word its
// end in another way.
func (a *Adapter) exitOf(ctx context.Context, p *agy) model.Exit {
	id, log := p.conversation(), a.logs[p.held.log.name]
	switch {
	case len(p.held.locks) == 0, !log.whole:
		return ""
	case log.quits:
		return model.ExitClosed
	}
	for _, q := range a.agys {
		if slices.Contains(q.on(), id) {
			return model.ExitVanished
		}
	}
	_, err := looks.Do(ctx, a.reads, "the end of "+id, func() (fs.FileInfo, error) { return a.cfg.Stat(a.stepsFile(id) + "-wal") })
	switch {
	case err == nil:
		return model.ExitVanished
	case errors.Is(err, fs.ErrNotExist):
		return model.ExitClosed
	}
	a.cfg.Log.Debug("can't tell how an agy ended", "pid", p.proc.PID, "err", cause(err))
	return ""
}
