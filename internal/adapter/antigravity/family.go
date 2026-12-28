package antigravity

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"regexp"
	"slices"
	"time"

	"github.com/samsar/attn/internal/harness"
)

// head is what the first line of a transcript says of its conversation, which
// never changes.
type head struct {
	// parent is the agent that began it as a subagent, "" for none: the sender
	// of the message that a subagent's transcript begins with.
	parent string
	// begins is the line's beginning, its time and first words included: two
	// transcripts that share it can share what follows, up to any line.
	begins string
}

const (
	// headBytes is how much of the first line is read, and beginBytes how much
	// of it is kept.
	headBytes  = 4 << 10
	beginBytes = 512
)

// sender is who the message is from that a line holds, in the line as it is.
var sender = regexp.MustCompile(`\[Message\] timestamp=\S* sender=([0-9A-Za-z][0-9A-Za-z-]{0,127}) `)

// head reads s's; an empty one while it has no whole line.
func (s *source) head() (head, error) {
	b, err := s.read(0, min(s.end, headBytes))
	if err != nil || len(b) == 0 {
		return head{}, err
	}
	begins, _, _ := bytes.Cut(b, []byte{'\n'})
	h := head{begins: string(begins[:min(len(begins), beginBytes)])}
	first := lineStart.FindSubmatch(b)
	from := sender.FindSubmatch(b)
	if first != nil && from != nil && string(first[1]) == "0" && string(first[2]) == lineMessage && string(from[1]) != fromAgy {
		h.parent = string(from[1])
	}
	return h, nil
}

// headOf is the head of conversation id's transcript; fs.ErrNotExist for one
// that has none, or has nothing in it yet.
func (t *transcripts) headOf(ctx context.Context, id string) (head, error) {
	t.mu.Lock()
	h, ok := t.heads[id]
	t.mu.Unlock()
	if ok {
		return h, nil
	}
	h, err := ask(ctx, t, id, func(context.Context) (_ head, err error) {
		s, err := t.transcript(id)
		if err != nil {
			return head{}, err
		}
		defer func() { err = errors.Join(err, s.Close()) }()
		h, err := s.head()
		if err == nil && h.begins == "" {
			err = fs.ErrNotExist
		}
		return h, err
	})
	if err != nil {
		return head{}, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	const maxCachedHeads = 1024
	if _, exists := t.heads[id]; !exists && len(t.heads) >= maxCachedHeads {
		for old := range t.heads {
			delete(t.heads, old)
			break
		}
	}
	t.heads[id] = h
	return h, nil
}

// descends is nil when conversation id is a subagent of root's, or one of
// theirs, and fs.ErrNotExist when it isn't.
func (t *transcripts) descends(ctx context.Context, id, root string) error {
	for range maxDepth {
		h, err := t.headOf(ctx, id)
		switch {
		case err != nil:
			return err
		case h.parent == root:
			return nil
		case h.parent == "":
			return fs.ErrNotExist
		}
		id = h.parent
	}
	return fs.ErrNotExist
}

// everyHead is the head of every transcript there is, by conversation. It
// fails, rather than leave one out, when any can't be read, and says which.
func (t *transcripts) everyHead(ctx context.Context) (map[string]head, error) {
	folders, err := ask(ctx, t, "", func(context.Context) ([]os.DirEntry, error) { return os.ReadDir(t.brain) })
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, &harness.TokensError{Err: err}
	}
	heads := make(map[string]head, len(folders))
	for _, f := range folders {
		id := f.Name()
		if !conversationID.MatchString(id) {
			continue
		}
		h, err := t.headOf(ctx, id)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, &harness.TokensError{SessionID: id, Err: err}
		}
		heads[id] = h
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	maps.DeleteFunc(t.heads, func(id string, _ head) bool { _, there := heads[id]; return !there })
	maps.DeleteFunc(t.copies, func(id string, _ copied) bool { _, there := heads[id]; return !there })
	maps.DeleteFunc(t.earlier, func(id string, _ earlier) bool { _, there := heads[id]; return !there })
	maps.DeleteFunc(t.odd, func(id string, _ oddRun) bool { _, there := heads[id]; return !there })
	return heads, nil
}

// listedFor is how long a listing of the transcripts serves the conversations
// whose files are asked for one after another.
const listedFor = 5 * time.Second

// listing is everyHead, as of listedFor ago at most unless fresh.
func (t *transcripts) listing(ctx context.Context, fresh bool) (map[string]head, error) {
	t.mu.Lock()
	listed, at := t.listed, t.listedAt
	t.mu.Unlock()
	if !fresh && !at.IsZero() && time.Since(at) < listedFor {
		return listed, nil
	}
	heads, err := t.everyHead(ctx)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.listed, t.listedAt = heads, time.Now()
	return heads, nil
}

// under are root's subagents among heads, and theirs, in a stable order.
func under(heads map[string]head, root string) []string {
	var out []string
	for at := []string{root}; len(at) > 0; {
		var next []string
		for id, h := range heads {
			if h.parent != "" && slices.Contains(at, h.parent) && id != root && !slices.Contains(out, id) {
				next = append(next, id)
			}
		}
		slices.Sort(next)
		out, at = append(out, next...), next
	}
	return out
}
