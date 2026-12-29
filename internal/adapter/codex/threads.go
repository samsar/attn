package codex

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/textutil"
)

const (
	// maxTitleRunes bounds a title, which the board and the CLI show as it is.
	maxTitleRunes = 200
	// maxDepth bounds the walk from a subagent to its root.
	maxDepth = 16
	// headBytes is how far into a rollout its first prompt is looked for:
	// what the model is told before it comes first.
	headBytes = 1 << 20
)

// Thread is one of Codex's conversations, or a subagent's.
type Thread struct {
	ID string
	// Parent is the thread a subagent was started by, and Root the
	// conversation it works for in the end, itself for any other thread.
	Parent, Root string
	Cwd          string
	// Title is the thread's name, else its first prompt's first line, else
	// its folder's name.
	Title string
	// Nickname is what Codex calls a subagent.
	Nickname string
	// Source is what started the thread: "cli" for a TUI that runs its own
	// threads, "vscode" for one whose threads the daemon runs, or an editor,
	// "exec" for codex exec; "" for a subagent.
	Source string
	Model  string
	// Version is of the Codex that wrote it.
	Version          string
	Archived         bool
	Created, Updated time.Time
}

// Listing is a home's threads, the last to change first.
type Listing struct {
	Threads []Thread
	// Skipped counts the rollouts, and folders of them, that couldn't be
	// read.
	Skipped int
	// NoIndex says why the rollouts themselves were read, which takes longer:
	// Codex's index is missing, or not of a form attn knows. "" when the index
	// was read.
	NoIndex string
}

// Threads lists the home's threads, but for those Codex starts for itself:
// its reviewer's, and those that keep its memories. It is node.ErrLocked
// when Codex holds its index locked.
func (r *Reader) Threads(ctx context.Context) (Listing, error) {
	threads, err := r.indexed(ctx)
	out := Listing{Threads: threads}
	if errors.Is(err, errNoIndex) {
		why := err.Error()
		out, err = r.listRollouts(ctx)
		out.NoIndex = why
	}
	if err != nil {
		return Listing{}, err
	}
	setRoots(out.Threads)
	slices.SortFunc(out.Threads, func(a, b Thread) int {
		return cmp.Or(b.Updated.Compare(a.Updated), strings.Compare(b.ID, a.ID))
	})
	return out, nil
}

// kind is who a thread is for: you (root), another thread (subagent), or
// Codex alone, as its reviewer's is.
type kind struct {
	root, subagent, reviewer bool
	source                   string // Thread.Source
	parent                   string // as its source names it
}

// kindOf reads what a thread records of what began it: threadSource, a word,
// and source, a word or an object.
func kindOf(threadSource string, source json.RawMessage) kind {
	var by struct {
		Subagent json.RawMessage `json:"subagent"`
		Internal json.RawMessage `json:"internal"`
	}
	word := stringOf(source)
	if word == "" && len(source) > 0 && !decode(source, &by) {
		word = string(source) // the index keeps a word without quotes
	}
	if threadSource == "guardian_review" {
		return kind{reviewer: true}
	}
	if threadSource == "memory_consolidation" || by.Internal != nil {
		return kind{}
	}
	if by.Subagent == nil {
		return kind{root: true, source: textutil.Clean(word, maxKindRunes)}
	}
	var spawn struct {
		By *struct {
			Parent string `json:"parent_thread_id"`
		} `json:"thread_spawn"`
	}
	if !decode(by.Subagent, &spawn) || spawn.By == nil {
		return kind{}
	}
	return kind{subagent: true, parent: spawn.By.Parent}
}

// titleOf is a thread's title, from its name, its first prompt and its
// folder.
func titleOf(name, prompt, cwd string) string {
	return cmp.Or(titleFrom(name, prompt), textutil.Clean(filepath.Base(cwd), maxTitleRunes))
}

// titleFrom is a thread's own title: its name, else its first prompt's first
// line; "" for neither.
func titleFrom(name, prompt string) string {
	if _, typed, ok := strings.Cut(prompt, promptMark); ok {
		prompt = typed
	}
	text, _ := textutil.Text(prompt, 0)
	line, _, _ := strings.Cut(text, "\n")
	return cmp.Or(textutil.Clean(name, maxTitleRunes), textutil.Clean(line, maxTitleRunes))
}

// setRoots sets each thread's root: its topmost ancestor, or as far up as
// the threads listed go.
func setRoots(threads []Thread) {
	parents := map[string]string{}
	for _, t := range threads {
		parents[t.ID] = t.Parent
	}
	for i := range threads {
		root := threads[i].ID
		for range maxDepth {
			if parents[root] == "" {
				break
			}
			root = parents[root]
		}
		threads[i].Root = root
	}
}

// listRollouts lists the threads by reading each one's rollout: its first
// line, its first prompt, and its last turn's model.
func (r *Reader) listRollouts(ctx context.Context) (Listing, error) {
	all, err := r.rollouts()
	if err != nil {
		return Listing{}, err
	}
	out := Listing{Skipped: all.unread}
	names, err := r.names()
	if err != nil {
		return out, err
	}
	for id := range all.byThread {
		t, ok, err := all.thread(ctx, id, names[id])
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		switch {
		case errors.Is(err, fs.ErrNotExist): // gone since it was listed
		case err != nil:
			out.Skipped++
		case ok:
			out.Threads = append(out.Threads, t)
		}
	}
	return out, nil
}

// thread reads thread id's own rollout; false for one Codex started for
// itself.
func (all rollouts) thread(ctx context.Context, id, name string) (_ Thread, _ bool, err error) {
	h, err := all.open(id)
	if err != nil {
		return Thread{}, false, err
	}
	defer func() { err = errors.Join(err, h.close()) }()
	own := h.own()
	m, k := own.meta, kindOf(own.meta.Thread, own.meta.Source)
	if !k.root && !k.subagent {
		return Thread{}, false, nil
	}
	prompt, _, err := h.firstPrompt()
	if err != nil {
		return Thread{}, false, err
	}
	model := ""
	_, _, err = h.back(ctx, h.newest(), func(l line) bool {
		if l.kind == typeTurnContext {
			model = l.payload.Model
		}
		return model == ""
	})
	if err != nil {
		return Thread{}, false, err
	}
	return Thread{
		ID: id, Parent: cmp.Or(m.Parent, k.parent), Cwd: m.Cwd, Title: titleOf(name, prompt, m.Cwd),
		Nickname: textutil.Clean(m.Nickname, nameRunes), Source: k.source, Model: textutil.Clean(model, nameRunes), Version: versionOf(m.Version),
		Archived: own.file.archived, Created: parseTime(m.Began), Updated: own.info.ModTime(),
	}, true, nil
}

// firstPrompt is the first thing you typed in the thread, or for a fork in
// the one it was forked from, and when; "" when it isn't near the beginning.
func (h *history) firstPrompt() (prompt string, at time.Time, err error) {
	oldest := 0
	for h.reach(oldest + 1) {
		oldest++
	}
	for i := oldest; i >= 0; i-- {
		p := h.parts[i]
		err := p.forward(p.base, func(start, stop int64) (bool, error) {
			l, ok, err := p.line(start, stop)
			if ok && l.kind == typeItem && p.theirs(l) && l.payload.Item.Type == itemPrompt {
				if len(answersOf(l.payload.Item)) == 0 {
					prompt, at = promptOf(l.payload.Item), l.at
				}
			}
			return prompt == "" && stop < min(p.end, headBytes), err
		})
		if err != nil || prompt != "" {
			return prompt, at, err
		}
	}
	return "", time.Time{}, nil
}

// names reads the names threads were given, by id, from
// session_index.jsonl: one is appended at each change, so the last counts.
func (r *Reader) names() (map[string]string, error) {
	names := map[string]string{}
	b, err := os.ReadFile(filepath.Join(r.home, "session_index.jsonl"))
	if errors.Is(err, fs.ErrNotExist) {
		return names, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the names of Codex's threads: %w", pathless(err))
	}
	for l := range strings.SplitSeq(string(b), "\n") {
		var named struct {
			ID   string `json:"id"`
			Name string `json:"thread_name"`
		}
		if decode([]byte(l), &named) && named.ID != "" {
			names[named.ID] = named.Name
		}
	}
	return names, nil
}
