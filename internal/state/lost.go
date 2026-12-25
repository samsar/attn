package state

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

// An agent attn loses sight of (its activity unknown) counts as what it was last
// seen doing for model.LostAfter, wherever attn sums up what needs you or passes
// it on (model.Agent.Counted): a harness that can't tell for a look or two
// changes nothing there. Its card and column show it as unknown at once, and so
// do the counts where attn doesn't know what it did. That it turned unknown is
// news, as is what it does after: what follows may be told by no event.

// sight is what an agent's live run was last seen doing.
type sight struct {
	run string
	// known is what it did, zero where attn doesn't know, since since when, and
	// news its newest news then (store.Agent's AttentionSeq).
	known doing
	since time.Time
	news  int64
	// told says that known is a turn at work of which the event log alone tells. It
	// may have come to wait on you since, with no event, as a daemon's first look
	// writes none, so it holds only until this daemon has looked (lookedAt).
	told bool
	// lost is when attn lost sight of it, zero while it can tell, and long says
	// that model.LostAfter has passed since.
	lost time.Time
	long bool
}

// watch notes what each agent's live run is seen doing, and when attn loses sight
// of one, whose time is a timer's (NextTimer). It reports whether one that shows
// as it did counts as something else. Callers hold mu.
func (s *State) watch(now time.Time) bool {
	changed := false
	for id := range s.sights {
		if _, ok := s.agents[id]; !ok {
			delete(s.sights, id)
		}
	}
	for id, a := range s.agents {
		w := s.sights[id]
		switch {
		case a.run == "":
			delete(s.sights, id)
			continue
		case a.activity != model.ActivityUnknown:
			w = sight{run: a.run, known: a.doing(), since: a.since, news: a.rec.AttentionSeq}
		case w.run != a.run:
			w = sight{run: a.run, lost: now}
		case w.lost.IsZero():
			w.lost = now
		case w.told && s.lookedAt(a.rec):
			w.known, w.since, w.told, changed = doing{}, time.Time{}, false, true
		default:
			continue
		}
		if !w.lost.IsZero() {
			signal(s.timers)
		}
		s.sights[id] = w
	}
	return changed
}

// lookedAt reports whether this daemon has looked at rec's harness, though the look
// may have failed. A host that doesn't answer hasn't been: it may be connecting
// still. Callers hold mu.
func (s *State) lookedAt(rec store.Agent) bool {
	return s.observes(rec) || rec.Host == s.opts.NodeID && s.viewStale(rec)
}

// lostOf is what attn last knew of a, whose status is st, while it can't tell;
// nil while it can. Callers hold mu.
func (s *State) lostOf(a agent, st model.State) *model.Lost {
	if st != model.StateUnknown {
		return nil
	}
	w := s.sights[a.rec.ID]
	if w.run != a.run {
		w = sight{}
	}
	l := model.Lost{At: w.lost, Because: w.known.because, Since: w.since, Long: w.long}
	if l.At.IsZero() {
		l.At = a.since // a change on its way to the board
	}
	if w.known != (doing{}) {
		l.Was, l.Unread = model.StateOf(model.IntentActive, w.known.activity), w.news > a.rec.SeenThrough
	}
	return &l
}

// nextLong is when the next agent lost sight of has been so for model.LostAfter;
// zero for none. Callers hold mu.
func (s *State) nextLong() time.Time {
	var next time.Time
	for _, w := range s.sights {
		if w.lost.IsZero() || w.long {
			continue
		}
		if at := w.lost.Add(model.LostAfter); next.IsZero() || at.Before(next) {
			next = at
		}
	}
	return next
}

// expireSights has the agents lost sight of for model.LostAfter count as unknown,
// and reports whether there are any new. Callers hold mu.
func (s *State) expireSights(now time.Time) bool {
	changed := false
	for id, w := range s.sights {
		if w.lost.IsZero() || w.long || now.Before(w.lost.Add(model.LostAfter)) {
			continue
		}
		w.long, changed = true, true
		s.sights[id] = w
	}
	return changed
}

// loadSights takes up what the followed agents' live runs were last seen doing,
// as the event log says it, attn having lost sight of them as this daemon starts,
// or before. An event it can't read says nothing of its agent.
func (s *State) loadSights(ctx context.Context, start time.Time) error {
	last, err := s.store.LastActivities(ctx)
	if err != nil {
		return fmt.Errorf("load what the agents were last seen doing: %w", err)
	}
	for id, a := range s.agents {
		if a.run == "" {
			continue
		}
		w := sight{run: a.run, lost: start}
		if e, ok := last[id]; ok {
			var p sightPayload
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				s.log.Warn("couldn't read what an agent was last seen doing", "agent", id, "event", e.Seq, "err", err)
				p = sightPayload{}
			}
			switch p.Activity {
			case model.ActivityRunning, model.ActivityNeedsYou:
				w.known = doing{activity: p.Activity, because: p.Because, background: p.Background}
				w.since, w.news, w.told = stamp(e.At), a.rec.AttentionSeq, p.Activity == model.ActivityRunning
			case model.ActivityUnknown:
				w.lost = stamp(e.At)
			case model.ActivityEnded:
			}
		}
		s.sights[id] = w
	}
	return nil
}

// sightPayload is what an event says its agent's run was doing: an adopted, an
// activity or a run.started one's.
type sightPayload struct {
	Activity   model.Activity `json:"activity"`
	Because    model.Because  `json:"because"`
	Background bool           `json:"background"`
}
