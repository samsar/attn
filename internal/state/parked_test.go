package state

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// Pressing ← at a session's prompt (Claude Code 2.1.292) parks its conversation
// in a background job that carries on in the session's pane; Claude stops
// listing the session, though its process lives.
const (
	paneKey = "pane"
	jobKey  = "bg:5f3e9a1c"
	forkID  = "5f3e9a1c-0000-4000-8000-000000000200"
)

// session is the interactive session that parks, at its turn's end.
func session() node.Run {
	return inITerm2(run(paneKey, model.ActivityNeedsYou, model.BecauseTurnDone))
}

// parkedJob is the job the session parked, blocked on a dialog, shown in the
// session's pane.
func parkedJob() node.Run { return jobOf(session(), jobKey, forkID) }

// jobOf returns the job keyed key that s parked its conversation in (fork),
// blocked on a dialog and shown in s's pane.
func jobOf(s node.Run, key, fork string) node.Run {
	r := run(key, model.ActivityNeedsYou, model.BecauseDialog)
	r.PID, r.Kind, r.Cwd = 200, model.KindBackground, s.Cwd
	r.Conversation = node.Conversation{SessionID: fork, Title: s.Conversation.Title}
	r.Pane = node.Pane{Key: s.Key, PID: s.PID, StartedAt: t0.Add(-time.Hour), SessionID: s.Conversation.SessionID}
	r.TTY, r.Terminal = s.TTY, s.Terminal
	return r
}

// paneless returns the job with no pane, on Claude's own pty: its session's
// process has ended, or attn didn't know the session parked it.
func paneless(r node.Run) node.Run {
	r.Pane, r.TTY, r.Terminal = node.Pane{}, "/dev/ttys012", ""
	return r
}

// payloadOf decodes the payload of the one event of typ in events.
func payloadOf[P any](t *testing.T, events []store.Event, typ string) P {
	t.Helper()
	var p P
	for _, e := range events {
		if e.Type == typ {
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				t.Fatal(err)
			}
			return p
		}
	}
	t.Fatalf("no %s event in %+v", typ, events)
	return p
}

// followedRun returns the run the store says follows agent id, or "".
func (f *fixture) followedRun(id string) string {
	f.t.Helper()
	followed, err := f.rec.Followed(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	for _, a := range followed {
		if a.Agent.ID == id {
			return a.RunKey
		}
	}
	return ""
}

// The job a session parked is the session's agent's new run, with its
// conversation: no new agent, and the session's run, still live as the pane,
// is never ended. Enter goes to the pane. A restarted daemon finds the same.
func TestAParkedJobIsItsSessionsAgent(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(session()), t0)
	f.Apply(snapshot(parkedJob()), t0.Add(time.Minute))

	id := AgentID("local", paneKey)
	agents := f.Agents().Agents
	if len(agents) != 1 || agents[0].ID != id {
		t.Fatalf("agents %+v; want the session's alone", agents)
	}
	a := agents[0]
	if a.Kind != model.KindBackground || a.PID != 200 || a.Because != model.BecauseDialog || a.SessionID != forkID {
		t.Errorf("the agent is %s pid %d (%s) in %s; want the job, needing you, in the fork", a.Kind, a.PID, a.Because, a.SessionID)
	}
	if a.TTY != "/dev/ttys003" || a.Terminal != model.TerminalITerm2 {
		t.Errorf("Enter goes to %s in %s; want the pane", a.TTY, a.Terminal)
	}
	events := f.rec.eventsOf(id, store.EventRunParked, store.EventRunEnded, store.EventRunStarted)
	if len(events) != 1 {
		t.Fatalf("events %+v; want run.parked alone", events)
	}
	if p := payloadOf[parkPayload](t, events, store.EventRunParked); p != (parkPayload{Run: paneKey, Job: jobKey}) {
		t.Errorf("run.parked %+v", p)
	}
	if events := f.rec.eventsOf(AgentID("local", jobKey)); len(events) != 0 {
		t.Errorf("the job was made an agent: %+v", events)
	}
	for _, key := range []string{paneKey, jobKey} {
		if owner, err := f.rec.AgentForRun(t.Context(), key); err != nil || owner != id {
			t.Errorf("run %s is %q's (%v)", key, owner, err)
		}
	}
	if sessions, err := f.rec.Conversations(t.Context(), id); err != nil || !slices.Equal(sessionIDs(sessions), []string{"session-" + paneKey, forkID}) {
		t.Errorf("conversations %v (%v)", sessions, err)
	}
	if got := f.followedRun(id); got != jobKey {
		t.Errorf("followed by %q, want the job", got)
	}

	before := len(f.rec.eventsOf(id))
	f.restart()
	f.Apply(snapshot(parkedJob()), t0.Add(2*time.Minute))
	if agents := f.Agents().Agents; len(agents) != 1 || agents[0].ID != id || agents[0].TTY != "/dev/ttys003" {
		t.Errorf("after a restart: %+v", agents)
	}
	if after := f.rec.eventsOf(id); len(after) != before {
		t.Errorf("a restart wrote %+v", after[before:])
	}
}

// When the pane's process ends, the agent goes on in its job as a background
// agent with no tab: the pane's run ends, noting it was the pane, and an
// agent you marked done stays done, since nothing was resumed.
func TestAParkedJobsPaneCloses(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(session()), t0)
	f.Apply(snapshot(parkedJob()), t0.Add(time.Minute))
	f.act(paneKey, model.ActionDone, model.ActionRequest{}, t0.Add(2*time.Minute))
	f.Apply(snapshot(paneless(parkedJob())), t0.Add(3*time.Minute))

	id := AgentID("local", paneKey)
	a, err := f.Agent(id)
	if err != nil {
		t.Fatal(err)
	}
	if a.Agent.State != model.StateDone || a.Agent.Activity != model.ActivityNeedsYou || a.Agent.TTY != "/dev/ttys012" || a.Agent.Terminal != "" {
		t.Errorf("with its pane closed: %+v; want it done, its job live on its own pty, in no terminal", a.Agent)
	}
	events := f.rec.eventsOf(id, store.EventRunEnded)
	if p := payloadOf[runPayload](t, events, store.EventRunEnded); len(events) != 1 || p != (runPayload{Run: paneKey, Pane: true}) {
		t.Errorf("run.ended %+v", events)
	}
	if ended, err := f.rec.RunEnded(t.Context(), id); err != nil || !ended.Equal(t0.Add(3*time.Minute)) {
		t.Errorf("its last run ended %v (%v); want the pane's end", ended, err)
	}
	if got := f.followedRun(id); got != jobKey {
		t.Errorf("followed by %q, want the job", got)
	}
}

func TestAParkedJobEnds(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(session()), t0)
	f.Apply(snapshot(parkedJob()), t0.Add(time.Minute))
	f.Apply(snapshot(), t0.Add(2*time.Minute))

	if _, ok := f.find(paneKey); ok {
		t.Error("an agent whose job ended is still followed")
	}
	events := f.rec.eventsOf(AgentID("local", paneKey), store.EventRunEnded)
	if len(events) != 2 {
		t.Fatalf("run.ended %+v; want the job's and the pane's", events)
	}
	var job, pane runPayload
	if err := json.Unmarshal(events[0].Payload, &job); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(events[1].Payload, &pane); err != nil {
		t.Fatal(err)
	}
	if job != (runPayload{Run: jobKey}) || pane != (runPayload{Run: paneKey, Pane: true}) {
		t.Errorf("ended %+v, then %+v", job, pane)
	}
}

// A session Claude lists again, unparked, carries its agent again; the job,
// going on beside it as a fork, is an agent of its own from then on.
func TestAnUnparkedSessionCarriesItsAgentAgain(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(session()), t0)
	f.Apply(snapshot(parkedJob()), t0.Add(time.Minute))
	f.Apply(snapshot(session(), paneless(parkedJob())), t0.Add(2*time.Minute))

	id, fork := AgentID("local", paneKey), AgentID("local", "fork\x00"+jobKey)
	agents := f.Agents().Agents
	if len(agents) != 2 {
		t.Fatalf("agents %+v; want the session's and the fork's", agents)
	}
	for _, a := range agents {
		switch a.ID {
		case id:
			if a.Kind != model.KindInteractive || a.SessionID != "session-"+paneKey || a.PID != 100 {
				t.Errorf("the session's agent: %+v", a)
			}
		case fork:
			if a.Kind != model.KindBackground || a.SessionID != forkID || a.PID != 200 {
				t.Errorf("the fork: %+v", a)
			}
		default:
			t.Errorf("another agent: %+v", a)
		}
	}
	events := f.rec.eventsOf(id, store.EventRunUnparked, store.EventRunEnded)
	if p := payloadOf[parkPayload](t, events, store.EventRunUnparked); len(events) != 1 || p != (parkPayload{Run: paneKey, Job: jobKey}) {
		t.Errorf("events %+v", events)
	}
	if owner, err := f.rec.AgentForRun(t.Context(), jobKey); err != nil || owner != fork {
		t.Errorf("the job is %q's (%v), want the fork's", owner, err)
	}
	count := len(f.rec.eventsOf(id)) + len(f.rec.eventsOf(fork))
	f.Apply(snapshot(session(), paneless(parkedJob())), t0.Add(3*time.Minute))
	if again := len(f.rec.eventsOf(id)) + len(f.rec.eventsOf(fork)); again != count || len(f.Agents().Agents) != 2 {
		t.Errorf("the next poll wrote %d events, shows %d agents", again-count, len(f.Agents().Agents))
	}
}

// A job agent attn made before it knew the job was parked merges into the
// session's agent, which keeps its identity and takes the job's run,
// conversation and card.
func TestADuplicateOfAParkedJobMerges(t *testing.T) {
	f := newFixture(t)
	f.Apply(withHooks(nil, hooked(session(), t0)), t0)
	f.Apply(withHooks(nil), t0.Add(time.Minute))
	f.Apply(withHooks(nil, paneless(parkedJob())), t0.Add(time.Minute))

	id, dup := AgentID("local", paneKey), AgentID("local", jobKey)
	if a := f.agent(paneKey); a.Because != model.BecauseExited || a.Detail != "ended · it crashed or was killed" {
		t.Fatalf("the shape to heal: the session's agent %+v", a)
	}
	f.act(jobKey, model.ActionEdit, model.ActionRequest{Title: new("the job")}, t0.Add(time.Minute))
	f.Apply(withHooks(nil, parkedJob()), t0.Add(2*time.Minute))

	agents := f.Agents().Agents
	if len(agents) != 1 || agents[0].ID != id {
		t.Fatalf("agents %+v; want the session's alone", agents)
	}
	if a := agents[0]; a.Because != model.BecauseDialog || a.Activity != model.ActivityNeedsYou || a.Title != "the job" || a.TTY != "/dev/ttys003" {
		t.Errorf("merged: %+v; want the job's dialog, your title, the pane's tty", a)
	}
	if _, err := f.rec.Agent(t.Context(), dup); !isNotFound(err) {
		t.Errorf("the duplicate is still kept: %v", err)
	}
	merged := payloadOf[mergedPayload](t, f.rec.eventsOf(id, store.EventMerged), store.EventMerged)
	if merged != (mergedPayload{Agent: dup, Run: jobKey}) {
		t.Errorf("agent.merged %+v", merged)
	}
	if owner, err := f.rec.AgentForSession(t.Context(), forkID); err != nil || owner != id {
		t.Errorf("the fork's conversation is %q's (%v)", owner, err)
	}
	if got := f.followedRun(id); got != jobKey {
		t.Errorf("followed by %q, want the job", got)
	}

	// attn.db was copied first, and the merge logged by ids and the job's run
	// key alone.
	if kinds := f.rec.backupKinds(); !slices.Equal(kinds, []string{store.BackupBeforeMerge}) {
		t.Errorf("backups %q, want one before the merge", kinds)
	}
	logs := f.logs.String()
	if want := `"msg":"merged agent","from":"` + dup + `","into":"` + id + `","run":"` + jobKey + `"`; !strings.Contains(logs, want) {
		t.Errorf("the log lacks %s:\n%s", want, logs)
	}
	for _, private := range []string{forkID, "session-" + paneKey, "title " + paneKey, "the job", "/Users/test"} {
		if strings.Contains(logs, private) {
			t.Errorf("the log names %q:\n%s", private, logs)
		}
	}

	f.restart()
	f.Apply(withHooks(nil, parkedJob()), t0.Add(3*time.Minute))
	if agents := f.Agents().Agents; len(agents) != 1 || agents[0].ID != id {
		t.Errorf("after a restart: %+v", agents)
	}
}

// attn.db is copied only before a daemon's first merge: later merges in that
// daemon need no copy, but a restarted daemon's first does.
func TestOnlyADaemonsFirstMergeBacksUp(t *testing.T) {
	f := newFixture(t)
	merge := func(pane, job string, at time.Time) {
		t.Helper()
		s := inITerm2(run(pane, model.ActivityNeedsYou, model.BecauseTurnDone))
		j := jobOf(s, job, "fork-"+job)
		f.Apply(snapshot(s, paneless(j)), at)
		f.Apply(snapshot(j), at.Add(time.Second))
		if _, err := f.rec.Agent(t.Context(), AgentID("local", job)); !isNotFound(err) {
			t.Fatalf("the job's agent %s didn't merge: %v", job, err)
		}
	}
	merge("pane-1", "bg:00000001", t0)
	merge("pane-2", "bg:00000002", t0.Add(time.Minute))
	if kinds := f.rec.backupKinds(); len(kinds) != 1 {
		t.Errorf("backups %q after two merges, want one", kinds)
	}
	f.restart()
	merge("pane-3", "bg:00000003", t0.Add(2*time.Minute))
	if kinds := f.rec.backupKinds(); len(kinds) != 2 {
		t.Errorf("backups %q after a restarted daemon's first merge, want two", kinds)
	}
}

// A merge whose backup fails isn't made, as with a migration: nothing of
// that observation is written, the trust verdict says why, and the next poll
// merges once the copy works.
func TestAMergeWaitsForItsBackup(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(session(), paneless(parkedJob())), t0)
	f.rec.failBackups(errDiskFull)
	f.Apply(snapshot(parkedJob()), t0.Add(time.Second))

	dup := AgentID("local", jobKey)
	if _, err := f.rec.Agent(t.Context(), dup); err != nil {
		t.Errorf("merged without a backup: %v", err)
	}
	if events := f.rec.eventsOf(AgentID("local", paneKey), store.EventMerged); len(events) != 0 {
		t.Errorf("events %+v", events)
	}
	if tr := f.Status(t0).Trust; tr.Level != model.TrustDegraded || !strings.Contains(tr.Summary, "back up attn.db before merging agents") {
		t.Errorf("trust %+v; want it to say the backup failed", tr)
	}

	f.rec.failBackups(nil)
	f.Apply(snapshot(parkedJob()), t0.Add(2*time.Second))
	if _, err := f.rec.Agent(t.Context(), dup); !isNotFound(err) {
		t.Errorf("not merged once the backup works: %v", err)
	}
	if kinds := f.rec.backupKinds(); len(kinds) != 1 {
		t.Errorf("backups %q", kinds)
	}
	if tr := f.Status(t0).Trust; tr.Level != model.TrustOK {
		t.Errorf("trust %+v once the merge was written", tr)
	}
}

// A duplicate attn no longer follows (its job's run ended and you marked it
// done) is read from the store when its job turns out parked: it merges all
// the same, keeping what you wrote of it.
func TestADuplicateNotFollowedMerges(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(session(), paneless(parkedJob())), t0)
	f.act(jobKey, model.ActionEdit, model.ActionRequest{Title: new("the job")}, t0)
	f.act(jobKey, model.ActionDone, model.ActionRequest{}, t0)
	f.Apply(snapshot(session()), t0.Add(time.Minute))
	dup := AgentID("local", jobKey)
	if _, ok := f.agents[dup]; ok {
		t.Fatal("the duplicate is still followed")
	}

	f.Apply(snapshot(parkedJob()), t0.Add(2*time.Minute))
	agents := f.Agents().Agents
	if len(agents) != 1 || agents[0].ID != AgentID("local", paneKey) || agents[0].Title != "the job" {
		t.Fatalf("agents %+v; want the session's alone, with your title", agents)
	}
	if _, err := f.rec.Agent(t.Context(), dup); !isNotFound(err) {
		t.Errorf("the duplicate is still kept: %v", err)
	}
	if c, err := f.Card(agents[0].ID, nil); err != nil || c.Version != 1 || c.Title.Value != "the job" || c.Title.By != model.AuthorYou || len(c.Versions) != 1 {
		t.Errorf("the card, as kept: %+v, %v; want the job's, its write with it", c, err)
	}
}

// A pane that closed while the daemon was down leaves its run open in
// attn.db, since no poll saw it close: it ends with the agent's job, noting
// it was the pane, so a later daemon never follows the agent by it.
func TestAPaneThatClosedWhileTheDaemonWasDown(t *testing.T) {
	tests := []struct {
		name string
		// polls are what the restarted daemon sees, the last with the job
		// ended.
		polls []node.Snapshot
	}{
		{"its job goes on, then ends", []node.Snapshot{snapshot(paneless(parkedJob())), snapshot()}},
		{"its job ended too", []node.Snapshot{snapshot()}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.Apply(snapshot(session()), t0)
			f.Apply(snapshot(parkedJob()), t0.Add(time.Minute))
			f.restart()
			id := AgentID("local", paneKey)
			at := t0.Add(2 * time.Minute)
			for _, snap := range tt.polls {
				f.Apply(snap, at)
				at = at.Add(time.Minute)
			}

			if open, err := f.rec.OpenRuns(t.Context(), id); err != nil || len(open) != 0 {
				t.Errorf("open runs %q (%v); want none", open, err)
			}
			events := f.rec.eventsOf(id, store.EventRunEnded)
			if len(events) != 2 {
				t.Fatalf("run.ended %+v; want the job's and the pane's", events)
			}
			if p := payloadOf[runPayload](t, events[1:], store.EventRunEnded); p != (runPayload{Run: paneKey, Pane: true}) {
				t.Errorf("the pane's run.ended %+v", p)
			}
			f.restart()
			if _, ok := f.find(paneKey); ok || f.followedRun(id) != "" {
				t.Errorf("a later daemon follows the agent by %q", f.followedRun(id))
			}
		})
	}
}

// A poll between the job's start and the parking lists both and makes an
// agent of the job; the next poll, after the parking, merges it.
func TestAPollBeforeTheParking(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(session(), paneless(parkedJob())), t0)
	if n := len(f.Agents().Agents); n != 2 {
		t.Fatalf("%d agents before the parking", n)
	}
	f.Apply(snapshot(parkedJob()), t0.Add(2*time.Second))
	agents := f.Agents().Agents
	if len(agents) != 1 || agents[0].ID != AgentID("local", paneKey) {
		t.Errorf("agents %+v; want the session's alone", agents)
	}
	if events := f.rec.eventsOf(AgentID("local", paneKey), store.EventRunEnded); len(events) != 0 {
		t.Errorf("a run ended: %+v", events)
	}
}

// A pane attn knows only by its conversation (a session resumed in a process
// attn never saw, then parked) still names the job's agent.
func TestAPaneKnownByItsConversation(t *testing.T) {
	f := newFixture(t)
	earlier := run("earlier", model.ActivityNeedsYou, model.BecauseTurnDone)
	earlier.Conversation.SessionID = session().Conversation.SessionID
	f.Apply(snapshot(earlier), t0)
	f.Apply(snapshot(), t0.Add(time.Minute))
	f.Apply(snapshot(parkedJob()), t0.Add(2*time.Minute))
	agents := f.Agents().Agents
	if len(agents) != 1 || agents[0].ID != AgentID("local", "earlier") || agents[0].PID != 200 {
		t.Errorf("agents %+v; want the conversation's, in the job", agents)
	}
}

// A pane whose session attn never followed leaves the job as an agent of its
// own that owns the pane's run, so the session carries it once unparked; the
// job beside it is a fork with its own id.
func TestAPaneAttnNeverFollowed(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(parkedJob()), t0)
	id := AgentID("local", jobKey)
	if agents := f.Agents().Agents; len(agents) != 1 || agents[0].ID != id || agents[0].TTY != "/dev/ttys003" {
		t.Fatalf("agents %+v", agents)
	}
	f.Apply(snapshot(session(), paneless(parkedJob())), t0.Add(time.Minute))
	agents := f.Agents().Agents
	ids := []string{agents[0].ID, agents[1].ID}
	slices.Sort(ids)
	want := []string{id, AgentID("local", "fork\x00"+jobKey)}
	slices.Sort(want)
	if len(agents) != 2 || !slices.Equal(ids, want) {
		t.Errorf("agents %v, want %v", ids, want)
	}
	if a, err := f.Agent(id); err != nil || a.Agent.Kind != model.KindInteractive {
		t.Errorf("the job's agent, unparked: %+v (%v)", a.Agent, err)
	}
}

// A hosted session that hands its conversation to Claude's background host
// keeps its attn tmux pane on the job; the agent names the job's id (for claude
// attach) but never claims attn hosts it.
func TestAJobHandedOverInAttnsTmux(t *testing.T) {
	const runID = "r-0123456789ab"
	f := newFixture(t)
	f.Apply(snapshot(hosted(session(), runID)), t0)
	job := jobOf(hosted(session(), runID), jobKey, forkID)
	job.Pane.RunID, job.Pane.Attached, job.Pane.AttachedIn = runID, true, model.PlaceTab
	f.Apply(snapshot(job), t0.Add(time.Minute))

	id := AgentID("local", paneKey)
	view := func(when string) model.Agent {
		t.Helper()
		a, err := f.Agent(id)
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		return a.Agent
	}
	a := view("handed over")
	if a.Job != "5f3e9a1c" || a.ShownBy == nil || *a.ShownBy != (model.ShownBy{RunID: runID, Attached: true, AttachedIn: model.PlaceTab}) {
		t.Errorf("handed over: job %q, shown by %+v; want the job's id and its pane's run, in a tab", a.Job, a.ShownBy)
	}
	if a.Hosted() || a.RunID != "" || a.Attached || a.Terminal != model.TerminalTmux || a.TTY != "/dev/ttys010" {
		t.Errorf("handed over: runtime %q, run %q, attached %v, at %s in %q; want the job hosted by none, at its pane's tty in tmux", a.Runtime, a.RunID, a.Attached, a.TTY, a.Terminal)
	}

	// Detached while the job goes on working and attn.db takes no writes, since
	// what clients see of it needs none; attached again once it does.
	seq := f.Seq()
	f.rec.fail(errDiskFull)
	job.Activity, job.Because = model.ActivityRunning, ""
	job.Pane.Attached, job.Pane.AttachedIn = false, ""
	f.Apply(snapshot(job), t0.Add(2*time.Minute))
	if a := view("detached"); a.Activity != model.ActivityRunning || a.ShownBy == nil || *a.ShownBy != (model.ShownBy{RunID: runID}) || f.Seq() == seq {
		t.Errorf("detached: %s, shown by %+v, seq %d after %d; want it running, its run attached nowhere, and the change seen", a.Activity, a.ShownBy, f.Seq(), seq)
	}
	f.rec.fail(nil)
	job.Pane.Attached, job.Pane.AttachedIn = true, model.PlaceBoard
	f.Apply(snapshot(job), t0.Add(150*time.Second))
	if a := view("attached again"); a.ShownBy == nil || *a.ShownBy != (model.ShownBy{RunID: runID, Attached: true, AttachedIn: model.PlaceBoard}) {
		t.Errorf("attached again: shown by %+v; want its run, in a board", a.ShownBy)
	}

	f.Apply(snapshot(paneless(job)), t0.Add(3*time.Minute))
	if a := view("its pane closed"); a.Job != "5f3e9a1c" || a.ShownBy != nil {
		t.Errorf("its pane closed: job %q, shown by %+v; want the job's id alone", a.Job, a.ShownBy)
	}

	f.Apply(snapshot(), t0.Add(4*time.Minute))
	if a := view("ended"); a.Job != "" || a.ShownBy != nil {
		t.Errorf("ended: job %q, shown by %+v; want neither", a.Job, a.ShownBy)
	}

	g := newFixture(t)
	g.Apply(snapshot(session()), t0)
	g.Apply(snapshot(parkedJob()), t0.Add(time.Minute))
	if a, err := g.Agent(id); err != nil || a.Agent.Job != "5f3e9a1c" || a.Agent.ShownBy != nil {
		t.Errorf("parked in iTerm2: %+v (%v); want the job's id, and no run of attn's tmux", a.Agent, err)
	}
}
