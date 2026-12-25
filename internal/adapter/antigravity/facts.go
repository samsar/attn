package antigravity

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"slices"
	"time"

	"github.com/samsar/attn/internal/gitcommit"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

const (
	// factItems caps the names a fact lists, keeping the newest.
	factItems = 5
	// factRunes caps the prompt's text, and agy's words, in a fact.
	factRunes = 1000
)

// editTools are the tools that change a file (agy 1.6.4), whose Path names it.
var editTools = []string{"write_file", "edit_file"}

// Facts returns what conversation q.SessionID says since q.Since: the last
// prompt and agy's last words, whenever they came, and since then its tool
// calls, the files they changed and the commits they made. Nothing in a
// transcript names a pull request.
func (t *transcripts) Facts(ctx context.Context, q node.FactsQuery) (model.Facts, error) {
	none := model.Facts{
		SessionID: q.SessionID, Since: q.Since,
		ToolCalls: model.Fact{From: model.FromTranscript}, Files: model.Fact{From: model.FromTranscript}, Commits: model.Fact{From: model.FromTranscript},
	}
	out, err := ask(ctx, t, q.SessionID, func(ctx context.Context) (_ model.Facts, err error) {
		s, err := t.transcript(q.SessionID)
		if err != nil {
			return none, err
		}
		defer func() { err = errors.Join(err, s.Close()) }()
		h, err := s.head()
		if err != nil {
			return none, err
		}
		return s.facts(ctx, none, &recorder{conversation: q.SessionID, parent: h.parent, cwd: q.Cwd})
	})
	if errors.Is(err, fs.ErrNotExist) {
		none.Missing = true
		return none, nil
	}
	if err != nil {
		return none, err
	}
	return out, nil
}

// facts adds to out what s says, whose records o makes.
func (s *source) facts(ctx context.Context, out model.Facts, o *recorder) (model.Facts, error) {
	var lines []entry // the last first
	passed, prompt, words := false, false, false
	reached, err := s.live(ctx, cursor{offset: s.end, floor: noFloor}, func(l entry) bool {
		lines = append(lines, l)
		passed = passed || !l.at.IsZero() && l.at.Before(out.Since)
		prompt = prompt || o.asks(l)
		words = words || l.Kind == lineReply && l.Content != ""
		// A call can have its result, as another of its reply had, since then.
		return !l.goesOn() || !passed || !prompt || !words
	})
	if err != nil {
		return out, err
	}
	// The steps before a fork's first are another conversation's.
	begun := reached.offset == 0 && (len(lines) == 0 || lines[len(lines)-1].Step == 0)
	strange, err := s.strange(ctx, s.end)
	if err != nil {
		return out, err
	}
	out.Partial = !passed && !begun || strange
	for _, l := range slices.Backward(lines) {
		o.take(l)
	}
	var files []string // each counted once
	for i, r := range slices.Backward(o.records) {
		switch {
		case r.Kind == model.RecordPrompt && out.Prompt == nil:
			out.Prompt = &model.Fact{Text: cutRunes(r.Text, factRunes), At: r.At, From: model.FromTranscript}
		case r.Kind == model.RecordText && out.Words == nil:
			out.Words = &model.Fact{Text: cutRunes(r.Text, factRunes), At: r.At, From: model.FromTranscript}
		}
		if r.Kind != model.RecordTool {
			continue
		}
		at := r.At
		if over, ok := o.over[i]; ok {
			at = over // a reply is dated as it began, and its calls can end long after
		}
		if at.Before(out.Since) {
			continue
		}
		add(&out.ToolCalls, at)
		if r.Tool.Result == nil || r.Tool.Result.Error {
			continue
		}
		c := o.made[i]
		a := c.arguments()
		if slices.Contains(editTools, c.Name) && a.Path != "" {
			if path := relative(a.Path, o.cwd); !slices.Contains(files, path) {
				files = append(files, path)
				add(&out.Files, at, path)
			}
		}
		if c.Name == toolCommand {
			if message, commits := gitcommit.Message(a.CommandLine); commits {
				add(&out.Commits, at, cmp.Or(message, "(no message on its command line)"))
			}
		}
	}
	return out, nil
}

// add counts one more thing at at, naming it while there is room: the newest
// come first.
func add(f *model.Fact, at time.Time, names ...string) {
	f.Count++
	if at.After(f.At) {
		f.At = at
	}
	if len(f.Items) < factItems {
		f.Items = append(f.Items, names...)
	}
}
