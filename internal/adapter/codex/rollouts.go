package codex

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"syscall"

	"github.com/klauspost/compress/zstd"
)

// A thread is kept as a rollout: a file of JSON lines, in
// sessions/YYYY/MM/DD or, once archived, in archived_sessions. It is only
// ever appended to, but Codex may compress an old one (.jsonl.zst) and
// expand it again to go on. thread/revert gives a thread a new rollout, with
// an id of its own after the thread's in its name; a rollout's id is
// otherwise its thread's.

const (
	// maxLine is the longest line decoded. Codex keeps at most 64 KiB of a
	// command's output and 256 KiB of a tool's arguments, so only what attn
	// doesn't show (a compaction's history) and huge prompts are longer.
	maxLine = 1 << 20
	// blockBytes is how much a scan for newlines reads at once.
	blockBytes = 64 << 10
	// unpackedBytes is how much of a compressed rollout's end is held once
	// expanded; what comes before can't be read.
	unpackedBytes = 32 << 20
)

const (
	sessionsDir = "sessions"
	archiveDir  = "archived_sessions"
	packedExt   = ".zst"
)

var rolloutName = regexp.MustCompile(`^rollout-\d{4}-\d{2}-\d{2}T\d{2}-\d{2}-\d{2}-(` + uuidPattern + `)(?:_(` + uuidPattern + `))?\.jsonl(?:\.zst)?$`)

// rolloutFile is a rollout by where it is: its own id and its thread's, as
// its name has them, its path as it is uncompressed, and whether Codex keeps
// it among the archived.
type rolloutFile struct {
	id, thread, path string
	archived         bool
}

func rolloutAt(path string) (rolloutFile, bool) {
	m := rolloutName.FindStringSubmatch(filepath.Base(path))
	if m == nil {
		return rolloutFile{}, false
	}
	f := rolloutFile{id: m[1], thread: m[1], path: plainPath(path)}
	if m[2] != "" {
		f.id = m[2]
	}
	return f, true
}

func plainPath(path string) string {
	if filepath.Ext(path) == packedExt {
		return path[:len(path)-len(packedExt)]
	}
	return path
}

// newer reports whether f replaced g, another rollout of its thread: names
// begin with the time they were made, and a rollout made by a revert sorts
// after the thread's first.
func (f rolloutFile) newer(g rolloutFile) bool { return filepath.Base(f.path) > filepath.Base(g.path) }

// rollouts is every rollout in a home, by its own id, and each thread's
// current one.
type rollouts struct {
	byID, byThread map[string]rolloutFile
	unread         int  // folders that couldn't be read
	away           bool // the folder of those not archived isn't there
}

// rollouts lists the home's rollouts from their names alone, opening none.
func (r *Reader) rollouts() (rollouts, error) {
	all := rollouts{byID: map[string]rolloutFile{}, byThread: map[string]rolloutFile{}}
	// Codex moves a thread's from one folder to the other. The archived are
	// looked through on both sides of the rest, so one that moves meanwhile is
	// found all the same, and where it was found last counts.
	for _, dir := range []string{archiveDir, sessionsDir, archiveDir} {
		// Resolved first, as WalkDir doesn't enter a root that is a symlink.
		root, err := filepath.EvalSymlinks(filepath.Join(r.home, dir))
		if errors.Is(err, fs.ErrNotExist) {
			all.away = all.away || dir == sessionsDir
			continue
		}
		if err != nil {
			return rollouts{}, pathless(err)
		}
		err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil // gone since its folder was read
			}
			if err != nil && path != root {
				all.unread++
				return nil // the rollouts elsewhere can still be read
			}
			if err != nil || d.IsDir() {
				return err
			}
			if f, ok := rolloutAt(path); ok {
				f.archived = dir == archiveDir
				all.add(f)
			}
			return nil
		})
		if err != nil {
			return rollouts{}, pathless(err)
		}
	}
	return all, nil
}

func (all rollouts) add(f rolloutFile) {
	all.byID[f.id] = f
	if known, ok := all.byThread[f.thread]; !ok || !known.newer(f) {
		all.byThread[f.thread] = f
	}
}

// source is an open rollout as one read sees it. Its offsets are those of
// the uncompressed file, as Codex's own are.
type source struct {
	io.ReaderAt
	// base is the first offset that can be read: 0, but in a compressed
	// rollout longer than unpackedBytes.
	base, size int64
	// info is its file, as it was opened, and packed says it is a compressed one.
	info   fs.FileInfo
	packed bool
	// first is the rollout's first line, which says what it is.
	first []byte
	close func() error
	buf   []byte
}

// openRollout opens the rollout at path, given as it is uncompressed: that
// file if there is one, else the compressed one. Codex replaces each by the
// other, so where neither is there both are looked for once more.
func openRollout(ctx context.Context, path string) (*source, error) {
	for range 2 {
		for _, open := range []func(context.Context, string) (*source, error){openPlain, openPacked} {
			if s, err := open(ctx, path); !errors.Is(err, fs.ErrNotExist) {
				return s, err
			}
		}
	}
	return nil, fs.ErrNotExist
}

var errNotRegular = errors.New("not a regular file")

// openRegular opens path read-only, refusing anything but a regular file.
// O_NONBLOCK keeps the open from blocking on a FIFO in its place.
func openRegular(path string) (*os.File, os.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = errNotRegular
	}
	if err != nil {
		return nil, nil, errors.Join(err, f.Close())
	}
	return f, info, nil
}

// stat is f's file as it is now, compressed or not.
func (f rolloutFile) stat() (fs.FileInfo, error) {
	for _, path := range []string{f.path, f.path + packedExt} {
		if info, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			return info, pathless(err)
		}
	}
	return nil, fs.ErrNotExist
}

func openPlain(_ context.Context, path string) (*source, error) {
	f, info, err := openRegular(path)
	if err != nil {
		return nil, err
	}
	first, err := firstLine(bufio.NewReader(io.NewSectionReader(f, 0, info.Size())))
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return &source{ReaderAt: f, size: info.Size(), info: info, first: first, close: f.Close}, nil
}

func openPacked(ctx context.Context, path string) (_ *source, err error) {
	f, info, err := openRegular(path + packedExt)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	z, err := zstd.NewReader(f, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true))
	if err != nil {
		return nil, err
	}
	defer z.Close()
	in := bufio.NewReader(z)
	first, err := firstLine(in)
	if err != nil {
		return nil, err
	}
	tail, size, err := lastBytes(ctx, in, first, unpackedBytes)
	if err != nil {
		return nil, err
	}
	base := size - int64(len(tail))
	return &source{
		ReaderAt: shifted{bytes.NewReader(tail), base}, base: base, size: size, info: info, packed: true,
		first: first, close: func() error { return nil },
	}, nil
}

// stream is a rollout read from its beginning on, uncompressed as it comes.
// file is the one it is in, as info has it, and packed says that it is a
// compressed one.
type stream struct {
	io.Reader
	file   *os.File
	info   fs.FileInfo
	packed bool
	close  func() error
}

// openStream opens the rollout at path as openRollout does.
func openStream(path string) (*stream, error) {
	for range 2 {
		for _, ext := range []string{"", packedExt} {
			f, info, err := openRegular(path + ext)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if ext == "" {
				return &stream{Reader: f, file: f, info: info, close: f.Close}, nil
			}
			z, err := zstd.NewReader(f, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true))
			if err != nil {
				return nil, errors.Join(err, f.Close())
			}
			return &stream{Reader: z, file: f, info: info, packed: true, close: func() error { z.Close(); return f.Close() }}, nil
		}
	}
	return nil, fs.ErrNotExist
}

// firstLine reads in's first line, its newline included, or as much of it
// as in and maxLine hold.
func firstLine(in *bufio.Reader) ([]byte, error) {
	var line []byte
	for len(line) < maxLine {
		part, err := in.ReadSlice('\n')
		line = append(line, part...)
		if err == nil || errors.Is(err, io.EOF) {
			break
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, err
		}
	}
	return line, nil
}

// lastBytes reads in to its end, returning the last keep bytes or so of
// begun and what followed it, and how many there were in all.
func lastBytes(ctx context.Context, in io.Reader, begun []byte, keep int) ([]byte, int64, error) {
	tail, size := bytes.Clone(begun), int64(len(begun))
	block := make([]byte, blockBytes)
	for {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		n, err := in.Read(block)
		tail, size = append(tail, block[:n]...), size+int64(n)
		if len(tail) > 2*keep {
			tail = append(tail[:0], tail[len(tail)-keep:]...)
		}
		if errors.Is(err, io.EOF) {
			return tail, size, nil
		}
		if err != nil {
			return nil, 0, err
		}
	}
}

// shifted reads r at offsets counted from before its beginning.
type shifted struct {
	r  io.ReaderAt
	by int64
}

func (s shifted) ReadAt(p []byte, off int64) (int, error) { return s.r.ReadAt(p, off-s.by) }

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

// complete returns where the rollout's last whole line ends: one still
// being written, or cut off, has no newline and isn't read.
func (s *source) complete() (int64, error) {
	buf := make([]byte, blockBytes)
	for end := s.size; end > s.base; {
		start := max(s.base, end-blockBytes)
		n, err := s.ReadAt(buf[:end-start], start)
		if err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		if i := bytes.LastIndexByte(buf[:n], '\n'); i >= 0 {
			return start + int64(i) + 1, nil
		}
		end = start
	}
	return s.base, nil
}

// startsLine reports whether a line starts at offset.
func (s *source) startsLine(offset int64) (bool, error) {
	if offset == 0 && s.base == 0 {
		return true, nil
	}
	if offset <= s.base || offset > s.size {
		return false, nil
	}
	b, err := s.read(offset-1, 1)
	return err == nil && len(b) == 1 && b[0] == '\n', err
}

// back visits the whole lines before at, the last first, each as
// [start, stop) with stop just past its newline, until visit says to stop.
func (s *source) back(at int64, visit func(start, stop int64) (bool, error)) error {
	buf := make([]byte, blockBytes)
	stop := at
	for search := at - 1; search > s.base; {
		from := max(s.base, search-blockBytes)
		n, err := s.ReadAt(buf[:search-from], from)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		for i := n - 1; i >= 0; i-- {
			if buf[i] != '\n' {
				continue
			}
			start := from + int64(i) + 1
			if more, err := visit(start, stop); err != nil || !more {
				return err
			}
			stop = start
		}
		search = from
	}
	// Past base the first line held may have lost its beginning.
	if s.base > 0 || stop == 0 {
		return nil
	}
	_, err := visit(0, stop)
	return err
}

// forward visits the whole lines from at on, as back does.
func (s *source) forward(at int64, visit func(start, stop int64) (bool, error)) error {
	buf := make([]byte, blockBytes)
	start := at
	for pos := at; pos < s.size; {
		n, err := s.ReadAt(buf[:min(blockBytes, s.size-pos)], pos)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if n == 0 {
			return nil // cut short since it was opened
		}
		for i := range n {
			if buf[i] != '\n' {
				continue
			}
			stop := pos + int64(i) + 1
			if more, err := visit(start, stop); err != nil || !more {
				return err
			}
			start = stop
		}
		pos += int64(n)
	}
	return nil
}
