package antigravity

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/looks"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/textutil"
)

// What was said in agy's conversations, for attn's index of it: your prompts and
// agy's replies, less those a rewind took back, and of a subagent its last reply
// alone, its report. A transcript has neither its conversation's title nor its
// folder: they are in agy's list of conversations.

// saidRunes caps a message, as Claude's are.
const saidRunes = 64 << 10

// spoken is every transcript there was as they were last listed, by conversation,
// and why the head of one can't be read: whose subagent it is isn't known then.
type spoken struct {
	files    map[string]harness.Spoken
	heads    map[string]head
	headless map[string]error
}

// Conversations lists the transcripts of the conversations that are no subagent's.
func (a *Adapter) Conversations() ([]harness.Spoken, error) {
	all, err := a.transcripts.everySpoken(context.Background())
	var out []harness.Spoken
	for id, s := range all.files {
		if all.heads[id].parent == "" {
			out = append(out, s)
		}
	}
	return out, err
}

// Subagents lists the transcripts of c's subagents, and of theirs, that there were
// as Conversations listed c.
func (a *Adapter) Subagents(c harness.Spoken) ([]harness.Spoken, error) {
	t := a.transcripts
	t.mu.Lock()
	all := t.spoken
	t.mu.Unlock()
	ids := under(all.heads, c.Session)
	out := make([]harness.Spoken, 0, len(ids))
	for _, id := range ids {
		s := all.files[id]
		s.Session, s.Item = c.Session, id
		out = append(out, s)
	}
	return out, nil
}

// everySpoken lists the transcripts there are, those it can't read among them.
func (t *transcripts) everySpoken(ctx context.Context) (spoken, error) {
	files, err := ask(ctx, t, "", func(ctx context.Context) ([]harness.Spoken, error) {
		folders, err := os.ReadDir(t.brain)
		if err != nil {
			return nil, err
		}
		var files []harness.Spoken
		for _, f := range folders {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if !conversationID.MatchString(f.Name()) {
				continue
			}
			s := harness.Spoken{Session: f.Name(), Path: t.transcriptPath(f.Name())}
			info, err := t.stat(s.Path)
			switch {
			case errors.Is(err, fs.ErrNotExist):
			case err != nil:
				files = append(files, s) // its head can't be read either, which says why
			case info.Mode().IsRegular():
				s.Device, s.Inode, _ = platform.FileID(info)
				s.Size, s.ModTime = info.Size(), info.ModTime()
				files = append(files, s)
			}
		}
		return files, nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return spoken{}, err
	}
	all := spoken{files: map[string]harness.Spoken{}, heads: map[string]head{}, headless: map[string]error{}}
	for _, s := range files {
		h, err := t.headOf(ctx, s.Session)
		switch {
		case errors.Is(err, fs.ErrNotExist): // nothing in it yet
		case err != nil:
			all.files[s.Session], all.headless[s.Session] = s, err
		default:
			all.files[s.Session], all.heads[s.Session] = s, h
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.spoken = all
	return all, nil
}

// ReadSaid reads what was said in s from offset from on, in one part. Its title and
// folder are as agy's list has them, none where attn can't make that list out.
func (a *Adapter) ReadSaid(ctx context.Context, s harness.Spoken, from int64, take func(harness.SaidPart) error) error {
	part, err := a.transcripts.said(ctx, s, from)
	if err != nil {
		return err
	}
	if s.Item == "" {
		listed, err := looks.Do(ctx, a.reads, "the title of what was said", func() (family, error) {
			return a.db.summaries(ctx, filepath.Join(a.cfg.Home, stateDir, summaries), []string{s.Session}, nil)
		})
		if errors.Is(err, node.ErrLocked) || looks.Unanswered(err) {
			return cause(err) // to be tried again
		}
		if row, ok := listed.rows[s.Session]; ok && err == nil {
			part.Title, part.Folder = row.title, row.folder()
		}
	}
	return take(part)
}

// ReadSaidCopy fails: attn keeps no copies of agy's transcripts, as agy deletes none.
func (*Adapter) ReadSaidCopy(context.Context, io.Reader, int64, func(harness.SaidPart) error) error {
	return errors.New("attn keeps no copies of Antigravity's transcripts")
}

func (t *transcripts) said(ctx context.Context, s harness.Spoken, from int64) (harness.SaidPart, error) {
	id, report := s.Session, s.Item != ""
	if report {
		id, from = s.Item, 0
	}
	t.mu.Lock()
	headless := t.spoken.headless[id]
	t.mu.Unlock()
	if headless != nil {
		return harness.SaidPart{}, headless
	}
	return askWithin(ctx, t, t.indexing, indexLimit, id, id, func(ctx context.Context) (_ harness.SaidPart, err error) {
		p, err := t.pages(ctx, id, "", "")
		if err != nil {
			return harness.SaidPart{}, err
		}
		defer func() { err = errors.Join(err, p.Close()) }()
		if p.device != s.Device || p.inode != s.Inode || from > p.end {
			return harness.SaidPart{}, harness.ErrPlaceNotOfFile
		}
		lines, rewound, err := p.since(ctx, from)
		if err == nil && rewound {
			err = harness.ErrTakenBack
		}
		if err != nil {
			return harness.SaidPart{}, err
		}
		part, o := harness.SaidPart{Offset: p.end, End: true, Placed: true}, p.recorder() // its folder is in no transcript
		for _, sp := range lines {
			if err := ctx.Err(); err != nil {
				return harness.SaidPart{}, err
			}
			l, _, err := p.line(sp)
			if err != nil {
				return harness.SaidPart{}, err
			}
			kind, _, text := o.says(l)
			if text, _ = textutil.Text(text, saidRunes); text == "" || kind == model.RecordNotice || report && kind != model.RecordText {
				continue
			}
			if report {
				part.Said = nil // its last words are its report
			}
			part.Said = append(part.Said, harness.Said{Record: recordID(l.start, 1), Kind: kind, At: l.at, Text: text})
		}
		return part, nil
	})
}
