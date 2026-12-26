package claude

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/textutil"
)

// What was said in a conversation, for attn's index of it: your prompts and
// Claude's words, the records a transcript view shows of them, and of a
// subagent its report alone. Tool calls, their output, thinking and
// attachments are most of a transcript's bytes, so a line is decoded only
// where its bytes show that it may say something.
//
// As of Claude Code 2.1.357 a conversation's title is its last custom-title
// record's (one the user gave), else its last ai-title's. Its folder is the
// cwd of the first record that has one, some lines in, until a relocated
// record says where it moved, and the same record's entrypoint tells a
// claude -p session. A subagent reports by its last call, SubagentHandback or
// a workflow's StructuredOutput; one that made none, by its last words.

const (
	// saidRunes caps a message; the longest seen is 44 KB.
	saidRunes = 64 << 10
	// partMessages and partBytes are about how much is said in a part, and
	// partSpan how much of a transcript one goes through.
	partMessages = 200
	partBytes    = 256 << 10
	partSpan     = 32 << 20
	// reportTail is how much of a subagent's transcript is read for its
	// report, which ends it.
	reportTail = 1 << 20
)

// Marks of what a line holds, as Claude writes them. A message's own text
// can't hold one: a quote inside a JSON string is escaped.
var (
	cwdMark       = []byte(`"cwd":"`)
	textMark      = []byte(`"type":"text"`)
	resultMark    = []byte(`"tool_use_id":"`)
	assistantMark = []byte(`"type":"assistant"`)
	reportMarks   = wrapped(`"name":"`, `"`, toolHandback, toolStructured)
	titleMarks    = wrapped(`{"type":"`, `"`, "ai-title", "custom-title", "relocated")
)

const (
	transcriptSuffix = ".jsonl"
	subagentPrefix   = "agent-"
)

// Conversations lists the transcripts in Claude's project folders.
func (a *Adapter) Conversations() ([]harness.Spoken, error) {
	projects, err := os.ReadDir(a.reader.projectsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, pathless(err)
	}
	var out []harness.Spoken
	var errs []error
	for _, p := range projects {
		if !p.IsDir() {
			continue
		}
		found, err := spokenIn(filepath.Join(a.reader.projectsDir, p.Name()), func(name string) (harness.Spoken, bool) {
			return harness.Spoken{Session: name}, sessionIDShape.MatchString(name)
		})
		out, errs = append(out, found...), append(errs, err)
	}
	return out, errors.Join(errs...)
}

// Subagents lists the transcripts of the subagents and workflow agents that c
// ran.
func (*Adapter) Subagents(c harness.Spoken) ([]harness.Spoken, error) {
	dirs, err := subagentDirs(c.Path)
	if err != nil {
		return nil, pathless(err)
	}
	var out []harness.Spoken
	var errs []error
	for _, dir := range dirs {
		found, err := spokenIn(dir, func(name string) (harness.Spoken, bool) {
			id, ok := strings.CutPrefix(name, subagentPrefix)
			return harness.Spoken{Session: c.Session, Item: id}, ok && workID.MatchString(id)
		})
		out, errs = append(out, found...), append(errs, err)
	}
	return out, errors.Join(errs...)
}

// subagentDirs returns the folders that hold the transcripts of the subagents
// of the conversation whose transcript is path: its own, there or not, and
// one for each workflow it ran.
func subagentDirs(path string) ([]string, error) {
	subagents := filepath.Join(strings.TrimSuffix(path, transcriptSuffix), "subagents")
	dirs := []string{subagents}
	workflows, err := os.ReadDir(filepath.Join(subagents, "workflows"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, w := range workflows {
		if w.IsDir() {
			dirs = append(dirs, filepath.Join(subagents, "workflows", w.Name()))
		}
	}
	return dirs, nil
}

// spokenIn lists the transcripts in dir whose names, without their extension,
// are of a conversation or a subagent; none when dir is missing. A link is
// none.
func spokenIn(dir string, of func(name string) (harness.Spoken, bool)) ([]harness.Spoken, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, pathless(err)
	}
	var out []harness.Spoken
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), transcriptSuffix)
		if !ok || !e.Type().IsRegular() {
			continue
		}
		s, ok := of(name)
		if !ok {
			continue
		}
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue // deleted since the folder was listed
		}
		if err != nil {
			return out, pathless(err)
		}
		s.Device, s.Inode, _ = platform.FileID(info)
		s.Path, s.Size, s.ModTime = filepath.Join(dir, e.Name()), info.Size(), info.ModTime()
		out = append(out, s)
	}
	return out, nil
}

func (*Adapter) ReadSaid(ctx context.Context, s harness.Spoken, from int64, take func(harness.SaidPart) error) error {
	if s.Item != "" {
		from = max(0, s.Size-reportTail)
	}
	f, err := openSaid(s, from)
	if err != nil {
		return err
	}
	defer f.Close()
	if s.Item != "" {
		part, err := readReport(ctx, f, from)
		if err != nil {
			return err
		}
		return take(part)
	}
	return readSaid(ctx, f, from, take)
}

func (*Adapter) ReadSaidCopy(ctx context.Context, r io.Reader, from int64, take func(harness.SaidPart) error) error {
	if _, err := io.CopyN(io.Discard, r, from); err != nil {
		return pathless(err)
	}
	return readSaid(ctx, r, from, take)
}

// openSaid opens s's transcript at offset from, if it is still the file s
// describes.
func openSaid(s harness.Spoken, from int64) (*os.File, error) {
	f, err := openRegular(s.Path)
	if err != nil {
		return nil, pathless(err)
	}
	info, err := f.Stat()
	if err == nil {
		if dev, ino, _ := platform.FileID(info); dev != s.Device || ino != s.Inode || info.Size() < from {
			err = harness.ErrPlaceNotOfFile
		}
	}
	if err == nil {
		_, err = f.Seek(from, io.SeekStart)
	}
	if err != nil {
		f.Close()
		return nil, pathless(err)
	}
	return f, nil
}

// readSaid reads a conversation's transcript that r gives from offset from.
func readSaid(ctx context.Context, r io.Reader, from int64, take func(harness.SaidPart) error) error {
	// Where a conversation began is what its first cwd says: a later record's is
	// where a command of its had moved to.
	p := saidPart{Offset: from, begun: from, placed: from > 0}
	err := eachLine(ctx, r, from, func(line []byte, start, size int64) error {
		p.line(line, start, size)
		p.Offset = start + size + 1
		if p.LeftOut {
			return errStop
		}
		if !p.full() {
			return nil
		}
		err := take(p.SaidPart)
		p = saidPart{Offset: p.Offset, begun: p.Offset, placed: p.placed}
		return err
	})
	if err != nil && !errors.Is(err, errStop) {
		return err
	}
	p.End = true
	return take(p.SaidPart)
}

// readReport reads the report of the subagent whose transcript r gives from
// offset from, maybe inside a line.
func readReport(ctx context.Context, r io.Reader, from int64) (harness.SaidPart, error) {
	part := harness.SaidPart{Offset: from, End: true}
	reported := false
	err := eachLine(ctx, r, from, func(line []byte, start, size int64) error {
		part.Offset = start + size + 1
		if int64(len(line)) < size {
			return nil
		}
		reports := containsAny(line, reportMarks)
		if !reports && (reported || !bytes.Contains(line, textMark) || !bytes.Contains(line, assistantMark)) {
			return nil
		}
		for _, rec := range parseRecords(line, start, size, true, saidRunes).records {
			if rec.Kind == model.RecordText {
				part.Said, reported = []harness.Said{saidOf(rec)}, reports
			}
		}
		return nil
	})
	return part, err
}

// errStop ends eachLine before the stream does.
var errStop = errors.New("read far enough")

// eachLine visits the whole lines of r, which begins at offset at: each
// line's first decodeBytes, in a buffer the next reuses, where it starts and
// its full length, both without its newline. A last line with no newline is
// one still being written.
func eachLine(ctx context.Context, r io.Reader, at int64, visit func(line []byte, start, size int64) error) error {
	br := bufio.NewReaderSize(r, blockBytes)
	var line []byte
	size := int64(0)
	for {
		b, err := br.ReadSlice('\n')
		size += int64(len(b))
		line = append(line, b[:min(len(b), decodeBytes-len(line))]...)
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			return pathless(err)
		case ctx.Err() != nil:
			return ctx.Err()
		}
		if err := visit(bytes.TrimSuffix(line, []byte("\n")), at, size-1); err != nil {
			return err
		}
		line, at, size = line[:0], at+size, 0
	}
}

// saidPart is a part being read, begun at offset begun.
type saidPart struct {
	harness.SaidPart
	begun int64
	bytes int
	// placed says the conversation's folder is known, or was read before.
	placed bool
}

func (p *saidPart) full() bool {
	return len(p.Said) >= partMessages || p.bytes >= partBytes || p.Offset-p.begun >= partSpan
}

// line takes in what a line says; one too long to decode says nothing.
func (p *saidPart) line(line []byte, start, size int64) {
	if int64(len(line)) < size {
		return
	}
	if slices.ContainsFunc(titleMarks, func(m []byte) bool { return bytes.HasPrefix(line, m) }) {
		p.titled(line)
		return
	}
	if skipped(line[:min(len(line), prefixBytes)]) {
		return
	}
	if !p.placed && bytes.Contains(line, cwdMark) {
		p.place(line)
	}
	if p.LeftOut || !speaks(line) {
		return
	}
	for _, r := range parseRecords(line, start, size, false, saidRunes).records {
		if r.Kind != model.RecordPrompt && r.Kind != model.RecordText {
			continue
		}
		if strings.Trim(strings.ReplaceAll(r.Text, "[image]", ""), " ") == "" {
			continue // images alone, which have no words
		}
		p.Said = append(p.Said, saidOf(r))
		p.bytes += len(r.Text)
	}
}

// speaks reports whether a line may hold words: a response's call or thought,
// and a tool's result, hold none.
func speaks(line []byte) bool {
	return bytes.Contains(line, textMark) || !bytes.Contains(line, resultMark) && !bytes.Contains(line, assistantMark)
}

func saidOf(r model.Record) harness.Said {
	return harness.Said{Record: r.ID, Kind: r.Kind, At: r.At, Text: r.Text}
}

// place takes in where and how the conversation began.
func (p *saidPart) place(line []byte) {
	var l struct {
		Cwd        string `json:"cwd"`
		Entrypoint string `json:"entrypoint"`
	}
	if json.Unmarshal(line, &l) != nil || l.Cwd == "" {
		return
	}
	p.placed, p.Folder, p.LeftOut = true, textutil.OneLine(l.Cwd), NonInteractive(l.Entrypoint)
}

// titled takes in a title, or a move to another folder.
func (p *saidPart) titled(line []byte) {
	var l struct {
		AITitle      string `json:"aiTitle"`
		CustomTitle  string `json:"customTitle"`
		RelocatedCwd string `json:"relocatedCwd"`
	}
	if json.Unmarshal(line, &l) != nil {
		return
	}
	if t := textutil.Clean(l.AITitle, maxTitleRunes); t != "" {
		p.Title = t
	}
	if t := textutil.Clean(l.CustomTitle, maxTitleRunes); t != "" {
		p.Named = t
	}
	// Before the first cwd, which then says where it moved to, a move would pass
	// for where it began.
	if l.RelocatedCwd != "" && p.placed {
		p.Folder = textutil.OneLine(l.RelocatedCwd)
	}
}
