package search

import (
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

const (
	// listEvery is how often every conversation's subagents are listed: those
	// of one just written to are at each pass.
	listEvery = time.Minute
	// maxRest is the longest wait after a transcript is read: as long as its
	// reading took, up to this.
	maxRest = 200 * time.Millisecond
	// tryAgain is how long a transcript that couldn't be read waits to be tried
	// again, doubling up to tryAtMost.
	tryAgain  = 10 * time.Second
	tryAtMost = time.Hour
	// tryChanged is the longest one waits once it changed: it may be read now,
	// and one that is too much to read in time isn't tried at each pass while it
	// grows.
	tryChanged = time.Minute
)

// whyUnread is why nothing is indexed until config.yaml's search: is read, and
// whyDamaged why nothing is found until a damaged index is built again, at once
// or, whyDamagedAgain, after openAgain.
const (
	whyUnread  = "attn can't read config.yaml's search:, so it indexes nothing"
	whyDamaged = "the index was damaged, and attn is building it again"

	whyDamagedAgain = "the index was damaged again, and attn builds it again within a minute"
)

// place names a transcript: a conversation's, or its subagent's.
type place struct{ session, item string }

// retry is when a transcript couldn't be read, how long it waits to be tried
// again, and its size then.
type retry struct {
	failed time.Time
	wait   time.Duration
	size   int64
}

// machine is what passes remember of the conversations on one machine: this one, or
// host. files is how far each transcript was read, changed the conversations'
// sizes when their subagents were last listed, sources where each was last said to be
// readable and unlisted what was said of the others, retries those that couldn't be
// read, warned what was last logged of each, whole whether every transcript was read
// once, and listAll when to list every conversation's subagents again.
type machine struct {
	host     string
	files    map[place]store.SearchFile
	changed  map[string]int64
	sources  map[string]model.SaidSource
	unlisted map[string]store.Unlisted
	retries  map[place]retry
	warned   map[string]string
	whole    bool
	listAll  time.Time
}

func newMachine(host string) *machine {
	return &machine{host: host, files: map[place]store.SearchFile{}, changed: map[string]int64{}, retries: map[place]retry{}, warned: map[string]string{}}
}

// warn logs why of what, a session or a list, once until it changes.
func (m *machine) warn(log *slog.Logger, what, msg, why string) {
	if m.warned[what] == why {
		return
	}
	m.warned[what] = why
	log.Warn(msg, "host", cmp.Or(m.host, model.HostLocal), "session", what, "err", why)
}

var (
	// errLeftOut ends the reading of a conversation the index leaves out.
	errLeftOut = errors.New("the index leaves this conversation out")
	// errTurnedOff ends a pass once config.yaml says search: off.
	errTurnedOff = errors.New("search: is off")
)

// Pass brings the index up to date once: it opens it, building it where there
// is none, and reads what is new in every transcript, the last written to
// first; or, where config.yaml says search: off, deletes it.
func (ix *Index) Pass(ctx context.Context) {
	ix.passing.Lock()
	defer ix.passing.Unlock()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	ix.mu.Lock()
	ix.stop = stop
	rebuild := ix.rebuilds > 0
	ix.mu.Unlock()
	if rebuild {
		return // what it would read is about to be deleted
	}
	setting, read := ix.o.Setting()
	if read && setting == model.SearchOff {
		ix.turnOff()
		return
	}
	ready, err := ix.ready(ctx, read)
	switch {
	case err != nil:
		ix.broke(ctx, read, err)
	case !read:
		ix.fail(whyUnread)
	case ready:
		p := pass{Index: ix, machine: ix.here, from: ix.o.Sources, ctx: ctx, index: ix.open}
		switch err := p.run(); {
		case errors.Is(err, errTurnedOff):
			ix.turnOff()
		case err != nil:
			ix.broke(ctx, read, err)
		default:
			ix.failed = ""
		}
	}
}

// turnOff deletes the index, once.
func (ix *Index) turnOff() {
	if ix.Status().State == model.SearchTurnedOff {
		return
	}
	if err := ix.remove(); err != nil {
		ix.fail("config.yaml says search: off, and attn couldn't delete the index: " + err.Error())
		return
	}
	ix.setStatus(func(s *model.SearchStatus) { *s = model.SearchStatus{State: model.SearchTurnedOff} })
	ix.o.Log.Info("search: is off; there is no search index")
}

// ready opens the index unless it is open, and reports whether there is one to
// use, failing with the damage a search found in it. Until search: was read
// (read unset), it makes none and deletes none.
func (ix *Index) ready(ctx context.Context, read bool) (bool, error) {
	ix.mu.Lock()
	open := ix.open
	var damaged error
	if open != nil {
		damaged = open.damaged
	}
	ix.mu.Unlock()
	switch {
	case open != nil:
		return damaged == nil, damaged
	case ix.o.Now().Before(ix.openAt):
		return false, nil
	}
	if _, err := os.Stat(ix.o.Path); !read && errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	index, err := ix.o.Open(ctx, ix.o.Path)
	if err != nil {
		return false, err
	}
	// An index whose places aren't known isn't used: its transcripts would be
	// read again beside what it has of them.
	if err := ix.recall(ctx, index); err != nil {
		return false, errors.Join(err, index.Close())
	}
	return true, nil
}

// recall takes in how far an index just opened had come, and puts it in use.
func (ix *Index) recall(ctx context.Context, index store.SearchIndex) error {
	if ix.o.HarnessesRead {
		if err := index.KeepHarnesses(ctx, ix.harnesses()); err != nil {
			return err
		}
	}
	files, err := index.SearchFiles(ctx)
	if err != nil {
		return err
	}
	n, err := index.SearchStats(ctx)
	if err != nil {
		return err
	}
	in := &opened{SearchIndex: index, hosts: map[string]*host{}}
	for _, f := range files {
		in.machine(ix.here, f.Host).files[place{f.Session, f.Item}] = f
	}
	for name := range n.WholeAt {
		in.machine(ix.here, name).whole = true
	}
	for _, h := range in.hosts {
		h.read = h.whole
	}
	ix.mu.Lock()
	ix.open = in
	ix.mu.Unlock()
	ix.setStatus(func(s *model.SearchStatus) {
		s.State, s.Why = model.SearchBuilding, ""
		if ix.here.whole {
			s.State = model.SearchReady
		}
		counted(s, n)
	})
	return nil
}

// counted puts the index's numbers in s.
func counted(s *model.SearchStatus, n store.SearchStats) {
	s.Conversations, s.Alone, s.Messages, s.Bytes = n.Conversations, n.Alone, n.Messages, n.Bytes
}

// broke takes in what ended a pass: an index that is damaged is deleted, for
// the next pass to build again, and any other trouble is tried again.
func (ix *Index) broke(ctx context.Context, read bool, err error) {
	if ctx.Err() != nil {
		return // the daemon is stopping, or the index is to be rebuilt
	}
	now := ix.o.Now()
	if !errors.Is(err, store.ErrSearchDamaged) || !read {
		ix.openAt = now.Add(openAgain)
		ix.fail("attn couldn't use the index: " + err.Error())
		return
	}
	ix.o.Log.Warn("the search index can't be used; building it again from the transcripts there are", "err", err)
	again := now.Sub(ix.damagedAt) < openAgain
	ix.damagedAt = now
	if err := ix.remove(); err != nil {
		ix.openAt = now.Add(openAgain)
		ix.fail("attn couldn't delete the damaged index: " + err.Error())
		return
	}
	why := ""
	if again {
		ix.openAt = now.Add(openAgain) // what damages it may still be there
		why = whyDamagedAgain
	}
	ix.setStatus(func(s *model.SearchStatus) { *s = model.SearchStatus{State: model.SearchBuilding, Why: why} })
	if !again {
		ix.look()
	}
}

// fail records why, logged once: that there is no index to search, or that the
// one there is takes in nothing new.
func (ix *Index) fail(why string) {
	ix.setStatus(func(s *model.SearchStatus) {
		s.State, s.Why = model.SearchFailed, why
		if ix.open != nil {
			s.State = model.SearchBuilding
		}
	})
	if ix.failed != why {
		ix.failed = why
		ix.o.Log.Warn("the search index isn't up to date", "err", why)
	}
}

// pass is one pass under way, of what from gives of one machine's conversations,
// over index: how many transcripts it couldn't read, whether it changed the index
// (wrote), and whether from a copy (copied).
type pass struct {
	*Index
	*machine
	from          []Source
	ctx           context.Context
	index         store.SearchIndex
	unread        int
	wrote, copied bool
}

func (p *pass) run() error {
	start := p.o.Now()
	all := !start.Before(p.listAll)
	sources, unlisted := map[string]model.SaidSource{}, map[string]store.Unlisted{}
	var listErr error
	for _, src := range p.from {
		listed, err := src.Files.Conversations()
		at := "list " + src.Harness
		switch {
		case errors.Is(err, node.ErrNotAnswering):
			return err // its host went
		case errors.Is(err, harness.ErrNoTranscripts):
			// Its home may be back: what the index has of it stays.
		case err != nil:
			listErr = cmp.Or(listErr, err)
			p.warn(p.o.Log, at, "can't list every transcript to index", err.Error())
		default:
			delete(p.warned, at)
			unlisted[src.Harness] = store.UnlistedKept
			if d, ok := src.Files.(harness.DeletedByYou); ok && d.DeletedByYou() {
				unlisted[src.Harness] = store.UnlistedDeleted
			}
		}
		for _, c := range newestOf(listed) {
			if err := p.conversation(src, c, all); err != nil {
				return err
			}
			sources[c.Session] = model.SaidInTranscript
		}
	}
	if all {
		p.listAll = start.Add(listEvery)
	}
	if err := p.gone(sources, unlisted); err != nil {
		return err
	}
	return p.done(start, listErr)
}

// newestOf is the listed transcripts, the last written to first, and of a
// conversation that has two, the last.
func newestOf(listed []harness.Spoken) []harness.Spoken {
	listed = slices.Clone(listed) // it may be its harness's own
	slices.SortFunc(listed, func(a, b harness.Spoken) int {
		return cmp.Or(b.ModTime.Compare(a.ModTime), cmp.Compare(a.Path, b.Path))
	})
	seen := make(map[string]bool, len(listed))
	return slices.DeleteFunc(listed, func(c harness.Spoken) bool {
		again := seen[c.Session]
		seen[c.Session] = true
		return again
	})
}

// done records how the pass went.
func (p *pass) done(start time.Time, listErr error) error {
	first := listErr == nil && !p.whole
	if first {
		if err := p.index.PutWhole(p.ctx, p.host, start); err != nil {
			return err
		}
		p.whole = true
	}
	count := func(*model.SearchStatus) {}
	if first || p.wrote {
		n, err := p.index.SearchStats(p.ctx)
		if err != nil {
			return err
		}
		count = func(s *model.SearchStatus) { counted(s, n) }
	}
	if p.host != "" {
		p.setStatus(count)
		return listErr
	}
	p.setStatus(func(s *model.SearchStatus) {
		count(s)
		s.Unread, s.UpdatedAt = p.unread, start
		if listErr != nil {
			s.State, s.Why = model.SearchBuilding, "attn couldn't list every transcript: "+listErr.Error()
		} else {
			s.State, s.Why = model.SearchReady, ""
		}
	})
	if first {
		st := p.Status()
		p.o.Log.Info("built the search index", "conversations", st.Conversations, "messages", st.Messages, "bytes", st.Bytes,
			"unread", p.unread, "took_ms", p.o.Now().Sub(start).Milliseconds())
	}
	return nil
}

// conversation reads what is new in c, one of src's, and in its subagents'
// transcripts when it changed or all are to be listed.
func (p *pass) conversation(src Source, c harness.Spoken, all bool) error {
	if err := p.transcript(src, c); err != nil {
		return err
	}
	size, looked := p.changed[c.Session]
	if p.files[place{session: c.Session}].LeftOut || looked && size == c.Size && !all {
		return nil
	}
	subagents, err := src.Files.Subagents(c)
	if err != nil {
		p.unread++
		p.warn(p.o.Log, c.Session+"/", "can't list a conversation's subagents to index", err.Error())
	} else {
		delete(p.warned, c.Session+"/")
	}
	for _, s := range subagents {
		if err := p.transcript(src, s); err != nil {
			return err
		}
	}
	p.changed[c.Session] = c.Size
	return nil
}

// transcript reads what is new in s, one of src's. A file it can't read is tried
// again later; it fails only by the index, or as the pass is stopped.
func (p *pass) transcript(src Source, s harness.Spoken) error {
	at := place{s.Session, s.Item}
	was, known := p.files[at]
	same := known && was.Device == s.Device && was.Inode == s.Inode && s.Size >= was.Place
	if same && (was.LeftOut || was.Size == s.Size) || p.waits(at, s.Size) {
		return nil
	}
	from := int64(0)
	if same && was.Placed && s.Item == "" { // of a subagent, its report is read again
		from = was.Place
	}
	f := store.SearchFile{Host: p.host, Harness: src.Harness, Session: s.Session, Item: s.Item, Device: s.Device, Inode: s.Inode, Size: s.Size}
	read := func(put func(harness.SaidPart) error) error { return src.Files.ReadSaid(p.ctx, s, from, put) }
	err := p.take(at, f, from, read)
	if errors.Is(err, harness.ErrTakenBack) {
		from = 0
		err = p.take(at, f, from, read)
	}
	return err
}

// waits reports whether the transcript at a place, which couldn't be read,
// waits to be tried again.
func (p *pass) waits(at place, size int64) bool {
	r, failed := p.retries[at]
	if r.size != size {
		r.wait = min(r.wait, tryChanged)
	}
	if !failed || !p.o.Now().Before(r.failed.Add(r.wait)) {
		return false
	}
	p.unread++
	return true
}

// take puts the parts that read gives of f, the transcript at a place, in the
// index: those from its start in place of what it has, others after it. It fails
// with harness.ErrTakenBack where those after from can't go beside what it has.
func (p *pass) take(at place, f store.SearchFile, from int64, read func(put func(harness.SaidPart) error) error) error {
	start, size, afresh := p.o.Now(), f.Size, from == 0
	f.Placed = !afresh
	var stopped error
	err := read(func(part harness.SaidPart) error {
		if setting, read := p.o.Setting(); read && setting == model.SearchOff {
			stopped = errTurnedOff
			return stopped
		}
		if part.Folder != "" && p.o.LeaveOut != nil && p.o.LeaveOut(part.Folder) {
			part.LeftOut = true
		}
		f.Place, f.LeftOut, f.Size = part.Offset, part.LeftOut, size
		f.Placed = f.Placed || part.Placed || part.Folder != ""
		if !part.End && !part.LeftOut {
			f.Size = part.Offset // so that a pass stopped here goes on from it
		}
		if stopped = p.index.PutSaid(p.ctx, f, part, afresh); stopped != nil {
			return stopped
		}
		p.files[at], p.wrote, afresh = f, true, false
		if part.LeftOut {
			return errLeftOut
		}
		return nil
	})
	switch {
	case stopped != nil:
		return stopped
	case p.ctx.Err() != nil:
		return p.ctx.Err()
	case err == nil, errors.Is(err, errLeftOut):
		delete(p.retries, at)
		delete(p.warned, at.session+at.item)
	case errors.Is(err, harness.ErrTakenBack) && from > 0, errors.Is(err, node.ErrNotAnswering):
		return err
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, harness.ErrPlaceNotOfFile):
		// Deleted or replaced since it was listed, which the next pass sees.
	default:
		p.unread++
		wait := min(max(p.retries[at].wait*2, tryAgain), tryAtMost)
		p.retries[at] = retry{failed: p.o.Now(), wait: wait, size: size}
		p.warn(p.o.Log, at.session+at.item, "can't read a transcript to index", err.Error())
	}
	p.o.Rest(p.ctx, min(p.o.Now().Sub(start), maxRest))
	return nil
}

// gone reads attn's copies of the transcripts their harness no longer has, and
// records where each conversation can be read now: those listed as sources says,
// and one that isn't as unlisted says of its harness. Of a harness whose list
// wasn't whole, one may still be there: it stays where it was last read, unless attn
// has a copy.
func (p *pass) gone(sources map[string]model.SaidSource, unlisted map[string]store.Unlisted) error {
	for _, src := range p.from {
		if src.Copies == nil {
			continue
		}
		kept, err := src.Copies.Kept(p.ctx)
		if err != nil {
			p.warn(p.o.Log, "copies", "can't list attn's copies of transcripts to index", err.Error())
			return nil
		}
		delete(p.warned, "copies")
		for _, row := range kept {
			if _, there := sources[row.SessionID]; there {
				continue
			}
			sources[row.SessionID] = model.SaidInCopy
			if err := p.copy(src, row); err != nil {
				return err
			}
		}
	}
	if maps.Equal(sources, p.sources) && maps.Equal(unlisted, p.unlisted) && !p.copied {
		return nil
	}
	if err := p.index.PutSources(p.ctx, p.host, sources, unlisted); err != nil {
		return err
	}
	p.sources, p.unlisted, p.wrote = sources, unlisted, true
	// One that comes back is read anew.
	maps.DeleteFunc(p.files, func(at place, f store.SearchFile) bool {
		_, there := sources[at.session]
		if there || unlisted[f.Harness] != store.UnlistedDeleted {
			return false
		}
		delete(p.changed, at.session)
		delete(p.retries, at)
		return true
	})
	return nil
}

// copy reads what the index lacks of a transcript from attn's copy of it,
// which keeps the transcript's offsets.
func (p *pass) copy(src Source, row store.KeptTranscript) error {
	at := place{session: row.SessionID}
	was := p.files[at]
	if was.LeftOut || was.Size >= row.Bytes && was.Size > 0 || p.waits(at, row.Bytes) {
		return nil
	}
	p.copied = true
	from := int64(0)
	if was.Placed {
		from = was.Place
	}
	f := store.SearchFile{Harness: src.Harness, Session: row.SessionID, Size: row.Bytes}
	return p.take(at, f, from, func(put func(harness.SaidPart) error) error {
		return p.readCopy(src, row.SessionID, from, put)
	})
}

// readCopy streams session's copy to the harness's reader.
func (p *pass) readCopy(src Source, session string, from int64, put func(harness.SaidPart) error) error {
	r, w := io.Pipe()
	var writing sync.WaitGroup
	writing.Go(func() { w.CloseWithError(src.Copies.Read(p.ctx, session, w)) })
	err := src.Files.ReadSaidCopy(p.ctx, r, from, put)
	r.CloseWithError(errLeftOut) // the reader may stop before the copy ends
	writing.Wait()
	return err
}
