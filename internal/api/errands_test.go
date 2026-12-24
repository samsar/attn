package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/state"
)

// errandAnswer is what the desk's harness answers an errand.
const errandAnswer = `{"stands":"tests pass","next_step":"merge","needs":"a review of #12","decisions":["a mutex"],"goal":"",` +
	`"health":{"verdict":"stuck","why":"TestSync failed 4 times the same way"}}`

// CanRunErrands says the desk's harness runs errands, unless it is too old.
func (h *deskHarness) CanRunErrands() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.tooOld != "" {
		return &harness.NoDesk{Reason: h.tooOld}
	}
	return nil
}

// Errand answers every errand with errandAnswer, as a Claude would.
func (*deskHarness) Errand(context.Context, harness.ErrandSpec) (harness.ErrandResult, error) {
	return harness.ErrandResult{
		Subtype: "success", Turns: 1, CostUSD: 0.03, TokensIn: 9000, TokensOut: 600, TokensCached: 4000, Output: json.RawMessage(errandAnswer),
	}, nil
}

// runErrands runs c's errands until the test ends.
func (c *chiefFixture) runErrands(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.srv.RunErrands(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

// errandsOf is GET /v1/chief/errands with query.
func (c *chiefFixture) errandsOf(t *testing.T, query string) model.Errands {
	t.Helper()
	rec := c.do(t, http.MethodGet, "/v1/chief/errands"+query, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/chief/errands%s: %d %s", query, rec.Code, rec.Body)
	}
	return decode[model.Errands](t, rec, "application/json")
}

// Opening an agent whose card is behind its events runs its errand at once:
// its card written as the chief, the errand listed with the agent's title,
// today's count, and the agent judged stuck; the node is watched while it
// was due.
func TestErrandOnOpening(t *testing.T) {
	c := newChiefFixture(t, testRun("pid:1:1", model.ActivityNeedsYou, model.BecauseTurnDone))
	c.runErrands(t)
	id := state.AgentID("local", "pid:1:1")
	c.post(t, "pid:1:1", model.ActionSeen, "k-look", "")
	waitFor(t, func() bool {
		out := c.errandsOf(t, "")
		return len(out.Errands) == 1 && out.Errands[0].State == model.ErrandDone
	})
	out := c.errandsOf(t, "")
	e := out.Errands[0]
	if e.Agent != id || e.Title == "" || e.Why != model.ErrandOpened || e.TokensIn != 9000 || e.Verdict != model.VerdictStuck ||
		!strings.Contains(strings.Join(e.Wrote, ","), "stands") {
		t.Errorf("the errand: %+v", e)
	}
	if out.Today.Count != 1 || out.Today.Cap != 150 || out.Today.TokensIn != 9000 || len(out.Stuck) != 1 || out.Stuck[0].Agent != id {
		t.Errorf("today %+v, stuck %+v", out.Today, out.Stuck)
	}
	card := decode[model.Card](t, c.do(t, http.MethodGet, "/v1/agents/"+id+"/card", nil), "application/json")
	if card.Stands.Value != "tests pass" || card.Stands.By != model.AuthorChief || card.Needs.Value != "a review of #12" ||
		card.Health.Value.Verdict != model.VerdictStuck || card.Health.By != model.AuthorChief {
		t.Errorf("the card: %+v", card)
	}
	if got := decode[model.AgentDetail](t, c.do(t, http.MethodGet, "/v1/agents/"+id, nil), "application/json"); got.Agent.Unread {
		t.Error("the chief's write made the agent unread")
	}
	// The runner lets go of the watch on its next look, after the errand reads as done.
	waitFor(t, func() bool {
		w := c.node.watchedCalls()
		return len(w) >= 2 && w[0] && !w[len(w)-1]
	})
}

// The pause shows on GET /v1/chief and GET /v1/chief/errands; chief: off
// says why none run.
func TestErrandsPausedAndOff(t *testing.T) {
	c := newChiefFixture(t)
	c.node.mu.Lock()
	c.node.snap.Usage = []model.AccountUsage{{Harness: "claude", FiveHour: &model.UsageWindow{UsedPercent: 83, ResetsAt: testNow.Add(time.Hour)}}}
	c.node.mu.Unlock()
	c.srv.Sync()
	c.runErrands(t)
	waitFor(t, func() bool { return c.chiefNowOf(t).Paused == "5h at 83%" })
	if out := c.errandsOf(t, ""); out.Paused != "5h at 83%" || out.Off != "" {
		t.Errorf("errands paused %q, off %q", out.Paused, out.Off)
	}
	c.setting(model.ChiefSetting{Off: true})
	c.srv.Notify()
	waitFor(t, func() bool { return strings.Contains(c.errandsOf(t, "").Off, "chief: off") })
	if got := c.chiefNowOf(t).Paused; got != "" {
		t.Errorf("paused %q with chief: off", got)
	}
}

// Errands are opt-in: with the default chief: setting the desk is still
// available, but no errand runs and the chief's view says why.
func TestErrandsOffTheDefault(t *testing.T) {
	c := newChiefFixture(t)
	c.runErrands(t)
	c.setting(model.ChiefSetting{})
	c.srv.Notify()
	waitFor(t, func() bool { return strings.Contains(c.errandsOf(t, "").Off, "leaves the chief's errands off") })
}

// GET /v1/chief/errands pages newest first and refuses a malformed query; a
// daemon hosting no chief has none.
func TestErrandsPages(t *testing.T) {
	c := newChiefFixture(t, testRun("pid:1:1", model.ActivityNeedsYou, model.BecauseTurnDone))
	id := state.AgentID("local", "pid:1:1")
	for i, at := range []time.Time{testNow.Add(-2 * time.Hour), testNow.Add(-time.Hour), testNow} {
		e := model.Errand{ID: "e-00000000000" + string(rune('1'+i)), Agent: id, Why: model.ErrandAfterTurn, Model: "sonnet", State: model.ErrandDone, StartedAt: at, EndedAt: at.Add(time.Second)}
		if err := c.srv.opts.State.RecordErrand(e, at); err != nil {
			t.Fatal(err)
		}
	}
	first := c.errandsOf(t, "?limit=2")
	if len(first.Errands) != 2 || first.Errands[0].ID != "e-000000000003" || first.Before != "e-000000000002" {
		t.Fatalf("the first page: %+v", first)
	}
	if rest := c.errandsOf(t, "?limit=2&before="+first.Before); len(rest.Errands) != 1 || rest.Errands[0].ID != "e-000000000001" || rest.Before != "" {
		t.Errorf("the rest: %+v", rest)
	}
	if since := c.errandsOf(t, "?since="+testNow.Add(-90*time.Minute).Format(time.RFC3339)); len(since.Errands) != 2 {
		t.Errorf("since 90 minutes ago: %+v", since)
	}
	for _, q := range []string{"?limit=0", "?limit=201", "?limit=x", "?since=yesterday", "?before=e-00000000000f"} {
		if rec := c.do(t, http.MethodGet, "/v1/chief/errands"+q, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", q, rec.Code)
		}
	}
	if rec := newFixture(t, nil).do(t, http.MethodGet, "/v1/chief/errands", nil); rec.Code != http.StatusNotFound {
		t.Errorf("no chief: %d, want 404", rec.Code)
	}
}
