package api

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/samsar/attn/internal/chief"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
)

// The shift change. At each look RunDesk judges whether one is due
// (chief.ShiftDue) and asks the state for a new desk as attn, which begins
// as a new desk you ask for does, at the running desk's safe point (and,
// while a terminal shows it, once it is left or quiet), the handoff first:
// memory's errand reads the conversation from where the last one stopped
// and writes what should outlast it as notes. Then the new desk starts,
// its prompt holding memory's view from those notes, and the old one ends,
// its conversation kept to resume, listed as an earlier desk.

// pastDesks is how many earlier desks the chief's view lists.
const pastDesks = 10

// resumableFor is how long whether an earlier desk's transcript is there is
// taken as read.
const resumableFor = 5 * time.Minute

// memoryOn reports whether memory's errands run, so a new desk hands off
// first.
func (s *Server) memoryOn() bool {
	return s.errands != nil && s.memory != nil && s.opts.Chief.Errands().Memory
}

// judgeShift asks for a shift change where one is due, and calls off the
// one attn asked for where its rule no longer holds; with memory's errands
// off none comes on its own.
func (s *Server) judgeShift(ctx context.Context) {
	now := s.opts.Now()
	if !s.memoryOn() || s.opts.Chief.Rotation() == model.RotateNever {
		s.opts.State.CallOffShift(now)
		return
	}
	desk, ok := s.opts.State.RunningDesk()
	if !ok {
		return
	}
	row, ok := s.deskRow(ctx, desk.Agent.ID)
	if !ok {
		return
	}
	n := chief.ShiftNow{Rule: s.opts.Chief.Rotation(), Looks: s.opts.State.Looks(), Began: row.BeganAt, Prompted: desk.Begun, Now: now}
	if c := desk.Agent.Context; c != nil {
		n.Context = float64(c.UsedPercent)
	}
	if a := desk.Agent; a.Activity == model.ActivityNeedsYou && a.Because == model.BecauseTurnDone {
		n.Quiet = a.Since
	}
	why, away := chief.ShiftDue(n)
	if why == "" {
		s.opts.State.CallOffShift(now)
		return
	}
	if s.opts.State.AskShift(why, away, now) {
		s.hub.publish(s.opts.State.Seq())
	}
}

// changeDesk begins the new desk change asks for, its handoff first while
// memory's errands run. A shift change attn asked for waits through the
// pause, memory's share of the day, or another of memory's errands
// running; one you asked for goes then without its tail. Memory's errands
// turned off as it hands off call off attn's, and yours goes as with them
// off.
func (s *Server) changeDesk(ctx context.Context, change state.DeskChange) {
	h, why := model.HandoffOff, ""
	if s.memoryOn() {
		s.opts.State.ShiftHanding(change.Key, s.opts.Now())
		s.hub.publish(s.opts.State.Seq())
		var err error
		h, why, err = s.errands.HandOff(ctx)
		s.opts.State.ShiftHanding(change.Key, time.Time{})
		switch {
		case ctx.Err() != nil:
			// The daemon stops: the next one judges the change again.
			return
		case errors.Is(err, chief.ErrHandoffBusy), errors.Is(err, chief.ErrHandoffWaits) && change.Auto:
			s.log.Debug("the chief's new desk waits for its handoff", "why", why)
			return
		case errors.Is(err, chief.ErrHandoffWaits):
			h = model.HandoffSkipped
		}
	}
	s.chiefMu.Lock()
	defer s.chiefMu.Unlock()
	now, ok := s.opts.State.NewDeskDue(s.opts.Now())
	switch {
	case !ok || now.Key != change.Key:
		return
	case !s.memoryOn() && now.Auto:
		s.opts.State.CallOffShift(s.opts.Now())
		return
	case !s.memoryOn():
		h, why = model.HandoffOff, ""
	}
	if _, err := s.replaceDesk(ctx, now, h, why); err != nil {
		s.log.Warn("the new chief's desk didn't start; the one running runs on", "err", firstLine(err.Error()))
	}
}

// deskRow is agent's desk conversation as attn.db keeps it.
func (s *Server) deskRow(ctx context.Context, agent string) (store.ChiefDesk, bool) {
	desks, err := s.desks(ctx)
	if err != nil {
		return store.ChiefDesk{}, false
	}
	i := slices.IndexFunc(desks, func(d store.ChiefDesk) bool { return d.Agent == agent })
	if i < 0 {
		return store.ChiefDesk{}, false
	}
	return desks[i], true
}

// desks is every desk conversation, the newest first, none where attn keeps
// no memory. A failed read is logged (misread): shift changes and earlier
// desks wait on it.
func (s *Server) desks(ctx context.Context) ([]store.ChiefDesk, error) {
	if s.opts.Memory == nil {
		return nil, nil
	}
	desks, err := s.opts.Memory.ChiefDesks(ctx)
	if err != nil {
		s.misread("the chief's desks", err)
	}
	return desks, err
}

// handoffLines counts the notes each desk conversation's handoffs wrote, by
// its session id; none where attn keeps no memory or can't read it.
func (s *Server) handoffLines(ctx context.Context) map[string]int {
	if s.opts.Memory == nil {
		return map[string]int{}
	}
	lines, err := s.opts.Memory.HandoffLines(ctx)
	if err != nil {
		s.misread("the handoffs' notes", err)
		return map[string]int{}
	}
	return lines
}

// misreadEvery is how often a read of the chief's records that keeps
// failing is logged again: it is tried at every look.
const misreadEvery = time.Hour

// misread logs that attn couldn't read what from attn.db, once per
// misreadEvery.
func (s *Server) misread(what string, err error) {
	now := s.opts.Now()
	s.misreads.Lock()
	last, ok := s.misreads.at[what]
	if ok && now.Sub(last) < misreadEvery {
		s.misreads.Unlock()
		return
	}
	if s.misreads.at == nil {
		s.misreads.at = map[string]time.Time{}
	}
	s.misreads.at[what] = now
	s.misreads.Unlock()
	s.log.Warn("attn couldn't read "+what+" from attn.db; it tries again at each look", "err", err)
}

// deskMemory is the memory part of row's desk's prompt: its view from the
// notes its conversation began with, and the line on the handoff of the
// desk before it where that didn't go.
func (s *Server) deskMemory(ctx context.Context, row store.ChiefDesk) string {
	if s.memory == nil {
		return ""
	}
	return s.memory.DeskPrompt(ctx, row.WakeThrough, s.handoffBefore(ctx, row))
}

// handoffBefore is the line on how the desk before row's handed off, ""
// where it did or none came before.
func (s *Server) handoffBefore(ctx context.Context, row store.ChiefDesk) string {
	desks, err := s.desks(ctx)
	if err != nil {
		return ""
	}
	for _, d := range desks {
		if d.BeganAt.Before(row.BeganAt) && d.Run != row.Run {
			return chief.HandoffWords(d.Handoff, d.HandoffWhy)
		}
	}
	return ""
}

// youNotes is how many notes your log holds, a new desk's view's size.
func (s *Server) youNotes(ctx context.Context) int {
	st, err := s.memory.Stats(ctx)
	if err != nil {
		return 0
	}
	for _, c := range st.Scopes {
		if c.Scope.Kind() == "you" {
			return c.Notes
		}
	}
	return 0
}

// chiefSpecFor is chiefSpec for agent's desk, its prompt's memory rendered
// again from the notes its conversation began with: a forget since is in
// it, so it no longer calls for a reload.
func (s *Server) chiefSpecFor(ctx context.Context, spec node.RunSpec, agent string, env []string) (node.RunSpec, error) {
	mem := ""
	if row, ok := s.deskRow(ctx, agent); ok {
		mem = s.deskMemory(ctx, row)
	}
	run, err := s.chiefSpec(spec, env, mem)
	if err == nil {
		s.forgets.clear(spec.ID)
	}
	return run, err
}

// whyDesksMisread is the chief's view's shift change row while attn can't
// read its desks.
const whyDesksMisread = "attn couldn't read the chief's desks in attn.db: none comes until it can (see attn's log)"

// shiftFrom is the shift change as the chief's view shows it, reusing desks
// and handoff lines already read for the request.
func (s *Server) shiftFrom(desk state.ChiefDesk, desks []store.ChiefDesk, desksErr error, lines map[string]int, sessionOf func(string) string) model.ChiefShift {
	sh := model.ChiefShift{Rule: s.opts.Chief.Rotation()}
	switch {
	case sh.Rule == model.RotateNever:
	case !s.memoryOn():
		sh.Off = "memory's errands are off: chief: errands: in config.yaml"
	case s.opts.State.ShiftFailed() != "":
		sh.Off = "the last shift change didn't begin: " + s.opts.State.ShiftFailed() + "; attn tries again once you're next away"
	}
	if why, waits, handing, ok := s.opts.State.Shift(s.opts.Now()); ok {
		sh.Due, sh.Waits, sh.HandingOff = why, waits, handing
	}
	if desk.Desk == nil {
		return sh
	}
	if desksErr != nil {
		if sh.Off == "" && sh.Rule != model.RotateNever {
			sh.Off = whyDesksMisread
		}
		return sh
	}
	for i, d := range desks {
		if d.Agent != desk.Desk.ID {
			continue
		}
		sh.Last = &model.ChiefShiftLast{At: d.BeganAt, Why: d.BeganWhy}
		if i+1 < len(desks) {
			prev := desks[i+1]
			sh.Last.Handoff, sh.Last.Detail = prev.Handoff, prev.HandoffWhy
			sh.Last.Lines = lines[sessionOf(prev.Agent)]
		}
		break
	}
	return sh
}

// memoryNow is memory at a glance for the chief's view.
func (s *Server) memoryNow(ctx context.Context) *model.ChiefMemory {
	if s.memory == nil {
		return nil
	}
	st, err := s.memory.Stats(ctx)
	if err != nil {
		s.misread("memory", err)
		return nil
	}
	m := &model.ChiefMemory{Due: st.Due, MergedAt: st.MergedAt}
	for _, c := range st.Scopes {
		m.Notes += c.Notes - c.Forgotten
	}
	if s.errands != nil {
		m.Waits = s.errands.MemoryWaits()
	}
	return m
}

// pastDesksFrom is the earlier desks, the newest first, pastDesks at most,
// the running one left out, each resumable unless its transcript is gone.
// Uncached resumability probes run concurrently and coalesce across callers.
func (s *Server) pastDesksFrom(ctx context.Context, running string, desks []store.ChiefDesk, desksErr error, lines map[string]int, sessionOf func(string) string) []model.ChiefDeskPast {
	out := []model.ChiefDeskPast{}
	if desksErr != nil {
		return out
	}
	var picked []store.ChiefDesk
	for _, d := range desks {
		if len(picked) == pastDesks {
			break
		}
		if d.Agent == "" || d.Agent == running {
			continue
		}
		picked = append(picked, d)
	}
	if len(picked) == 0 {
		return out
	}
	resumable := make([]bool, len(picked))
	now := s.opts.Now()
	var need []int
	s.resumables.Lock()
	for i, d := range picked {
		if r, ok := s.resumables.m[d.Agent]; ok && now.Sub(r.at) < resumableFor {
			resumable[i] = r.ok
		} else {
			need = append(need, i)
		}
	}
	s.resumables.Unlock()
	if len(need) == 1 {
		i := need[0]
		resumable[i] = s.resumable(ctx, picked[i].Agent)
	} else if len(need) > 1 {
		var wg sync.WaitGroup
		for _, i := range need {
			wg.Add(1)
			go func(idx int, agent string) {
				defer wg.Done()
				resumable[idx] = s.resumable(ctx, agent)
			}(i, picked[i].Agent)
		}
		wg.Wait()
	}
	out = make([]model.ChiefDeskPast, len(picked))
	for i, d := range picked {
		out[i] = model.ChiefDeskPast{
			Agent: d.Agent, BeganAt: d.BeganAt, BeganWhy: d.BeganWhy, EndedAt: d.EndedAt, Handoff: d.Handoff,
			Lines: lines[sessionOf(d.Agent)], Resumable: resumable[i],
		}
	}
	return out
}

// resumable reports whether agent's conversation can be resumed: its
// transcript is still there, as read within resumableFor. Concurrent probes for
// the same agent coalesce through singleflight.
func (s *Server) resumable(ctx context.Context, agent string) bool {
	s.resumables.Lock()
	r, ok := s.resumables.m[agent]
	s.resumables.Unlock()
	if ok && s.opts.Now().Sub(r.at) < resumableFor {
		return r.ok
	}
	v, _, _ := s.resumables.flight.Do(agent, func() (any, error) {
		reading, cancel := context.WithTimeout(context.WithoutCancel(ctx), deskWait)
		defer cancel()
		tr, err := errandAgents{s}.Transcript(reading, agent, model.TranscriptQuery{Limit: 1})
		ok := err == nil && !tr.Missing
		now := s.opts.Now()
		s.resumables.Lock()
		s.resumables.m[agent] = resumableRead{ok: ok, at: now}
		if len(s.resumables.m) > 64 {
			for k, entry := range s.resumables.m {
				if now.Sub(entry.at) >= 2*resumableFor {
					delete(s.resumables.m, k)
				}
			}
			for len(s.resumables.m) > 64 {
				var oldest string
				var oldestAt time.Time
				for k, entry := range s.resumables.m {
					if oldest == "" || entry.at.Before(oldestAt) {
						oldest, oldestAt = k, entry.at
					}
				}
				delete(s.resumables.m, oldest)
			}
		}
		s.resumables.Unlock()
		return ok, nil
	})
	return v.(bool)
}

// resumableRead is whether an earlier desk's transcript was there, and
// when that was read.
type resumableRead struct {
	ok bool
	at time.Time
}

// errandAgents' reads of the desk and the projects, for memory's errands.

func (a errandAgents) Desk() (chief.DeskNow, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), deskWait)
	defer cancel()
	desk, err := a.s.opts.State.Chief()
	if err != nil || desk.Desk == nil {
		return chief.DeskNow{}, false
	}
	row, ok := a.s.deskRow(ctx, desk.Desk.ID)
	if !ok {
		return chief.DeskNow{}, false
	}
	return chief.DeskNow{Row: row, Agent: *desk.Desk, Running: desk.Run != nil && desk.Desk.RunID == desk.Run.ID}, true
}

func (a errandAgents) Projects() []string { return a.s.projects() }
