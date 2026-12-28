package antigravity

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/textutil"
)

// agy writes what a response used in the line of the reply, or of the
// compaction, that it was. A rewind takes no line away, and a reply after it has
// a line of its own, so what a file says is all its conversation used. A fork's
// file begins with the first step after the fork.

// tokenBytes caps what one read for the token counts takes in; the next pass
// reads on.
const tokenBytes = 32 << 20

// errStrange means that attn can make out none of what a transcript has to count.
var errStrange = errors.New("agy writes it in a way this attn doesn't know, so its tokens aren't counted yet")

// TokenFiles returns conversation sessionID's transcript, then those of its
// subagents, each as it is now. It fails, rather than leave one out, when any
// that may be one is there and can't be read. One that is gone, agy's whole
// folder too, is left out, and counts a second time if it comes back.
func (t *transcripts) TokenFiles(sessionID, _ string) ([]harness.TokenFile, error) {
	if !conversationID.MatchString(sessionID) {
		return nil, nil
	}
	ctx := context.Background()
	heads, err := t.listing(ctx, false)
	if err != nil {
		return nil, err
	}
	var files []harness.TokenFile
	for _, id := range append([]string{sessionID}, under(heads, sessionID)...) {
		path := t.transcriptPath(id)
		info, err := ask(ctx, t, id, func(context.Context) (fs.FileInfo, error) { return t.stat(path) })
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, &harness.TokensError{SessionID: id, Err: err}
		}
		if info.Mode().IsRegular() {
			dev, ino, _ := platform.FileID(info)
			files = append(files, harness.TokenFile{Path: path, Subagents: id != sessionID, Device: dev, Inode: ino, Size: info.Size()})
		}
	}
	return files, nil
}

// ReadTokens reads f on from place, as harness.Tokens says. What it goes by can take
// more time than one read has: it stays at place then, and the next goes on. Nor does
// it leave behind what attn can't make out, until a line it can follows.
func (t *transcripts) ReadTokens(_ string, f harness.TokenFile, from harness.TokenPlace, loc *time.Location, maxBytes int64) (harness.TokenRead, error) {
	rel, err := filepath.Rel(t.brain, f.Path)
	id, _, _ := strings.Cut(rel, string(filepath.Separator))
	if err != nil || !conversationID.MatchString(id) || t.transcriptPath(id) != f.Path {
		return harness.TokenRead{}, errors.New("not an Antigravity transcript")
	}
	ctx := context.Background()
	stays := harness.TokenRead{Place: from}
	stays.Place.Device, stays.Place.Inode = f.Device, f.Inode
	if t.stillStrange(id, f, from) {
		return harness.TokenRead{}, ofFile(id, errStrange)
	}
	elsewhere, whole, err := t.shared(ctx, id)
	if err != nil {
		return harness.TokenRead{}, err
	}
	if !whole {
		return stays, nil
	}
	before, err := t.before(ctx, id, from)
	if err != nil {
		return harness.TokenRead{}, ofFile(id, err)
	}
	if !before.whole {
		return stays, nil
	}
	r := tokenReading{loc: loc, place: from, elsewhere: elsewhere, counted: before.counted(), model: before.model}
	r.counted.add(from.LastResponse) // it can be further back than that
	r, err = t.count(ctx, id, r, min(maxBytes, tokenBytes))
	if err == nil && r.strange {
		err = errStrange
	}
	if err != nil {
		return harness.TokenRead{}, ofFile(id, err)
	}
	return r.found(), nil
}

// ofFile is err, met in reading conversation id's transcript, as harness.Tokens tells
// it.
func ofFile(id string, err error) error {
	if errors.Is(err, harness.ErrPlaceNotOfFile) {
		return harness.ErrPlaceNotOfFile
	}
	return &harness.TokensError{SessionID: id, Err: err}
}

// at opens conversation id's transcript to read it on from place.
func (t *transcripts) at(id string, place harness.TokenPlace) (*source, error) {
	s, err := t.transcript(id)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, harness.ErrPlaceNotOfFile // gone since it was listed
	}
	if err != nil {
		return nil, err
	}
	if place != (harness.TokenPlace{}) && (place.Device != s.device || place.Inode != s.inode || s.size < place.Offset) {
		return nil, errors.Join(harness.ErrPlaceNotOfFile, s.Close())
	}
	return s, nil
}

// before is what id's transcript says before place, from where the last call for it
// came to.
func (t *transcripts) before(ctx context.Context, id string, place harness.TokenPlace) (earlier, error) {
	if place.Offset == 0 {
		return earlier{whole: true}, nil
	}
	t.mu.Lock()
	was := t.earlier[id]
	t.mu.Unlock()
	if was.file != place.Inode || was.at != place.Offset {
		was = earlier{file: place.Inode, at: place.Offset, reached: place.Offset}
	}
	if was.whole {
		return was, nil
	}
	now, err := ask(ctx, t, id, func(ctx context.Context) (_ earlier, err error) {
		s, err := t.at(id, place)
		if err != nil {
			return earlier{}, err
		}
		defer func() { err = errors.Join(err, s.Close()) }()
		return was.on(ctx, s)
	})
	if err == nil {
		t.mu.Lock()
		defer t.mu.Unlock()
		boundMap(t.earlier, id, 1024)
		t.earlier[id] = now
	}
	return now, err
}

// count is r with what id's transcript has from its place on, maxBytes of it at most.
func (t *transcripts) count(ctx context.Context, id string, r tokenReading, maxBytes int64) (tokenReading, error) {
	t.mu.Lock()
	r.odd = t.odd[id]
	t.mu.Unlock()
	now, err := ask(ctx, t, id, func(ctx context.Context) (_ tokenReading, err error) {
		s, err := t.at(id, r.place)
		if err != nil {
			return tokenReading{}, err
		}
		defer func() { err = errors.Join(err, s.Close()) }()
		return r.on(ctx, s, maxBytes)
	})
	if err == nil {
		t.mu.Lock()
		defer t.mu.Unlock()
		boundMap(t.odd, id, 1024)
		t.odd[id] = now.odd
		if now.place.Offset != r.place.Offset {
			delete(t.earlier, id) // the next goes on from another place
		}
	}
	return now, err
}

// oddRun is the lines after the place that the token counts of a transcript came to
// that attn can't make out: it is read on where the last read stopped.
type oddRun struct {
	file     uint64 // its inode
	from, to int64
	lines    int64
}

// stillStrange reports whether f, id's transcript, has nothing since from but lines
// that attn has read already, and can't make out.
func (t *transcripts) stillStrange(id string, f harness.TokenFile, from harness.TokenPlace) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	run := t.odd[id]
	return run.file == f.Inode && run.from == from.Offset && run.to == f.Size && run.lines >= oddLines
}

// copied is what a transcript says that another begins as: its responses, as far as it
// has been read.
type copied struct {
	file      uint64 // its inode
	offset    int64
	responses []string
	whole     bool
}

// on is c with what s has since, as far as the time goes.
func (c copied) on(ctx context.Context, s *source) (copied, error) {
	same, err := s.startsLine(c.offset)
	if err != nil {
		return c, err
	}
	if !same || c.file != s.inode {
		c = copied{file: s.inode}
	}
	s.inParts(ctx)
	c.responses = slices.Clone(c.responses)
	err = s.forward(ctx, c.offset, func(sp span) (bool, error) {
		l, ok, err := s.line(sp)
		if err != nil {
			return false, err
		}
		if c.offset = sp.stop; ok && l.counts() {
			c.responses = append(c.responses, l.identity())
		}
		return true, nil
	})
	c.whole = c.offset == s.end
	return c, err
}

// shared are the responses that another transcript has too, of those that begin
// as id's does: a fork that took its earlier replies along would have them. attn
// counts none it finds in two, as it can't tell whose they are, so they count
// only if they did before the fork. whole says that those have been read through.
func (t *transcripts) shared(ctx context.Context, id string) (responses map[string]bool, whole bool, err error) {
	heads, err := t.listing(ctx, false)
	if _, listed := heads[id]; err == nil && !listed {
		heads, err = t.listing(ctx, true) // it was begun since
	}
	if err != nil {
		return nil, false, err
	}
	responses, whole = map[string]bool{}, true
	for other, h := range heads {
		if other == id || h.begins != heads[id].begins {
			continue
		}
		theirs, err := t.copy(ctx, other)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, false, &harness.TokensError{SessionID: other, Err: err}
		}
		whole = whole && theirs.whole
		for _, r := range theirs.responses {
			responses[r] = true
		}
	}
	return responses, whole, nil
}

// copy reads on what conversation id's transcript says as one that another begins as.
func (t *transcripts) copy(ctx context.Context, id string) (copied, error) {
	t.mu.Lock()
	was := t.copies[id]
	t.mu.Unlock()
	now, err := ask(ctx, t, id, func(ctx context.Context) (_ copied, err error) {
		s, err := t.transcript(id)
		if err != nil {
			return copied{}, err
		}
		defer func() { err = errors.Join(err, s.Close()) }()
		return was.on(ctx, s)
	})
	if err == nil {
		t.mu.Lock()
		defer t.mu.Unlock()
		boundMap(t.copies, id, 1024)
		t.copies[id] = now
	}
	return now, err
}

func boundMap[V any](m map[string]V, key string, limit int) {
	if _, exists := m[key]; !exists && len(m) >= limit {
		for old := range m {
			delete(m, old)
			break
		}
	}
}

type dayModel struct{ day, model string }

// tokenReading is a transcript's read under way: the zone days are in, where it
// is, and what it counted.
type tokenReading struct {
	loc   *time.Location
	place harness.TokenPlace
	// elsewhere are the responses not to count, and counted those counted.
	elsewhere map[string]bool
	counted   recent
	model     string // the last named
	days      map[dayModel]*harness.TokenDay
	odd       oddRun // what follows the place
	// unfinished says that the place is as far as this can come: what follows it is
	// a line without its end yet, or a few that attn can't make out. strange says that
	// those are no accident, and that there was nothing else.
	unfinished, strange bool
}

// on is r with the lines of s from r.place on, until they come to maxBytes or the
// time is up.
func (r tokenReading) on(ctx context.Context, s *source, maxBytes int64) (tokenReading, error) {
	r.place.Device, r.place.Inode, r.days = s.device, s.inode, map[dayModel]*harness.TokenDay{}
	from := r.place.Offset
	if r.odd.file != s.inode || r.odd.from != from || r.odd.to > s.end {
		r.odd = oddRun{file: s.inode, from: from, to: from}
	}
	s.inParts(ctx)
	begun := r.odd.to
	err := s.forward(ctx, begun, func(sp span) (bool, error) {
		l, ok, err := s.line(sp)
		if err != nil {
			return false, err
		}
		if r.odd.to = sp.stop; ok {
			r.place.Offset, r.place.Skipped = sp.stop, r.place.Skipped+r.odd.lines
			r.odd.from, r.odd.lines = sp.stop, 0
			r.take(l)
		} else {
			r.odd.lines++
		}
		return sp.stop-begun < maxBytes, nil
	})
	if err != nil || r.odd.to < s.end {
		return r, err
	}
	// So many that it says so are for the next read, which has nothing else to tell.
	r.unfinished = r.place.Offset < s.size && r.odd.lines < oddLines
	// A place is after a line that attn knew.
	r.strange = r.place.Offset == from && writtenAnew(r.odd.lines, from > 0)
	return r, nil
}

func (r *tokenReading) take(l entry) {
	if l.long {
		if l.goesOn() {
			r.place.Skipped++
		}
		return
	}
	r.model = cmp.Or(textutil.Clean(l.Model, nameRunes), r.model)
	if !l.counts() || l.at.IsZero() {
		return
	}
	id := l.identity()
	if r.elsewhere[id] || !r.counted.add(id) {
		return
	}
	r.place.LastResponse = id
	k := dayModel{day: l.at.In(r.loc).Format(time.DateOnly), model: r.model}
	d := r.days[k]
	if d == nil {
		d = &harness.TokenDay{Day: k.day, Model: k.model}
		r.days[k] = d
	}
	d.Responses++
	d.Input += l.Input
	d.CacheRead += l.CacheRead
	d.Output += l.Output
}

// found is what the reading did, in a stable order.
func (r *tokenReading) found() harness.TokenRead {
	out := harness.TokenRead{Place: r.place, Unfinished: r.unfinished}
	for _, d := range r.days {
		out.Days = append(out.Days, *d)
	}
	slices.SortFunc(out.Days, func(a, b harness.TokenDay) int {
		return cmp.Or(cmp.Compare(a.Day, b.Day), cmp.Compare(a.Model, b.Model))
	})
	return out
}
