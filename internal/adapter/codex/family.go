package codex

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// A conversation is its own thread and those that work for it: its subagents',
// at any depth, and its reviewers'. Each is a thread with a rollout of its own,
// whose first line names the conversation, and nothing lists them.

// origin is what a rollout's first line says of whose its thread is.
type origin struct {
	kind kind
	// root is the conversation's thread, and parent the one that began this.
	root, parent string
	// nickname is what Codex calls a subagent.
	nickname string
	began    time.Time
}

func originOf(m sessionMeta) origin {
	k := kindOf(m.Thread, m.Source)
	return origin{
		kind: k, root: m.Session, parent: cmp.Or(m.Parent, k.parent),
		nickname: textutil.Clean(m.Nickname, nameRunes), began: parseTime(m.Began),
	}
}

// origin reads whose f is, once: a rollout's first line never changes.
func (r *Reader) origin(f rolloutFile) (_ origin, err error) {
	r.originsMu.Lock()
	o, known := r.origins[f.id]
	r.originsMu.Unlock()
	if known {
		return o, nil
	}
	s, err := openStream(f.path)
	if errors.Is(err, errNotRegular) {
		return origin{}, errNoMeta
	}
	if err != nil {
		return origin{}, pathless(err)
	}
	defer func() { err = errors.Join(err, s.close()) }()
	first, err := firstLine(bufio.NewReader(s))
	if unread := (*fs.PathError)(nil); errors.As(err, &unread) {
		return origin{}, pathless(err)
	}
	m, ok := parseMeta(first)
	if err != nil || !ok {
		return origin{}, errNoMeta // or its compressed file is damaged
	}
	o = originOf(m)
	r.originsMu.Lock()
	const maxCodexOrigins = 1 << 14
	if _, exists := r.origins[f.id]; !exists && len(r.origins) >= maxCodexOrigins {
		for old := range r.origins {
			delete(r.origins, old)
			break
		}
	}
	r.origins[f.id] = o
	r.originsMu.Unlock()
	return o, nil
}

// versionAt is where a thread's id, a UUID, has its version.
const versionAt = 14

// kin is a rollout of a thread that works for a conversation.
type kin struct {
	rolloutFile
	origin
}

// family returns the rollouts among all of the threads that work for root, the
// first begun first, and whether any rollout has gone since all were listed,
// which may be another: moved, for one. So may any that couldn't be read, which
// the error is of: the rest are returned with it.
func (r *Reader) family(ctx context.Context, all rollouts, root string) (out []kin, gone bool, err error) {
	var unread error
	failed := 0
	for _, f := range all.byID {
		if f.thread == root || root[versionAt] == '7' && f.thread < root {
			continue // such ids are in the order made, and root was before its own
		}
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		o, err := r.origin(f)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			gone = true
		case errors.Is(err, errNoMeta): // still being written
		case err != nil:
			unread, failed = err, failed+1
		case o.root == root:
			out = append(out, kin{f, o})
		}
	}
	slices.SortFunc(out, func(a, b kin) int {
		return cmp.Or(strings.Compare(a.thread, b.thread), strings.Compare(a.id, b.id))
	})
	if failed > 0 {
		err = fmt.Errorf("%d of Codex's transcripts can't be read, and any may be a subagent's: %w", failed, unread)
	}
	return out, gone, err
}

// of returns thread's own rollouts, those it left at a revert too.
func (all rollouts) of(thread string) []rolloutFile {
	var own []rolloutFile
	for _, f := range all.byID {
		if f.thread == thread {
			own = append(own, f)
		}
	}
	slices.SortFunc(own, func(a, b rolloutFile) int { return strings.Compare(a.id, b.id) })
	return own
}

// used is what the responses in f used: what its thread had used by the last of
// them, less before, what it had before the first, since a fork counts on from
// its parent's. That is read where it isn't given, and returned where f's
// beginning can be.
func (f rolloutFile) used(ctx context.Context, before *tokens) (used tokens, _ *tokens, err error) {
	p, err := openPartWithin(ctx, f)
	if errors.Is(err, errNoMeta) {
		return used, before, nil
	}
	if err != nil {
		return used, before, pathless(err)
	}
	h := history{parts: []*part{p}}
	defer func() { err = errors.Join(err, h.close()) }()
	var last *usage
	_, _, err = h.back(ctx, h.newest(), func(l line) bool {
		last = l.usage(f.thread)
		return last == nil
	})
	if err != nil || last == nil {
		return used, before, pathless(err)
	}
	had := before
	if had == nil {
		if had, err = p.hadBefore(ctx); err != nil || had == nil {
			return used, nil, pathless(err)
		}
		if p.base == 0 {
			before = had
		}
	}
	used = last.SoFar
	used.add(*had, -1)
	return used, before, nil
}

// hadBefore is what p's thread had used before the first response in it that
// can be read; nil when it has none.
func (p *part) hadBefore(ctx context.Context) (*tokens, error) {
	var first *usage
	err := p.forward(p.base, func(start, stop int64) (bool, error) {
		l, _, err := p.line(start, stop)
		first = l.usage(p.file.thread)
		return first == nil, errors.Join(err, ctx.Err())
	})
	if err != nil || first == nil {
		return nil, err
	}
	had := first.SoFar
	had.add(first.Used, -1)
	return &had, nil
}

// spentLimit is how much of a look may go to what its sessions have spent,
// which it does without: the first has the rollouts of all their threads to
// find and read.
const spentLimit = 500 * time.Millisecond

// usedIn is what the responses in a rollout used, as last read from file.
type usedIn struct {
	file fs.FileInfo
	tokens
	// before is what its thread had used before them, once read: a rollout only
	// grows, so it stays.
	before *tokens
}

// readSpent reads into now what the rollouts of each session, and then those of
// the threads that work for it, say was used, as far as spentLimit allows: the
// rest is as was has it.
func (a *Adapter) readSpent(ctx context.Context, now *view, was view) {
	ctx, cancel := context.WithTimeout(ctx, spentLimit)
	defer cancel()
	now.families, now.used = map[string][]kin{}, map[string]usedIn{}
	for thread, c := range now.cards {
		if c.kind.root && !c.silent {
			now.families[thread] = was.families[thread]
			for _, f := range now.all.of(thread) {
				now.used[f.id] = f.usedSince(ctx, was.used[f.id])
			}
		}
	}
	for root := range now.families {
		family, _, err := a.read.family(ctx, now.all, root)
		if err != nil {
			a.cfg.Log.Debug("can't read whose some Codex rollouts are", "err", err)
		}
		if ctx.Err() == nil {
			now.families[root] = family
		}
		for _, k := range now.families[root] {
			now.used[k.id] = k.usedSince(ctx, was.used[k.id])
		}
	}
}

// usedSince is what the responses in f used, last while its file is as it was
// then or can't be read, or once ctx is over.
func (f rolloutFile) usedSince(ctx context.Context, last usedIn) usedIn {
	if ctx.Err() != nil {
		return last
	}
	info, err := f.stat()
	if err != nil || last.file != nil && sameFile(info, last.file) {
		return last
	}
	used, before, err := f.used(ctx, last.before)
	if err != nil {
		return last
	}
	if used == (tokens{}) {
		used = last.tokens // its last response is too far back to read
	}
	return usedIn{file: info, tokens: used, before: before}
}

// spent is what session, and the threads that work for it, have used.
func (v view) spent(session string) model.Spent {
	var sum tokens
	for _, f := range v.all.of(session) {
		sum.add(v.used[f.id].tokens, 1)
	}
	for _, k := range v.families[session] {
		sum.add(v.used[k.id].tokens, 1)
	}
	return model.Spent{
		Input: sum.fresh(), Output: max(sum.Output-sum.Reasoning, 0), Reasoning: sum.Reasoning,
		CacheRead: sum.CacheRead, CacheWrite: sum.CacheWrite,
	}
}
