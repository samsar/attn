package antigravity

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"slices"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/textutil"
)

const (
	// minTallies is how many conversations' tallies are kept, the least
	// recently read going first, and maxTallies how many where the last look
	// or this one used that many: 64 agents with all the subagents a look
	// reads.
	minTallies = 256
	maxTallies = 4096
	// tallyBytes caps what one read adds to a tally, so that a look at a long
	// conversation takes no longer than another; the next reads on.
	tallyBytes = 4 << 20
	// tallyReads is how often the view of an agent's work reads on for all of it.
	tallyReads = 64
)

// tally is what attn keeps of a conversation from its transcript, read as far
// as that has grown. It is a value: a read that comes to nothing leaves the one
// before as it was.
type tally struct {
	file   uint64 // its inode
	offset int64
	// size and changed are what the file was as it was read.
	size    int64
	changed time.Time
	// whole says that all there was has been read, and once that it had been
	// at some time.
	whole, once bool
	used        uint64 // when, by transcripts.uses
	opened      uint64 // as which of transcripts.opens the read that made it began

	model string // of the last reply
	// context is what the last response read, zero after a compaction until
	// the next.
	context int64
	spent   model.Spent
	counted recent

	work workLog
	last ending
	// odd is how many lines came last that attn can't make out, and known whether it
	// could any.
	odd   int64
	known bool
}

// ending is a transcript's last line, which tells how a subagent is doing.
type ending struct {
	at           time.Time
	kind, status string
	calls        bool // whether it has any
}

// failed reports whether e says that a reply went wrong. agy may be trying again.
func (e ending) failed() bool {
	return e.kind == lineError || e.kind == lineReply && e.status == wentWrong
}

// tells reports whether y says what its conversation uses, and what runs: once all
// of it has been read, and while attn can make out what comes.
func (y tally) tells() bool { return y.once && !y.strange() }

// strange reports whether attn can't make out what came last.
func (y tally) strange() bool { return writtenAnew(y.odd, y.known) }

// has reports whether y has all there is of the file that info is of.
func (y tally) has(info fs.FileInfo) bool {
	_, inode, _ := platform.FileID(info)
	return y.whole && y.file == inode && y.size == info.Size() && y.changed.Equal(info.ModTime())
}

// on is y with what s has since, as far as tallyBytes and the time go.
func (y tally) on(ctx context.Context, s *source) (tally, error) {
	same, err := s.startsLine(y.offset)
	if err != nil {
		return y, err
	}
	if !same || y.file != s.inode {
		y = tally{file: s.inode}
	}
	y.size, y.changed = s.size, s.changed
	y.work, y.counted = y.work.clone(), slices.Clone(y.counted)
	s.inParts(ctx)
	begun := y.offset
	err = s.forward(ctx, begun, func(sp span) (bool, error) {
		l, ok, err := s.line(sp)
		if err != nil {
			return false, err
		}
		if y.offset = sp.stop; ok {
			y.odd, y.known = 0, true
			y.take(l)
		} else {
			y.odd++
		}
		return sp.stop-begun < tallyBytes, nil
	})
	y.whole = y.offset == s.end
	y.once = y.once || y.whole
	return y, err
}

func (y *tally) take(l entry) {
	y.work.take(l)
	y.last = ending{at: l.at, kind: l.Kind, status: l.Status, calls: len(l.Calls) > 0}
	if l.Model != "" {
		y.model = textutil.Clean(l.Model, nameRunes)
	}
	if l.Kind == lineCompaction && l.Status != wentWrong && l.Status != wentCanceled {
		y.context = 0
	}
	if !l.counts() || !y.counted.add(l.identity()) {
		return
	}
	y.spent.Input += l.Input
	y.spent.CacheRead += l.CacheRead
	y.spent.Output += l.Output
	if l.Kind == lineReply {
		y.context = l.Input + l.CacheRead
	}
}

// beyond is the context of a look's read. That goes on once the look is over, or a
// line that takes longer than a look has, on a slow disk, would be where every one
// begins again. So it has the look's deadline, and isn't done at it.
type beyond struct{ context.Context }

func (beyond) Done() <-chan struct{} { return nil }
func (beyond) Err() error            { return nil }

// reads is how a conversation's tally is read on: ask, or for the looks atLook.
type reads func(ctx context.Context, t *transcripts, id string, call func(context.Context) (tally, error)) (tally, error)

// atLook is for a look at conversation id, which waits no longer than its ctx. One
// such read is out for each conversation, maxReads are in all, and each holds a
// block and a line that can be decoded.
func atLook(ctx context.Context, t *transcripts, id string, call func(context.Context) (tally, error)) (tally, error) {
	return askOnce(ctx, t, id, "look at "+id, func(ctx context.Context) (tally, error) { return call(beyond{ctx}) })
}

// tallied reads conversation id's tally on and returns it; one that can't be
// read is as it last was, with the error. What is read in the end is kept, however
// late.
func (t *transcripts) tallied(ctx context.Context, id string, reading reads) (tally, error) {
	t.mu.Lock()
	was, known := t.tallies[id]
	if t.uses++; known {
		was.used = t.uses
		t.tallies[id] = was
	}
	t.mu.Unlock()
	now, err := reading(ctx, t, id, func(ctx context.Context) (tally, error) {
		now, err := t.readOn(ctx, id, was, known)
		if err == nil {
			t.keep(id, now)
		}
		return now, err
	})
	switch {
	case errors.Is(err, fs.ErrNotExist):
		t.mu.Lock()
		defer t.mu.Unlock()
		delete(t.tallies, id)
		return tally{}, err
	case err != nil:
		return was, err
	}
	return now, nil
}

// readOn is was, conversation id's tally where that is known, with what its
// transcript has since.
func (t *transcripts) readOn(ctx context.Context, id string, was tally, known bool) (_ tally, err error) {
	opened := t.opens.Add(1)
	if known {
		if info, err := t.stat(t.transcriptPath(id)); err != nil || was.has(info) {
			return was, err
		}
	}
	s, err := t.transcript(id)
	if err != nil {
		return tally{}, err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	now, err := was.on(ctx, s)
	now.opened = opened
	return now, err
}

// keep has now, which a read came to, as conversation id's tally, unless one that
// began later did before: this one can have been out for long, and the file begun
// again meanwhile.
func (t *transcripts) keep(id string, now tally) {
	t.mu.Lock()
	defer t.mu.Unlock()
	is, ok := t.tallies[id]
	if ok && is.opened > now.opened {
		return
	}
	now.used = t.uses
	t.tallies[id] = now
	if !ok {
		t.evict()
	}
}

// lookBegins marks that a look at the agents does, and returns how many there were.
func (t *transcripts) lookBegins() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.began = [2]uint64{t.began[1], t.uses}
	t.looked++
	return t.looked - 1
}

// evict drops the tallies longest unused, past minTallies those that neither
// this look nor the last one used, and past maxTallies any. Its caller holds mu.
func (t *transcripts) evict() {
	for len(t.tallies) > minTallies {
		oldest := ""
		for id, y := range t.tallies {
			if oldest == "" || y.used < t.tallies[oldest].used {
				oldest = id
			}
		}
		if len(t.tallies) <= maxTallies && t.tallies[oldest].used > t.began[0] {
			return
		}
		delete(t.tallies, oldest)
	}
}

// usage is what a transcript says of the model of a conversation and of its
// tokens; nothing until all of it has been read once.
type usage struct {
	model   string
	context node.Context
	// spent is nil until all of its subagents' have been too, and for one with
	// more of those than are read.
	spent *model.Spent
}

// use is what conversation id uses, with the subagents its transcript names. It
// is asked for at every look, so it reads only what is new, within lookLimit;
// what can't be read is as it was the last time.
func (t *transcripts) use(ctx context.Context, id string) (usage, error) {
	ctx, cancel := context.WithTimeout(ctx, t.lookLimit)
	defer cancel()
	y, err := t.tallied(ctx, id, atLook)
	if errors.Is(err, fs.ErrNotExist) {
		return usage{}, nil // it has said nothing yet
	}
	if !y.tells() {
		return usage{}, err
	}
	out, spent, known := usage{model: y.model, context: node.Context{Tokens: y.context}}, y.spent, true
	seen := map[string]bool{id: true}
	for next := y.work.agents(); len(next) > 0; next = next[1:] {
		child := next[0]
		if seen[child] {
			continue
		}
		if len(seen) > maxChildren {
			known = false
			break
		}
		seen[child] = true
		theirs, unread := t.tallied(ctx, child, atLook)
		if errors.Is(unread, fs.ErrNotExist) {
			continue
		}
		err = cmp.Or(err, unread)
		known = known && theirs.tells()
		spent.Input += theirs.spent.Input
		spent.CacheRead += theirs.spent.CacheRead
		spent.Output += theirs.spent.Output
		next = append(next, theirs.work.agents()...)
	}
	if known {
		out.spent = &spent
	}
	return out, err
}

// lastModel is the model of conversation id's last reply, in the word its
// transcript has for it; "" when none is there, or it can't be read in time.
func (t *transcripts) lastModel(ctx context.Context, id string) string {
	ctx, cancel := context.WithTimeout(ctx, t.lookLimit)
	defer cancel()
	word, err := ask(ctx, t, id, func(ctx context.Context) (_ string, err error) {
		s, err := t.transcript(id)
		if err != nil {
			return "", err
		}
		defer func() { err = errors.Join(err, s.Close()) }()
		return s.lastModel(ctx, s.end)
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.log.Debug("can't read which model an Antigravity conversation had last", "err", err)
	}
	return word
}

// lastModel is the model of the last reply before at, looked for as far back as
// one read goes; "" for none.
func (s *source) lastModel(ctx context.Context, at int64) (string, error) {
	last := ""
	err := s.back(ctx, at, func(sp span) (bool, error) {
		l, ok, err := s.line(sp)
		if ok {
			last = l.Model
		}
		return last == "" && at-sp.start < scanBytes, err
	})
	return last, err
}
