package state

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// The chief of staff's errands are a kind of operation recorded before it
// starts, in a table of its own. The state keeps their records, says which
// agents an errand may read, and lists them; internal/chief runs them.

// whyDaemonStopped is why an errand still marked running starts out failed:
// its process group ended with the previous daemon.
const whyDaemonStopped = "the daemon stopped"

// ErrandAgent is an agent as an errand judges it: its view, and News, the
// seq of its newest event that is news to you, which the errand reads up to.
type ErrandAgent struct {
	Agent model.Agent
	News  int64
}

// ErrandAgents returns every agent an errand may read, by id: on the board,
// conversation begun, not the chief's desk or a job under its agent, and of a
// harness with the "transcripts" capability, since errands read transcripts.
func (s *State) ErrandAgents() []ErrandAgent {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []ErrandAgent
	for id, a := range s.agents {
		v := s.view(a)
		if s.isChief(id) || !v.State.OnBoard() || v.SessionID == "" || !a.rec.Begun || s.underParent(v) ||
			!s.harnessCan(a.rec.Harness, model.CapTranscripts) {
			continue
		}
		out = append(out, ErrandAgent{Agent: v, News: a.rec.AttentionSeq})
	}
	slices.SortFunc(out, func(x, y ErrandAgent) int { return cmp.Compare(x.Agent.ID, y.Agent.ID) })
	return out
}

// harnessCan reports whether the node runs harness with part among its
// handshake's capabilities. Callers hold mu.
func (s *State) harnessCan(harness, part string) bool {
	i := slices.IndexFunc(s.opts.Harnesses, func(h node.HarnessInfo) bool { return h.ID == harness })
	return i >= 0 && slices.Contains(s.opts.Harnesses[i].Capabilities, part)
}

// RecordErrand stores e as it is now: as it begins, while running, and as it
// ends.
func (s *State) RecordErrand(e model.Errand, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := newBatch()
	b.errands = append(b.errands, e)
	err := s.commit(b, now)
	s.settle(false, now)
	if err != nil {
		return fmt.Errorf("save errand %s: %w", e.ID, err)
	}
	return nil
}

// FailRunningErrands fails the errands a previous daemon left running, since
// their process group ended with it, and returns each agent's newest errand for
// its next errand to read on from.
func (s *State) FailRunningErrands(now time.Time) ([]model.Errand, error) {
	ctx, cancel := storeCtx()
	defer cancel()
	running, err := s.store.RunningErrands(ctx)
	if err != nil {
		return nil, err
	}
	if len(running) > 0 {
		s.mu.Lock()
		b := newBatch()
		for _, e := range running {
			e.State, e.Detail, e.EndedAt = model.ErrandFailed, whyDaemonStopped, stamp(now)
			b.errands = append(b.errands, e)
		}
		err := s.commit(b, now)
		s.settle(false, now)
		s.mu.Unlock()
		if err != nil {
			return nil, fmt.Errorf("fail the errands a daemon left running: %w", err)
		}
	}
	return s.store.LastErrands(ctx)
}

// ErrandsSince summarizes the errands that began at since or later.
func (s *State) ErrandsSince(since time.Time) (model.ErrandsDay, error) {
	ctx, cancel := storeCtx()
	defer cancel()
	return s.store.ErrandsSince(ctx, since)
}

// Errands returns a page of the chief's errands, newest first, with agent
// titles: up to limit begun at since or later and before errand before, plus
// the cursor for the next page ("" for none).
func (s *State) Errands(before string, since time.Time, limit int) ([]model.Errand, string, error) {
	ctx, cancel := storeCtx()
	defer cancel()
	page, err := s.store.Errands(ctx, before, since, limit+1)
	if isNotFound(err) {
		return nil, "", refuse(ErrInvalid, "before %q names no errand attn keeps", before)
	}
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(page) > limit {
		page, next = page[:limit], page[limit-1].ID
	}
	titles := map[string]string{}
	var missing []string
	s.mu.RLock()
	for _, e := range page {
		if _, ok := titles[e.Agent]; ok {
			continue
		}
		if a, ok := s.agents[e.Agent]; ok {
			titles[e.Agent] = s.view(a).Title
		} else {
			titles[e.Agent] = ""
			missing = append(missing, e.Agent)
		}
	}
	s.mu.RUnlock()
	if len(missing) > 0 {
		fetched := make(map[string]agent, len(missing))
		for _, id := range missing {
			if a, err := s.readAgent(id); err == nil {
				fetched[id] = a
			}
		}
		s.mu.RLock()
		for id, a := range fetched {
			titles[id] = s.view(a).Title
		}
		s.mu.RUnlock()
	}
	for i, e := range page {
		page[i].Title = titles[e.Agent]
	}
	return page, next, nil
}

// agentShown returns agent id as clients see it, zero when attn no longer keeps
// it. Callers hold mu.
func (s *State) agentShown(id string) model.Agent {
	a, err := s.followed(id)
	if err != nil {
		return model.Agent{}
	}
	return s.view(a)
}

// Stuck returns the agents on the board whose health line says stuck, most
// recently judged first.
func (s *State) Stuck() ([]model.Stuck, error) {
	ctx, cancel := storeCtx()
	defer cancel()
	lines, err := s.store.CardFieldsNamed(ctx, model.FieldHealth)
	if err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := []model.Stuck{}
	for id, f := range lines {
		a, ok := s.agents[id]
		if !ok || f.Value == "" || s.isChief(id) {
			continue
		}
		v := s.view(a)
		var h model.HealthLine
		if err := json.Unmarshal([]byte(f.Value), &h); err != nil {
			return nil, fmt.Errorf("read how %s is going: %w", id, err)
		}
		if h.Verdict == model.VerdictStuck && v.State.OnBoard() {
			out = append(out, model.Stuck{Agent: id, Title: v.Title, Why: h.Why, At: stamp(f.At)})
		}
	}
	slices.SortFunc(out, func(x, y model.Stuck) int { return cmp.Or(y.At.Compare(x.At), cmp.Compare(x.Agent, y.Agent)) })
	return out, nil
}
