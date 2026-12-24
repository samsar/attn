package local

import (
	"context"
	"strings"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// A run's background work is read from its transcript at every poll: the
// counts a card shows instead of "working in the background", and the
// claude --bg jobs its conversation started, which sit under it.

// jobKeyPrefix prefixes a background job's id in its run key.
const jobKeyPrefix = "bg:"

// readWork fills in each running run's background work counts and, for a
// background job no pane shows, sets StartedBy to the run whose
// conversation started it. runs come from one observation of w's harness.
// A run that already has Work (OpenCode reads it with the session) keeps
// it. Callers must not hold mu: it reads files.
func (w *watch) readWork(runs []node.Run) {
	jobs := map[string]int{} // job id -> index in runs
	for i, r := range runs {
		if id, ok := strings.CutPrefix(r.Key, jobKeyPrefix); ok && r.Kind == model.KindBackground && r.Pane.Key == "" {
			jobs[id] = i
		}
	}
	reads := func(r *node.Run) bool { return (r.Activity == model.ActivityRunning || len(jobs) > 0) && !r.Work.Any() }
	w.transcripts.KeepWork(countRuns(runs, reads))
	for i := range runs {
		r := &runs[i]
		if !reads(r) {
			continue
		}
		counts, started := w.transcripts.Running(node.WorkQuery{Harness: r.Harness, SessionID: r.Conversation.SessionID, Cwd: r.Cwd, Since: r.StartedAt})
		for _, id := range started {
			j, ok := jobs[id]
			if !ok || j == i {
				continue
			}
			runs[j].StartedBy = r.Key
			if runs[j].Activity == model.ActivityRunning {
				counts.Jobs++
			}
		}
		r.Work = counts
	}
}

func countRuns(runs []node.Run, match func(*node.Run) bool) int {
	n := 0
	for i := range runs {
		if match(&runs[i]) {
			n++
		}
	}
	return n
}

// wordBackground sets the detail of a run kept alive only by background
// work to that work ("2 subagents · 1 workflow"), when any was read.
func wordBackground(r *node.Run) {
	if r.Background && r.Work.Any() {
		r.Detail = r.Work.Words()
	}
}

// wordShellLeft appends what still runs after a finished turn, e.g.
// "turn done · 1 shell running", falling back to "a shell" when no work
// was read.
func wordShellLeft(r *node.Run) {
	running := "a shell"
	if r.Work.Any() {
		running = r.Work.Words()
	}
	r.Detail += " · " + running + " running"
}

// keepWorkLeft keeps ShellLeft (e.g. OpenCode's background subagents)
// only while the run's hooks still say its turn is done; any newer turn or
// ask clears it.
func keepWorkLeft(r *node.Run) {
	if r.Activity != model.ActivityNeedsYou || r.Because != model.BecauseTurnDone {
		r.ShellLeft = false
		return
	}
	r.ShellLeft = true
	wordShellLeft(r)
}

// shellLeftUnheard turns a run Claude records as running only for a shell
// command into a turn done with the shell running, for when no hook has
// said so: the daemon started after the turn ended, or hooks aren't
// installed. Claude records that state only while no turn runs. A harness whose
// record shows other work too (Rules.RecordsWork) is taken at its word.
func (w *watch) shellLeftUnheard(r *node.Run) {
	if w.rules.RecordsWork || !r.Background || r.Activity != model.ActivityRunning {
		return
	}
	r.Activity, r.Because, r.Detail, r.Pending, r.Background, r.ShellLeft = model.ActivityNeedsYou, model.BecauseTurnDone, detailTurnDone, model.Pending{}, false, true
	wordShellLeft(r)
}

// Work reads a conversation's background work through its harness.
func (n *Node) Work(ctx context.Context, q node.WorkQuery) (model.Work, error) {
	t, err := n.transcriptsOf(q.Harness)
	if err != nil {
		return model.Work{}, err
	}
	return t.Work(ctx, q)
}
