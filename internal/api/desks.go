package api

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/samsar/attn/internal/chief"
	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/textutil"
)

// The desk's conversations as attn.db keeps them: the running one's row,
// whose view of memory its prompt holds, and the earlier ones, which the
// chief's view lists and you can resume.

// pastDesks is how many earlier desks the chief's view lists.
const pastDesks = 10

// resumableFor is how long whether an earlier desk's transcript is there is
// taken as read.
const resumableFor = 5 * time.Minute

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
// no memory. A failed read is logged (misread).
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

// deskBegins is what row's desk's prompt has after attn's words and yours:
// the tasks open now, and memory's view from the notes its conversation began
// with, last, where a forget can cut it.
func (s *Server) deskBegins(ctx context.Context, row store.ChiefDesk) string {
	if s.memory == nil {
		return ""
	}
	open, err := s.opts.State.OpenTasks()
	if err != nil {
		s.log.Warn("a desk begins without its open tasks: attn couldn't read them", "err", err)
	}
	return chief.TasksPrompt(open, err) + "\n" + s.memory.DeskPrompt(ctx, row.WakeThrough)
}

// youNotes is how many notes your log holds, which a new desk's view is of.
func (s *Server) youNotes(ctx context.Context) int {
	scopes, err := s.memory.Scopes(ctx)
	if err != nil {
		return 0
	}
	for _, c := range scopes {
		if c.Scope == memory.You {
			return c.Notes
		}
	}
	return 0
}

// chiefSpecFor is chiefSpec for agent's desk, its prompt's open tasks and
// memory rendered again, memory from the notes its conversation began with: a forget since is in
// it, so it no longer calls for a reload.
func (s *Server) chiefSpecFor(ctx context.Context, spec node.RunSpec, agent string, env []string) (node.RunSpec, error) {
	mem := ""
	if row, ok := s.deskRow(ctx, agent); ok {
		mem = s.deskBegins(ctx, row)
	}
	run, err := s.chiefSpec(spec, env, mem)
	if err == nil {
		s.forgets.clear(spec.ID)
	}
	return run, err
}

// memoryNow is memory at a glance for the chief's view.
func (s *Server) memoryNow(ctx context.Context) *model.ChiefMemory {
	if s.memory == nil {
		return nil
	}
	scopes, err := s.memory.Scopes(ctx)
	if err != nil {
		s.misread("memory", err)
		return nil
	}
	m := &model.ChiefMemory{}
	for _, c := range scopes {
		m.Notes += c.Notes - c.Forgotten
	}
	return m
}

// pastDesksFrom is the earlier desks, the newest first, pastDesks at most,
// the running one left out, each resumable unless its transcript is gone, with
// the last thing you asked in it. Their transcripts are read at once.
func (s *Server) pastDesksFrom(ctx context.Context, running string, desks []store.ChiefDesk) []model.ChiefDeskPast {
	out := []model.ChiefDeskPast{}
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
	out = make([]model.ChiefDeskPast, len(picked))
	var wg sync.WaitGroup
	for i, d := range picked {
		wg.Go(func() {
			r := s.resumable(ctx, d.Agent)
			out[i] = model.ChiefDeskPast{Agent: d.Agent, BeganAt: d.BeganAt, EndedAt: d.EndedAt, Resumable: r.ok, Asked: r.asked}
		})
	}
	wg.Wait()
	return out
}

// resumable is whether agent's conversation can be resumed, its transcript still
// being there, and the last thing you asked in it, as read within resumableFor.
// Concurrent probes for the same agent coalesce through singleflight.
func (s *Server) resumable(ctx context.Context, agent string) resumableRead {
	s.resumables.Lock()
	was, ok := s.resumables.m[agent]
	s.resumables.Unlock()
	if ok && s.opts.Now().Sub(was.at) < resumableFor {
		return was
	}
	v, _, _ := s.resumables.flight.Do(agent, func() (any, error) {
		reading, cancel := context.WithTimeout(context.WithoutCancel(ctx), deskWait)
		defer cancel()
		tr, err := s.lastRecords(reading, agent, 1)
		now := s.opts.Now()
		r := resumableRead{ok: err == nil && !tr.Missing, at: now}
		if r.ok && len(tr.Records) > 0 {
			// What it says is read again only once it goes on.
			if r.asked, r.last = was.asked, tr.Records[0].ID; r.last != was.last {
				if r.asked, err = s.lastAsked(reading, agent); err != nil {
					r.last = ""
				}
			}
		}
		s.resumables.Lock()
		s.resumables.m[agent] = r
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
		return r, nil
	})
	return v.(resumableRead)
}

// resumableRead is whether an earlier desk's transcript was there, the last thing
// you asked in it, its newest record then, and when that was read.
type resumableRead struct {
	ok          bool
	asked, last string
	at          time.Time
}

const (
	// askedPages of askedRecords are read back from a desk's end for what you asked
	// last, of which askedRunes are served.
	askedPages, askedRecords = 5, 200
	askedRunes               = 200
)

// lastAsked is the last thing you asked in agent's conversation: its newest prompt
// but for what attn told the chief there, and slash commands alone; "" for none near
// its end.
func (s *Server) lastAsked(ctx context.Context, agent string) (string, error) {
	before := ""
	for range askedPages {
		tr, err := s.recordsBefore(ctx, agent, before, askedRecords)
		if err != nil {
			return "", err
		}
		for _, r := range slices.Backward(tr.Records) {
			if r.Kind != model.RecordPrompt || strings.HasPrefix(r.Text, model.WakePrefix) ||
				strings.HasPrefix(r.Text, "/") && len(strings.Fields(r.Text)) == 1 {
				continue
			}
			if text := textutil.Clean(strings.Join(strings.Fields(r.Text), " "), askedRunes); text != "" {
				return text, nil
			}
		}
		if before = tr.Start; !tr.More || before == "" {
			break
		}
	}
	return "", nil
}

// lastRecords is the newest limit records of agent's conversation, read by its
// node.
func (s *Server) lastRecords(ctx context.Context, agent string, limit int) (model.Transcript, error) {
	return s.recordsBefore(ctx, agent, "", limit)
}

// recordsBefore is the limit records of agent's conversation before the cursor
// before, its newest for "".
func (s *Server) recordsBefore(ctx context.Context, agent, before string, limit int) (model.Transcript, error) {
	where, err := s.opts.State.Transcript(agent, "")
	if err != nil {
		return model.Transcript{}, err
	}
	n, err := s.nodeOf(agent)
	if err != nil {
		return model.Transcript{}, err
	}
	return n.Transcript(ctx, node.TranscriptQuery{Harness: where.Harness, SessionID: where.SessionID, Cwd: where.Cwd, Before: before, Limit: limit})
}
