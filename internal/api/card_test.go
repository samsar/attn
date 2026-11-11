package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

// A card is read with its version as its ETag and written at the version
// read, in If-Match or the body: another version is 412, none is 428, and
// If-Match and the body must agree. A write is news to the watch streams.
func TestCardCompareAndSet(t *testing.T) {
	f := newFixture(t, nil, testRun("pid:1:1", model.ActivityRunning, ""))
	path := "/v1/agents/" + state.AgentID("local", "pid:1:1") + "/card"
	rec := f.do(t, http.MethodGet, path, nil)
	if c := decode[model.Card](t, rec, "application/json"); rec.Code != http.StatusOK || c.Version != 0 || rec.Header().Get("ETag") != `"0"` || c.Title.By != model.AuthorClaude {
		t.Fatalf("a card nothing wrote: %d %s, ETag %q", rec.Code, rec.Body, rec.Header().Get("ETag"))
	}
	watched := f.srv.hub.seq
	jsonAt := func(ifMatch string) http.Header {
		h := http.Header{"Content-Type": {"application/json"}}
		if ifMatch != "" {
			h.Set("If-Match", ifMatch)
		}
		return h
	}
	rec = f.send(t, http.MethodPatch, path, jsonAt(`"0"`), `{"goal":"ship it","decisions":["a mutex"]}`)
	c := decode[model.Card](t, rec, "application/json")
	if rec.Code != http.StatusOK || c.Version != 1 || c.Goal.Value != "ship it" || c.Goal.By != model.AuthorYou || !slices.Equal(c.Decisions.Value, []string{"a mutex"}) ||
		rec.Header().Get("ETag") != `"1"` {
		t.Fatalf("a write at version 0: %d %s", rec.Code, rec.Body)
	}
	if f.srv.hub.seq == watched {
		t.Error("a write of a card isn't news to the watch streams")
	}
	if rec := f.send(t, http.MethodPatch, path, jsonAt(""), `{"version":1,"stands":"half done"}`); rec.Code != http.StatusOK {
		t.Errorf("a write naming its version in the body: %d %s", rec.Code, rec.Body)
	}
	for _, tt := range []struct {
		name    string
		ifMatch string
		body    string
		status  int
		typ     string
	}{
		{"stale, in If-Match", `"1"`, `{"goal":"again"}`, http.StatusPreconditionFailed, problemStaleCard},
		{"stale, in the body", "", `{"version":0,"goal":"again"}`, http.StatusPreconditionFailed, problemStaleCard},
		{"no version", "", `{"goal":"again"}`, http.StatusPreconditionRequired, problemNoVersion},
		{"If-Match and the body disagreeing", `"2"`, `{"version":1,"goal":"again"}`, http.StatusBadRequest, problemBadRequest},
		{"If-Match any", `*`, `{"goal":"again"}`, http.StatusBadRequest, problemBadRequest},
		{"a negative version", "", `{"version":-1,"goal":"again"}`, http.StatusBadRequest, problemBadRequest},
		{"a field cards don't have", `"2"`, `{"progress":"half"}`, http.StatusBadRequest, problemBadRequest},
		{"no field", `"2"`, `{}`, http.StatusBadRequest, problemBadRequest},
		{"how it's going, which is the chief's", `"2"`, `{"health":{"verdict":"fine","why":"mine"}}`, http.StatusBadRequest, problemBadRequest},
	} {
		rec := f.send(t, http.MethodPatch, path, jsonAt(tt.ifMatch), tt.body)
		if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != tt.status || p.Type != tt.typ {
			t.Errorf("%s: %d %s, want %d %s", tt.name, rec.Code, rec.Body, tt.status, tt.typ)
		}
	}
	if c, err := f.srv.opts.State.Card(state.AgentID("local", "pid:1:1"), nil); err != nil || c.Version != 2 || c.Goal.Value != "ship it" {
		t.Errorf("after the refusals: %+v, %v; want nothing more written", c, err)
	}
	// The chief's health line, which you can clear.
	stuck := model.HealthLine{Verdict: model.VerdictStuck, Why: "looping"}
	if _, err := f.srv.opts.State.WriteErrandCard(state.AgentID("local", "pid:1:1"), 2, model.CardPatch{Health: &stuck}, "e-000000000001", 0, testNow); err != nil {
		t.Fatal(err)
	}
	rec = f.send(t, http.MethodPatch, path, jsonAt(`"3"`), `{"health":{}}`)
	if c := decode[model.Card](t, rec, "application/json"); rec.Code != http.StatusOK || !c.Health.Value.Empty() || c.Health.By != model.AuthorYou {
		t.Errorf("clearing how it's going: %d %s", rec.Code, rec.Body)
	}
}

// A refused card write is answered as its refusal: no such agent 404, out of
// bounds 400, stale 412, and anyone but you writing a field you wrote 409,
// as the state refuses the chief's writes; anything else is a server error.
func TestCardRefusals(t *testing.T) {
	f := newFixture(t, nil, testRun("pid:1:1", model.ActivityRunning, ""))
	id := state.AgentID("local", "pid:1:1")
	if _, err := f.srv.opts.State.WriteCard(id, model.AuthorYou, 0, model.CardPatch{Stands: new("half done")}, testNow); err != nil {
		t.Fatal(err)
	}
	_, yours := f.srv.opts.State.WriteCard(id, model.AuthorChief, 1, model.CardPatch{Stands: new("its own words")}, testNow)
	if !errors.Is(yours, state.ErrYours) {
		t.Fatalf("the chief's write of where it stands, which you wrote: %v", yours)
	}
	_, stale := f.srv.opts.State.WriteCard(id, model.AuthorYou, 0, model.CardPatch{Goal: new("again")}, testNow)
	for _, tt := range []struct {
		name   string
		err    error
		status int
		typ    string
	}{
		{"no such agent", &state.Refusal{Kind: state.ErrNotFound, Reason: "no agent a-ffffffffffff"}, http.StatusNotFound, problemNotFound},
		{"out of its bounds", &state.Refusal{Kind: state.ErrInvalid, Reason: "a card holds 20 decisions at most, not 21"}, http.StatusBadRequest, problemBadRequest},
		{"stale", stale, http.StatusPreconditionFailed, problemStaleCard},
		{"yours", yours, http.StatusConflict, problemYours},
		{"anything else", errors.New("database is locked"), http.StatusInternalServerError, problemInternal},
	} {
		rec := f.refused("/v1/agents/"+id+"/card", tt.err)
		if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != tt.status || p.Type != tt.typ || p.Detail != tt.err.Error() || p.RequestID == "" {
			t.Errorf("%s: %d %s, want %d %s", tt.name, rec.Code, rec.Body, tt.status, tt.typ)
		}
	}
	if c, err := f.srv.opts.State.Card(id, nil); err != nil || c.Version != 1 || c.Stands.Value != "half done" || c.Stands.By != model.AuthorYou {
		t.Errorf("after the refusals: %+v, %v; want yours as you wrote it", c, err)
	}
}

// refused is how PATCH /v1/agents/{id}/card at path answers a write err
// refused, given a request id as a request is. The API writes as you, so no
// real request can hit every refusal.
func (f *fixture) refused(path string, err error) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	withRequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.srv.cardRefused(w, r, err) })).
		ServeHTTP(rec, httptest.NewRequest(http.MethodPatch, path, nil))
	return rec
}

// Facts are read from the node for the agent's current conversation, since
// you last looked unless another time is asked.
func TestFactsSince(t *testing.T) {
	f := newFixture(t, nil, testRun("pid:1:1", model.ActivityNeedsYou, model.BecauseTurnDone))
	id := state.AgentID("local", "pid:1:1")
	path := "/v1/agents/" + id + "/facts"
	if rec := f.do(t, http.MethodGet, path, nil); rec.Code != http.StatusOK {
		t.Fatalf("before you looked: %d %s", rec.Code, rec.Body)
	}
	f.post(t, "pid:1:1", model.ActionSeen, "k-seen", "")
	f.do(t, http.MethodGet, path, nil)
	asked := testNow.Add(-time.Hour)
	rec := f.do(t, http.MethodGet, path+"?since="+asked.Format(time.RFC3339), nil)
	if got := decode[model.Facts](t, rec, "application/json"); got.Agent != id || !got.Missing {
		t.Errorf("the facts answered: %+v", got)
	}
	f.node.mu.Lock()
	queries := slices.Clone(f.node.factQueries)
	f.node.mu.Unlock()
	want := []node.FactsQuery{
		{Harness: state.HarnessClaude, SessionID: "00000000-0000-4000-8000-000000000001", Cwd: "/Users/test/projects/pid:1:1"},
		{Harness: state.HarnessClaude, SessionID: "00000000-0000-4000-8000-000000000001", Cwd: "/Users/test/projects/pid:1:1", Since: testNow},
		{Harness: state.HarnessClaude, SessionID: "00000000-0000-4000-8000-000000000001", Cwd: "/Users/test/projects/pid:1:1", Since: asked},
	}
	if len(queries) != len(want) {
		t.Fatalf("the node was asked %+v", queries)
	}
	for i, q := range queries {
		if q.Harness != want[i].Harness || q.SessionID != want[i].SessionID || q.Cwd != want[i].Cwd || !q.Since.Equal(want[i].Since) {
			t.Errorf("query %d: %+v, want %+v", i, q, want[i])
		}
	}
	if rec := f.do(t, http.MethodGet, "/v1/agents/a-ffffffffffff/facts", nil); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown agent: %d", rec.Code)
	}
}

// Changes come after an event or since a time, never from no point; a card
// write is among its agent's changes.
func TestChanges(t *testing.T) {
	f := newFixture(t, nil, testRun("pid:1:1", model.ActivityRunning, ""), testRun("pid:2:2", model.ActivityRunning, ""))
	start := decode[model.Changes](t, f.do(t, http.MethodGet, "/v1/changes?after=0", nil), "application/json")
	if len(start.Agents) != 2 || start.Through == 0 {
		t.Fatalf("from the start: %+v", start)
	}
	if _, err := f.srv.opts.State.WriteCard(state.AgentID("local", "pid:2:2"), model.AuthorYou, 0, model.CardPatch{Goal: new("ship it")}, testNow); err != nil {
		t.Fatal(err)
	}
	rec := f.do(t, http.MethodGet, "/v1/changes?after="+strconv.FormatInt(start.Through, 10), nil)
	c := decode[model.Changes](t, rec, "application/json")
	if len(c.Agents) != 1 || c.Agents[0].Agent != state.AgentID("local", "pid:2:2") || len(c.Agents[0].Card) != 1 ||
		!slices.Equal(c.Agents[0].Card[0].Fields, []string{model.FieldGoal}) || c.Through <= start.Through {
		t.Errorf("after the card's write: %+v", c)
	}
	for _, q := range []string{"", "?after=x", "?since=yesterday", "?after=0&limit=0", "?after=0&limit=501"} {
		if rec := f.do(t, http.MethodGet, "/v1/changes"+q, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("changes%s: %d %s", q, rec.Code, rec.Body)
		}
	}
}
