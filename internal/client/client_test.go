package client_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/version"
)

// nodeHealth is the health of a node observing Claude every interval.
func nodeHealth(interval time.Duration, h node.HarnessHealth) node.Health {
	h.Harness = "claude"
	return node.Health{Interval: interval, Harnesses: []node.HarnessHealth{h}}
}

// serve serves h on a unix socket in a short temp dir until the test ends
// and returns a client for it.
func serve(t *testing.T, h http.Handler) *client.Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "attn")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "attn.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return client.New(sock)
}

func idleRun() node.Run {
	return node.Run{
		Key: "pid:1:1", Harness: "claude", PID: 1, Kind: model.KindInteractive, Cwd: "/Users/test/p",
		Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone, Detail: "turn done",
	}
}

func TestReads(t *testing.T) {
	n := apitest.NewNode(node.Snapshot{Runs: []node.Run{idleRun()}, Health: nodeHealth(15*time.Second, node.HarnessHealth{LastSuccess: time.Now()}),
		Usage: []model.AccountUsage{{Harness: "claude"}}})
	s := apitest.Start(t, n, apitest.Options{})
	ctx := t.Context()

	h, err := s.Client.Healthz(ctx)
	if err != nil || h.Home != s.Home || h.Status != "ok" {
		t.Errorf("healthz = %+v, %v", h, err)
	}
	st, err := s.Client.Status(ctx)
	if err != nil || st.Trust.Summary != "1 agent reporting" {
		t.Errorf("status = %+v, %v", st, err)
	}
	b, err := s.Client.Board(ctx, "")
	if err != nil || b.Counts.NeedsYou != 1 || len(b.Columns) != 4 {
		t.Errorf("board = %+v, %v", b, err)
	}
	l, err := s.Client.Agents(ctx)
	if err != nil || len(l.Agents) != 1 || l.Agents[0].Folder != "p" {
		t.Errorf("agents = %+v, %v", l, err)
	}
	u, err := s.Client.Usage(ctx)
	if err != nil || len(u.Accounts) != 1 || u.Accounts[0].Harness != "claude" {
		t.Errorf("usage = %+v, %v", u, err)
	}
	id := l.Agents[0].ID
	d, err := s.Client.Agent(ctx, id)
	if err != nil || d.Agent.ID != id || d.HostName != "test" {
		t.Errorf("agent = %+v, %v", d, err)
	}
	n.SetProcess("pid:1:1", model.Process{PID: 1, Processes: 2})
	p, err := s.Client.Process(ctx, id)
	if err != nil || p.PID != 1 || p.Processes != 2 {
		t.Errorf("process = %+v, %v", p, err)
	}
	if _, err := s.Client.Act(ctx, id, model.ActionDone, model.ActionRequest{}, client.NewIdempotencyKey()); err != nil {
		t.Fatal(err)
	}
	// A search is sent intact: spaces, slashes and ampersands.
	for search, want := range map[string]int{"": 1, "users/test p": 1, "a&b": 0} {
		v, err := s.Client.Archived(ctx, search)
		if err != nil || v.Search != search || v.Matching != want || len(v.Agents) != want {
			t.Errorf("archived for %q = %+v, %v", search, v, err)
		}
	}
}

func TestProblemIsAnAPIError(t *testing.T) {
	c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"type":"urn:attn:problem:not-found","title":"not found","status":404,"detail":"view \"x\" not found","instance":"` + r.URL.Path + `","request_id":"abc"}`))
	}))
	_, err := c.Board(t.Context(), "")
	apiErr, ok := errors.AsType[*client.APIError](err)
	if !ok {
		t.Fatalf("err = %v, want *APIError", err)
	}
	if apiErr.Status != 404 || apiErr.Problem.Type != "urn:attn:problem:not-found" || apiErr.Problem.RequestID != "abc" || err.Error() != `view "x" not found` {
		t.Errorf("APIError = %+v (%q)", apiErr, err)
	}
}

// A 500 names the request id the daemon logged the failure under; a 503,
// which the daemon doesn't log, carries only its message.
func TestServerErrorNamesTheRequest(t *testing.T) {
	for _, tt := range []struct {
		status               int
		problem, detail, err string
	}{
		{http.StatusInternalServerError, "internal", "encode response: boom", "encode response: boom (request 0123456789abcdef; the daemon log has more)"},
		{http.StatusServiceUnavailable, "host-not-answering", "box offline since 12:39:02", "box offline since 12:39:02"},
	} {
		c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(tt.status)
			fmt.Fprintf(w, `{"type":"urn:attn:problem:%s","title":"t","status":%d,"detail":%q,"instance":"/v1/status","request_id":"0123456789abcdef"}`, tt.problem, tt.status, tt.detail)
		}))
		if _, err := c.Status(t.Context()); err == nil || err.Error() != tt.err {
			t.Errorf("%d: err = %v, want %q", tt.status, err, tt.err)
		}
	}
}

func TestNonProblemErrorIsTheStatusText(t *testing.T) {
	c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "<html>gateway</html>", http.StatusBadGateway)
	}))
	_, err := c.Status(t.Context())
	apiErr, ok := errors.AsType[*client.APIError](err)
	if !ok || apiErr.Status != http.StatusBadGateway || err.Error() != "Bad Gateway" {
		t.Errorf("err = %v (%+v)", err, apiErr)
	}
}

// Every request names its client: attn, or the product As gives, which
// leaves the original client unchanged.
func TestUserAgent(t *testing.T) {
	agents := make(chan string, 3)
	c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agents <- r.UserAgent()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{}`))
	}))
	mcp := c.As("attn-mcp")
	for _, read := range []func(context.Context) (model.Status, error){c.Status, mcp.Status, c.Status} {
		if _, err := read(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	got := []string{<-agents, <-agents, <-agents}
	if want := []string{"attn/dev", "attn-mcp/dev", "attn/dev"}; !slices.Equal(got, want) {
		t.Errorf("User-Agents %q, want %q", got, want)
	}
}

// A client from Acting sends its actor with every request, beside its
// User-Agent; the client it was made from doesn't.
func TestActing(t *testing.T) {
	sent := make(chan string, 3)
	c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent <- r.UserAgent() + " " + r.Header.Get("X-Attn-Actor")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{}`))
	}))
	chief := c.As("attn-mcp").Acting("chief")
	for _, read := range []func(context.Context) (model.Status, error){c.Status, chief.Status, c.Status} {
		if _, err := read(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	got := []string{<-sent, <-sent, <-sent}
	if want := []string{"attn/dev ", "attn-mcp/dev chief", "attn/dev "}; !slices.Equal(got, want) {
		t.Errorf("sent %q, want %q", got, want)
	}
}

// Every request sends the client's build (X-Attn-Build), which the daemon
// reads back as the test binary's own, including from clients made by As or
// Acting.
func TestBuildSent(t *testing.T) {
	sent := make(chan string, 3)
	c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent <- r.Header.Get(model.BuildHeader)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{}`))
	}))
	for _, read := range []func(context.Context) (model.Status, error){c.Status, c.As("attn-mcp").Status, c.As("attn-mcp").Acting("chief").Status} {
		if _, err := read(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	self, err := executable.Self()
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		b, err := model.ParseBuild(<-sent)
		if err != nil || b.Version != version.Version || b.Commit != version.Commit || !b.Executable.SameFile(self) || b.Executable.Path != self.Path {
			t.Errorf("the build sent: %+v, %v; want this attn's, %s", b, err, self.Path)
		}
	}
}

// The chief's desk is read, and started under a key that is reused for the
// one retry when the answer is lost.
func TestChief(t *testing.T) {
	var keys, bodies []string
	c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		keys, bodies = append(keys, r.Header.Get("Idempotency-Key")), append(bodies, r.Method+" "+r.URL.Path+" "+string(b))
		if r.Method == http.MethodPost && len(keys) == 1 {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close() // the request arrived; its answer never leaves
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"seq":7,"harness":"claude","home":"/h/chief","config":"/h/chief-config/claude","running":true,"run":{"id":"r-0123456789ab","runtime":"tmux","dir":"/h/chief"}}`))
	}))
	ch, err := c.StartChief(t.Context(), model.ChiefRequest{New: true, Env: []string{"A=1"}}, "k-1")
	if err != nil || !ch.Running || ch.Run == nil || ch.Run.ID != "r-0123456789ab" {
		t.Fatalf("StartChief = %+v, %v", ch, err)
	}
	want := `POST /v1/chief {"new":true,"env":["A=1"]}`
	if len(keys) != 2 || keys[0] != "k-1" || keys[1] != "k-1" || bodies[0] != want || bodies[1] != want {
		t.Errorf("sent %q under %q, want %q under k-1, twice", bodies, keys, want)
	}
	if ch, err := c.Chief(t.Context()); err != nil || ch.Home != "/h/chief" || bodies[2] != "GET /v1/chief " {
		t.Errorf("Chief = %+v, %v, asked %q", ch, err, bodies[2])
	}
}

// The chief's errands page from the newest back.
func TestChiefErrands(t *testing.T) {
	var asked []string
	c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"seq":7,"today":{"count":3,"cap":150,"tokens_in":27000,"tokens_out":1800,"tokens_cached":9000,"cost_usd":0.09},` +
			`"paused":"5h at 83%","stuck":[],"errands":[{"id":"e-0123456789ab","agent":"a-1","why":"turn","state":"done"}],"before":"e-0123456789ab"}`))
	}))
	e, err := c.ChiefErrands(t.Context(), "", 0)
	if err != nil || e.Today.Count != 3 || e.Paused != "5h at 83%" || len(e.Errands) != 1 || e.Before != "e-0123456789ab" {
		t.Fatalf("ChiefErrands = %+v, %v", e, err)
	}
	if _, err := c.ChiefErrands(t.Context(), "e-0123456789ab", 20); err != nil {
		t.Fatal(err)
	}
	if want := []string{"/v1/chief/errands", "/v1/chief/errands?before=e-0123456789ab&limit=20"}; !slices.Equal(asked, want) {
		t.Errorf("asked %q, want %q", asked, want)
	}
}

func TestMissingSocketIsUnreachable(t *testing.T) {
	c := client.New(filepath.Join(t.TempDir(), "attn.sock"))
	if _, err := c.Healthz(t.Context()); !errors.Is(err, client.ErrDaemonUnreachable) {
		t.Errorf("err = %v, want ErrDaemonUnreachable", err)
	}
}

func TestDeadlineIsNotUnreachable(t *testing.T) {
	c := serve(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, err := c.Status(ctx)
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, client.ErrDaemonUnreachable) {
		t.Errorf("err = %v, want a deadline, not unreachable", err)
	}
}

func TestOversizedBody(t *testing.T) {
	c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"view":"board","pad":"`))
		w.Write([]byte(strings.Repeat("x", 4<<20)))
		w.Write([]byte(`"}`))
	}))
	if _, err := c.Board(t.Context(), ""); !errors.Is(err, client.ErrResponseTooLarge) {
		t.Errorf("err = %v, want ErrResponseTooLarge", err)
	}
}

func TestActAndActions(t *testing.T) {
	n := apitest.NewNode(node.Snapshot{Runs: []node.Run{idleRun()}, Health: nodeHealth(15*time.Second, node.HarnessHealth{LastSuccess: time.Now()})})
	s := apitest.Start(t, n, apitest.Options{})
	ctx := t.Context()

	actions, err := s.Client.Actions(ctx)
	if err != nil || len(actions) == 0 || actions[0].Name != model.ActionPark {
		t.Fatalf("actions = %+v, %v", actions, err)
	}
	b, err := s.Client.Board(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	id := b.Columns[0].Rows[0].ID
	res, err := s.Client.Act(ctx, id, model.ActionWait, model.ActionRequest{On: model.WaitingOnOther, Note: "the design review"}, client.NewIdempotencyKey())
	if err != nil || res.Agent.State != model.StateWaiting || res.Agent.Detail != "waiting: the design review" || res.Change == 0 {
		t.Fatalf("wait = %+v, %v", res, err)
	}
	_, err = s.Client.Act(ctx, id, model.ActionWait, model.ActionRequest{On: "weather"}, client.NewIdempotencyKey())
	if apiErr, ok := errors.AsType[*client.APIError](err); !ok || apiErr.Status != http.StatusBadRequest {
		t.Errorf("a wait on the weather: %v", err)
	}
	if a, b := client.NewIdempotencyKey(), client.NewIdempotencyKey(); a == b || len(a) != 32 {
		t.Errorf("keys %q and %q", a, b)
	}
}

// An answer lost after the request was sent is retried once under the same
// key; a daemon answer or a refused connection is not retried.
func TestActRetriesALostAnswerOnce(t *testing.T) {
	var keys []string
	c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keys = append(keys, r.Header.Get("Idempotency-Key"))
		if len(keys) == 1 {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close() // the request arrived; its answer never leaves
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"agent":{"id":"a-000000000001","state":"paused"},"change":7}`))
	}))
	res, err := c.Act(t.Context(), "a-000000000001", model.ActionPark, model.ActionRequest{}, "k-1")
	if err != nil || res.Change != 7 {
		t.Fatalf("Act = %+v, %v", res, err)
	}
	if len(keys) != 2 || keys[0] != "k-1" || keys[1] != "k-1" {
		t.Errorf("keys sent %q, want k-1 twice", keys)
	}

	refused := 0
	c = serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		refused++
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"type":"urn:attn:problem:bad-request","title":"bad request","status":400,"detail":"no","instance":"/","request_id":"r"}`))
	}))
	if _, err := c.Act(t.Context(), "a-000000000001", model.ActionPark, model.ActionRequest{}, "k-2"); err == nil || refused != 1 {
		t.Errorf("an answered refusal: err %v, %d requests", err, refused)
	}
}

// Keys reads the daemon's keys; ChangeKeys writes config.yaml and returns
// the resulting keys; a refused change returns the daemon's problem.
func TestKeys(t *testing.T) {
	s := apitest.Start(t, apitest.NewNode(node.Snapshot{}), apitest.Options{})
	ctx := t.Context()
	km, err := s.Client.Keys(ctx)
	if b, _ := km.Binding("archived"); err != nil || strings.Join(b.Keys, " ") != "a" || km.Config.Path != filepath.Join(s.Home, "config.yaml") {
		t.Fatalf("Keys = %+v, %v", km.Config, err)
	}
	km, err = s.Client.ChangeKeys(ctx, model.KeyChange{Set: map[string][]string{"archived": {"A"}}})
	if b, _ := km.Binding("archived"); err != nil || strings.Join(b.Keys, " ") != "A" || !b.Yours {
		t.Errorf("ChangeKeys = %+v, %v", b, err)
	}
	_, err = s.Client.ChangeKeys(ctx, model.KeyChange{Set: map[string][]string{"archived": {"d"}}})
	if apiErr, ok := errors.AsType[*client.APIError](err); !ok || apiErr.Status != http.StatusBadRequest || !strings.Contains(apiErr.Problem.Detail, "d is both Details and Archived") {
		t.Errorf("a conflict: %v", err)
	}
}

// A key change whose answer is lost is sent once more; the same change
// twice is a no-op.
func TestChangeKeysRetriesALostAnswerOnce(t *testing.T) {
	var bodies []string
	c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, r.Method+" "+string(b))
		if len(bodies) == 1 {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"bindings":[],"reserved":[],"config":{"path":"/h/config.yaml","exists":true,"yours":1}}`))
	}))
	km, err := c.ChangeKeys(t.Context(), model.KeyChange{Reset: []string{"archived"}})
	if err != nil || km.Config.Yours != 1 {
		t.Fatalf("ChangeKeys = %+v, %v", km, err)
	}
	if want := `PATCH {"reset":["archived"]}`; len(bodies) != 2 || bodies[0] != want || bodies[1] != want {
		t.Errorf("sent %q", bodies)
	}
}

// fixedTranscripts answers every read with one record, echoing its cursor.
type fixedTranscripts struct{}

func (fixedTranscripts) Read(_ context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	return model.Transcript{SessionID: q.SessionID, Records: []model.Record{{ID: "1.0", Kind: model.RecordText, Text: "hi"}}, End: q.After + "+"}, nil
}

// Search finds one record, whatever it is asked for, echoing its cursor.
func (fixedTranscripts) Search(_ context.Context, q node.SearchQuery) (model.Matches, error) {
	return model.Matches{SessionID: q.SessionID, Matches: []model.Match{{Record: "1.0"}}, Total: 1, End: q.After + q.Search}, nil
}

// fixedWork answers every read with one shell command running.
type fixedWork struct{}

func (fixedWork) Work(_ context.Context, q node.WorkQuery) (model.Work, error) {
	return model.Work{SessionID: q.SessionID, Items: []model.WorkItem{{ID: "bsh000001", Kind: model.WorkShell, Label: "go test", Status: model.WorkRunning}}}, nil
}

// The agent view's tabs: a transcript window with each parameter reaching
// the node, the conversations, and the events.
func TestTabReads(t *testing.T) {
	r := idleRun()
	r.Conversation.SessionID = "00000000-0000-4000-8000-000000000001"
	n := apitest.NewNode(node.Snapshot{Runs: []node.Run{r}, Health: nodeHealth(15*time.Second, node.HarnessHealth{LastSuccess: time.Now()})})
	n.SetTranscripts(fixedTranscripts{})
	s := apitest.Start(t, n, apitest.Options{})
	ctx := t.Context()
	l, err := s.Client.Agents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id := l.Agents[0].ID

	tr, err := s.Client.Transcript(ctx, id, model.TranscriptQuery{})
	if err != nil || tr.Agent != id || len(tr.Records) != 1 || tr.Records[0].Text != "hi" {
		t.Errorf("transcript = %+v, %v", tr, err)
	}
	q := model.TranscriptQuery{Session: r.Conversation.SessionID, After: "a.1&x", Limit: 7, Wait: 2 * time.Second}
	if tr, err := s.Client.Transcript(ctx, id, q); err != nil || tr.End != "a.1&x+" {
		t.Errorf("following = %+v, %v", tr, err)
	}
	got := n.TranscriptQueries()
	want := node.TranscriptQuery{Harness: "claude", SessionID: r.Conversation.SessionID, Cwd: r.Cwd, After: "a.1&x", Limit: 7, Wait: 2 * time.Second}
	if len(got) != 2 || got[1] != want {
		t.Errorf("the node was asked %+v, want %+v last", got, want)
	}
	if _, err := s.Client.Transcript(ctx, id, model.TranscriptQuery{Before: "a", After: "b"}); err == nil {
		t.Error("before and after together: no error")
	}
	if tr, err := s.Client.Transcript(ctx, id, model.TranscriptQuery{Item: "bsh000001"}); err != nil || tr.Item != "bsh000001" {
		t.Errorf("an item's transcript = %+v, %v", tr, err)
	}
	if got := n.TranscriptQueries(); got[len(got)-1].Item != "bsh000001" {
		t.Errorf("the node was asked %+v for an item", got[len(got)-1])
	}
	m, err := s.Client.Matches(ctx, id, model.MatchQuery{Search: "a b&c", After: "7."})
	if err != nil || m.Agent != id || m.SessionID != r.Conversation.SessionID || len(m.Matches) != 1 || m.Total != 1 || m.End != "7.a b&c" {
		t.Errorf("matches = %+v, %v", m, err)
	}
	n.SetWork(fixedWork{})
	w, err := s.Client.Work(ctx, id)
	if err != nil || w.Agent != id || len(w.Items) != 1 || w.Running.Shells != 1 {
		t.Errorf("work = %+v, %v", w, err)
	}

	cs, err := s.Client.Conversations(ctx, id)
	if err != nil || len(cs.Conversations) != 1 || cs.Conversations[0].End != model.EndCurrent {
		t.Errorf("conversations = %+v, %v", cs, err)
	}
	ev, err := s.Client.Events(ctx, id, 0, 1)
	if err != nil || len(ev.Events) != 1 || ev.Events[0].Type != "agent.adopted" {
		t.Fatalf("events = %+v, %v", ev, err)
	}
	if ev, err := s.Client.Events(ctx, id, ev.Events[0].Seq, 0); err != nil || len(ev.Events) != 0 || ev.More {
		t.Errorf("events before the first = %+v, %v", ev, err)
	}
}

// fixedFacts answers every read with two tool calls since the time asked.
type fixedFacts struct{}

func (fixedFacts) Facts(_ context.Context, q node.FactsQuery) (model.Facts, error) {
	return model.Facts{SessionID: q.SessionID, Since: q.Since, ToolCalls: model.Fact{Count: 2, From: model.FromTranscript}}, nil
}

// The card is read, written at the version read, refused once stale, and
// read since a version; facts since a time; and changes after an event or
// since a time, a page at a time.
func TestCardReads(t *testing.T) {
	r := idleRun()
	r.Conversation.SessionID = "00000000-0000-4000-8000-000000000001"
	n := apitest.NewNode(node.Snapshot{Runs: []node.Run{r}, Health: nodeHealth(15*time.Second, node.HarnessHealth{LastSuccess: time.Now()})})
	n.SetFacts(fixedFacts{})
	s := apitest.Start(t, n, apitest.Options{})
	ctx := t.Context()
	l, err := s.Client.Agents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id := l.Agents[0].ID

	c, err := s.Client.Card(ctx, id, nil)
	if err != nil || c.Agent != id || c.Version != 0 {
		t.Fatalf("card = %+v, %v", c, err)
	}
	c, err = s.Client.WriteCard(ctx, id, model.CardPatch{Version: new(int64(0)), Goal: new("ship it"), Links: &[]model.Link{{URL: "https://example.test/1"}}})
	if err != nil || c.Version != 1 || c.Goal.Value != "ship it" || len(c.Links.Value) != 1 {
		t.Fatalf("written = %+v, %v", c, err)
	}
	_, err = s.Client.WriteCard(ctx, id, model.CardPatch{Version: new(int64(0)), Goal: new("again")})
	if apiErr, ok := errors.AsType[*client.APIError](err); !ok || apiErr.Status != http.StatusPreconditionFailed || apiErr.Problem.Type != model.ProblemStaleCard {
		t.Errorf("a stale write: %v", err)
	}
	if c, err := s.Client.Card(ctx, id, new(int64(1))); err != nil || c.Version != 1 {
		t.Errorf("card since 1 = %+v, %v", c, err)
	}

	// A sub-second time, as seen_at is, is sent at full precision.
	since := time.Date(2026, 10, 18, 9, 30, 0, 250_000_000, time.UTC)
	f, err := s.Client.Facts(ctx, id, since)
	if err != nil || f.Agent != id || f.ToolCalls.Count != 2 || !f.Since.Equal(since) {
		t.Errorf("facts = %+v, %v", f, err)
	}
	if f, err := s.Client.Facts(ctx, id, time.Time{}); err != nil || !f.Since.IsZero() {
		t.Errorf("facts since you looked, never = %+v, %v", f, err)
	}

	ch, err := s.Client.Changes(ctx, 0, time.Time{}, 1)
	if err != nil || len(ch.Agents) != 1 || !ch.More {
		t.Fatalf("changes, a page of one = %+v, %v", ch, err)
	}
	if ch, err := s.Client.Changes(ctx, ch.Through, time.Time{}, 0); err != nil || len(ch.Agents) != 1 || ch.More || len(ch.Agents[0].Card) != 1 {
		t.Errorf("changes after it = %+v, %v", ch, err)
	}
	if ch, err := s.Client.Changes(ctx, 0, time.Now().Add(time.Hour), 0); err != nil || len(ch.Agents) != 0 {
		t.Errorf("changes since an hour from now = %+v, %v", ch, err)
	}
	if ch, err := s.Client.Changes(ctx, 0, since, 0); err != nil || !ch.Since.Equal(since) {
		t.Errorf("changes since %v = %+v, %v; want its since whole", since, ch, err)
	}
}

// A run starts under its key with the request as given; an answer lost after
// sending is retried once under the same key, so the daemon starts the run
// once.
func TestStartRun(t *testing.T) {
	var keys, bodies []string
	c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		keys, bodies = append(keys, r.Header.Get("Idempotency-Key")), append(bodies, r.Method+" "+r.URL.Path+" "+string(b))
		if len(keys) == 1 {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close() // the request arrived; its answer never leaves
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"run":{"id":"r-0123456789ab","runtime":"tmux","dir":"/d"},"agent":{"id":"a-000000000001"}}`))
	}))
	res, err := c.StartRun(t.Context(), model.RunRequest{Dir: "/d", Args: []string{"-p"}, Env: []string{"A=1"}}, "k-1")
	if err != nil || res.Run.ID != "r-0123456789ab" || res.Agent == nil || res.Agent.ID != "a-000000000001" {
		t.Fatalf("StartRun = %+v, %v", res, err)
	}
	want := `POST /v1/runs {"dir":"/d","args":["-p"],"env":["A=1"]}`
	if len(keys) != 2 || keys[0] != "k-1" || keys[1] != "k-1" || bodies[0] != want || bodies[1] != want {
		t.Errorf("sent %q under %q, want %q under k-1, twice", bodies, keys, want)
	}
}

// A reply is retried once under the same key when its answer is lost; a
// refusal isn't retried.
func TestReply(t *testing.T) {
	var keys, bodies []string
	refuse := false
	c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		keys, bodies = append(keys, r.Header.Get("Idempotency-Key")), append(bodies, r.Method+" "+r.URL.Path+" "+string(b))
		switch {
		case refuse:
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusConflict)
			w.Write([]byte(`{"type":"urn:attn:problem:moved-on","title":"t","status":409,"detail":"it moved on","instance":"/","request_id":"r"}`))
		case len(keys) == 1:
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close() // the request arrived; its answer never leaves
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"id":"o-0123456789ab","kind":"reply","agent":"a-000000000001","run":"r-0123456789ab","state":"sent","created_at":"2026-10-11T12:00:00Z"}`))
		}
	}))
	op, err := c.Reply(t.Context(), "a-000000000001", model.ReplyRequest{Text: "yes", Turn: "t-1"}, "k-1")
	if err != nil || op.ID != "o-0123456789ab" || op.State != model.OperationSent {
		t.Fatalf("Reply = %+v, %v", op, err)
	}
	want := `POST /v1/agents/a-000000000001/replies {"text":"yes","turn":"t-1"}`
	if len(keys) != 2 || keys[0] != "k-1" || keys[1] != "k-1" || bodies[0] != want || bodies[1] != want {
		t.Errorf("sent %q under %q, want %q under k-1, twice", bodies, keys, want)
	}

	refuse, keys = true, nil
	_, err = c.Reply(t.Context(), "a-000000000001", model.ReplyRequest{Text: "yes", Turn: "t-1"}, "k-2")
	if apiErr, ok := errors.AsType[*client.APIError](err); !ok || apiErr.Problem.Type != model.ProblemMovedOn || len(keys) != 1 {
		t.Errorf("refused: %v, asked %d times", err, len(keys))
	}
}

// A restart is retried once when its answer is lost, as is restart all;
// cancelling is a DELETE, never retried, and a refusal returns the problem.
func TestRestart(t *testing.T) {
	var keys, asked []string
	lose := true
	c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		keys, asked = append(keys, r.Header.Get("Idempotency-Key")), append(asked, r.Method+" "+r.URL.Path+" "+string(b))
		const op = `{"id":"o-0123456789ab","kind":"restart","agent":"a-000000000001","run":"r-0123456789ab","state":"waiting","save":true,"version":"2.1.301","created_at":"2026-10-16T12:00:00Z"}`
		switch {
		case lose:
			lose = false
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close() // the request arrived; its answer never leaves
		case r.Method == http.MethodDelete:
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusConflict)
			w.Write([]byte(`{"type":"urn:attn:problem:cant-restart","title":"t","status":409,"detail":"attn has no restart of it open","instance":"/","request_id":"r"}`))
		case r.URL.Path == "/v1/restarts":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"operations":[` + op + `]}`))
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(op))
		}
	}))
	op, err := c.Restart(t.Context(), "a-000000000001", model.RestartRequest{}, "k-1")
	if err != nil || op.Kind != model.OperationRestart || op.State != model.OperationWaiting || !op.Save || op.Version != "2.1.301" {
		t.Fatalf("Restart = %+v, %v", op, err)
	}
	want := `POST /v1/agents/a-000000000001/restart {}`
	if len(asked) != 2 || keys[0] != "k-1" || keys[1] != "k-1" || asked[0] != want || asked[1] != want {
		t.Errorf("asked %q under %q, want %q under k-1, twice", asked, keys, want)
	}
	keys, asked, lose = nil, nil, true
	rs, err := c.RestartAll(t.Context(), model.RestartRequest{NoSave: true}, "k-2")
	if err != nil || len(rs.Operations) != 1 || len(asked) != 2 || asked[0] != `POST /v1/restarts {"no_save":true}` || keys[1] != "k-2" {
		t.Errorf("RestartAll = %+v, %v; asked %q under %q", rs, err, asked, keys)
	}
	keys, asked = nil, nil
	_, err = c.CancelRestart(t.Context(), "a-000000000001")
	if apiErr, ok := errors.AsType[*client.APIError](err); !ok || apiErr.Problem.Type != model.ProblemCantRestart || len(asked) != 1 ||
		asked[0] != "DELETE /v1/agents/a-000000000001/restart " {
		t.Errorf("CancelRestart: %v; asked %q", err, asked)
	}
}

// An operation is read as it is, or waited for, the wait sent in whole
// seconds.
func TestOperation(t *testing.T) {
	var paths []string
	c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"o-0123456789ab","kind":"reply","agent":"a-000000000001","run":"r-0123456789ab","state":"delivered","created_at":"2026-10-11T12:00:00Z"}`))
	}))
	for _, wait := range []time.Duration{0, 15 * time.Second} {
		if op, err := c.Operation(t.Context(), "o-0123456789ab", wait); err != nil || op.State != model.OperationDelivered {
			t.Errorf("Operation = %+v, %v", op, err)
		}
	}
	if want := []string{"/v1/operations/o-0123456789ab", "/v1/operations/o-0123456789ab?wait=15"}; !slices.Equal(paths, want) {
		t.Errorf("asked %q, want %q", paths, want)
	}
}

// Requests the daemon holds on purpose (a reply being typed, a run
// starting, a read that waits) get their answers within their own
// timeouts, past the response-header timeout that fails any other request
// held as long.
func TestHeldRequestsOutlastTheHeaderTimeout(t *testing.T) {
	const op = `{"id":"o-0123456789ab","kind":"reply","agent":"a-000000000001","run":"r-0123456789ab","state":"unconfirmed","created_at":"2026-10-11T12:00:00Z"}`
	for _, tt := range []struct {
		name, path string
		answer     string
		call       func(context.Context, *client.Client) error
	}{
		{"an operation waited for", "/v1/operations/o-0123456789ab", op, func(ctx context.Context, c *client.Client) error {
			got, err := c.Operation(ctx, "o-0123456789ab", 20*time.Second)
			if err == nil && got.State != model.OperationUnconfirmed {
				err = fmt.Errorf("the operation %+v", got)
			}
			return err
		}},
		{"a reply typed", "/v1/agents/a-000000000001/replies", op, func(ctx context.Context, c *client.Client) error {
			_, err := c.Reply(ctx, "a-000000000001", model.ReplyRequest{Text: "yes", Turn: "t-1"}, "k-1")
			return err
		}},
		{"a run starting", "/v1/runs", `{"run":{"id":"r-0123456789ab","runtime":"tmux","dir":"/d"}}`, func(ctx context.Context, c *client.Client) error {
			_, err := c.StartRun(ctx, model.RunRequest{Dir: "/d"}, "k-1")
			return err
		}},
		{"a transcript followed", "/v1/agents/a-000000000001/transcript", `{"agent":"a-000000000001","records":[]}`, func(ctx context.Context, c *client.Client) error {
			_, err := c.Transcript(ctx, "a-000000000001", model.TranscriptQuery{After: "c.1", Wait: 5 * time.Second})
			return err
		}},
		{"attn doctor run", "/v1/doctor", `{"findings":[{"verdict":"pass","topic":"hooks","text":"installed"}],"ran_at":"2026-10-11T12:00:00Z","took_ms":900}`,
			func(ctx context.Context, c *client.Client) error {
				d, err := c.Doctor(ctx)
				if err == nil && (len(d.Findings) != 1 || d.Findings[0].Topic != "hooks" || d.TookMS != 900) {
					err = fmt.Errorf("the diagnosis %+v", d)
				}
				return err
			}},
		{"usage fetched", "/v1/usage/refresh", `{"harnesses":[{"harness":"claude","fetched":true}]}`, func(ctx context.Context, c *client.Client) error {
			r, err := c.RefreshUsage(ctx)
			if err == nil && (len(r.Harnesses) != 1 || !r.Harnesses[0].Fetched) {
				err = fmt.Errorf("the fetches %+v", r)
			}
			return err
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			arrived, release := make(chan struct{}), make(chan struct{})
			c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tt.path {
					<-r.Context().Done() // never answers: the client gives up
					return
				}
				close(arrived)
				<-release
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(tt.answer))
			}))
			client.SetResponseHeaderTimeout(c, 50*time.Millisecond)
			done := make(chan error, 1)
			go func() { done <- tt.call(t.Context(), c) }()
			<-arrived
			// Held past the response-header timeout, a request the daemon doesn't hold
			// on purpose fails.
			_, err := c.Status(t.Context())
			if netErr, ok := errors.AsType[net.Error](err); !ok || !netErr.Timeout() {
				t.Fatalf("an ordinary request held as long: %v, want the header timeout", err)
			}
			close(release)
			if err := <-done; err != nil {
				t.Errorf("held past the header timeout: %v", err)
			}
		})
	}
}

// A move is retried once under its key when its answer is lost; its preview
// is a GET; cancelling is sent once.
func TestMove(t *testing.T) {
	var keys, asked []string
	lose := true
	c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keys, asked = append(keys, r.Header.Get("Idempotency-Key")), append(asked, r.Method+" "+r.URL.Path)
		const op = `{"id":"o-0123456789ab","kind":"move","agent":"a-000000000001","run":"r-0123456789ab","state":"waiting",` +
			`"from":{"host":"local","runtime":"adopted","run":"pid:42:1"},"to":{"host":"local","runtime":"tmux","run":"r-0123456789ab"},` +
			`"created_at":"2026-10-16T12:00:00Z"}`
		switch {
		case r.Method == http.MethodGet:
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"variables":["VIRTUAL_ENV"]}`))
		case lose:
			lose = false
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close() // the request arrived; its answer never leaves
		case r.Method == http.MethodDelete:
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusConflict)
			w.Write([]byte(`{"type":"urn:attn:problem:cant-move","title":"t","status":409,"detail":"attn has no move of it open","instance":"/","request_id":"r"}`))
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(op))
		}
	}))
	p, err := c.MovePreview(t.Context(), "a-000000000001")
	if err != nil || !slices.Equal(p.Variables, []string{"VIRTUAL_ENV"}) || asked[0] != "GET /v1/agents/a-000000000001/move" {
		t.Fatalf("MovePreview = %+v, %v; asked %q", p, err, asked)
	}
	keys, asked = nil, nil
	op, err := c.Move(t.Context(), "a-000000000001", "k-1")
	if err != nil || op.Kind != model.OperationMove || op.From == nil || op.From.Runtime != model.RuntimeAdopted || op.To.Run != "r-0123456789ab" {
		t.Fatalf("Move = %+v, %v", op, err)
	}
	if len(asked) != 2 || keys[0] != "k-1" || keys[1] != "k-1" || asked[1] != "POST /v1/agents/a-000000000001/move" {
		t.Errorf("asked %q under %q, want the move twice under k-1", asked, keys)
	}
	keys, asked = nil, nil
	_, err = c.CancelMove(t.Context(), "a-000000000001")
	if apiErr, ok := errors.AsType[*client.APIError](err); !ok || apiErr.Problem.Type != model.ProblemCantMove || len(asked) != 1 ||
		asked[0] != "DELETE /v1/agents/a-000000000001/move" {
		t.Errorf("CancelMove: %v; asked %q", err, asked)
	}
}

// Stats are read by name, every query field in the URL query, by repeated;
// a SQL statement is sent intact in q (semicolons, quotes, spaces); both are
// GETs.
func TestStatsReads(t *testing.T) {
	var asked []string
	c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Method+" "+r.URL.Path+" "+r.URL.Query().Encode())
		switch r.URL.Path {
		case "/v1/stats/waits":
			fmt.Fprint(w, `{"from":"2026-10-12","to":"2026-10-18","zone":"UTC","by":["project","agent"],"more":0,"missing_days":[],"notes":[],"rows":[{"project":"/p","waits":3,"wait_s":90}],"open":[]}`)
		case "/v1/sql":
			fmt.Fprint(w, `{"columns":[{"name":"n","type":"INTEGER"}],"rows":[[1],[null]],"as_of":"2026-10-18T09:00:00Z","took_ms":2}`)
		default:
			fmt.Fprint(w, `{}`)
		}
	}))
	var waits model.WaitStats
	q := model.StatsQuery{From: "2026-10-12", To: "2026-10-18", By: []string{"project", "agent"}, Project: "~/p & q"}
	if err := c.Stats(t.Context(), model.StatsWaits, q, &waits); err != nil || len(waits.Rows) != 1 || waits.Rows[0].Waits != 3 {
		t.Fatalf("waits = %+v, %v", waits, err)
	}
	if err := c.Stats(t.Context(), model.StatsTime, model.StatsQuery{}, &model.TimeStats{}); err != nil {
		t.Fatal(err)
	}
	const statement = "SELECT 'a; b' AS \"n\" -- the end"
	res, err := c.SQL(t.Context(), statement)
	if err != nil || len(res.Rows) != 2 || res.Rows[1][0] != nil || res.TookMS != 2 {
		t.Fatalf("sql = %+v, %v", res, err)
	}
	want := []string{
		"GET /v1/stats/waits by=project&by=agent&from=2026-10-12&project=~%2Fp+%26+q&to=2026-10-18",
		"GET /v1/stats/time ",
		"GET /v1/sql q=SELECT+%27a%3B+b%27+AS+%22n%22+--+the+end",
	}
	if !slices.Equal(asked, want) {
		t.Errorf("asked %q\nwant %q", asked, want)
	}
}

// An older daemon's two windows are its account's one limit, both there and
// one without a number a dash; a daemon that sends limits is taken at its
// word, though they be none.
func TestUsageOfAnOlderDaemon(t *testing.T) {
	body := ""
	c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) }))
	five := model.LimitWindow{Slot: "five_hour", Minutes: 300}
	seven := model.LimitWindow{Slot: "seven_day", Minutes: 10080}
	reset, read := time.Date(2026, 10, 18, 14, 0, 0, 0, time.UTC), time.Date(2026, 10, 18, 9, 0, 0, 0, time.UTC)
	full := five
	full.UsedPercent, full.ResetsAt = new(61.4), reset
	for _, tt := range []struct {
		name, account string
		want          []model.UsageLimit
	}{
		{"one window", `"five_hour":{"used_percent":61.4,"resets_at":"2026-10-18T14:00:00Z","reported_at":"2026-10-18T09:00:00Z"}`,
			[]model.UsageLimit{{ID: "claude", ReportedAt: read, Windows: []model.LimitWindow{full, seven}}}},
		{"no window", `"x":0`, []model.UsageLimit{{ID: "claude", Windows: []model.LimitWindow{five, seven}}}},
		{"this daemon's, of none", `"limits":[]`, []model.UsageLimit{}},
		{"this daemon's", `"limits":[{"id":"claude","windows":[{"slot":"seven_day","minutes":10080}]}],"five_hour":{"used_percent":1,"resets_at":"2026-10-18T14:00:00Z"}`,
			[]model.UsageLimit{{ID: "claude", Windows: []model.LimitWindow{seven}}}},
	} {
		body = `{"accounts":[{"harness":"claude","config_dir":"/c",` + tt.account + `}]}`
		u, err := c.Usage(t.Context())
		if err != nil || len(u.Accounts) != 1 || !reflect.DeepEqual(u.Accounts[0].Limits, tt.want) {
			t.Errorf("%s: %+v, %v; want %+v", tt.name, u, err, tt.want)
		}
	}
}

func TestSendHook(t *testing.T) {
	dir, err := os.MkdirTemp("", "attn")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "attn.sock")

	if err := client.SendHook(t.Context(), sock, model.HookEvent{V: 1, Event: "Stop"}); !errors.Is(err, client.ErrDaemonUnreachable) {
		t.Fatalf("missing socket: got %v, want ErrDaemonUnreachable", err)
	}

	var gotPath, gotMethod string
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod = r.URL.Path, r.Method
		if r.Header.Get("X-Fail") != "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	if err := client.SendHook(t.Context(), sock, model.HookEvent{V: 1, Event: "PostToolUse", SessionID: "s1"}); err != nil {
		t.Fatalf("SendHook: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/v1/hooks" {
		t.Errorf("request = %s %s, want POST /v1/hooks", gotMethod, gotPath)
	}
}
