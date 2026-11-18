package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samsar/attn/internal/chief"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/mcpserver"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store/sqlite"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// deskHarness is a harness that hosts the desk: its recipe is recipe's
// arguments plus its spec's environment with DESK=1, or it is refused while
// too old says so.
type deskHarness struct {
	mu     sync.Mutex
	tooOld string
}

func (*deskHarness) ID() string   { return "claude" }
func (*deskHarness) Name() string { return "Claude Code" }
func (*deskHarness) Observe(context.Context) (harness.Observation, error) {
	return harness.Observation{}, nil
}
func (*deskHarness) Launch(node.RunSpec) (harness.Command, error) { return harness.Command{}, nil }
func (*deskHarness) Matches([]string) bool                        { return false }

func (h *deskHarness) Desk(spec harness.DeskSpec) (harness.DeskRecipe, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.tooOld != "" {
		return harness.DeskRecipe{}, &harness.NoDesk{Reason: h.tooOld}
	}
	return harness.DeskRecipe{
		Args:  []string{"--restricted", "--settings", filepath.Join(spec.Config, "settings.json")},
		Env:   append(slices.Clone(spec.Env), "DESK=1"),
		Files: []harness.DeskFile{{Name: "system-prompt.md", Data: []byte(spec.Prompt)}, {Name: "settings.json", Data: []byte("{}\n")}},
	}, nil
}

// chiefFixture is a fixture whose node starts runs, with the chief's desk in
// an attn home of the test's, configured by set. A run the node starts shows
// in its next observation, needing you, until it ends.
type chiefFixture struct {
	*fixture
	desk    *chief.Desk
	harness *deskHarness
	home    home.Home
	// mu guards set and also, which the desk reads from the errands' goroutine
	// while a test changes them.
	mu  sync.Mutex
	set *model.ChiefSetting
	// also is the harnesses besides claude that the node runs, each the desk's
	// harness under that id.
	also []string
	db   *sqlite.DB
}

// setting sets the chief setting the desk reads.
func (c *chiefFixture) setting(s model.ChiefSetting) {
	c.mu.Lock()
	defer c.mu.Unlock()
	*c.set = s
}

func newChiefFixture(t *testing.T, runs ...node.Run) *chiefFixture {
	t.Helper()
	// The fixture opts into card errands so tests that exercise them don't
	// each say so; a test of the default (off) sets model.ChiefSetting{}, and
	// one of memory's turns them on.
	c := &chiefFixture{harness: &deskHarness{}, home: home.Home{Path: t.TempDir()}, set: &model.ChiefSetting{Errands: model.ErrandKinds{Cards: true}},
		db: sqlitetest.Open(t)}
	c.desk = c.deskOf(deskBuild)
	c.fixture = newFixture(t, func(o *Options) {
		o.State = newTestState(t, c.db, func(so *state.Options) { so.Hosts, so.ChiefHome = true, c.desk.Home() })
		o.LoginEnv = func(context.Context) ([]string, error) { return []string{"HOME=/Users/test", "SHELL=/bin/zsh"}, nil }
		o.Chief, o.Build, o.Memory = c.desk, deskBuild, c.db
	}, runs...)
	c.node.start = func(_ context.Context, spec node.RunSpec) (node.Started, error) {
		r := testRun("pid:42:1", model.ActivityNeedsYou, model.BecauseTurnDone)
		r.Cwd, r.Terminal, r.RunID = spec.Dir, model.TerminalTmux, spec.ID
		r.Conversation = node.Conversation{SessionID: "00000000-0000-4000-8000-0000000000c1", Title: "chief"}
		if spec.Resume != "" {
			r.Key, r.Conversation.SessionID = "pid:44:1", spec.Resume
		}
		c.node.mu.Lock()
		c.node.snap.Runs = append(c.node.snap.Runs, r)
		c.node.mu.Unlock()
		return node.Started{ID: spec.ID, Key: r.Key}, nil
	}
	return c
}

// deskOf is the fixture's desk, in its home, started by build b.
func (c *chiefFixture) deskOf(b model.Build) *chief.Desk {
	return chief.New(chief.Options{
		Home: c.home, Attn: "/opt/attn/bin/attn", Build: b, Now: func() time.Time { return testNow },
		Tools: chief.Tools{Instructions: mcpserver.ChiefInstructions, Ask: mcpserver.Asked()},
		Harness: func(id string) (harness.Harness, bool) {
			c.mu.Lock()
			defer c.mu.Unlock()
			return c.harness, id == "claude" || slices.Contains(c.also, id)
		},
		Setting: func() model.ChiefSetting {
			c.mu.Lock()
			defer c.mu.Unlock()
			return *c.set
		},
	})
}

// ask is POST /v1/chief under key, with body.
func (c *chiefFixture) ask(t *testing.T, key, body string) (int, model.Chief, string) {
	t.Helper()
	h := http.Header{"Content-Type": {"application/json"}}
	if key != "" {
		h.Set("Idempotency-Key", key)
	}
	rec := c.send(t, http.MethodPost, "/v1/chief", h, body)
	if rec.Code >= 300 {
		return rec.Code, model.Chief{}, decode[model.Problem](t, rec, "application/problem+json").Detail
	}
	return rec.Code, decode[model.Chief](t, rec, "application/json"), ""
}

// chiefNowOf is GET /v1/chief.
func (c *chiefFixture) chiefNowOf(t *testing.T) model.Chief {
	t.Helper()
	rec := c.do(t, http.MethodGet, "/v1/chief", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/chief: %d %s", rec.Code, rec.Body)
	}
	return decode[model.Chief](t, rec, "application/json")
}

// endDesk ends the desk's run, its harness exiting while attn's tmux runs on.
func (c *chiefFixture) endDesk(t *testing.T) {
	t.Helper()
	c.node.set()
	c.srv.Sync()
	c.srv.judgeHosting(t.Context(), model.HostLocal, c.srv.opts.Node)
}

// setStart has the fixture's node start runs with start.
func (c *chiefFixture) setStart(start func(context.Context, node.RunSpec) (node.Started, error)) {
	c.node.mu.Lock()
	defer c.node.mu.Unlock()
	c.node.start = start
}

// askFrom is POST /v1/chief under key with body as the body reader, from a
// client whose request ctx ends; it returns the recorder.
func (c *chiefFixture) askFrom(ctx context.Context, key string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chief", body)
	req.Header.Set("Idempotency-Key", key)
	rec := httptest.NewRecorder()
	c.srv.Handler().ServeHTTP(rec, req)
	return rec
}

// POST /v1/chief starts the desk in its home with its harness's recipe, in
// the asker's environment plus attn's home, its configuration written
// outside its home; asked again, it answers with the running desk.
func TestStartChief(t *testing.T) {
	c := newChiefFixture(t)
	if got := c.chiefNowOf(t); got.Running || got.Desk != nil || got.Harness != "claude" || got.Home != c.home.Chief() ||
		got.Config != filepath.Join(c.home.ChiefConfig(), "claude") || got.CantStart != "" || got.Off {
		t.Errorf("before any: %+v", got)
	}
	code, got, why := c.ask(t, "k-chief-1", `{"env":["HOME=/Users/test","ATTN_INTERNAL=1"]}`)
	if code != http.StatusCreated {
		t.Fatalf("POST: %d %s", code, why)
	}
	if !got.Running || got.Run == nil || got.Run.ID != state.RunID("k-chief-1") || got.Desk == nil || got.Desk.State != model.StateNeedsYou {
		t.Errorf("the desk started: %+v", got)
	}
	starts := c.node.Starts()
	if len(starts) != 1 {
		t.Fatalf("%d starts, want 1", len(starts))
	}
	spec := starts[0]
	wantEnv := []string{"HOME=/Users/test", "ATTN_INTERNAL=1", "ATTN_HOME=" + c.home.Path, "DESK=1"}
	if spec.Harness != "claude" || spec.Dir != c.home.Chief() || spec.Resume != "" ||
		!slices.Equal(spec.Args, []string{"--restricted", "--settings", filepath.Join(c.home.ChiefConfig(), "claude", "settings.json")}) ||
		!slices.Equal(spec.Env, wantEnv) {
		t.Errorf("started %+v", spec)
	}
	if _, err := os.Stat(filepath.Join(c.home.ChiefConfig(), "claude", "settings.json")); err != nil {
		t.Errorf("its configuration: %v", err)
	}
	if !strings.Contains(c.log.String(), `"msg":"started the chief's desk","run":"`+got.Run.ID+`","resumed":false,"harness":"claude"`) {
		t.Errorf("the log doesn't say the desk started:\n%s", c.log)
	}
	if b := decode[model.Board](t, c.do(t, http.MethodGet, "/v1/views/board", nil), "application/json"); b.Counts.NeedsYou != 0 {
		t.Errorf("the desk is counted on the board: %+v", b.Counts)
	}

	if code, again, why := c.ask(t, "k-chief-2", ""); code != http.StatusOK || again.Desk == nil || again.Desk.ID != got.Desk.ID {
		t.Errorf("asked again: %d %+v %s", code, again, why)
	}
	if len(c.node.Starts()) != 1 {
		t.Errorf("%d starts, want the one", len(c.node.Starts()))
	}
	if code, _, _ := c.ask(t, "", ""); code != http.StatusBadRequest {
		t.Errorf("no key: %d", code)
	}
	if code, _, _ := c.ask(t, "k-chief-4", `{"env":["NOEQUALS"]}`); code != http.StatusBadRequest {
		t.Errorf("a bad env: %d", code)
	}
}

// The desk's runs record their harness in attn.db, like every hosted run, as
// does the desk's agent, including a resume's run. Resuming its conversation
// after the chief moved to another harness is refused with nothing started,
// since a conversation keeps its harness.
func TestChiefRecordsItsHarness(t *testing.T) {
	c := newChiefFixture(t)
	if code, _, why := c.ask(t, "k-chief-1", ""); code != http.StatusCreated {
		t.Fatalf("POST: %d %s", code, why)
	}
	desk := c.chiefNowOf(t).Desk
	c.endDesk(t)
	c.node.transcripts = present{}
	if code, got, why := c.ask(t, "k-chief-2", ""); code != http.StatusCreated || !got.Running {
		t.Fatalf("resumed: %d %+v %s", code, got, why)
	}
	runs, err := c.db.HostedIn(t.Context(), c.home.Chief())
	if err != nil || len(runs) != 2 {
		t.Fatalf("the desk's runs: %+v, %v; want its start and its resume", runs, err)
	}
	for _, r := range runs {
		if r.Harness != "claude" {
			t.Errorf("the desk's run %s records harness %q, want claude", r.RunID, r.Harness)
		}
	}
	if a, err := c.db.Agent(t.Context(), desk.ID); err != nil || a.Harness != "claude" {
		t.Errorf("the desk's agent: %+v, %v; want harness claude", a, err)
	}

	c.endDesk(t)
	c.mu.Lock()
	c.also, *c.set = []string{"other"}, model.ChiefSetting{Harness: "other"}
	c.mu.Unlock()
	code, _, why := c.ask(t, "k-chief-3", "")
	if code != http.StatusConflict || !strings.Contains(why, "its conversation is claude's, and the chief runs on other now") {
		t.Errorf("a resume on another harness: %d %q, want 409 saying the conversation is claude's", code, why)
	}
	if n := len(c.node.Starts()); n != 2 {
		t.Errorf("%d starts, want the two before", n)
	}
}

// Asked with no environment, the desk starts in your login shell's.
func TestStartChiefInYourLoginShell(t *testing.T) {
	c := newChiefFixture(t)
	if code, _, why := c.ask(t, "k-chief-1", ""); code != http.StatusCreated {
		t.Fatalf("POST: %d %s", code, why)
	}
	if env := c.node.Starts()[0].Env; !slices.Equal(env, []string{"HOME=/Users/test", "SHELL=/bin/zsh", "ATTN_HOME=" + c.home.Path, "DESK=1"}) {
		t.Errorf("env %q", env)
	}
}

// Once it has ended, attn chief resumes its last conversation with the
// current recipe; with new, it begins another.
func TestChiefResumesItsLastConversation(t *testing.T) {
	c := newChiefFixture(t)
	if code, _, why := c.ask(t, "k-chief-1", ""); code != http.StatusCreated {
		t.Fatalf("POST: %d %s", code, why)
	}
	first := c.chiefNowOf(t).Desk
	c.endDesk(t)
	if got := c.chiefNowOf(t); got.Running || got.Desk == nil || got.Desk.ID != first.ID {
		t.Fatalf("ended: %+v", got)
	}
	c.node.transcripts = present{}
	code, got, why := c.ask(t, "k-chief-2", `{"env":["HOME=/Users/test"]}`)
	if code != http.StatusCreated || !got.Running || got.Desk == nil || got.Desk.ID != first.ID {
		t.Fatalf("resumed: %d %+v %s", code, got, why)
	}
	resume := c.node.Starts()[1]
	if resume.Resume != first.SessionID || resume.Dir != c.home.Chief() || !slices.Contains(resume.Env, "DESK=1") || !slices.Contains(resume.Args, "--restricted") {
		t.Errorf("the resume: %+v", resume)
	}
	if !strings.Contains(c.log.String(), `"msg":"started the chief's desk","run":"`+got.Run.ID+`","resumed":true,"harness":"claude"}`) {
		t.Errorf("the log doesn't say the desk started, resumed:\n%s", c.log)
	}

	c.endDesk(t)
	if code, got, why := c.ask(t, "k-chief-3", `{"new":true}`); code != http.StatusCreated || !got.Running {
		t.Fatalf("a new one: %d %+v %s", code, got, why)
	}
	if fresh := c.node.Starts()[2]; fresh.Resume != "" || fresh.Begin != "" {
		t.Errorf("a new one resumed: %+v", fresh)
	}
}

// The desk's Claude exits while attn's tmux is listed, its pane still open:
// the desk doesn't run, so attn chief resumes it instead of answering with
// the ended desk, and attn chief --new begins another instead of being
// refused.
func TestChiefEndedAsItsPaneCloses(t *testing.T) {
	c := newChiefFixture(t)
	code, got, why := c.ask(t, "k-chief-1", "")
	if code != http.StatusCreated {
		t.Fatalf("POST: %d %s", code, why)
	}
	first := got.Desk
	c.node.mu.Lock()
	c.node.hosting = node.Hosting{Server: "4242@1791858682", Runs: []string{got.Run.ID}}
	c.node.mu.Unlock()
	c.endDesk(t)
	if got := c.chiefNowOf(t); got.Running || got.Desk == nil || got.Desk.ID != first.ID || got.Desk.Activity != model.ActivityEnded {
		t.Fatalf("ended, its pane open: %+v; want it not running", got)
	}
	c.node.transcripts = present{}
	code, got, why = c.ask(t, "k-chief-2", "")
	if code != http.StatusCreated || !got.Running || got.Desk == nil || got.Desk.ID != first.ID || got.Desk.Activity == model.ActivityEnded {
		t.Fatalf("resumed: %d %+v %s", code, got, why)
	}
	if starts := c.node.Starts(); len(starts) != 2 || starts[1].Resume != first.SessionID {
		t.Errorf("%d starts, the last %+v; want the desk's conversation resumed", len(starts), starts[len(starts)-1])
	}

	c.endDesk(t)
	if code, got, why := c.ask(t, "k-chief-3", `{"new":true}`); code != http.StatusCreated || !got.Running {
		t.Fatalf("a new one: %d %+v %s", code, got, why)
	}
	if starts := c.node.Starts(); len(starts) != 3 || starts[2].Resume != "" {
		t.Errorf("%d starts, the last %+v; want a new desk", len(starts), starts[len(starts)-1])
	}
}

// When attn won't start the desk it says why, as GET does: chief: off,
// another harness, its harness too old, or a hosted run already runs there.
func TestStartChiefRefused(t *testing.T) {
	for _, tt := range []struct {
		name   string
		set    model.ChiefSetting
		tooOld string
		why    string
	}{
		{"chief: off", model.ChiefSetting{Off: true}, "", "config.yaml says chief: off"},
		{"another harness", model.ChiefSetting{Harness: "opencode"}, "", `attn has no harness "opencode"`},
		{"Claude too old", model.ChiefSetting{}, "the chief needs Claude Code 2.1.304 or later", "2.1.304 or later"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := newChiefFixture(t)
			c.setting(tt.set)
			c.harness.mu.Lock()
			c.harness.tooOld = tt.tooOld
			c.harness.mu.Unlock()
			code, _, why := c.ask(t, "k-chief-1", "")
			if code != http.StatusConflict || !strings.Contains(why, tt.why) {
				t.Errorf("POST: %d %q, want 409 saying %q", code, why, tt.why)
			}
			if got := c.chiefNowOf(t); !strings.Contains(got.CantStart, tt.why) || got.Off != tt.set.Off {
				t.Errorf("GET: %+v", got)
			}
			if len(c.node.Starts()) != 0 {
				t.Error("a refused desk started")
			}
			if !strings.Contains(c.log.String(), `"msg":"the chief's desk didn't start","cause":"chief_refused","why":"`) {
				t.Errorf("the log doesn't say why:\n%s", c.log)
			}
		})
	}
}

// A new desk asked for again under its key, as a client whose answer was
// lost does, gets the desk that request began, not a refusal for one already
// running.
func TestNewChiefRetriedUnderItsKey(t *testing.T) {
	c := newChiefFixture(t)
	code, first, why := c.ask(t, "k-chief-1", `{"new":true}`)
	if code != http.StatusCreated || first.Run == nil {
		t.Fatalf("POST: %d %+v %s", code, first, why)
	}
	code, again, why := c.ask(t, "k-chief-1", `{"new":true}`)
	if code != http.StatusOK || !again.Running || again.Run == nil || again.Run.ID != first.Run.ID {
		t.Errorf("asked again under its key: %d %+v %s; want 200 with run %s", code, again, why, first.Run.ID)
	}
	if n := len(c.node.Starts()); n != 1 {
		t.Errorf("%d starts, want 1", n)
	}
}

// A client that leaves as the desk resumes (ctrl-c on attn chief, the board
// quitting) leaves the resume going: it settles as the desk comes up, so once
// the desk ends attn chief resumes it again and never answers with a run
// that is gone.
func TestChiefResumeOutlivesItsClient(t *testing.T) {
	c := newChiefFixture(t)
	if code, _, why := c.ask(t, "k-chief-1", ""); code != http.StatusCreated {
		t.Fatalf("POST: %d %s", code, why)
	}
	desk := c.chiefNowOf(t).Desk
	c.endDesk(t)
	c.node.transcripts = present{}
	start := c.node.start
	starting, left := make(chan struct{}), make(chan struct{})
	var startCtxErr error
	c.setStart(func(ctx context.Context, spec node.RunSpec) (node.Started, error) {
		close(starting)
		<-left
		startCtxErr = ctx.Err()
		return start(ctx, spec)
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.askFrom(ctx, "k-chief-2", nil)
	}()
	<-starting
	cancel()
	close(left)
	<-done
	c.setStart(start)
	if startCtxErr != nil {
		t.Errorf("the resume's start ended with its client: %v", startCtxErr)
	}
	if got := c.chiefNowOf(t); !got.Running || got.Desk == nil || got.Desk.ID != desk.ID {
		t.Fatalf("resumed, its client gone: %+v", got)
	}

	c.endDesk(t)
	if got := c.chiefNowOf(t); got.Running {
		t.Fatalf("ended: %+v, want it not running", got)
	}
	if code, got, why := c.ask(t, "k-chief-3", ""); code != http.StatusCreated || !got.Running {
		t.Errorf("asked once it ended: %d %+v %s; want it resumed again", code, got, why)
	}
	if starts := c.node.Starts(); len(starts) != 3 || starts[2].Resume != desk.SessionID {
		t.Errorf("started %+v, want the desk, then two resumes", starts)
	}
}

// eofSignal reads as r does, and closes eof once r has none left.
type eofSignal struct {
	r    io.Reader
	eof  chan struct{}
	once sync.Once
}

func (e *eofSignal) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if errors.Is(err, io.EOF) {
		e.once.Do(func() { close(e.eof) })
	}
	return n, err
}

// Asked for twice at once, the desk starts once: the second ask waits for
// the first (here, while it reads your login shell), then answers with the
// desk it started.
func TestChiefStartsOneAtATime(t *testing.T) {
	c := newChiefFixture(t)
	reading, release := make(chan struct{}), make(chan struct{})
	var (
		mu    sync.Mutex
		reads int
	)
	c.srv.opts.LoginEnv = func(context.Context) ([]string, error) {
		mu.Lock()
		reads++
		first := reads == 1
		mu.Unlock()
		if first {
			close(reading)
			<-release
		}
		return []string{"HOME=/Users/test"}, nil
	}
	answers := make(chan *httptest.ResponseRecorder, 2)
	go func() { answers <- c.askFrom(t.Context(), "k-chief-1", nil) }()
	<-reading
	read := &eofSignal{r: strings.NewReader(""), eof: make(chan struct{})}
	go func() { answers <- c.askFrom(t.Context(), "k-chief-2", read) }()
	<-read.eof // the second ask is past its body, at the desk's lock
	close(release)
	byCode := map[int]model.Chief{}
	for range 2 {
		rec := <-answers
		byCode[rec.Code] = decode[model.Chief](t, rec, "application/json")
	}
	started, answered := byCode[http.StatusCreated], byCode[http.StatusOK]
	if started.Run == nil || answered.Run == nil || answered.Run.ID != started.Run.ID {
		t.Errorf("answered %+v, want a 201 and a 200 with its run", byCode)
	}
	if n := len(c.node.Starts()); n != 1 || reads != 1 {
		t.Errorf("%d starts, %d reads of your login shell; want one of each", n, reads)
	}
}

// A desk whose Claude exits as it resumes says so in the chief's words, then
// gives how to see why, before --new: the command that starts it by hand in
// its home with its recipe, resuming its conversation or, if it never began,
// beginning it again; never its environment, and never a bare claude, which
// would start an ordinary agent on the desk's conversation.
func TestChiefResumeExited(t *testing.T) {
	for _, tt := range []struct {
		name  string
		begun bool
		flag  string
		words string
	}{
		{"its conversation begun", true, "--resume", "the chief's Claude exited as it resumed its conversation"},
		{"its conversation never begun", false, "--session-id", "the chief's Claude exited as it began its conversation again"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := newChiefFixture(t)
			if !tt.begun {
				start := c.node.start
				c.setStart(func(ctx context.Context, spec node.RunSpec) (node.Started, error) {
					started, err := start(ctx, spec)
					c.node.mu.Lock()
					c.node.snap.Runs[len(c.node.snap.Runs)-1].Conversation.Title = "" // no message sent in it
					c.node.mu.Unlock()
					return started, err
				})
			}
			if code, _, why := c.ask(t, "k-chief-1", ""); code != http.StatusCreated {
				t.Fatalf("POST: %d %s", code, why)
			}
			desk := c.chiefNowOf(t).Desk
			c.endDesk(t)
			if tt.begun {
				c.node.transcripts = present{}
			}
			c.setStart(func(context.Context, node.RunSpec) (node.Started, error) {
				return node.Started{}, fmt.Errorf("start run: %w", node.ErrExited)
			})
			code, _, why := c.ask(t, "k-chief-2", "")
			recipe := []string{"--restricted", "--settings", filepath.Join(c.home.ChiefConfig(), "claude", "settings.json")}
			cmd := model.RunRequest{Dir: c.home.Chief(), Args: append([]string{tt.flag, desk.SessionID}, recipe...)}.Command()
			want := tt.words + "; to see why, run this in a terminal: " + cmd
			if code != http.StatusConflict || why != "attn couldn't resume the chief's last conversation: "+want+"; attn chief --new begins another" {
				t.Errorf("POST: %d %q\nwant it saying %q", code, why, want)
			}
			if d := c.chiefNowOf(t).Desk; d == nil || d.Detail != "couldn't resume: "+want {
				t.Errorf("the desk: %+v\nwant it saying %q", d, want)
			}
		})
	}
}

// The log says the desk started once its harness listed it, begun or
// resumed; otherwise, if Claude hadn't listed it when attn stopped waiting,
// that it is starting, with a resume's operation state.
func TestChiefStartLogged(t *testing.T) {
	c := newChiefFixture(t)
	if code, _, why := c.ask(t, "k-chief-1", ""); code != http.StatusCreated {
		t.Fatalf("POST: %d %s", code, why)
	}
	c.endDesk(t)
	c.node.transcripts = present{}
	c.setStart(nil) // Claude never lists it
	code, got, why := c.ask(t, "k-chief-2", "")
	if code != http.StatusCreated || !got.Running || got.Run == nil || got.Run.ID != state.RunID("k-chief-2") {
		t.Fatalf("resumed, not listed: %d %+v %s", code, got, why)
	}
	if !strings.Contains(c.log.String(), `"msg":"the chief's desk is starting","run":"`+got.Run.ID+`","resumed":true,"harness":"claude","state":"starting"`) {
		t.Errorf("the log doesn't say the resumed desk is starting:\n%s", c.log)
	}
	if strings.Contains(c.log.String(), `"msg":"started the chief's desk","run":"`+got.Run.ID+`"`) {
		t.Errorf("the log says a desk Claude hadn't listed started:\n%s", c.log)
	}

	fresh := newChiefFixture(t)
	fresh.setStart(nil)
	code, got, why = fresh.ask(t, "k-chief-1", "")
	if code != http.StatusCreated || !got.Running || got.Run == nil {
		t.Fatalf("begun, not listed: %d %+v %s", code, got, why)
	}
	if !strings.Contains(fresh.log.String(), `"msg":"the chief's desk is starting","run":"`+got.Run.ID+`","resumed":false,"harness":"claude"`) {
		t.Errorf("the log doesn't say the new desk is starting:\n%s", fresh.log)
	}
	if strings.Contains(fresh.log.String(), `"msg":"started the chief's desk"`) {
		t.Errorf("the log says a desk Claude hadn't listed started:\n%s", fresh.log)
	}
}

// An agent of yours whose folder reaches the chief's home through a link, or
// by its path in other case on a case-insensitive volume, isn't resumed
// there: attn says why and starts nothing.
func TestResumeRefusedInTheChiefsHomeByAnotherName(t *testing.T) {
	c := newChiefFixture(t)
	if err := os.MkdirAll(c.home.Chief(), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(c.home.Chief(), link); err != nil {
		t.Fatal(err)
	}
	for i, tt := range []struct{ name, dir string }{
		{"a link", link},
		{"its path in other case", filepath.Join(c.home.Path, strings.ToUpper(filepath.Base(c.home.Chief())))},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := os.Stat(tt.dir); err != nil {
				t.Skipf("this volume tells %s apart: %v", tt.dir, err)
			}
			key := fmt.Sprintf("pid:%d:1", 60+i)
			r := testRun(key, model.ActivityNeedsYou, model.BecauseTurnDone)
			r.Cwd, r.Conversation.SessionID = tt.dir, fmt.Sprintf("00000000-0000-4000-8000-0000000000%d", 60+i)
			c.node.set(r)
			c.srv.Sync()
			c.node.set()
			c.srv.Sync()
			rec := c.post(t, key, model.ActionResume, "k-u-"+key, "")
			if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != http.StatusConflict || p.Detail != state.WhyInChiefHome {
				t.Errorf("u: %d %+v", rec.Code, p)
			}
			if starts := c.node.Starts(); len(starts) != 0 {
				t.Errorf("started %+v", starts)
			}
		})
	}
}

// A running desk keeps running with chief: off, which only stops it from
// starting.
func TestChiefOffLeavesTheDeskRunning(t *testing.T) {
	c := newChiefFixture(t)
	if code, _, why := c.ask(t, "k-chief-1", ""); code != http.StatusCreated {
		t.Fatalf("POST: %d %s", code, why)
	}
	c.setting(model.ChiefSetting{Off: true})
	if code, got, why := c.ask(t, "k-chief-2", ""); code != http.StatusOK || !got.Running || !got.Off {
		t.Errorf("off, it running: %d %+v %s", code, got, why)
	}
}

// attn new in the chief's home is refused: attn chief starts the chief
// there.
func TestAttnNewInTheChiefsHome(t *testing.T) {
	c := newChiefFixture(t)
	if err := os.MkdirAll(c.home.Chief(), 0o700); err != nil {
		t.Fatal(err)
	}
	h := http.Header{"Content-Type": {"application/json"}, "Idempotency-Key": {"k-run-1"}}
	rec := c.send(t, http.MethodPost, "/v1/runs", h, `{"dir":"`+c.home.Chief()+`"}`)
	if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != http.StatusConflict || p.Type != model.ProblemChiefHome ||
		!strings.Contains(p.Detail, "attn chief starts the chief") {
		t.Errorf("attn new there: %d %+v", rec.Code, p)
	}
	if len(c.node.Starts()) != 0 {
		t.Error("attn new started a run in the chief's home")
	}
}

// After a reboot, with attn's tmux gone, recovery resumes the desk with its
// current recipe, in your login shell's environment, never with what its
// last start was given.
func TestRecoveryResumesTheChiefWithItsRecipe(t *testing.T) {
	c := newChiefFixture(t)
	if code, _, why := c.ask(t, "k-chief-1", `{"env":["HOME=/Users/test"]}`); code != http.StatusCreated {
		t.Fatalf("POST: %d %s", code, why)
	}
	desk := c.chiefNowOf(t).Desk
	c.node.mu.Lock()
	c.node.hosting = node.Hosting{Server: "4242@1791858682", Runs: []string{state.RunID("k-chief-1")}}
	c.node.mu.Unlock()
	c.srv.judgeHosting(t.Context(), model.HostLocal, c.srv.opts.Node)
	// The server goes, and the desk's run with it.
	c.node.mu.Lock()
	c.node.hosting = node.Hosting{}
	c.node.snap.Runs = nil
	c.node.transcripts = present{}
	c.node.mu.Unlock()
	c.srv.Sync()
	c.srv.recover(t.Context())
	starts := c.node.Starts()
	if len(starts) != 2 {
		t.Fatalf("%d starts, want the desk's, then its resume", len(starts))
	}
	resume := starts[1]
	if resume.Resume != desk.SessionID || resume.Dir != c.home.Chief() ||
		!slices.Equal(resume.Env, []string{"HOME=/Users/test", "SHELL=/bin/zsh", "ATTN_HOME=" + c.home.Path, "DESK=1"}) ||
		!slices.Contains(resume.Args, "--restricted") {
		t.Errorf("recovery resumed %+v", resume)
	}
}

// The daemon's log names whom a request's client acts for, beside the
// client, cleaned and truncated; a request that says nothing names none.
func TestRequestsLogTheirActor(t *testing.T) {
	var logBuf bytes.Buffer
	f := newFixture(t, func(o *Options) {
		o.Log = slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	f.do(t, http.MethodGet, "/v1/views/board", http.Header{"User-Agent": {"attn-mcp/0.4.0"}, "X-Attn-Actor": {"chief"}})
	f.do(t, http.MethodGet, "/v1/status", http.Header{"User-Agent": {"attn-mcp/0.4.0"}, "X-Attn-Actor": {"\x1b[31m" + strings.Repeat("c", 100)}})
	f.do(t, http.MethodGet, "/v1/usage", http.Header{"User-Agent": {"attn/0.4.0"}})
	var got []string
	for line := range strings.SplitSeq(strings.TrimSpace(logBuf.String()), "\n") {
		var rec struct {
			Msg    string  `json:"msg"`
			Client string  `json:"client"`
			Actor  *string `json:"actor"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		if rec.Msg != "request" {
			continue
		}
		actor := "-"
		if rec.Actor != nil {
			actor = *rec.Actor
		}
		got = append(got, rec.Client+" "+actor)
	}
	want := []string{"attn-mcp chief", "attn-mcp [31m" + strings.Repeat("c", maxProductRunes-len("[31m")-1) + "…", "attn -"}
	if !slices.Equal(got, want) {
		t.Errorf("logged %q, want %q", got, want)
	}
}
