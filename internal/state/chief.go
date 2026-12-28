package state

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// The chief of staff's desk is the agent attn hosts in the chief's home
// (Options.ChiefHome). It sits beside the board, absent from columns, counts
// and agent lists. attn new, resume and move refuse the home, by path and by
// the folder itself (ChiefFolder, which catches links and case variants).

// ErrChiefHome refuses a run requested in the chief of staff's home, where
// only attn chief starts runs.
var ErrChiefHome = errors.New("the chief's home")

// Reasons attn refuses what the chief's home and desk are not for.
const (
	whyChiefHome  = "that is the chief of staff's home, where attn chief starts the chief"
	whyChiefsDesk = "it is the chief of staff's desk: attn chief resumes it"
	whyNotChief   = "it isn't the chief of staff's desk"
)

// WhyInChiefHome is why attn won't resume or move an agent whose folder is
// the chief of staff's home.
const WhyInChiefHome = "its folder is the chief of staff's home, where attn chief starts the chief"

// ChiefDesk is the chief's desk as the state knows it: Run is its live run
// while it runs or starts, Desk the agent as clients see it (nil before any
// ran, or while a new one isn't listed yet).
type ChiefDesk struct {
	Run  *model.HostedRun
	Desk *model.Agent
}

// loadChiefs loads the agents attn hosted in the chief's home from the
// hosted runs it keeps. Callers hold mu, or own s.
func (s *State) loadChiefs(ctx context.Context) error {
	if s.opts.ChiefHome == "" {
		return nil
	}
	runs, err := s.store.HostedIn(ctx, s.opts.ChiefHome)
	if err != nil {
		return fmt.Errorf("load the runs of the chief's desk: %w", err)
	}
	for _, h := range runs {
		s.noteChief(h)
	}
	return nil
}

// noteChief records h's agent as the chief's, with when the run began, when
// h is a run attn hosts in the chief's home with an agent. Callers hold mu,
// or own s.
func (s *State) noteChief(h store.Hosted) {
	if h.AgentID == "" || !s.inChiefHome(h.Dir) {
		return
	}
	if began, ok := s.chiefs[h.AgentID]; !ok || h.CreatedAt.After(began) {
		s.chiefs[h.AgentID] = h.CreatedAt
	}
}

// mergeChief moves agent from's place as the chief to into, when from is
// merged into into. Callers hold mu.
func (s *State) mergeChief(from, into string) {
	began, ok := s.chiefs[from]
	if !ok {
		return
	}
	delete(s.chiefs, from)
	if was, ok := s.chiefs[into]; !ok || began.After(was) {
		s.chiefs[into] = began
	}
}

// isChief reports whether agent id is, or was, the chief's desk. Callers hold
// mu.
func (s *State) isChief(id string) bool {
	_, ok := s.chiefs[id]
	return ok
}

// inChiefHome reports whether dir is the chief's home by path alone, without
// touching the disk, so it is safe under mu: attn records desk runs by that
// path and refuses any other path to it first (ChiefFolder).
func (s *State) inChiefHome(dir string) bool {
	return s.opts.ChiefHome != "" && dir != "" && filepath.Clean(dir) == filepath.Clean(s.opts.ChiefHome)
}

// IsChiefHome reports whether dir, a hosted run's folder, is the chief of
// staff's home, which makes the run the desk.
func (s *State) IsChiefHome(dir string) bool { return s.inChiefHome(dir) }

// ChiefFolder reports whether dir is the chief's home under any name: its path,
// a link, or a case variant on a case-insensitive volume. It reads the disk, so
// callers must not hold mu.
func (s *State) ChiefFolder(dir string) bool {
	switch {
	case s.opts.ChiefHome == "" || dir == "":
		return false
	case s.inChiefHome(dir):
		return true
	}
	a, errA := os.Stat(dir)
	b, errB := os.Stat(s.opts.ChiefHome)
	return errA == nil && errB == nil && os.SameFile(a, b)
}

// Chief returns the chief's desk now: the latest live run in its home, unless
// its process ended or attn ended it for a new desk, in which case attn chief
// starts it again.
func (s *State) Chief() (ChiefDesk, error) {
	s.mu.RLock()
	var out ChiefDesk
	id := ""
	for _, h := range s.liveHosted() {
		if s.inChiefHome(h.Dir) && !h.Ending && !s.processEnded(h) {
			out.Run = &model.HostedRun{ID: h.RunID, Runtime: model.RuntimeTmux, Dir: h.Dir}
			id = h.AgentID
		}
	}
	if out.Run == nil {
		id = s.lastChief()
	}
	if id == "" {
		s.mu.RUnlock()
		return out, nil
	}
	if a, ok := s.agents[id]; ok {
		v := s.view(a)
		s.mu.RUnlock()
		out.Desk = &v
		return out, nil
	}
	s.mu.RUnlock()
	a, err := s.readAgent(id)
	switch {
	case errors.Is(err, ErrNotFound):
		return out, nil
	case err != nil:
		return ChiefDesk{}, err
	}
	s.mu.RLock()
	v := s.view(a)
	s.mu.RUnlock()
	out.Desk = &v
	return out, nil
}

// processEnded reports whether h, a live hosted run, has outlived its
// agent's process: Claude listed it, the poll has seen that process end, and
// no resume or restart by attn is starting it again. Callers hold mu.
func (s *State) processEnded(h store.Hosted) bool {
	id := h.AgentID
	return id != "" && s.agents[id].run == "" && s.resuming[id].RunID != h.RunID && !s.restartingNow(id)
}

// lastChief returns the agent whose run in the chief's home began last, or
// "" for none. Callers hold mu.
func (s *State) lastChief() string {
	last := ""
	for _, id := range sortedKeys(s.chiefs) {
		if last == "" || s.chiefs[id].After(s.chiefs[last]) {
			last = id
		}
	}
	return last
}

// BeginChief records the desk run spec asks for, as BeginHosted does, keeping
// it under the home's own path, with desk, the conversation it begins (none
// for a resume), in the same write.
func (s *State) BeginChief(spec node.RunSpec, desk *store.ChiefDesk, now time.Time) error {
	spec.Dir = s.opts.ChiefHome
	b := newBatch()
	if desk != nil {
		d := *desk
		d.Run, d.BeganAt = spec.ID, stamp(now)
		b.desks = append(b.desks, d)
	}
	return s.beginHosted(spec, b, now)
}

// FirstDesks records, as begun before attn kept memory, the conversation of
// every desk agent with none recorded among known (its first run in the
// chief's home taken as its beginning), so each has its row.
func (s *State) FirstDesks(known map[string]bool, now time.Time) error {
	ctx, cancel := storeCtx()
	defer cancel()
	runs, err := s.store.HostedIn(ctx, s.opts.ChiefHome)
	if err != nil {
		return fmt.Errorf("load the runs of the chief's desk: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b := newBatch()
	seen := map[string]bool{}
	for _, h := range runs {
		if h.AgentID == "" || known[h.AgentID] || seen[h.AgentID] || !s.inChiefHome(h.Dir) {
			continue
		}
		seen[h.AgentID] = true
		b.desks = append(b.desks, store.ChiefDesk{Run: h.RunID, Agent: h.AgentID, BeganAt: h.CreatedAt, BeganWhy: model.BeganFirst,
			BeforeMemory: true})
	}
	if err := s.commit(b, stamp(now)); err != nil {
		s.settle(false, stamp(now))
		return fmt.Errorf("record the desks from before memory: %w", err)
	}
	return nil
}

// BeginChiefResume resumes agent id, the chief's desk, as BeginResume does for
// other agents, in the home's own path whatever Claude named the folder.
func (s *State) BeginChiefResume(id, key string, now time.Time) (Resume, bool, error) {
	return s.beginResume(id, key, true, now)
}

// DeskFacts is the running desk as the shift change and memory read it: its
// agent as clients see it, its run, and whether its conversation has a
// prompt of yours (begun).
type DeskFacts struct {
	Agent model.Agent
	Run   string
	Begun bool
}

// RunningDesk returns the running desk's facts, false while none runs.
func (s *State) RunningDesk() (DeskFacts, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	a, ok := s.runningDesk()
	if !ok {
		return DeskFacts{}, false
	}
	return DeskFacts{Agent: s.view(a), Run: a.runID, Begun: a.rec.Begun}, true
}

// Folders returns the folders of every agent attn keeps, on the board and
// off it, the chief's desk's left out.
func (s *State) Folders() []string {
	stored, err := s.loadArchived()
	if err != nil {
		s.log.Warn("read the archived agents' folders", "err", err)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	seen := map[string]bool{}
	for id, a := range s.agents {
		if !s.isChief(id) {
			seen[a.rec.Cwd] = true
		}
	}
	for _, r := range stored {
		if !s.isChief(r.Agent.ID) {
			seen[r.Agent.Cwd] = true
		}
	}
	return slices.Sorted(maps.Keys(seen))
}
