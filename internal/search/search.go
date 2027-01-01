// Package search is attn's index of what was said in every conversation that the
// harnesses of this machine's agents keep, and of its hosts', and in those they
// deleted that attn has a copy of. In the daemon's background it reads what is new
// in their transcripts (harness.Searched; on a host, node.Speaks) into a database of
// its own (store.SearchIndex), and finds words in it. The index is a cache, but for
// the words of conversations whose transcripts are gone: damaged, it is deleted and
// built again, and nothing else of attn's waits on it.
package search

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/words"
)

const (
	// lookEvery is how often the index looks for what was written, and
	// openAgain how long it waits to open an index it couldn't.
	lookEvery = 2 * time.Second
	openAgain = 30 * time.Second
	// findWait is the longest a search may take, and bestWait one that a view of
	// something else waits for.
	findWait = time.Second
	bestWait = 300 * time.Millisecond
	// MaxFound is the most conversations a search returns, and each how many
	// of one's messages.
	MaxFound = 50
	each     = 3
)

// ErrTookTooLong means a search was given up on.
var ErrTookTooLong = errors.New("searching the conversations took too long")

// UnavailableError means there is no index to search now, and says why.
type UnavailableError struct {
	State model.SearchState
	Why   string
}

func (e *UnavailableError) Error() string { return model.SearchNote(e.State, e.Why) }

// errRepairing is a search of an index found damaged, until it is deleted.
var errRepairing = &UnavailableError{State: model.SearchBuilding, Why: whyDamaged}

// Source is a harness whose conversations are indexed: its id, Files, which reads
// them, and Copies those it deleted; nil for none.
type Source struct {
	Harness string
	Files   harness.Searched
	Copies  Copies
}

// Copies gives the transcripts attn keeps of those the harness deleted.
type Copies interface {
	Kept(ctx context.Context) ([]store.KeptTranscript, error)
	// Read writes session's to w.
	Read(ctx context.Context, session string, w io.Writer) error
}

type Options struct {
	// Path is the index's file; Open opens it, failing with
	// store.ErrSearchDamaged where it must be built again, and Remove deletes
	// it once closed.
	Path   string
	Open   func(ctx context.Context, path string) (store.SearchIndex, error)
	Remove func(path string) error
	// Sources are the harnesses that attn runs here and can read. What the index
	// has of any other is deleted, but only where config.yaml says which are on
	// (HarnessesRead): with a harnesses: section attn can't read, one that is on
	// isn't among them.
	Sources       []Source
	HarnessesRead bool
	// Hosts are the hosts attn has, and whether those are all: what was said on
	// any other is deleted then. Nil for a daemon with none.
	Hosts func() (hosts []Host, all bool)
	// LeaveOut reports whether conversations in folder aren't indexed: the
	// chief of staff's.
	LeaveOut func(folder string) bool
	// Setting is config.yaml's search:, and whether it was read: until it is,
	// nothing is indexed, or deleted.
	Setting func() (s model.SearchSetting, read bool)
	// Changed, when set, is told that the index came to stand otherwise: ready,
	// say, once every transcript is read.
	Changed func()
	Now     func() time.Time
	// Rest waits between transcripts, so that a long pass leaves the machine to
	// others.
	Rest func(ctx context.Context, d time.Duration)
	Log  *slog.Logger
}

// Index is the index and what keeps it. It is safe for concurrent use; one
// pass runs at a time.
type Index struct {
	o Options

	// mu guards the index in use, nil while there is none, and what is said of
	// it. It is never held while the index is read or written.
	mu     sync.Mutex
	open   *opened
	status model.SearchStatus

	// passing is held by a pass, and by a rebuild, which ends the one under way
	// with stop, guarded by mu.
	passing sync.Mutex
	stop    context.CancelFunc
	// rebuilds is how many rebuilds wait for passing, guarded by mu: a pass
	// that takes it first gives it up.
	rebuilds int
	wake     chan struct{}
	// beside are the passes over hosts.
	beside sync.WaitGroup

	// The rest is a pass's own, under passing: here is what passes remember of
	// this machine's conversations, failed what was last logged of the index
	// itself, openAt when to try opening it again, and damagedAt when it was last
	// found damaged.
	here              *machine
	failed            string
	openAt, damagedAt time.Time
}

// opened is an index with the searches and the passes over hosts under way in it,
// which closing it waits for. The rest is guarded by Index.mu: the damage one found,
// for the next pass to repair, each host's conversations, and the hosts attn has
// (named).
type opened struct {
	store.SearchIndex
	using   sync.WaitGroup
	damaged error
	hosts   map[string]*host
	named   []Host
}

func New(o Options) *Index {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Rest == nil {
		o.Rest = rest
	}
	ix := &Index{o: o, wake: make(chan struct{}, 1)}
	ix.status.State = model.SearchBuilding
	ix.forget()
	return ix
}

func rest(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// stopWait is how long a pass under way has to end once attn stops. It looks between
// lines, so one that takes longer waits on files that don't answer.
const stopWait = 3 * time.Second

// Run keeps the index until ctx ends, then closes it. A pass that a stalled volume
// holds up is left behind, the index open: what is written of it is whole, and the
// daemon isn't kept from ending.
func (ix *Index) Run(ctx context.Context) {
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		ix.run(ctx)
	}()
	<-ctx.Done()
	late := time.NewTimer(stopWait)
	defer late.Stop()
	select {
	case <-ended:
	case <-late.C:
		ix.o.Log.Warn("stopping while a harness's files don't answer: the search index is left as it is")
	}
}

func (ix *Index) run(ctx context.Context) {
	defer ix.beside.Wait()
	defer ix.end()
	look := time.NewTicker(lookEvery)
	defer look.Stop()
	for {
		ix.Pass(ctx)
		ix.PassHosts(ctx)
		select {
		case <-ctx.Done():
			return
		case <-look.C:
		case <-ix.wake:
		}
	}
}

func (ix *Index) end() {
	ix.passing.Lock()
	defer ix.passing.Unlock()
	if err := ix.close(); err != nil {
		ix.o.Log.Error("close the search index", "err", err)
	}
}

// Status says how the index stands.
func (ix *Index) Status() model.SearchStatus {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	s := ix.status
	s.Harnesses = ix.harnesses()
	if ix.open != nil {
		hosts, unread := ix.open.standing()
		s.Hosts, s.Unread = hosts, s.Unread+unread
	}
	return s
}

// harnesses are the ids of those it indexes.
func (ix *Index) harnesses() []string {
	ids := make([]string, len(ix.o.Sources))
	for i, s := range ix.o.Sources {
		ids[i] = s.Harness
	}
	return ids
}

// setStatus changes what is said of the index, under mu.
func (ix *Index) setStatus(change func(*model.SearchStatus)) {
	ix.mu.Lock()
	was := ix.status.State
	change(&ix.status)
	is := ix.status.State
	ix.mu.Unlock()
	if is != was && ix.o.Changed != nil {
		ix.o.Changed()
	}
}

// read runs fn, a read of the index in use, or says why there is none. An index
// fn finds damaged is built again by the next pass, as only a pass deletes one.
func (ix *Index) read(fn func(store.SearchIndex) error) error {
	ix.mu.Lock()
	in := ix.open
	switch {
	case in == nil:
		defer ix.mu.Unlock()
		return &UnavailableError{State: ix.status.State, Why: ix.status.Why}
	case in.damaged != nil:
		defer ix.mu.Unlock()
		return errRepairing
	}
	in.using.Add(1)
	ix.mu.Unlock()
	defer in.using.Done()
	err := fn(in)
	if !errors.Is(err, store.ErrSearchDamaged) {
		return err
	}
	ix.damage(in, err)
	return errRepairing
}

// damage has the next pass, begun at once, repair in, in which err was found.
func (ix *Index) damage(in *opened, err error) {
	ix.mu.Lock()
	in.damaged = err
	ix.interrupt()
	ix.mu.Unlock()
	ix.setStatus(func(s *model.SearchStatus) { s.State, s.Why = model.SearchBuilding, whyDamaged })
	ix.look()
}

// interrupt ends the pass under way, if any. Callers hold mu.
func (ix *Index) interrupt() {
	if ix.stop != nil {
		ix.stop()
	}
}

// look has Run begin a pass at once.
func (ix *Index) look() {
	select {
	case ix.wake <- struct{}{}:
	default:
	}
}

// Find returns the conversations where one message holds each of query's words,
// the last spoken in first, up to limit, at most MaxFound, with what the search
// may have missed.
func (ix *Index) Find(ctx context.Context, query string, limit int) (model.Found, error) {
	if limit <= 0 || limit > MaxFound {
		limit = MaxFound
	}
	st := ix.Status()
	out := model.Found{Search: query, Conversations: []model.FoundConversation{}, State: st.State, Note: st.Note()}
	hits, total, err := ix.find(ctx, findWait, query, each, limit)
	if err != nil {
		return model.Found{}, err
	}
	typed := words.Parse(query)
	out.Matching = total
	for _, h := range hits {
		if n := len(out.Conversations); n == 0 || out.Conversations[n-1].SessionID != h.Session || out.Conversations[n-1].Host != h.Host {
			out.Conversations = append(out.Conversations, model.FoundConversation{
				Host: h.Host, Harness: h.Harness, SessionID: h.Session, Title: h.Title, Cwd: h.Folder, LastAt: h.LastAt, Source: h.Source, Matches: h.Matches,
			})
		}
		c := &out.Conversations[len(out.Conversations)-1]
		c.Said = append(c.Said, saidLine(h, typed))
	}
	return out, nil
}

// Best returns the message that matches query best in every conversation that
// has one.
func (ix *Index) Best(ctx context.Context, query string) (map[store.ConversationKey]Hit, error) {
	hits, _, err := ix.find(ctx, bestWait, query, 1, 0)
	if err != nil {
		return nil, err
	}
	typed := words.Parse(query)
	out := make(map[store.ConversationKey]Hit, len(hits))
	for _, h := range hits {
		out[store.ConversationKey{Host: h.Host, Session: h.Session}] = Hit{Score: h.Score, At: h.At, typed: typed, hit: h}
	}
	return out, nil
}

// Hit is a message found, when it was said, and how well it matches: the lower,
// the better.
type Hit struct {
	Score float64
	At    time.Time
	typed words.Query
	hit   store.SaidHit
}

// Line is the message's line around the words.
func (h Hit) Line() model.SaidLine { return saidLine(h.hit, h.typed) }

func saidLine(h store.SaidHit, typed words.Query) model.SaidLine {
	line, marks := typed.Line(h.Text)
	return model.SaidLine{Session: h.Session, Item: h.Item, Record: h.Record, Kind: h.Kind, At: h.At, Line: line, Marks: marks}
}

func (ix *Index) find(ctx context.Context, wait time.Duration, query string, each, limit int) (hits []store.SaidHit, total int, err error) {
	within, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	err = ix.read(func(index store.SearchIndex) error {
		hits, total, err = index.FindSaid(within, memory.Match(query), each, limit)
		if err != nil && within.Err() != nil && ctx.Err() == nil {
			return ErrTookTooLong
		}
		return err
	})
	return hits, total, err
}

// PromptsSince returns what you typed in every conversation at or after since, the
// newest first, up to limit.
func (ix *Index) PromptsSince(ctx context.Context, since time.Time, limit int) (out []store.SaidPrompt, err error) {
	ctx, cancel := context.WithTimeout(ctx, findWait)
	defer cancel()
	err = ix.read(func(index store.SearchIndex) error {
		out, err = index.PromptsSince(ctx, since, limit)
		return err
	})
	return out, err
}

// In returns what the index holds of c, or store.ErrNotFound.
func (ix *Index) In(ctx context.Context, c store.ConversationKey) (in store.SaidIn, err error) {
	err = ix.read(func(index store.SearchIndex) error {
		in, err = index.SaidIn(ctx, c)
		return err
	})
	return in, err
}

// Said returns a page of what the index has of c, or of item, a subagent of its.
func (ix *Index) Said(ctx context.Context, c store.ConversationKey, item string, q store.SaidQuery) (page store.SaidPage, err error) {
	err = ix.read(func(index store.SearchIndex) error {
		page, err = index.SaidAround(ctx, c, item, q)
		return err
	})
	return page, err
}

// Rebuild deletes the index, to be built again from the transcripts there are:
// text with none left is lost.
func (ix *Index) Rebuild() error {
	switch s, read := ix.o.Setting(); {
	case !read:
		return &UnavailableError{State: model.SearchFailed, Why: whyUnread}
	case s == model.SearchOff:
		return &UnavailableError{State: model.SearchTurnedOff}
	}
	ix.mu.Lock()
	ix.rebuilds++
	ix.interrupt()
	ix.mu.Unlock()
	ix.passing.Lock()
	defer ix.passing.Unlock()
	ix.mu.Lock()
	ix.rebuilds--
	ix.mu.Unlock()
	if err := ix.remove(); err != nil {
		return err
	}
	ix.setStatus(func(s *model.SearchStatus) { *s = model.SearchStatus{State: model.SearchBuilding} })
	ix.o.Log.Info("deleted the search index, to build it again")
	ix.look()
	return nil
}

// close closes the index once no search uses it. Callers hold passing.
func (ix *Index) close() error {
	ix.mu.Lock()
	was := ix.open
	ix.open = nil
	if was != nil {
		for _, h := range was.hosts {
			if h.stop != nil {
				h.stop()
			}
		}
	}
	ix.mu.Unlock()
	if was == nil {
		return nil
	}
	was.using.Wait()
	return was.Close()
}

// remove closes the index and deletes it. Callers hold passing.
func (ix *Index) remove() error {
	ix.forget()
	return errors.Join(ix.close(), ix.o.Remove(ix.o.Path))
}

// forget drops what passes remember of the index. Callers hold passing.
func (ix *Index) forget() { ix.here, ix.openAt = newMachine(""), time.Time{} }
