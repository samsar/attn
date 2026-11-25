package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/state"
)

// proposalsFixture is a chief fixture with an agent needing you whose
// where-it-stands you wrote.
func proposalsFixture(t *testing.T) (*chiefFixture, string) {
	t.Helper()
	c := newChiefFixture(t, testRun("pid:61:61", model.ActivityNeedsYou, model.BecauseTurnDone))
	id := state.AgentID("local", "pid:61:61")
	if rec := c.send(t, http.MethodPatch, "/v1/agents/"+id+"/card", http.Header{"Content-Type": {"application/json"}},
		`{"version":0,"stands":"tests pass"}`); rec.Code != http.StatusOK {
		t.Fatalf("your write: %d %s", rec.Code, rec.Body)
	}
	return c, id
}

// proposalExchanges is every proposal route and problem, for the contract
// test: the chief's write proposing a field of yours, proposals made,
// repeated and refused, listed, accepted, declined and past the day's cap.
func proposalExchanges(t *testing.T) []exchange {
	t.Helper()
	c, id := proposalsFixture(t)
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
	js := http.Header{"Content-Type": {"application/json"}}
	chief := http.Header{"Content-Type": {"application/json"}, actorHeader: {chiefActor}}
	card := "/v1/agents/" + id + "/card"
	keep(http.MethodPatch, card, http.StatusOK, chief, `{"version":1,"stands":"tests fail","next_step":"fix them","why":"CI went red"}`)
	keep(http.MethodPatch, card, http.StatusBadRequest, chief, `{"version":2,"title":"x"}`)
	keep(http.MethodPatch, card, http.StatusBadRequest, js, `{"version":2,"goal":"x","why":"y"}`)

	const route = "/v1/proposals"
	title := jsonOf(model.ProposeRequest{Agent: id, Kind: model.ProposalField, Field: model.FieldTitle, Value: new("fix the race"), Why: "clearer"})
	keep(http.MethodPost, route, http.StatusForbidden, js, title)
	made := decodeJSON[model.Proposed](t, keep(http.MethodPost, route, http.StatusCreated, chief, title))
	keep(http.MethodPost, route, http.StatusOK, chief, title)
	keep(http.MethodPost, route, http.StatusBadRequest, chief, jsonOf(model.ProposeRequest{Agent: id, Kind: model.ProposalField, Field: model.FieldHealth, Value: new("x"), Why: "y"}))
	keep(http.MethodPost, route, http.StatusConflict, chief, jsonOf(model.ProposeRequest{Agent: id, Kind: model.ProposalField, Field: model.FieldNextStep, Value: new("x"), Why: "y"}))
	keep(http.MethodPost, route, http.StatusNotFound, chief, jsonOf(model.ProposeRequest{Agent: "a-000000000000", Kind: model.ProposalField, Field: model.FieldTitle, Value: new("x"), Why: "y"}))
	keep(http.MethodPost, route, http.StatusBadRequest, chief, `{"agent":`)

	keep(http.MethodGet, route, http.StatusOK, nil, "")
	keep(http.MethodGet, route+"?state=all&agent="+id+"&limit=1", http.StatusOK, nil, "")
	keep(http.MethodGet, route+"?state=later", http.StatusBadRequest, nil, "")
	keep(http.MethodGet, route+"?before=p-000000000000", http.StatusNotFound, nil, "")
	keep(http.MethodGet, "/v1/chief", http.StatusOK, nil, "")

	accept := func(p model.Proposed) string { return route + "/" + p.Proposal.ID + "/accept" }
	decline := func(p model.Proposed) string { return route + "/" + p.Proposal.ID + "/decline" }
	keep(http.MethodPost, accept(made), http.StatusForbidden, chief, "")
	keep(http.MethodPost, accept(made), http.StatusOK, nil, "")
	keep(http.MethodPost, accept(made), http.StatusOK, nil, "")
	keep(http.MethodPost, decline(made), http.StatusConflict, nil, "")
	// A wait with a note superseded by one until a time, and decisions of
	// yours.
	wait := func(st model.StatusChange) string {
		return jsonOf(model.ProposeRequest{Agent: id, Kind: model.ProposalStatus, Status: &st, Why: "blocked"})
	}
	keep(http.MethodPost, route, http.StatusCreated, chief, wait(model.StatusChange{Action: model.ActionWait, On: model.WaitingOnOther, Note: "the design review"}))
	keep(http.MethodPost, route, http.StatusCreated, chief, wait(model.StatusChange{Action: model.ActionWait, On: model.WaitingOnTime, Until: testNow.Add(time.Hour)}))
	keep(http.MethodPatch, card, http.StatusOK, js, `{"version":3,"decisions":["a mutex"]}`)
	keep(http.MethodPost, route, http.StatusCreated, chief, jsonOf(model.ProposeRequest{Agent: id, Kind: model.ProposalField, Field: model.FieldDecisions, Items: []string{"a queue"}, Why: "y"}))
	keep(http.MethodGet, route, http.StatusOK, nil, "")
	done := decodeJSON[model.Proposed](t, keep(http.MethodPost, route, http.StatusCreated, chief,
		jsonOf(model.ProposeRequest{Agent: id, Kind: model.ProposalStatus, Status: &model.StatusChange{Action: model.ActionDone}, Why: "merged"})))
	keep(http.MethodPost, accept(done), http.StatusBadRequest, js, `{"process":"maybe"}`)
	keep(http.MethodPost, accept(done), http.StatusOK, js, `{}`)
	keep(http.MethodPost, route+"/p-000000000000/accept", http.StatusNotFound, nil, "")

	keep(http.MethodPost, route+"/p-000000000000/decline", http.StatusForbidden, chief, "")
	keep(http.MethodGet, route+"?state=ended", http.StatusOK, nil, "")

	// Past the day's cap, the chief's view says so.
	other, id2 := proposalsFixture(t)
	for i := range 100 {
		req := jsonOf(model.ProposeRequest{Agent: id2, Kind: model.ProposalField, Field: model.FieldStands, Value: new(fmt.Sprint("try ", i)), Why: "y"})
		if rec := other.send(t, http.MethodPost, route, chief, req); rec.Code != http.StatusCreated {
			t.Fatalf("proposal %d: %d %s", i, rec.Code, rec.Body)
		}
	}
	for _, x := range []struct {
		method, path string
		header       http.Header
		body         string
		code         int
	}{
		{http.MethodPost, route, chief, jsonOf(model.ProposeRequest{Agent: id2, Kind: model.ProposalField, Field: model.FieldStands, Value: new("more"), Why: "y"}), http.StatusTooManyRequests},
		{http.MethodGet, "/v1/chief", nil, "", http.StatusOK},
	} {
		rec := other.send(t, x.method, x.path, x.header, x.body)
		if rec.Code != x.code {
			t.Errorf("%s %s: %d, want %d", x.method, x.path, rec.Code, x.code)
		}
		out = append(out, exchange{x.method, x.path, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String()})
	}
	return out
}

// The chief's write proposes what you wrote and writes the rest as the
// chief; a declined one isn't proposed again; the request line names a
// proposal's id and never its words; every change tells the watch streams.
func TestProposalsAPI(t *testing.T) {
	c, id := proposalsFixture(t)
	var log bytes.Buffer
	c.srv.log = slog.New(slog.NewJSONHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	chief := http.Header{"Content-Type": {"application/json"}, actorHeader: {chiefActor}}
	seq := c.srv.opts.State.Seq()
	rec := c.send(t, http.MethodPatch, "/v1/agents/"+id+"/card", chief, `{"version":1,"stands":"plantedvalue","next_step":"fix them","why":"plantedwhy"}`)
	written := decodeJSON[model.Card](t, rec.Body.String())
	if rec.Code != http.StatusOK || written.Stands.Value != "tests pass" || written.NextStep.By != model.AuthorChief || len(written.Proposals) != 1 {
		t.Fatalf("the chief's write: %d %+v", rec.Code, written)
	}
	if c.srv.opts.State.Seq() == seq {
		t.Error("the sequence didn't move")
	}
	p := written.Proposals[0].Proposal
	if rec := c.send(t, http.MethodPost, "/v1/proposals/"+p.ID+"/decline", nil, ""); rec.Code != http.StatusOK {
		t.Fatalf("decline: %d %s", rec.Code, rec.Body)
	}
	again := jsonOf(model.ProposeRequest{Agent: id, Kind: model.ProposalField, Field: model.FieldStands, Value: new("plantedvalue"), Why: "plantedwhy"})
	if rec := c.send(t, http.MethodPost, "/v1/proposals", chief, again); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "declined-recently") {
		t.Errorf("proposed again: %d %s", rec.Code, rec.Body)
	}
	logged := log.String()
	if strings.Contains(logged, "planted") || !strings.Contains(logged, `"proposal":"`+p.ID+`"`) {
		t.Errorf("the log:\n%s", logged)
	}
	if ch := c.chiefNowOf(t); ch.Proposals == nil || ch.Proposals.Open != 0 {
		t.Errorf("the chief's count: %+v", ch.Proposals)
	}
}

// decodeJSON is body decoded as T, failing the test where it isn't.
func decodeJSON[T any](t *testing.T, body string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return v
}
