package tui

import (
	"slices"
	"strings"
	"testing"
)

// Each query word matches an item as one of its own words whole, a word
// start, its letters in order across them, or a synonym's start; the item
// takes its loosest word's tier, and counts as matched by its own words
// only when every word is.
func TestMatch(t *testing.T) {
	h := newHaystack([]string{"Fix token-refresh race", "atlas"}, []string{"archive", "done when"})
	tests := []struct {
		query string
		tier  tier
		own   bool
	}{
		{"", wordMatch, true},
		{"token", wordMatch, true},
		{"TOKEN Race", wordMatch, true},
		{"fix/token", wordMatch, true},
		{"tok", prefixMatch, true},
		{"token ref", prefixMatch, true},
		{"atl", prefixMatch, true},
		{"tkrf", looseMatch, true},
		{"ken", looseMatch, true},
		{"token tkrf", looseMatch, true},
		{"archive", prefixMatch, false},
		{"arch", prefixMatch, false},
		{"when", prefixMatch, false},
		{"token arch", prefixMatch, false},
		{"tkrf arch", looseMatch, false},
		{"acv", unmatched, false},
		{"zebra", unmatched, false},
		{"token zebra", unmatched, false},
	}
	for _, tt := range tests {
		got, own := h.match(matchWords(tt.query))
		if got != tt.tier || own != tt.own {
			t.Errorf("%q: tier %d, own %v; want %d, %v", tt.query, got, own, tt.tier, tt.own)
		}
	}
}

// rankingItems are made-up rows of each kind: two actions matched by their
// archive synonyms, one inapplicable, a view, board and Archived agents,
// and a theme.
func rankingItems() []paletteItem {
	item := func(kind itemKind, id, label, why string, says []string, synonyms ...string) paletteItem {
		return paletteItem{id: id, kind: kind, label: label, why: why, hay: newHaystack(append([]string{label}, says...), synonyms)}
	}
	return []paletteItem{
		item(kindAction, "action:park", "Park", "not while it is paused", nil, "pause"),
		item(kindAction, "action:wait", "Waiting on…", "", nil, "pause", "time"),
		item(kindAction, "action:done", "Done", "", nil, "archive", "finish"),
		item(kindAction, "action:drop", "Drop", "", nil, "archive", "delete"),
		item(kindView, "view:archived", "Archived", "", nil, "archive", "history"),
		item(kindAgent, "agent:a1", "archive the bookmarks", "", []string{"curio"}),
		item(kindAgent, "agent:a2", "parser tests", "", []string{"attn"}),
		item(kindArchived, "agent:a3", "deploy notes", "", []string{"atlas"}),
		item(kindTheme, "theme:dark", "Dark", "", []string{"theme"}, "night"),
	}
}

// Ranked: whole words first, then word starts, then letters in order;
// within a tier, label matches before synonym matches, applicable before
// not, by kind, then recently run first.
func TestRankItems(t *testing.T) {
	tests := []struct {
		name, query string
		recent      []string
		want        []string
	}{
		{"whole word, then a word's start, then synonyms", "archive", nil,
			[]string{"agent:a1", "view:archived", "action:done", "action:drop"}},
		{"those that apply first", "par", nil, []string{"agent:a2", "action:park"}},
		{"letters in order", "pt", nil, []string{"agent:a2", "agent:a3"}},
		{"by kind, then lately; loosely last", "d", []string{"theme:dark", "action:drop"},
			[]string{"action:drop", "action:done", "agent:a3", "theme:dark", "view:archived"}},
		{"a synonym of one", "night", nil, []string{"theme:dark"}},
		{"none", "zebra", nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, matched := rankItems(rankingItems(), tt.query, tt.recent)
			ids := make([]string, 0, len(got))
			for _, it := range got {
				ids = append(ids, it.id)
			}
			if !slices.Equal(ids, tt.want) || matched != len(tt.want) {
				t.Errorf("%q: %v (%d matched), want %v", tt.query, ids, matched, tt.want)
			}
		})
	}
}

// Without words, every row is listed under its kind's heading, with
// recently run applicable rows first under RECENT; each section lists
// applicable rows, then the rest; board agents end with a hint that words
// find Archived's; kinds without rows get no heading, except agents.
// Punctuation alone is no words. With words, the ranked rows, flat, and how
// many more match.
func TestPaletteLines(t *testing.T) {
	sectioned := []string{
		"ACTIONS", "action:wait", "action:done", "action:drop", "action:park",
		"VIEWS", "view:archived",
		"AGENTS", "agent:a1", "agent:a2", "… type to search Archived",
		"THEMES", "theme:dark",
	}
	tests := []struct {
		name, query string
		recent      []string
		want        []string
		more        int
	}{
		{"nothing typed, run lately", "", []string{"theme:dark", "action:park", "gone"}, append([]string{"RECENT", "theme:dark"}, sectioned...), 0},
		{"punctuation alone is nothing typed", ": ", nil, sectioned, 0},
		{"words", "archive", nil, []string{"agent:a1", "view:archived", "action:done", "action:drop"}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lines, more := paletteLines(rankingItems(), tt.query, tt.recent)
			got := make([]string, 0, len(lines))
			for _, l := range lines {
				switch {
				case l.heading != "":
					got = append(got, l.heading)
				case l.hint != "":
					got = append(got, "… "+l.hint)
				default:
					got = append(got, l.item.id)
				}
			}
			if !slices.Equal(got, tt.want) || more != tt.more {
				t.Errorf("%q: %v (%d more), want %v", tt.query, got, more, tt.want)
			}
		})
	}
}

// A search ranks at most maxPaletteResults rows but counts every match.
func TestRankItemsIsBounded(t *testing.T) {
	items := make([]paletteItem, 0, 3*maxPaletteResults)
	for i := range 3 * maxPaletteResults {
		items = append(items, paletteItem{id: strings.Repeat("x", i+1), kind: kindAgent, hay: newHaystack([]string{"agent"}, nil)})
	}
	got, matched := rankItems(items, "ag", nil)
	if len(got) != maxPaletteResults || matched != 3*maxPaletteResults || got[0].id != "x" {
		t.Errorf("%d ranked of %d matched, the first %q", len(got), matched, got[0].id)
	}
}

// Recently run rows are kept newest first, once each, up to a limit.
func TestRanLately(t *testing.T) {
	var recent []string
	for _, id := range []string{"a", "b", "a", "c"} {
		recent = ranLately(recent, id)
	}
	if !slices.Equal(recent, []string{"c", "a", "b"}) {
		t.Errorf("recent %v", recent)
	}
	for i := range 2 * maxRecent {
		recent = ranLately(recent, strings.Repeat("z", i+1))
	}
	if len(recent) != maxRecent || recent[0] != strings.Repeat("z", 2*maxRecent) {
		t.Errorf("recent %v", recent)
	}
}
