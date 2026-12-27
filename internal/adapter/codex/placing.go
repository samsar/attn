package codex

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/looks"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/terminal/locate"
)

// Nothing says which TUI shows a thread of the daemon: neither Codex, nor the
// thread's hooks, which have the environment of the pane that started the
// daemon. So a thread's terminal is named only where one TUI alone can be
// showing it, and else not at all.

// tui is what attn knows of a TUI but for the threads it runs.
type tui struct {
	// folder is the one it works in, terminalID the tab its environment names,
	// and place the terminal it runs in; each empty while unknown.
	folder, terminalID string
	place              locate.Place
	placed             bool // place was read
}

// meetTUI reads what p, a TUI, says of where it is; false for one that shows
// another home's threads, or another server's. Where its home can't be told from
// this one yet, that counts as a process now couldn't see.
func (a *Adapter) meetTUI(now *view, p process) (tui, bool) {
	if hasOption(p.args(), "--remote", "--cloud", "--env") {
		return tui{}, false
	}
	env, err := a.cfg.ProcEnv(p.pid)
	if err != nil {
		return tui{}, true // most often there is one home alone
	}
	getenv := func(name string) string {
		for _, kv := range env {
			if v, ok := strings.CutPrefix(kv, name+"="); ok {
				return v
			}
		}
		return ""
	}
	home := getenv(homeEnv)
	if userHome := getenv("HOME"); home == "" && userHome != "" {
		home = filepath.Join(userHome, ".codex")
	}
	if home != "" && !now.folders.same(home, a.cfg.Home) {
		if now.folders.maySame(home, a.cfg.Home) {
			now.skipped++
			now.unseen = true
		}
		return tui{}, false
	}
	return tui{terminalID: model.TerminalIDIn(getenv)}, true
}

// settle finds where p, a TUI, runs and works, until both are known.
func (a *Adapter) settle(ctx context.Context, now *view, p *process) {
	if !p.tui.placed {
		place, err := a.cfg.Locate(p.pid)
		if err != nil {
			a.cfg.Log.Debug("can't tell which terminal a Codex runs in", "pid", p.pid, "err", err)
		}
		p.tui.place, p.tui.placed = place, err == nil
	}
	what := "folder of " + p.key()
	if p.tui.folder != "" || !a.mayAsk(now, what) {
		return
	}
	dir, err := looks.Do(ctx, a.about, p.key(), func() (string, error) { return a.cfg.ProcDir(p.pid) })
	a.answered(now, what, p.key(), err)
	if err != nil && !errors.Is(err, platform.ErrNoProcess) {
		a.cfg.Log.Debug("can't tell which folder a Codex works in", "pid", p.pid, "err", err)
	}
	if dir != "" {
		p.tui.folder = folderIn(dir, p.args())
	}
}

// folderIn is the folder a TUI run in dir with args works in.
func folderIn(dir string, args []string) string {
	for _, a := range parse(args) {
		if (a.name == "-C" || a.name == "--cd") && len(a.values) == 1 {
			if filepath.IsAbs(a.values[0]) {
				return filepath.Clean(a.values[0])
			}
			return filepath.Join(dir, a.values[0])
		}
	}
	return dir
}

// embeds reports whether a TUI run with args is sure to run its own threads,
// so that one that runs none is only beginning.
func embeds(args []string) bool {
	return hasOption(args, noDaemon, "-p", "--profile", "--strict-config", "--dangerously-bypass-hook-trust")
}

func hasOption(args []string, names ...string) bool {
	return slices.ContainsFunc(parse(args), func(a arg) bool { return a.name != "" && slices.Contains(names, a.name) })
}

// resumes is the thread that a TUI run with args was told to go on with, ""
// for none or one it asked you to pick.
func resumes(args []string) string {
	if commandOf(args) != "resume" {
		return ""
	}
	for _, a := range parse(args) {
		if a.name == "" && threadID.MatchString(a.values[0]) {
			return a.values[0]
		}
	}
	return ""
}

// roams reports whether a TUI run with args began with a thread you chose in
// it, so that it can show any of the daemon's.
func roams(args []string) bool {
	command := commandOf(args)
	return command == "agents" || command == "fork" || command == "resume" && resumes(args) == ""
}

// openWithin is how long a TUI may take to open its first thread.
const openWithin = 15 * time.Second

// place returns the TUI that shows each thread of the daemon, for those where
// one alone can: the only one on the daemon in the thread's folder, where no
// other thread runs, or the one told to resume the thread, no other having been
// opened in that folder since. Either may have been left for another thread
// (/new), whose folder isn't known before its first prompt, so while one like
// that runs, a TUI is only sure to show a thread prompted since. One that still
// has the thread it opened as it began shows that, and no thread another was
// told to resume is anyone else's. Beside one where you chose the thread, a TUI
// is only sure to show what was open before that one began. And one that has
// gone may have been where a thread was shown, so another is only sure to show
// that once it is prompted again.
func (v view) place() map[string]process {
	tuis, threads, silent, idle := v.onDaemon()
	told := map[string]bool{}
	for _, p := range tuis {
		told[resumes(p.args())] = true
	}
	out := map[string]process{}
	for _, p := range tuis {
		if idle[p.pid] {
			continue
		}
		resumed := resumes(p.args())
		var here []heldThread
		others, unsure := false, false
		for _, t := range threads {
			cwd, resumedIn := v.cards[t.id].cwd, v.cards[resumed].cwd
			if !v.folders.same(cwd, p.tui.folder) && !v.folders.same(cwd, resumedIn) {
				unsure = unsure || v.folders.maySame(cwd, p.tui.folder) || v.folders.maySame(cwd, resumedIn)
				continue
			}
			here = append(here, t)
			others = others || (t.id != resumed && !told[t.id] && !t.since.Before(p.start))
		}
		if unsure {
			continue
		}
		var t heldThread
		opened := p.start
		switch i := slices.IndexFunc(here, func(t heldThread) bool { return t.id == resumed }); {
		case i >= 0 && !others:
			t = here[i]
		case len(here) == 1 && v.alone(p, tuis) && !told[here[0].id] && sureBeside(p, here[0], tuis):
			t = here[0]
			if left := v.left[t.id]; left.After(opened) {
				opened = left
			}
		default:
			continue
		}
		for _, s := range silent {
			if s.since.After(opened) {
				opened = s.since
			}
		}
		prompted := v.cards[t.id].status.Turn.Began.After(opened)
		first := opened.Equal(p.start) && (t.id == resumed || !t.since.Before(p.start))
		if _, taken := out[t.id]; !taken && (prompted || first) {
			out[t.id] = p
		}
	}
	return out
}

// partings notes when a TUI that the last look had, and this one hasn't, may
// have been what showed a thread of the daemon's.
func (v *view) partings(was view) {
	v.left = map[string]time.Time{}
	for _, r := range v.runs {
		t := r.thread
		if at, ok := was.left[t.id]; ok {
			v.left[t.id] = at
		}
		if !was.holds(t.id) {
			continue
		}
		for key, p := range was.procs {
			if _, lives := v.procs[key]; !lives && p.showsDaemons() && v.mayShow(p, t) {
				v.left[t.id] = v.at
			}
		}
	}
}

// mayShow reports whether p, a TUI on the daemon, could be what shows t.
func (v view) mayShow(p process, t heldThread) bool {
	cwd := v.cards[t.id].cwd
	return p.tui.folder == "" || cwd == "" || v.folders.maySame(p.tui.folder, cwd) ||
		resumes(p.args()) == t.id || roams(p.args()) && !t.since.Before(p.start)
}

// showsDaemons reports whether p is a TUI that shows the daemon's threads.
func (p process) showsDaemons() bool { return p.program == ProgramTUI && !p.own && !embeds(p.args()) }

// onDaemon are the TUIs that show the daemon's threads, the first to start
// first, its threads that are runs, and those of yours that have had no prompt
// yet, but for those that TUIs opened as they began, which say nothing of what
// the others show. Those TUIs are idle, by pid. So is one that could have opened
// either such a thread or one prompted since: it opened the one that came
// soonest after it began, and where that is the prompted one, the other may be
// what it went on to.
func (v view) onDaemon() (tuis []process, threads, silent []heldThread, idle map[int]bool) {
	for _, p := range v.procs {
		switch {
		case p.program == ProgramDaemon:
			silent = append(silent, slices.DeleteFunc(yours(p.threads), func(t heldThread) bool { return !t.silent })...)
		case p.showsDaemons():
			tuis = append(tuis, p)
		}
	}
	for _, r := range v.runs {
		if r.by.program == ProgramDaemon {
			threads = append(threads, r.thread)
		}
	}
	slices.SortFunc(tuis, func(p, q process) int { return cmp.Or(p.start.Compare(q.start), cmp.Compare(p.pid, q.pid)) })
	idle = map[int]bool{}
	var firsts []string
	var unsure []process
	for _, p := range tuis {
		if resumes(p.args()) != "" || roams(p.args()) {
			continue
		}
		var prompted time.Time // when the soonest was opened
		for _, t := range threads {
			if p.mayBegin(t) && v.folders.same(v.cards[t.id].cwd, p.tui.folder) && (prompted.IsZero() || t.since.Before(prompted)) {
				prompted = t.since
			}
		}
		for _, t := range silent {
			taken := slices.Contains(firsts, t.id)
			if !p.mayBegin(t) || !prompted.IsZero() && (taken || t.since.After(prompted)) {
				continue
			}
			idle[p.pid] = true
			if !taken {
				firsts = append(firsts, t.id)
				break
			}
		}
		if !idle[p.pid] {
			unsure = append(unsure, p)
		}
	}
	silent = slices.DeleteFunc(silent, func(t heldThread) bool { return slices.Contains(firsts, t.id) })
	for _, p := range unsure {
		idle[p.pid] = slices.ContainsFunc(silent, p.mayBegin)
	}
	return tuis, threads, silent, idle
}

// mayBegin reports whether t was opened when p, a TUI, would open its first.
func (p process) mayBegin(t heldThread) bool {
	took := t.since.Sub(p.start)
	return took >= 0 && took <= openWithin
}

// sureBeside reports whether none of the other TUIs, where you chose what they
// show, can have opened t rather than p: t was open before each began.
func sureBeside(p process, t heldThread, tuis []process) bool {
	return !slices.ContainsFunc(tuis, func(q process) bool {
		return q.pid != p.pid && roams(q.args()) && (!t.since.Before(q.start) || t.since.Before(p.start))
	})
}

// alone reports whether p is the only one of tuis in its folder. One whose
// folder isn't known could be in any.
func (v view) alone(p process, tuis []process) bool {
	return !slices.ContainsFunc(tuis, func(q process) bool {
		return q.pid != p.pid && (q.tui.folder == "" || v.folders.maySame(q.tui.folder, p.tui.folder))
	})
}

// folders compares folders within one look, asking about each once at most and
// only where their paths differ.
type folders struct {
	stat     func(path string) (fs.FileInfo, error)
	was, now map[string]folder // by path
}

// folder is what is at a path: nothing, for one without info, unless it is
// unsure, as where its volume is stalled and never answered.
type folder struct {
	info   fs.FileInfo
	unsure bool
}

// foldersAfter are the folders for one look, last being those of the one
// before.
func (a *Adapter) foldersAfter(ctx context.Context, last *folders) *folders {
	f := &folders{now: map[string]folder{}, stat: func(path string) (fs.FileInfo, error) {
		return looks.Do(ctx, a.dirs, path, func() (fs.FileInfo, error) { return a.cfg.Stat(path) })
	}}
	if last != nil {
		f.was = last.now
	}
	return f
}

// at is what is at path, as last known where that doesn't answer.
func (f *folders) at(path string) folder {
	if d, ok := f.now[path]; ok {
		return d
	}
	var d folder
	info, err := f.stat(path)
	switch last, met := f.was[path]; {
	case err == nil:
		d.info = info
	case looks.Unanswered(err) && met:
		d = last
	case looks.Unanswered(err):
		d.unsure = true
	}
	f.now[path] = d
	return d
}

// same reports whether a and b, either of which may be a link or spelled in
// another case, are sure to be one folder.
func (f *folders) same(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	x, y := f.at(a), f.at(b)
	return x.info != nil && y.info != nil && os.SameFile(x.info, y.info)
}

// maySame reports whether a and b are one folder, or couldn't be told apart.
func (f *folders) maySame(a, b string) bool {
	return f.same(a, b) || a != "" && b != "" && (f.at(a).unsure || f.at(b).unsure)
}

// trackDetached only retires a daemon thread we actually placed. A missing
// placement alone is ambiguous: another tab may still be showing it.
func (v *view) trackDetached(was view) {
	v.detached = map[string]time.Time{}
	for key, r := range v.runs {
		id := r.thread.id
		if r.by.program != ProgramDaemon || v.shown[id].pid != 0 {
			continue
		}
		since, waiting := was.detached[key]
		if !waiting {
			p, placed := was.shown[id]
			if !placed || was.runs[key].thread.id != id || !v.left[id].Equal(v.at) {
				continue
			}
			if _, alive := v.procs[p.key()]; alive {
				continue
			}
			since = v.at
		} else if v.cards[id].status.Turn.Began.After(since) {
			continue
		}
		possible := false
		for _, other := range v.procs {
			if other.showsDaemons() && v.mayShow(other, r.thread) {
				possible = true
				break
			}
		}
		if !possible {
			v.detached[key] = since
			if due := since.Add(agreeAfter); due.After(v.at) {
				v.wantBy(due)
			}
		}
	}
}
