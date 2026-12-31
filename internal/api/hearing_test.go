package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

// hearingFixture is a tasks fixture whose desk is at its prompt in a terminal
// nobody uses, its harness taking what is typed, and whose one task's agent is at
// work since testNow.
func hearingFixture(t *testing.T) (*chiefFixture, *fakeTerminals, model.Task) {
	t.Helper()
	c := tasksFixture(t)
	terms := &fakeTerminals{}
	c.srv.opts.Terminals = terms
	c.node.mu.Lock()
	c.node.snap.Prompts = map[string][]node.Prompt{}
	c.node.snap.Health = withClaude(c.node.snap.Health, func(h *node.HarnessHealth) { h.Hooks.Installed = true })
	c.node.send = func(_ context.Context, run string, r node.Reply) error {
		c.takes(run, r.Text)
		return nil
	}
	c.node.mu.Unlock()
	c.runTasks(t)
	code, task, why := c.give(t, chiefActor, "k-1", startTaskIn(t.TempDir()))
	if code != http.StatusCreated || task.Agent == nil {
		t.Fatalf("give a task: %d %s", code, why)
	}
	c.becomes(t, c.deskRun(t).RunID, model.ActivityNeedsYou, model.BecauseTurnDone)
	if _, err := c.srv.opts.State.Act(c.chiefNowOf(t).Desk.ID, model.ActionSeen, model.ActionRequest{}, "k-seen", testNow); err != nil {
		t.Fatal(err)
	}
	c.srv.Sync()
	return c, terms, task
}

// takes has the harness of run take text as a prompt, now.
func (c *chiefFixture) takes(run, text string) {
	c.node.mu.Lock()
	defer c.node.mu.Unlock()
	prompts := map[string][]node.Prompt{}
	for _, r := range c.node.snap.Runs {
		prompts[r.Key] = c.node.snap.Prompts[r.Key]
		if r.RunID == run {
			prompts[r.Key] = append(slices.Clone(prompts[r.Key]), node.Prompt{Hash: model.PromptHash(text), At: c.srv.opts.Now()})
		}
	}
	c.node.snap.Prompts = prompts
}

// becomes has run's agent do what activity says, for because, from now.
func (c *chiefFixture) becomes(t *testing.T, run string, activity model.Activity, because model.Because) {
	t.Helper()
	c.node.mu.Lock()
	runs := slices.Clone(c.node.snap.Runs)
	i := slices.IndexFunc(runs, func(r node.Run) bool { return r.RunID == run })
	if i < 0 {
		c.node.mu.Unlock()
		t.Fatalf("no run %s", run)
	}
	runs[i].Activity, runs[i].Because, runs[i].ChangedAt = activity, because, c.srv.opts.Now()
	c.node.snap.Runs = runs
	c.node.mu.Unlock()
	c.srv.Sync()
}

// attached has a terminal show run, or none.
func (c *chiefFixture) attached(run string, shown bool) {
	c.node.mu.Lock()
	runs := slices.Clone(c.node.snap.Runs)
	for i := range runs {
		if runs[i].RunID == run {
			runs[i].Attached = shown
		}
	}
	c.node.snap.Runs = runs
	c.node.mu.Unlock()
	c.srv.Sync()
}

// asks is a request of actor's with body, under key where there is one: its code,
// and the problem's detail where it is one.
func (c *chiefFixture) asks(t *testing.T, method, path, actor, key, body string) (int, string) {
	t.Helper()
	h := http.Header{"Content-Type": {"application/json"}}
	if actor != "" {
		h.Set(actorHeader, actor)
	}
	if key != "" {
		h.Set("Idempotency-Key", key)
	}
	rec := c.send(t, method, path, h, body)
	if rec.Code >= 300 {
		return rec.Code, decode[model.Problem](t, rec, "application/problem+json").Detail
	}
	return rec.Code, rec.Body.String()
}

// The desk, left alone, is told once that an agent of its ended its turn, half a
// minute on; it writes to the agent, which takes it, and is told when that turn
// ends; and it ends the task with what came of it.
func TestHearAnswerEnd(t *testing.T) {
	c, terms, task := hearingFixture(t)
	run := task.Agent.RunID
	name := fmt.Sprintf("attn: %s \"Fix the queue\" (agent %s) ", task.ID, task.Agent.ID)
	desk := c.deskRun(t).RunID
	tell := func(at time.Duration, want ...string) {
		t.Helper()
		c.at(at)
		c.srv.tellNews(t.Context())
		if got := terms.wakes(); !slices.Equal(got, want) {
			t.Fatalf("at %v the desk was told %q, want %q", at, got, want)
		}
	}
	c.at(time.Minute)
	c.becomes(t, run, model.ActivityNeedsYou, model.BecauseTurnDone)
	tell(time.Minute)
	if n := c.chiefNowOf(t).News; n == nil || n.Tasks != 1 || n.Waits != "" {
		t.Errorf("news as it gathers: %+v", n)
	}
	tell(89 * time.Second)
	tell(90*time.Second, name+"ended its turn")
	c.takes(desk, name+"ended its turn")
	c.becomes(t, desk, model.ActivityRunning, "")
	c.at(100 * time.Second)
	c.becomes(t, desk, model.ActivityNeedsYou, model.BecauseTurnDone)
	tell(5*time.Minute, name+"ended its turn")
	if ch := c.chiefNowOf(t); ch.News != nil || ch.Desk == nil || ch.Desk.Unread {
		t.Errorf("a turn that attn's line began: news %+v, desk %+v", ch.News, ch.Desk)
	}

	path := "/v1/tasks/" + task.ID
	if code, got := c.asks(t, http.MethodPost, path+"/messages", chiefActor, "m-1", `{"text":"Keep both.\u001b[31m\nThen go on."}`); code != http.StatusCreated || !strings.Contains(got, `"state":"delivered"`) {
		t.Fatalf("message it: %d %s", code, got)
	}
	if code, got := c.asks(t, http.MethodPost, path+"/messages", chiefActor, "m-1", `{"text":"Keep both.\nThen go on."}`); code != http.StatusOK || !strings.Contains(got, `"state":"delivered"`) {
		t.Errorf("the same message again: %d %s", code, got)
	}
	c.node.mu.Lock()
	sent := slices.Clone(c.node.sends)
	c.node.mu.Unlock()
	if want := []string{run + " From your chief of staff: Keep both.\nThen go on."}; !slices.Equal(sent, want) {
		t.Errorf("typed %q, want %q", sent, want)
	}
	c.becomes(t, run, model.ActivityRunning, "")
	if code, why := c.asks(t, http.MethodPost, path+"/messages", chiefActor, "m-2", `{"text":"and this"}`); code != http.StatusConflict || !strings.Contains(why, "it is working") {
		t.Errorf("a message while it works: %d %s", code, why)
	}
	c.at(10 * time.Minute)
	c.becomes(t, run, model.ActivityNeedsYou, model.BecauseTurnDone)
	tell(11*time.Minute, name+"ended its turn") // gathers from here
	tell(12*time.Minute, name+"ended its turn", name+"ended its turn")

	if code, got := c.asks(t, http.MethodPost, path+"/end", chiefActor, "e-1", `{"how":"done","outcome":"PR 12\nis open"}`); code != http.StatusOK || !strings.Contains(got, `"outcome":"PR 12 is open"`) || !strings.Contains(got, `"ended":"done"`) {
		t.Fatalf("end it: %d %s", code, got)
	}
	d, err := c.srv.opts.State.Task(task.ID)
	if err != nil || len(d.Messages) != 1 || d.Messages[0].Text != "Keep both.\nThen go on." || d.Messages[0].Failed != "" || d.Task.Agent.State != model.StateDone {
		t.Errorf("the task ended: %+v, %v", d, err)
	}
	c.takes(desk, name+"ended its turn")
	c.srv.Sync()
	tell(time.Hour, name+"ended its turn", name+"ended its turn") // what it did itself is no news
}

// News is never typed over you: it waits, saying on what, while a terminal showing
// the desk is in use or something may be typed at its prompt.
func TestNewsWaitsForYou(t *testing.T) {
	c, terms, task := hearingFixture(t)
	c.becomes(t, task.Agent.RunID, model.ActivityNeedsYou, model.BecauseApproval)
	c.srv.tellNews(t.Context())
	now := time.Minute
	for _, tt := range []struct {
		err   error
		waits string
	}{
		{node.ErrAttached, "you to leave the desk, or 2 minutes without a key there"},
		{fmt.Errorf("%w: run r-1", node.ErrTyped), "you to send what may be typed at the desk's prompt"},
		{node.ErrNotReady, ""},
		{errors.New("tmux is too old to type"), "attn's tmux, which said: tmux is too old to type"},
	} {
		terms.mu.Lock()
		terms.busy = tt.err
		terms.mu.Unlock()
		c.at(now)
		if again := c.srv.tellNews(t.Context()); !again.Equal(testNow.Add(now + 5*time.Second)) {
			t.Errorf("%v: looks again at %v", tt.err, again)
		}
		now += 5 * time.Second
		if n := c.chiefNowOf(t).News; n == nil || n.Waits != tt.waits {
			t.Errorf("%v: news %+v, want it to wait for %q", tt.err, n, tt.waits)
		}
	}
	if got := terms.wakes(); len(got) != 0 {
		t.Errorf("typed %q over you", got)
	}
	terms.mu.Lock()
	terms.busy = nil
	terms.mu.Unlock()
	c.at(now)
	c.srv.tellNews(t.Context())
	if got := terms.wakes(); len(got) != 1 || !strings.HasSuffix(got[0], "needs an approval, which is the person's to give") {
		t.Errorf("once you left: %q", got)
	}
	if code, why := c.asks(t, http.MethodPost, "/v1/tasks/"+task.ID+"/messages", chiefActor, "m-1", `{"text":"yes"}`); code != http.StatusConflict || !strings.Contains(why, "it needs an approval") {
		t.Errorf("a message to one on an approval: %d %s", code, why)
	}
}

// With no desk running, attn starts it to tell it, in its last conversation; one
// that doesn't start is left alone for longer each time, the chief's view saying
// why; and chief: off starts none.
func TestNewsStartsTheDesk(t *testing.T) {
	c, terms, task := hearingFixture(t)
	session := c.chiefNowOf(t).Desk.SessionID
	c.noDesk()
	c.becomes(t, task.Agent.RunID, model.ActivityNeedsYou, model.BecauseTurnDone)
	c.srv.tellNews(t.Context())
	desks := len(c.node.Starts())

	c.setting(model.ChiefSetting{Off: true})
	c.at(time.Minute)
	c.srv.tellNews(t.Context())
	if got := c.node.Starts()[desks:]; len(got) != 0 || c.chiefNowOf(t).News != nil {
		t.Errorf("chief: off started %+v", got)
	}

	c.setting(model.ChiefSetting{})
	start := c.node.start
	c.setStart(func(context.Context, node.RunSpec) (node.Started, error) {
		return node.Started{}, fmt.Errorf("%w: no tmux here", node.ErrCantStart)
	})
	next := c.srv.tellNews(t.Context())
	c.srv.tellNews(t.Context())
	if got := len(c.node.Starts()) - desks; got != 1 {
		t.Errorf("%d starts of a desk that can't, want 1 (next %v)", got, next)
	}
	if n := c.chiefNowOf(t).News; n == nil || !strings.HasPrefix(n.Waits, "the desk, which attn couldn't start: ") || !strings.Contains(n.Waits, "no tmux here") {
		t.Errorf("news %+v doesn't say why", n)
	}

	c.setStart(start)
	c.at(3 * time.Minute)
	c.srv.tellNews(t.Context())
	got := c.node.Starts()[desks+1:]
	if len(got) != 1 || got[0].Resume != session || !got[0].Typing {
		t.Fatalf("started %+v, want its conversation %s resumed", got, session)
	}
	c.becomes(t, got[0].ID, model.ActivityNeedsYou, model.BecauseTurnDone)
	if d := c.chiefNowOf(t).Desk; d.Unread {
		t.Errorf("a desk attn started by itself lights: %+v", d)
	}
	c.srv.tellNews(t.Context())
	if wakes := terms.wakes(); len(wakes) != 1 {
		t.Errorf("the desk it started was told %q", wakes)
	}
}

// noDesk has the desk's process end.
func (c *chiefFixture) noDesk() {
	c.node.mu.Lock()
	c.node.snap.Runs = slices.DeleteFunc(slices.Clone(c.node.snap.Runs), func(r node.Run) bool { return r.Cwd == c.desk.Home() })
	c.node.mu.Unlock()
	c.srv.Sync()
}

// A desk whose Claude isn't seen yet is started once, however long it takes to open;
// and one that ends before it was told, or that you end, is started again later each
// time, though you may start it whenever you like.
func TestNewsStartsOneDesk(t *testing.T) {
	for _, tt := range []struct {
		name   string
		opens  bool
		starts int
		waits  string
	}{
		{"it waits at something as it opens", false, 1, "the desk, which hasn't opened yet: attn chief shows"},
		{"it ends at once", true, 5, "the desk, which ended before it was told: attn chief starts it"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, terms, task := hearingFixture(t)
			c.noDesk()
			c.becomes(t, task.Agent.RunID, model.ActivityNeedsYou, model.BecauseTurnDone)
			start := c.node.start
			c.setStart(func(ctx context.Context, spec node.RunSpec) (node.Started, error) {
				if tt.opens {
					return start(ctx, spec)
				}
				return node.Started{ID: spec.ID, Key: "run:" + spec.ID}, nil
			})
			desks := len(c.node.Starts())
			for d := time.Duration(0); d < 20*time.Minute; d += 5 * time.Second {
				c.at(d)
				c.srv.tellNews(t.Context())
				if tt.opens {
					c.srv.Sync()
					c.noDesk()
				}
			}
			if got := len(c.node.Starts()) - desks; got != tt.starts {
				t.Errorf("%d starts in 20 minutes, want %d", got, tt.starts)
			}
			if n := c.chiefNowOf(t).News; n == nil || !strings.HasPrefix(n.Waits, tt.waits) {
				t.Errorf("news %+v, want it to wait for %q", n, tt.waits)
			}
			if !tt.opens {
				return
			}
			if code, _, why := c.ask(t, "k-you", ""); code >= 300 {
				t.Fatalf("your own start: %d %s", code, why)
			}
			c.becomes(t, c.deskRun(t).RunID, model.ActivityNeedsYou, model.BecauseTurnDone)
			c.srv.tellNews(t.Context())
			if wakes := terms.wakes(); len(wakes) != 1 {
				t.Errorf("the desk you started was told %q", wakes)
			}
		})
	}
}

// With chief: off a desk that runs on is told nothing, and nothing says that news
// waits; on again, it is told.
func TestChiefOffTellsNothing(t *testing.T) {
	c, terms, task := hearingFixture(t)
	c.becomes(t, task.Agent.RunID, model.ActivityNeedsYou, model.BecauseTurnDone)
	c.srv.tellNews(t.Context())
	c.at(time.Minute)
	terms.busy = node.ErrTyped
	c.srv.tellNews(t.Context())
	if n := c.chiefNowOf(t).News; n == nil || n.Waits != state.WaitsSent || n.TypedSince == nil {
		t.Fatalf("news %+v, want it to wait for your prompt", n)
	}
	terms.busy = nil
	c.setting(model.ChiefSetting{Off: true})
	c.at(2 * time.Minute)
	c.srv.tellNews(t.Context())
	if now := c.chiefNowOf(t); !now.Running || now.News != nil || len(terms.wakes()) != 0 {
		t.Errorf("chief: off: running %v, news %+v, told %q", now.Running, now.News, terms.wakes())
	}
	c.setting(model.ChiefSetting{})
	if n := c.chiefNowOf(t).News; n == nil || n.Waits != "" {
		t.Errorf("on again: news %+v, want it to wait for nothing", n)
	}
	c.srv.tellNews(t.Context())
	if got := terms.wakes(); len(got) != 1 {
		t.Errorf("on again, told %q", got)
	}
}

// What is typed while the desk asks something is the answer, where nothing was
// typed as it began to ask; where something may have been, the terminal is told
// nothing.
func TestDeskAnswered(t *testing.T) {
	c, terms, _ := hearingFixture(t)
	desk := c.deskRun(t).RunID
	for i, empty := range []bool{true, false} {
		terms.empty = empty
		c.at(time.Duration(2*i+1) * time.Minute)
		c.becomes(t, desk, model.ActivityNeedsYou, model.BecauseApproval)
		asked := c.srv.watchAsking(t.Context(), asking{})
		if asked.run != desk || asked.empty != empty {
			t.Fatalf("as it asks: %+v", asked)
		}
		terms.empty = false // you answer it
		if again := c.srv.watchAsking(t.Context(), asked); again != asked {
			t.Errorf("as it asks on: %+v, was %+v", again, asked)
		}
		c.at(time.Duration(2*i+2) * time.Minute)
		c.becomes(t, desk, model.ActivityRunning, "")
		if left := c.srv.watchAsking(t.Context(), asked); left != (asking{}) {
			t.Errorf("once answered: %+v", left)
		}
	}
	if want := []time.Time{testNow.Add(2 * time.Minute)}; !slices.EqualFunc(terms.answered, want, time.Time.Equal) {
		t.Errorf("answered %v, want %v", terms.answered, want)
	}
}

// Each of these is the chief's alone, or its agent's own card's; refusals say why.
func TestHearingRefusals(t *testing.T) {
	c, _, task := hearingFixture(t)
	run, own := task.Agent.RunID, "/v1/tasks/"+task.ID
	c.becomes(t, run, model.ActivityNeedsYou, model.BecauseTurnDone)
	c.attached(run, true)
	for _, tt := range []struct {
		name, method, path, actor, key, body string
		code                                 int
		says                                 string
	}{
		{"your message", http.MethodPost, own + "/messages", "", "k", `{"text":"x"}`, 403, "reply to one yourself"},
		{"your end", http.MethodPost, own + "/end", "", "k", `{"how":"done","outcome":"x"}`, 403, "mark its agent done"},
		{"your quiet", http.MethodPatch, own, "", "", `{"quiet":true}`, 403, "only the chief of staff"},
		{"your line", http.MethodPost, "/v1/chief/say", "", "", `{"text":"x"}`, 403, "only the chief of staff"},
		{"an agent's end", http.MethodPost, own + "/end", "task:" + task.ID, "k", `{"how":"done","outcome":"x"}`, 403, ""},
		{"your own card", http.MethodPatch, "/v1/card", "", "", `{"stands":"x"}`, 403, "only an agent the chief of staff started"},
		{"the chief's own card", http.MethodPatch, "/v1/card", chiefActor, "", `{"stands":"x"}`, 403, ""},
		{"no key", http.MethodPost, own + "/messages", chiefActor, "", `{"text":"x"}`, 400, "Idempotency-Key"},
		{"no text", http.MethodPost, own + "/messages", chiefActor, "k", `{"text":" "}`, 400, "text is required"},
		{"no outcome", http.MethodPost, own + "/end", chiefActor, "k", `{"how":"done","outcome":""}`, 400, "outcome is required"},
		{"another end", http.MethodPost, own + "/end", chiefActor, "k", `{"how":"failed","outcome":"x"}`, 400, "how is done or dropped"},
		{"no quiet", http.MethodPatch, own, chiefActor, "", `{}`, 400, "quiet is required"},
		{"no such task", http.MethodPost, "/v1/tasks/t-0/messages", chiefActor, "k", `{"text":"x"}`, 404, "you have no task t-0"},
		{"in your terminal", http.MethodPost, own + "/messages", chiefActor, "k", `{"text":"x"}`, 409, "the person has its terminal open"},
		{"an end in your terminal", http.MethodPost, own + "/end", chiefActor, "k", `{"how":"dropped","outcome":"x"}`, 409, "the person has its terminal open"},
		{"a title of its own", http.MethodPatch, "/v1/card", "task:" + task.ID, "", `{"title":"x"}`, 400, "the rest isn't yours"},
		{"no task's card", http.MethodPatch, "/v1/card", "task:t-0", "", `{"stands":"x"}`, 404, "attn doesn't see your session yet"},
	} {
		if code, why := c.asks(t, tt.method, tt.path, tt.actor, tt.key, tt.body); code != tt.code || !strings.Contains(why, tt.says) {
			t.Errorf("%s: %d %s, want %d saying %q", tt.name, code, why, tt.code, tt.says)
		}
	}
	if d, err := c.srv.opts.State.Task(task.ID); err != nil || d.Task.Phase != model.TaskStarted || len(d.Messages) != 0 {
		t.Errorf("after refusals: %+v, %v", d, err)
	}
}

// The chief's line for you shows until you ask for the desk; past the day's it is
// told so.
func TestTellPerson(t *testing.T) {
	c, _, _ := hearingFixture(t)
	for i := range 30 {
		if code, why := c.asks(t, http.MethodPost, "/v1/chief/say", chiefActor, "", fmt.Sprintf(`{"text":"line %d"}`, i)); code != http.StatusOK {
			t.Fatalf("line %d: %d %s", i, code, why)
		}
	}
	if code, why := c.asks(t, http.MethodPost, "/v1/chief/say", chiefActor, "", `{"text":"one more"}`); code != http.StatusTooManyRequests || !strings.Contains(why, "30 lines") {
		t.Errorf("one more: %d %s", code, why)
	}
	if got := c.chiefNowOf(t).Says; len(got) != 1 || got[0].Text != "line 29" {
		t.Errorf("it says %+v", got)
	}
	if code, _, why := c.ask(t, "k-go", ""); code != http.StatusOK {
		t.Fatalf("go to the desk: %d %s", code, why)
	}
	if got := c.chiefNowOf(t).Says; got != nil {
		t.Errorf("once you went to it: %+v", got)
	}
}

// An agent of the chief's writes its own card alone, as the agent, over attn mcp;
// your lines stay, and it is told which.
func TestOwnCard(t *testing.T) {
	c, _, task := hearingFixture(t)
	other := startTaskIn(t.TempDir())
	other.Title = "Another"
	_, another, _ := c.give(t, chiefActor, "k-2", other)
	card, err := c.srv.opts.State.Card(task.Agent.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.srv.opts.State.WriteCard(task.Agent.ID, model.AuthorYou, card.Version, model.CardPatch{NextStep: new("mine")}, testNow); err != nil {
		t.Fatal(err)
	}
	cat, err := c.srv.tools()
	if err != nil {
		t.Fatal(err)
	}
	res, err := cat.Call(t.Context(), model.TaskActor+task.ID, "card", []byte(`{"stands":"half done","next_step":"theirs"}`))
	if err != nil || !strings.Contains(string(res), "Written, but for the lines the person wrote, which stay: next_step.") {
		t.Fatalf("card: %s, %v", res, err)
	}
	if card, err = c.srv.opts.State.Card(task.Agent.ID, nil); err != nil || card.Stands.Value != "half done" || card.Stands.By != model.AuthorAgent || card.NextStep.Value != "mine" {
		t.Errorf("its card: %+v, %v", card, err)
	}
	if card, err = c.srv.opts.State.Card(another.Agent.ID, nil); err != nil || card.Stands.Value != "" {
		t.Errorf("another's card: %+v, %v", card, err)
	}
}

// hearingExchanges are what the routes of what the chief hears and does answer,
// one of each kind.
func hearingExchanges(t *testing.T) []exchange {
	t.Helper()
	c, terms, task := hearingFixture(t)
	var out []exchange
	keep := func(method, path, actor, key string, code int, body string) {
		t.Helper()
		h := http.Header{"Content-Type": {"application/json"}, actorHeader: {actor}}
		if key != "" {
			h.Set("Idempotency-Key", key)
		}
		rec := c.send(t, method, path, h, body)
		if rec.Code != code {
			t.Errorf("%s %s: %d, want %d: %s", method, path, rec.Code, code, rec.Body)
		}
		out = append(out, exchange{method, path, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String()})
	}
	const post, patch, chiefs = http.MethodPost, http.MethodPatch, chiefActor
	own := "/v1/tasks/" + task.ID
	keep(patch, own, chiefs, "", 200, `{"quiet":true}`)
	keep(http.MethodGet, own, "", "", 200, "")
	keep(patch, own, chiefs, "", 200, `{"quiet":false}`)
	keep(patch, own, chiefs, "", 400, `{}`)
	keep(patch, own, "you", "", 403, `{"quiet":true}`)
	keep(patch, "/v1/tasks/t-0", chiefs, "", 404, `{"quiet":true}`)

	card, err := c.srv.opts.State.Card(task.Agent.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.srv.opts.State.WriteCard(task.Agent.ID, model.AuthorYou, card.Version, model.CardPatch{NextStep: new("mine")}, testNow); err != nil {
		t.Fatal(err)
	}
	keep(patch, "/v1/card", model.TaskActor+task.ID, "", 200, `{"stands":"half done","next_step":"theirs","steps":[{"text":"find it","state":"done"},{"text":"fix it","state":"doing"}]}`)
	keep(patch, "/v1/card", model.TaskActor+task.ID, "", 400, `{"goal":"mine"}`)
	keep(patch, "/v1/card", chiefs, "", 403, `{"stands":"x"}`)
	keep(patch, "/v1/card", model.TaskActor+"t-0", "", 404, `{"stands":"x"}`)
	keep(http.MethodGet, "/v1/agents/"+task.Agent.ID+"/events", "", "", 200, "")

	keep(post, own+"/messages", chiefs, "m-1", 409, `{"text":"x"}`) // it works
	c.becomes(t, task.Agent.RunID, model.ActivityNeedsYou, model.BecauseTurnDone)
	keep(post, own+"/messages", chiefs, "m-1", 201, `{"text":"go on"}`)
	keep(post, own+"/messages", chiefs, "m-1", 200, `{"text":"go on"}`)
	keep(post, own+"/messages", chiefs, "m-1", 422, `{"text":"stop"}`)
	keep(post, own+"/messages", chiefs, "m-2", 400, `{"text":""}`)
	keep(post, own+"/messages", "you", "m-2", 403, `{"text":"x"}`)
	keep(post, "/v1/tasks/t-0/messages", chiefs, "m-2", 404, `{"text":"x"}`)
	c.node.send = func(context.Context, string, node.Reply) error { return node.ErrNoRun }
	keep(post, own+"/messages", chiefs, "m-3", 201, `{"text":"again"}`)
	keep(http.MethodGet, own, "", "", 200, "")

	keep(post, "/v1/chief/say", chiefs, "", 200, `{"text":"look"}`)
	keep(post, "/v1/chief/say", chiefs, "", 400, `{"text":""}`)
	keep(post, "/v1/chief/say", "you", "", 403, `{"text":"look"}`)
	keep(post, "/v1/chief/say", chiefs, "", 200, `{"text":"This or that?","task":"`+task.ID+`","why":"It ships today.","choices":["This","That"],"suggest":1}`)
	keep(post, "/v1/chief/say", chiefs, "", 400, `{"text":"This or that?","choices":["This"]}`)
	keep(post, "/v1/chief/say", chiefs, "", 404, `{"text":"This or that?","task":"t-0"}`)
	keep(http.MethodGet, "/v1/chief", "", "", 200, "")
	keep(post, "/v1/chief/lines/2/answer", chiefs, "", 403, `{"text":"This"}`)
	keep(post, "/v1/chief/lines/2/answer", model.TaskActor+task.ID, "", 403, `{"text":"This"}`)
	keep(post, "/v1/chief/lines/2/answer", "", "", 400, `{"text":""}`)
	keep(post, "/v1/chief/lines/x/answer", "", "", 404, `{"text":"This"}`)
	keep(post, "/v1/chief/lines/2/answer", "", "", 200, `{"text":"This"}`)
	keep(post, "/v1/chief/lines/2/answer", "", "", 409, `{"text":"That"}`)
	c.at(time.Minute)
	terms.busy = node.ErrTyped
	c.srv.tellNews(t.Context())
	c.at(2 * time.Minute)
	c.srv.tellNews(t.Context())
	keep(http.MethodGet, "/v1/chief", "", "", 200, "")
	for range 28 {
		if _, err := c.srv.opts.State.Say(model.TellPerson{Text: "look"}, c.srv.opts.Now()); err != nil {
			t.Fatal(err)
		}
	}
	keep(post, "/v1/chief/say", chiefs, "", 429, `{"text":"look"}`)

	c.attached(task.Agent.RunID, true)
	keep(post, own+"/end", chiefs, "e-1", 409, `{"how":"done","outcome":"x"}`)
	c.attached(task.Agent.RunID, false)
	keep(post, own+"/end", chiefs, "e-1", 400, `{"how":"failed","outcome":"x"}`)
	keep(post, own+"/end", "you", "e-1", 403, `{"how":"done","outcome":"x"}`)
	keep(post, "/v1/tasks/t-0/end", chiefs, "e-1", 404, `{"how":"done","outcome":"x"}`)
	keep(post, own+"/end", chiefs, "e-1", 200, `{"how":"done","outcome":"the PR is open","checked":"the tests pass","unchecked":"Windows"}`)
	keep(patch, own, chiefs, "", 409, `{"quiet":true}`)
	return out
}

// A task given in a turn that attn's line began goes on with what you asked for
// then, not with attn's words.
func TestTaskInAWakesTurn(t *testing.T) {
	c, terms, task := hearingFixture(t)
	c.becomes(t, task.Agent.RunID, model.ActivityNeedsYou, model.BecauseTurnDone)
	c.srv.tellNews(t.Context())
	c.at(time.Minute)
	c.srv.tellNews(t.Context())
	wakes := terms.wakes()
	if len(wakes) != 1 {
		t.Fatalf("told %q", wakes)
	}
	c.takes(c.deskRun(t).RunID, wakes[0])
	c.node.mu.Lock()
	c.node.transcripts = saidAt{testNow.Add(time.Minute), wakes[0]}
	c.node.mu.Unlock()
	c.becomes(t, c.deskRun(t).RunID, model.ActivityRunning, "")
	next := startTaskIn(t.TempDir())
	next.Title = "The rest"
	code, got, why := c.give(t, chiefActor, "k-2", next)
	if code != http.StatusCreated {
		t.Fatalf("give the rest: %d %s", code, why)
	}
	first, err := c.srv.opts.State.Task(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.srv.opts.State.Task(got.ID)
	if err != nil || second.Request.ID != first.Request.ID || !strings.Contains(second.Prompt, "> tidy the cards") || strings.Contains(second.Prompt, "attn: ") {
		t.Errorf("the rest: request %+v, %v, told\n%s", second.Request, err, second.Prompt)
	}
	if !errors.Is(c.srv.opts.State.EndTask("t-0", model.EndTask{How: model.TaskDone, Outcome: "x"}, "", "k", testNow), state.ErrNotFound) {
		t.Error("ended no task")
	}
}

// saidAt is a desk's transcript whose newest prompt, text, came at at.
type saidAt struct {
	at   time.Time
	text string
}

func (p saidAt) Read(_ context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	return model.Transcript{SessionID: q.SessionID, Records: []model.Record{{ID: "u2", At: p.at, Kind: model.RecordPrompt, Text: p.text}}}, nil
}
