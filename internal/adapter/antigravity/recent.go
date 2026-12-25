package antigravity

import (
	"cmp"
	"context"
	"hash/maphash"
	"slices"

	"github.com/samsar/attn/internal/textutil"
)

// recentResponses is how many responses back one is known again.
const recentResponses = 1024

// recent are the last responses counted, by a hash of each one's identity, so
// that one written again further on, as two agys on one conversation may write
// it, counts once.
type recent []uint64

var recentSeed = maphash.MakeSeed()

// add adds the response id is of, and reports whether it wasn't there.
func (r *recent) add(id string) bool {
	h := maphash.String(recentSeed, id)
	if slices.Contains(*r, h) {
		return false
	}
	*r = append((*r)[max(0, len(*r)-recentResponses+1):], h)
	return true
}

// earlier is what a transcript says before a place where the token counts go on:
// the last responses, and the model, as far back as one read goes. It is looked
// for in as many as it takes.
type earlier struct {
	file        uint64 // its inode
	at, reached int64
	ids         []string // of the responses, the last first
	model       string   // the last named
	whole       bool
}

// on is e with what s has before what e reached, as far as the time goes.
func (e earlier) on(ctx context.Context, s *source) (earlier, error) {
	s.inParts(ctx)
	e.ids = slices.Clone(e.ids)
	err := s.back(ctx, e.reached, func(sp span) (bool, error) {
		l, ok, err := s.line(sp)
		if err != nil {
			return false, err
		}
		e.reached = sp.start
		if ok && l.counts() {
			e.ids = append(e.ids, l.identity())
		}
		if ok {
			e.model = cmp.Or(e.model, textutil.Clean(l.Model, nameRunes))
		}
		return e.wants(), nil
	})
	e.whole = !e.wants()
	return e, err
}

func (e earlier) wants() bool {
	return e.reached > 0 && len(e.ids) < recentResponses && e.at-e.reached < scanBytes
}

// counted are the responses of e, as those of a count that goes on from there.
func (e earlier) counted() recent {
	var out recent
	for _, id := range slices.Backward(e.ids) {
		out.add(id)
	}
	return out
}
