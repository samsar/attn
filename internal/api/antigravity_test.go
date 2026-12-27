package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// agyHosting is a fixture whose node runs Antigravity too, with one agy in attn's
// tmux on conversation session, "" for none yet.
func agyHosting(t *testing.T, session string) (*fixture, node.Run) {
	t.Helper()
	return agyHostingOver(t, sqlitetest.Open(t), session)
}

// agyHostingOver is agyHosting over db.
func agyHostingOver(t *testing.T, db store.Store, session string) (*fixture, node.Run) {
	t.Helper()
	f := agyFixture(t, db)
	r := testRun("pid:900:1", model.ActivityNeedsYou, model.BecauseTurnDone)
	r.Harness, r.Name, r.Cwd, r.Terminal, r.RunID = model.HarnessAntigravity, "", t.TempDir(), model.TerminalTmux, state.RunID("k-agy")
	r.Conversation = node.Conversation{SessionID: session}
	if err := f.srv.opts.State.BeginHosted(node.RunSpec{ID: r.RunID, Harness: r.Harness, Dir: r.Cwd, Args: []string{"--sandbox"}}, testNow); err != nil {
		t.Fatal(err)
	}
	f.node.set(r)
	f.srv.Sync()
	f.node.hosting = node.Hosting{Server: server1, Runs: []string{r.RunID}}
	f.srv.recover(t.Context())
	return f, r
}

// agyFixture is a fixture over db whose node runs Antigravity too, as a daemon that has
// just started and sees runs.
func agyFixture(t *testing.T, db store.Store, runs ...node.Run) *fixture {
	t.Helper()
	return newFixture(t, func(o *Options) {
		n := o.Node.(*fakeNode)
		n.harnesses, n.transcripts = append(slices.Clone(testHarnesses), agyInfo), present{}
		n.snap.Health.Harnesses = append(n.snap.Health.Harnesses, node.HarnessHealth{Harness: model.HarnessAntigravity, LastAttempt: testNow, LastSuccess: testNow})
		o.State = newTestState(t, db, func(so *state.Options) {
			so.Hosts, so.Log = true, o.Log
			so.Harnesses = append(slices.Clone(testHarnesses), agyInfo)
		})
		o.LoginEnv = func(context.Context) ([]string, error) { return loginEnv, nil }
	}, runs...)
}

var agyInfo = node.HarnessInfo{ID: model.HarnessAntigravity, Name: "Antigravity", Capabilities: []string{"hooks", "transcripts", "arguments", "versions"}}

// startAgys has the node start each run it is asked to, an agy on the conversation
// it resumes.
func (f *fixture) startAgys() {
	f.node.mu.Lock()
	defer f.node.mu.Unlock()
	f.node.start = func(_ context.Context, spec node.RunSpec) (node.Started, error) {
		f.node.mu.Lock()
		defer f.node.mu.Unlock()
		r := testRun("pid:"+spec.ID, model.ActivityNeedsYou, model.BecauseTurnDone)
		r.Harness, r.Name, r.Cwd, r.Terminal, r.RunID = spec.Harness, "", spec.Dir, model.TerminalTmux, spec.ID
		r.Conversation = node.Conversation{SessionID: spec.Resume}
		f.node.snap.Runs = append(f.node.snap.Runs, r)
		f.node.hosting.Server, f.node.hosting.Runs = server2, append(f.node.hosting.Runs, spec.ID)
		return node.Started{ID: spec.ID, Key: r.Key}, nil
	}
}

// An agy lost before attn knew of a conversation there is resumed on the one its log
// has. With none it starts afresh, never with its first prompt a second time, which
// its card says may have been sent. Its transcript isn't asked for: there is no
// conversation to ask of.
func TestRecoverAnAgyWithNoConversation(t *testing.T) {
	const had = "00000000-0000-4000-8000-0000000000a7"
	for _, tt := range []struct {
		name     string
		recalled node.Recalled
		err      error
		resume   string
		detail   string
	}{
		{"it had one", node.Recalled{Session: had, Prompted: true}, nil, had, "resumed after a restart"},
		{"none, and a first prompt was given", node.Recalled{Prompted: true}, nil, "", "its first prompt may have been sent: look before you send it again"},
		{"none", node.Recalled{}, nil, "", "started again after a restart"},
		{"the node can't tell", node.Recalled{}, errors.New("no log"), "", "started again; attn couldn't tell whether it had a conversation"},
		{"the node can't tell, and a first prompt was given", node.Recalled{Prompted: true}, errors.New("no log"), "", "started again; attn couldn't tell whether it had a conversation, and its first prompt may have been sent: look before you send it again"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, r := agyHosting(t, "")
			f.node.recall = func(node.LostRun) (node.Recalled, error) { return tt.recalled, tt.err }
			f.lose()
			f.startAgys()
			f.srv.recover(t.Context())

			if got := f.node.recalls; len(got) != 1 || got[0].Harness != model.HarnessAntigravity || got[0].Key != r.Key || !slices.Equal(got[0].Args, []string{"--sandbox"}) {
				t.Errorf("asked of its lost run: %+v", got)
			}
			want := node.RunSpec{ID: state.RunID("restart:" + r.RunID), Harness: model.HarnessAntigravity, Dir: r.Cwd, Args: []string{"--sandbox"}, Env: loginEnv, Resume: tt.resume}
			if !slices.EqualFunc(f.node.Starts(), []node.RunSpec{want}, sameSpec) {
				t.Errorf("started %+v\nwant %+v", f.node.Starts(), want)
			}
			if a := f.agentOf(t, r.Key); a.RunID != want.ID || a.SessionID != tt.resume || a.Detail != tt.detail {
				t.Errorf("the agent: run %s, %q, %q", a.RunID, a.SessionID, a.Detail)
			}
			if op, err := f.srv.opts.State.Operation(operationID(t, "restart:"+r.RunID)); err != nil || op.State != model.OperationStarted || op.Fresh != (tt.resume == "") {
				t.Errorf("its resume: %+v, %v", op, err)
			}
			for _, q := range f.node.queries {
				if q.SessionID == "" {
					t.Errorf("a transcript of no conversation was asked for: %+v", q)
				}
			}
		})
	}
}

// The conversation an agy had after all is its agent's also where your login shell can't
// be read, so that u resumes it once it can: nothing looks for it a second time.
func TestRecoverAnAgyWithoutTheLoginShell(t *testing.T) {
	const had = "00000000-0000-4000-8000-0000000000a7"
	const why = "couldn't resume: attn couldn't read your login shell's environment to start it in: timed out"
	f, r := agyHosting(t, "")
	f.node.recall = func(node.LostRun) (node.Recalled, error) { return node.Recalled{Session: had, Prompted: true}, nil }
	read := f.srv.opts.LoginEnv
	f.srv.opts.LoginEnv = func(context.Context) ([]string, error) { return nil, errors.New("timed out") }
	f.lose()
	f.startAgys()
	f.srv.recover(t.Context())
	if a := f.agentOf(t, r.Key); a.SessionID != had || a.Detail != why || !slices.Contains(a.Actions, model.ActionResume) || len(f.node.Starts()) != 0 {
		t.Errorf("%q, %q, actions %v, started %+v", a.SessionID, a.Detail, a.Actions, f.node.Starts())
	}

	f.srv.opts.LoginEnv = read
	if rec := f.post(t, r.Key, model.ActionResume, "k-u", ""); rec.Code != http.StatusOK {
		t.Fatalf("u: %d %s", rec.Code, rec.Body)
	}
	f.srv.recover(t.Context())
	want := node.RunSpec{ID: state.RunID("k-u"), Harness: model.HarnessAntigravity, Dir: r.Cwd, Args: []string{"--sandbox"}, Env: loginEnv, Resume: had}
	if !slices.EqualFunc(f.node.Starts(), []node.RunSpec{want}, sameSpec) || len(f.node.recalls) != 1 {
		t.Errorf("started %+v, want %+v once; asked %d times", f.node.Starts(), want, len(f.node.recalls))
	}
}

// Only a harness whose conversations have no id at first is asked what a lost run was
// on. Any other's agent with none says so, and nothing starts.
func TestRecoverAnotherWithNoConversation(t *testing.T) {
	f, runs := hosting(t, sqlitetest.Open(t), false, "pid:1:1")
	r := runs["pid:1:1"]
	r.Conversation = node.Conversation{}
	f.node.set(r)
	f.srv.Sync()
	f.lose()
	f.startResumed()
	f.srv.recover(t.Context())
	if a := f.agentOf(t, "pid:1:1"); a.Detail != "couldn't resume: Claude never gave it a conversation to resume" || len(f.node.Starts()) != 0 || len(f.node.recalls) != 0 {
		t.Errorf("%q, started %+v, asked %+v", a.Detail, f.node.Starts(), f.node.recalls)
	}
}

// What a start couldn't give an agent is on its card beside why it is back, whether or
// not its run shows before the start says so, and alone once you have it back with u.
func TestAnAgyBackWithoutItsModel(t *testing.T) {
	const had = "00000000-0000-4000-8000-0000000000a7"
	const why = "resumed after a restart; check its model"
	for _, first := range []bool{false, true} {
		f, r := agyHosting(t, had)
		f.lose()
		f.startAgys()
		f.node.mu.Lock()
		start := f.node.start
		f.node.start = func(ctx context.Context, spec node.RunSpec) (node.Started, error) {
			started, err := start(ctx, spec)
			if first {
				f.srv.Sync()
			}
			started.Says = "check its model"
			return started, err
		}
		f.node.mu.Unlock()
		f.srv.recover(t.Context())
		if a := f.agentOf(t, r.Key); a.Detail != why || a.SessionID != had {
			t.Errorf("recovered, its run shown first %t: %q, on %q; want %q", first, a.Detail, a.SessionID, why)
		}
		f.srv.Sync()
		if a := f.agentOf(t, r.Key); a.Detail != why {
			t.Errorf("a look later, its run shown first %t: %q", first, a.Detail)
		}
		f.node.set() // it has ended
		f.srv.Sync()
		if rec := f.post(t, r.Key, model.ActionResume, "k-u", ""); rec.Code != http.StatusOK {
			t.Fatalf("u: %d %s", rec.Code, rec.Body)
		}
		if a := f.agentOf(t, r.Key); a.Detail != "check its model" {
			t.Errorf("back with u, its run shown first %t: %q", first, a.Detail)
		}
	}
}

// The conversation an agy had after all is its agent's, also where nothing starts: its
// card says why, and gives no command.
func TestRecoverAnAgyThatCantStart(t *testing.T) {
	const had = "00000000-0000-4000-8000-0000000000a7"
	f, r := agyHosting(t, "")
	f.node.recall = func(node.LostRun) (node.Recalled, error) { return node.Recalled{Session: had}, nil }
	f.node.start = func(context.Context, node.RunSpec) (node.Started, error) { return node.Started{}, node.ErrExited }
	f.lose()
	f.srv.recover(t.Context())
	if a := f.agentOf(t, r.Key); a.SessionID != had || a.Detail != "couldn't resume: Antigravity exited as it resumed it" {
		t.Errorf("%q, %q", a.SessionID, a.Detail)
	}

	f.node.mu.Lock()
	f.node.start = func(context.Context, node.RunSpec) (node.Started, error) {
		return node.Started{}, fmt.Errorf("%w: attn can't find agy", node.ErrCantStart)
	}
	f.node.mu.Unlock()
	rec := f.post(t, r.Key, model.ActionResume, "k-none", "")
	const says = "its process has ended, and attn can't start Antigravity here (attn can't find agy); its folder is %s, and u brings it back once that is put right"
	if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != http.StatusConflict || p.Type != model.ProblemProcessEnded || p.Detail != fmt.Sprintf(says, r.Cwd) {
		t.Errorf("where agy can't be started: %d %+v", rec.Code, p)
	}

	// u starts it once it can.
	f.startAgys()
	if rec := f.post(t, r.Key, model.ActionResume, "k-u", ""); rec.Code != http.StatusOK {
		t.Errorf("u: %d %s", rec.Code, rec.Body)
	}
	if starts := f.node.Starts(); len(starts) != 3 || starts[2].Resume != had || len(f.node.recalls) != 1 {
		t.Errorf("started %+v, asked %d times", starts, len(f.node.recalls))
	}
}

// An agy with a conversation is resumed on it, whatever attn knows of its transcript:
// it can't be begun under an id of attn's, and one that agy doesn't know it passes
// over. The conversation isn't looked for either.
func TestRecoverAnAgyWithAConversation(t *testing.T) {
	const had = "00000000-0000-4000-8000-0000000000a7"
	f, r := agyHosting(t, had)
	f.node.transcripts = nil // each is missing
	f.lose()
	f.startAgys()
	f.srv.recover(t.Context())
	if starts := f.node.Starts(); len(starts) != 1 || starts[0].Resume != had || starts[0].Begin != "" {
		t.Errorf("started %+v, want its conversation resumed", starts)
	}
	if a := f.agentOf(t, r.Key); a.SessionID != had || a.Detail != "resumed after a restart" {
		t.Errorf("the agent: %q, %q", a.SessionID, a.Detail)
	}
	if len(f.node.recalls) != 0 {
		t.Errorf("asked what it was on: %+v", f.node.recalls)
	}
}

// An agy whose conversation another process has open isn't resumed, as attn recovers
// or as you ask: attn says where it is open and what to do. No answer gives a command,
// the API's or a tool's for a model: it would open the conversation a second time.
func TestAnAgyOpenElsewhere(t *testing.T) {
	const had = "00000000-0000-4000-8000-0000000000a7"
	const why = "its conversation is open in another process: in Ghostty, on /dev/ttys003; end it there, then resume it here"
	f, r := agyHosting(t, had)
	f.lose()
	f.node.mu.Lock()
	f.node.start = func(context.Context, node.RunSpec) (node.Started, error) {
		return node.Started{}, fmt.Errorf("%w: in Ghostty, on /dev/ttys003", node.ErrInUse)
	}
	f.node.mu.Unlock()
	f.srv.recover(t.Context())
	a := f.agentOf(t, r.Key)
	if a.State != model.StateNeedsYou || a.Because != model.BecauseExited || a.Detail != "couldn't resume: "+why || !slices.Contains(a.Actions, model.ActionResume) {
		t.Errorf("the agent: %s, %s, %q, actions %q", a.State, a.Because, a.Detail, a.Actions)
	}

	rec := f.post(t, r.Key, model.ActionResume, "k-u", "")
	said := map[string]string{"POST resume": rec.Body.String()}
	if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != http.StatusConflict || p.Type != model.ProblemCantResume || p.Detail != why {
		t.Errorf("resume: %d %+v", rec.Code, p)
	}
	for _, path := range []string{"/v1/agents/" + a.ID, "/v1/agents/" + a.ID + "/events", "/v1/views/board"} {
		said["GET "+path] = f.do(t, http.MethodGet, path, nil).Body.String()
	}
	for _, tool := range []string{"agent", "agent_events", "board"} {
		args := `{"id":"` + a.ID + `"}`
		if tool == "board" {
			args = "{}"
		}
		said["the tool "+tool] = f.callOf(t, "", tool, args).Body.String()
	}
	for where, s := range said {
		if !strings.Contains(s, "its conversation is open in another process") {
			t.Errorf("%s doesn't say why: %s", where, s)
		}
		if strings.Contains(s, "--conversation") || strings.Contains(s, "run this in a terminal") {
			t.Errorf("%s gives a command: %s", where, s)
		}
	}
}

// An agy whose lost run was on a conversation another agent runs on isn't started, on
// it or afresh: its card says so.
func TestRecoverAnAgyOnAnothersConversation(t *testing.T) {
	const had = "00000000-0000-4000-8000-0000000000a7"
	f, r := agyHosting(t, "")
	other := testRun("pid:950:1", model.ActivityNeedsYou, model.BecauseTurnDone)
	other.Harness, other.Name, other.Conversation = model.HarnessAntigravity, "", node.Conversation{SessionID: had}
	f.node.set(r, other)
	f.srv.Sync()
	f.node.mu.Lock()
	f.node.hosting = node.Hosting{}
	f.node.recall = func(node.LostRun) (node.Recalled, error) { return node.Recalled{Session: had}, nil }
	f.node.mu.Unlock()
	f.node.set(other) // which attn doesn't host, so it goes on
	f.srv.Sync()
	f.startAgys()
	f.srv.recover(t.Context())
	if starts := f.node.Starts(); len(starts) != 0 {
		t.Errorf("started %+v, want nothing", starts)
	}
	if a := f.agentOf(t, r.Key); a.SessionID != "" || !strings.HasPrefix(a.Detail, "couldn't resume: its conversation runs already, as another agent: “") {
		t.Errorf("its card: %q, %q", a.SessionID, a.Detail)
	}
}

// Of two agys lost at once whose lost runs were on one conversation, one is started on
// it, whichever comes first, and the other's card names that one: also where the two
// learn of it at the same moment.
func TestRecoverTwoAgysOnOneConversation(t *testing.T) {
	const had = "00000000-0000-4000-8000-0000000000a7"
	f, r := agyHosting(t, "")
	second := r
	second.Key, second.RunID, second.Cwd = "pid:901:1", state.RunID("k-agy-2"), t.TempDir()
	if err := f.srv.opts.State.BeginHosted(node.RunSpec{ID: second.RunID, Harness: second.Harness, Dir: second.Cwd}, testNow); err != nil {
		t.Fatal(err)
	}
	f.node.set(r, second)
	f.srv.Sync()
	var both sync.WaitGroup
	both.Add(2)
	f.node.mu.Lock()
	f.node.hosting.Runs = []string{r.RunID, second.RunID}
	f.node.recall = func(node.LostRun) (node.Recalled, error) {
		both.Done()
		both.Wait()
		return node.Recalled{Session: had}, nil
	}
	f.node.mu.Unlock()
	f.srv.recover(t.Context())
	f.lose()
	f.startAgys()
	f.srv.recover(t.Context())
	starts := f.node.Starts()
	if len(starts) != 1 || starts[0].Resume != had {
		t.Fatalf("started %+v, want one, on the conversation", starts)
	}
	on, not := f.agentOf(t, r.Key), f.agentOf(t, second.Key)
	if on.SessionID == "" {
		on, not = not, on
	}
	if on.SessionID != had || on.RunID != starts[0].ID || not.SessionID != "" || not.Detail != "couldn't resume: its conversation runs already, as another agent: “"+on.Title+"”" {
		t.Errorf("the one on it: %q, run %s; the other: %q, %q", on.SessionID, on.RunID, not.SessionID, not.Detail)
	}
}

// A resume refused since the node can't tell whether the conversation is open says to try
// again, and one whose conversation is gone says that alone: neither with a command. The
// agent stays as it was, for u.
func TestAnAgyThatMayBeOpenElsewhere(t *testing.T) {
	const had = "00000000-0000-4000-8000-0000000000a7"
	for _, tt := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("%w: attn couldn't look at the agy in Ghostty (ttys100), which you can end if this goes on", node.ErrMayBeInUse),
			"its conversation may be open in another process: attn couldn't look at the agy in Ghostty (ttys100), which you can end if this goes on; try again in a moment"},
		{fmt.Errorf("%w: Antigravity keeps no file of it any more", node.ErrNoConversation),
			"its conversation is gone: Antigravity keeps no file of it any more"},
	} {
		f, r := agyHosting(t, had)
		f.lose()
		f.node.mu.Lock()
		f.node.start = func(context.Context, node.RunSpec) (node.Started, error) { return node.Started{}, tt.err }
		f.node.mu.Unlock()
		f.srv.recover(t.Context())
		if a := f.agentOf(t, r.Key); a.Detail != "couldn't resume: "+tt.want || a.SessionID != had || !slices.Contains(a.Actions, model.ActionResume) {
			t.Errorf("the agent: %q, %q, actions %q", a.Detail, a.SessionID, a.Actions)
		}
		rec := f.post(t, r.Key, model.ActionResume, "k-u", "")
		if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != http.StatusConflict || p.Type != model.ProblemCantResume || p.Detail != tt.want {
			t.Errorf("resume: %d %+v, want %q", rec.Code, p, tt.want)
		}
	}
}

// attn's tmux goes while what it ran takes a moment to exit, and another daemon starts in
// that moment, which sees the process in no pane of attn's. It takes the agent to run on,
// and so brings nothing back by itself, not once the process has gone either. Where
// something tells how it ended, its card says so and u brings it back on its conversation,
// once. Where nothing does, it leaves the board without a word: it is in Archived, "its
// process ended", and u there brings it back, once. An agy with no conversation yet is
// always one of those, and nothing brings it back: u says so and names its folder.
func TestLostAsAnotherDaemonStarts(t *testing.T) {
	const had = "00000000-0000-4000-8000-000000000001"
	for _, tt := range []struct {
		name, harness, session string
		exit                   model.Exit
	}{
		{"a Claude that says it closed", model.HarnessClaude, had, model.ExitClosed},
		{"a Claude of which nothing says how it ended", model.HarnessClaude, had, ""},
		{"an agy that says it closed", model.HarnessAntigravity, had, model.ExitClosed},
		{"an agy of which nothing says how it ended", model.HarnessAntigravity, had, ""},
		{"an agy with no conversation yet", model.HarnessAntigravity, "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := sqlitetest.Open(t)
			var r node.Run
			if tt.harness == model.HarnessClaude {
				_, runs := hostingFixture(t, db, "pid:1:1")
				r = runs["pid:1:1"]
			} else {
				_, r = agyHostingOver(t, db, tt.session)
			}
			r.RunID = ""
			f := agyFixture(t, db, r)
			f.srv.recover(t.Context())
			if a := f.agentOf(t, r.Key); a.PID == 0 || !a.State.OnBoard() || len(f.node.Starts()) != 0 {
				t.Errorf("as it exits: %+v, started %+v", a, f.node.Starts())
			}

			f.node.mu.Lock()
			f.node.snap.Runs = nil
			if tt.exit != "" {
				f.node.snap.Exits = map[string]model.Exit{r.Key: tt.exit}
			}
			f.node.mu.Unlock()
			f.srv.Sync()
			f.srv.recover(t.Context())
			a := f.agentOf(t, r.Key)
			left := decode[model.Archived](t, f.do(t, http.MethodGet, "/v1/views/archived", nil), "application/json")
			if tt.exit != "" {
				if a.Detail != "ended · its terminal closed, or it was stopped" || a.State != model.StateNeedsYou || left.Total != 0 {
					t.Errorf("once it has gone: %s, %q, archived %+v; want it on the board", a.State, a.Detail, left.Agents)
				}
			} else if a.State.OnBoard() || left.Total != 1 || left.Agents[0].ID != a.ID || left.Agents[0].LeftWords() != "its process ended" {
				t.Errorf("once it has gone: %s, %q, archived %+v; want it there", a.State, a.Detail, left.Agents)
			}
			if resumes := slices.Contains(a.Actions, model.ActionResume); resumes != (tt.session != "") || len(f.node.Starts()) != 0 {
				t.Errorf("once it has gone: actions %q, started %+v", a.Actions, f.node.Starts())
			}

			if tt.harness == model.HarnessClaude {
				f.startResumed()
			} else {
				f.startAgys()
			}
			rec := f.post(t, r.Key, model.ActionResume, "k-u", "")
			if tt.session == "" {
				want := "its process has ended, and it has no session attn can resume; to go to its folder, run this in a terminal: " + strings.Join(a.PickUp(), " && ")
				if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != http.StatusConflict || p.Type != model.ProblemProcessEnded || p.Detail != want || len(f.node.Starts()) != 0 {
					t.Errorf("u: %d %+v, want %q; started %+v", rec.Code, p, want, f.node.Starts())
				}
				return
			}
			if rec.Code != http.StatusOK {
				t.Fatalf("u: %d %s", rec.Code, rec.Body)
			}
			f.srv.Sync()
			f.srv.recover(t.Context())
			if starts := f.node.Starts(); len(starts) != 1 || starts[0].Resume != had {
				t.Errorf("u started %+v, want one on its conversation", starts)
			}
			left = decode[model.Archived](t, f.do(t, http.MethodGet, "/v1/views/archived", nil), "application/json")
			if a := f.agentOf(t, r.Key); a.PID == 0 || a.SessionID != had || a.State != model.StateNeedsYou || left.Total != 0 {
				t.Errorf("back: %+v, archived %+v", a, left.Agents)
			}
		})
	}
}

// A host starts an Antigravity, asked for by name or as your default, whose node says it
// runs one. Nothing starts on an older one, which doesn't, nor where agy is signed out.
func TestStartRunOfAntigravityOnAHost(t *testing.T) {
	agy := func(in *bool) []model.HostHarness {
		return []model.HostHarness{{ID: model.HarnessAntigravity, Name: "Antigravity", SignedIn: in}}
	}
	for _, tt := range []struct {
		name          string
		asked, def    string
		there         []model.HostHarness
		problem, says string
	}{
		{"by name", model.HarnessAntigravity, "", agy(new(true)), "", ""},
		{"as your default", "", model.HarnessAntigravity, agy(new(true)), "", ""},
		{"it can't tell", model.HarnessAntigravity, "", agy(nil), "", ""},
		{"an older node", model.HarnessAntigravity, "", []model.HostHarness{{ID: model.HarnessClaude, Name: "Claude Code"}}, problemNoHarness, `attn doesn't run "antigravity" on box`},
		{"signed out", model.HarnessAntigravity, "", agy(new(false)), problemSignedOut, "Antigravity on box isn't signed in: attn host signin box --harness antigravity signs it in"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := sqlitetest.Open(t)
			f := newFixture(t, func(o *Options) {
				o.State = newTestState(t, db, func(so *state.Options) {
					so.Harnesses, so.DefaultHarness = append(slices.Clone(testHarnesses), agyInfo), tt.def
				})
				o.Hosts = boxHosts{local: o.Node, box: o.Node, status: &model.Host{Name: "box", Kind: model.HostKindSSH, State: model.HostConnected, Harnesses: tt.there}}
			})
			f.node.harnesses = append(slices.Clone(testHarnesses), agyInfo)
			rec := f.startRun(t, "k-1", runBody(t, model.RunRequest{Host: "box", Harness: tt.asked, Dir: "/srv/code"}))
			if tt.problem == "" {
				if res := decode[model.RunResult](t, rec, "application/json"); rec.Code != http.StatusCreated || res.Harness != model.HarnessAntigravity ||
					len(f.node.starts) != 1 || !strings.HasPrefix(f.node.starts[0].ID, "box/") || f.node.starts[0].Harness != model.HarnessAntigravity {
					t.Errorf("%d %+v, asked %+v", rec.Code, res, f.node.starts)
				}
				return
			}
			p := decode[model.Problem](t, rec, "application/problem+json")
			live, err := db.LiveHosted(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if rec.Code != http.StatusConflict || p.Type != tt.problem || p.Detail != tt.says || len(f.node.starts) != 0 || len(live) != 0 {
				t.Errorf("%d %s %q, recorded %+v", rec.Code, p.Type, p.Detail, live)
			}
		})
	}
}

func TestHostedAgyQuit(t *testing.T) {
	for _, how := range []model.Exit{model.ExitClosed, model.ExitVanished} {
		for _, first := range []bool{true, false} {
			f, r := agyHosting(t, "00000000-0000-4000-8000-000000000001")
			f.node.hosting.Runs = nil
			if first {
				f.srv.recover(t.Context())
			}
			f.node.mu.Lock()
			f.node.snap.Runs = nil
			f.node.snap.Exits = map[string]model.Exit{r.Key: how}
			f.node.mu.Unlock()
			f.srv.Sync()
			f.srv.recover(t.Context())
			a := f.agentOf(t, r.Key)
			if (how == model.ExitClosed && a.State != model.StateDone) || (how == model.ExitVanished && a.Because != model.BecauseExited) || len(f.node.Starts()) != 0 {
				t.Errorf("exit %s, judged first %t: %s %s", how, first, a.State, a.Detail)
			}
		}
	}
}
