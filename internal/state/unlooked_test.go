package state

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// unlookedRun is the run of attn's tmux that the tests below lose.
const unlookedRun = "r-000000000001"

// unlookedFixture is a fixture that hosts a session of harness, seen in attn's tmux
// and at its prompt, beside other harnesses.
func unlookedFixture(t *testing.T, harness string) (*fixture, node.Run) {
	t.Helper()
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true, harnesses: []node.HarnessInfo{
		{ID: model.HarnessClaude, Name: "Claude Code", Capabilities: []string{"hooks", "transcripts", "restart", "move", "reply"}},
		{ID: model.HarnessCodex, Name: "Codex", Capabilities: []string{"hooks", "transcripts", "versions", "tokens", "served", "arguments", "end", "quit", "hosts_alone", "restart", "move", "reply", "queue"}},
		{ID: model.HarnessAntigravity, Name: "Antigravity", Capabilities: []string{"hooks", "transcripts", "arguments", "versions"}},
		{ID: model.HarnessOpenCode, Name: "OpenCode", Capabilities: []string{"hooks", "transcripts", "end", "arguments", "versions", "served", "begin", "interrupt"}},
	}}
	f.restart()
	var r node.Run
	if harness == model.HarnessOpenCode {
		r = hostedOpenCode(t, f, unlookedRun, "ses_a", model.ActivityNeedsYou)
		r.Because = model.BecauseTurnDone
	} else {
		r = f.begin(harness, "pid:900:1", unlookedRun)
	}
	f.Apply(looked("", r), t0)
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{unlookedRun}}, t0)
	return f, r
}

// begin begins run id of harness in attn's tmux and returns it at its prompt, in the
// process key names.
func (f *fixture) begin(harness, key, id string) node.Run {
	f.t.Helper()
	if err := f.BeginHosted(node.RunSpec{ID: id, Harness: harness, Dir: "/Users/test/projects/" + key}, t0); err != nil {
		f.t.Fatal(err)
	}
	r := hosted(run(key, model.ActivityNeedsYou, model.BecauseTurnDone), id)
	r.Harness, r.StartedAt, r.Args, r.ArgsRead = harness, t0.Add(time.Millisecond), []string{}, true
	return r
}

// looked is a look that reads every harness but the one named unread, whose own fails
// as the node's first does.
func looked(unread string, runs ...node.Run) node.Snapshot {
	h := node.Health{Interval: 15 * time.Second}
	for _, id := range []string{model.HarnessClaude, model.HarnessCodex, model.HarnessAntigravity, model.HarnessOpenCode} {
		one := node.HarnessHealth{Harness: id, LastAttempt: t0, LastSuccess: t0}
		if id == unread {
			one = node.HarnessHealth{Harness: id, LastAttempt: t0, FailingSince: t0, ConsecutiveFailures: 1, LastError: "can't be read", Stale: true}
		}
		h.Harnesses = append(h.Harnesses, one)
	}
	return node.Snapshot{Runs: runs, Health: h}
}

// unseen is a look that reads every harness, but where harness may have runs it
// couldn't see.
func unseen(harness string) node.Snapshot {
	s := looked("")
	i := slices.IndexFunc(s.Health.Harnesses, func(h node.HarnessHealth) bool { return h.Harness == harness })
	s.Health.Harnesses[i].Unseen = true
	return s
}

// unplaced is r as a daemon sees it that started once attn's tmux had gone.
func unplaced(r node.Run) node.Run {
	r.RunID, r.Terminal = "", ""
	return r
}

// attn's tmux went, and another daemon started, whose first looks can't read the
// harness of what it ran, while they read others. Its process may still run, so nothing
// is started beside it, however long that takes; the board says that attn can't tell,
// the status why its harness can't be read, and the log not at every look. The first look that can read it brings the agent back,
// once, where its process has gone, and not where it still runs.
func TestLostWhileItsHarnessCantBeRead(t *testing.T) {
	for _, tt := range []struct {
		name, harness, detail string
		look                  func(string) node.Snapshot
	}{
		{"Claude, unread", model.HarnessClaude, "unknown: not polled yet", func(h string) node.Snapshot { return looked(h) }},
		{"Codex, unread", model.HarnessCodex, "unknown: not polled yet", func(h string) node.Snapshot { return looked(h) }},
		{"agy, unread", model.HarnessAntigravity, "unknown: not polled yet", func(h string) node.Snapshot { return looked(h) }},
		{"Codex, one it can't see", model.HarnessCodex, detailNotSeen, unseen},
		{"agy, one it can't see", model.HarnessAntigravity, detailNotSeen, unseen},
	} {
		for _, runs := range []bool{false, true} {
			t.Run(tt.name+map[bool]string{false: ", then gone", true: ", then still there"}[runs], func(t *testing.T) {
				f, r := unlookedFixture(t, tt.harness)
				id := f.agent(r.Key).ID
				f.restart()
				logged := 0
				for i := range 8 {
					at := t0.Add(time.Duration(i+1) * time.Minute)
					f.Apply(tt.look(tt.harness), at)
					if !judged(f.Hosting()) {
						t.Fatalf("look %d didn't have the runs judged", i+1)
					}
					if j := f.JudgeHosting(node.Hosting{}, at); len(j.Resumes) != 0 || len(f.liveHosted()) != 1 {
						t.Fatalf("look %d: judged %+v, live %+v; want nothing brought back, and its run as it was", i+1, j, f.liveHosted())
					}
					if a := f.agent(r.Key); a.State != model.StateUnknown || a.Detail != tt.detail {
						t.Errorf("look %d: %s, %q; want it unknown, %q", i+1, a.State, a.Detail, tt.detail)
					}
					if why := f.Status(at).Trust.Summary; tt.detail != detailNotSeen && !strings.Contains(why, tt.harness+" agents failing since") {
						t.Errorf("look %d: the status says %q", i+1, why)
					}
					if _, started, err := f.BeginResume(id, nextKey(), at); started || err != nil {
						t.Errorf("look %d: u: %v, %v; want nothing changed", i+1, started, err)
					}
					if n := strings.Count(f.logs.String(), "\n"); i == 0 {
						logged = n
					} else if n != logged {
						t.Errorf("look %d logged more:\n%s", i+1, f.logs.String())
					}
				}

				at, back := t0.Add(time.Hour), looked("")
				if runs {
					back = looked("", unplaced(r))
				}
				f.Apply(back, at)
				if !judged(f.Hosting()) {
					t.Fatal("the look that read it didn't have the runs judged")
				}
				j := f.JudgeHosting(node.Hosting{}, at)
				if runs {
					if len(j.Resumes) != 0 || len(f.liveHosted()) != 0 || f.agent(r.Key).PID != r.PID {
						t.Errorf("still there: judged %+v, live %+v, %+v; want it to run on", j, f.liveHosted(), f.agent(r.Key))
					}
					return
				}
				if len(j.Resumes) != 1 || j.Resumes[0].Session != r.Conversation.SessionID || j.Resumes[0].Op.Agent != id {
					t.Fatalf("gone: judged %+v; want it brought back", j)
				}
				f.Apply(looked(""), at.Add(time.Second))
				if j := f.JudgeHosting(node.Hosting{}, at.Add(time.Second)); len(j.Resumes) != 0 {
					t.Errorf("judged again: %+v; want it brought back once", j)
				}
			})
		}
	}
}

// One that can't be read holds back no other agent, and an OpenCode session none at
// all: it goes on in OpenCode's server whatever became of its process.
func TestWhatOneUnreadHarnessHoldsBack(t *testing.T) {
	f, codex := unlookedFixture(t, model.HarnessCodex)
	other := f.begin(model.HarnessClaude, "pid:901:1", "r-000000000002")
	f.Apply(looked("", codex, other), t0)
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{unlookedRun, other.RunID}}, t0)
	f.restart()
	f.Apply(looked(model.HarnessCodex), t0.Add(time.Minute))
	if j := f.JudgeHosting(node.Hosting{}, t0.Add(time.Minute)); len(j.Resumes) != 1 || j.Resumes[0].Session != other.Conversation.SessionID {
		t.Errorf("a Claude lost beside a Codex that can't be read: %+v; want the Claude back alone", j)
	}

	f, session := unlookedFixture(t, model.HarnessOpenCode)
	f.restart()
	f.Apply(looked(model.HarnessOpenCode), t0.Add(time.Minute))
	if j := f.JudgeHosting(node.Hosting{}, t0.Add(time.Minute)); len(j.Resumes) != 1 || j.Resumes[0].Session != session.Conversation.SessionID {
		t.Errorf("an OpenCode session that can't be read: %+v; want it back at once", j)
	}
}

// turnOff has the next daemon start with harness off, and returns what turns it on
// again.
func (f *fixture) turnOff(harness string) func() {
	all := f.harnesses
	f.harnesses = slices.DeleteFunc(slices.Clone(all), func(h node.HarnessInfo) bool { return h.ID == harness })
	return func() { f.harnesses = all }
}

// lookedOff is a look by a daemon that has harness off.
func lookedOff(harness string) node.Snapshot {
	s := looked("")
	s.Health.Harnesses = slices.DeleteFunc(s.Health.Harnesses, func(h node.HarnessHealth) bool { return h.Harness == harness })
	return s
}

// What attn's tmux lost of a harness that is turned off comes back once it is on again,
// unless attn was ending it, which counts as ended. No look can tell of it meanwhile, so
// the runs are judged as the daemon starts, not at every look.
func TestLostWhileItsHarnessIsOff(t *testing.T) {
	for _, harness := range []string{model.HarnessClaude, model.HarnessCodex, model.HarnessAntigravity, model.HarnessOpenCode} {
		for how, live := range map[string]int{"": 1, model.ActionDone: 0, model.ActionDrop: 0} {
			f, r := unlookedFixture(t, harness)
			id := f.agent(r.Key).ID
			if how != "" {
				if _, err := f.Act(id, how, model.ActionRequest{Process: model.ProcessEnd}, nextKey(), t0.Add(time.Second)); err != nil {
					t.Fatal(err)
				}
			}
			on := f.turnOff(harness)
			f.restart()
			for i := range 3 {
				at := t0.Add(time.Duration(i+1) * time.Minute)
				f.Apply(lookedOff(harness), at)
				if got := judged(f.Hosting()); got != (i == 0) {
					t.Errorf("%s off, %q, look %d: judged %t; want it at the first alone", harness, how, i+1, got)
				}
				if j := f.JudgeHosting(node.Hosting{}, at); len(j.Resumes) != 0 || len(f.liveHosted()) != live {
					t.Errorf("%s off, %q, look %d: judged %+v, live %+v; want %d live", harness, how, i+1, j, f.liveHosted(), live)
				}
				if a, ok := f.agentByID(id); how == "" && (!ok || a.State != model.StateUnknown) {
					t.Errorf("%s off, look %d: %s; want it unknown", harness, i+1, a.State)
				}
			}
			on()
			f.restart()
			f.Apply(looked(""), t0.Add(time.Hour))
			if j := f.JudgeHosting(node.Hosting{}, t0.Add(time.Hour)); len(j.Resumes) != live || live == 1 && j.Resumes[0].Session != r.Conversation.SessionID {
				t.Errorf("%s on again, %q: judged %+v; want %d brought back", harness, how, j, live)
			}
		}
	}
}

// What attn's tmux lost has its session in its harness's server at the look that judges
// it, with no terminal known to show it. A thread on Codex's daemon counts as running,
// since one process at a time has it open to write, and the log says so. Nothing is
// started later either: once the daemon lets it go it has ended, and u starts one Codex
// on it. An OpenCode session is opened again beside whatever shows it.
func TestLostWithItsSessionInAServer(t *testing.T) {
	const why = `"msg":"not resuming an agent attn's tmux lost"`
	for _, harness := range []string{model.HarnessCodex, model.HarnessOpenCode} {
		for _, when := range []string{"read all along", "unread, then read", "off, then on"} {
			t.Run(harness+", "+when, func(t *testing.T) {
				f, r := unlookedFixture(t, harness)
				id, at := f.agent(r.Key).ID, t0.Add(time.Minute)
				var back []Resume
				switch when {
				case "unread, then read":
					f.restart()
					f.Apply(looked(harness), at)
					back = f.JudgeHosting(node.Hosting{}, at).Resumes
				case "off, then on":
					on := f.turnOff(harness)
					f.restart()
					f.Apply(lookedOff(harness), at)
					back = f.JudgeHosting(node.Hosting{}, at).Resumes
					on()
					f.restart()
				}
				if harness == model.HarnessCodex {
					onCodexsDaemon(&r)
				} else {
					r.Kind, r.Pane, r.RunID, r.TTY, r.Terminal = model.KindBackground, node.Pane{}, "", "", ""
				}
				at = at.Add(time.Minute)
				f.Apply(looked("", r), at)
				if !judged(f.Hosting()) {
					t.Error("the look that shows it didn't have the runs judged")
				}
				back = append(back, f.JudgeHosting(node.Hosting{}, at).Resumes...)
				if harness == model.HarnessOpenCode {
					if len(back) != 1 || back[0].Op.Agent != id || back[0].Session != r.Conversation.SessionID {
						t.Errorf("brought back %+v; want it opened again, once", back)
					}
					return
				}
				if logs := f.logs.String(); len(back) != 0 || len(f.liveHosted()) != 0 || strings.Count(logs, why) != 1 || !strings.Contains(logs, `"why":"`+skipRunning+`"`) {
					t.Errorf("brought back %+v, live %+v; want nothing started, and the log to say why:\n%s", back, f.liveHosted(), logs)
				}
				if a := f.byID(id); a.Activity != model.ActivityNeedsYou || a.PID != 0 {
					t.Errorf("its card: %+v; want it as the daemon has it", a)
				}
				if _, started, err := f.BeginResume(id, nextKey(), at); started || err != nil {
					t.Errorf("u, on the daemon: %v, %v; want nothing changed", started, err)
				}

				at = at.Add(time.Minute)
				gone := looked("")
				gone.Exits = map[string]model.Exit{r.Key: model.ExitOnPurpose}
				f.Apply(gone, at)
				if j := f.JudgeHosting(node.Hosting{}, at); len(j.Resumes) != 0 {
					t.Errorf("let go: judged %+v; want nothing started", j)
				}
				if d, err := f.Agent(id); err != nil || d.Agent.Activity != model.ActivityEnded || !slices.Contains(d.Agent.Actions, model.ActionResume) {
					t.Errorf("let go: %+v, %v; want it ended, a resume offered", d.Agent, err)
				}
				res, started, err := f.BeginResume(id, nextKey(), at)
				if err != nil || !started || res.Harness != harness || res.Session != r.Conversation.SessionID {
					t.Fatalf("u, let go: %+v, %v, %v; want it resumed", res, started, err)
				}
				if _, _, err := f.BeginResume(id, nextKey(), at); !errors.Is(err, ErrCantResume) || len(f.liveHosted()) != 1 {
					t.Errorf("u again: %v, live %+v; want one Codex started", err, f.liveHosted())
				}
			})
		}
	}
}

// While Codex's daemon has a thread as another agent's, the one that had it isn't
// brought back on it, neither by itself nor by u, which says why. Once the daemon lets
// it go, u does.
func TestLostWithItsThreadAnotherAgents(t *testing.T) {
	f, r := unlookedFixture(t, model.HarnessCodex)
	id, theirs := f.agent(r.Key).ID, r
	onCodexsDaemon(&theirs)
	f.Apply(looked("", r, theirs), t0.Add(time.Minute))
	f.Apply(looked("", theirs), t0.Add(2*time.Minute))
	if f.agent(theirs.Key).ID == id {
		t.Fatal("the daemon's thread is the same agent")
	}
	if j := f.JudgeHosting(node.Hosting{}, t0.Add(2*time.Minute)); len(j.Resumes) != 0 || len(f.liveHosted()) != 0 {
		t.Errorf("lost: judged %+v, live %+v; want nothing started", j, f.liveHosted())
	}
	if _, started, err := f.BeginResume(id, nextKey(), t0.Add(3*time.Minute)); started || !errors.Is(err, ErrCantResume) || err.Error() != whyTaken {
		t.Errorf("u: %v, %v; want it refused, %q", started, err, whyTaken)
	}
	gone := looked("")
	gone.Exits = map[string]model.Exit{theirs.Key: model.ExitOnPurpose}
	f.Apply(gone, t0.Add(4*time.Minute))
	if res, started, err := f.BeginResume(id, nextKey(), t0.Add(4*time.Minute)); err != nil || !started || res.Session != r.Conversation.SessionID {
		t.Errorf("u, let go: %+v, %v, %v; want it resumed", res, started, err)
	}
}

// One that attn was ending as the last daemon stopped may still be exiting while its
// harness can't be read: attn waits until a look says so, and brings nothing back.
func TestEndedWhileItsHarnessCantBeRead(t *testing.T) {
	for _, harness := range []string{model.HarnessClaude, model.HarnessCodex, model.HarnessAntigravity} {
		t.Run(harness, func(t *testing.T) {
			f, r := unlookedFixture(t, harness)
			id := f.agent(r.Key).ID
			if _, err := f.Act(id, model.ActionDone, model.ActionRequest{Process: model.ProcessEnd}, nextKey(), t0.Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			f.restart()
			for i, look := range []node.Snapshot{looked(harness), looked(harness), looked("", unplaced(r))} {
				at := t0.Add(time.Duration(i+2) * time.Second)
				f.Apply(look, at)
				if !judged(f.Hosting()) {
					t.Errorf("look %d didn't have the runs judged", i+1)
				}
				if j := f.JudgeHosting(node.Hosting{Server: server1}, at); len(j.Resumes) != 0 || !f.Stopping(unlookedRun) || len(f.liveHosted()) != 1 {
					t.Errorf("look %d: judged %+v, stopping %v; want it waited for", i+1, j, f.Stopping(unlookedRun))
				}
			}
			f.Apply(looked(""), t0.Add(10*time.Second))
			if j := f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(10*time.Second)); len(j.Resumes) != 0 || f.Stopping(unlookedRun) || len(f.liveHosted()) != 0 {
				t.Errorf("gone: judged %+v, stopping %v; want it ended", j, f.Stopping(unlookedRun))
			}
			if d, err := f.Agent(id); err != nil || d.Agent.Intent != model.IntentDone {
				t.Errorf("gone: %+v, %v; want it done", d.Agent.Intent, err)
			}
		})
	}
}

// A move that the last daemon left starting, with no look since to show that the process
// it ended has gone, waits for one: it isn't dropped as if that ran on.
func TestAMoveLeftWhileItsHarnessCantBeRead(t *testing.T) {
	f, _ := unlookedFixture(t, model.HarnessCodex)
	r := yours(model.ActivityNeedsYou, model.BecauseTurnDone)
	f.Apply(looked("", r), t0)
	op := f.beginMove(t0.Add(time.Second))
	f.moveStep()
	f.BeginEnd(op.ID, t0.Add(2*time.Second))
	if _, ok := f.MoveEnded(op.ID, nil, t0.Add(3*time.Second)); !ok {
		t.Fatal("MoveEnded: no resume")
	}
	f.restart()
	for i := range 2 {
		at := t0.Add(time.Duration(i+4) * time.Second)
		f.Apply(looked(r.Harness), at)
		if !judged(f.Hosting()) || len(f.OpenResumes(at)) != 0 {
			t.Fatalf("look %d: handed out, or not asked for again", i+1)
		}
		if got, err := f.Operation(op.ID); err != nil || got.State != model.OperationStarting {
			t.Errorf("look %d: %+v, %v; want it starting", i+1, got, err)
		}
	}
	f.Apply(looked(""), t0.Add(time.Minute))
	if left := f.OpenResumes(t0.Add(time.Minute)); !judged(f.Hosting()) || len(left) != 1 || left[0].Op.ID != op.ID || left[0].Session != r.Conversation.SessionID {
		t.Errorf("read, its old process gone: %+v; want the move's resume", left)
	}
}

// So on another host, as this Mac's daemon starts and the host's node can't read the
// harness yet: once it can, the card of one that has gone says how it was lost, and one
// attn was ending has ended.
func TestLostOnAHostThatCantReadIt(t *testing.T) {
	unread := answering
	unread.StaleIn = []string{model.HarnessClaude}
	cantSee := answering
	cantSee.Unseen = []string{node.OnHost("box", "pid:7:7")}
	older := answering
	older.Harnesses = []string{model.HarnessOpenCode}
	id := boxed("pid:7:7")
	for name, box := range map[string]node.Host{"unread": unread, "one it can't see": cantSee, "a node that doesn't run it yet": older} {
		for how, intent := range map[string]model.Intent{"": model.IntentActive, model.ActionDone: model.IntentDone, model.ActionDrop: model.IntentDropped} {
			f := hostingOnBox(t, boxHosted("pid:7:7", "box/r-000000000007"))
			if how != "" {
				if _, err := f.Act(id, how, model.ActionRequest{Process: model.ProcessEnd}, nextKey(), t0.Add(2*time.Second)); err != nil {
					t.Fatal(err)
				}
			}
			f.restart()
			for i := range 2 {
				at := t0.Add(time.Duration(i+1) * time.Minute)
				f.Apply(onBox(box), at)
				if a, _ := f.agentByID(id); !judged(f.Hosting()) || how == "" && a.State != model.StateUnknown {
					t.Errorf("%s, %q, look %d: %s, %q, or not judged; want it unknown", name, how, i+1, a.State, a.Detail)
				}
				f.JudgeOn("box", node.Hosting{}, at)
				if live := f.liveHosted(); len(live) != 1 {
					t.Errorf("%s, %q, look %d: live %+v; want its run as it was", name, how, i+1, live)
				}
			}
			f.Apply(onBox(answering), t0.Add(time.Hour))
			j := f.JudgeOn("box", node.Hosting{}, t0.Add(time.Hour))
			d, err := f.Agent(id)
			if err != nil || len(j.Resumes) != 0 || len(f.liveHosted()) != 0 || d.Agent.Intent != intent {
				t.Errorf("%s, %q, then gone: judged %+v, live %+v, %s, %v; want it %s", name, how, j, f.liveHosted(), d.Agent.Intent, err, intent)
			}
			if lost := f.lostAs(id, "lost with attn's tmux on box: u resumes it there"); lost != (how == "") {
				t.Errorf("%s, %q, then gone: its card says that it was lost: %t, %q", name, how, lost, d.Agent.Detail)
			}
		}
	}
}

// Whether Codex's daemon runs a session shows from its run's key, before any look of
// this daemon's as after one: so one in a process of its own is never said to be the
// daemon's, and a move of it waits until it is seen.
func TestWhatRunsACodexBeforeALook(t *testing.T) {
	inDaemon := model.HarnessWordsOf(model.HarnessCodex).InDaemon()
	says := func(f *fixture, id string) []string {
		a := f.agents[id]
		return []string{f.cantReply(a), f.cantRestart(a, false), f.cantMove(a)}
	}
	f := codexFixture(t)
	r := node.Run{
		Key: "codex:" + codexThread, Harness: model.HarnessCodex, Kind: model.KindInteractive, Cwd: "/Users/test/projects/x", Version: "0.180.0",
		Conversation: node.Conversation{SessionID: codexThread, Title: "a thread"}, Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone,
	}
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: codexObserved}, t0)
	id := f.agent(r.Key).ID
	f.restart()
	for _, when := range []string{"before a look", "after one"} {
		if !f.servedOnly(f.agents[id]) || !slices.Equal(says(f, id), []string{inDaemon, inDaemon, inDaemon}) {
			t.Errorf("%s: its daemon's, says %q", when, says(f, id))
		}
		f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: codexObserved}, t0.Add(time.Minute))
	}

	f, own := unlookedFixture(t, model.HarnessCodex)
	id = f.agent(own.Key).ID
	f.restart()
	f.Apply(looked(model.HarnessCodex), t0.Add(time.Minute))
	if f.servedOnly(f.agents[id]) || slices.Contains(says(f, id), inDaemon) {
		t.Errorf("one of its own process, not seen yet: says %q", says(f, id))
	}
	op, _, err := f.BeginMove(id, nextKey(), t0.Add(2*time.Minute))
	if steps := f.MoveSteps(); err != nil || op.State != model.OperationWaiting || len(steps) != 0 {
		t.Fatalf("m, not seen yet: %+v, %v, steps %+v; want it waiting", op, err, steps)
	}
	f.Apply(looked("", own), t0.Add(3*time.Minute))
	if op, err := f.Operation(op.ID); err != nil || op.State != model.OperationSkipped || f.agent(own.Key).RunID != unlookedRun {
		t.Errorf("m, once it is seen in attn's tmux: %+v, %v; want nothing moved", op, err)
	}
}
