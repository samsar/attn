package state

import (
	"strings"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// An agent's background work is read from its node on request; the state adds
// whether its conversation still runs and how the jobs it started are doing. A
// job sits under its agent while that agent is on the board.

const jobRunPrefix = "bg:"

// Work locates agent id's background work: conversation, harness, folder and
// when its process began. live reports whether a process runs it, or
// ErrNotFound.
func (s *State) Work(id string) (node.WorkQuery, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.followed(id)
	switch {
	case err != nil:
		return node.WorkQuery{}, false, err
	case a.rec.SessionID == "":
		return node.WorkQuery{}, false, refuse(ErrNotFound, "%s has no conversation yet", id)
	}
	return node.WorkQuery{Harness: a.rec.Harness, SessionID: a.rec.SessionID, Cwd: a.rec.Cwd, Since: a.started}, a.run != "", nil
}

// SettleWork completes w, agent id's background work as its node read it: jobs
// as their own agents show them, and, with no live process (live false),
// unfinished work as unknown.
func (s *State) SettleWork(id string, w model.Work, live bool) model.Work {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Agent = id
	if w.Items == nil {
		w.Items = []model.WorkItem{}
	}
	host, harness := s.opts.NodeID, ""
	if a, err := s.followed(id); err == nil {
		host, harness = a.rec.Host, a.rec.Harness
	}
	for i := range w.Items {
		it := &w.Items[i]
		if it.Kind == model.WorkJob {
			s.settleJob(host, harness, it)
			continue
		}
		if !live && it.Status == model.WorkRunning {
			it.Status, it.Detail = model.WorkUnknown, "its session ended before it said"
		}
	}
	w.Running = model.CountRunning(w.Items)
	return w
}

// settleJob fills in job it, of an agent of harness on host, from its own
// agent: title, status and end time. A job whose agent attn no longer follows
// can't be told. Callers hold mu.
func (s *State) settleJob(host, harness string, it *model.WorkItem) {
	id, a, ok := s.agentOfRun(s.keyOn(host, jobRunPrefix+it.ID))
	if !ok {
		it.Status, it.Detail = model.WorkUnknown, model.HarnessWord(harness)+" doesn't list it"
		return
	}
	v := s.view(a)
	it.Agent, it.Readable, it.Label = id, true, v.Title
	it.Status, it.Detail = jobStatus(v)
	if it.Status.Ended() && it.Status != model.WorkUnknown {
		it.EndedAt = a.since
	}
}

// jobStatus returns how a job is doing given v, its agent's view: as its run
// is, whatever you set its agent to. Once you set it, the card's line says
// what you did (paused, waiting: CI, done).
func jobStatus(v model.Agent) (model.WorkStatus, string) {
	var status model.WorkStatus
	detail := ""
	switch {
	case v.Activity == model.ActivityRunning:
		status = model.WorkRunning
	case v.Activity == model.ActivityEnded:
		status = model.WorkStopped
	case v.Activity == model.ActivityNeedsYou && v.Because == model.BecauseTurnDone:
		status = model.WorkFinished
	case v.Activity == model.ActivityNeedsYou && (v.Because == model.BecauseError || v.Because == model.BecauseExited):
		status, detail = model.WorkFailed, v.Detail
	case v.Activity == model.ActivityNeedsYou:
		status, detail = model.WorkNeedsYou, v.Detail
	default:
		status = model.WorkUnknown
	}
	if v.Intent != model.IntentActive {
		detail = v.Detail
	}
	return status, detail
}

// agentOfRun returns the agent whose live run is run. Callers hold mu.
func (s *State) agentOfRun(run string) (string, agent, bool) {
	for id, a := range s.agents {
		if a.run == run {
			return id, a, true
		}
	}
	return "", agent{}, false
}

// Job locates the transcript of item, a job agent id started, as a query for
// the caller; ok is false when attn follows no such job.
func (s *State) Job(id, item string) (q node.TranscriptQuery, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	parent, ok := s.agents[id]
	if strings.ContainsAny(item, ":/") || !ok {
		return node.TranscriptQuery{}, false
	}
	_, job, found := s.agentOfRun(s.keyOn(parent.rec.Host, jobRunPrefix+item))
	if !found || s.parentOf(job) != id || job.rec.SessionID == "" {
		return node.TranscriptQuery{}, false
	}
	return node.TranscriptQuery{Harness: job.rec.Harness, SessionID: job.rec.SessionID, Cwd: job.rec.Cwd}, true
}

// parentOf returns the agent whose run started a's (a background job) while
// attn follows it, or "" for any other agent. Callers hold mu.
func (s *State) parentOf(a agent) string {
	if a.startedBy == "" {
		return ""
	}
	id, _, ok := s.agentOfRun(a.startedBy)
	if !ok {
		return ""
	}
	return id
}

// underParent reports whether v sits under the agent that started it rather
// than on the board: it is a job of an agent on the board, and it neither
// waits on you nor has gone quiet. Callers hold mu.
func (s *State) underParent(v model.Agent) bool {
	if v.Parent == "" || tier(v) <= tierUnknown {
		return false
	}
	p, ok := s.agents[v.Parent]
	return ok && tier(s.view(p)) <= tierPaused
}
