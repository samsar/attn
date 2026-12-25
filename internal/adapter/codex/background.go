package codex

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/samsar/attn/internal/looks"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
)

// What runs behind a session's turn, at each look: the subagents whose
// threads its process holds, by their rollouts, and the commands its rollout
// says it began, as far as the process has a child for each.

// startSlack is how much before its line a command's process may have begun:
// Codex writes the call as it runs it.
const startSlack = 500 * time.Millisecond

// threadVar holds, in the environment of each command, the thread it is of.
// Codex gives it to nothing else that it runs for long: its MCP servers, its own
// helpers and your hooks go without.
const threadVar = "CODEX_THREAD_ID"

// child is a process that Codex's has begun.
type child struct {
	pid   int
	start time.Time
	// thread is whose command it is, "" where its environment can't be read, as
	// that of Apple's own programs on macOS; argv, where that can be, then says
	// which command it runs.
	thread string
	argv   []string
}

// readChildren has p's children be those of found, the processes it has begun,
// that may be commands, the first begun first. One that doesn't answer, or isn't
// asked, stays as it was.
func (a *Adapter) readChildren(ctx context.Context, now *view, p *process, found []platform.Proc) {
	var out []child
	for _, f := range found {
		var c *child
		key, err := node.ProcessKey(f.PID, f.Start), looks.ErrStuck
		if what := "command of " + key; a.mayAsk(now, what) {
			c, err = looks.Do(ctx, a.begun, key, func() (*child, error) { return a.childOf(f), nil })
			a.answered(now, what, p.key(), err)
		}
		if err != nil {
			i := slices.IndexFunc(p.children, func(c child) bool {
				return c.pid == f.PID && c.start.Sub(f.Start).Abs() <= platform.StartSlack
			})
			if i >= 0 {
				c = &p.children[i]
			}
		}
		if c != nil {
			out = append(out, *c)
		}
	}
	slices.SortStableFunc(out, func(a, b child) int { return a.start.Compare(b.start) })
	p.children = out
}

// childOf is p as a command, nil for one that isn't, or can't be told to be.
func (a *Adapter) childOf(p platform.Proc) *child {
	thread, err := a.cfg.ProcVar(p.PID, threadVar)
	if err == nil && thread == "" {
		return nil
	}
	argv, unread := a.cfg.ProcArgs(p.PID)
	if err != nil && unread != nil {
		return nil
	}
	return &child{pid: p.PID, start: p.Start, thread: thread, argv: argv}
}

// runs reports whether argv is that of a process that runs text: the shell
// given it, or the program that shell became for its last command, which may
// have come to a script's interpreter in turn.
func runs(argv []string, text string) bool {
	if slices.ContainsFunc(argv, func(arg string) bool { return arg == text || strings.HasSuffix(arg, "\n"+text) }) {
		return true
	}
	words := wordsIn(text)
	said := func(word string) bool { return slices.Contains(words, word) }
	for i := range argv[:min(len(argv), 3)] { // an interpreter, and its one option
		program := argv[i]
		if i > 0 && !strings.Contains(program, "/") {
			continue
		}
		if (said(program) || said(filepath.Base(program))) &&
			!slices.ContainsFunc(wordsIn(strings.Join(argv[i+1:], " ")), func(word string) bool { return !said(word) }) {
			return true
		}
	}
	return false
}

// wordsIn are the words of a shell command, its quotes and operators left out.
func wordsIn(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune("'\"`\\;|&()<>{}", r) })
}

// commands are those a thread's process began, as its rollout has them up to
// end: a look reads on from where the last one stopped.
type commands struct {
	rollout string
	end     int64
	log     workLog
}

// commands reads on from last the commands thread began since since.
func (all rollouts) commands(ctx context.Context, thread string, since time.Time, last commands) (_ commands, err error) {
	h, err := all.open(thread)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errNoMeta) {
		return commands{}, nil
	}
	if err != nil {
		return commands{}, pathless(err)
	}
	defer func() { err = errors.Join(err, h.close()) }()
	own := h.own()
	now := commands{rollout: own.file.id, end: own.end}
	goesOn := last.rollout == now.rollout && last.end <= now.end && now.end-last.end <= scanBytes
	if goesOn {
		if goesOn, err = own.startsLine(last.end); err != nil {
			return commands{}, pathless(err)
		}
	}
	if goesOn {
		now.log = last.log.clone()
		err = own.forward(last.end, func(start, stop int64) (bool, error) {
			l, ok, err := own.line(start, stop)
			if ok && own.theirs(l) {
				now.log.take(l)
			}
			return true, errors.Join(err, ctx.Err())
		})
		return now, pathless(err)
	}
	var lines []line // the last first
	_, _, err = h.back(ctx, h.newest(), func(l line) bool {
		if l.inherited || l.at.Before(since) {
			return false
		}
		lines = append(lines, l)
		return true
	})
	for _, l := range slices.Backward(lines) {
		now.log.take(l)
	}
	return now, pathless(err)
}

// running are the ids of the commands that p's threads left running behind their
// turns, by thread. Each child of p, the last begun first, is taken for the last
// command begun before it that its argv says it runs, and any other child then
// for the last one of its thread: a variable or a program of its own can change
// the words.
func (v view) running(p process) map[string]map[string]bool {
	type begun struct {
		command
		thread string
		behind bool
	}
	var left []begun
	for _, t := range p.threads {
		w := v.cards[t.id].commands.log
		for _, c := range w.begun {
			if !c.at.Before(t.since) {
				left = append(left, begun{c, t.id, w.behind(c)})
			}
		}
	}
	slices.SortStableFunc(left, func(a, b begun) int { return b.at.Compare(a.at) })
	ids := map[string]map[string]bool{}
	take := func(ch child, is func(begun) bool) bool {
		i := slices.IndexFunc(left, func(c begun) bool { return !c.at.After(ch.start.Add(startSlack)) && is(c) })
		if i < 0 {
			return false
		}
		if c := left[i]; c.behind {
			if ids[c.thread] == nil {
				ids[c.thread] = map[string]bool{}
			}
			ids[c.thread][c.id()] = true
		}
		left = slices.Delete(left, i, i+1)
		return true
	}
	var others []child // the last begun first
	for _, ch := range slices.Backward(p.children) {
		if !take(ch, func(c begun) bool { return (ch.thread == "" || ch.thread == c.thread) && runs(ch.argv, c.text) }) {
			others = append(others, ch)
		}
	}
	for _, ch := range others {
		take(ch, func(c begun) bool { return ch.thread == c.thread })
	}
	return ids
}

// work counts what runs behind r's turn. A TUI that runs its own threads can run
// others of yours beside the one it shows, as one you left with a /new or
// another of codex agents, and all of them end with it: they and what runs behind
// them count too. So do the subagents of each, and the commands that one of those
// left running, its own turn over or not.
func (v view) work(r sighting) model.WorkCounts {
	var n model.WorkCounts
	mine := map[string]bool{r.thread.id: true}
	if r.by.program == ProgramTUI {
		for _, t := range yours(r.by.threads) {
			mine[t.id] = true
		}
	}
	helps := func(c card) bool { return c.kind.subagent && mine[c.root] }
	for id, left := range v.running(r.by) {
		if mine[id] || helps(v.cards[id]) {
			n.Shells += len(left)
		}
	}
	for _, t := range r.by.threads {
		switch c := v.cards[t.id]; {
		case !c.midTurn(t.since):
		case helps(c):
			n.Subagents++
		case mine[t.id] && t.id != r.thread.id:
			n.Sessions++
		}
	}
	return n
}

// unsure reports whether the look couldn't see all that r's process runs of its
// own, or r itself.
func (v view) unsure(r sighting) bool {
	return !r.seen() || !r.by.unseen.IsZero() ||
		r.by.program == ProgramTUI && slices.ContainsFunc(r.by.threads, func(t heldThread) bool { return !v.cards[t.id].unread.IsZero() })
}

// midTurn reports whether the thread, opened at opened, is in a turn: one that
// goes on, not one cut short with an earlier process. One with no rollout has had
// none.
func (c card) midTurn(opened time.Time) bool {
	return c.file != nil && c.status.open() && !c.status.Turn.unfinished(c.file, opened)
}

// settle takes out of w, the work of session as its rollouts have it, the
// commands that no process ran at the look: a script never came to them.
func (v view) settle(w *model.Work, session string) {
	for _, r := range v.runs {
		if r.thread.id != session {
			continue
		}
		known, running := map[string]bool{}, v.running(r.by)[session]
		for _, c := range v.cards[session].commands.log.begun {
			known[c.id()] = true
		}
		w.Items = slices.DeleteFunc(w.Items, func(it model.WorkItem) bool {
			return it.Kind == model.WorkShell && it.Status == model.WorkRunning && known[it.ID] && !running[it.ID]
		})
		w.Running = model.CountRunning(w.Items)
	}
}
