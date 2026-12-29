package state

import (
	"cmp"
	"encoding/json"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/textutil"
)

// A process attn ended that outlives exitWait is yours to end: attn tells you
// once, in your board's toast, and says so in Archived and as resume refuses,
// with the command that ends it. That command can't be taken back, so it names
// a process only while attn knows that it is the harness's own, that attn
// started it in its own tmux, and, looking at it by itself right before the
// words are made, that it still runs.

// processFound is what a look at one process found.
type processFound int

const (
	// processUnknown: the look failed, or none was taken yet.
	processUnknown processFound = iota
	processRuns
	processGone
)

// endedEvents is how many of an agent's newest events endedProcess reads:
// little is written about an agent once it is archived.
const endedEvents = 100

// proc is the key of the process a restart or a move of a ends: its harness's
// own, or, until a look shows that, its run's.
func (a agent) proc() string { return cmp.Or(a.process, a.run) }

// endsWith reports whether a's live run goes with the process key names, which
// attn ends: it is that process's, or a session of its harness's server that
// showed in that process and shows in none now.
func (a agent) endsWith(key string) bool {
	_, _, own := node.ParseProcessKey(a.run)
	return a.run != "" && (a.proc() == key || !own && a.process == "")
}

// ownProcess returns the key of a's own process where attn can be sure that it
// started it, as run in its tmux: the node placed it in that run's pane, or it
// is the one attn ended as run (exitWatch.ended), whose pane has gone. "" for
// any other: one of yours, or, for a harness whose sessions go on in its
// server, a run's own process, which may be that server, other agents' too.
// Callers hold mu.
func (s *State) ownProcess(a agent, run string) string {
	if run == "" || a.process == "" || a.pid != 0 && s.goesOn(a.rec.Harness) {
		return ""
	}
	if a.runID == run || a.runID == "" && a.process == s.exits[run].ended {
		return a.process
	}
	return ""
}

// endedProcess returns the key of the process attn ended as run r, as the
// event of your archiving its agent keeps it, though it left it running then;
// "" where none does. The node that placed it knows it by its pane no longer
// once it starts again. Callers hold mu.
func (s *State) endedProcess(r store.Hosted) string {
	if key, asked := s.endedAs[r.RunID]; asked {
		return key
	}
	key, err := s.readEndedProcess(r)
	if err != nil {
		s.log.Warn("can't read which process attn ended", "agent", textutil.LogValue(r.AgentID), "run", textutil.LogValue(r.RunID), "err", textutil.LogError(err))
		return ""
	}
	s.endedAs[r.RunID] = key
	return key
}

// readEndedProcess is endedProcess, from attn.db.
func (s *State) readEndedProcess(r store.Hosted) (string, error) {
	ctx, cancel := storeCtx()
	defer cancel()
	events, err := s.store.Events(ctx, r.AgentID, 0, endedEvents)
	if err != nil {
		return "", err
	}
	for _, e := range events {
		var p intentPayload
		if e.Type != store.EventIntent || e.At.Before(r.CreatedAt) || json.Unmarshal(e.Payload, &p) != nil || p.Process == "" {
			continue
		}
		return p.Process, nil
	}
	return "", nil
}

// processKey parses key, a process of host's as the state names it. Callers
// hold mu.
func (s *State) processKey(host, key string) (pid int, start time.Time, ok bool) {
	return node.ParseProcessKey(strings.TrimPrefix(key, s.keyOn(host, "")))
}

// samePID reports whether keys, of two processes of host's, are of one pid.
// Callers hold mu.
func (s *State) samePID(host, one, other string) bool {
	a, _, ok := s.processKey(host, one)
	b, _, known := s.processKey(host, other)
	return ok && known && a == b
}

// loseExits leaves the time from the last look at host's runs to the next out of
// how long their processes have been exiting: host doesn't answer, and may be
// asleep. Callers hold mu.
func (s *State) loseExits(host string) {
	for run, w := range s.exits {
		if s.hostOfRun(run) == host {
			w.exiting.Lost()
			w.unsure.Lost()
			s.exits[run] = w
		}
	}
}

// notExited returns what attn knows of a's process, which it ends, once a
// moment won't settle whether that has exited: past exitWait, or while its host
// doesn't answer. nil for one still exiting in time, just gone, or not looked at
// yet; for a turn that goes on in the harness's server; and for an agent attn
// ends nothing of. Callers hold mu.
func (s *State) notExited(a agent) *model.NotExited {
	run, stopping := s.stoppingFor(a.rec.ID)
	if a.run == "" || !stopping || !s.hosted[run].Ending {
		return nil
	}
	w := s.exits[run]
	switch {
	case !s.reachOf(a.rec.Host, a.rec.Harness).answers:
		return &model.NotExited{Unsure: model.UnsureHost}
	case !w.late || s.servedOnly(a):
		return nil
	}
	own := s.ownProcess(a, run)
	pid, _, ok := s.processKey(a.rec.Host, own)
	switch {
	case !ok:
		return &model.NotExited{}
	case w.looked == own && w.found == processRuns:
		return &model.NotExited{PID: pid}
	case s.viewStale(a.rec):
		return &model.NotExited{Unsure: model.UnsureHarness}
	case w.looked == own && w.found == processUnknown:
		return &model.NotExited{Unsure: model.UnsureProcess}
	}
	return nil
}

// NotExited says why resume refuses agent id once its process, which attn
// ended, hasn't exited in time, or may not have; "" otherwise.
func (s *State) NotExited(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.agents[id]
	if !ok {
		return ""
	}
	n := s.notExited(a)
	if n == nil {
		return ""
	}
	return s.view(a).NotExitedRefusal(*n)
}

// leftView is a's view, with whether attn is ending its process, and what
// notExited says of that, where it has left the board. Only it carries those: an
// answer kept to be given again (ActionResult) mustn't name a process. Callers hold
// mu.
func (s *State) leftView(a agent) model.Agent {
	v := s.view(a)
	if v.Left != nil {
		v.Left.NotExited = s.notExited(a)
		_, stopping := s.stopping[a.runID]
		v.Left.Ending = stopping && s.hosted[a.runID].Ending && v.Left.NotExited == nil
	}
	return v
}

// Unexited is a process that attn ended and that outlived exitWait: of run, on
// host, begun at Start.
type Unexited struct {
	Run, Host string
	PID       int
	Start     time.Time
	key       string
}

// Unexited returns the processes notExited would name, each to be looked at by
// itself right before it does (SawUnexited), those on hosts that answer.
func (s *State) Unexited() []Unexited {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Unexited
	for run, w := range s.exits {
		a := s.agents[s.stopping[run]]
		if !w.late || a.run == "" || !s.reachOf(a.rec.Host, a.rec.Harness).answers {
			continue
		}
		own := s.ownProcess(a, run)
		if pid, start, ok := s.processKey(a.rec.Host, own); ok {
			out = append(out, Unexited{Run: run, Host: a.rec.Host, PID: pid, Start: start, key: own})
		}
	}
	return out
}

// SawUnexited takes in a look at u by itself: whether it has gone, or err where
// that can't be told.
func (s *State) SawUnexited(u Unexited, gone bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, waits := s.exits[u.Run]
	if !waits {
		return
	}
	w.looked, w.found = u.key, processRuns
	switch {
	case err != nil:
		w.found = processUnknown
	case gone:
		w.found = processGone
	}
	s.exits[u.Run] = w
}
