package state

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/awake/awaketest"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// lookAtUnexited looks at each process attn ended that hasn't exited in time,
// as the API does before an answer names one, finding gone or err; it returns
// their pids.
func (f *fixture) lookAtUnexited(gone bool, err error) []int {
	f.t.Helper()
	unexited := f.Unexited()
	pids := make([]int, 0, len(unexited))
	for _, u := range unexited {
		f.SawUnexited(u, gone, err)
		pids = append(pids, u.PID)
	}
	return pids
}

// said is what a client says of agent id, archived: how it left the board, in
// its own view and in Archived alike, and why u refuses it at at.
func (f *fixture) said(id string, at time.Time) (left, refused string) {
	f.t.Helper()
	d, err := f.Agent(id)
	if err != nil {
		f.t.Fatal(err)
	}
	left = d.Agent.LeftWords()
	v, err := f.Archived("", nil)
	if err != nil {
		f.t.Fatal(err)
	}
	if i := slices.IndexFunc(v.Agents, func(a model.Agent) bool { return a.ID == id }); i < 0 || v.Agents[i].LeftWords() != left {
		f.t.Errorf("Archived holds it at %d; want it there, saying %q", i, left)
	}
	if _, err := f.Act(id, model.ActionResume, model.ActionRequest{}, nextKey(), at); err != nil {
		refused = err.Error()
	}
	return left, refused
}

// wantSaid checks what said says.
func (f *fixture) wantSaid(when, id string, at time.Time, left, refused string) {
	f.t.Helper()
	gotLeft, gotRefused := f.said(id, at)
	if gotLeft != left {
		f.t.Errorf("%s: Archived says %q, want %q", when, gotLeft, left)
	}
	if gotRefused != refused {
		f.t.Errorf("%s: u refuses %q, want %q", when, gotRefused, refused)
	}
}

// wantLeft checks what agent id's own view says of how it left the board.
func (f *fixture) wantLeft(when, id, want string) {
	f.t.Helper()
	d, err := f.Agent(id)
	if err != nil {
		f.t.Fatal(err)
	}
	if got := d.Agent.LeftWords(); got != want {
		f.t.Errorf("%s: %q, want %q", when, got, want)
	}
}

const theRun = "r-000000000001"

// outlive has attn end r's agent, and its process outlive the hangup by
// exitWait, its session gone; it returns the agent's id and when that was.
func (f *fixture) outlive(health node.Health, r node.Run, host string) (string, time.Time) {
	f.t.Helper()
	shown := node.Snapshot{Runs: []node.Run{r}, Health: health}
	if host != "local" {
		box := answering
		box.Name, box.Harnesses = host, []string{r.Harness}
		shown.Hosts = []node.Host{box}
	}
	f.Apply(shown, t0)
	f.JudgeOn(host, node.Hosting{Server: server1, Runs: []string{r.RunID}}, t0)
	id := AgentID(host, r.Key)
	if _, err := f.Act(id, model.ActionDrop, model.ActionRequest{Process: model.ProcessEnd}, nextKey(), t0.Add(time.Second)); err != nil {
		f.t.Fatal(err)
	}
	stopped := t0.Add(2 * time.Second)
	f.judgeThrough(host, node.Hosting{Server: server1}, stopped, stopped.Add(exitWait))
	return id, stopped.Add(exitWait)
}

const (
	leftOpen     = "you dropped it · session still open"
	stillClaude  = "attn is ending its Claude, as you archived it: try again in a moment"
	unknownWhich = " as you archived it, but it hasn't exited; attn can't tell which process is its own, so resume it once it has"
)

// Each harness's own process, one attn started in its tmux, is named with the
// command that ends it: Claude's and Codex's, the run's own; OpenCode's, its
// TUI's, whose run has none.
func TestNotExitedNamesTheHarnesssOwnProcess(t *testing.T) {
	tests := []struct {
		word, pid string
		fixture   func(t *testing.T) (*fixture, node.Health, node.Run)
	}{
		{"Claude", "42", func(t *testing.T) (*fixture, node.Health, node.Run) {
			f, r := hostingFixture(t)
			return f, snapshot().Health, r
		}},
		{"OpenCode", "900", func(t *testing.T) (*fixture, node.Health, node.Run) {
			f := openCodeFixture(t)
			return f, openCodeObserved, hostedOpenCode(t, f, theRun, "ses_a", model.ActivityNeedsYou)
		}},
		{"Codex", "900", func(t *testing.T) (*fixture, node.Health, node.Run) {
			f := codexFixture(t)
			return f, codexObserved, hostedCodex(t, f, theRun, model.ActivityRunning)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.word, func(t *testing.T) {
			f, health, r := tt.fixture(t)
			r.Because = model.BecauseTurnDone
			r.Activity = model.ActivityNeedsYou
			seq := f.Seq()
			id, late := f.outlive(health, r, "local")
			if f.Seq() == seq {
				t.Error("open views aren't told")
			}
			if n := len(f.Unexited()); n != 1 {
				t.Fatalf("%d processes to look at, want 1", n)
			}
			f.wantSaid("not looked at yet", id, late, leftOpen, "attn is ending its "+tt.word+", as you archived it: try again in a moment")
			f.lookAtUnexited(false, nil)
			f.wantSaid("running still", id, late, "you dropped it · its "+tt.word+" hasn't exited: kill -9 "+tt.pid,
				"attn ended its "+tt.word+" as you archived it, but it hasn't exited; to end it, run this in a terminal: kill -9 "+tt.pid)
			f.lookAtUnexited(true, nil)
			f.wantSaid("gone, the poll a look behind", id, late, leftOpen, "attn is ending its "+tt.word+", as you archived it: try again in a moment")

			f.Apply(node.Snapshot{Health: health}, late.Add(time.Second))
			f.JudgeHosting(node.Hosting{Server: server1}, late.Add(time.Second))
			if a := f.archivedAgent(id); a.LeftWords() != "you dropped it" || len(f.Unexited()) != 0 {
				t.Errorf("once it exited: %q, %d to look at; want nothing more said of it", a.LeftWords(), len(f.Unexited()))
			}
			if _, _, err := f.BeginResume(id, nextKey(), late.Add(2*time.Second)); errors.Is(err, ErrCantResume) {
				t.Errorf("u once it exited: %v, want nothing of attn's in its way", err)
			}
		})
	}
}

// A server other agents share is never named: not the one a harness's sessions
// go on in, though the run says it is its own process; nor what an agent's run
// moved to since attn ended its TUI, one of yours.
func TestNotExitedNamesNoServerNorOneOfYours(t *testing.T) {
	const shared = "shared"
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true, harnesses: []node.HarnessInfo{
		{ID: "claude", Name: "Claude Code"}, {ID: shared, Name: "Shared", Capabilities: []string{model.CapServed}},
	}}
	f.restart()
	if err := f.BeginHosted(node.RunSpec{ID: theRun, Harness: shared, Dir: "/Users/test/projects/x"}, t0); err != nil {
		t.Fatal(err)
	}
	r := hosted(run("pid:77:1", model.ActivityNeedsYou, model.BecauseTurnDone), theRun)
	r.Harness, r.PID = shared, 77
	health := node.Health{Interval: 15 * time.Second, Harnesses: []node.HarnessHealth{{Harness: shared, LastAttempt: t0, LastSuccess: t0}}}
	id, late := f.outlive(health, r, "local")
	if pids := f.lookAtUnexited(false, nil); len(pids) != 0 {
		t.Errorf("a shared server: looked at %v, want none", pids)
	}
	f.wantSaid("a shared server", id, late, "you dropped it · its shared hasn't exited", "attn ended its shared"+unknownWhich)
	if logs := f.logs.String(); !strings.Contains(logs, "the shared attn ended as you archived its agent hasn't exited") || strings.Contains(logs, `"pid":77`) {
		t.Errorf("a shared server: the log, want it saying so without the server's pid:\n%s", logs)
	}

	c := codexFixture(t)
	mine := hostedCodex(t, c, theRun, model.ActivityRunning)
	_, late = c.outlive(codexObserved, mine, "local")
	mine.Key, mine.PID, mine.RunID, mine.Pane = "codex:"+codexThread, 0, "", node.Pane{Key: "pid:5:1", PID: 5, Screen: true}
	c.Apply(node.Snapshot{Runs: []node.Run{mine}, Health: codexObserved}, late.Add(time.Second))
	if pids := c.lookAtUnexited(false, nil); len(pids) != 0 {
		t.Errorf("a thread of Codex's shared daemon in a TUI of yours: looked at %v, want none", pids)
	}

	o := openCodeFixture(t)
	tui := hostedOpenCode(t, o, theRun, "ses_a", model.ActivityRunning)
	id, late = o.outlive(openCodeObserved, tui, "local")
	tui.RunID, tui.Pane = "", node.Pane{Key: "pid:5:1", PID: 5, Screen: true}
	o.Apply(node.Snapshot{Runs: []node.Run{tui}, Health: openCodeObserved}, late.Add(time.Second))
	if pids := o.lookAtUnexited(false, nil); len(pids) != 0 {
		t.Errorf("an OpenCode session in a TUI of yours: looked at %v, want none", pids)
	}
	if _, refused := o.said(id, late.Add(time.Second)); refused != "its turn goes on in OpenCode's server: try again once it ends" {
		t.Errorf("an OpenCode session in a TUI of yours: u refuses %q", refused)
	}
}

// On a host, the words say which to run the command on. While it doesn't
// answer, however long, they say that attn waits for that, and name nothing.
func TestNotExitedOnAHost(t *testing.T) {
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true}
	f.restart()
	runID := node.OnHost("box", theRun)
	if err := f.BeginHosted(node.RunSpec{ID: runID, Harness: "claude", Dir: "/home/me/x"}, t0); err != nil {
		t.Fatal(err)
	}
	r := hosted(run(node.OnHost("box", "pid:42:1"), model.ActivityNeedsYou, model.BecauseTurnDone), runID)
	r.Host, r.PID = "box", 42
	id, late := f.outlive(snapshot().Health, r, "box")
	if pids := f.lookAtUnexited(false, nil); !slices.Equal(pids, []int{42}) {
		t.Fatalf("looked at %v, want 42", pids)
	}
	f.wantSaid("answering", id, late, "you dropped it · its Claude hasn't exited: kill -9 42 on box",
		"attn ended its Claude as you archived it, but it hasn't exited; to end it, run this in a terminal on box: kill -9 42")

	f.Apply(onBox(notAnsweringSince(late), r), late.Add(time.Second))
	const silentLeft, silent = "you dropped it · its Claude may still run: box isn't answering",
		"attn ended its Claude as you archived it, and can't tell whether it has exited: box isn't answering; resume it once it does"
	if pids := f.lookAtUnexited(false, nil); len(pids) != 0 {
		t.Errorf("looked at %v on a host that doesn't answer", pids)
	}
	f.wantSaid("silent", id, late.Add(time.Second), silentLeft, silent)
	f.wantSaid("silent for hours", id, late.Add(5*time.Hour), silentLeft, silent)

	g := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true}
	g.restart()
	if err := g.BeginHosted(node.RunSpec{ID: runID, Harness: "claude", Dir: "/home/me/x"}, t0); err != nil {
		t.Fatal(err)
	}
	g.Apply(onBox(answering, r), t0)
	g.JudgeOn("box", node.Hosting{Server: server1, Runs: []string{runID}}, t0)
	if _, err := g.Act(id, model.ActionDrop, model.ActionRequest{}, nextKey(), t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	g.Apply(onBox(notAnsweringSince(t0.Add(2*time.Second)), r), t0.Add(2*time.Second))
	g.wantSaid("silent from the start", id, t0.Add(3*time.Second), silentLeft, silent)
}

// Without a view of the harness, a process seen to run by itself is named all
// the same; one that has gone is a harness attn can't see, which it waits for.
func TestNotExitedWhileTheHarnessCantBeSeen(t *testing.T) {
	f, r := hostingFixture(t)
	id, late := f.outlive(snapshot().Health, r, "local")
	health := snapshot().Health
	health.Harnesses = slices.Clone(health.Harnesses)
	for i := range health.Harnesses {
		health.Harnesses[i].Stale = true
	}
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: health}, late.Add(time.Second))
	f.lookAtUnexited(false, nil)
	f.wantSaid("running", id, late.Add(time.Second), "you dropped it · its Claude hasn't exited: kill -9 42",
		"attn ended its Claude as you archived it, but it hasn't exited; to end it, run this in a terminal: kill -9 42")
	const left, refused = "you dropped it · its Claude may still run: attn can't see Claude now",
		"attn ended its Claude as you archived it, and can't tell whether it has exited: attn can't see Claude now; resume it once it can"
	f.lookAtUnexited(true, nil)
	f.wantSaid("gone", id, late.Add(time.Second), left, refused)
	f.lookAtUnexited(false, errors.New("no"))
	f.wantSaid("a look that failed", id, late.Add(time.Second), left, refused)
}

// A look at the process that fails, its harness seen, is said to tell nothing,
// for as long as it does: never that its session is open, as you left it.
func TestNotExitedWhileTheLookFails(t *testing.T) {
	f, r := hostingFixture(t)
	id, late := f.outlive(snapshot().Health, r, "local")
	for _, at := range []time.Time{late, late.Add(5 * time.Hour)} {
		f.lookAtUnexited(false, errors.New("no"))
		f.wantSaid("failing", id, at, "you dropped it · its Claude may still run: attn can't look at its process now",
			"attn ended its Claude as you archived it, and can't tell whether it has exited: attn can't look at its process now; resume it once it can")
	}
	f.lookAtUnexited(false, nil)
	f.wantSaid("then seen", id, late, "you dropped it · its Claude hasn't exited: kill -9 42",
		"attn ended its Claude as you archived it, but it hasn't exited; to end it, run this in a terminal: kill -9 42")
}

// Only the time its machine was awake counts toward the wait: not a sleep of
// this Mac's, long or short, nor what a host was silent or its machine asleep.
func TestAnExitIsntLateForASleep(t *testing.T) {
	f, _ := hostingFixture(t)
	// The state's clock, as time.Now returns it: with a monotonic reading.
	now := time.Now()
	f.act("pid:42:1", model.ActionDone, model.ActionRequest{}, now)
	id := AgentID("local", "pid:42:1")
	poll := func(d time.Duration) { now = now.Add(d); f.JudgeHosting(node.Hosting{Server: server1}, now) }
	poll(0)
	for _, slept := range []time.Duration{20 * time.Second, 20 * time.Second, 8 * time.Hour, 20 * time.Second} {
		poll(5 * time.Second)
		now = awaketest.Slept(now, slept)
	}
	for range 3 {
		poll(15 * time.Second)
	}
	if n := len(f.Unexited()); n != 0 || strings.Contains(f.logs.String(), "hasn't exited") {
		t.Fatalf("65 s awake: %d late, want none:\n%s", n, f.logs.String())
	}
	poll(5 * time.Second)
	if pids := f.lookAtUnexited(false, nil); !slices.Equal(pids, []int{42}) {
		t.Errorf("70 s awake: looked at %v, want it late", pids)
	}
	if logs := f.logs.String(); !strings.Contains(logs, `"waited":"1m10s"`) {
		t.Errorf("the log, want the time awake in it:\n%s", logs)
	}
	if a := f.archivedAgent(id); a.Left == nil || a.Left.NotExited == nil || a.Left.NotExited.PID != 42 {
		t.Errorf("70 s awake: Archived holds %+v, want its pid", a.Left)
	}

	b := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true}
	b.restart()
	r := b.onBox(t)
	b.JudgeOn("box", node.Hosting{Server: server1}, t0.Add(2*time.Second))
	b.judgeThrough("box", node.Hosting{Server: server1}, t0.Add(2*time.Second), t0.Add(42*time.Second))
	b.Apply(onBox(notAnsweringSince(t0.Add(50*time.Second)), r), t0.Add(50*time.Second))
	b.Apply(onBox(answering, r), t0.Add(80*time.Second))
	b.judgeThrough("box", node.Hosting{Server: server1}, t0.Add(80*time.Second), t0.Add(109*time.Second))
	if n := len(b.Unexited()); n != 0 {
		t.Errorf("on a host silent for 30 s, 69 s of it heard: %d late, want none", n)
	}
	b.JudgeOn("box", node.Hosting{Server: server1}, t0.Add(110*time.Second))
	if n := len(b.Unexited()); n != 1 {
		t.Errorf("on a host silent for 30 s, 70 s of it heard: %d late, want it", n)
	}
}

// Only a host that nothing is heard of may be asleep: one that answers is awake,
// also while it can't list its Claude, and the wait for a process there ends.
func TestAnExitIsLateOnAHostThatAnswers(t *testing.T) {
	unlisted := answering
	unlisted.Harnesses, unlisted.Stale, unlisted.StaleIn = []string{"claude"}, true, []string{"claude"}
	const named = "you dropped it · its Claude hasn't exited: kill -9 42 on box"
	ended := t0.Add(time.Second)
	for _, tt := range []struct {
		name string
		box  node.Host
		late bool
		// left is what Archived says 70 s on, and then with nothing found of the
		// process by itself.
		left, gone string
	}{
		{"silent", notAnsweringSince(ended), false, "you dropped it · its Claude may still run: box isn't answering", ""},
		{"answering without a listing", unlisted, true, named, "you dropped it · its Claude may still run: attn can't see Claude on box now"},
		{"answering with one", answering, true, named, leftOpen},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true}
			f.restart()
			r := f.onBox(t)
			id := AgentID("box", r.Key)
			// poll is one of the daemon's: it judges the runs of a host that answers.
			poll := func(box node.Host, at time.Time) {
				f.Apply(onBox(box, r), at)
				if box.Answering {
					f.JudgeOn("box", node.Hosting{Server: server1}, at)
				}
			}
			for at := ended; at.Before(ended.Add(exitWait)); at = at.Add(5 * time.Second) {
				poll(tt.box, at)
				if n := len(f.Unexited()); n != 0 {
					t.Fatalf("%s after its end: %d late, want none yet", at.Sub(ended), n)
				}
			}
			at := ended.Add(exitWait)
			poll(tt.box, at)
			if n := len(f.lookAtUnexited(false, nil)); (n == 1) != tt.late {
				t.Errorf("70 s after its end: %d late, want late %v", n, tt.late)
			}
			f.wantLeft("70 s after its end", id, tt.left)
			if tt.gone != "" {
				f.lookAtUnexited(true, nil)
				f.wantLeft("the process seen gone", id, tt.gone)
			}
		})
	}
}

// What a host slept doesn't count toward the wait, however soon after it its
// view is one to judge by: what it was awake before and since does.
func TestAHostsSleepIsNoTimeToExit(t *testing.T) {
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true}
	f.restart()
	r := f.onBox(t)
	stale := answering
	stale.Harnesses, stale.Stale, stale.StaleIn = []string{"claude"}, true, []string{"claude"}
	at := t0.Add(time.Second)
	poll := func(box node.Host, d time.Duration) {
		at = at.Add(d)
		f.Apply(onBox(box, r), at)
		if box.Answering {
			f.JudgeOn("box", node.Hosting{Server: server1}, at)
		}
	}
	poll(answering, 0)
	poll(answering, 15*time.Second)
	// Its stream drops, then it wakes, its view too old for a while.
	poll(notAnsweringSince(at), 10*time.Second)
	poll(stale, 20*time.Second)
	poll(stale, 15*time.Second)
	// It sleeps again, its stream up: no look at it is answered meanwhile.
	poll(stale, 8*time.Hour)
	poll(stale, 15*time.Second)
	poll(answering, 15*time.Second)
	if n := len(f.Unexited()); n != 0 {
		t.Errorf("60 s awake: %d late, want none", n)
	}
	poll(answering, 10*time.Second)
	if n := len(f.Unexited()); n != 1 {
		t.Errorf("70 s awake: %d late, want it", n)
	}
}

// onBox has attn end a Claude it runs on box, and returns its run.
func (f *fixture) onBox(t *testing.T) node.Run {
	t.Helper()
	runID := node.OnHost("box", theRun)
	if err := f.BeginHosted(node.RunSpec{ID: runID, Harness: "claude", Dir: "/home/me/x"}, t0); err != nil {
		t.Fatal(err)
	}
	r := hosted(run(node.OnHost("box", "pid:42:1"), model.ActivityNeedsYou, model.BecauseTurnDone), runID)
	r.Host, r.PID, r.StartedAt = "box", 42, t0
	f.Apply(onBox(answering, r), t0)
	f.JudgeOn("box", node.Hosting{Server: server1, Runs: []string{runID}}, t0)
	if _, err := f.Act(AgentID("box", r.Key), model.ActionDrop, model.ActionRequest{}, nextKey(), t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	return r
}

// A daemon started since, while the host of a Claude attn ended is silent, can't
// tell whether that has exited, as it says, so u waits for the host. One on a
// host that answers, or that attn left running, u brings back as ever.
func TestResumeWaitsForASilentHostAfterARestart(t *testing.T) {
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true}
	f.restart()
	r := f.onBox(t)
	id := AgentID("box", r.Key)
	f.restart()
	at := t0.Add(time.Hour)
	f.Apply(onBox(notAnsweringSince(at)), at)
	f.wantSaid("silent", id, at, "you dropped it · its Claude may still run: box isn't answering",
		"attn ended its Claude as you archived it, and can't tell whether it has exited: box isn't answering; resume it once it does")
	if got := f.intentOf(id); got != model.IntentDropped {
		t.Errorf("u refused: %s, want it dropped as it was", got)
	}
	f.Apply(onBox(answering), at.Add(time.Minute))
	f.JudgeOn("box", node.Hosting{Server: server1}, at.Add(time.Minute))
	if _, _, err := f.BeginResume(id, nextKey(), at.Add(time.Minute)); err != nil {
		t.Errorf("the host answers, its Claude gone: u says %v, want it resumed", err)
	}

	g := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true}
	g.restart()
	runID := node.OnHost("box", theRun)
	if err := g.BeginHosted(node.RunSpec{ID: runID, Harness: "claude", Dir: "/home/me/x"}, t0); err != nil {
		t.Fatal(err)
	}
	g.Apply(onBox(answering, r), t0)
	g.JudgeOn("box", node.Hosting{Server: server1, Runs: []string{runID}}, t0)
	if _, err := g.Act(id, model.ActionDrop, model.ActionRequest{Process: model.ProcessKeep}, nextKey(), t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	g.restart()
	g.Apply(onBox(notAnsweringSince(at)), at)
	if _, err := g.Act(id, model.ActionResume, model.ActionRequest{}, nextKey(), at); err != nil {
		t.Errorf("one left running, its host silent: u says %v, want it back on the board", err)
	}
}

// A later daemon waits again, then names the process it reads in attn.db that
// attn ended; no other, though it is the agent's and began in time to be it.
func TestNotExitedAfterARestart(t *testing.T) {
	for _, tt := range []struct {
		name, key     string
		left, refused string
	}{
		{
			"the one attn ended", "pid:42:1", "you dropped it · its Claude hasn't exited: kill -9 42",
			"attn ended its Claude as you archived it, but it hasn't exited; to end it, run this in a terminal: kill -9 42",
		},
		{"another of the agent's", "pid:43:1", "you dropped it · its Claude hasn't exited", "attn ended its Claude" + unknownWhich},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, r := hostingFixture(t)
			id, late := f.outlive(snapshot().Health, r, "local")
			f.restart()
			r.Key, r.RunID, r.StartedAt = tt.key, "", t0
			again := late.Add(time.Minute)
			f.Apply(snapshot(r), again)
			f.JudgeHosting(node.Hosting{Server: server1}, again)
			f.lookAtUnexited(false, nil)
			f.wantSaid("just started", id, again, leftOpen, stillClaude)
			f.judgeThrough("local", node.Hosting{Server: server1}, again, again.Add(exitWait-time.Second))
			f.lookAtUnexited(false, nil)
			f.wantSaid("within the whole wait it has again", id, again, leftOpen, stillClaude)
			again = again.Add(exitWait)
			f.JudgeHosting(node.Hosting{Server: server1}, again)
			f.lookAtUnexited(false, nil)
			f.wantSaid("past its wait", id, again, tt.left, tt.refused)
		})
	}
}

// What the answer to an action says is kept, to be given again: it never names
// a process, nor do the board's agents.
func TestNotExitedIsKeptInNoAnswer(t *testing.T) {
	f, r := hostingFixture(t)
	id, late := f.outlive(snapshot().Health, r, "local")
	f.lookAtUnexited(false, nil)
	res, err := f.Act(id, model.ActionDone, model.ActionRequest{}, nextKey(), late)
	if err != nil || res.Agent.Left == nil || res.Agent.Left.NotExited != nil {
		t.Errorf("done of it: %+v, %v; want how it left alone", res.Agent.Left, err)
	}
	if a, ok := f.agentByID(id); !ok || a.Left == nil || a.Left.NotExited != nil {
		t.Errorf("listed: %+v, %v; want how it left alone", a.Left, ok)
	}
}

// One archived and left running, then ended by the same action again, which
// writes no event of its own, is named after a restart too.
func TestNotExitedAfterARestartOnceLeftRunning(t *testing.T) {
	f, r := hostingFixture(t)
	id := AgentID("local", r.Key)
	f.act(r.Key, model.ActionDrop, model.ActionRequest{Process: model.ProcessKeep}, t0.Add(time.Second))
	if res := f.act(r.Key, model.ActionDrop, model.ActionRequest{Process: model.ProcessEnd}, t0.Add(2*time.Second)); res.Change != 0 || res.Ending != theRun {
		t.Fatalf("drop, end, of one dropped already: %+v; want nothing changed but its Claude ending", res)
	}
	if events := f.rec.eventsOf(id, store.EventIntent); len(events) != 1 {
		t.Fatalf("%d intent events, want the first's alone", len(events))
	}
	f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(3*time.Second))
	f.restart()
	r.RunID, r.StartedAt = "", t0
	f.Apply(snapshot(r), t0.Add(time.Minute))
	f.judgeThrough("local", node.Hosting{Server: server1}, t0.Add(time.Minute), t0.Add(time.Minute+exitWait))
	f.lookAtUnexited(false, nil)
	f.wantSaid("past its wait", id, t0.Add(time.Minute+exitWait), "you dropped it · its Claude hasn't exited: kill -9 42",
		"attn ended its Claude as you archived it, but it hasn't exited; to end it, run this in a terminal: kill -9 42")
}

// One you left running is never one attn ended.
func TestLeftRunningIsNotOneThatHasntExited(t *testing.T) {
	f, _ := hostingFixture(t)
	f.act("pid:42:1", model.ActionDrop, model.ActionRequest{Process: model.ProcessKeep}, t0.Add(time.Second))
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{theRun}}, t0.Add(2*exitWait))
	d, err := f.Agent(AgentID("local", "pid:42:1"))
	if err != nil || d.Agent.LeftWords() != leftOpen || len(f.Unexited()) != 0 {
		t.Errorf("%q, %v, %d to look at; want %q", d.Agent.LeftWords(), err, len(f.Unexited()), leftOpen)
	}
	if events := f.rec.eventsOf(AgentID("local", "pid:42:1"), store.EventIntent); len(events) != 1 {
		t.Errorf("%d intent events, want 1", len(events))
	}
}
