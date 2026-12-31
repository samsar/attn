package state

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// Limits for Changes, which tells a returning reader (the chief of staff, a
// script, you) what changed on agents since a point in the event log.

const (
	MaxChanges = 500
	// latestShown is how many of an agent's newest events Changes describes.
	latestShown = 5
)

// Changes reports what changed on agents after event seq after, or since a
// time, reading at most limit events (capped at MaxChanges): each agent with
// events since, its counts and newest events, most recent first.
func (s *State) Changes(after int64, since time.Time, limit int) (model.Changes, error) {
	limit = min(max(limit, 1), MaxChanges)
	ctx, cancel := storeCtx()
	defer cancel()
	// Reading the newest seq first means an event appended during the read is
	// either among those read or after Through.
	last, err := s.store.LastSeq(ctx)
	if err != nil {
		return model.Changes{}, err
	}
	events, err := s.store.EventsAfter(ctx, after, since, limit+1)
	if err != nil {
		return model.Changes{}, err
	}
	out := model.Changes{After: after, Since: stamp(since), Through: max(after, last), More: len(events) > limit, Agents: []model.AgentChanges{}}
	events = events[:min(len(events), limit)]
	if out.More {
		out.Through = events[len(events)-1].Seq
	} else if n := len(events); n > 0 {
		out.Through = max(out.Through, events[n-1].Seq)
	}
	byAgent := map[string]*model.AgentChanges{}
	latest := map[string][]store.Event{}
	newest := map[string]int64{}
	for _, e := range events {
		c, ok := byAgent[e.AgentID]
		if !ok {
			c = &model.AgentChanges{Agent: e.AgentID}
			byAgent[e.AgentID] = c
		}
		c.Events++
		newest[e.AgentID] = e.Seq
		if v, ok := cardWrite(e); ok {
			c.Card = append(c.Card, v)
		}
		latest[e.AgentID] = append(latest[e.AgentID], e)
	}
	views, err := s.views(sortedKeys(byAgent))
	if err != nil {
		return model.Changes{}, err
	}
	for id, c := range byAgent {
		v, ok := views[id]
		if !ok {
			continue // merged into another since, whose events they are now
		}
		c.Title, c.State, c.Detail = v.Title, v.State, v.Detail
		es := latest[id]
		for _, e := range slices.Backward(es[max(0, len(es)-latestShown):]) {
			c.Latest = append(c.Latest, model.EventWords{Seq: e.Seq, At: stamp(e.At), Source: string(e.Source), Type: e.Type, Summary: summary(e, v.Harness)})
		}
		out.Agents = append(out.Agents, *c)
	}
	slices.SortFunc(out.Agents, func(x, y model.AgentChanges) int { return cmp.Compare(newest[y.Agent], newest[x.Agent]) })
	return out, nil
}

// views returns each of ids as clients see it, leaving out agents attn no
// longer has and the chief of staff's desk, which sits beside the board.
func (s *State) views(ids []string) (map[string]model.Agent, error) {
	out := make(map[string]model.Agent, len(ids))
	var missing []string
	s.mu.RLock()
	for _, id := range ids {
		if s.isChief(id) {
			continue
		}
		if a, ok := s.agents[id]; ok {
			out[id] = s.view(a)
		} else {
			missing = append(missing, id)
		}
	}
	s.mu.RUnlock()
	if len(missing) == 0 {
		return out, nil
	}
	fetched := make(map[string]agent, len(missing))
	for _, id := range missing {
		a, err := s.readAgent(id)
		switch {
		case errors.Is(err, ErrNotFound):
			continue
		case err != nil:
			return nil, err
		}
		fetched[id] = a
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for id, a := range fetched {
		if !s.isChief(id) {
			out[id] = s.view(a)
		}
	}
	return out, nil
}

// cardWrite returns the card write e records, from its payload and source;
// ok is false for an event that records none, or an edit from before cards
// had versions.
func cardWrite(e store.Event) (model.CardVersion, bool) {
	if e.Type != store.EventCard {
		return model.CardVersion{}, false
	}
	var p cardPayload
	if json.Unmarshal(e.Payload, &p) != nil || p.Version == 0 {
		return model.CardVersion{}, false
	}
	by := model.AuthorYou
	if e.Source == store.SourceChief {
		by = model.AuthorChief
	}
	if e.Source == store.SourceAgent {
		by = model.AuthorAgent
	}
	return model.CardVersion{Version: p.Version, By: by, At: stamp(e.At), Fields: p.Fields}, true
}

// Facts locates agent id's current conversation so its transcript can be read
// since you last looked: its harness, session and folder, and when you last
// marked it read (zero for never). It returns ErrNotFound for an unknown
// agent or one without a conversation.
func (s *State) Facts(id string) (node.FactsQuery, error) {
	a, err := s.lookUp(id)
	if err != nil {
		return node.FactsQuery{}, err
	}
	if a.rec.SessionID == "" {
		return node.FactsQuery{}, refuse(ErrNotFound, "%s has no conversation yet", id)
	}
	return node.FactsQuery{Harness: a.rec.Harness, SessionID: a.rec.SessionID, Cwd: a.rec.Cwd, Since: stamp(a.rec.SeenAt)}, nil
}
