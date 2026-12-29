package local

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// spoke is a harness whose conversations can be read for the index.
type spoke struct {
	bare
	harness.Searched
	files     []harness.Spoken
	subagents map[string][]harness.Spoken
	err       error
	listed    int // the times subagents were listed
	read      harness.Spoken
	readErr   error
}

func (s *spoke) Conversations() ([]harness.Spoken, error) { return s.files, s.err }

func (s *spoke) Subagents(c harness.Spoken) ([]harness.Spoken, error) {
	s.listed++
	return s.subagents[c.Session], nil
}

func (*spoke) DeletedByYou() bool { return true }

func (s *spoke) ReadSaid(_ context.Context, sp harness.Spoken, from int64, take func(harness.SaidPart) error) error {
	s.read = sp
	return errors.Join(take(harness.SaidPart{Offset: from + 1, End: true}), s.readErr)
}

// A node lists its transcripts, the last written to first, again only as they
// changed, and reads one by what it listed.
func TestSpoken(t *testing.T) {
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	file := func(session, item string, size int64) harness.Spoken {
		return harness.Spoken{Session: session, Item: item, Path: "/there/" + session + item, Device: 1, Inode: 2, Size: size, ModTime: at.Add(time.Duration(size) * time.Second)}
	}
	s := &spoke{id: "codex", obs: &fakeObserver{}, files: []harness.Spoken{file("a", "", 1), file("b", "", 2)},
		subagents: map[string][]harness.Spoken{"a": {file("a", "k2", 1), file("a", "k1", 1)}}}
	n := New(harness.NewRegistry(s, bare{id: "bare", obs: &fakeObserver{}}), Options{Log: slog.New(slog.DiscardHandler)})
	if !slices.Contains(n.Info().Capabilities, model.CapSaid) {
		t.Errorf("it says it can do %q", n.Info().Capabilities)
	}
	list := func(known string) node.SpokenList {
		t.Helper()
		l, err := n.Spoken(t.Context(), node.SpokenQuery{Harness: "codex", Known: known})
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	first := list("")
	ids := make([]string, 0, len(first.Spoken))
	for _, sp := range first.Spoken {
		ids = append(ids, sp.Session+sp.Item)
	}
	if !slices.Equal(ids, []string{"b", "a", "ak1", "ak2"}) || !first.DeletedByYou || first.Missed != "" || first.None {
		t.Errorf("listed %q, %+v", ids, first)
	}
	slices.Reverse(s.files)
	if again := list(first.Mark); !again.Same || again.Spoken != nil || s.listed != 2 {
		t.Errorf("unchanged: %+v, subagents listed %d times", again, s.listed)
	}
	s.files[1] = file("a", "", 5)
	if l := list(first.Mark); l.Same || l.Mark == first.Mark || l.Spoken[0].Session != "a" || s.listed != 3 {
		t.Errorf("one grown: %+v, subagents listed %d times", l, s.listed)
	}

	var parts []node.SaidPart
	q := node.SaidQuery{Harness: "codex", Session: "a", Item: "k1", Device: 1, Inode: 2, From: 7}
	read := func() error {
		return n.ReadSaid(t.Context(), q, func(p node.SaidPart) error { parts = append(parts, p); return nil })
	}
	if err := read(); err != nil || len(parts) != 1 || parts[0].Offset != 8 || s.read.Path != "/there/ak1" {
		t.Errorf("read %+v of %+v, %v", parts, s.read, err)
	}
	s.readErr = fmt.Errorf("open it: %w", fs.ErrNotExist)
	if err := read(); !errors.Is(err, node.ErrPlaceNotOfFile) {
		t.Errorf("one gone since: %v", err)
	}
	q.Inode = 3
	if err := read(); !errors.Is(err, node.ErrPlaceNotOfFile) {
		t.Errorf("one replaced since: %v", err)
	}

	s.err = errors.New("a folder can't be read")
	if l := list(first.Mark); l.Missed != s.err.Error() || l.Same {
		t.Errorf("not all listed: %+v", l)
	}
	s.err = harness.ErrNoTranscripts
	if l := list(""); !l.None || l.Spoken != nil {
		t.Errorf("none there: %+v", l)
	}
	for id, want := range map[string]error{"bare": node.ErrNotSearched, "other": node.ErrNoHarness} {
		if _, err := n.Spoken(t.Context(), node.SpokenQuery{Harness: id}); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", id, err, want)
		}
	}
}
