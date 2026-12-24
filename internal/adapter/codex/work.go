package codex

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/textutil"
)

// A thread's background work is the subagents it started, each a thread
// whose own rollout says how it is doing, and the commands it left running
// as a call returned or its turn ended. Codex writes a command only once it
// ends, so one still running is known by the script that ran it: a command
// written out there, whose call has returned, and which hasn't ended since.
// That misses one a script put together, and takes one it never came to for
// running: whether anything runs it, Codex's processes tell (background.go).

// maxWork caps the work listed, dropping the oldest that ended.
const maxWork = 50

// earlierProcess is the detail of work whose end nothing will ever tell.
const earlierProcess = "an earlier process of its session began it"

// Work lists what thread q.SessionID started that runs behind its turns, the
// last begun first, and its subagents' own subagents. A command of a
// subagent's is its thread's.
func (r *Reader) Work(ctx context.Context, q node.WorkQuery) (_ model.Work, err error) {
	out := model.Work{SessionID: q.SessionID, Items: []model.WorkItem{}}
	all, err := r.rollouts()
	if err != nil {
		return out, err
	}
	h, err := all.open(q.SessionID)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errNoMeta) {
		out.Missing = true
		return out, nil
	}
	if err != nil {
		return out, pathless(err)
	}
	defer func() { err = errors.Join(err, h.close()) }()
	var lines []line // the last first
	stopped, begun, err := h.back(ctx, h.newest(), func(l line) bool {
		if l.inherited {
			return false // its parent's work, not its own
		}
		lines = append(lines, l)
		return true
	})
	if err != nil {
		return out, pathless(err)
	}
	out.Partial = h.missedOwn(stopped, begun)
	var w workLog
	for _, l := range slices.Backward(lines) {
		w.take(l)
	}
	if err := r.nest(ctx, all, &w, q.SessionID); err != nil {
		return out, pathless(err)
	}
	ended := 0
	for _, it := range slices.Backward(w.list()) {
		if it.Kind == model.WorkSubagent {
			all.follow(ctx, &it)
			if err := ctx.Err(); err != nil {
				return out, err
			}
		}
		if it.Status == model.WorkRunning && it.StartedAt.Before(q.Since) {
			it.Status, it.Detail = model.WorkUnknown, earlierProcess
		}
		if it.Status.Ended() {
			ended++
		}
		if !it.Status.Ended() || ended <= maxWork {
			out.Items = append(out.Items, it)
		}
	}
	out.Running = model.CountRunning(out.Items)
	return out, nil
}

// nest adds to w the subagents that thread's own subagents started.
func (r *Reader) nest(ctx context.Context, all rollouts, w *workLog, thread string) error {
	family, _, err := r.family(ctx, all, thread)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		r.log.Debug("can't read whose some Codex rollouts are", "err", err)
	}
	for _, k := range family {
		if !k.kind.subagent || k.parent == thread || all.byThread[k.thread].id != k.id {
			continue
		}
		var c card
		if err := all.introduce(k.thread, &c); err != nil {
			continue // gone, or damaged: as a subagent nothing told of
		}
		w.items = append(w.items, model.WorkItem{
			ID: k.thread, Kind: model.WorkSubagent, Parent: k.parent, Type: k.nickname,
			Label: cmp.Or(oneLine(c.prompt), "subagent"), StartedAt: k.began,
		})
	}
	return nil
}

// follow sets how it, a subagent, is doing, from its own thread: unknown
// when that is gone or can't be read.
func (all rollouts) follow(ctx context.Context, it *model.WorkItem) {
	s, err := all.status(ctx, it.ID)
	if err != nil || s.Missing {
		it.Status = model.WorkUnknown
		return
	}
	it.Readable = true
	it.EndedAt = s.Turn.Ended
	switch s.Turn.Outcome {
	case OutcomeDone:
		it.Status = model.WorkFinished
	case OutcomeFailed:
		it.Status = model.WorkFailed
	case OutcomeInterrupted:
		it.Status = model.WorkStopped
	default:
		// It may have been given more to do since it was started.
		it.Status, it.StartedAt = model.WorkRunning, latest(it.StartedAt, s.Turn.Began)
	}
}

// workLog gathers the work of a thread from its lines, in order.
type workLog struct {
	turn  string // the one the lines are in
	over  map[string]bool
	begun []command // in order
	items []model.WorkItem
}

func (w workLog) clone() workLog {
	w.over, w.begun, w.items = maps.Clone(w.over), slices.Clone(w.begun), slices.Clone(w.items)
	return w
}

// command is one a script ran, that hasn't ended.
type command struct {
	call       string
	nth        int // of its call's
	turn, text string
	at         time.Time
	returned   bool
}

func (c command) id() string { return c.call + "-" + strconv.Itoa(c.nth) }

// behind reports whether c runs behind its turn, if it runs: until its call
// returns, or its turn ends, a command is what the turn is doing.
func (w workLog) behind(c command) bool { return c.returned || w.over[c.turn] }

func (w *workLog) take(l line) {
	p := l.payload
	switch l.kind {
	case typeTurnStarted:
		w.turn = p.TurnID
	case typeTurnComplete, typeTurnAborted:
		if w.over == nil {
			w.over = map[string]bool{}
		}
		w.over[p.TurnID] = true
	case typeCall, typeScript:
		for i, text := range commandsOf(p) {
			w.begun = append(w.begun, command{call: p.CallID, nth: i, turn: w.turn, text: text, at: l.at})
		}
	case typeCallOutput, typeScriptOutput:
		for i := range w.begun {
			w.begun[i].returned = w.begun[i].returned || w.begun[i].call == p.CallID
		}
	case typeItem:
		w.item(l)
	}
}

func (w *workLog) item(l line) {
	it := l.payload.Item
	began := cmp.Or(fromMillis(l.payload.StartedAt), l.at)
	switch {
	case it.Type == itemCommand:
		w.ended(l.payload.TurnID, scriptOf(it.Command))
		if status, ok := commandStatus(it.Status); ok && w.over[l.payload.TurnID] {
			w.items = append(w.items, model.WorkItem{
				ID: it.ID, Kind: model.WorkShell, Label: oneLine(scriptOf(it.Command)), Status: status, Readable: true,
				StartedAt: began, EndedAt: cmp.Or(fromMillis(l.payload.CompletedAt), l.at),
			})
		}
	case it.Type == itemAgents && it.Tool == toolSpawn:
		for _, a := range it.Agents {
			w.subagent(a.Thread, a.Nickname, it.Prompt, began)
		}
	case it.Type == itemAgent && it.Kind == "started":
		w.subagent(it.AgentThread, "", it.AgentPath, began)
	}
}

// subagent adds the subagent whose thread is given, once.
func (w *workLog) subagent(thread, nickname, label string, began time.Time) {
	known := slices.ContainsFunc(w.items, func(it model.WorkItem) bool { return it.ID == thread })
	if known || !threadID.MatchString(thread) {
		return
	}
	w.items = append(w.items, model.WorkItem{
		ID: thread, Kind: model.WorkSubagent, Type: textutil.Clean(nickname, nameRunes), Label: oneLine(label), StartedAt: began,
	})
}

// ended takes the command text that turn began out of those running.
func (w *workLog) ended(turn, text string) {
	i := slices.IndexFunc(w.begun, func(c command) bool {
		return c.text == text && (c.turn == turn || c.turn == "")
	})
	if i >= 0 {
		w.begun = slices.Delete(w.begun, i, i+1)
	}
}

// list is all the work, in the order it began.
func (w *workLog) list() []model.WorkItem {
	for _, c := range w.begun {
		if w.behind(c) {
			w.items = append(w.items, model.WorkItem{ID: c.id(), Kind: model.WorkShell, Label: oneLine(c.text), Status: model.WorkRunning, StartedAt: c.at})
		}
	}
	slices.SortStableFunc(w.items, func(a, b model.WorkItem) int { return a.StartedAt.Compare(b.StartedAt) })
	return w.items
}

// commandStatus is how a command ended; false for one that never ran.
func commandStatus(status string) (model.WorkStatus, bool) {
	switch status {
	case "completed":
		return model.WorkFinished, true
	case statusFailed:
		return model.WorkFailed, true
	}
	return "", false
}

// toolCommand runs a shell command, and returns before it ends if that
// takes long.
const toolCommand = "exec_command"

// patchCommand is a shell command that Codex takes for a patch: it never
// runs it, and writes a file change of it instead.
var patchCommand = regexp.MustCompile(`^\s*(?:cd\s[^\n]*&&\s*)?apply_?patch\s*<<`)

// commandsOf is the shell commands a call runs, as far as it writes them
// out.
func commandsOf(p payload) []string {
	return slices.DeleteFunc(writtenOut(p), patchCommand.MatchString)
}

func writtenOut(p payload) []string {
	switch p.Name {
	case toolCommand:
		var args struct {
			Command string `json:"cmd"`
		}
		if decode([]byte(p.Arguments), &args) && args.Command != "" {
			return []string{args.Command}
		}
	case scriptTool:
		var texts []string
		for i, args := range strings.Split(p.Input, scriptCall+toolCommand+"(") {
			if text, ok := literal(args, commandKey); ok && i > 0 {
				texts = append(texts, text)
			}
		}
		return texts
	}
	return nil
}
