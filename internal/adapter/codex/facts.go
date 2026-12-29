package codex

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"slices"
	"time"

	"github.com/samsar/attn/internal/gitcommit"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// factItems caps the names a fact lists, keeping the newest.
const factItems = 5

// Facts returns what thread q.SessionID says since q.Since: the first
// prompt, the last one
// and Codex's last words, whenever they came, and since then its tool calls,
// the files they changed and the commits they made. Nothing in a rollout
// names a pull request.
func (r *Reader) Facts(ctx context.Context, q node.FactsQuery) (_ model.Facts, err error) {
	out := model.Facts{
		SessionID: q.SessionID, Since: q.Since,
		ToolCalls: model.Fact{From: model.FromTranscript}, Files: model.Fact{From: model.FromTranscript}, Commits: model.Fact{From: model.FromTranscript},
	}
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
	w := factWalk{since: q.Since, cwd: h.own().meta.Cwd, out: &out}
	_, begun, err := h.back(ctx, h.newest(), w.take)
	if err != nil {
		return out, pathless(err)
	}
	if first, at, err := h.firstPrompt(); err != nil {
		return out, pathless(err)
	} else if first != "" {
		out.First = harness.PromptFact(first, at)
	}
	out.Partial = !w.passed && (!begun || h.cut || !h.own().readable())
	return out, nil
}

// factWalk gathers facts from a thread's lines, the last first.
type factWalk struct {
	since time.Time
	cwd   string
	out   *model.Facts
	// passed: the walk came to a line from before since.
	passed bool
	files  []string // each counted once
}

// take takes in l, and reports whether there is more to look for.
func (w *factWalk) take(l line) bool {
	w.passed = w.passed || (!l.at.IsZero() && l.at.Before(w.since))
	for i, r := range recordsOf(l, w.cwd, false).records {
		if r.Kind == model.RecordText && w.out.Words == nil {
			text := r.Text
			if r.Cut {
				text = recordsOf(l, w.cwd, true).parts[i][0].Text
			}
			w.out.Words = harness.WordsFact(text, r.At)
		}
		w.record(l, r)
	}
	return !w.passed || w.out.Prompt == nil || w.out.Words == nil
}

func (w *factWalk) record(l line, r model.Record) {
	if r.Kind == model.RecordPrompt && w.out.Prompt == nil {
		w.out.Prompt = harness.PromptFact(r.Text, r.At)
	}
	if w.passed || r.Kind != model.RecordTool {
		return
	}
	add(&w.out.ToolCalls, r.At)
	switch it := l.payload.Item; {
	case it.Type == itemEdit && !r.Tool.Result.Error:
		for _, path := range pathsOf(it, w.cwd) {
			if !slices.Contains(w.files, path) {
				w.files = append(w.files, path)
				add(&w.out.Files, r.At, path)
			}
		}
	case it.Type == itemCommand && !r.Tool.Result.Error:
		if message, commits := gitcommit.Message(scriptOf(it.Command)); commits {
			add(&w.out.Commits, r.At, cmp.Or(message, "(no message on its command line)"))
		}
	}
}

// add counts one more thing at at, naming it while there is room: the walk
// goes back, so the newest come first.
func add(f *model.Fact, at time.Time, names ...string) {
	f.Count++
	f.At = latest(f.At, at)
	if len(f.Items) < factItems {
		f.Items = append(f.Items, names...)
	}
}
