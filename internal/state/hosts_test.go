package state

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// boxRun returns a run of the box as the fleet shows it, its key named for
// the host.
func boxRun(key string, a model.Activity, b model.Because) node.Run {
	r := run(node.OnHost("box", key), a, b)
	r.Host = "box"
	return r
}

// onBox returns a snapshot of runs with the box answering as box says; its
// node's handshake lists only Claude unless box lists others.
func onBox(box node.Host, runs ...node.Run) node.Snapshot {
	box.Name = "box"
	if box.Answering && box.Harnesses == nil {
		box.Harnesses = []string{"claude"}
	}
	s := snapshot(runs...)
	s.Hosts = []node.Host{box}
	return s
}

var answering = node.Host{Answering: true}

// notAnsweringSince returns the box not answering since at.
func notAnsweringSince(at time.Time) node.Host {
	return node.Host{Since: at, Why: "docker exited (exit status 1): no such container"}
}

// boxed returns the id of the agent whose first run was the box's key.
func boxed(key string) string { return AgentID("box", node.OnHost("box", key)) }

// agentByID returns agent id as /v1/agents shows it.
func (f *fixture) agentByID(id string) (model.Agent, bool) {
	i := slices.IndexFunc(f.Agents().Agents, func(a model.Agent) bool { return a.ID == id })
	if i < 0 {
		return model.Agent{}, false
	}
	return f.Agents().Agents[i], true
}

// A host's run is that host's agent: its id is made from the host and key,
// and its host is the run's.
func TestAHostsAgent(t *testing.T) {
	f := newFixture(t)
	f.Apply(onBox(answering, run("pid:1:1", model.ActivityRunning, ""), boxRun("pid:7:7", model.ActivityRunning, "")), t0)
	a, ok := f.agentByID(boxed("pid:7:7"))
	if !ok || a.Host != "box" || a.Activity != model.ActivityRunning || !a.Remote() {
		t.Errorf("the box's agent: %+v (found %v)", a, ok)
	}
	if mine := f.agent("pid:1:1"); mine.Host != "local" || mine.Remote() {
		t.Errorf("the local agent: %+v", mine)
	}
	if host, err := f.HostOf(boxed("pid:7:7")); err != nil || host != "box" {
		t.Errorf("HostOf = %q, %v", host, err)
	}
}

// A host that doesn't answer ends nothing and writes nothing: its agent stays
// unknown, saying so, with its run open and since kept. Once the host answers,
// the agent is back as it was, and a run gone meanwhile ends then.
func TestAHostNotAnswering(t *testing.T) {
	f := newFixture(t)
	turnDone := withHint(boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone), t0.Add(-time.Minute))
	f.Apply(onBox(answering, turnDone), t0)
	id := boxed("pid:7:7")
	before, _ := f.agentByID(id)
	events := len(f.rec.eventsOf(id))

	dropped := t0.Add(time.Minute)
	f.Apply(onBox(notAnsweringSince(dropped)), t0.Add(2*time.Minute))
	a, ok := f.agentByID(id)
	wantDetail := "unknown: box offline since " + dropped.Local().Format(time.TimeOnly) + " (docker exited (exit status 1): no such container)"
	if !ok || a.State != model.StateUnknown || a.Detail != wantDetail || !a.Since.Equal(before.Since) || a.PID != before.PID {
		t.Errorf("while the box doesn't answer: %+v (found %v), want unknown, %q, since %v", a, ok, wantDetail, before.Since)
	}
	if got := len(f.rec.eventsOf(id)); got != events {
		t.Errorf("%d events written while the box didn't answer: %+v", got-events, f.rec.eventsOf(id)[events:])
	}
	if st := f.Status(t0.Add(2 * time.Minute)); st.Trust.Level != model.TrustDegraded || !strings.Contains(st.Trust.Summary, "1 of 1 agents unknown: box offline since") {
		t.Errorf("trust %+v", st.Trust)
	}

	f.Apply(onBox(answering, turnDone), t0.Add(3*time.Minute))
	if a, _ := f.agentByID(id); a.State != model.StateNeedsYou || a.Because != model.BecauseTurnDone || !a.Since.Equal(before.Since) {
		t.Errorf("once it answers again: %+v, want as it was, since %v", a, before.Since)
	}
	if got := len(f.rec.eventsOf(id)); got != events {
		t.Errorf("%d events written as it came back as it was", got-events)
	}

	f.Apply(onBox(answering), t0.Add(4*time.Minute))
	if ended := f.rec.eventsOf(id, store.EventRunEnded); len(ended) != 1 {
		t.Errorf("a run gone while the box answers: %d run ended events", len(ended))
	}
}

// A host whose node answers before it has looked (just started, no runs yet)
// ends nothing either: its agents stay unknown, saying so, and are back as
// they were once it has looked.
func TestAHostThatHasntLooked(t *testing.T) {
	f := newFixture(t)
	turnDone := withHint(boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone), t0.Add(-time.Minute))
	f.Apply(onBox(answering, turnDone), t0)
	id := boxed("pid:7:7")
	before, _ := f.agentByID(id)
	events := len(f.rec.eventsOf(id))
	f.Apply(onBox(node.Host{Answering: true, Stale: true}), t0.Add(time.Minute))
	if a, ok := f.agentByID(id); !ok || a.State != model.StateUnknown || a.Detail != "unknown: box's node hasn't looked at its sessions lately" {
		t.Errorf("before the box's node has looked: %+v (found %v)", a, ok)
	}
	f.Apply(onBox(answering, turnDone), t0.Add(2*time.Minute))
	if a, _ := f.agentByID(id); a.State != model.StateNeedsYou || !a.Since.Equal(before.Since) {
		t.Errorf("once it has looked: %+v, want as it was, since %v", a, before.Since)
	}
	if got := len(f.rec.eventsOf(id)); got != events {
		t.Errorf("%d events written", got-events)
	}
}

// A host whose node can't read one harness holds that harness's agents alone:
// they are unknown, none ended, and back as they were once it can; the
// others' go on meanwhile.
func TestAHostsHarnessStale(t *testing.T) {
	f := newFixture(t)
	box := node.Host{Answering: true, Harnesses: []string{"claude", pi}}
	its, other := ofPi(boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone)), boxRun("pid:8:8", model.ActivityRunning, "")
	f.Apply(onBox(box, its, other), t0)
	id, beside := boxed("pid:7:7"), boxed("pid:8:8")
	before, _ := f.agentByID(id)
	events := len(f.rec.eventsOf(id))

	stale := box
	stale.StaleIn = []string{pi}
	f.Apply(onBox(stale), t0.Add(time.Minute))
	if a, ok := f.agentByID(id); !ok || a.State != model.StateUnknown {
		t.Errorf("while the box can't read its harness: %+v (found %v)", a, ok)
	}
	if got := len(f.rec.eventsOf(id)); got != events {
		t.Errorf("%d events written meanwhile", got-events)
	}
	if ended := f.rec.eventsOf(beside, store.EventRunEnded); len(ended) != 1 {
		t.Errorf("the other harness's run gone meanwhile: %d run ended events, want 1", len(ended))
	}
	f.Apply(onBox(box, its), t0.Add(2*time.Minute))
	if a, _ := f.agentByID(id); a.State != model.StateNeedsYou || !a.Since.Equal(before.Since) {
		t.Errorf("once it can: %+v, want as it was, since %v", a, before.Since)
	}
	if got := len(f.rec.eventsOf(id)); got != events {
		t.Errorf("%d events written in all", got-events)
	}
}

// Turning a harness off on this Mac, and on again, each with a daemon's restart, holds
// a host's agents of it, one that attn hosts too: unknown meanwhile, never ended, lost
// or resumed, though that host's tmux lists it all along, and then what they were.
func TestAHostsHarnessTurnedOffAndOnAgain(t *testing.T) {
	claudeInfo := node.HarnessInfo{ID: "claude", Name: "Claude Code", Capabilities: []string{"hooks", "transcripts", "restart", "move", "reply"}}
	with := []node.HarnessInfo{claudeInfo, {ID: model.HarnessAntigravity, Name: "Antigravity", Capabilities: []string{"hooks", "transcripts", "arguments", "versions"}}}
	const conversation, runID = "00000000-0000-4000-8000-0000000000a8", "box/r-000000000007"
	its := withHint(agyRun(runID, 7, conversation, model.ActivityNeedsYou, model.BecauseTurnDone), t0.Add(-time.Minute))
	its.Key, its.Host = node.OnHost("box", its.Key), "box"

	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true, harnesses: with}
	f.restart()
	on := node.Host{Answering: true, Harnesses: []string{"claude", model.HarnessAntigravity}}
	id := AgentID("box", its.Key)
	// polled takes in what the box shows, as the daemon's loop does, for ten minutes.
	polled := func(from time.Time, box node.Host, runs ...node.Run) {
		t.Helper()
		for at := from; at.Before(from.Add(10 * time.Minute)); at = at.Add(15 * time.Second) {
			f.Apply(onBox(box, runs...), at)
			if j := f.JudgeOn("box", node.Hosting{Server: sleptServer, Runs: []string{runID}}, at); len(j.Resumes) != 0 {
				t.Fatalf("resumed: %+v", j.Resumes)
			}
		}
	}
	polled(t0, on, its)
	before, ok := f.agentByID(id)
	if !ok || before.State != model.StateNeedsYou {
		t.Fatalf("on: %+v (found %v)", before, ok)
	}
	events := len(f.rec.eventsOf(id))

	f.harnesses = with[:1]
	f.restart()
	polled(t0.Add(time.Hour), node.Host{Answering: true, Harnesses: []string{"claude"}})
	if a, ok := f.agentByID(id); !ok || a.State != model.StateUnknown {
		t.Errorf("off: %+v (found %v), want it unknown", a, ok)
	}

	f.harnesses = with
	f.restart()
	unread := on
	unread.StaleIn = []string{model.HarnessAntigravity} // the node hasn't looked at it yet
	polled(t0.Add(2*time.Hour), unread)
	if a, ok := f.agentByID(id); !ok || a.State != model.StateUnknown {
		t.Errorf("on again, before the box's node has looked: %+v (found %v)", a, ok)
	}
	if res, started, err := f.BeginResume(id, nextKey(), t0.Add(2*time.Hour+10*time.Minute)); started || err != nil {
		t.Errorf("u meanwhile: %+v, %v, %v; want nothing started", res, started, err)
	}
	polled(t0.Add(3*time.Hour), on, its)
	if a, _ := f.agentByID(id); a.State != before.State || !a.Since.Equal(before.Since) || a.RunID != before.RunID {
		t.Errorf("on again: %+v\nwant it as it was: %+v", a, before)
	}
	if got := f.rec.eventsOf(id); len(got) != events {
		t.Errorf("events written since: %+v", got[events:])
	}
}

// A Claude you start in the terminal of an agy that attn hosts is no run of attn's, also
// where its node says so, which can't tell while Antigravity is off: it is an agent of
// its own, which done, Enter and u leave attn's tmux out of. The agy is unknown until its
// harness is on again, and then what it was, whether or not that Claude still runs.
func TestAClaudeInTheTerminalOfAHostedAgy(t *testing.T) {
	const conversation, itsOwn = "00000000-0000-4000-8000-0000000000a8", "00000000-0000-4000-8000-0000000000a9"
	claudeInfo := node.HarnessInfo{ID: "claude", Name: "Claude Code", Capabilities: []string{"hooks", "transcripts", "restart", "move", "reply"}}
	with := []node.HarnessInfo{claudeInfo, {ID: model.HarnessAntigravity, Name: "Antigravity", Capabilities: []string{"hooks", "transcripts", "arguments", "versions"}}}
	for _, tt := range []struct {
		host, runID string
		on          func(key string) string
	}{
		{"local", "r-000000000007", func(key string) string { return key }},
		{"box", "box/r-000000000007", func(key string) string { return node.OnHost("box", key) }},
	} {
		t.Run(tt.host, func(t *testing.T) {
			remote := tt.host != "local"
			place := func(r node.Run) node.Run {
				if r.Key = tt.on(r.Key); remote {
					r.Host = tt.host
				}
				return r
			}
			agy := place(withHint(agyRun(tt.runID, 7, conversation, model.ActivityNeedsYou, model.BecauseTurnDone), t0.Add(-time.Minute)))
			within := withSession(run("pid:52:1", model.ActivityNeedsYou, model.BecauseTurnDone), itsOwn)
			within.PID, within.Terminal, within.RunID, within.Attached, within.AttachedIn = 52, model.TerminalTmux, tt.runID, true, model.PlaceTab
			job := withSession(run("bg:0a1b2c3d", model.ActivityRunning, ""), "00000000-0000-4000-8000-0000000000aa")
			job.PID, job.Kind = 7000, model.KindBackground
			job.Pane = node.Pane{Key: tt.on("pid:53:1"), PID: 53, RunID: tt.runID, Attached: true, AttachedIn: model.PlaceTab}
			within, job = place(within), place(job)
			id, claudes, jobs := AgentID(tt.host, agy.Key), AgentID(tt.host, within.Key), AgentID(tt.host, job.Key)

			f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true, harnesses: with}
			f.restart()
			at := t0
			// polled takes in what the node shows, its Antigravity looked at, not looked at
			// yet or off, for a minute, as the daemon does.
			polled := func(antigravity string, runs ...node.Run) {
				t.Helper()
				for range 4 {
					at = at.Add(15 * time.Second)
					snap := snapshot(runs...)
					if antigravity == "on" {
						snap.Health = agyObserved
					}
					if remote {
						box := node.Host{Name: tt.host, Answering: true, Harnesses: []string{"claude", model.HarnessAntigravity}}
						switch antigravity {
						case "off":
							box.Harnesses = box.Harnesses[:1]
						case "not looked at":
							box.StaleIn = []string{model.HarnessAntigravity}
						}
						snap.Hosts = []node.Host{box}
					}
					f.Apply(snap, at)
					if j := f.JudgeOn(tt.host, node.Hosting{Server: sleptServer, Runs: []string{tt.runID}}, at); len(j.Resumes)+len(j.Stop) != 0 {
						t.Fatalf("Antigravity %s: judged %+v, want attn's tmux left alone", antigravity, j)
					}
				}
			}
			own := func(when string) {
				t.Helper()
				for _, its := range []string{claudes, jobs} {
					a, ok := f.agentByID(its)
					if !ok || a.Harness != "claude" || a.Hosted() || a.RunID != "" || a.Attached || a.AttachedIn != "" || a.ShownBy != nil || a.Busy != "" {
						t.Errorf("%s: %+v (found %v); want a Claude attn doesn't host", when, a, ok)
					}
				}
				if h := f.hosted[tt.runID]; h.AgentID != id || h.Harness != model.HarnessAntigravity {
					t.Errorf("%s: run %s is recorded as %+v, want the agy's", when, tt.runID, h)
				}
			}
			polled("on", agy)
			before, ok := f.agentByID(id)
			if !ok || before.RunID != tt.runID || before.State != model.StateNeedsYou {
				t.Fatalf("on: %+v (found %v)", before, ok)
			}
			events := len(f.rec.eventsOf(id))

			f.harnesses = with[:1]
			f.restart()
			polled("off", within, job)
			own("off")
			if a, ok := f.agentByID(id); !ok || a.State != model.StateUnknown {
				t.Errorf("off: the agy is %+v (found %v), want it unknown", a, ok)
			}

			f.harnesses = with
			f.restart()
			if remote {
				polled("not looked at", within, job)
				own("not looked at")
				if a, ok := f.agentByID(id); !ok || a.State != model.StateUnknown {
					t.Errorf("not looked at: the agy is %+v (found %v), want it unknown", a, ok)
				}
			}
			polled("on", agy, within, job)
			own("on again")
			if a, _ := f.agentByID(id); a.State != before.State || !a.Since.Equal(before.Since) || a.RunID != before.RunID {
				t.Errorf("on again: the agy is %+v\nwant it as it was: %+v", a, before)
			}

			if _, started, err := f.BeginResume(claudes, nextKey(), at); started || err != nil {
				t.Errorf("u as it runs: %v, %v; want nothing started", started, err)
			}
			if _, err := f.Act(claudes, model.ActionDone, model.ActionRequest{Process: model.ProcessEnd}, nextKey(), at); !errors.Is(err, ErrCantEnd) {
				t.Errorf("done with its process ended: %v, want it refused", err)
			}
			if _, err := f.Act(claudes, model.ActionDone, model.ActionRequest{}, nextKey(), at); err != nil {
				t.Error(err)
			}
			polled("on", agy, within, job)
			polled("on", agy, job)
			res, started, err := f.BeginResume(claudes, nextKey(), at)
			if err != nil || !started || res.Op.Run == tt.runID || res.Harness != "claude" {
				t.Errorf("u once it ended: %+v, %v, %v; want a run of its own", res, started, err)
			}
			if a, _ := f.agentByID(id); a.State != before.State || a.RunID != before.RunID || f.Stopping(tt.runID) {
				t.Errorf("the agy after: %+v, being stopped %v", a, f.Stopping(tt.runID))
			}
			if got := f.rec.eventsOf(id); len(got) != events {
				t.Errorf("events written of the agy since: %+v", got[events:])
			}
		})
	}
}

// A run in attn's tmux that attn has no record of is the agent's its node says, and is
// recorded as that.
func TestAHostedRunOfNoRecord(t *testing.T) {
	const runID = "box/r-000000000007"
	f := newFixture(t)
	r := boxRun("pid:7:7", model.ActivityRunning, "")
	r.RunID, r.Attached, r.AttachedIn = runID, true, model.PlaceTab
	for i := range 2 {
		f.Apply(onBox(answering, r), t0.Add(time.Duration(i)*time.Minute))
		if a, ok := f.agentByID(boxed("pid:7:7")); !ok || a.RunID != runID || !a.Attached || a.AttachedIn != model.PlaceTab {
			t.Errorf("%+v (found %v), want it hosted as %s", a, ok, runID)
		}
	}
	if h := f.hosted[runID]; h.AgentID != boxed("pid:7:7") || h.Harness != "claude" {
		t.Errorf("recorded as %+v", h)
	}
}

// As the daemon starts, a host's agents are held that way until it first
// answers; those of a host config.yaml no longer names end as unseen runs.
func TestAHostAsTheDaemonStarts(t *testing.T) {
	f := newFixture(t)
	f.Apply(onBox(answering, boxRun("pid:7:7", model.ActivityRunning, "")), t0)
	id := boxed("pid:7:7")
	events := len(f.rec.eventsOf(id))
	f.restart()
	f.Apply(onBox(notAnsweringSince(t0.Add(time.Minute))), t0.Add(time.Minute))
	if a, ok := f.agentByID(id); !ok || a.State != model.StateUnknown || !strings.HasPrefix(a.Detail, "unknown: box offline since") {
		t.Errorf("before the box first answers: %+v (found %v)", a, ok)
	}
	if got := len(f.rec.eventsOf(id)); got != events {
		t.Errorf("%d events written before the box first answered", got-events)
	}
	f.restart()
	f.Apply(snapshot(), t0.Add(2*time.Minute))
	if ended := f.rec.eventsOf(id, store.EventRunEnded); len(ended) != 1 {
		t.Errorf("a host no longer in config.yaml: %d run ended events", len(ended))
	}
}

// A host whose view is stale shows its runs as its node says, unknown since
// the gap began, with no event written, as a stale local poll does; once its
// view is fresh, its agents are judged against the last view that saw them.
func TestAStaleHost(t *testing.T) {
	f := newFixture(t)
	running := boxRun("pid:7:7", model.ActivityRunning, "")
	f.Apply(onBox(answering, running), t0)
	id := boxed("pid:7:7")
	before, _ := f.agentByID(id)
	events := len(f.rec.eventsOf(id))
	unknown := withDetail(boxRun("pid:7:7", model.ActivityUnknown, ""), "unknown: no poll result since 12:00:00")
	f.Apply(onBox(node.Host{Answering: true, Stale: true}, unknown), t0.Add(time.Minute))
	if a, _ := f.agentByID(id); a.State != model.StateUnknown || !a.Since.Equal(t0.Add(time.Minute)) {
		t.Errorf("a stale host's agent: %+v, want unknown since the interlude began", a)
	}
	f.Apply(onBox(answering, running), t0.Add(2*time.Minute))
	if a, _ := f.agentByID(id); a.State != model.StateRunning || !a.Since.Equal(before.Since) {
		t.Errorf("once its view is fresh: %+v, want running since %v", a, before.Since)
	}
	if got := len(f.rec.eventsOf(id)); got != events {
		t.Errorf("%d events written while the host's view was stale", got-events)
	}
}

// A conversation resumed on another host is that host's agent, never this
// Mac's.
func TestAConversationOnAnotherHost(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("pid:1:1", model.ActivityRunning, "")), t0)
	f.Apply(snapshot(), t0.Add(time.Minute))
	resumed := withSession(boxRun("pid:7:7", model.ActivityRunning, ""), "session-pid:1:1")
	f.Apply(onBox(answering, resumed), t0.Add(2*time.Minute))
	if a, ok := f.agentByID(boxed("pid:7:7")); !ok || a.Host != "box" {
		t.Errorf("the box's run of a conversation of this machine's: %+v (found %v)", a, ok)
	}
}

// Resuming an agent whose process ended, by an action that needs it, is refused with
// where to pick it up: of one on another host that names the host, once, and never says
// that it is here.
func TestEndedRefusalNamesTheHost(t *testing.T) {
	const cd, there = "cd /Users/test/projects/pid:7:7", "cd /Users/test/projects/box/pid:7:7"
	for _, tt := range []struct{ host, session, want string }{
		{"local", "s-1", "its process has ended, and attn can't start Claude here; to pick it up, run this in a terminal: " + cd + " && claude --resume s-1"},
		{"box", "s-1", "its process has ended, and attn can't start Claude on box; to pick it up, run this in a terminal there: " + there + " && claude --resume s-1"},
		{"local", "", "its process has ended, and it has no session attn can resume; to go to its folder, run this in a terminal: " + cd},
		{"box", "", "its process has ended, and it has no session attn can resume; to go to its folder, run this in a terminal on box: " + there},
	} {
		f := newFixture(t)
		id, r := AgentID("local", "pid:7:7"), run("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone)
		if tt.host == "box" {
			id, r = boxed("pid:7:7"), boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone)
		}
		f.Apply(onBox(answering, withSession(r, tt.session)), t0)
		f.Apply(onBox(answering), t0.Add(time.Minute))
		_, err := f.Act(id, model.ActionResume, model.ActionRequest{}, nextKey(), t0.Add(2*time.Minute))
		if !errors.Is(err, ErrEnded) || err.Error() != tt.want {
			t.Errorf("on %s, session %q: %v\nwant %s", tt.host, tt.session, err, tt.want)
		}
	}
}

// A move into attn's tmux and a restart onto a new version are refused for
// an agent on another host, saying where it runs.
func TestRestartAndMoveRefusedOnAHost(t *testing.T) {
	f := newFixture(t)
	f.hosts = true
	f.restart()
	r := boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone)
	r.Args, r.ArgsRead, r.RunID, r.Version = []string{}, true, "box/r-000000000007", "2.1.300"
	f.Apply(onBox(answering, r), t0)
	id := boxed("pid:7:7")
	if _, _, err := f.BeginMove(id, nextKey(), t0.Add(time.Second)); !errors.Is(err, ErrCantMove) ||
		err.Error() != "it runs on box: moving an agent into attn's tmux on another host comes later" {
		t.Errorf("a move of the box's agent: %v", err)
	}
	if _, _, err := f.BeginRestart(id, model.RestartRequest{NoSave: true}, nextKey(), t0.Add(time.Second)); !errors.Is(err, ErrCantRestart) ||
		err.Error() != "it runs on box: restarting an agent onto a new version on another host comes later" {
		t.Errorf("a restart of the box's agent: %v", err)
	}
}

// The same of a Codex there on an older one than this Mac's, and no harness's
// restart of all takes it.
func TestRestartAndMoveOfAHostsCodexRefused(t *testing.T) {
	f := codexFixture(t)
	r := hosted(withSession(boxRun("pid:9:9", model.ActivityNeedsYou, model.BecauseTurnDone), codexThread), "box/r-000000000009")
	r.Harness, r.Host, r.Version = model.HarnessCodex, "box", "0.180.0"
	box := answering
	box.Harnesses, box.Hooked = []string{"claude", model.HarnessCodex}, []string{model.HarnessCodex}
	snap := onBox(box, r)
	snap.Health = newerCodex(model.Hooks{Installed: true})
	f.Apply(snap, t0)
	id := boxed("pid:9:9")
	for _, req := range []model.RestartRequest{{}, {NoSave: true}} {
		if _, _, err := f.BeginRestart(id, req, nextKey(), t0.Add(time.Second)); !errors.Is(err, ErrCantRestart) ||
			err.Error() != "it runs on box: restarting an agent onto a new version on another host comes later" {
			t.Errorf("a restart, %+v: %v", req, err)
		}
		if ops, err := f.RestartAll(req, nextKey(), t0.Add(time.Second)); !errors.Is(err, ErrCantRestart) || len(ops) != 0 {
			t.Errorf("a restart of all, %+v: %+v, %v", req, ops, err)
		}
	}
	if _, _, err := f.BeginMove(id, nextKey(), t0.Add(time.Second)); !errors.Is(err, ErrCantMove) ||
		err.Error() != "it runs on box: moving an agent into attn's tmux on another host comes later" {
		t.Errorf("a move: %v", err)
	}
}

// Resume brings an agent on another host back on that host, under a run
// id naming it, while the host answers and runs its harness; while it
// doesn't, resume is refused, saying how to pick it up there.
func TestResumeOnItsHost(t *testing.T) {
	f := newFixture(t)
	f.hosts = true
	f.restart()
	r := withSession(boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone), "session-box")
	f.Apply(onBox(answering, r), t0)
	id := boxed("pid:7:7")
	if _, err := f.Act(id, model.ActionPark, model.ActionRequest{}, nextKey(), t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	f.Apply(onBox(notAnsweringSince(t0.Add(30*time.Second))), t0.Add(time.Minute))
	f.Apply(onBox(answering), t0.Add(time.Minute))
	a, _ := f.agentByID(id)
	if a.Activity != model.ActivityEnded || !slices.Contains(a.Actions, model.ActionResume) {
		t.Errorf("the box's agent, its run ended: %+v", a)
	}
	f.Apply(onBox(notAnsweringSince(t0.Add(90*time.Second))), t0.Add(2*time.Minute))
	_, _, err := f.BeginResume(id, nextKey(), t0.Add(2*time.Minute))
	if !errors.Is(err, ErrEnded) || !strings.HasPrefix(err.Error(), "it ran on box, which isn't answering now; to pick it up, run this in a terminal on box: cd ") {
		t.Errorf("a resume while the box isn't answering: %v", err)
	}
	f.Apply(onBox(answering), t0.Add(3*time.Minute))
	res, ok, err := f.BeginResume(id, nextKey(), t0.Add(3*time.Minute))
	if err != nil || !ok || res.Host != "box" || !strings.HasPrefix(res.Op.Run, "box/r-") || res.Session != "session-box" {
		t.Errorf("a resume of the box's agent: %+v, %v, %v", res, ok, err)
	}
}

// A resume a daemon left starting on a host waits for that host: none is
// handed out while it doesn't answer, and the observation that shows it
// answering has the runs judged, which hands it out, once, on that host.
func TestALeftResumeWaitsForItsHost(t *testing.T) {
	f := newFixture(t)
	f.hosts = true
	f.restart()
	r := withSession(boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone), "session-box")
	f.Apply(onBox(answering, r), t0)
	id := boxed("pid:7:7")
	if _, err := f.Act(id, model.ActionPark, model.ActionRequest{}, nextKey(), t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	f.Apply(onBox(answering), t0.Add(time.Minute))
	res, ok, err := f.BeginResume(id, nextKey(), t0.Add(2*time.Minute))
	if err != nil || !ok {
		t.Fatalf("u: %v, %v", ok, err)
	}

	f.restart()
	f.Apply(onBox(notAnsweringSince(t0.Add(2*time.Minute))), t0.Add(3*time.Minute))
	if open := f.OpenResumes(t0.Add(3 * time.Minute)); len(open) != 0 {
		t.Errorf("open %+v while box isn't answering, want none", open)
	}
	if op, err := f.Operation(res.Op.ID); err != nil || op.State != model.OperationStarting {
		t.Errorf("while box isn't answering: %+v, %v; want it starting still", op, err)
	}
	drain(f.Hosting())
	f.Apply(onBox(notAnsweringSince(t0.Add(2*time.Minute))), t0.Add(4*time.Minute))
	if judged(f.Hosting()) {
		t.Error("judged while box still isn't answering")
	}
	f.Apply(onBox(answering), t0.Add(5*time.Minute))
	if !judged(f.Hosting()) {
		t.Error("not judged as box answers")
	}
	open := f.OpenResumes(t0.Add(5 * time.Minute))
	if len(open) != 1 || open[0].Op.ID != res.Op.ID || open[0].Op.Run != res.Op.Run || open[0].Host != "box" || open[0].Session != "session-box" {
		t.Errorf("open %+v\nwant %+v", open, res)
	}
	if again := f.OpenResumes(t0.Add(5 * time.Minute)); len(again) != 0 {
		t.Errorf("open again %+v, want none: each is given once", again)
	}
	drain(f.Hosting())
	f.Apply(onBox(answering), t0.Add(6*time.Minute))
	if judged(f.Hosting()) {
		t.Error("judged again with nothing left waiting")
	}
}

// judged reports whether ch has a signal pending, taking it.
func judged(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// A job a host's session started belongs to that host's agent, with its own
// transcript.
func TestAHostsJob(t *testing.T) {
	f := newFixture(t)
	parent := boxRun("pid:7:7", model.ActivityRunning, "")
	job := boxRun("bg:j1", model.ActivityRunning, "")
	job.Kind, job.StartedBy = model.KindBackground, parent.Key
	f.Apply(onBox(answering, parent, job), t0)
	if q, ok := f.Job(boxed("pid:7:7"), "j1"); !ok || q.SessionID != "session-box/bg:j1" || q.Harness != "claude" {
		t.Errorf("Job = %+v, %v", q, ok)
	}
	w := f.SettleWork(boxed("pid:7:7"), model.Work{Items: []model.WorkItem{{ID: "j1", Kind: model.WorkJob, Status: model.WorkRunning}}}, true)
	if it := w.Items[0]; it.Agent != boxed("bg:j1") || it.Status != model.WorkRunning {
		t.Errorf("the job's item: %+v", it)
	}
}

// A host's runs are placed by the harnesses its own node lists: a harness only
// the host runs makes agents judged by the host's view, and an unlisted
// harness's run is skipped. This Mac's agents are still judged by this Mac's
// harness health.
func TestAHostsRunsByItsHarnesses(t *testing.T) {
	f := newFixture(t)
	box := node.Host{Answering: true, Harnesses: []string{"claude", pi}}
	theirs, mine := ofPi(boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone)), run("pid:1:1", model.ActivityRunning, "")
	f.Apply(onBox(box, mine, theirs), t0)
	id := boxed("pid:7:7")
	if a, ok := f.agentByID(id); !ok || a.Host != "box" || a.Harness != pi || a.State != model.StateNeedsYou {
		t.Errorf("the box's agent of pi: %+v (found %v)", a, ok)
	}
	if rec, err := f.rec.Agent(t.Context(), id); err != nil || rec.Harness != pi || rec.Host != "box" ||
		len(f.rec.eventsOf(id, store.EventAdopted)) != 1 {
		t.Errorf("attn.db: %+v, %v, events %+v; want pi on box, adopted", rec, err, f.rec.eventsOf(id))
	}
	if q, err := f.Transcript(id, ""); err != nil || q.Harness != pi {
		t.Errorf("its transcript: %+v, %v", q, err)
	}

	// Claude stale on this Mac: its agent is held, the box's goes on.
	stale := onBox(box, withDetail(run("pid:1:1", model.ActivityUnknown, ""), "unknown: no poll result since 12:00:00"))
	stale.Health = staleSnapshot().Health
	f.Apply(stale, t0.Add(time.Minute))
	if ended := f.rec.eventsOf(id, store.EventRunEnded); len(ended) != 1 {
		t.Errorf("the box's run gone while Claude is stale here: %d run ended events, want 1", len(ended))
	}
	if a := f.agent("pid:1:1"); a.State != model.StateUnknown || len(f.rec.eventsOf(AgentID("local", "pid:1:1"), store.EventRunEnded)) != 0 {
		t.Errorf("this machine's agent while Claude is stale here: %+v", a)
	}

	// A run of a harness the box doesn't list is skipped.
	unlisted := boxRun("pid:8:8", model.ActivityRunning, "")
	unlisted.Harness = "opencode"
	f.Apply(onBox(box, mine, unlisted), t0.Add(2*time.Minute))
	if _, ok := f.agentByID(boxed("pid:8:8")); ok {
		t.Error("a run of a harness the box doesn't list: shown; want it skipped")
	}
	if !strings.Contains(f.logs.String(), `"msg":"skipped a run of no harness the node runs","run":"box/pid:8:8","harness":"opencode"`) {
		t.Errorf("the skipped run isn't logged:\n%s", f.logs.String())
	}
}

// Each host's hosted runs are judged against its own listing alone: this
// Mac's listing never judges a host's run, nor the host's a run of this
// Mac's. A host's run lost with its server is recorded lost and isn't
// resumed by itself: its agent needs you, its card saying u resumes it
// there; a host's idle server is ended as this Mac's is.
func TestJudgedPerHost(t *testing.T) {
	f := newFixture(t)
	f.hosts = true
	f.restart()
	mac := hosted(withSession(run("pid:1:1", model.ActivityNeedsYou, model.BecauseTurnDone), "session-mac"), "r-000000000001")
	box := withSession(boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone), "session-box")
	box.RunID = "box/r-000000000007"
	f.Apply(onBox(answering, mac, box), t0)
	const macServer, boxServer = "10@1", "20@2"
	if j := f.JudgeHosting(node.Hosting{Server: macServer, Runs: []string{"r-000000000001"}}, t0.Add(time.Second)); len(j.Resumes) != 0 || j.Idle {
		t.Errorf("this machine's: %+v", j)
	}
	if j := f.JudgeOn("box", node.Hosting{Server: boxServer, Runs: []string{"box/r-000000000007"}}, t0.Add(time.Second)); len(j.Resumes) != 0 || j.Idle {
		t.Errorf("the box's: %+v", j)
	}
	// Both runs go, the box's server with its own.
	f.Apply(onBox(answering), t0.Add(time.Minute))
	f.running = map[string]bool{macServer: true}
	if j := f.JudgeHosting(node.Hosting{Server: macServer}, t0.Add(2*time.Minute)); len(j.Resumes) != 0 || !j.Idle {
		t.Errorf("this machine's, its run ended there: %+v", j)
	}
	if live := f.liveOn("box"); len(live) != 1 {
		t.Errorf("the box's run after this machine's judging: %+v", live)
	}
	j := f.JudgeOn("box", node.Hosting{}, t0.Add(3*time.Minute))
	if len(j.Resumes) != 0 || len(f.liveOn("box")) != 0 {
		t.Errorf("the box's, its server gone: %+v; live %+v", j, f.liveOn("box"))
	}
	a, _ := f.agentByID(boxed("pid:7:7"))
	if a.State != model.StateNeedsYou || a.Detail != "lost with attn's tmux on box: u resumes it there" || !slices.Contains(a.Actions, model.ActionResume) {
		t.Errorf("the box's agent: %s, %q, %v", a.State, a.Detail, a.Actions)
	}
	if j := f.JudgeOn("box", node.Hosting{Server: boxServer}, t0.Add(4*time.Minute)); !j.Idle {
		t.Errorf("the box's idle server: %+v", j)
	}
}

// A reply to an agent on a host needs attn's hooks there, as that host's
// node says, not this Mac's: refused, naming attn host add --hooks, while
// its Claude there runs none, and taken once it does, whatever this Mac's
// Claude runs.
func TestARepliesHooksAreItsHosts(t *testing.T) {
	r := hosted(withSession(boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone), "session-box"), "box/r-000000000007")
	r.Host, r.Terminal, r.TTY = "box", "", ""
	for _, c := range []struct {
		hooked []string
		says   string
	}{
		{nil, "attn's hooks aren't in Claude's settings on box, and they are how Claude says it took a reply: attn host add box --hooks puts them there"},
		{[]string{"claude"}, ""},
	} {
		f := newFixture(t)
		box := answering
		box.Hooked = c.hooked
		snap := onBox(box, r)
		snap.Health = withClaude(snap.Health, func(h *node.HarnessHealth) { h.Hooks.Installed = false })
		f.Apply(snap, t0)
		a, _ := f.agentByID(boxed("pid:7:7"))
		_, err := f.BeginReply(a.ID, model.ReplyRequest{Text: "yes", Turn: a.Turn}, "k-1", t0.Add(time.Second))
		switch {
		case c.says != "" && (!errors.Is(err, ErrCantReply) || err.Error() != c.says):
			t.Errorf("hooked %q: %v; want %q", c.hooked, err, c.says)
		case c.says == "" && err != nil:
			t.Errorf("hooked %q: %v", c.hooked, err)
		}
	}
}

// boxMachine returns the box, a host of provider exe, not answering, its
// machine in state since at.
func boxMachine(state model.MachineState, at time.Time) node.Host {
	return node.Host{Since: at, Provider: "exe", Machine: state, MachineSince: at}
}

// asksAndBusy are the box's two runs: one that asks you a question, one
// mid-turn.
func asksAndBusy() (asks, busy node.Run) {
	asks = withDetail(withHint(boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseQuestion), t0.Add(-time.Minute)), "question: which branch?")
	busy = withHint(boxRun("pid:8:8", model.ActivityRunning, ""), t0.Add(-2*time.Minute))
	return asks, busy
}

// newsOf returns each agent's newest event that is news to you, by id.
func (f *fixture) newsOf() map[string]int64 {
	f.mu.RLock()
	defer f.mu.RUnlock()
	news := map[string]int64{}
	for id, a := range f.agents {
		news[id] = a.rec.AttentionSeq
	}
	return news
}

// While a host's machine is asleep, its memory kept, nothing there can
// change: an agent that asked you a question still does, as it was last
// shown while the host answered (its why, detail and since), after a first
// moment offline with its machine running too; one that was mid-turn is
// unknown, frozen, never running. Both are marked with the machine.
// Nothing is recorded: no event, nothing unread, no news, an open proposal
// stays open, and the same snapshot again is no change. Once the host
// answers, each is back as it was, unmarked.
func TestAnAsleepHostsAgents(t *testing.T) {
	f := newFixture(t)
	asks, busy := asksAndBusy()
	f.Apply(onBox(answering, asks, busy), t0)
	waiting, working := boxed("pid:7:7"), boxed("pid:8:8")
	wasWaiting, _ := f.agentByID(waiting)
	wasWorking, _ := f.agentByID(working)
	p := f.propose(status(waiting, model.StatusChange{Action: model.ActionDone}), t0)
	events := len(f.rec.eventsOf(waiting)) + len(f.rec.eventsOf(working))
	news := f.newsOf()
	unchanged := func(when string) {
		t.Helper()
		if got := len(f.rec.eventsOf(waiting)) + len(f.rec.eventsOf(working)); got != events {
			t.Errorf("%s: %d events written", when, got-events)
		}
		if got := f.newsOf(); !maps.Equal(got, news) {
			t.Errorf("%s: news %v, was %v", when, got, news)
		}
		if got := f.stored(p.Proposal.ID); got.State != model.ProposalOpen {
			t.Errorf("%s: the proposal %s (%s)", when, got.State, got.Detail)
		}
	}

	f.Apply(onBox(boxMachine(model.MachineRunning, t0.Add(time.Minute))), t0.Add(time.Minute))
	if a, _ := f.agentByID(waiting); a.State != model.StateUnknown || !strings.HasPrefix(a.Detail, "unknown: box offline since ") || a.Machine != "" {
		t.Errorf("offline, its machine running: %s, %q, marked %q", a.State, a.Detail, a.Machine)
	}
	slept := t0.Add(90 * time.Second)
	f.Apply(onBox(boxMachine(model.MachineAsleep, slept)), t0.Add(2*time.Minute))
	a, _ := f.agentByID(waiting)
	if a.State != model.StateNeedsYou || a.Because != model.BecauseQuestion || a.Detail != wasWaiting.Detail || !a.Since.Equal(wasWaiting.Since) ||
		a.Unread != wasWaiting.Unread || a.Machine != model.MachineAsleep || !a.MachineSince.Equal(slept) {
		t.Errorf("the one asking, asleep: %s %s, %q, since %v, unread %v, marked %q %v; want as it was (%q, since %v), marked asleep %v",
			a.State, a.Because, a.Detail, a.Since, a.Unread, a.Machine, a.MachineSince, wasWaiting.Detail, wasWaiting.Since, slept)
	}
	frozen := "frozen mid-turn on box since " + clock(slept)
	if a, _ := f.agentByID(working); a.State != model.StateUnknown || a.Detail != frozen || !a.Since.Equal(wasWorking.Since) ||
		a.Machine != model.MachineAsleep {
		t.Errorf("the busy one, asleep: %s, %q, since %v, marked %q; want unknown, %q, since %v, marked asleep",
			a.State, a.Detail, a.Since, a.Machine, frozen, wasWorking.Since)
	}
	unchanged("asleep")
	if seq := f.Seq(); f.Apply(onBox(boxMachine(model.MachineAsleep, slept)), t0.Add(3*time.Minute)) || f.Seq() != seq {
		t.Error("the same sleep again was a change")
	}

	f.Apply(onBox(answering, asks, busy), t0.Add(4*time.Minute))
	for id, was := range map[string]model.Agent{waiting: wasWaiting, working: wasWorking} {
		if a, _ := f.agentByID(id); a.State != was.State || a.Detail != was.Detail || !a.Since.Equal(was.Since) || a.Machine != "" || !a.MachineSince.IsZero() {
			t.Errorf("%s once the box answers: %s, %q, since %v, marked %q; want as it was: %s, %q, since %v",
				id, a.State, a.Detail, a.Since, a.Machine, was.State, was.Detail, was.Since)
		}
	}
	unchanged("back")

	// Asleep again, then answering before its node has looked: unmarked.
	f.Apply(onBox(boxMachine(model.MachineAsleep, t0.Add(5*time.Minute))), t0.Add(5*time.Minute))
	f.Apply(onBox(node.Host{Answering: true, Stale: true}), t0.Add(6*time.Minute))
	if a, _ := f.agentByID(waiting); a.State != model.StateUnknown || a.Machine != "" {
		t.Errorf("answering before it has looked: %s, %q, marked %q", a.State, a.Detail, a.Machine)
	}
}

// A kept view stands only for a machine seen asleep within keptWithin of
// when its host's last answer was read. One that ran unseen longer first
// may have moved on: offline with its machine running, this Mac asleep
// meanwhile, its view read before the sleep and held as answering after it
// (its machine listed asleep before the stream drops, or after), or woken
// and asleep again before its host answered, a list seeing it run between.
// Its agents then say only where they are, the busy one too, marked, their
// since kept. One woken and asleep again between two lists reads as asleep
// throughout, its view kept: no list saw it run.
func TestAKeptViewStandsOnlySoonAfter(t *testing.T) {
	// seen is the box as its machine is seen at its since.
	type seen struct {
		box node.Host
		at  time.Time
	}
	running := func(at time.Time) seen { return seen{boxMachine(model.MachineRunning, at), at} }
	asleep := func(at time.Time) seen { return seen{boxMachine(model.MachineAsleep, at), at} }
	// held is the box answering at at with its view read at t0, its machine
	// as machine says.
	held := func(at time.Time, machine seen) seen {
		h := machine.box
		h.Answering, h.Since, h.Harnesses, h.ReadAt = true, t0, []string{"claude"}, t0
		return seen{h, at}
	}
	edge, woke := t0.Add(keptWithin), t0.Add(14*time.Hour)
	for _, c := range []struct {
		name string
		// The last is asleep.
		steps []seen
		kept  bool
	}{
		{"asleep soon after", []seen{running(t0.Add(time.Minute)), asleep(edge)}, true},
		{"asleep just too late", []seen{running(t0.Add(time.Minute)), asleep(edge.Add(time.Second))}, false},
		{"running unseen for hours", []seen{running(t0.Add(time.Minute)), running(t0.Add(3 * time.Hour)), asleep(t0.Add(3 * time.Hour))}, false},
		{"offline as this machine wakes", []seen{running(woke), asleep(woke.Add(40 * time.Second))}, false},
		{"held as this machine wakes, then listed asleep", []seen{held(woke, running(t0)), asleep(woke.Add(40 * time.Second))}, false},
		{
			"listed asleep while held as this machine wakes",
			[]seen{held(woke.Add(5*time.Second), asleep(woke.Add(5*time.Second))), {boxMachine(model.MachineAsleep, woke.Add(5*time.Second)), woke.Add(30 * time.Second)}},
			false,
		},
		{"held after a pause, then listed asleep", []seen{held(t0.Add(20*time.Second), running(t0)), asleep(t0.Add(40 * time.Second))}, true},
		{"woken and asleep again, listed running between", []seen{asleep(t0.Add(time.Minute)), running(t0.Add(2 * time.Hour)), asleep(t0.Add(2*time.Hour + time.Minute))}, false},
		// No list saw it run, so attn can't tell it did: asleep throughout.
		{"woken and asleep again between two lists", []seen{asleep(t0.Add(time.Minute)), {boxMachine(model.MachineAsleep, t0.Add(time.Minute)), t0.Add(2 * time.Hour)}}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			asks, busy := asksAndBusy()
			f.Apply(onBox(answering, asks, busy), t0)
			waiting, working := boxed("pid:7:7"), boxed("pid:8:8")
			was := map[string]model.Agent{}
			for _, id := range []string{waiting, working} {
				was[id], _ = f.agentByID(id)
			}
			for _, s := range c.steps {
				if s.box.Answering {
					f.Apply(onBox(s.box, asks, busy), s.at)
					continue
				}
				f.Apply(onBox(s.box), s.at)
			}
			slept := c.steps[len(c.steps)-1].box.MachineSince
			want := map[string]string{waiting: was[waiting].Detail, working: "frozen mid-turn on box since " + clock(slept)}
			if !c.kept {
				where := "with box, asleep since " + clock(slept)
				want = map[string]string{waiting: where, working: where}
			}
			for id, detail := range want {
				a, _ := f.agentByID(id)
				if a.Detail != detail || !a.Since.Equal(was[id].Since) || a.Machine != model.MachineAsleep || !a.MachineSince.Equal(slept) {
					t.Errorf("%s: %s, %q, since %v, marked %q %v; want %q, since %v, marked asleep %v",
						id, a.State, a.Detail, a.Since, a.Machine, a.MachineSince, detail, was[id].Since, slept)
				}
			}
			if a, _ := f.agentByID(waiting); (a.State == model.StateNeedsYou) != c.kept {
				t.Errorf("the one asking is %s; kept %v", a.State, c.kept)
			}
		})
	}
}

// An agent whose turn ended with work running in the background, on a
// machine that goes to sleep, is frozen with that work, not mid-turn.
func TestFrozenWithWorkRunning(t *testing.T) {
	f := newFixture(t)
	r := boxRun("pid:9:9", model.ActivityRunning, "")
	r.Background = true
	f.Apply(onBox(answering, r), t0)
	slept := t0.Add(time.Minute)
	f.Apply(onBox(boxMachine(model.MachineAsleep, slept)), slept)
	want := "frozen with work running on box since " + clock(slept)
	if a, _ := f.agentByID(boxed("pid:9:9")); a.State != model.StateUnknown || a.Detail != want {
		t.Errorf("asleep: %s, %q; want unknown, %q", a.State, a.Detail, want)
	}
}

// While attn.db can't take a snapshot's writes, the board shows what the
// snapshot saw all the same: agents on a host whose machine went to sleep
// are marked, the one asking kept as it was.
func TestAsleepWhileAttnDBFails(t *testing.T) {
	f := newFixture(t)
	asks, busy := asksAndBusy()
	f.Apply(onBox(answering, asks, busy), t0)
	waiting, working := boxed("pid:7:7"), boxed("pid:8:8")
	was, _ := f.agentByID(waiting)
	f.rec.fail(errDiskFull)
	slept := t0.Add(time.Minute)
	// A new agent here, which attn.db refuses.
	f.Apply(onBox(boxMachine(model.MachineAsleep, slept), run("b", model.ActivityRunning, "")), t0.Add(2*time.Minute))
	f.mu.Lock()
	failing := f.storeErr != ""
	f.mu.Unlock()
	if !failing {
		t.Fatal("attn.db took the snapshot's writes")
	}
	if a, _ := f.agentByID(waiting); a.State != model.StateNeedsYou || a.Detail != was.Detail || a.Machine != model.MachineAsleep {
		t.Errorf("the one asking: %s, %q, marked %q; want needs you, %q, marked asleep", a.State, a.Detail, a.Machine, was.Detail)
	}
	if a, _ := f.agentByID(working); a.State != model.StateUnknown || a.Machine != model.MachineAsleep {
		t.Errorf("the busy one: %s, %q, marked %q; want unknown, marked asleep", a.State, a.Detail, a.Machine)
	}
}

// On a host whose machine is stopped, starting, missing or in error, an
// agent is unknown, saying what its machine is, and marked with it, since
// when as the state keeps times; its since is kept and nothing is
// recorded. In error, the host's own why says it, which is its provider's
// words on the error, where it has one.
func TestStoppedStartingMissingError(t *testing.T) {
	at := t0.Add(time.Minute + 1500*time.Microsecond)
	inError := boxMachine(model.MachineError, at)
	inError.Why = "exe says box is in error: its disk failed"
	for _, c := range []struct {
		host node.Host
		want string
	}{
		{boxMachine(model.MachineStopped, at), "with box, stopped since " + clock(at)},
		{boxMachine(model.MachineStarting, at), "with box, starting"},
		{boxMachine(model.MachineMissing, at), "exe lists no box since " + clock(at)},
		{inError, "exe says box is in error: its disk failed"},
		{boxMachine(model.MachineError, at), "with box, in error"},
	} {
		f := newFixture(t)
		asks, _ := asksAndBusy()
		f.Apply(onBox(answering, asks), t0)
		id := boxed("pid:7:7")
		before, _ := f.agentByID(id)
		events := len(f.rec.eventsOf(id))
		f.Apply(onBox(c.host), t0.Add(2*time.Minute))
		a, _ := f.agentByID(id)
		if a.State != model.StateUnknown || a.Detail != c.want || !a.Since.Equal(before.Since) || a.Machine != c.host.Machine || !a.MachineSince.Equal(stamp(at)) {
			t.Errorf("%s: %s, %q, since %v, marked %q %v; want unknown, %q, since %v, marked %s %v",
				c.host.Machine, a.State, a.Detail, a.Since, a.Machine, a.MachineSince, c.want, before.Since, c.host.Machine, stamp(at))
		}
		if got := len(f.rec.eventsOf(id)); got != events {
			t.Errorf("%s: %d events written", c.host.Machine, got-events)
		}
	}
}

// A stop ends a machine's processes, so nothing of how its agents were
// shown is kept: asleep after it, without the host answering between, an
// agent says only where it is.
func TestAfterAStopNothingIsKept(t *testing.T) {
	f := newFixture(t)
	asks, _ := asksAndBusy()
	f.Apply(onBox(answering, asks), t0)
	f.Apply(onBox(boxMachine(model.MachineStopped, t0.Add(time.Minute))), t0.Add(time.Minute))
	slept := t0.Add(2 * time.Minute)
	f.Apply(onBox(boxMachine(model.MachineAsleep, slept)), slept)
	if a, _ := f.agentByID(boxed("pid:7:7")); a.State != model.StateUnknown || a.Detail != "with box, asleep since "+clock(slept) {
		t.Errorf("asleep after a stop: %s, %q", a.State, a.Detail)
	}
}

// A daemon restarted while a host sleeps keeps no run's last activity, so
// each agent there says only where it is.
func TestADaemonRestartWhileAsleep(t *testing.T) {
	f := newFixture(t)
	asks, busy := asksAndBusy()
	f.Apply(onBox(answering, asks, busy), t0)
	f.restart()
	slept := t0.Add(time.Minute)
	f.Apply(onBox(boxMachine(model.MachineAsleep, slept)), t0.Add(2*time.Minute))
	want := "with box, asleep since " + clock(slept)
	for _, id := range []string{boxed("pid:7:7"), boxed("pid:8:8")} {
		if a, _ := f.agentByID(id); a.State != model.StateUnknown || a.Detail != want || a.Machine != model.MachineAsleep {
			t.Errorf("%s after a restart: %s, %q, marked %q; want unknown, %q, marked asleep", id, a.State, a.Detail, a.Machine, want)
		}
	}
}

// A host of no provider (ssh: or exec:), or one whose machine runs or isn't
// known, shows its agents offline exactly as before, unmarked: their JSON
// has no machine.
func TestStaticHostsUnchanged(t *testing.T) {
	down := t0.Add(time.Minute)
	for _, machine := range []model.MachineState{"", model.MachineRunning, model.MachineUnknown} {
		f := newFixture(t)
		asks, _ := asksAndBusy()
		f.Apply(onBox(answering, asks), t0)
		host := notAnsweringSince(down)
		if machine != "" {
			host.Provider, host.Machine, host.MachineSince = "exe", machine, down
		}
		f.Apply(onBox(host), t0.Add(2*time.Minute))
		a, _ := f.agentByID(boxed("pid:7:7"))
		want := "unknown: box offline since " + clock(down) + " (docker exited (exit status 1): no such container)"
		b, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		if a.State != model.StateUnknown || a.Detail != want || bytes.Contains(b, []byte(`"machine`)) {
			t.Errorf("machine %q: %s, %q; want unknown, %q, unmarked: %s", machine, a.State, a.Detail, want, b)
		}
	}
}

// A reply to an agent kept as it was while its host's machine sleeps is
// refused in the host's own words, though it waits at its prompt.
func TestNoReplyWhileAsleep(t *testing.T) {
	r := hosted(withSession(boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone), "session-box"), "box/r-000000000007")
	r.Host, r.Terminal, r.TTY = "box", "", ""
	f := newFixture(t)
	box := answering
	box.Hooked = []string{"claude"}
	f.Apply(onBox(box, r), t0)
	asleep := boxMachine(model.MachineAsleep, t0.Add(time.Minute))
	asleep.Why = "box is asleep since 12:01:00: attn host start box wakes it"
	f.Apply(onBox(asleep), t0.Add(2*time.Minute))
	a, _ := f.agentByID(boxed("pid:7:7"))
	if a.State != model.StateNeedsYou || a.Because != model.BecauseTurnDone {
		t.Fatalf("asleep: %s %s, want as it was", a.State, a.Because)
	}
	if _, err := f.BeginReply(a.ID, model.ReplyRequest{Text: "yes", Turn: a.Turn}, "k-1", t0.Add(3*time.Minute)); !errors.Is(err, ErrCantReply) || err.Error() != asleep.Why {
		t.Errorf("a reply while asleep: %v; want refused, %q", err, asleep.Why)
	}
}

// A host's node that began again shows none of the runs its harness can't see
// yet: their agents are unknown, saying so, with nothing written, through the
// log's records too and a restart of attn's own, and back as they were once
// seen. One it no longer names has ended.
func TestAHostsCodexNotSeenSinceItsNodeStarted(t *testing.T) {
	f := codexFixture(t)
	f.hosts = true
	asks := withHint(boxRun("pid:9:9", model.ActivityNeedsYou, model.BecauseDialog), t0.Add(-time.Minute))
	thread := boxRun("codex:"+codexThread, model.ActivityRunning, "")
	asks.Harness, thread.Harness = model.HarnessCodex, model.HarnessCodex
	asks.HeardAt = t0
	view := func(seq uint64, unseen []string, runs ...node.Run) node.Snapshot {
		s := onBoxAt(seq, runs...)
		s.Hosts[0].Harnesses, s.Hosts[0].Hooked, s.Hosts[0].Unseen = []string{"claude", model.HarnessCodex}, []string{model.HarnessCodex}, unseen
		return s
	}
	f.Apply(view(1, nil, asks, thread), t0)
	id, other := boxed("pid:9:9"), boxed("codex:"+codexThread)
	before, _ := f.agentByID(id)
	events := len(f.rec.eventsOf(id))
	unknown := func(when string) {
		t.Helper()
		a, ok := f.agentByID(id)
		if !ok || a.State != model.StateUnknown || a.Detail != "unknown: box's node hasn't been able to see it since it started" {
			t.Errorf("%s: %+v (found %v); want it unknown", when, a, ok)
		}
		if got := len(f.rec.eventsOf(id)); got != events {
			t.Errorf("%s: %d events written", when, got-events)
		}
	}
	both := []string{asks.Key, thread.Key}
	f.Apply(view(1, both), t0.Add(time.Minute))
	unknown("not seen yet")
	rec := boxRecord(2, t0.Add(2*time.Minute), asks)
	rec.Harnesses, rec.Hooked = []string{"claude", model.HarnessCodex}, []string{model.HarnessCodex}
	f.take(rec, t0.Add(2*time.Minute))
	f.Apply(view(2, []string{asks.Key}), t0.Add(2*time.Minute))
	unknown("after a record of another's end")
	if n := len(f.rec.eventsOf(other, store.EventRunEnded)); n != 1 {
		t.Errorf("the one it no longer names: %d run ended events, want 1", n)
	}
	f.Apply(view(2, nil, asks), t0.Add(3*time.Minute))
	if a, _ := f.agentByID(id); a.State != model.StateNeedsYou || a.Because != model.BecauseDialog || !a.Since.Equal(before.Since) || len(f.rec.eventsOf(id)) != events {
		t.Errorf("seen: %+v, %d events; want it as it was", a, len(f.rec.eventsOf(id))-events)
	}
	f.restart()
	f.Apply(view(2, []string{asks.Key}), t0.Add(4*time.Minute))
	unknown("attn restarted meanwhile")
	f.Apply(view(3, nil), t0.Add(5*time.Minute))
	if n := len(f.rec.eventsOf(id, store.EventRunEnded)); n != 1 {
		t.Errorf("gone: %d run ended events, want 1", n)
	}
}
