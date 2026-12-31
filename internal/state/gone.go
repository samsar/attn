package state

import (
	"slices"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

// whyGone is the note on each agent of a host whose machine you confirmed
// gone.
const whyGone = "its machine is gone"

// Gone ends every agent of host on the board, whose machine you confirmed
// gone (attn host forget), as dropped, its note saying so. attn ends no
// Claude there, which it can't reach: it keeps whatever runs. It returns how
// many it ended; each is ended once, so a forget again ends none.
func (s *State) Gone(host string, now time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []string
	for id, a := range s.agents {
		if a.rec.Host == host && s.view(a).State.OnBoard() {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	now = stamp(now)
	for i, id := range ids {
		req := model.ActionRequest{Note: whyGone, Process: model.ProcessKeep}
		if _, err := s.act(id, model.ActionDrop, req, "gone:"+host+":"+id, now, acting{source: store.SourceYou}); err != nil {
			return i, err
		}
	}
	return len(ids), nil
}
