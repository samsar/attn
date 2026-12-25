package state

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// attn starts none of a harness it only watches, so one that ended is yours to
// pick up, and nothing is recorded of a resume it refuses.
func TestAWatchedOneIsYoursToPickUp(t *testing.T) {
	known := model.Harnesses
	t.Cleanup(func() { model.Harnesses = known })
	model.Harnesses = append(slices.Clip(known), model.HarnessWords{ID: "third", Word: "Third", Command: "third", Resume: "--open", Facts: model.HarnessFacts{Polled: true, Watched: true}})
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true, harnesses: []node.HarnessInfo{
		{ID: "claude", Name: "Claude Code", Capabilities: []string{"hooks", "transcripts", "restart", "move", "reply"}},
		{ID: "third", Name: "Third", Capabilities: []string{"hooks", "versions"}},
	}}
	f.restart()
	health := node.Health{Interval: 15 * time.Second, Harnesses: []node.HarnessHealth{
		{Harness: "claude", LastAttempt: t0, LastSuccess: t0, Version: "2.1.304"},
		{Harness: "third", LastAttempt: t0, LastSuccess: t0, Version: "1.6.4"},
	}}
	const conversation = "00000000-0000-4000-8000-0000000000a6"
	r := run("pid:77:1", model.ActivityNeedsYou, model.BecauseTurnDone)
	r.Harness, r.Cwd, r.Conversation = "third", "/Users/test/projects/x", node.Conversation{SessionID: conversation}
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: health}, t0)
	id := AgentID("local", r.Key)
	f.act(r.Key, model.ActionPark, model.ActionRequest{}, t0.Add(time.Second))
	f.Apply(node.Snapshot{Exits: map[string]model.Exit{r.Key: model.ExitClosed}, Health: health}, t0.Add(2*time.Second))
	a, ok := f.find(r.Key)
	if !ok || a.Activity != model.ActivityEnded || slices.Contains(a.Actions, model.ActionResume) {
		t.Errorf("ended: %+v, %v; want no resume offered", a, ok)
	}
	const want = "its process has ended, and attn can't start Third here; to pick it up, run this in a terminal: " +
		"cd /Users/test/projects/x && third --open " + conversation
	if _, started, err := f.BeginResume(id, nextKey(), t0.Add(3*time.Second)); started || !errors.Is(err, ErrEnded) || err.Error() != want {
		t.Errorf("resume: %v, %v\nwant %s", started, err, want)
	}
	if a := f.agent(r.Key); a.Intent != model.IntentPaused {
		t.Errorf("a refused resume left it %s", a.Intent)
	}
}

var agyObserved = node.Health{Interval: 15 * time.Second, Harnesses: []node.HarnessHealth{
	{Harness: "claude", LastAttempt: t0, LastSuccess: t0, Version: "2.1.304"},
	{Harness: model.HarnessAntigravity, LastAttempt: t0, LastSuccess: t0, Version: "1.6.4"},
}}

// agyRun is an agy attn hosts as run id, on conversation session ("" for none yet),
// in process pid.
func agyRun(id string, pid int, session string, a model.Activity, b model.Because) node.Run {
	r := run(fmt.Sprintf("pid:%d:1", pid), a, b)
	r.Harness, r.RunID, r.PID, r.Terminal, r.Cwd = model.HarnessAntigravity, id, pid, model.TerminalTmux, "/Users/test/projects/x"
	r.Name, r.Conversation = "", node.Conversation{SessionID: session}
	return r
}

// lostAgy is a state with an agy on conversation session, lost with attn's tmux, its
// agent, and its starting resume.
func lostAgy(t *testing.T, session string) (f *fixture, id string, res Resume) {
	t.Helper()
	f, ids, resumes := lostAgys(t, session)
	if len(resumes) != 1 {
		t.Fatalf("lost: %+v, want it brought back", resumes)
	}
	return f, ids[0], resumes[0]
}

// lostAgys is a state with an agy on each of sessions, all lost with attn's tmux, their
// agents, and the resumes starting.
func lostAgys(t *testing.T, sessions ...string) (f *fixture, ids []string, resumes []Resume) {
	t.Helper()
	f = &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true, harnesses: []node.HarnessInfo{
		{ID: "claude", Name: "Claude Code", Capabilities: []string{"hooks", "transcripts", "restart", "move", "reply"}},
		{ID: model.HarnessAntigravity, Name: "Antigravity", Capabilities: []string{"hooks", "transcripts", "arguments", "versions"}},
	}}
	f.restart()
	runs, hosted := make([]node.Run, len(sessions)), make([]string, len(sessions))
	for i, session := range sessions {
		id := fmt.Sprintf("r-%012d", i+1)
		if err := f.BeginHosted(node.RunSpec{ID: id, Harness: model.HarnessAntigravity, Dir: "/Users/test/projects/x", Args: []string{"--sandbox"}}, t0); err != nil {
			t.Fatal(err)
		}
		hosted[i] = id
		runs[i] = agyRun(id, 900+i, session, model.ActivityNeedsYou, model.BecauseTurnDone)
		runs[i].Name = fmt.Sprintf("agy %d", i+1)
	}
	f.Apply(node.Snapshot{Runs: runs, Health: agyObserved}, t0.Add(time.Second))
	for _, r := range runs {
		ids = append(ids, f.agent(r.Key).ID)
	}
	f.JudgeHosting(node.Hosting{Server: server1, Runs: hosted}, t0.Add(time.Second))
	f.Apply(node.Snapshot{Health: agyObserved}, t0.Add(2*time.Second))
	return f, ids, f.JudgeHosting(node.Hosting{}, t0.Add(3*time.Second)).Resumes
}

// An agy lost before attn saw a conversation there comes back as the same agent, on
// the conversation it had after all, or afresh. Its card says what attn can't know,
// which is never lost with a daemon that stops meanwhile.
func TestAnAgyLostWithNoConversation(t *testing.T) {
	const had = "00000000-0000-4000-8000-0000000000a7"
	for _, tt := range []struct {
		name     string
		recalled node.Recalled
		err      error
		session  string
		detail   string
		event    string // after how it is back
	}{
		{name: "it had one", recalled: node.Recalled{Session: had}, session: had, detail: "resumed after a restart", event: "resumed its conversation there"},
		{name: "it had one, begun by its first prompt", recalled: node.Recalled{Session: had, Prompted: true}, session: had, detail: "resumed after a restart", event: "resumed its conversation there"},
		{name: "none, but a first prompt was given", recalled: node.Recalled{Prompted: true}, detail: "its first prompt may have been sent: look before you send it again", event: "started it again there; it had no conversation yet, and its first prompt may have been sent: look before you send it again"},
		{name: "none", detail: "started again after a restart", event: "started it again there; it had no conversation yet"},
		{name: "attn can't tell", err: errors.New("no log"), detail: "started again; attn couldn't tell whether it had a conversation", event: "started it again there; attn couldn't tell whether it had a conversation"},
		{name: "attn can't tell, and a first prompt was given", recalled: node.Recalled{Prompted: true}, err: errors.New("no log"), detail: "started again; attn couldn't tell whether it had a conversation, and its first prompt may have been sent: look before you send it again", event: "started it again there; attn couldn't tell whether it had a conversation, and its first prompt may have been sent: look before you send it again"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, id, res := lostAgy(t, "")
			if res.Session != "" || res.Lost != "pid:900:1" || !res.Op.Fresh || res.Begun || !slices.Equal(res.Args, []string{"--sandbox"}) {
				t.Fatalf("its resume: %+v", res)
			}
			f.ResumeRecalled(res.Op.ID, tt.recalled, tt.err, t0.Add(4*time.Second))
			if op, err := f.Operation(res.Op.ID); err != nil || op.Fresh != (tt.session == "") || op.Detail != tt.detail || op.State != model.OperationStarting {
				t.Errorf("its resume, once looked for: %+v, %v", op, err)
			}
			if a := f.byID(id); a.SessionID != tt.session {
				t.Errorf("its conversation: %q, want %q", a.SessionID, tt.session)
			}
			if strings.Contains(f.logs.String(), had) {
				t.Errorf("the log names the conversation:\n%s", f.logs.String())
			}

			f.restart()
			f.Apply(node.Snapshot{Health: agyObserved}, t0.Add(5*time.Second))
			left := f.OpenResumes(t0.Add(5 * time.Second))
			if len(left) != 1 || left[0].Session != tt.session || left[0].Op.Fresh != (tt.session == "") || (left[0].Lost == "pid:900:1") != (tt.session == "") {
				t.Fatalf("left to the next daemon: %+v", left)
			}
			if tt.session == "" { // it looks again
				f.ResumeRecalled(res.Op.ID, tt.recalled, tt.err, t0.Add(5*time.Second))
			}
			f.ResumeAfresh(res.Op.ID, tt.session == "", t0.Add(5*time.Second))
			if never := strings.Contains(f.logs.String(), "its conversation never began"); never != (tt.session == "" && tt.err == nil) {
				t.Errorf("the log says that its conversation never began: %t\n%s", never, f.logs.String())
			}
			back := agyRun(res.Op.Run, 901, tt.session, model.ActivityNeedsYou, model.BecauseTurnDone)
			f.Apply(node.Snapshot{Runs: []node.Run{back}, Health: agyObserved}, t0.Add(6*time.Second))
			f.ResumeStarted(res.Op.ID, t0.Add(6*time.Second))
			if a := f.byID(id); a.RunID != res.Op.Run || a.SessionID != tt.session || a.Detail != tt.detail || a.State != model.StateNeedsYou {
				t.Errorf("back: %+v, want it to say %q", a, tt.detail)
			}
			if e := f.rec.eventsOf(id, store.EventResumed); len(e) != 1 || summary(e[0], model.HarnessAntigravity) != "attn's tmux had stopped: attn "+tt.event {
				t.Errorf("its event: %+v, want it to say %q", e, tt.event)
			}
			if n := len(f.Agents().Agents); n != 1 {
				t.Errorf("%d agents, want the one", n)
			}
		})
	}
}

// The event of a resume says what the agent's card did: every note there is, alone and
// with what a start couldn't give it.
func TestTheWordsOfAResume(t *testing.T) {
	const check, prompt = "check its model", "its first prompt may have been sent: look before you send it again"
	for _, tt := range []struct {
		note  string
		fresh bool
		want  string
	}{
		{"", false, "resumed its conversation"},
		{noteRestarted, false, "resumed its conversation"},
		{noteCutShort, false, "resumed its conversation; its turn was cut short"},
		{check, false, "resumed its conversation; check its model"},
		{noteRestarted + "; " + check, false, "resumed its conversation; check its model"},
		{noteCutShort + "; " + check, false, "resumed its conversation; its turn was cut short; check its model"},
		{"", true, "started it again; it had no conversation yet"},
		{noteStartedAgain, true, "started it again; it had no conversation yet"},
		{notePrompted, true, "started it again; it had no conversation yet, and " + prompt},
		{noteCantTell, true, "started it again; attn couldn't tell whether it had a conversation"},
		{noteNeither, true, "started it again; attn couldn't tell whether it had a conversation, and " + prompt},
	} {
		did, more, _ := strings.Cut(tt.want, ";")
		if more != "" {
			more = ";" + more
		}
		for restart, want := range map[bool]string{true: "attn's tmux had stopped: attn " + did + " there" + more, false: "you brought it back: attn " + did + " in attn's tmux" + more} {
			if got := resumeWords(store.EventResumed, resumePayload{Restart: restart, Fresh: tt.fresh, Note: tt.note}); got != want {
				t.Errorf("%q, after a restart %t:\n%q\nwant\n%q", tt.note, restart, got, want)
			}
		}
	}
}

// An agy with a conversation is resumed, never started afresh, also where attn saw
// nothing begin there: after a loss, by the next daemon, and by u.
func TestAnAgyWithAConversationIsResumed(t *testing.T) {
	const had = "00000000-0000-4000-8000-0000000000a7"
	f, id, res := lostAgy(t, had)
	if f.begunOf("pid:900:1") {
		t.Fatal("attn saw it begin: this tests nothing")
	}
	if res.Session != had || res.Op.Fresh || !res.Begun || res.Lost != "" || res.Op.Detail != "resumed after a restart" {
		t.Errorf("lost: %+v", res)
	}
	f.restart()
	f.Apply(node.Snapshot{Health: agyObserved}, t0.Add(4*time.Second))
	if left := f.OpenResumes(t0.Add(4 * time.Second)); len(left) != 1 || left[0].Session != had || left[0].Op.Fresh || !left[0].Begun {
		t.Errorf("left to the next daemon: %+v", left)
	}

	f.ResumeFailed(res.Op.ID, Reason{Cause: "test", Text: "no"}, t0.Add(5*time.Second))
	u, started, err := f.BeginResume(id, "k-u", t0.Add(6*time.Second))
	if err != nil || !started || u.Session != had || u.Op.Fresh || !u.Begun {
		t.Errorf("u: %+v, %v, %v", u, started, err)
	}
}

// Where attn saw no process of the run that was lost, that of an earlier one isn't
// looked at in its place, nor by a daemon that finds the resume left.
func TestAnAgyLostBeforeAttnSawIt(t *testing.T) {
	f, _, res := lostAgy(t, "")
	f.ResumeRecalled(res.Op.ID, node.Recalled{}, nil, t0.Add(4*time.Second))
	f.ResumeStarted(res.Op.ID, t0.Add(4*time.Second))
	f.JudgeHosting(node.Hosting{Server: server2, Runs: []string{res.Op.Run}}, t0.Add(4*time.Second))
	f.Apply(node.Snapshot{Health: agyObserved}, t0.Add(5*time.Second))
	j := f.JudgeHosting(node.Hosting{}, t0.Add(6*time.Second))
	if len(j.Resumes) != 1 || j.Resumes[0].Lost != "" {
		t.Errorf("lost again, never seen: %+v; want one resume, with no process named", j.Resumes)
	}
	f.restart()
	f.Apply(node.Snapshot{Health: agyObserved}, t0.Add(7*time.Second))
	if left := f.OpenResumes(t0.Add(7 * time.Second)); len(left) != 1 || left[0].Lost != "" {
		t.Errorf("left to the next daemon: %+v; want one resume, with no process named", left)
	}
}

// The run that was lost is looked at too where attn.db had no record of its start, and
// attn made one as it saw the run: what tells it from an earlier one is when attn first
// saw each, never when its process began.
func TestAnAgyLostWhoseStartAttnHadNoRecordOf(t *testing.T) {
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true, harnesses: []node.HarnessInfo{
		{ID: model.HarnessAntigravity, Name: "Antigravity", Capabilities: []string{"hooks", "transcripts", "arguments", "versions"}},
	}}
	f.restart()
	const hosted = "r-000000000001"
	r := agyRun(hosted, 900, "", model.ActivityNeedsYou, model.BecauseTurnDone)
	r.StartedAt = t0.Add(-time.Hour)
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: agyObserved}, t0)
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{hosted}}, t0)
	f.Apply(node.Snapshot{Health: agyObserved}, t0.Add(time.Second))
	if j := f.JudgeHosting(node.Hosting{}, t0.Add(2*time.Second)); len(j.Resumes) != 1 || j.Resumes[0].Lost != r.Key {
		t.Errorf("lost: %+v, want its process named", j.Resumes)
	}
}

// onX is the conversation two agys come to in the tests below.
const (
	onX = "00000000-0000-4000-8000-0000000000a7"
	onY = "00000000-0000-4000-8000-0000000000b8"
)

// takenBy1 and takenBy2 are what the card of one says that isn't brought back on it, as
// the other of lostAgys's agents is there.
const (
	takenBy1 = "its conversation runs already, as another agent: “agy 1”"
	takenBy2 = "its conversation runs already, as another agent: “agy 2”"
)

// resumeOf is the one of resumes that brings agent id back.
func resumeOf(t *testing.T, resumes []Resume, id string) Resume {
	t.Helper()
	for _, r := range resumes {
		if r.Op.Agent == id {
			return r
		}
	}
	t.Fatalf("no resume of %s among %+v", id, resumes)
	return Resume{}
}

// back has the run of res show on conversation session, in process pid.
func (f *fixture) back(res Resume, pid int, session string, at time.Time) node.Run {
	f.t.Helper()
	r := agyRun(res.Op.Run, pid, session, model.ActivityNeedsYou, model.BecauseTurnDone)
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: agyObserved}, at)
	f.ResumeStarted(res.Op.ID, at)
	return r
}

// refusedU has u refused on agent id for the reason why, which gives no command.
func (f *fixture) refusedU(id, why string, at time.Time) {
	f.t.Helper()
	if _, started, err := f.BeginResume(id, nextKey(), at); started || !errors.Is(err, ErrCantResume) || err.Error() != why {
		f.t.Errorf("u: %v, %v; want it refused: %s", started, err, why)
	}
}

// Two agys on record as on one conversation, lost at once: one is brought back, and the
// other's card names it. u on that one is refused, as long as the first is on its way
// back or runs, and not once it couldn't be.
func TestTwoAgysOnRecordOnOneConversation(t *testing.T) {
	f, ids, resumes := lostAgys(t, onX, onX)
	if len(resumes) != 1 {
		t.Fatalf("resumes %+v, want one", resumes)
	}
	first, other, why := ids[0], ids[1], takenBy1
	if resumes[0].Op.Agent == other {
		first, other, why = other, first, takenBy2
	}
	if a := f.byID(other); a.Detail != "couldn't resume: "+why || a.State != model.StateNeedsYou {
		t.Errorf("the other's card: %s, %q; want %q", a.State, a.Detail, why)
	}
	f.refusedU(other, why, t0.Add(4*time.Second))
	f.back(resumes[0], 950, onX, t0.Add(5*time.Second))
	f.refusedU(other, "its conversation runs already, as another agent: “"+f.byID(first).Title+"”", t0.Add(6*time.Second))
	f.Apply(node.Snapshot{Health: agyObserved}, t0.Add(7*time.Second))
	f.JudgeHosting(node.Hosting{Server: server2}, t0.Add(8*time.Second))
	if _, started, err := f.BeginResume(other, nextKey(), t0.Add(9*time.Second)); err != nil || !started {
		t.Errorf("u once the first has ended: %v, %v", started, err)
	}
}

// An agy lost while another runs on its conversation, in a terminal of yours, isn't
// brought back beside it, and its card names that one.
func TestAnAgyLostWhileAnotherRunsOnItsConversation(t *testing.T) {
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true, harnesses: []node.HarnessInfo{
		{ID: model.HarnessAntigravity, Name: "Antigravity", Capabilities: []string{"hooks", "transcripts", "arguments", "versions"}},
	}}
	f.restart()
	lost := agyRun("r-000000000001", 900, onX, model.ActivityNeedsYou, model.BecauseTurnDone)
	yours := agyRun("", 901, onX, model.ActivityRunning, "")
	yours.Name, yours.Terminal = "yours", model.TerminalGhostty
	f.Apply(node.Snapshot{Runs: []node.Run{lost}, Health: agyObserved}, t0)
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{lost.RunID}}, t0)
	id := f.agent(lost.Key).ID
	f.Apply(node.Snapshot{Runs: []node.Run{lost, yours}, Health: agyObserved}, t0.Add(time.Second))
	other := f.agent(yours.Key)
	if other.ID == id || other.SessionID != onX {
		t.Fatalf("yours is agent %s, on %q; want one of its own, on the same", other.ID, other.SessionID)
	}
	f.Apply(node.Snapshot{Runs: []node.Run{yours}, Health: agyObserved}, t0.Add(2*time.Second))
	if j := f.JudgeHosting(node.Hosting{}, t0.Add(3*time.Second)); len(j.Resumes) != 0 {
		t.Errorf("resumes %+v, want none", j.Resumes)
	}
	why := "its conversation runs already, as another agent: “" + other.Title + "”"
	if a := f.byID(id); a.Detail != "couldn't resume: "+why || a.State != model.StateNeedsYou {
		t.Errorf("its card: %s, %q; want %q", a.State, a.Detail, why)
	}
	f.refusedU(id, why, t0.Add(4*time.Second))
}

// An agy whose lost run was on a conversation that is another's gets it only if nothing
// runs on it, or is brought back on it; and u on either never brings back both.
func TestAnAgyRecalledOntoAnothersConversation(t *testing.T) {
	for _, order := range [][]string{{onX, ""}, {"", onX}} {
		on, none, why := 0, 1, takenBy1
		if order[0] == "" {
			on, none, why = 1, 0, takenBy2
		}
		for _, tt := range []struct {
			name  string
			first func(f *fixture, other Resume)
			taken bool
		}{
			{"being brought back", func(*fixture, Resume) {}, true},
			{"started, and not seen yet", func(f *fixture, other Resume) { f.ResumeStarted(other.Op.ID, t0.Add(4*time.Second)) }, true},
			{"running", func(f *fixture, other Resume) { f.back(other, 950, onX, t0.Add(4*time.Second)) }, true},
			{"left to the next daemon", func(f *fixture, _ Resume) {
				f.restart()
				f.Apply(node.Snapshot{Health: agyObserved}, t0.Add(4*time.Second))
				if left := f.OpenResumes(t0.Add(4 * time.Second)); len(left) != 2 {
					f.t.Errorf("left to the next daemon: %+v, want both", left)
				}
			}, true},
			{"failed", func(f *fixture, other Resume) {
				f.ResumeFailed(other.Op.ID, Reason{Cause: "test", Text: "no"}, t0.Add(4*time.Second))
			}, false},
		} {
			t.Run(fmt.Sprintf("the one %d, %s", on+1, tt.name), func(t *testing.T) {
				f, ids, resumes := lostAgys(t, order...)
				res, why := resumeOf(t, resumes, ids[none]), why
				tt.first(f, resumeOf(t, resumes, ids[on]))
				if tt.name == "running" {
					why = "its conversation runs already, as another agent: “" + f.byID(ids[on]).Title + "”"
				}
				got := f.ResumeRecalled(res.Op.ID, node.Recalled{Session: onX}, nil, t0.Add(5*time.Second))
				if !tt.taken {
					if got != (Reason{}) || f.byID(ids[none]).SessionID != onX {
						t.Fatalf("recalled: %+v, on %q; want it to have the conversation", got, f.byID(ids[none]).SessionID)
					}
					f.refusedU(ids[on], "its conversation runs already, as another agent: “"+f.byID(ids[none]).Title+"”", t0.Add(6*time.Second))
					return
				}
				if got.Text != why || got.Cause != CauseTaken {
					t.Fatalf("recalled: %+v, want %q", got, why)
				}
				f.ResumeFailed(res.Op.ID, got, t0.Add(5*time.Second))
				a := f.byID(ids[none])
				if a.SessionID != "" || a.Detail != "couldn't resume: "+why || slices.Contains(a.Actions, model.ActionResume) {
					t.Errorf("its card: on %q, %q, actions %q", a.SessionID, a.Detail, a.Actions)
				}
				if strings.Contains(f.logs.String(), onX) || strings.Contains(f.logs.String(), "“") {
					t.Errorf("the log names the conversation or the agent's title:\n%s", f.logs.String())
				}
			})
		}
	}
}

// A daemon that couldn't read, as it began, an agy whose resume was left to it asks for
// the claim on its conversation all the same once it can: where the other agent runs on
// it by then, none is brought back beside that.
func TestALeftResumeAsksForTheClaim(t *testing.T) {
	f, ids, resumes := lostAgys(t, onX, onX)
	res, other, pid, why := resumes[0], ids[1], 901, takenBy2
	if res.Op.Agent == other {
		other, pid, why = ids[0], 900, takenBy1
	}
	f.rec.failReads(res.Op.Agent, errors.New("disk I/O error"))
	f.restart()
	r := agyRun("", pid, onX, model.ActivityNeedsYou, model.BecauseTurnDone)
	r.Name = fmt.Sprintf("agy %d", pid-899)
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: agyObserved}, t0.Add(4*time.Second))
	if a := f.byID(other); a.PID != pid {
		t.Fatalf("the other: %+v, want it running on the conversation", a)
	}
	f.rec.find(res.Op.Agent)
	if left := f.OpenResumes(t0.Add(5 * time.Second)); len(left) != 0 {
		t.Errorf("left: %+v, want none beside the other", left)
	}
	if op, err := f.Operation(res.Op.ID); err != nil || op.State != model.OperationFailed || op.Detail != why {
		t.Errorf("the resume: %+v, %v; want it refused: %s", op, err, why)
	}
}

// A left resume whose agent attn.db has no more ends, and lets go what it might have
// claimed: another agy is refused while it is under way, and resumed from then on.
func TestALeftResumeOfNoAgentLetsGo(t *testing.T) {
	f, ids, resumes := lostAgys(t, onX, onX)
	res, other := resumes[0], ids[1]
	if res.Op.Agent == other {
		other = ids[0]
	}
	f.rec.lose(res.Op.Agent)
	f.restart()
	f.Apply(node.Snapshot{Health: agyObserved}, t0.Add(4*time.Second))
	if _, _, err := f.BeginResume(other, nextKey(), t0.Add(4*time.Second)); err == nil || !strings.Contains(err.Error(), whyMayRun) {
		t.Errorf("the other before: %v, want %q", err, whyMayRun)
	}
	if left := f.OpenResumes(t0.Add(5 * time.Second)); len(left) != 0 {
		t.Errorf("left: %+v, want none", left)
	}
	if got, started, err := f.BeginResume(other, nextKey(), t0.Add(6*time.Second)); err != nil || !started || got.Session != onX {
		t.Errorf("the other after: %+v, %v, %v; want it resumed", got, started, err)
	}
}

// Whatever ends the start of an agy lets its conversation go: a start that fails, one
// that runs out of time, whose run may still show and so keeps it until that is gone,
// and a daemon that stops in the middle, whose next one ends it. And an agy's own run,
// just ended, never keeps it from its conversation.
func TestAConversationIsLetGo(t *testing.T) {
	for _, tt := range []struct {
		name string
		ends func(f *fixture, res Resume, refused func(at time.Time))
	}{
		{"it fails", func(f *fixture, res Resume, _ func(time.Time)) {
			f.ResumeFailed(res.Op.ID, Reason{Cause: "test", Text: "no"}, t0.Add(6*time.Second))
		}},
		{"its run never shows", func(f *fixture, res Resume, refused func(time.Time)) {
			f.ResumeStarted(res.Op.ID, t0.Add(5*time.Second))
			f.JudgeHosting(node.Hosting{Server: server2, Runs: []string{res.Op.Run}}, t0.Add(5*time.Second))
			refused(t0.Add(5 * time.Second))
			f.JudgeHosting(node.Hosting{Server: server2}, t0.Add(6*time.Second))
		}},
		{"a daemon stops in the middle", func(f *fixture, _ Resume, refused func(time.Time)) {
			f.restart()
			f.Apply(node.Snapshot{Health: agyObserved}, t0.Add(5*time.Second))
			left := f.OpenResumes(t0.Add(5 * time.Second))
			if len(left) != 1 || left[0].Session != onX {
				f.t.Fatalf("left: %+v, want the one, on its conversation", left)
			}
			refused(t0.Add(5 * time.Second))
			f.ResumeFailed(left[0].Op.ID, Reason{Cause: "test", Text: "no"}, t0.Add(6*time.Second))
		}},
		{"a daemon stops in the middle, and the next can't read its agent at once", func(f *fixture, res Resume, refused func(time.Time)) {
			f.rec.failReads(res.Op.Agent, errors.New("disk I/O error"))
			f.restart()
			f.Apply(node.Snapshot{Health: agyObserved}, t0.Add(4*time.Second))
			if left := f.OpenResumes(t0.Add(4 * time.Second)); len(left) != 0 {
				f.t.Fatalf("left: %+v, want none yet", left)
			}
			f.refusedU(f.Agents().Agents[0].ID, whyMayRun, t0.Add(4*time.Second)) // the other: the one isn't on the board
			f.rec.find(res.Op.Agent)
			refused(t0.Add(4 * time.Second))
			left := f.OpenResumes(t0.Add(5 * time.Second))
			if len(left) != 1 || left[0].Session != onX {
				f.t.Fatalf("left: %+v, want the one, on its conversation", left)
			}
			f.ResumeFailed(left[0].Op.ID, Reason{Cause: "test", Text: "no"}, t0.Add(6*time.Second))
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, ids, resumes := lostAgys(t, onX, onX)
			other, why := ids[1], takenBy1
			if resumes[0].Op.Agent == other {
				other, why = ids[0], takenBy2
			}
			tt.ends(f, resumes[0], func(at time.Time) { f.refusedU(other, why, at) })
			res, started, err := f.BeginResume(other, nextKey(), t0.Add(7*time.Second))
			if err != nil || !started || res.Session != onX {
				t.Fatalf("u on the other, then: %+v, %v, %v", res, started, err)
			}
			f.back(res, 960, onX, t0.Add(8*time.Second))
			f.Apply(node.Snapshot{Health: agyObserved}, t0.Add(9*time.Second))
			f.JudgeHosting(node.Hosting{Server: server2}, t0.Add(9*time.Second))
			if _, started, err := f.BeginResume(other, nextKey(), t0.Add(10*time.Second)); err != nil || !started {
				t.Errorf("u on one whose own run has just ended: %v, %v", started, err)
			}
		})
	}
}

// Of two that come to one conversation at the same moment, one gets it, also where
// attn.db can't be written.
func TestTwoAgysAtOnceOnOneConversation(t *testing.T) {
	for _, failing := range []error{nil, errors.New("disk full")} {
		f, ids, resumes := lostAgys(t, "", "")
		f.rec.fail(failing)
		got := make([]Reason, len(ids))
		var wg sync.WaitGroup
		for i, id := range ids {
			res := resumeOf(t, resumes, id)
			wg.Go(func() { got[i] = f.ResumeRecalled(res.Op.ID, node.Recalled{Session: onX}, nil, t0.Add(4*time.Second)) })
		}
		wg.Wait()
		f.rec.fail(nil)
		if (got[0].Text == "") == (got[1].Text == "") {
			t.Errorf("recalled, with a write that fails with %v: %+v; want one of them on it", failing, got)
		}
	}

	f, ids, resumes := lostAgys(t, onX, onX)
	f.ResumeFailed(resumes[0].Op.ID, Reason{Cause: "test", Text: "no"}, t0.Add(4*time.Second))
	started := make([]bool, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		key := nextKey()
		wg.Go(func() { _, started[i], _ = f.BeginResume(id, key, t0.Add(5*time.Second)) })
	}
	wg.Wait()
	if started[0] == started[1] {
		t.Errorf("u on both at once started %v, want one", started)
	}
}

// attn neither moves an agy of yours nor restarts one it hosts: neither would ask whether
// another agent is on the conversation. Nothing is recorded of one it refuses.
func TestAnAgyIsNeitherMovedNorRestarted(t *testing.T) {
	f, ids, resumes := lostAgys(t, onX)
	hosted := f.back(resumes[0], 950, onX, t0.Add(4*time.Second))
	yours := agyRun("", 960, onY, model.ActivityNeedsYou, model.BecauseTurnDone)
	yours.Terminal = model.TerminalGhostty
	health := agyObserved
	health.Harnesses = slices.Clone(health.Harnesses)
	health.Harnesses[1].Version = "1.6.9"
	hosted.Version, yours.Version = "1.6.4", "1.6.4"
	f.Apply(node.Snapshot{Runs: []node.Run{hosted, yours}, Health: health}, t0.Add(5*time.Second))
	before := len(f.rec.events)
	for _, id := range []string{ids[0], f.agent(yours.Key).ID} {
		if op, taken, err := f.BeginMove(id, nextKey(), t0.Add(6*time.Second)); taken || !errors.Is(err, ErrCantMove) || err.Error() != "attn doesn't move Antigravity agents into its tmux yet" {
			t.Errorf("move: %+v, %v", op, err)
		}
		if op, taken, err := f.BeginRestart(id, model.RestartRequest{NoSave: true}, nextKey(), t0.Add(6*time.Second)); taken || !errors.Is(err, ErrCantRestart) || err.Error() != "attn doesn't restart Antigravity agents onto a new version yet" {
			t.Errorf("restart: %+v, %v", op, err)
		}
	}
	if ops, _ := f.RestartAll(model.RestartRequest{NoSave: true}, nextKey(), t0.Add(6*time.Second)); len(ops) != 0 {
		t.Errorf("a restart of all took %+v", ops)
	}
	if len(f.rec.events) != before {
		t.Errorf("recorded %+v", f.rec.events[before:])
	}
}

// The claim goes by the agent's own record, not by that of the run it is to start in: it
// is asked for where that run is unknown, and nothing starts where the agent's record
// can't be read.
func TestAnAgyRecalledWhoseRunIsUnknown(t *testing.T) {
	f, ids, resumes := lostAgys(t, onX, "")
	res := resumeOf(t, resumes, ids[1])
	f.mu.Lock()
	delete(f.hosted, res.Op.Run)
	f.mu.Unlock()
	if got := f.ResumeRecalled(res.Op.ID, node.Recalled{Session: onX}, nil, t0.Add(4*time.Second)); got.Cause != CauseTaken || got.Text != takenBy1 {
		t.Errorf("onto another's conversation: %+v, want %q", got, takenBy1)
	}

	f.mu.Lock()
	delete(f.agents, ids[1])
	f.mu.Unlock()
	f.rec.lose(ids[1])
	if got := f.ResumeRecalled(res.Op.ID, node.Recalled{Session: onY}, nil, t0.Add(5*time.Second)); got.Text != whyNoRecord {
		t.Errorf("its own record can't be read: %+v, want %q", got, whyNoRecord)
	}
	if a := f.byID(ids[0]); a.SessionID != onX || f.notes[ids[1]].text != "started again after a restart" {
		t.Errorf("it changed something: %q, its note %q", a.SessionID, f.notes[ids[1]].text)
	}
}

// An agent being brought back whose record can't be read may be on any conversation, so
// no agy is brought back beside it: not by u, nor by recovery, nor on the conversation
// its lost run had. Its card says to try again, and u works once the record can be read.
// An agent of a harness that isn't asked about is brought back meanwhile.
func TestAnAgyBesideAnAgentThatCantBeRead(t *testing.T) {
	const why = "its conversation may run already: attn couldn't read what it keeps of another agent it is bringing back; try again in a moment"
	unread := func(t *testing.T, f *fixture, id string) {
		t.Helper()
		f.mu.Lock()
		defer f.mu.Unlock()
		if !f.resumingNow(id) {
			t.Fatalf("%s isn't being brought back", id)
		}
		delete(f.agents, id) // as one you archive meanwhile
		f.rec.lose(id)
	}

	f, ids, resumes := lostAgys(t, onX, onY, "")
	other, none := resumeOf(t, resumes, ids[1]), resumeOf(t, resumes, ids[2])
	f.ResumeFailed(other.Op.ID, Reason{Cause: "test", Text: "no"}, t0.Add(4*time.Second))
	unread(t, f, ids[0])
	f.refusedU(ids[1], why, t0.Add(5*time.Second))
	if got := f.ResumeRecalled(none.Op.ID, node.Recalled{Session: onY}, nil, t0.Add(5*time.Second)); got.Cause != CauseTaken || got.Text != why {
		t.Errorf("recalled: %+v, want %q", got, why)
	}
	f.ResumeFailed(none.Op.ID, Reason{Cause: "test", Text: "no"}, t0.Add(5*time.Second))

	lost := agyRun("r-000000000009", 960, onY, model.ActivityNeedsYou, model.BecauseTurnDone)
	if err := f.BeginHosted(node.RunSpec{ID: lost.RunID, Harness: model.HarnessAntigravity, Dir: lost.Cwd}, t0.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	f.Apply(node.Snapshot{Runs: []node.Run{lost}, Health: agyObserved}, t0.Add(5*time.Second))
	f.JudgeHosting(node.Hosting{Server: server2, Runs: []string{lost.RunID}}, t0.Add(5*time.Second))
	f.Apply(node.Snapshot{Health: agyObserved}, t0.Add(6*time.Second))
	if j := f.JudgeHosting(node.Hosting{}, t0.Add(6*time.Second)); len(j.Resumes) != 0 || f.byID(ids[1]).Detail != "couldn't resume: "+why {
		t.Errorf("one lost meanwhile: resumes %+v, its card %q", j.Resumes, f.byID(ids[1]).Detail)
	}

	claude := run("pid:990:1", model.ActivityNeedsYou, model.BecauseTurnDone)
	f.Apply(node.Snapshot{Runs: []node.Run{claude}, Health: agyObserved}, t0.Add(6*time.Second))
	f.Apply(node.Snapshot{Health: agyObserved}, t0.Add(7*time.Second))
	if _, started, err := f.BeginResume(AgentID("local", claude.Key), nextKey(), t0.Add(8*time.Second)); err != nil || !started {
		t.Errorf("u on a Claude meanwhile: %v, %v", started, err)
	}

	f.rec.find(ids[0])
	if _, started, err := f.BeginResume(ids[1], nextKey(), t0.Add(9*time.Second)); err != nil || !started {
		t.Errorf("u once the record can be read: %v, %v", started, err)
	}
}

// The other harnesses' agents are brought back on a conversation of two as before.
func TestTwoOfAnotherHarnessOnOneConversation(t *testing.T) {
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true}
	f.restart()
	runs, hosted := make([]node.Run, 2), make([]string, 2)
	for i := range runs {
		id := fmt.Sprintf("r-%012d", i+1)
		if err := f.BeginHosted(node.RunSpec{ID: id, Harness: model.HarnessClaude, Dir: "/Users/test/projects/x"}, t0); err != nil {
			t.Fatal(err)
		}
		r := run(fmt.Sprintf("pid:%d:1", 900+i), model.ActivityNeedsYou, model.BecauseTurnDone)
		r.RunID, r.PID, r.Terminal = id, 900+i, model.TerminalTmux
		r.Conversation.SessionID = onX
		runs[i], hosted[i] = r, id
	}
	f.Apply(node.Snapshot{Runs: runs, Health: healthy}, t0.Add(time.Second))
	f.JudgeHosting(node.Hosting{Server: server1, Runs: hosted}, t0.Add(time.Second))
	f.Apply(node.Snapshot{Health: healthy}, t0.Add(2*time.Second))
	if j := f.JudgeHosting(node.Hosting{}, t0.Add(3*time.Second)); len(j.Resumes) != 2 {
		t.Errorf("resumes %+v, want both", j.Resumes)
	}
}
