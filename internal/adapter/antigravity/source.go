package antigravity

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/samsar/attn/internal/platform"
)

// agy keeps a folder for each conversation, a subagent's too, and writes its
// transcript there, a line a step, each once the step has ended. It only ever
// adds lines.
const (
	brainDir       = "brain"
	generatedDir   = ".system_generated"
	transcriptFile = "logs/transcript_full.jsonl"
	tasksDir       = "tasks"
	taskEnd        = ".log"
)

const (
	// scanBytes is how much of a file one read goes through. It stops there
	// where a page can end, and at mostScanned wherever it is.
	scanBytes   = 8 << 20
	mostScanned = 4 * scanBytes
	// maxLine is the longest line decoded. The longest seen was 47 KB.
	maxLine    = 1 << 20
	blockBytes = 64 << 10
)

var errNotRegular = errors.New("it isn't a regular file")

// openRegular opens the file at path to read it, and never waits on one that
// is something else, such as a pipe.
func openRegular(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = errNotRegular
	}
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

// source is an open file of agy's, as long as it was when it was opened.
type source struct {
	*os.File
	readAt        func(f *os.File, b []byte, at int64) (int, error)
	device, inode uint64
	size          int64
	changed       time.Time
	// end is where its last whole line does: one still being written, or cut
	// off, has no newline, and isn't read.
	end int64
	// stopAt is when a read of it stops that goes on another time, zero for one that
	// doesn't. Where the look it is for is over by then, at lateAt, its answer is late
	// anyway, and it makes use of its time until lastAt.
	stopAt, lateAt, lastAt time.Time
	buf                    []byte
}

// open opens the file at path, which has no lines past its last newline unless
// loose says that what follows is one too.
func (t *transcripts) open(path string, loose bool) (_ *source, err error) {
	f, err := t.openFile(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, f.Close())
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	s := &source{File: f, readAt: t.readAt, size: info.Size(), end: info.Size(), changed: info.ModTime()}
	s.device, s.inode, _ = platform.FileID(info)
	if !loose {
		s.end, err = s.complete()
	}
	return s, err
}

// transcript opens the transcript of conversation id; fs.ErrNotExist when it
// has none.
func (t *transcripts) transcript(id string) (*source, error) {
	if !conversationID.MatchString(id) {
		return nil, fs.ErrNotExist
	}
	return t.open(t.transcriptPath(id), false)
}

func (t *transcripts) transcriptPath(id string) string {
	return filepath.Join(t.brain, id, generatedDir, filepath.FromSlash(transcriptFile))
}

// ReadAt is the file's own.
func (s *source) ReadAt(b []byte, at int64) (int, error) { return s.readAt(s.File, b, at) }

// inParts says that a read of s goes on another time. Once half of its time is over
// and a line is done, forward and back stop then before the next, or inside it. What
// they came to is lost if the answer is late, but for a look's (beyond): a long line
// then begins the next read, which has all of its time for it.
func (s *source) inParts(ctx context.Context) {
	now := time.Now()
	until, ok := ctx.Deadline()
	if !ok {
		until = now.Add(readLimit)
	}
	s.stopAt = now.Add(until.Sub(now) / 2)
	if _, goesOn := ctx.(beyond); goesOn {
		s.lateAt, s.lastAt = until, now.Add(readLimit/2)
	}
}

// partOver reports whether a read in parts has had its time: half of it, or for one
// that is late and goes on behind its look, half of what any read has.
func (s *source) partOver() bool {
	now := time.Now()
	if !s.lateAt.IsZero() && !now.Before(s.lateAt) {
		return !now.Before(s.lastAt)
	}
	return !s.stopAt.IsZero() && !now.Before(s.stopAt)
}

// read returns the n bytes from start, or as many as there are, in a buffer
// the next read reuses.
func (s *source) read(start, n int64) ([]byte, error) {
	if int64(cap(s.buf)) < n {
		s.buf = make([]byte, n)
	}
	b := s.buf[:n]
	m, err := s.ReadAt(b, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return b[:m], nil
}

// complete returns where the last whole line ends.
func (s *source) complete() (int64, error) {
	for end := s.size; end > 0; {
		start := max(0, end-blockBytes)
		b, err := s.read(start, end-start)
		if err != nil {
			return 0, err
		}
		if i := bytes.LastIndexByte(b, '\n'); i >= 0 {
			return start + int64(i) + 1, nil
		}
		end = start
	}
	return 0, nil
}

// startsLine reports whether a line starts at offset, or would.
func (s *source) startsLine(offset int64) (bool, error) {
	if offset == 0 {
		return true, nil
	}
	if offset < 0 || offset > s.end {
		return false, nil
	}
	b, err := s.read(offset-1, 1)
	return err == nil && len(b) == 1 && b[0] == '\n', err
}

// span is where a line is in its file, its newline included.
type span struct{ start, stop int64 }

func (l span) size() int64 { return l.stop - l.start }

// back visits the lines before at, the last first, until visit says to stop.
func (s *source) back(ctx context.Context, at int64, visit func(span) (bool, error)) error {
	block := make([]byte, blockBytes)
	stop := at
	for search := at - 1; search > 0; {
		if err := ctx.Err(); err != nil {
			return err
		}
		if stop < at && s.partOver() {
			return nil
		}
		from := max(0, search-blockBytes)
		n, err := s.ReadAt(block[:search-from], from)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		for i := n - 1; i >= 0; i-- {
			if block[i] != '\n' {
				continue
			}
			if stop < at && s.partOver() {
				return nil
			}
			start := from + int64(i) + 1
			if more, err := visit(span{start, stop}); err != nil || !more {
				return err
			}
			stop = start
		}
		search = from
	}
	if stop == 0 || stop < at && s.partOver() {
		return nil
	}
	_, err := visit(span{0, stop})
	return err
}

// forward visits the lines from at to s.end, until visit says to stop.
func (s *source) forward(ctx context.Context, at int64, visit func(span) (bool, error)) error {
	block := make([]byte, blockBytes)
	start := at
	for pos := at; pos < s.end; {
		if err := ctx.Err(); err != nil {
			return err
		}
		if start > at && s.partOver() {
			return nil
		}
		n, err := s.ReadAt(block[:min(blockBytes, s.end-pos)], pos)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if n == 0 {
			return nil // cut short since it was opened
		}
		for i := range n {
			if block[i] != '\n' {
				continue
			}
			if start > at && s.partOver() {
				return nil
			}
			stop := pos + int64(i) + 1
			if more, err := visit(span{start, stop}); err != nil || !more {
				return err
			}
			start = stop
		}
		pos += int64(n)
	}
	if start < s.end {
		_, err := visit(span{start, s.end}) // a loose end
		return err
	}
	return nil
}
