package codex

import (
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"strings"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/textutil"
)

// What was said in Codex's threads, for attn's index of it: your prompts and
// Codex's words, and of a subagent its last words alone, its report. Each is a
// thread's own: what a fork goes on from is its parent's, and is found there. A
// thread reverted is read as its current rollout has it, less what was taken
// back. codex exec's threads are left out, and those Codex runs for itself.
//
// A rollout from before Codex 0.180 says nothing attn reads until Codex converts
// it, which replaces it.

const (
	// saidRunes caps a message, as Claude's are.
	saidRunes = 64 << 10
	// partMessages and partBytes are about how much is said in a part.
	partMessages = 200
	partBytes    = 256 << 10
)

// sourceExec is Thread.Source for codex exec's.
const sourceExec = "exec"

// spokenThreads is what there was to index as it was last listed: every rollout, the
// transcripts of each conversation's subagents, and the names threads were given.
type spokenThreads struct {
	all       rollouts
	subagents map[string][]harness.Spoken
	names     map[string]string
}

// Conversations lists the current rollouts of the threads you talk in.
func (a *Adapter) Conversations() ([]harness.Spoken, error) { return a.read.spoken() }

// Subagents lists the rollouts of c's subagents, and of theirs, that there were as
// Conversations listed c.
func (a *Adapter) Subagents(c harness.Spoken) ([]harness.Spoken, error) {
	return a.read.lastSpoken().subagents[c.Session], nil
}

// ReadSaid reads what the thread s is of said itself. A compressed rollout is read
// whole each time: Codex appends to none.
func (a *Adapter) ReadSaid(ctx context.Context, s harness.Spoken, from int64, take func(harness.SaidPart) error) error {
	return pathless(a.read.readSaid(ctx, s, from, take))
}

// ReadSaidCopy fails: attn keeps no copies of Codex's transcripts, as Codex deletes
// one only when you do.
func (*Adapter) ReadSaidCopy(context.Context, io.Reader, int64, func(harness.SaidPart) error) error {
	return errors.New("attn keeps no copies of Codex's transcripts")
}

// DeletedByYou says that Codex deletes a thread only when you do.
func (*Adapter) DeletedByYou() bool { return true }

func (r *Reader) lastSpoken() spokenThreads {
	r.spokenMu.Lock()
	defer r.spokenMu.Unlock()
	return r.spokenLast
}

// spoken lists what there is to index. A rollout gone since its folder was read
// may have been moved or compressed, so they are listed once more then.
func (r *Reader) spoken() ([]harness.Spoken, error) {
	now, out, gone, err := r.look()
	if gone {
		now, out, _, err = r.look()
	}
	if err != nil {
		return nil, err
	}
	if now.names, err = r.names(); err != nil {
		return nil, err
	}
	r.spokenMu.Lock()
	r.spokenLast = now
	r.spokenMu.Unlock()
	switch {
	case len(now.all.byID) == 0, now.all.away:
		return out, harness.ErrNoTranscripts
	case now.all.unread > 0:
		return out, errors.New("a folder of Codex's transcripts can't be read")
	}
	return out, nil
}

// look lists the threads you talk in, and by conversation those of subagents, each
// by its current rollout; gone says that one went meanwhile.
func (r *Reader) look() (now spokenThreads, out []harness.Spoken, gone bool, err error) {
	all, err := r.rollouts()
	if err != nil {
		return spokenThreads{}, nil, false, err
	}
	now = spokenThreads{all: all, subagents: map[string][]harness.Spoken{}}
	for thread, f := range all.byThread {
		o, err := r.origin(f)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			gone = true
			continue
		case errors.Is(err, errNoMeta): // still being written
			continue
		case err != nil:
			out = append(out, harness.Spoken{Session: thread, Path: f.path}) // its read says why
			continue
		}
		s := harness.Spoken{Session: thread, Path: f.path}
		switch {
		case o.kind.subagent:
			s.Session, s.Item = o.root, thread
		case !o.kind.root, o.kind.source == sourceExec:
			continue
		}
		info, err := f.stat()
		if errors.Is(err, fs.ErrNotExist) {
			gone = true
			continue
		}
		if err == nil {
			s.Device, s.Inode, _ = platform.FileID(info)
			s.Size, s.ModTime = info.Size(), info.ModTime()
		}
		if s.Item != "" {
			now.subagents[s.Session] = append(now.subagents[s.Session], s)
		} else {
			out = append(out, s)
		}
	}
	return now, out, gone, nil
}

func (r *Reader) readSaid(ctx context.Context, s harness.Spoken, from int64, take func(harness.SaidPart) error) (err error) {
	was := r.lastSpoken()
	h, err := was.all.open(cmp.Or(s.Item, s.Session))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, h.close()) }()
	own := h.own()
	if dev, ino, _ := platform.FileID(own.info); dev != s.Device || ino != s.Inode || from > own.info.Size() {
		return harness.ErrPlaceNotOfFile
	}
	if own.packed && from > 0 {
		return harness.ErrTakenBack // from is no offset of what it holds
	}
	switch {
	case !own.readable():
		return take(harness.SaidPart{Folder: textutil.OneLine(own.meta.Cwd), Offset: own.said(place{offset: own.end}), End: true})
	case s.Item != "":
		return h.report(ctx, take)
	}
	at := place{offset: from}
	part := harness.SaidPart{Folder: textutil.OneLine(own.meta.Cwd), Named: textutil.Clean(was.names[s.Session], maxTitleRunes)}
	if from == 0 {
		prompt, _, err := h.firstPrompt()
		if err != nil {
			return err
		}
		part.Title, at = titleFrom("", prompt), h.ownBeginning()
	} else if ok, err := own.startsLine(from); err != nil || !ok {
		return errors.Join(err, harness.ErrPlaceNotOfFile)
	}
	for more := true; more; {
		bytes := 0
		at, more, err = h.forward(ctx, at, func(l line) bool {
			for _, said := range l.said(own.meta.Cwd) {
				part.Said, bytes = append(part.Said, said), bytes+len(said.Text)
			}
			return len(part.Said) < partMessages && bytes < partBytes
		})
		if err != nil {
			return err
		}
		if part.Offset, part.End = own.said(at), !more; at.part > 0 {
			part.Offset = 0 // the thread's own rollout is still to come
		}
		if err := take(part); err != nil {
			return err
		}
		part.Said = nil
	}
	return nil
}

// said is how far at, a place in p, is into its file: a compressed one is read to
// its end or not at all.
func (p *part) said(at place) int64 {
	switch {
	case !p.packed:
		return at.offset
	case at.offset >= p.end:
		return p.info.Size()
	}
	return 0
}

// ownBeginning is where what the thread itself says begins, as far back as it can
// be read: in the first of its own rollouts, one for each time it was reverted.
func (h *history) ownBeginning() place {
	last := 0
	for h.reach(last+1) && h.parts[last+1].file.thread == h.own().file.thread {
		last++
	}
	return place{last, h.parts[last].base}
}

// report gives take the last words of a subagent's thread.
func (h *history) report(ctx context.Context, take func(harness.SaidPart) error) error {
	part := harness.SaidPart{Offset: h.own().said(h.newest()), End: true}
	at, begun, theirs := h.newest(), false, false
	for len(part.Said) == 0 && !begun && !theirs {
		var err error
		at, begun, err = h.back(ctx, at, func(l line) bool {
			if theirs = l.inherited; theirs {
				return false
			}
			for _, said := range l.said("") {
				if said.Kind == model.RecordText {
					part.Said = []harness.Said{said}
				}
			}
			return len(part.Said) == 0
		})
		if err != nil {
			return err
		}
	}
	return take(part)
}

// said is what l says, whole: a prompt of yours or words of Codex's.
func (l line) said(cwd string) []harness.Said {
	var out []harness.Said
	o := recordsOf(l, cwd, true)
	for i, r := range o.records {
		if r.Kind != model.RecordPrompt && r.Kind != model.RecordText {
			continue
		}
		text := r.Text
		if len(o.parts[i]) > 0 {
			text = o.parts[i][0].Text
		}
		if strings.TrimSpace(strings.ReplaceAll(text, imageMark, "")) == "" {
			continue // images alone, which have no words
		}
		text, _ = textutil.Text(text, saidRunes)
		out = append(out, harness.Said{Record: r.ID, Kind: r.Kind, At: r.At, Text: text})
	}
	return out
}
