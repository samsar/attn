package local

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"sync"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/textutil"
)

const (
	// maxSpoken caps the conversations of a harness that are listed, the last
	// written to first, and maxMissedRunes why some aren't.
	maxSpoken      = 10_000
	maxMissedRunes = 200
	// subagentsEvery is how often every conversation's subagents are listed: those
	// of one just written to are each time.
	subagentsEvery = time.Minute
)

// spokenList is a harness's transcripts as they were last listed for the control
// plane's index, with their paths, which it is never given: the subagents' by
// conversation, with its size as they were, and when all were listed last.
type spokenList struct {
	mu        sync.Mutex // one listing at a time
	files     map[[2]string]harness.Spoken
	subagents map[string][]harness.Spoken
	sizes     map[string]int64
	listedAt  time.Time
}

// spokenLists is a list for each of harnesses that has one, none yet listed.
func spokenLists(harnesses []harness.Harness) map[string]*spokenList {
	lists := map[string]*spokenList{}
	for _, h := range harnesses {
		if _, ok := h.(harness.Searched); ok {
			lists[h.ID()] = &spokenList{}
		}
	}
	return lists
}

// spokenOf is harness id's list, and the harness; node.ErrNotSearched for one attn
// can't read what was said of.
func (n *Node) spokenOf(id string) (harness.Searched, *spokenList, error) {
	h, err := n.readable(id)
	if err != nil {
		return nil, nil, err
	}
	s, ok := h.(harness.Searched)
	if !ok {
		return nil, nil, fmt.Errorf("%w: %s", node.ErrNotSearched, h.Name())
	}
	return s, n.spoken[id], nil
}

var _ node.Speaks = (*Node)(nil)

// Spoken lists the transcripts of a harness's conversations and their subagents.
func (n *Node) Spoken(_ context.Context, q node.SpokenQuery) (node.SpokenList, error) {
	h, l, err := n.spokenOf(q.Harness)
	if err != nil {
		return node.SpokenList{}, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.list(h)
	b, err := json.Marshal(out)
	if err != nil {
		return node.SpokenList{}, fmt.Errorf("mark the conversations of %s: %w", q.Harness, err)
	}
	sum := sha256.Sum256(b)
	out.Mark = hex.EncodeToString(sum[:16])
	if out.Mark == q.Known {
		return node.SpokenList{Same: true, Mark: out.Mark}, nil
	}
	return out, nil
}

// list lists h's transcripts anew. Callers hold mu.
func (l *spokenList) list(h harness.Searched) node.SpokenList {
	var out node.SpokenList
	if d, ok := h.(harness.DeletedByYou); ok {
		out.DeletedByYou = d.DeletedByYou()
	}
	conversations, err := h.Conversations()
	switch {
	case errors.Is(err, harness.ErrNoTranscripts):
		out.None = true
		return out
	case err != nil:
		out.Missed = textutil.Clean(err.Error(), maxMissedRunes)
	}
	conversations = slices.SortedFunc(slices.Values(conversations), func(a, b harness.Spoken) int {
		return cmp.Or(b.ModTime.Compare(a.ModTime), cmp.Compare(a.Session, b.Session), cmp.Compare(a.Path, b.Path))
	})
	if len(conversations) > maxSpoken {
		conversations = conversations[:maxSpoken]
		out.Missed = fmt.Sprintf("it has more than %d conversations", maxSpoken)
	}
	all := time.Since(l.listedAt) >= subagentsEvery
	files, subagents, sizes := map[[2]string]harness.Spoken{}, map[string][]harness.Spoken{}, map[string]int64{}
	add := func(s harness.Spoken) {
		files[[2]string{s.Session, s.Item}] = s
		out.Spoken = append(out.Spoken, s)
	}
	for _, c := range conversations {
		if _, twice := files[[2]string{c.Session, ""}]; twice {
			continue
		}
		add(c)
		theirs := l.subagents[c.Session]
		if size, listed := l.sizes[c.Session]; all || !listed || size != c.Size {
			now, err := h.Subagents(c)
			if err != nil {
				out.Unread++
			} else {
				theirs = slices.SortedFunc(slices.Values(now), func(a, b harness.Spoken) int { return cmp.Compare(a.Item, b.Item) })
			}
		}
		subagents[c.Session], sizes[c.Session] = theirs, c.Size
		for _, s := range theirs {
			add(s)
		}
	}
	l.files, l.subagents, l.sizes = files, subagents, sizes
	if all {
		l.listedAt = time.Now()
	}
	return out
}

// ReadSaid reads what was said in a transcript Spoken listed.
func (n *Node) ReadSaid(ctx context.Context, q node.SaidQuery, take func(node.SaidPart) error) error {
	h, l, err := n.spokenOf(q.Harness)
	if err != nil {
		return err
	}
	l.mu.Lock()
	if l.files == nil { // the node restarted since
		l.list(h)
	}
	s, listed := l.files[[2]string{q.Session, q.Item}]
	l.mu.Unlock()
	if !listed || s.Device != q.Device || s.Inode != q.Inode {
		return node.ErrPlaceNotOfFile
	}
	if err := h.ReadSaid(ctx, s, q.From, take); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return node.ErrPlaceNotOfFile
		}
		return err
	}
	return nil
}
