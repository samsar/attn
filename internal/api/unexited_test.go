package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/awake/awaketest"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// pastExitWait is longer than the state lets a process attn ended take to
// exit.
const pastExitWait = 71 * time.Second

// outlive has the run attn ends outlive its hangup past that time: its session
// goes, its process stays.
func (f *fixture) outlive(t *testing.T) {
	t.Helper()
	for d := time.Duration(0); d < pastExitWait; d += 15 * time.Second {
		f.srv.opts.Now = func() time.Time { return testNow.Add(d) }
		f.srv.recover(t.Context())
	}
	f.srv.opts.Now = func() time.Time { return testNow.Add(pastExitWait) }
	f.srv.recover(t.Context())
}

// By the clock the daemon runs on, this Mac's sleep is no time to exit in: a
// process attn ended isn't late until the Mac has been awake for all of it.
func TestASleepIsNoTimeToExit(t *testing.T) {
	// As the daemon has it, which sets no Now; Slept panics at a time without a
	// monotonic reading.
	now := newFixture(t, func(o *Options) { o.Now = nil }).srv.opts.Now()
	const key = "pid:77:5000000"
	f, _ := hostingFixture(t, sqlitetest.Open(t), key)
	f.srv.opts.Now = func() time.Time { return now }
	if rec := f.post(t, key, model.ActionDone, "k-done", ""); rec.Code != http.StatusOK {
		t.Fatalf("done: %d %s", rec.Code, rec.Body)
	}
	f.srv.recover(t.Context())
	for range 4 {
		now = awaketest.Slept(now.Add(15*time.Second), 25*time.Second)
		f.srv.recover(t.Context())
	}
	if late := f.srv.opts.State.Unexited(); len(late) != 0 {
		t.Errorf("60 s awake, 100 s asleep: %+v late, want none", late)
	}
	now = now.Add(10 * time.Second)
	f.srv.recover(t.Context())
	if late := f.srv.opts.State.Unexited(); len(late) != 1 {
		t.Errorf("70 s awake: %+v late, want it", late)
	}
}

// says is what attn says of agent id, archived: in Archived, in its own view,
// and as it refuses to resume it.
func (f *fixture) says(t *testing.T, id, idempotency string) (archived, own, refused string) {
	t.Helper()
	v := decode[model.Archived](t, f.do(t, http.MethodGet, "/v1/views/archived", nil), "application/json")
	if len(v.Agents) != 1 {
		t.Fatalf("Archived: %+v, want it alone", v.Agents)
	}
	d := decode[model.AgentDetail](t, f.do(t, http.MethodGet, "/v1/agents/"+id, nil), "application/json")
	rec := f.send(t, http.MethodPost, "/v1/agents/"+id+"/actions/"+model.ActionResume, http.Header{"Idempotency-Key": {idempotency}}, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("resume: %d %s", rec.Code, rec.Body)
	}
	return v.Agents[0].LeftWords(), d.Agent.LeftWords(), decode[model.Problem](t, rec, "application/problem+json").Detail
}

// Each answer that names a process attn ended looks at it right before, by its
// pid and start time: one gone since the last poll, whose pid may be another
// process's by now, is named by none of them, nor is one that can't be looked
// at in time.
func TestAProcessIsLookedAtBeforeItIsNamed(t *testing.T) {
	const key = "pid:77:5000000"
	f, _ := hostingFixture(t, sqlitetest.Open(t), key)
	if rec := f.post(t, key, model.ActionDone, "k-done", ""); rec.Code != http.StatusOK {
		t.Fatalf("done: %d %s", rec.Code, rec.Body)
	}
	f.outlive(t)
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })

	const left, ending = "you marked it done · session still open", "attn is ending its Claude, as you archived it: try again in a moment"
	// A look that answers has time enough on a busy machine; one that never does
	// is given up on soon.
	const enough, short = 10 * time.Second, 50 * time.Millisecond
	process := node.ServerName(77, time.UnixMicro(5000000))
	for i, tt := range []struct {
		name          string
		limit         time.Duration
		gone          func(string) (bool, error)
		left, refused string
	}{
		{
			"running", enough, func(p string) (bool, error) { return p != process, nil }, "you marked it done · its Claude hasn't exited: kill -9 77",
			"attn ended its Claude as you archived it, but it hasn't exited; to end it, run this in a terminal: kill -9 77",
		},
		{"gone since the poll", enough, func(string) (bool, error) { return true, nil }, left, ending},
		{
			"its host slow to say", short, func(string) (bool, error) { <-hold; return false, nil },
			"you marked it done · its Claude may still run: attn can't look at its process now",
			"attn ended its Claude as you archived it, and can't tell whether it has exited: attn can't look at its process now; resume it once it can",
		},
	} {
		f.srv.opts.RefreshTimeout = tt.limit
		looks := make(chan struct{}, 10)
		f.node.mu.Lock()
		f.node.gone = func(p string) (bool, error) {
			looks <- struct{}{}
			gone := tt.gone
			f.node.mu.Unlock()
			defer f.node.mu.Lock()
			return gone(p)
		}
		f.node.mu.Unlock()
		archived, own, refused := f.says(t, state.AgentID("local", key), "k-resume-"+string(rune('a'+i)))
		if archived != tt.left || own != tt.left || refused != tt.refused {
			t.Errorf("%s:\n Archived %q\n its view %q\n want %q\n resume %q\n want %q", tt.name, archived, own, tt.left, refused, tt.refused)
		}
		for n := range 3 {
			select { // a look given up on may only begin now
			case <-looks:
			case <-time.After(enough):
				t.Fatalf("%s: looked %d times for 3 answers", tt.name, n)
			}
		}
		if n := len(looks); n != 0 {
			t.Errorf("%s: looked %d times for 3 answers", tt.name, 3+n)
		}
	}
}

// A process on a host is looked at by that host's node, whose pids are its own,
// and named with the host.
func TestAProcessOnAHostIsLookedAtThere(t *testing.T) {
	const key = "pid:77:5000000"
	run := state.RunID("k-box")
	box := newFakeNode()
	f := newFixture(t, func(o *Options) {
		o.Hosts = testFleet{local: o.Node, box: box}
		o.State = newTestState(t, sqlitetest.Open(t), func(so *state.Options) { so.Hosts = true })
		answeringHosts(o, "box")
	})
	r := onHost("box", key)
	r.Terminal, r.RunID = model.TerminalTmux, node.OnHost("box", run)
	if err := f.srv.opts.State.BeginHosted(node.RunSpec{ID: r.RunID, Harness: "claude", Dir: r.Cwd}, testNow); err != nil {
		t.Fatal(err)
	}
	f.node.set(r)
	f.srv.Sync()
	box.hosting = node.Hosting{Server: server1, Runs: []string{run}}
	f.srv.recover(t.Context())
	id := state.AgentID("box", node.OnHost("box", key))
	if rec := f.send(t, http.MethodPost, "/v1/agents/"+id+"/actions/"+model.ActionDone, http.Header{"Idempotency-Key": {"k-done"}}, ""); rec.Code != http.StatusOK {
		t.Fatalf("done: %d %s", rec.Code, rec.Body)
	}
	box.hosting = node.Hosting{Server: server1}
	f.outlive(t)

	process := node.ServerName(77, time.UnixMicro(5000000))
	f.node.gone = func(p string) (bool, error) {
		if p == process {
			t.Error("this machine's node was asked of a process of the box's")
		}
		return true, nil
	}
	box.gone = func(p string) (bool, error) { return p != process, nil }
	archived, own, refused := f.says(t, id, "k-resume")
	const left = "you marked it done · its Claude hasn't exited: kill -9 77 on box"
	if archived != left || own != left || refused != "attn ended its Claude as you archived it, but it hasn't exited; to end it, run this in a terminal on box: kill -9 77" {
		t.Errorf("Archived %q\n its view %q\n want %q\n resume %q", archived, own, left, refused)
	}
}

// attn chief can't resume a desk whose Claude attn ended and that hasn't
// exited: it says so, with the command, which goes last. Asked for as another
// desk runs, it says where to find that, since the chief's view says it on and
// a pid doesn't stay its process's.
func TestChiefWhoseClaudeHasntExited(t *testing.T) {
	c, _ := deskFixture(t)
	old := c.deskRun(t)
	id := state.AgentID("local", old.Key)
	if rec := c.post(t, old.Key, model.ActionDone, "k-done", `{"process":"end"}`); rec.Code != http.StatusOK {
		t.Fatalf("done: %d %s", rec.Code, rec.Body)
	}
	c.outlive(t)
	c.node.mu.Lock()
	c.node.gone = func(string) (bool, error) { return false, nil }
	c.node.mu.Unlock()
	const want = "attn chief --new begins another; this one can't be resumed: attn ended its Claude as you archived it, but it hasn't exited; " +
		"to end it, run this in a terminal: kill -9 42"
	if code, _, why := c.ask(t, "k-again", ""); code != http.StatusConflict || why != want {
		t.Errorf("attn chief: %d %q, want %q", code, why, want)
	}

	if code, _, why := c.ask(t, "k-new", `{"new":true}`); code != http.StatusCreated {
		t.Fatalf("a new desk: %d %s", code, why)
	}
	c.srv.Sync()
	elsewhere := "attn ended that desk's Claude, but it hasn't exited; attn agent show " + id + " says how to end it"
	if code, _, why := c.ask(t, "k-earlier", `{"desk":"`+id+`"}`); code != http.StatusConflict || why != elsewhere {
		t.Errorf("attn chief --desk: %d %q, want %q", code, why, elsewhere)
	}
	if l := c.chiefNowOf(t).Lifecycle; l == nil || l.NewDesk == nil || l.NewDesk.Failed != elsewhere || strings.Contains(l.NewDesk.Failed, "kill") {
		t.Errorf("the chief's view: %+v, want it saying %q", l, elsewhere)
	}
}

// unexitedExchanges are the answers that name a process attn ended which
// hasn't exited, then, its harness's sessions not seen, that say so.
func unexitedExchanges(t *testing.T) []exchange {
	t.Helper()
	const key = "pid:77:5000000"
	f, _ := hostingFixture(t, sqlitetest.Open(t), key)
	if rec := f.post(t, key, model.ActionDone, "k-done", ""); rec.Code != http.StatusOK {
		t.Fatalf("done: %d %s", rec.Code, rec.Body)
	}
	f.outlive(t)
	out := make([]exchange, 0, 4)
	for _, gone := range []bool{false, true} {
		f.node.mu.Lock()
		f.node.gone = func(string) (bool, error) { return gone, nil }
		f.node.snap.Health = withClaude(f.node.snap.Health, func(c *node.HarnessHealth) { c.Stale = gone })
		f.node.mu.Unlock()
		f.srv.Sync()
		for spec, path := range map[string]string{"/v1/views/{view}": "/v1/views/archived", "/v1/agents/{id}": "/v1/agents/" + state.AgentID("local", key)} {
			rec := f.do(t, http.MethodGet, path, nil)
			out = append(out, exchange{http.MethodGet, spec, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String()})
		}
	}
	return out
}
