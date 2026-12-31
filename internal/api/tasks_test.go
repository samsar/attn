package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
)

// tasksFixture is a chief fixture whose desk runs a turn on your prompt, and
// whose node starts each run in a process of its own, in the conversation it
// is to begin or resume.
func tasksFixture(t *testing.T) *chiefFixture {
	t.Helper()
	c := newChiefFixture(t)
	if code, _, why := c.ask(t, "k-desk", ""); code != http.StatusCreated {
		t.Fatalf("start the desk: %d %s", code, why)
	}
	c.deskRunning()
	c.node.mu.Lock()
	c.node.transcripts = promptedAt{testNow}
	c.node.mu.Unlock()
	c.setStart(func(_ context.Context, spec node.RunSpec) (node.Started, error) {
		r := testRun("run:"+spec.ID, model.ActivityRunning, "")
		r.Cwd, r.Terminal, r.RunID = spec.Dir, model.TerminalTmux, spec.ID
		r.Conversation = node.Conversation{SessionID: spec.Begin + spec.Resume, Title: "working"}
		c.node.mu.Lock()
		c.node.snap.Runs = append(c.node.snap.Runs, r)
		c.node.mu.Unlock()
		return node.Started{ID: spec.ID, Key: r.Key, Server: "4242@1"}, nil
	})
	return c
}

// runTasks runs the server's loop over the chief's tasks until the test ends.
func (c *chiefFixture) runTasks(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.srv.RunTasks(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

func startTaskIn(dir string) model.StartTask {
	return model.StartTask{Title: "Fix the queue", Folder: dir, Brief: "It drops jobs.", DoneWhen: "no job is dropped", Goal: "jobs arrive"}
}

// give is POST /v1/tasks as actor, under key.
func (c *chiefFixture) give(t *testing.T, actor, key string, req model.StartTask) (int, model.Task, string) {
	t.Helper()
	h := http.Header{"Content-Type": {"application/json"}}
	for name, v := range map[string]string{actorHeader: actor, "Idempotency-Key": key} {
		if v != "" {
			h.Set(name, v)
		}
	}
	rec := c.send(t, http.MethodPost, "/v1/tasks", h, jsonOf(req))
	if rec.Code >= 300 {
		return rec.Code, model.Task{}, decode[model.Problem](t, rec, "application/problem+json").Detail
	}
	return rec.Code, decode[model.Task](t, rec, "application/json"), ""
}

// A task the chief gives starts one agent, as a new conversation whose first
// message is attn's frame around the brief, your words quoted in it; the
// answer has the agent, titled as the chief titled it. Given again it is the
// same task.
func TestStartTask(t *testing.T) {
	c := tasksFixture(t)
	c.runTasks(t)
	dir := t.TempDir()
	req := startTaskIn(dir)
	req.Model = "opus"
	desks := len(c.node.Starts())
	code, got, why := c.give(t, chiefActor, "k-1", req)
	if code != http.StatusCreated {
		t.Fatalf("give it: %d %s", code, why)
	}
	if got.Phase != model.TaskStarted || got.Agent == nil || got.Agent.Title != req.Title || got.Agent.TitleSource != model.TitleFromChief ||
		got.Agent.Task != got.ID || got.Agent.DoneWhen != req.DoneWhen || got.Agent.Goal != req.Goal {
		t.Fatalf("the task: %+v, its agent %+v", got, got.Agent)
	}
	starts := c.node.Starts()[desks:]
	if len(starts) != 1 {
		t.Fatalf("%d starts, want 1", len(starts))
	}
	spec := starts[0]
	if spec.Harness != "claude" || spec.Dir != dir || spec.Begin == "" || spec.Resume != "" || !slices.Equal(spec.Args, []string{"--model", "opus"}) ||
		!slices.Equal(spec.Env, []string{"HOME=/Users/test", "SHELL=/bin/zsh"}) {
		t.Errorf("started %+v", spec)
	}
	for _, want := range []string{"> tidy the cards\n", "**Brief:** It drops jobs.", "**Done when:** no job is dropped"} {
		if !strings.Contains(spec.Prompt, want) {
			t.Errorf("its first message has no %q:\n%s", want, spec.Prompt)
		}
	}
	for _, key := range []string{"k-1", "k-2"} {
		if code, again, why := c.give(t, chiefActor, key, req); code != http.StatusOK || again.ID != got.ID {
			t.Errorf("again under %s: %d %s %s", key, code, again.ID, why)
		}
	}

	all := decode[model.Tasks](t, c.do(t, http.MethodGet, "/v1/tasks", nil), "application/json")
	if len(all.Requests) != 1 || all.Requests[0].Text != "tidy the cards" || !all.Requests[0].At.Equal(testNow) || len(all.Requests[0].Tasks) != 1 || all.Limits.Agents != 1 {
		t.Errorf("the tasks: %+v", all)
	}
	one := decode[model.TaskDetail](t, c.do(t, http.MethodGet, "/v1/tasks/"+got.ID, nil), "application/json")
	if one.Brief != req.Brief || one.Prompt != spec.Prompt || one.Request.Text != "tidy the cards" {
		t.Errorf("the one task: %+v", one)
	}
}

// Where the desk's prompt is past its last records, your words are those its
// facts have; where neither reads, a task starts without them.
func TestAskedOfDesk(t *testing.T) {
	c := tasksFixture(t)
	c.node.mu.Lock()
	c.node.transcripts, c.node.facts = nil, factsOf{Prompt: &model.Fact{Text: "tidy it all", At: testNow.Add(-time.Minute)}}
	c.node.mu.Unlock()
	from, asked := c.srv.askedOfDesk(t.Context())
	if asked != "tidy it all" || !from.Prompt.Equal(testNow.Add(-time.Minute)) || from.Ref == "" {
		t.Errorf("from its facts: %+v, %q", from, asked)
	}
	c.node.mu.Lock()
	c.node.facts = nil
	c.node.mu.Unlock()
	if from, asked = c.srv.askedOfDesk(t.Context()); asked != "" || from.Ref == "" || !from.Prompt.IsZero() {
		t.Errorf("with neither: %+v, %q", from, asked)
	}
}

// factsOf is facts as a test gives them.
type factsOf model.Facts

func (f factsOf) Facts(context.Context, node.FactsQuery) (model.Facts, error) {
	return model.Facts(f), nil
}

func TestStartTaskRefusals(t *testing.T) {
	c := tasksFixture(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name       string
		actor, key string
		change     func(*model.StartTask)
		code       int
		want       string
	}{
		{"you give it", "", "k", nil, http.StatusForbidden, "only the chief of staff gives tasks"},
		{"no key", chiefActor, "", nil, http.StatusBadRequest, "an Idempotency-Key header"},
		{"no brief", chiefActor, "k", func(r *model.StartTask) { r.Brief = "" }, http.StatusBadRequest, "brief is required"},
		{"a folder that isn't there", chiefActor, "k", func(r *model.StartTask) { r.Folder = dir + "/gone" }, http.StatusBadRequest, "folder: there is no " + dir + "/gone"},
		{"a file", chiefActor, "k", func(r *model.StartTask) { r.Folder = file }, http.StatusBadRequest, "isn't a folder"},
		{"the chief's own", chiefActor, "k", func(r *model.StartTask) { r.Folder = c.home.Chief() }, http.StatusConflict, "that folder is your own"},
		{"no such task before it", chiefActor, "k", func(r *model.StartTask) { r.After = "t-0" }, http.StatusBadRequest, "there is no task t-0"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := startTaskIn(dir)
			if tt.change != nil {
				tt.change(&req)
			}
			if code, _, why := c.give(t, tt.actor, tt.key, req); code != tt.code || !strings.Contains(why, tt.want) {
				t.Errorf("%d %s, want %d %s", code, why, tt.code, tt.want)
			}
		})
	}
	c.setting(model.ChiefSetting{Off: true})
	if code, _, why := c.give(t, chiefActor, "k", startTaskIn(dir)); code != http.StatusConflict || !strings.Contains(why, "chief: off") {
		t.Errorf("with chief: off: %d %s", code, why)
	}
	if n := len(c.node.Starts()); n != 1 { // the desk's own
		t.Errorf("%d starts for refused tasks", n-1)
	}
}

// A task whose agent doesn't start says why, and is answered as it is.
func TestTaskStartFails(t *testing.T) {
	for _, tt := range []struct {
		name string
		fail func(c *chiefFixture, dir string)
		want string
	}{
		{"attn can't start agents", func(c *chiefFixture, _ string) {
			c.setStart(func(context.Context, node.RunSpec) (node.Started, error) {
				return node.Started{}, fmt.Errorf("%w: tmux isn't installed", node.ErrCantStart)
			})
		}, "can't start agents here: tmux isn't installed"},
		{"its Claude exits", func(c *chiefFixture, _ string) {
			c.setStart(func(context.Context, node.RunSpec) (node.Started, error) { return node.Started{}, node.ErrExited })
		}, "Claude exited as it started; to see why, run it in a terminal: cd "},
		{"no login shell", func(c *chiefFixture, _ string) {
			c.srv.opts.LoginEnv = func(context.Context) ([]string, error) { return nil, errors.New("zsh: bad\nmore") }
		}, "attn couldn't read your login shell's environment to start it in: zsh: bad"},
		{"its folder goes", func(c *chiefFixture, dir string) {
			c.srv.opts.LoginEnv = func(context.Context) ([]string, error) { return nil, os.Remove(dir) }
		}, "its folder, "},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := tasksFixture(t)
			dir := filepath.Join(t.TempDir(), "p")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			tt.fail(c, dir)
			c.runTasks(t)
			code, got, why := c.give(t, chiefActor, "k", startTaskIn(dir))
			if code != http.StatusCreated || got.Ended != model.TaskFailed || !strings.HasPrefix(got.Why, tt.want) {
				t.Errorf("%d %s: %+v", code, why, got)
			}
		})
	}
}

// Past the places, a task waits, and starts by itself as an agent of the
// chief's ends; it can be called off until then, and not after.
func TestTaskQueue(t *testing.T) {
	c := tasksFixture(t)
	c.setting(model.ChiefSetting{Agents: 1})
	c.runTasks(t)
	dir := t.TempDir()
	titled := func(title string) model.StartTask {
		req := startTaskIn(dir)
		req.Title = title
		return req
	}
	_, first, _ := c.give(t, chiefActor, "k-1", titled("first"))
	_, second, _ := c.give(t, chiefActor, "k-2", titled("second"))
	_, third, _ := c.give(t, chiefActor, "k-3", titled("third"))
	if first.Phase != model.TaskStarted || second.Phase != model.TaskQueued || second.Waits != "a place: 1 of 1 agent is at work" || third.Phase != model.TaskQueued {
		t.Fatalf("given: %+v\n%+v\n%+v", first, second, third)
	}
	cancel := func(id string) (int, string) {
		rec := c.do(t, http.MethodPost, "/v1/tasks/"+id+"/cancel", nil)
		return rec.Code, rec.Body.String()
	}
	if code, body := cancel(third.ID); code != http.StatusOK || !strings.Contains(body, `"ended":"canceled"`) {
		t.Errorf("call off one that waits: %d %s", code, body)
	}
	if code, body := cancel(first.ID); code != http.StatusConflict || !strings.Contains(body, model.ProblemTaskBegun) {
		t.Errorf("call off one with an agent: %d %s", code, body)
	}

	run := state.RunID("task:" + first.ID)
	c.node.mu.Lock()
	c.node.snap.Runs = slices.DeleteFunc(c.node.snap.Runs, func(r node.Run) bool { return r.RunID == run })
	c.node.hosting = node.Hosting{Server: "4242@1"}
	for _, r := range c.node.snap.Runs {
		c.node.hosting.Runs = append(c.node.hosting.Runs, r.RunID)
	}
	c.node.mu.Unlock()
	c.srv.Sync()
	c.srv.judgeHosting(t.Context(), model.HostLocal, c.srv.opts.Node)
	signal(c.srv.tasksSoon)
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	for ctx.Err() == nil {
		if d, err := c.srv.opts.State.Task(second.ID); err != nil || d.Task.Phase == model.TaskStarted {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Error("the second never started")
}

// A task a daemon left starting is started again under its run: what it began
// is in attn's tmux, which starts it once, and where that ended with nobody
// looking, its agent goes on with the conversation it left.
func TestTasksLeftStarting(t *testing.T) {
	for _, tt := range []struct {
		name            string
		recorded, wrote bool
		resumes         bool
	}{
		{"stopped before its run was recorded", false, false, false},
		{"stopped before its Claude wrote a word", true, false, false},
		{"stopped once it had", true, true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := tasksFixture(t)
			dir := t.TempDir()
			n := state.NewTask{StartTask: startTaskIn(dir), Prompt: "first"}
			n.Harness = "claude"
			id, _, err := c.srv.opts.State.StartTask(n, "k", testNow)
			if err != nil {
				t.Fatal(err)
			}
			if tt.recorded {
				if err := c.srv.opts.State.BeginHosted(node.RunSpec{ID: state.RunID("task:" + id), Harness: "claude", Dir: dir}, testNow); err != nil {
					t.Fatal(err)
				}
			}
			if !tt.wrote {
				c.node.mu.Lock()
				c.node.transcripts = nil
				c.node.mu.Unlock()
			}
			c.runTasks(t)
			ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
			defer stop()
			got, err := c.srv.opts.State.WaitTask(ctx, id)
			if err != nil || got.Phase != model.TaskStarted {
				t.Fatalf("the task: %+v, %v", got, err)
			}
			spec := c.node.Starts()[len(c.node.Starts())-1]
			if spec.ID != state.RunID("task:"+id) || (spec.Resume != "") != tt.resumes || (spec.Begin != "") == tt.resumes || spec.Prompt != "first" {
				t.Errorf("started %+v", spec)
			}
		})
	}
}

// A task's agent lost with attn's tmux before its conversation began, its
// Claude still asking about the folder, begins it again, told its task again;
// one that had begun goes on with it, told nothing.
func TestTasksAgentLost(t *testing.T) {
	for _, tt := range []struct {
		name  string
		began bool
	}{{"before it began", false}, {"once it had", true}} {
		t.Run(tt.name, func(t *testing.T) {
			c := tasksFixture(t)
			c.runTasks(t)
			c.startResumed()
			code, got, why := c.give(t, chiefActor, "k", startTaskIn(t.TempDir()))
			if code != http.StatusCreated || got.Agent == nil {
				t.Fatalf("give it: %d %s, %+v", code, why, got)
			}
			first := c.node.Starts()[len(c.node.Starts())-1]
			c.srv.recover(t.Context()) // which notes the server its run is on
			c.lose()
			c.node.mu.Lock()
			c.node.transcripts = nil
			if tt.began {
				c.node.transcripts = present{}
			}
			c.node.mu.Unlock()
			c.srv.recover(t.Context())
			var again []node.RunSpec
			for _, spec := range c.node.Starts() {
				if spec.Dir == first.Dir && spec.ID != first.ID {
					again = append(again, spec)
				}
			}
			if len(again) != 1 {
				t.Fatalf("%d starts of it after the loss, want 1", len(again))
			}
			want := node.RunSpec{Begin: first.Begin, Prompt: first.Prompt}
			if tt.began {
				want = node.RunSpec{Resume: first.Begin}
			}
			if s := again[0]; first.Prompt == "" || s.Begin != want.Begin || s.Resume != want.Resume || s.Prompt != want.Prompt {
				t.Errorf("started again %+v\nafter %+v", s, first)
			}
			if d, err := c.srv.opts.State.Task(got.ID); err != nil || d.Task.Phase != model.TaskStarted || d.Task.Agent == nil || d.Task.Agent.ID != got.Agent.ID {
				t.Errorf("the task after: %+v, %v", d.Task, err)
			}
		})
	}
}

// taskExchanges are what the tasks' routes answer, one of each kind.
func taskExchanges(t *testing.T) []exchange {
	t.Helper()
	c := tasksFixture(t)
	c.setting(model.ChiefSetting{Agents: 1, StartsADay: 4})
	c.runTasks(t)
	var out []exchange
	keep := func(method, path string, code int, header http.Header, body string) string {
		t.Helper()
		rec := c.send(t, method, path, header, body)
		if rec.Code != code {
			t.Errorf("%s %s: %d, want %d: %s", method, path, rec.Code, code, rec.Body)
		}
		out = append(out, exchange{method, path, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String()})
		return rec.Body.String()
	}
	chiefs := func(key string) http.Header {
		return http.Header{"Content-Type": {"application/json"}, actorHeader: {chiefActor}, "Idempotency-Key": {key}}
	}
	const route = "/v1/tasks"
	req := startTaskIn(t.TempDir())
	req.Model = "opus"
	keep(http.MethodGet, route, http.StatusOK, nil, "")
	first := decodeJSON[model.Task](t, keep(http.MethodPost, route, http.StatusCreated, chiefs("k-1"), jsonOf(req)))
	keep(http.MethodPost, route, http.StatusOK, chiefs("k-1"), jsonOf(req))
	keep(http.MethodPost, route, http.StatusForbidden, http.Header{"Content-Type": {"application/json"}}, jsonOf(req))
	keep(http.MethodPost, route, http.StatusBadRequest, chiefs("k-2"), `{"title":`)
	next := req
	next.Title, next.After = "Then this", first.ID
	keep(http.MethodPost, route, http.StatusUnprocessableEntity, chiefs("k-1"), jsonOf(next))
	waits := decodeJSON[model.Task](t, keep(http.MethodPost, route, http.StatusCreated, chiefs("k-2"), jsonOf(next)))

	// Its agent's card, the outcome of an earlier task, and one that failed.
	if _, err := c.srv.opts.State.WriteCard(first.Agent.ID, model.AuthorYou, 1, model.CardPatch{Stands: new("half done"), NextStep: new("the rest"), Needs: new("a key")}, testNow); err != nil {
		t.Fatal(err)
	}
	if err := c.db.Write(t.Context(), func(tx store.Tx) error {
		if err := tx.PutTaskRequest(store.TaskRequest{ID: "q-1", Text: "earlier", At: testNow.Add(-time.Hour)}); err != nil {
			return err
		}
		return tx.PutTask(store.Task{
			ID: "t-1", RequestID: "q-1", Title: "Earlier", Folder: "/p", Harness: "claude", RunID: "r-1", SessionID: "s-1", Phase: model.TaskEnded, Ended: model.TaskFailed,
			Why: "no claude", Outcome: "it was moot", CreatedAt: testNow.Add(-time.Hour), StartedAt: testNow.Add(-time.Hour), EndedAt: testNow,
		})
	}); err != nil {
		t.Fatal(err)
	}
	keep(http.MethodGet, route+"/"+first.ID, http.StatusOK, nil, "")
	keep(http.MethodGet, route+"/t-0", http.StatusNotFound, nil, "")
	keep(http.MethodPost, route+"/"+waits.ID+"/cancel", http.StatusOK, nil, "")
	keep(http.MethodPost, route+"/"+first.ID+"/cancel", http.StatusConflict, nil, "")
	keep(http.MethodPost, route+"/t-0/cancel", http.StatusNotFound, nil, "")
	last := req
	last.Title, last.After = "Never", waits.ID
	keep(http.MethodPost, route, http.StatusCreated, chiefs("k-3"), jsonOf(last)) // held: the one before it was called off
	last.Title = "One too many"
	keep(http.MethodPost, route, http.StatusTooManyRequests, chiefs("k-4"), jsonOf(last))
	c.setting(model.ChiefSetting{Off: true})
	keep(http.MethodPost, route, http.StatusConflict, chiefs("k-4"), jsonOf(last))
	keep(http.MethodGet, route, http.StatusOK, nil, "")

	// One whose run started, and whose agent attn hasn't seen.
	c = tasksFixture(t)
	st := c.srv.opts.State
	unseen := startTaskIn(t.TempDir())
	unseen.Harness = model.HarnessClaude
	id, _, err := st.StartTask(state.NewTask{StartTask: unseen, Prompt: "fix it"}, "k-5", testNow)
	if err != nil {
		t.Fatal(err)
	}
	for _, due := range st.TasksDue(testNow) {
		if err := st.BeginHosted(node.RunSpec{ID: due.Run, Harness: due.Harness, Dir: due.Folder}, testNow); err != nil {
			t.Fatal(err)
		}
		st.StartedOn(due.Run, "4242@1", testNow)
	}
	keep(http.MethodGet, route+"/"+id, http.StatusOK, nil, "")
	return out
}
