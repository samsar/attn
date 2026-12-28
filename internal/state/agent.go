package state

import (
	"fmt"
	"slices"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

// Agent returns the detail of agent id: the agent and which of its
// conversations it is in. It includes agents the board no longer shows (done,
// dropped or ended). The API adds the host's name.
func (s *State) Agent(id string) (model.AgentDetail, error) {
	a, err := s.readAgent(id)
	if err != nil {
		return model.AgentDetail{}, err
	}
	ctx, cancel := storeCtx()
	defer cancel()
	sessions, err := s.store.Conversations(ctx, id)
	if err != nil {
		return model.AgentDetail{}, fmt.Errorf("read the conversations of %s: %w", id, err)
	}
	s.mu.RLock()
	view := s.leftView(a)
	s.mu.RUnlock()
	d := model.AgentDetail{Agent: view, Conversations: len(sessions)}
	if i := slices.IndexFunc(sessions, func(c store.Conversation) bool { return c.SessionID == a.rec.SessionID }); a.rec.SessionID != "" && i >= 0 {
		d.Conversation = i + 1
	}
	return d, nil
}

// RunOf returns the key of agent id's live run, or ErrNotFound when attn
// doesn't know the agent or its run has ended.
func (s *State) RunOf(id string) (string, error) {
	a, err := s.readAgent(id)
	switch {
	case err != nil:
		return "", err
	case a.run == "":
		return "", refuse(ErrNotFound, "%s has no live process", id)
	}
	return a.run, nil
}

// AgentOfRun returns the agent whose live run has the given key, as clients
// see it; ok is false when no followed agent has that run.
func (s *State) AgentOfRun(key string) (model.Agent, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, a, ok := s.agentOfRun(key)
	if !ok {
		return model.Agent{}, false
	}
	return s.view(a), true
}
