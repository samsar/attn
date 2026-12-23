package transcripts

import (
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/store"
)

var (
	// errChanged means Claude wrote to a transcript as it was copied, so it is
	// in use again and needs no copy yet.
	errChanged = errors.New("the transcript changed as it was copied")
	// errNoRoom means a copy grew past the room there is for it.
	errNoRoom = errors.New("the copy doesn't fit")
)

// copyOf reports whether row's copy is of file as it stands.
func copyOf(row store.KeptTranscript, file harness.TranscriptFile) bool {
	return row.Bytes == file.Size && row.SourceTime.Equal(file.ModTime)
}

// copy compresses file, session's transcript and agent's, into the keeper's
// folder, in at most room bytes, and records it in place of any copy there.
// It fails with errNoRoom past them, and with errChanged for a transcript
// written to meanwhile, or a copy being restored.
func (k *Keeper) copy(ctx context.Context, session, agent string, file harness.TranscriptFile, room int64) (store.KeptTranscript, error) {
	ctx, cancel := context.WithTimeout(ctx, copyWait)
	defer cancel()
	tmp, err := newTemp(k.o.Dir)
	if err != nil {
		return store.KeptTranscript{}, err
	}
	defer os.Remove(tmp.Name()) //nolint:errcheck // renamed away once whole; a leftover is attn's own, and tidied
	sum, err := compress(ctx, tmp, file, room)
	if err != nil {
		return store.KeptTranscript{}, errors.Join(err, tmp.Close())
	}
	info, err := tmp.Stat()
	if err := errors.Join(err, tmp.Sync(), tmp.Close()); err != nil {
		return store.KeptTranscript{}, err
	}
	row := store.KeptTranscript{
		SessionID: session, AgentID: agent, Dir: file.Dir, Bytes: file.Size, StoredBytes: info.Size(), SHA256: sum,
		SourceTime: file.ModTime, KeptAt: k.o.Now(),
	}
	return row, k.place(ctx, tmp.Name(), row)
}

// place makes the copy written at tmp session's, with row. What was kept
// before goes first, so a row never tells of another copy's file: cut short,
// it leaves no copy, and the next pass makes one.
func (k *Keeper) place(ctx context.Context, tmp string, row store.KeptTranscript) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.restoring[row.SessionID] {
		return errChanged
	}
	if err := k.remove(ctx, row.SessionID); err != nil {
		return err
	}
	if err := os.Rename(tmp, k.path(row.SessionID)); err != nil {
		return err
	}
	if err := errors.Join(syncDir(k.o.Dir), k.put(ctx, row)); err != nil {
		return errors.Join(err, os.Remove(k.path(row.SessionID)))
	}
	return nil
}

// drop deletes session's copy, unless it is being restored, and reports
// whether it did.
func (k *Keeper) drop(ctx context.Context, session string) (bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.restoring[session] {
		return false, nil
	}
	if err := k.remove(ctx, session); err != nil {
		return false, err
	}
	k.mended(session)
	return true, nil
}

// remove deletes session's copy, its row first, so nothing takes the file's
// absence for a loss. Callers hold mu.
func (k *Keeper) remove(ctx context.Context, session string) error {
	if err := k.forget(ctx, session); err != nil {
		return err
	}
	k.closeCopy(session)
	if err := os.Remove(k.path(session)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// compress writes file to w, compressed in at most room bytes, and returns
// the hash of what it read. It reads file once, to the size it was looked at
// with and no further.
func compress(ctx context.Context, w io.Writer, file harness.TranscriptFile, room int64) (string, error) {
	// O_NOFOLLOW and O_NONBLOCK: neither a link nor a pipe put in its place is
	// read.
	f, err := os.OpenFile(file.Path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if err := unchanged(f, file); err != nil {
		return "", err
	}
	gz, err := gzip.NewWriterLevel(&roomWriter{w: w, room: room}, gzip.DefaultCompression)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(gz, hash), ctxReader{ctx, io.LimitReader(f, file.Size)})
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "", fmt.Errorf("it took over %s", copyWait)
	case err != nil:
		return "", err
	case n != file.Size:
		return "", errChanged
	}
	if err := gz.Close(); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), unchanged(f, file)
}

// unchanged fails unless f is a regular file still as file was looked at.
func unchanged(f *os.File, file harness.TranscriptFile) error {
	info, err := f.Stat()
	switch {
	case err != nil:
		return err
	case !info.Mode().IsRegular():
		return errors.New("not a regular file")
	case info.Size() != file.Size || !info.ModTime().Equal(file.ModTime):
		return errChanged
	}
	return nil
}

// Read writes the transcript attn keeps of session to w, or fails with
// store.ErrNotFound for none, and ErrDamaged for a copy that isn't what was
// copied, which shows only once it is read whole.
func (k *Keeper) Read(ctx context.Context, session string, w io.Writer) error {
	row, f, err := k.openCopy(ctx, session)
	if err != nil {
		return err
	}
	defer f.Close()
	return expand(ctx, w, f, row)
}

// openCopy opens session's compressed copy with its row, as one: the file
// opened is that copy's though another replaces it meanwhile.
func (k *Keeper) openCopy(ctx context.Context, session string) (store.KeptTranscript, *os.File, error) {
	if !sessionIDShape.MatchString(session) {
		return store.KeptTranscript{}, nil, store.ErrNotFound
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	row, err := k.o.Store.KeptOf(ctx, session)
	if err != nil {
		return row, nil, err
	}
	f, err := os.OpenFile(k.path(session), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	return row, f, err
}

// expand writes the transcript in r, a copy, to w, checking it against row.
func expand(ctx context.Context, w io.Writer, r io.Reader, row store.KeptTranscript) error {
	gz, err := gzip.NewReader(ctxReader{ctx, r})
	if err != nil {
		return damaged(ctx, err)
	}
	hash := sha256.New()
	out := &sink{w: io.MultiWriter(w, hash)}
	// One byte past the size shows a copy that is too long without writing it
	// all.
	n, err := io.Copy(out, io.LimitReader(gz, row.Bytes+1))
	switch {
	case out.err != nil:
		return out.err
	case err != nil:
		return damaged(ctx, err)
	case n != row.Bytes || hex.EncodeToString(hash.Sum(nil)) != row.SHA256:
		return ErrDamaged
	}
	return nil
}

// damaged is what an error reading a copy means: ErrDamaged, unless it was
// ctx ending.
func damaged(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("%w (%w)", ErrDamaged, err)
}

// sink keeps the error of the writes, to tell it from a read's.
type sink struct {
	w   io.Writer
	err error
}

func (s *sink) Write(b []byte) (int, error) {
	n, err := s.w.Write(b)
	s.err = err
	return n, err
}

// roomWriter fails with errNoRoom rather than write more than room bytes.
type roomWriter struct {
	w    io.Writer
	room int64
}

func (r *roomWriter) Write(b []byte) (int, error) {
	if r.room -= int64(len(b)); r.room < 0 {
		return 0, errNoRoom
	}
	return r.w.Write(b)
}

// ctxReader reads until ctx ends.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(b []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(b)
}

// newTemp makes a file in dir for a copy being written, private to you.
func newTemp(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, tempName+rand.Text()), os.O_RDWR|os.O_CREATE|os.O_EXCL, fileMode)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(fileMode); err != nil {
		return nil, errors.Join(err, f.Close(), os.Remove(f.Name()))
	}
	return f, nil
}

// syncDir makes a rename in dir durable.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
