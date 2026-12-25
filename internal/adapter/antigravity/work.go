package antigravity

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/textutil"
)

// What runs behind a conversation's turns, as its transcript has it: the
// subagents it began, each a conversation whose own transcript says how it is
// doing, and the commands that went on once their call had returned. agy sends
// the agent a message as one of those ends, and one, as a conversation is opened
// again, that all there was has been stopped.

// maxWork caps the work listed, dropping the oldest that ended.
const maxWork = 50

// Why it can't be told how a piece of work is doing, its detail.
const (
	// earlierProcess is that of work whose end nothing will ever tell.
	earlierProcess = "an earlier process of its session began it"
	// mayTryAgain is a subagent's whose transcript ends the same way while agy tries
	// its model again and once it has given up.
	mayTryAgain = "its last reply failed, and agy may be trying again"
)

// allStopped is in agy's message that all work was stopped.
const allStopped = "All your subagents and background tasks have been stopped"

var (
	// begunAgent is where the result of a call that began subagents names one.
	begunAgent = regexp.MustCompile(`"conversationId":\s*"([0-9A-Za-z][0-9A-Za-z-]{0,127})"`)
	// exitCode is where a command's end says how it went.
	exitCode = regexp.MustCompile(`(?m)^Command exited with code (-?\d+)`)
)

// workLog gathers a conversation's work from its lines, in order.
type workLog struct {
	items []model.WorkItem // in the order they began
	// asked are the subagents that the last reply's calls are for, without their
	// ids, by the step that has the result.
	asked map[int64]model.WorkItem
	// stopped is when agy last said that all work was, that of the subagents
	// too.
	stopped time.Time
}

func (w workLog) clone() workLog {
	w.items, w.asked = slices.Clone(w.items), maps.Clone(w.asked)
	return w
}

func (w *workLog) take(l entry) {
	switch {
	case l.goesOn():
		w.asked = map[int64]model.WorkItem{}
		for i, c := range l.Calls {
			if c.Name == toolSubagent {
				a := c.arguments()
				w.asked[l.Step+1+int64(i)] = model.WorkItem{Kind: model.WorkSubagent, Type: textutil.Clean(a.name(), nameRunes), Label: oneLine(a.Prompt)}
			}
		}
	case l.Kind == lineMessage:
		if m, ok := messageIn(l.Content); ok {
			w.told(m, l.at)
		}
	case l.Status == wentBehind:
		if id := l.task(); id != "" {
			w.begin(model.WorkItem{ID: id, Kind: model.WorkShell, Label: oneLine(described(l.Content)), StartedAt: l.at})
		}
	default:
		it, ok := w.asked[l.Step]
		if !ok {
			return
		}
		for _, m := range begunAgent.FindAllStringSubmatch(l.Content, -1) {
			it.ID, it.StartedAt = strings.Clone(m[1]), l.at // cut from the line, it would keep all of that
			w.begin(it)
		}
	}
}

// agents are the conversations of the subagents in w.
func (w workLog) agents() []string {
	var out []string
	for _, it := range w.items {
		if it.Kind == model.WorkSubagent {
			out = append(out, it.ID)
		}
	}
	return out
}

func (a arguments) name() string {
	if a.Role != "" {
		return a.Role
	}
	return a.TypeName
}

// describing is where the result of a call that went to the background has the
// command.
var describing = regexp.MustCompile(`(?m)^Task Description: (.*)$`)

func described(content string) string {
	if m := describing.FindStringSubmatch(content); m != nil {
		return m[1]
	}
	return "command"
}

// begin adds it, in place of one of the same id: a command begun after a rewind
// can have the id of one taken back.
func (w *workLog) begin(it model.WorkItem) {
	w.items = slices.DeleteFunc(w.items, func(is model.WorkItem) bool { return is.ID == it.ID })
	it.Status = model.WorkRunning
	w.items = append(w.items, it)
}

// told takes in m, which came at at.
func (w *workLog) told(m mail, at time.Time) {
	all := m.from == fromAgy && strings.Contains(m.text, allStopped)
	if all {
		w.stopped = at
	}
	for i := range w.items {
		it := &w.items[i]
		switch {
		case it.Status != model.WorkRunning:
		case m.from == it.ID && it.Kind == model.WorkShell:
			it.Status, it.EndedAt = outcome(m.text), at
			if !m.sent.IsZero() && !m.sent.Before(it.StartedAt) && (at.IsZero() || !m.sent.After(at)) {
				it.EndedAt = m.sent // the agent hears of it once its reply is over
			}
		case all:
			it.Status, it.EndedAt = model.WorkStopped, at
		}
	}
}

// outcome is how a command ended, by the message that says it did.
func outcome(text string) model.WorkStatus {
	m := exitCode.FindStringSubmatch(text)
	switch {
	case m == nil:
		return model.WorkStopped
	case m[1] == "0":
		return model.WorkFinished
	}
	return model.WorkFailed
}

// Running counts the commands that run behind the turns of conversation
// q.SessionID, by what the look just made of it read. Its subagents are counted
// from agy's databases (judged), and agy starts no jobs.
func (t *transcripts) Running(q node.WorkQuery) (model.WorkCounts, []string) {
	t.mu.Lock()
	y := t.tallies[q.SessionID] // never changed once there
	t.mu.Unlock()
	var counts model.WorkCounts
	if !y.tells() {
		return counts, nil
	}
	for _, it := range y.work.items {
		if it.Kind == model.WorkShell && it.Status == model.WorkRunning && !it.StartedAt.Before(q.Since) {
			counts.Add(it.Kind)
		}
	}
	return counts, nil
}

// workLimit is how long the list of an agent's work may take, for as many files as
// it is in: the API client gives up on an answer that takes 10 s to begin.
const workLimit = 5 * time.Second

// Work lists what conversation q.SessionID started that runs, or ran, behind
// its turns, and what its subagents did, the last begun first, as far as could be
// read in time.
func (t *transcripts) Work(ctx context.Context, q node.WorkQuery) (model.Work, error) {
	ctx, cancel := context.WithTimeout(ctx, workLimit)
	defer cancel()
	out := model.Work{SessionID: q.SessionID, Items: []model.WorkItem{}}
	y, err := t.all(ctx, q.SessionID)
	if errors.Is(err, fs.ErrNotExist) {
		out.Missing = true
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.Partial = !y.whole || y.strange()
	w := walk{transcripts: t, since: q.Since, seen: map[string]bool{q.SessionID: true}}
	for next := []branch{{log: y.work}}; len(next) > 0; next = next[1:] {
		under, err := w.along(ctx, next[0])
		if err != nil {
			return out, err
		}
		next = append(next, under...)
	}
	out.Partial = out.Partial || w.more
	slices.SortStableFunc(w.items, func(a, b model.WorkItem) int { return b.StartedAt.Compare(a.StartedAt) })
	ended := 0
	for _, it := range w.items {
		if it.Status.Ended() {
			ended++
		}
		if it.Status.Ended() && ended > maxWork {
			out.Partial = true
			continue
		}
		out.Items = append(out.Items, it)
	}
	out.Running = model.CountRunning(out.Items)
	return out, nil
}

// all is conversation id's tally, read to its end unless it is very long or ctx
// ends first.
func (t *transcripts) all(ctx context.Context, id string) (tally, error) {
	var y tally
	for range tallyReads {
		var err error
		y, err = t.tallied(ctx, id, ask[tally])
		if errors.Is(err, context.DeadlineExceeded) && y.offset > 0 {
			y.whole = false // it may have grown since it was
			return y, nil
		}
		if err != nil || y.whole {
			return y, err
		}
	}
	return y, nil
}

// walk lists the work of a conversation, then that of its subagents, then of
// theirs, so that it is the deepest and the oldest that is left out.
type walk struct {
	*transcripts
	since time.Time
	seen  map[string]bool // the conversations walked
	items []model.WorkItem
	more  bool // there is more of it
}

// branch is the work of parent, "" for the conversation asked about: depth
// levels under that, and last stopped from above at stopped.
type branch struct {
	log     workLog
	parent  string
	depth   int
	stopped time.Time
}

// along adds the work of b, the last begun first, and returns what the
// subagents among it have.
func (w *walk) along(ctx context.Context, b branch) ([]branch, error) {
	above := b.stopped
	if b.log.stopped.After(above) {
		above = b.log.stopped
	}
	var under []branch
	for _, it := range slices.Backward(b.log.items) {
		it.Parent = b.parent
		if it.Status == model.WorkRunning && !it.StartedAt.After(b.stopped) {
			it.Status, it.EndedAt = model.WorkStopped, b.stopped
		}
		heard, failed := it.StartedAt, false
		if it.Kind == model.WorkSubagent {
			if w.seen[it.ID] {
				continue
			}
			if len(w.seen) > maxChildren {
				w.more = true
				continue
			}
			w.seen[it.ID] = true
			y, err := w.all(ctx, it.ID)
			if errors.Is(ctx.Err(), context.Canceled) {
				return nil, ctx.Err()
			}
			follow(&it, y, err)
			ranOut := errors.Is(err, context.DeadlineExceeded) || errors.Is(err, node.ErrBusy)
			w.more = w.more || ranOut || err == nil && (!y.whole || y.strange())
			if y.last.at.After(heard) {
				heard = y.last.at // it can have been given more to do
			}
			failed = y.last.failed()
			if b.depth < maxDepth {
				under = append(under, branch{log: y.work, parent: it.ID, depth: b.depth + 1, stopped: above})
			}
		} else {
			it.Readable = w.hasOutput(ctx, it.ID)
		}
		switch {
		case it.Status != model.WorkRunning:
		case heard.Before(w.since):
			it.Status, it.Detail = model.WorkUnknown, earlierProcess
		case failed:
			it.Status, it.Detail = model.WorkUnknown, mayTryAgain
		}
		w.items = append(w.items, it)
	}
	return under, nil
}

// follow sets how it, a subagent, is doing by y, its own tally, or unknown where
// the end of that couldn't be read. One that had ended before all was stopped
// stays as it was, and one given more to do since runs again.
func follow(it *model.WorkItem, y tally, err error) {
	if err != nil {
		it.Status = model.WorkUnknown
		return
	}
	it.Readable = true
	last := y.last
	switch {
	case !y.whole || y.strange():
		it.Status = model.WorkUnknown
		return
	case last.status == wentCanceled:
		it.Status = model.WorkStopped
	case last.kind == lineReply && !last.calls && !last.failed():
		it.Status = model.WorkFinished
	default:
		if last.at.After(it.EndedAt) {
			it.Status, it.EndedAt = model.WorkRunning, time.Time{}
		}
		return
	}
	it.EndedAt = last.at
}
