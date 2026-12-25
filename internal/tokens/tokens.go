// Package tokens is the daemon's token reader. It incrementally reads the
// files where each conversation on this machine records its responses'
// tokens, through harnesses that implement harness.Tokens, and keeps daily
// totals in attn.db, alongside the harness's own totals, for the stats.
package tokens

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

const (
	// passEvery is the interval between passes, and behindEvery the interval
	// while a pass left files unread.
	passEvery   = 2 * time.Minute
	behindEvery = 5 * time.Second
	passBytes   = 256 << 20
	// lookAgain is how long a conversation with no transcript found waits to be
	// looked for again, doubling up to lookAtMost, since looking can mean
	// listing every project. One whose files were read and are now gone waits
	// lookAtMost at once: Claude deleted them (cleanupPeriodDays) for good.
	lookAgain  = 10 * time.Minute
	lookAtMost = 24 * time.Hour
)

type Options struct {
	Store store.Store
	// Harnesses holds the harnesses that record tokens, by id; conversations
	// of any other harness aren't read.
	Harnesses map[string]harness.Tokens
	// Host is this machine's agents' host, whose conversations are read.
	Host string
	Loc  *time.Location
	Now  func() time.Time
	Log  *slog.Logger
	// PassBytes caps what one pass reads; passBytes when zero.
	PassBytes int64
}

// Reader reads conversations' tokens, one pass at a time.
type Reader struct {
	o Options

	mu     sync.Mutex
	status model.TokensStatus
	// Owned by passes: looks holds when to look again for each conversation
	// with no transcript, by session; unfinished holds each file whose last
	// line had no newline at the last read, by path, so it isn't reread until
	// it changes; warned holds the last error logged per session ("" for the
	// pass itself, or for what is no one conversation's), so each is logged once
	// until it changes, or a pass that leaves nothing behind doesn't meet it.
	looks      map[string]look
	unfinished map[string]harness.TokenFile
	warned     map[string]string
}

// look is when to look again for a conversation's files, and the current
// wait, which the next look doubles.
type look struct {
	at   time.Time
	wait time.Duration
}

func New(o Options) *Reader {
	if o.Loc == nil {
		o.Loc = time.Local
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.PassBytes == 0 {
		o.PassBytes = passBytes
	}
	return &Reader{o: o, looks: map[string]look{}, unfinished: map[string]harness.TokenFile{}, warned: map[string]string{}}
}

// Status reports the reader's state as its last pass left it.
func (r *Reader) Status() model.TokensStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
}

// Run runs a pass now, then every passEvery (behindEvery while a pass left
// files behind) until ctx ends.
func (r *Reader) Run(ctx context.Context) {
	for {
		wait := passEvery
		if r.Pass(ctx) {
			wait = behindEvery
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

// Pass reads every conversation's grown files, at most PassBytes, and
// reports whether any file still has unread lines (an unfinished last line
// doesn't count). Each file's tokens and its read position are written
// together, so a daemon stopping between two writes counts nothing twice.
// Files are read with no write transaction open.
func (r *Reader) Pass(ctx context.Context) bool {
	start := r.o.Now()
	p := pass{reader: r, ctx: ctx, budget: r.o.PassBytes, failed: map[string]bool{}}
	switch err := p.run(); {
	case err != nil && ctx.Err() == nil:
		p.fail("", err)
	case err == nil && p.behind == 0:
		// What a pass left behind could have failed again.
		maps.DeleteFunc(r.warned, func(session, _ string) bool { return !p.failed[session] })
	}
	took := r.o.Now().Sub(start)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status.Files, r.status.FilesBehind, r.status.BytesBehind = p.files, p.behind, p.bytesBehind
	r.status.LastPassAt, r.status.LastPassMS, r.status.SkippedLines = start, took.Milliseconds(), p.skipped
	r.status.LastError, r.status.ErrorSession = p.err, p.errSession
	r.o.Log.Debug("token pass", "files", p.files, "behind", p.behind, "bytes_behind", p.bytesBehind,
		"unfinished", p.unfinished, "read_bytes", r.o.PassBytes-p.budget, "took_ms", took.Milliseconds())
	return p.behind > 0
}

// pass is one pass under way: its remaining byte budget, the read position
// in each file by path, the conversations whose tokens attn keeps (kept)
// and has a position for (placed), those whose files failed, and what it found.
type pass struct {
	reader *Reader
	ctx    context.Context
	budget int64
	places map[string]store.TranscriptRead
	kept   map[string]bool
	placed map[string]bool
	failed map[string]bool

	files, behind, unfinished int
	bytesBehind               int64
	skipped                   int64
	err, errSession           string
}

func (p *pass) run() error {
	o := p.reader.o
	convs, err := o.Store.TokenConversations(p.ctx, o.Host)
	if err != nil {
		return err
	}
	reads, err := o.Store.TranscriptReads(p.ctx)
	if err != nil {
		return err
	}
	kept, err := o.Store.TokenSessions(p.ctx)
	if err != nil {
		return err
	}
	p.places = make(map[string]store.TranscriptRead, len(reads))
	p.placed = make(map[string]bool, len(reads))
	for _, rd := range reads {
		p.places[rd.Path], p.placed[rd.SessionID] = rd, true
	}
	p.kept = make(map[string]bool, len(kept))
	for _, s := range kept {
		p.kept[s] = true
	}
	for _, c := range convs {
		if p.ctx.Err() != nil {
			return p.ctx.Err()
		}
		h, ok := o.Harnesses[c.Harness]
		if !ok {
			continue
		}
		if err := p.conversation(h, c); err != nil {
			session := c.SessionID
			if of, ok := errors.AsType[*harness.TokensError](err); ok {
				session = of.SessionID
			}
			p.fail(session, err)
		}
	}
	return nil
}

// conversation reads what grew of c's files. If a file was replaced
// (another inode, or shorter than the read position), c's tokens and
// positions are dropped and all its files reread from the start; a file
// that is gone loses its position.
func (p *pass) conversation(h harness.Tokens, c store.TokenConversation) error {
	r := p.reader
	now := r.o.Now()
	last, looked := r.looks[c.SessionID]
	switch {
	case looked && now.Before(last.at):
		return nil
	case !looked && p.kept[c.SessionID] && !p.placed[c.SessionID]:
		// Read before, its files gone since: treat as just looked for, so a
		// daemon start doesn't look for all of them at once.
		r.looks[c.SessionID] = look{at: now.Add(lookAtMost), wait: lookAtMost}
		return nil
	}
	files, err := h.TokenFiles(c.SessionID, c.Cwd)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		r.looks[c.SessionID] = p.nextLook(c.SessionID, last, looked, now)
	} else {
		delete(r.looks, c.SessionID)
	}
	if err := p.forgetGone(c.SessionID, files); err != nil {
		return err
	}
	if p.replaced(files) {
		if err := r.o.Store.Write(p.ctx, func(tx store.Tx) error { return tx.DropTokens(c.SessionID) }); err != nil {
			return err
		}
		for _, f := range files {
			delete(p.places, f.Path)
			delete(r.unfinished, f.Path)
		}
	}
	for _, f := range files {
		if err := p.file(h, c.SessionID, f); err != nil {
			return err
		}
	}
	return nil
}

// nextLook schedules the next look for session's files: lookAgain,
// doubling each time up to lookAtMost, or lookAtMost at once for one attn
// has read before, whose files Claude has deleted.
func (p *pass) nextLook(session string, last look, looked bool, now time.Time) look {
	wait := lookAgain
	switch {
	case p.kept[session]:
		wait = lookAtMost
	case looked:
		wait = min(2*last.wait, lookAtMost)
	}
	return look{at: now.Add(wait), wait: wait}
}

// forgetGone drops the positions of session's files that no longer exist.
func (p *pass) forgetGone(session string, files []harness.TokenFile) error {
	there := make(map[string]bool, len(files))
	for _, f := range files {
		there[f.Path] = true
	}
	for path, place := range p.places {
		if place.SessionID != session || there[path] {
			continue
		}
		if err := p.reader.o.Store.Write(p.ctx, func(tx store.Tx) error { return tx.DropTranscriptRead(path) }); err != nil {
			return err
		}
		delete(p.places, path)
		delete(p.reader.unfinished, path)
	}
	return nil
}

// replaced reports whether any of files isn't the file read before at its
// path: another inode, or shorter than the read position.
func (p *pass) replaced(files []harness.TokenFile) bool {
	for _, f := range files {
		place, ok := p.places[f.Path]
		if ok && (place.Inode != f.Inode || place.Device != f.Device || f.Size < place.Offset) {
			return true
		}
	}
	return false
}

// file reads f on from its position, within the pass's budget, and writes
// what it read with the new position in one write. A file whose last line
// was unfinished at the last read isn't read again until it changes, and
// doesn't count as behind.
func (p *pass) file(h harness.Tokens, session string, f harness.TokenFile) error {
	r := p.reader
	place := p.places[f.Path]
	p.files++
	p.skipped += place.SkippedLines
	if f.Size <= place.Offset {
		return nil
	}
	if r.unfinished[f.Path] == f {
		p.unfinished++
		return nil
	}
	if p.budget <= 0 {
		p.behind++
		p.bytesBehind += f.Size - place.Offset
		return nil
	}
	from := harness.TokenPlace{
		Device: place.Device, Inode: place.Inode, Offset: place.Offset, LastResponse: place.LastResponse,
		LastOutput: place.LastOutput, Skipped: place.SkippedLines,
	}
	read, err := h.ReadTokens(session, f, from, r.o.Loc, p.budget)
	if errors.Is(err, harness.ErrPlaceNotOfFile) {
		// Replaced since the files were listed: the next pass rereads it from the
		// start.
		p.behind++
		return nil
	}
	if err != nil {
		return err
	}
	p.budget -= read.Place.Offset - place.Offset
	p.skipped += read.Place.Skipped - place.SkippedLines
	next := store.TranscriptRead{
		Path: f.Path, SessionID: session, Subagents: f.Subagents, Device: read.Place.Device, Inode: read.Place.Inode,
		Offset: read.Place.Offset, LastResponse: read.Place.LastResponse, LastOutput: read.Place.LastOutput,
		SkippedLines: read.Place.Skipped,
	}
	if err := p.keep(session, f, read, next); err != nil {
		return err
	}
	p.places[f.Path] = next
	delete(r.unfinished, f.Path)
	switch left := f.Size - next.Offset; {
	case left <= 0:
	case read.Unfinished:
		r.unfinished[f.Path] = f
		p.unfinished++
	default:
		p.behind++
		p.bytesBehind += left
	}
	return nil
}

// keep writes what was read of session's file f, and next, the new
// position, in one write.
func (p *pass) keep(session string, f harness.TokenFile, read harness.TokenRead, next store.TranscriptRead) error {
	at := p.reader.o.Now()
	return p.reader.o.Store.Write(p.ctx, func(tx store.Tx) error {
		for _, d := range read.Days {
			if err := tx.AddTokens(store.Tokens{
				SessionID: session, Day: d.Day, Model: d.Model, Subagents: f.Subagents, Responses: d.Responses,
				Input: d.Input, CacheWrite: d.CacheWrite, CacheRead: d.CacheRead, Output: d.Output,
			}); err != nil {
				return err
			}
		}
		for _, t := range read.Totals {
			if err := tx.PutClaudeTotal(store.ClaudeTotal{
				SessionID: session, Process: t.Process, CostUSD: t.CostUSD, Input: t.Input, CacheWrite: t.CacheWrite,
				CacheRead: t.CacheRead, Output: t.Output, LinesAdded: t.LinesAdded, LinesRemoved: t.LinesRemoved,
				APIMS: t.APIMS, DurationMS: t.DurationMS, ReadAt: at,
			}); err != nil {
				return err
			}
		}
		return tx.PutTranscriptRead(next)
	})
}

// fail records err for session's files ("" for the pass as a whole, or what is no
// one conversation's) as the status's error, logging it once until it changes or
// clears. One of the listing, or of a first file, hides those of what comes after it,
// which can be logged again then.
func (p *pass) fail(session string, err error) {
	words := err.Error()
	p.err, p.errSession, p.failed[session] = words, session, true
	r := p.reader
	if r.warned[session] == words {
		return
	}
	r.warned[session] = words
	r.o.Log.Warn("the token reader couldn't read a conversation's files", "session", session, "err", err)
}
