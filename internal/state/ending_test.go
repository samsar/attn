package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// Without a process choice, done and drop end an idle hosted Claude and refuse
// a working one; keep leaves it running and end ends it regardless.
func TestArchivingEndsAHostedClaude(t *testing.T) {
	type doing func(r *node.Run)
	idle := func(*node.Run) {}
	states := []struct {
		name  string
		doing doing
		busy  string
	}{
		{"at its prompt", idle, ""},
		{"ended in an error", func(r *node.Run) { r.Because = model.BecauseError }, ""},
		{"in a split", func(r *node.Run) { r.Attached, r.AttachedIn = true, model.PlaceSplit }, ""},
		{"a job it started running", func(r *node.Run) { r.Work = model.WorkCounts{Jobs: 1} }, ""},
		{"working", func(r *node.Run) { r.Activity, r.Because = model.ActivityRunning, "" }, "is working"},
		{"with subagents running", func(r *node.Run) {
			r.Activity, r.Because, r.Background = model.ActivityRunning, "", true
			r.Work = model.WorkCounts{Subagents: 2, Shells: 1, Jobs: 1}
		}, "has 2 subagents · 1 shell running"},
		{"in the background, nothing read", func(r *node.Run) {
			r.Activity, r.Because, r.Background = model.ActivityRunning, "", true
		}, "is working in the background"},
		{"asking for an approval", func(r *node.Run) { r.Because = model.BecauseApproval }, "is waiting for your approval"},
		{"asking a question", func(r *node.Run) { r.Because = model.BecauseQuestion }, "is asking you a question"},
		{"at a dialog", func(r *node.Run) { r.Because = model.BecauseDialog }, "has a dialog open"},
		{"quiet", func(r *node.Run) { r.Activity, r.Because = model.ActivityUnknown, "" }, "may be working"},
		{"at its prompt, not all of it seen", func(r *node.Run) { r.Unsure = true }, "may be working"},
		{"working, not all of it seen", func(r *node.Run) { r.Activity, r.Because, r.Unsure = model.ActivityRunning, "", true }, "is working"},
	}
	for _, st := range states {
		for _, action := range []string{model.ActionDone, model.ActionDrop} {
			for _, process := range []model.ProcessChoice{"", model.ProcessKeep, model.ProcessEnd} {
				t.Run(st.name+"/"+action+"/"+string(process), func(t *testing.T) {
					f, r := hostingFixture(t)
					st.doing(&r)
					f.Apply(snapshot(r), t0.Add(time.Second))
					id := AgentID("local", "pid:42:1")
					if got := f.agent("pid:42:1").Busy; got != st.busy {
						t.Errorf("busy %q, want %q", got, st.busy)
					}
					res, err := f.Act(id, action, model.ActionRequest{Process: process}, nextKey(), t0.Add(2*time.Second))
					if process == "" && st.busy != "" {
						var refusal *Refusal
						if !errors.As(err, &refusal) || !errors.Is(err, ErrWorking) || refusal.Reason != "“title pid:42:1” "+st.busy {
							t.Fatalf("refused %v, want ErrWorking saying it %s", err, st.busy)
						}
						if a := f.agent("pid:42:1"); a.Intent != model.IntentActive || f.Stopping("r-000000000001") {
							t.Errorf("refused, yet %s, attn ending it %v", a.Intent, f.Stopping("r-000000000001"))
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					ends := process == model.ProcessEnd || process == "" && st.busy == ""
					checkArchived(t, f, res, action, ends)
				})
			}
		}
	}
}

// checkArchived checks that action archived the hosted fixture's agent, as res
// says, with its Claude ended (its work no longer asked about) or left running.
func checkArchived(t *testing.T, f *fixture, res model.ActionResult, action string, ends bool) {
	t.Helper()
	id := AgentID("local", "pid:42:1")
	want := map[string]model.State{model.ActionDone: model.StateDone, model.ActionDrop: model.StateDropped}[action]
	if res.Agent.State != want || res.Change == 0 {
		t.Errorf("answered %s, change %d; want %s", res.Agent.State, res.Change, want)
	}
	if (res.Ending == "r-000000000001") != ends || ends == (res.Ending == "") {
		t.Errorf("answered ending %q, want ending %v", res.Ending, ends)
	}
	if ends && res.Agent.Busy != "" {
		t.Errorf("answered busy %q of a Claude attn ends", res.Agent.Busy)
	}
	if live := f.liveHosted(); len(live) != 1 || live[0].Ending != ends {
		t.Errorf("attn.db's run %+v, want ending %v", live, ends)
	}
	j := f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, t0.Add(3*time.Second))
	if wantStop := []string{"r-000000000001"}; ends != slices.Equal(j.Stop, wantStop) || !ends && len(j.Stop) != 0 {
		t.Errorf("judged %+v, want it stopped %v", j, ends)
	}
	events := f.rec.eventsOf(id, store.EventIntent)
	var p intentPayload
	if err := json.Unmarshal(events[len(events)-1].Payload, &p); err != nil {
		t.Fatal(err)
	}
	words := map[bool]string{true: "attn ended its Claude", false: "you left its Claude running"}[ends]
	if wantClaude := map[bool]string{true: claudeEnded, false: claudeKept}[ends]; p.Claude != wantClaude || !strings.HasSuffix(intentWords(p), " · "+words) {
		t.Errorf("the intent event says %q of its Claude (%q), want %q", p.Claude, intentWords(p), wantClaude)
	}
}

// attn never ends a process it didn't start: on your own Claude, done, drop and
// keep leave it running and end is refused; an ended agent has nothing to end.
// A process choice goes only with done and drop.
func TestArchivingEndsNothingElse(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(inITerm2(run("pid:7:1", model.ActivityNeedsYou, model.BecauseTurnDone)), run("pid:8:1", model.ActivityRunning, "")), t0)
	if busy := f.agent("pid:7:1").Busy; busy != "" {
		t.Errorf("an agent of yours says busy %q", busy)
	}
	id := AgentID("local", "pid:7:1")
	_, err := f.Act(id, model.ActionDone, model.ActionRequest{Process: model.ProcessEnd}, nextKey(), t0.Add(time.Second))
	var refusal *Refusal
	if !errors.As(err, &refusal) || !errors.Is(err, ErrCantEnd) || refusal.Reason != "attn never ends a Claude it didn't start: “title pid:7:1” runs in iTerm2" {
		t.Errorf("end of one of yours: %v, want ErrCantEnd", err)
	}
	for _, process := range []model.ProcessChoice{"", model.ProcessKeep} {
		res := f.act("pid:8:1", model.ActionDrop, model.ActionRequest{Process: process}, t0.Add(2*time.Second))
		if res.Ending != "" || res.Agent.State != model.StateDropped {
			t.Errorf("drop %q of one of yours: %+v", process, res)
		}
		f.act("pid:8:1", model.ActionResume, model.ActionRequest{}, t0.Add(3*time.Second))
	}
	if events := f.rec.eventsOf(AgentID("local", "pid:8:1"), store.EventIntent); strings.Contains(string(events[0].Payload), "claude") {
		t.Errorf("an intent event of one of yours says something of its Claude: %s", events[0].Payload)
	}

	h, _ := hostingFixture(t)
	h.Apply(snapshot(), t0.Add(time.Minute))
	if res := h.act("pid:42:1", model.ActionDone, model.ActionRequest{Process: model.ProcessEnd}, t0.Add(2*time.Minute)); res.Ending != "" {
		t.Errorf("end of an agent whose process ended: %+v", res)
	}

	for _, tt := range []struct {
		action string
		p      model.ProcessChoice
	}{{model.ActionPark, model.ProcessEnd}, {model.ActionResume, model.ProcessKeep}, {model.ActionDone, "kill"}} {
		if _, err := f.Act(AgentID("local", "pid:8:1"), tt.action, model.ActionRequest{Process: tt.p}, nextKey(), t0.Add(4*time.Second)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s with process %q: %v, want ErrInvalid", tt.action, tt.p, err)
		}
	}
}

// The Claude attn ends goes once its run is stopped: while it is still exiting
// the agent stays as you set it with resume refused; once the poll sees it end,
// its record ends and u resumes its conversation.
func TestEndedClaudeGoes(t *testing.T) {
	f, r := hostingFixture(t)
	id := AgentID("local", "pid:42:1")
	res := f.act("pid:42:1", model.ActionDone, model.ActionRequest{}, t0.Add(time.Second))
	if res.Ending != "r-000000000001" || !f.Stopping("r-000000000001") {
		t.Fatalf("done: %+v, stopping %v", res, f.Stopping("r-000000000001"))
	}
	select {
	case <-f.Hosting():
	default:
		t.Error("ending it left nothing to judge")
	}
	if j := f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, t0.Add(2*time.Second)); !slices.Equal(j.Stop, []string{"r-000000000001"}) {
		t.Fatalf("judged %+v, want its run stopped", j)
	}

	// Stopped: its session gone, its Claude exiting.
	j := f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(3*time.Second))
	if len(j.Stop) != 0 || !j.Idle || len(j.Resumes) != 0 || !f.Stopping("r-000000000001") {
		t.Errorf("judged as its Claude exits: %+v, stopping %v; want the server idle, the run stopping still", j, f.Stopping("r-000000000001"))
	}
	for i, exiting := range []node.Run{
		withHint(hosted(run("pid:42:1", model.ActivityRunning, ""), "r-000000000001"), t0.Add(4*time.Second)),
		withHint(r, t0.Add(5*time.Second)),
	} {
		f.Apply(snapshot(exiting), t0.Add(time.Duration(4+i)*time.Second))
		if a := f.agent("pid:42:1"); a.State != model.StateDone || a.Busy != "" {
			t.Errorf("as its Claude exits, %s: %s, busy %q; want it done", exiting.Activity, a.State, a.Busy)
		}
	}
	if _, err := f.Act(id, model.ActionResume, model.ActionRequest{}, nextKey(), t0.Add(6*time.Second)); !errors.Is(err, ErrCantResume) || err.Error() != fmt.Sprintf(whyEnding, "Claude") {
		t.Errorf("resume as its Claude exits: %v, want %q", err, fmt.Sprintf(whyEnding, "Claude"))
	}
	f.JudgeHosting(node.Hosting{}, t0.Add(7*time.Second)) // the server ended: still its Claude's to say
	if live := f.liveHosted(); len(live) != 1 || live[0].State != store.HostedLive {
		t.Errorf("attn.db's run once the server ended %+v, want it live while its Claude exits", live)
	}

	// The process is gone as the poll sees it, but its record isn't judged yet,
	// so resume still waits.
	f.Apply(snapshot(), t0.Add(8*time.Second))
	f.hosts = true
	if _, _, err := f.BeginResume(id, nextKey(), t0.Add(9*time.Second)); !errors.Is(err, ErrCantResume) || err.Error() != fmt.Sprintf(whyEnding, "Claude") {
		t.Errorf("u before its run is judged: %v, want %q", err, fmt.Sprintf(whyEnding, "Claude"))
	}
	if j := f.JudgeHosting(node.Hosting{}, t0.Add(10*time.Second)); len(j.Resumes) != 0 {
		t.Errorf("judged once it ended: %+v, want nothing resumed", j)
	}
	if live, stopping := f.liveHosted(), f.Stopping("r-000000000001"); len(live) != 0 || stopping {
		t.Errorf("once ended: live %+v, stopping %v", live, stopping)
	}
	if strings.Contains(f.logs.String(), "not resuming an agent attn's tmux lost") {
		t.Errorf("its run was judged lost: %s", f.logs.String())
	}
	if a := f.archivedAgent(id); a.State != model.StateDone {
		t.Errorf("archived as %s, want done", a.State)
	}
	res2, ok, err := f.BeginResume(id, nextKey(), t0.Add(11*time.Second))
	if err != nil || !ok || !res2.New || res2.Session != "session-pid:42:1" || res2.Dir != "/Users/test/projects/pid:42:1" || !slices.Equal(res2.Args, []string{"--model", "opus"}) {
		t.Errorf("u once it ended: %+v, %v, %v; want its conversation resumed, in its folder, with its arguments", res2, ok, err)
	}
}

// A daemon that stops between your word and the stop leaves the run to the
// next, since attn.db marks it. A run you ended whose server is gone (a reboot)
// has ended and is never resumed.
func TestEndingOutlivesTheDaemon(t *testing.T) {
	f, _ := hostingFixture(t)
	f.act("pid:42:1", model.ActionDrop, model.ActionRequest{}, t0.Add(time.Second))
	f.restart()
	if !f.Stopping("r-000000000001") {
		t.Fatal("the next daemon doesn't stop the run attn ends")
	}
	if j := f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, t0.Add(time.Minute)); !slices.Equal(j.Stop, []string{"r-000000000001"}) {
		t.Errorf("the next daemon judged %+v, want the run stopped", j)
	}

	f.restart()
	if j := f.JudgeHosting(node.Hosting{}, t0.Add(2*time.Minute)); len(j.Resumes) != 0 || len(j.Stop) != 0 {
		t.Errorf("the server gone as the next daemon starts: judged %+v, want nothing resumed", j)
	}
	if live := f.liveHosted(); len(live) != 1 || !f.Stopping("r-000000000001") {
		t.Errorf("before the next daemon's first poll: live %+v, want its run as it was", live)
	}
	f.Apply(snapshot(), t0.Add(3*time.Minute))
	if j := f.JudgeHosting(node.Hosting{}, t0.Add(4*time.Minute)); len(j.Resumes) != 0 {
		t.Errorf("judged once polled: %+v, want nothing resumed", j)
	}
	if live := f.liveHosted(); len(live) != 0 {
		t.Errorf("live %+v, want its run ended", live)
	}
}

// A daemon that starts while the stopped Claude is still exiting recognizes it
// by its start time as the run attn ends; a process begun after you archived it
// (your own claude --resume) isn't it.
func TestEndingOutlivesARestartMidExit(t *testing.T) {
	f, _ := hostingFixture(t)
	id := AgentID("local", "pid:42:1")
	f.act("pid:42:1", model.ActionDone, model.ActionRequest{}, t0.Add(time.Second))
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, t0.Add(2*time.Second))
	f.restart()
	if j := f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(3*time.Second)); len(j.Resumes) != 0 || len(j.Stop) != 0 || len(f.liveHosted()) != 1 {
		t.Fatalf("judged before the first poll: %+v, live %+v; want its run as it was", j, f.liveHosted())
	}
	unplaced := func(a model.Activity, b model.Because, at time.Time) node.Run {
		r := withHint(run("pid:42:1", a, b), at)
		r.TTY, r.Terminal, r.StartedAt = "/dev/ttys010", model.TerminalTmux, t0
		return r
	}
	f.Apply(snapshot(unplaced(model.ActivityRunning, "", t0.Add(4*time.Second))), t0.Add(4*time.Second))
	f.Apply(snapshot(unplaced(model.ActivityNeedsYou, model.BecauseTurnDone, t0.Add(5*time.Second))), t0.Add(5*time.Second))
	if a := f.agent("pid:42:1"); a.State != model.StateDone {
		t.Errorf("as its Claude exits, needing you: %s, want it done", a.State)
	}
	if _, err := f.Act(id, model.ActionResume, model.ActionRequest{}, nextKey(), t0.Add(6*time.Second)); !errors.Is(err, ErrCantResume) || err.Error() != fmt.Sprintf(whyEnding, "Claude") {
		t.Errorf("resume as its Claude exits: %v, want %q", err, fmt.Sprintf(whyEnding, "Claude"))
	}
	if _, err := f.Act(id, model.ActionDrop, model.ActionRequest{Process: model.ProcessKeep}, nextKey(), t0.Add(6*time.Second)); !errors.Is(err, ErrEnding) {
		t.Errorf("drop, keep, as its Claude exits: %v, want ErrEnding", err)
	}
	if res := f.act("pid:42:1", model.ActionDrop, model.ActionRequest{}, t0.Add(6*time.Second)); res.Ending != "r-000000000001" {
		t.Errorf("drop as its Claude exits: %+v, want it answered as ending", res)
	}
	if f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(7*time.Second)); len(f.liveHosted()) != 1 {
		t.Errorf("judged as its Claude exits: live %+v, want its run as it was", f.liveHosted())
	}
	f.Apply(snapshot(), t0.Add(8*time.Second))
	if j := f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(9*time.Second)); len(j.Resumes) != 0 || len(f.liveHosted()) != 0 || f.Stopping("r-000000000001") {
		t.Errorf("once it ended: %+v, live %+v; want its run ended, nothing resumed", j, f.liveHosted())
	}

	g, _ := hostingFixture(t)
	g.act("pid:42:1", model.ActionDone, model.ActionRequest{}, t0.Add(time.Second))
	g.restart()
	yours := run("pid:42:1", model.ActivityNeedsYou, model.BecauseTurnDone)
	yours.StartedAt = t0.Add(2 * time.Second)
	g.Apply(snapshot(yours), t0.Add(3*time.Second))
	if g.JudgeHosting(node.Hosting{Server: server1}, t0.Add(4*time.Second)); len(g.liveHosted()) != 0 || g.Stopping("r-000000000001") {
		t.Errorf("a process begun after you archived it: live %+v, want the run attn ended judged ended", g.liveHosted())
	}
}

// Done or drop again while attn ends the agent's Claude: keep is refused;
// otherwise it is archived as asked with nothing marked again.
func TestArchivingAClaudeAttnEnds(t *testing.T) {
	f, _ := hostingFixture(t)
	id := AgentID("local", "pid:42:1")
	f.act("pid:42:1", model.ActionDone, model.ActionRequest{}, t0.Add(time.Second))
	f.Apply(snapshot(withHint(hosted(run("pid:42:1", model.ActivityRunning, ""), "r-000000000001"), t0.Add(2*time.Second))), t0.Add(2*time.Second))

	for _, action := range []string{model.ActionDone, model.ActionDrop} {
		_, err := f.Act(id, action, model.ActionRequest{Process: model.ProcessKeep}, nextKey(), t0.Add(3*time.Second))
		var refusal *Refusal
		if !errors.As(err, &refusal) || !errors.Is(err, ErrEnding) || refusal.Reason != fmt.Sprintf(whyCantKeep, "Claude") {
			t.Errorf("%s, keep, of one attn ends: %v, want ErrEnding", action, err)
		}
	}
	if a := f.agent("pid:42:1"); a.State != model.StateDone || len(f.rec.eventsOf(id, store.EventIntent)) != 1 {
		t.Errorf("keep refused, yet %s, %d intent events", a.State, len(f.rec.eventsOf(id, store.EventIntent)))
	}

	for i, tt := range []struct {
		action string
		p      model.ProcessChoice
		state  model.State
	}{{model.ActionDrop, "", model.StateDropped}, {model.ActionDone, model.ProcessEnd, model.StateDone}} {
		res, err := f.Act(id, tt.action, model.ActionRequest{Process: tt.p}, nextKey(), t0.Add(time.Duration(4+i)*time.Second))
		if err != nil || res.Agent.State != tt.state || res.Change == 0 || res.Ending != "r-000000000001" || res.Agent.Busy != "" {
			t.Fatalf("%s %q of one attn ends: %+v, %v; want it %s, ending", tt.action, tt.p, res, err, tt.state)
		}
		events := f.rec.eventsOf(id, store.EventIntent)
		var p intentPayload
		if err := json.Unmarshal(events[len(events)-1].Payload, &p); err != nil {
			t.Fatal(err)
		}
		if p.Claude != "" {
			t.Errorf("%s %q: its event says %q of its Claude (%q)", tt.action, tt.p, p.Claude, intentWords(p))
		}
	}
	if live := f.liveHosted(); len(live) != 1 || !live[0].Ending || !f.Stopping("r-000000000001") {
		t.Errorf("attn.db's run %+v, want it one attn ends still", live)
	}
	if n := strings.Count(f.logs.String(), "ending the Claude of an agent you archived"); n != 1 {
		t.Errorf("the log says %d times that attn ends it, want once", n)
	}
}

// A Claude attn stopped that hasn't exited after exitWait, its session gone:
// the log says so once, with its process id, and resume says how to end it
// until it exits, which the log notes once; u then resumes it.
func TestEndedClaudeSlowToExit(t *testing.T) {
	f, _ := hostingFixture(t)
	id := AgentID("local", "pid:42:1")
	f.act("pid:42:1", model.ActionDone, model.ActionRequest{}, t0.Add(time.Second))
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, t0.Add(2*time.Second))
	stopped := t0.Add(3 * time.Second)
	resume := func(at time.Time) error {
		_, err := f.Act(id, model.ActionResume, model.ActionRequest{}, nextKey(), at)
		return err
	}
	const late = "the Claude attn ended as you archived its agent hasn't exited"
	for _, at := range []time.Time{stopped, stopped.Add(exitWait - time.Second)} {
		f.judgeThrough("local", node.Hosting{Server: server1}, stopped, at)
		if err := resume(at); err == nil || err.Error() != fmt.Sprintf(whyEnding, "Claude") || strings.Contains(f.logs.String(), late) {
			t.Errorf("%s after the stop: resume %v; want %q, nothing logged", at.Sub(stopped), err, fmt.Sprintf(whyEnding, "Claude"))
		}
	}
	for _, at := range []time.Time{stopped.Add(exitWait), stopped.Add(2 * exitWait)} {
		f.judgeThrough("local", node.Hosting{Server: server1}, at.Add(-time.Second), at)
		f.lookAtUnexited(false, nil)
		if err := resume(at); err == nil || err.Error() != "attn ended its Claude as you archived it, but it hasn't exited; to end it, run this in a terminal: kill -9 42" {
			t.Errorf("%s after the stop: resume %v; want it saying how to end it", at.Sub(stopped), err)
		}
	}
	if logs := f.logs.String(); strings.Count(logs, late) != 1 || !strings.Contains(logs, `"run":"r-000000000001","pid":42`) {
		t.Errorf("the log, want it saying once that its Claude hasn't exited, with its pid:\n%s", logs)
	}

	f.Apply(snapshot(), stopped.Add(3*exitWait))
	f.JudgeHosting(node.Hosting{Server: server1}, stopped.Add(3*exitWait))
	if n := strings.Count(f.logs.String(), "the Claude attn ended that hadn't exited has"); n != 1 || f.Stopping("r-000000000001") {
		t.Errorf("once it exited: logged %d times, stopping %v", n, f.Stopping("r-000000000001"))
	}
	if _, ok, err := f.BeginResume(id, nextKey(), stopped.Add(3*exitWait)); !ok || err != nil {
		t.Errorf("u once it exited: %v, %v; want it resumed", ok, err)
	}
}

// A Claude attn ended is a process: with its activity unknown it is waited for
// until it exits, however long that takes.
func TestEndedClaudeSlowToExitUnseen(t *testing.T) {
	f, r := hostingFixture(t)
	f.act("pid:42:1", model.ActionDone, model.ActionRequest{}, t0.Add(time.Second))
	r.Activity, r.Because = model.ActivityUnknown, ""
	for i := range 5 {
		at := t0.Add(2*time.Second + time.Duration(i)*exitWait)
		f.Apply(snapshot(r), at)
		f.judgeThrough("local", node.Hosting{Server: server1}, at, at.Add(exitWait))
		if len(f.liveHosted()) != 1 || !f.Stopping("r-000000000001") {
			t.Fatalf("%s on: live %+v, want its run as it was", time.Duration(i)*exitWait, f.liveHosted())
		}
	}
	if logs := f.logs.String(); strings.Count(logs, "the Claude attn ended as you archived its agent hasn't exited") != 1 || strings.Contains(logs, "can't tell whether the turn") {
		t.Errorf("the log:\n%s", logs)
	}
}

// A Claude attn ended that has exited has ended, though attn's tmux, which
// runs, doesn't answer.
func TestEndedClaudeGoneWhileTmuxDoesntAnswer(t *testing.T) {
	f, _ := hostingFixture(t)
	f.running = map[string]bool{server1: true}
	f.act("pid:42:1", model.ActionDone, model.ActionRequest{}, t0.Add(time.Second))
	f.Apply(snapshot(), t0.Add(2*time.Second))
	f.JudgeHosting(node.Hosting{}, t0.Add(2*time.Second))
	if live := f.liveHosted(); len(live) != 0 || f.Stopping("r-000000000001") {
		t.Errorf("live %+v, want its run ended", live)
	}
}

// Done or drop on an already archived agent whose Claude was left running ends
// it as asked (drop at its prompt, done told to end it), changing nothing else;
// a retry under the same key gets the first answer.
func TestArchivedClaudeEndsLater(t *testing.T) {
	f, _ := hostingFixture(t)
	f.act("pid:42:1", model.ActionDone, model.ActionRequest{Process: model.ProcessKeep}, t0.Add(time.Second))
	if f.Stopping("r-000000000001") {
		t.Fatal("done, keep: attn ends it")
	}
	key := nextKey()
	res, err := f.Act(AgentID("local", "pid:42:1"), model.ActionDone, model.ActionRequest{Process: model.ProcessEnd}, key, t0.Add(2*time.Second))
	if err != nil || res.Change != 0 || res.Ending != "r-000000000001" || !f.Stopping("r-000000000001") {
		t.Errorf("done, end, of one done already: %+v, %v; want nothing changed but its Claude ending", res, err)
	}
	again, err := f.Act(AgentID("local", "pid:42:1"), model.ActionDone, model.ActionRequest{Process: model.ProcessEnd}, key, t0.Add(3*time.Second))
	if err != nil || again.Ending != res.Ending || again.Change != res.Change {
		t.Errorf("the retry: %+v, %v; want the first answer", again, err)
	}

	g, _ := hostingFixture(t)
	g.act("pid:42:1", model.ActionDone, model.ActionRequest{Process: model.ProcessKeep}, t0.Add(time.Second))
	if res := g.act("pid:42:1", model.ActionDrop, model.ActionRequest{}, t0.Add(2*time.Second)); res.Ending != "r-000000000001" || res.Agent.State != model.StateDropped {
		t.Errorf("drop of one done, its Claude at its prompt: %+v", res)
	}
}
