package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

const (
	hostedKey = "pid:5:5"
	hostedRun = "r-0123456789ab"
)

// hostedAtPrompt is a hosted agent's run with its turn done.
func hostedAtPrompt() node.Run {
	r := testRun(hostedKey, model.ActivityNeedsYou, model.BecauseTurnDone)
	r.Terminal, r.RunID = model.TerminalTmux, hostedRun
	return r
}

// replyFixture is a fixture with the hosted agent at its prompt and
// attn's hooks installed.
func replyFixture(t *testing.T, runs ...node.Run) *fixture {
	t.Helper()
	f := newFixture(t, nil, append([]node.Run{hostedAtPrompt()}, runs...)...)
	f.node.mu.Lock()
	f.node.snap.Health = withClaude(f.node.snap.Health, func(c *node.HarnessHealth) { c.Hooks.Installed = true })
	f.node.mu.Unlock()
	f.srv.Sync()
	return f
}

// turn is the turn run key's agent is on, as the API serves it.
func (f *fixture) turn(t *testing.T, key string) string {
	t.Helper()
	rec := f.do(t, http.MethodGet, "/v1/agents/"+state.AgentID("local", key), nil)
	return decode[model.AgentDetail](t, rec, "application/json").Agent.Turn
}

// replyTo sends body as a reply to run key's agent, under idempotency key
// idemKey.
func (f *fixture) replyTo(t *testing.T, key, idemKey, body string) *httptest.ResponseRecorder {
	t.Helper()
	h := http.Header{"Content-Type": {"application/json"}}
	if idemKey != "" {
		h.Set("Idempotency-Key", idemKey)
	}
	return f.send(t, http.MethodPost, "/v1/agents/"+state.AgentID("local", key)+"/replies", h, body)
}

// replyBody is a reply's body for text and turn.
func replyBody(text, turn string) string {
	b, err := json.Marshal(model.ReplyRequest{Text: text, Turn: turn})
	if err != nil {
		panic(err)
	}
	return string(b)
}

// A reply is typed into the agent's run, line breaks as \n, under its own
// context that outlives the request, and answered 201 once typed (sent);
// retried under its key it is answered 200 as it is, typed once. Its
// operation becomes delivered once the run's hooks say Claude took it.
func TestReply(t *testing.T) {
	f := replyFixture(t)
	var deadline time.Duration
	var cancelled bool
	f.node.send = func(ctx context.Context, _ string, _ node.Reply) error {
		if dl, ok := ctx.Deadline(); ok {
			deadline = time.Until(dl)
		}
		cancelled = ctx.Err() != nil
		return nil
	}
	body := replyBody("yes\r\nand push", f.turn(t, hostedKey))
	rec := f.replyTo(t, hostedKey, "k-1", body)
	op := decode[model.Operation](t, rec, "application/json")
	if rec.Code != http.StatusCreated || op.State != model.OperationSent || op.Run != hostedRun || op.Agent != state.AgentID("local", hostedKey) {
		t.Fatalf("%d %+v", rec.Code, op)
	}
	if want := []string{hostedRun + " yes\nand push"}; !slices.Equal(f.node.sends, want) {
		t.Errorf("sent %q, want %q", f.node.sends, want)
	}
	if deadline <= 0 || deadline > typeTimeout || cancelled {
		t.Errorf("typed with %v left (cancelled %v), want up to %v of its own", deadline, cancelled, typeTimeout)
	}
	rec = f.replyTo(t, hostedKey, "k-1", body)
	if again := decode[model.Operation](t, rec, "application/json"); rec.Code != http.StatusOK || again.ID != op.ID || len(f.node.sends) != 1 {
		t.Errorf("retried: %d %+v, %d sends", rec.Code, again, len(f.node.sends))
	}

	path := "/v1/operations/" + op.ID
	if got := decode[model.Operation](t, f.do(t, http.MethodGet, path, nil), "application/json"); got.State != model.OperationSent {
		t.Errorf("GET: %+v", got)
	}
	f.node.mu.Lock()
	f.node.snap.Prompts = map[string][]node.Prompt{hostedKey: {{Hash: model.PromptHash("yes\nand push"), At: testNow}}}
	f.node.mu.Unlock()
	go func() {
		time.Sleep(50 * time.Millisecond)
		f.srv.Sync()
	}()
	rec = f.do(t, http.MethodGet, path+"?wait=5", nil)
	if got := decode[model.Operation](t, rec, "application/json"); got.State != model.OperationDelivered {
		t.Errorf("GET ?wait: %+v", got)
	}
}

// Claude may take the reply as it is typed: the answer says so at once.
func TestReplyTakenAsTyped(t *testing.T) {
	f := replyFixture(t)
	f.node.send = func(context.Context, string, node.Reply) error {
		f.node.mu.Lock()
		defer f.node.mu.Unlock()
		f.node.snap.Prompts = map[string][]node.Prompt{hostedKey: {{Hash: model.PromptHash("yes"), At: testNow}}}
		return nil
	}
	rec := f.replyTo(t, hostedKey, "k-1", replyBody("yes", f.turn(t, hostedKey)))
	if op := decode[model.Operation](t, rec, "application/json"); rec.Code != http.StatusCreated || op.State != model.OperationDelivered {
		t.Errorf("%d %+v", rec.Code, op)
	}
}

// A reply whose typing is refused is recorded failed with nothing typed, and
// answered with its operation, using the plain words clients build on for a
// terminal showing the agent; one that failed partway is unconfirmed.
func TestReplyTypingFails(t *testing.T) {
	for _, tt := range []struct {
		err   error
		state model.OperationState
		says  string
	}{
		{fmt.Errorf("%w: run r-1", node.ErrAttached), model.OperationFailed, model.ReplyOpenInTerminal},
		{fmt.Errorf("%w: timed out", node.ErrMaybeTyped), model.OperationUnconfirmed, "typing failed partway"},
	} {
		f := replyFixture(t)
		f.node.send = func(context.Context, string, node.Reply) error { return tt.err }
		rec := f.replyTo(t, hostedKey, "k-1", replyBody("yes", f.turn(t, hostedKey)))
		if op := decode[model.Operation](t, rec, "application/json"); rec.Code != http.StatusCreated || op.State != tt.state || !strings.HasPrefix(op.Detail, tt.says) {
			t.Errorf("%v: %d %+v", tt.err, rec.Code, op)
		}
	}
}

// What the daemon refuses before recording or typing anything.
func TestReplyRefused(t *testing.T) {
	adopted := testRun("pid:6:6", model.ActivityNeedsYou, model.BecauseTurnDone)
	adopted.Terminal = model.TerminalITerm2
	f := replyFixture(t, adopted, testRun("pid:7:7", model.ActivityRunning, ""))
	turn := f.turn(t, hostedKey)
	for _, tt := range []struct {
		name, key, idem, body string
		status                int
		typ                   string
		says                  string
	}{
		{"no key", hostedKey, "", replyBody("yes", turn), http.StatusBadRequest, problemBadRequest, "Idempotency-Key"},
		{"not JSON", hostedKey, "k", "yes", http.StatusBadRequest, problemBadRequest, "decode the body"},
		{"an unknown field", hostedKey, "k", `{"text":"yes","turn":"` + turn + `","force":true}`, http.StatusBadRequest, problemBadRequest, "unknown field"},
		{"a control character", hostedKey, "k", replyBody("a\x1bb", turn), http.StatusBadRequest, problemBadRequest, "control character"},
		{"a command not meant", hostedKey, "k", replyBody("!ls", turn), http.StatusBadRequest, problemBadRequest, "it begins with ! or /"},
		{"no such agent", "pid:9:9", "k", replyBody("yes", turn), http.StatusNotFound, problemNotFound, "no agent"},
		{"an adopted agent", "pid:6:6", "k", replyBody("yes", ""), http.StatusConflict, problemCantReply, "attn replies only to the agents it started"},
		{"another turn", hostedKey, "k", replyBody("yes", "t-000000000000"), http.StatusConflict, problemMovedOn, "it moved on"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.replyTo(t, tt.key, tt.idem, tt.body)
			p := decode[model.Problem](t, rec, "application/problem+json")
			if rec.Code != tt.status || p.Type != tt.typ || !strings.Contains(p.Detail, tt.says) {
				t.Errorf("%d %s %q; want %d %s saying %q", rec.Code, p.Type, p.Detail, tt.status, tt.typ, tt.says)
			}
		})
	}
	if len(f.node.sends) != 0 {
		t.Errorf("typed %q", f.node.sends)
	}
	rec := f.replyTo(t, hostedKey, "k-1", replyBody("yes", turn))
	if rec.Code != http.StatusCreated {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	rec = f.replyTo(t, hostedKey, "k-1", replyBody("no", turn))
	if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != http.StatusUnprocessableEntity || p.Type != problemKeyReused {
		t.Errorf("the key for another reply: %d %+v", rec.Code, p)
	}

	for path, status := range map[string]int{"/v1/operations/o-ffffffffffff": http.StatusNotFound, "/v1/operations/o-1?wait=21": http.StatusBadRequest} {
		if rec := f.do(t, http.MethodGet, path, nil); rec.Code != status {
			t.Errorf("GET %s: %d, want %d", path, rec.Code, status)
		}
	}
}
