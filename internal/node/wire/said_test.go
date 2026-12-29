package wire_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// speaker is a node's conversations: parts read, then err; and how many of them it
// gave.
type speaker struct {
	parts []node.SaidPart
	err   error
	gave  int
	asked node.SaidQuery
}

func (*speaker) Spoken(_ context.Context, q node.SpokenQuery) (node.SpokenList, error) {
	if q.Harness != model.HarnessCodex {
		return node.SpokenList{}, fmt.Errorf("%w: %q", node.ErrNoHarness, q.Harness)
	}
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	return node.SpokenList{Mark: "m" + q.Known, DeletedByYou: true, Spoken: []node.Spoken{{Session: "s", Path: "/box/s", Device: 1 << 63, Inode: 2, Size: 3, ModTime: at}}}, nil
}

func (s *speaker) ReadSaid(_ context.Context, q node.SaidQuery, take func(node.SaidPart) error) error {
	s.asked = q
	for _, p := range s.parts {
		if err := take(p); err != nil {
			return err
		}
		s.gave++
	}
	return s.err
}

// What a node's transcripts say crosses the wire a part at a time, with no path, and
// ends as its read did; a node that can't give it is one of an older attn.
func TestWhatWasSaidCrossesTheWire(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
		s := &speaker{parts: []node.SaidPart{
			{Folder: "/w", Offset: 5, Said: []node.Said{{Record: "0.0", Kind: model.RecordPrompt, At: at, Text: strings.Repeat("a long one ", 50_000)}}},
			{Offset: 9, End: true, Said: []node.Said{{Record: "5.0", Kind: model.RecordText, At: at, Text: "a reply"}}},
		}}
		l := serveWith(t, n, hello(n), linkOptions{speaks: s})
		awaitState(t, l.remote, model.HostConnected)
		list, err := l.remote.Spoken(t.Context(), node.SpokenQuery{Harness: model.HarnessCodex, Known: "1"})
		want := node.Spoken{Session: "s", Device: 1 << 63, Inode: 2, Size: 3, ModTime: at}
		if err != nil || list.Mark != "m1" || !list.DeletedByYou || len(list.Spoken) != 1 || !reflect.DeepEqual(list.Spoken[0], want) {
			t.Errorf("listed %+v, %v", list, err)
		}
		if _, err := l.remote.Spoken(t.Context(), node.SpokenQuery{Harness: "other"}); !errors.Is(err, node.ErrNoHarness) {
			t.Errorf("of a harness it hasn't: %v", err)
		}

		q := node.SaidQuery{Harness: model.HarnessCodex, Session: "s", Item: "i", Device: 1 << 63, Inode: 2, From: 4}
		var got []node.SaidPart
		take := func(p node.SaidPart) error { got = append(got, p); return nil }
		if err := l.remote.ReadSaid(t.Context(), q, take); err != nil || !reflect.DeepEqual(got, s.parts) || s.asked != q {
			t.Errorf("read %d parts of %d, asked %+v, %v", len(got), len(s.parts), s.asked, err)
		}
		for _, end := range []error{node.ErrTakenBack, node.ErrPlaceNotOfFile} {
			got, s.err = nil, fmt.Errorf("read it: %w", end)
			if err := l.remote.ReadSaid(t.Context(), q, take); !errors.Is(err, end) || len(got) != 2 {
				t.Errorf("after %d parts: %v, want %v", len(got), err, end)
			}
			parts := s.parts
			s.parts = nil
			if err := l.remote.ReadSaid(t.Context(), q, take); !errors.Is(err, end) {
				t.Errorf("before any part: %v, want %v", err, end)
			}
			s.parts = parts
		}
		s.err = nil
		full := errors.New("full")
		if err := l.remote.ReadSaid(t.Context(), q, func(node.SaidPart) error { return full }); !errors.Is(err, full) {
			t.Errorf("a part not taken: %v", err)
		}
		l.failDials(errors.New("unreachable"))
		l.drop()
		synctest.Wait()
		if err := l.remote.ReadSaid(t.Context(), q, take); !errors.Is(err, node.ErrNotAnswering) {
			t.Errorf("of a host that went: %v", err)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		l := serve(t, n, hello(n))
		awaitState(t, l.remote, model.HostConnected)
		if _, err := l.remote.Spoken(t.Context(), node.SpokenQuery{}); !errors.Is(err, node.ErrOlder) {
			t.Errorf("a list of an older node: %v", err)
		}
		if err := l.remote.ReadSaid(t.Context(), node.SaidQuery{}, nil); !errors.Is(err, node.ErrOlder) {
			t.Errorf("what an older node's says: %v", err)
		}
	})
}
