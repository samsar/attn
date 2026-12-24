package state

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/textutil"
)

const (
	// maxArchivedRows is how many agents the Archived view holds, the most
	// recent to leave. Older ones are found by a search, which counts them all.
	maxArchivedRows = 200
	// maxSearchRunes caps a search, as a card's title is capped.
	maxSearchRunes = 200
)

// Archived returns every agent off the board, except the chief's desk, most
// recent to leave first, narrowed by search: each search word must appear, in
// any case, in its title, Claude's title, folder, goal or done-when.
func (s *State) Archived(search string) (model.Archived, error) {
	search = cleanSearch(search)
	words := searchWords(search)
	s.mu.Lock()
	defer s.mu.Unlock()
	stored, err := s.storedArchived()
	if err != nil {
		return model.Archived{}, err
	}
	archived := make([]model.Agent, 0, len(stored))
	for id, a := range s.agents {
		if v := s.leftView(a); !v.State.OnBoard() && !s.isChief(id) {
			archived = append(archived, v)
		}
	}
	for _, r := range stored {
		if _, followed := s.agents[r.Agent.ID]; !followed && !s.isChief(r.Agent.ID) {
			archived = append(archived, s.view(endedAgent(r.Agent, r.RunEnded)))
		}
	}
	matching := slices.DeleteFunc(slices.Clone(archived), func(a model.Agent) bool { return !matchesArchived(a, words) })
	slices.SortFunc(matching, func(a, b model.Agent) int {
		return cmp.Or(b.Left.At.Compare(a.Left.At), cmp.Compare(a.ID, b.ID))
	})
	return model.Archived{
		View: "archived", Seq: s.seq, Search: search,
		Total: len(archived), Matching: len(matching), Agents: matching[:min(len(matching), maxArchivedRows)],
	}, nil
}

// storedArchived returns the archived agents the store keeps. They are
// re-read only after a write, the only thing that changes them, so a search
// typed key by key reads the store at most once. Callers hold mu.
func (s *State) storedArchived() ([]store.Archived, error) {
	if s.archivedRead {
		return s.archived, nil
	}
	ctx, cancel := storeCtx()
	defer cancel()
	stored, err := s.store.Archived(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the archived agents: %w", err)
	}
	s.archived, s.archivedRead = stored, true
	return stored, nil
}

// cleanSearch cleans a search and cuts it to maxSearchRunes runes, without
// the … a cut title ends in, which would leave its last word matching nothing.
func cleanSearch(search string) string {
	search = textutil.Clean(search, 0)
	n := 0
	for i := range search {
		if n == maxSearchRunes {
			return strings.TrimSpace(search[:i])
		}
		n++
	}
	return search
}

// searchWords returns a search's words, lowercased for case-blind matching.
func searchWords(search string) []string { return strings.Fields(strings.ToLower(search)) }

// matches reports whether each of words is in a's title, Claude's title for
// it, or its full folder: what the board's search reads.
func matches(a model.Agent, words []string) bool {
	return holdsEach(words, a.Title, a.SessionTitle, a.Cwd)
}

// matchesArchived reports whether each of words is in what the board's
// search reads of a, or in its card's goal or done-when, which Archived shows.
func matchesArchived(a model.Agent, words []string) bool {
	return holdsEach(words, a.Title, a.SessionTitle, a.Cwd, a.Goal, a.DoneWhen)
}

// holdsEach reports whether each of words is in one of fields, in any case.
// With no words it matches without reading fields, since Archived reads every
// archived agent under the lock. Fields are joined by line breaks so a word
// never matches across two.
func holdsEach(words []string, fields ...string) bool {
	if len(words) == 0 {
		return true
	}
	hay := strings.ToLower(strings.Join(fields, "\n"))
	for _, w := range words {
		if !strings.Contains(hay, w) {
			return false
		}
	}
	return true
}
