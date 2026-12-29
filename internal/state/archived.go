package state

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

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

// Said is the message of a conversation that matches a search best: how well,
// the lower the better, when it was said, and its line around the words, which
// takes reading the whole message.
type Said struct {
	Score float64
	At    time.Time
	Line  func() model.SaidLine
}

// Archived returns every agent off the board, except the chief's desk, most
// recent to leave first, narrowed by search: each search word must appear, in
// any case, in its title, Claude's title, folder, goal or done-when, or one of
// its conversations be in said. Those found only so come with the best line said.
func (s *State) Archived(search string, said map[store.ConversationKey]Said) (model.Archived, error) {
	search = CleanSearch(search)
	words := searchWords(search)
	best, err := s.bestSaid(said)
	if err != nil {
		return model.Archived{}, err
	}
	out, err := s.archivedView(search, words, best)
	if err != nil {
		return model.Archived{}, err
	}
	for _, a := range out.Agents {
		if b, ok := best[agentOn{a.ID, a.Host}]; ok {
			if out.Said == nil {
				out.Said = map[string]model.SaidLine{}
			}
			out.Said[a.ID] = b.Line()
		}
	}
	return out, nil
}

// archivedView is Archived without the lines said, which are made without
// holding mu. It drops from best the agents that words find by themselves.
func (s *State) archivedView(search string, words []string, best map[agentOn]Said) (model.Archived, error) {
	stored, err := s.loadArchived()
	if err != nil {
		return model.Archived{}, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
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
	matching := slices.DeleteFunc(slices.Clone(archived), func(a model.Agent) bool {
		if matchesArchived(a, words) {
			delete(best, agentOn{a.ID, a.Host})
			return false
		}
		_, ok := best[agentOn{a.ID, a.Host}]
		return !ok
	})
	slices.SortFunc(matching, func(a, b model.Agent) int {
		return cmp.Or(b.Left.At.Compare(a.Left.At), cmp.Compare(a.ID, b.ID))
	})
	return model.Archived{
		View: "archived", Seq: s.seq, Search: search,
		Total: len(archived), Matching: len(matching), Agents: matching[:min(len(matching), maxArchivedRows)],
	}, nil
}

// conversationAgentLookup is an optional fast path on store.Store that looks
// up agent IDs for only the requested sessions using the primary key index.
type conversationAgentLookup interface {
	ConversationAgentsOf(ctx context.Context, sessions []string) (map[string]string, error)
}

// agentOn is an agent whose conversation something was said in, and the host that
// conversation is on: the agent's own, but where a session id is on two machines.
type agentOn struct{ id, host string }

// bestSaid returns the best of said among each agent's conversations: of equals the
// last said, then by session, so that a refresh shows the same. It reads the store
// without holding mu.
func (s *State) bestSaid(said map[store.ConversationKey]Said) (map[agentOn]Said, error) {
	best := make(map[agentOn]Said, len(said))
	if len(said) == 0 {
		return best, nil
	}
	ctx, cancel := storeCtx()
	defer cancel()
	conversations := slices.SortedFunc(maps.Keys(said), func(a, b store.ConversationKey) int {
		return cmp.Or(cmp.Compare(a.Session, b.Session), cmp.Compare(a.Host, b.Host))
	})
	sessions := make([]string, len(conversations))
	for i, c := range conversations {
		sessions[i] = c.Session
	}
	var (
		agents map[string]string
		err    error
	)
	if lookup, ok := s.store.(conversationAgentLookup); ok {
		agents, err = lookup.ConversationAgentsOf(ctx, sessions)
	} else {
		agents, err = s.store.ConversationAgents(ctx)
	}
	if err != nil {
		return nil, fmt.Errorf("read whose conversations these are: %w", err)
	}
	for _, c := range conversations {
		h := said[c]
		id, ok := agents[c.Session]
		if !ok {
			continue
		}
		on := agentOn{id, cmp.Or(c.Host, s.opts.NodeID)}
		if b, found := best[on]; !found || cmp.Or(cmp.Compare(h.Score, b.Score), b.At.Compare(h.At)) < 0 {
			best[on] = h
		}
	}
	return best, nil
}

// loadArchived returns the archived agents the store keeps without holding mu
// across store I/O. They are re-read only after a write that can affect
// archived agents, so a search typed key by key reads the store at most once.
func (s *State) loadArchived() ([]store.Archived, error) {
	s.mu.RLock()
	if s.archivedRead {
		stored := s.archived
		s.mu.RUnlock()
		return stored, nil
	}
	gen := s.archivedGen
	s.mu.RUnlock()
	ctx, cancel := storeCtx()
	defer cancel()
	stored, err := s.store.Archived(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the archived agents: %w", err)
	}
	s.mu.Lock()
	if s.archivedGen == gen {
		s.archived, s.archivedRead = stored, true
	}
	s.mu.Unlock()
	return stored, nil
}

// CleanSearch cleans a search and cuts it to maxSearchRunes runes, without
// the … a cut title ends in, which would leave its last word matching nothing.
func CleanSearch(search string) string {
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
