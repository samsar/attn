// Package harnesstest checks what every harness's part of the harness interface
// promises. It is test support only: depguard keeps production code from
// importing it.
package harnesstest

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/words"
)

// Searchable is a harness with transcripts that attn searches.
type Searchable interface {
	harness.Transcripts
	harness.Finds
}

// Search checks h's searches, for each of searches, of the transcript q names,
// one that nothing writes to and that has them all: a match is a record that
// Read returns, with something to see in it, and every record that shows the
// words is one. absent is a word the transcript doesn't hold.
func Search(t *testing.T, h Searchable, q node.SearchQuery, absent string, searches ...string) {
	t.Helper()
	find := func(q node.SearchQuery) model.Matches {
		t.Helper()
		m, err := h.Search(t.Context(), q)
		if err != nil {
			t.Fatalf("Search %+v: %v", q, err)
		}
		return m
	}
	records := all(t, h, q)
	for _, search := range searches {
		q.Search = search
		m := find(q)
		if len(m.Matches) == 0 || m.Total != len(m.Matches) || m.End == "" || m.More || m.Reset || m.Missing {
			t.Errorf("%q: %+v", search, m)
		}
		if !slices.IsSortedFunc(m.Matches, func(a, b model.Match) int { return model.CompareRecords(a.Record, b.Record) }) {
			t.Errorf("%q: out of order: %+v", search, m.Matches)
		}
		query := words.Parse(search)
		for _, match := range m.Matches {
			seen(t, h, q, query, match)
		}
		for _, r := range records {
			if query.All(query.Shown(r)) && !slices.ContainsFunc(m.Matches, func(m model.Match) bool { return m.Record == r.ID }) {
				t.Errorf("%q: %s shows it, and isn't a match", search, r.ID)
			}
		}
		on := q
		on.After = m.End
		again := find(on)
		if again.End != m.End || again.Reset || again.Missing {
			t.Errorf("%q, on from its end: %+v, want the end %s", search, again, m.End)
		}
		for _, match := range again.Matches {
			if !slices.ContainsFunc(m.Matches, func(m model.Match) bool { return m.Record == match.Record }) {
				t.Errorf("%q, on from its end: %s, which it hadn't found", search, match.Record)
			}
		}
	}
	q.Search = absent
	if m := find(q); m.Matches == nil || m.Total != 0 || m.End == "" || m.Missing {
		t.Errorf("a word it doesn't hold: %+v", m)
	}
	q.After = "nonsense"
	if _, err := h.Search(t.Context(), q); !errors.Is(err, node.ErrBadCursor) {
		t.Errorf("a cursor it didn't make: %v", err)
	}
	q.SessionID, q.After = "no-such-session", ""
	if m := find(q); m.Matches == nil || !m.Missing {
		t.Errorf("a session it doesn't have: %+v", m)
	}
}

// seen checks that match is of a record a view reads, which shows every word of
// query, or else has the lines that hold one it doesn't.
func seen(t *testing.T, h harness.Transcripts, q node.SearchQuery, query words.Query, match model.Match) {
	t.Helper()
	tr, err := h.Read(t.Context(), node.TranscriptQuery{Harness: q.Harness, SessionID: q.SessionID, Cwd: q.Cwd, Item: q.Item, At: match.Record})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(tr.Records, func(r model.Record) bool { return r.ID == match.Record })
	if i < 0 {
		t.Errorf("%q: %s is no record of the transcript", q.Search, match.Record)
		return
	}
	r := tr.Records[i]
	if match.Tool != (r.Tool != nil) {
		t.Errorf("%q: %s, a tool call: %v", q.Search, match.Record, match.Tool)
	}
	shown, past := query.Shown(r), words.Set(0)
	if match.Past != nil {
		past = query.Held(strings.Join(match.Past.Lines, "\n"))
	}
	if !query.All(shown) && past&^shown == 0 {
		t.Errorf("%q: %s has a word nowhere to see: past what it shows, %+v", q.Search, match.Record, match.Past)
	}
}

// all is every record of the transcript q names.
func all(t *testing.T, h harness.Transcripts, q node.SearchQuery) []model.Record {
	t.Helper()
	var out []model.Record
	read := node.TranscriptQuery{Harness: q.Harness, SessionID: q.SessionID, Cwd: q.Cwd, Item: q.Item}
	for {
		tr, err := h.Read(t.Context(), read)
		if err != nil {
			t.Fatal(err)
		}
		out = append(tr.Records, out...)
		if tr.Start == "" {
			return out
		}
		read.Before = tr.Start
	}
}
