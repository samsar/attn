package transcripts

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

// cantRead is what went wrong as a copy couldn't be read.
const cantRead = "couldn't read attn's copy of a transcript"

// expandWait bounds expanding a copy for a reader: the largest a pass takes
// expands in seconds.
const expandWait = 30 * time.Second

// expanded is a copy expanded to be read as any transcript is, by page and
// cursor.
type expanded struct {
	copy harness.TranscriptCopy
	size int64
	used time.Time
}

// Open expands attn's copy of session's transcript, which Claude no longer
// has, and returns where to read it: no Path when there is no copy. An
// expanded copy stays while it is read, and goes openFor after the last read,
// or sooner to make room for others.
func (k *Keeper) Open(session string) (harness.TranscriptCopy, error) {
	if c, ok := k.reopen(session); ok {
		return c, nil
	}
	// Looked for first, so a read with no copy never waits for another's.
	if _, err := k.keptOf(context.Background(), session, true); err != nil {
		return harness.TranscriptCopy{}, unlessNone(err)
	}
	k.expandMu.Lock()
	defer k.expandMu.Unlock()
	if c, ok := k.reopen(session); ok {
		return c, nil // another read expanded it meanwhile
	}
	ctx, cancel := context.WithTimeout(context.Background(), expandWait)
	defer cancel()
	row, err := k.keptOf(ctx, session, true)
	if err != nil {
		return harness.TranscriptCopy{}, unlessNone(err)
	}
	c, err := k.expandOpen(ctx, row)
	switch {
	case errors.Is(err, store.ErrNotFound): // dropped meanwhile
		return harness.TranscriptCopy{}, nil
	case err != nil:
		k.failed(session, row.AgentID, cantRead, err, false)
		return harness.TranscriptCopy{}, pathless(err)
	}
	k.readWell(session)
	return c, nil
}

// unlessNone is err, or nil where it says there is no copy.
func unlessNone(err error) error {
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	return err
}

// reopen returns session's expanded copy, counting it read, if there is one.
func (k *Keeper) reopen(session string) (harness.TranscriptCopy, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	e, ok := k.opened[session]
	if !ok {
		return harness.TranscriptCopy{}, false
	}
	if _, err := os.Lstat(e.copy.Path); err != nil {
		k.closeCopy(session)
		return harness.TranscriptCopy{}, false
	}
	e.used = k.o.Now()
	return e.copy, true
}

// expandOpen expands row's copy into the folder of expanded ones, closing the
// least lately read to make room first.
func (k *Keeper) expandOpen(ctx context.Context, row store.KeptTranscript) (harness.TranscriptCopy, error) {
	if row.Bytes > k.limits.openBytes {
		return harness.TranscriptCopy{}, fmt.Errorf("it is %s, more than attn expands to read", model.FormatBytes(uint64(row.Bytes))) //nolint:gosec // G115: a size is never negative
	}
	k.makeRoom(row.Bytes)
	if free, err := k.o.Free(k.o.OpenDir); err != nil || free < row.Bytes+k.limits.spare {
		return harness.TranscriptCopy{}, errors.Join(errLowSpace, err)
	}
	tmp, err := newTemp(k.o.OpenDir)
	if err != nil {
		return harness.TranscriptCopy{}, err
	}
	defer os.Remove(tmp.Name()) //nolint:errcheck // renamed away once whole; a leftover is attn's own, and tidied
	if err := errors.Join(k.Read(ctx, row.SessionID, tmp), tmp.Close()); err != nil {
		return harness.TranscriptCopy{}, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	switch now, err := k.o.Store.KeptOf(ctx, row.SessionID); {
	case err != nil:
		return harness.TranscriptCopy{}, err
	case now.SHA256 != row.SHA256: // another copy took its place
		return harness.TranscriptCopy{}, store.ErrNotFound
	}
	path := filepath.Join(k.o.OpenDir, row.SessionID+".jsonl")
	if err := os.Rename(tmp.Name(), path); err != nil {
		return harness.TranscriptCopy{}, err
	}
	c := harness.TranscriptCopy{Path: path, KeptAt: row.KeptAt, DeletedAt: row.GoneAt}
	k.opened[row.SessionID] = &expanded{copy: c, size: row.Bytes, used: k.o.Now()}
	return c, nil
}

// makeRoom closes the least lately read expanded copies until one more of
// size bytes keeps them within the limits.
func (k *Keeper) makeRoom(size int64) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for len(k.opened) > 0 {
		total, oldest := size, ""
		for session, e := range k.opened {
			total += e.size
			if oldest == "" || e.used.Before(k.opened[oldest].used) {
				oldest = session
			}
		}
		if len(k.opened) < k.limits.openFiles && total <= k.limits.openBytes {
			return
		}
		k.closeCopy(oldest)
	}
}

// closeUnread closes the expanded copies not read for at least unread.
func (k *Keeper) closeUnread(unread time.Duration) {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := k.o.Now()
	for session, e := range k.opened {
		if now.Sub(e.used) >= unread {
			k.closeCopy(session)
		}
	}
}

// closeCopy removes session's expanded copy, if there is one. A read of it
// under way goes on: it holds the file open. Callers hold mu.
func (k *Keeper) closeCopy(session string) {
	e, ok := k.opened[session]
	if !ok {
		return
	}
	delete(k.opened, session)
	if err := os.Remove(e.copy.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		k.o.Log.Warn("can't remove an expanded copy of a transcript", "err", pathless(err))
	}
}

// Restore puts attn's copy of session's transcript back where Claude looks
// for it, for a resume of its agent in cwd, and reports whether it did: not
// when Claude has the transcript or attn has no copy. Its error says why in
// words for a card. The copy stays until a pass finds Claude's transcript in
// use.
func (k *Keeper) Restore(ctx context.Context, cwd, session string) (bool, error) {
	if !sessionIDShape.MatchString(session) {
		return false, nil
	}
	k.restoreMu.Lock()
	defer k.restoreMu.Unlock()
	k.setRestoring(session, true)
	defer k.setRestoring(session, false)
	row, err := k.o.Store.KeptOf(ctx, session)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("attn couldn't look for its copy of the transcript: %w", err)
	}
	file, err := k.o.Files.TranscriptFile(cwd, session)
	if err != nil {
		// Something is there that attn doesn't touch, a link say: Claude reads it
		// or says why not.
		k.o.Log.Warn("can't look for a transcript to put back", "agent", row.AgentID, "err", pathless(err))
		return false, nil
	}
	if file.Path != "" {
		return false, nil
	}
	put, err := k.o.Files.PutBack(row.Dir, session, func(w io.Writer) error { return k.Read(ctx, session, w) })
	if err != nil {
		if ctx.Err() == nil {
			k.failed(session, row.AgentID, "couldn't put a transcript back", err, false)
		}
		if errors.Is(err, ErrDamaged) {
			return false, ErrDamaged
		}
		return false, fmt.Errorf("attn couldn't put its transcript back: %w", pathless(err))
	}
	if !put {
		return false, nil
	}
	k.mended(session)
	k.o.Log.Info("put back a transcript Claude had deleted", "agent", row.AgentID, "bytes", row.Bytes)
	if err := k.restored(ctx, session); err != nil {
		k.o.Log.Warn("can't record a transcript put back", "agent", row.AgentID, "err", err)
	}
	return true, nil
}

func (k *Keeper) setRestoring(session string, on bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if on {
		k.restoring[session] = true
	} else {
		delete(k.restoring, session)
	}
}

// restored records that session's transcript was put back, and closes its
// expanded copy, since Claude's file is read from now on.
func (k *Keeper) restored(ctx context.Context, session string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.closeCopy(session)
	row, err := k.o.Store.KeptOf(ctx, session)
	if err != nil {
		return err
	}
	row.RestoredAt = k.o.Now()
	if row.GoneAt.IsZero() {
		row.GoneAt = row.RestoredAt
	}
	return k.put(ctx, row)
}
