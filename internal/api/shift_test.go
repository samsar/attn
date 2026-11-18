package api

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
)

// pausedAt sets the account's five-hour window at pct and waits for the
// errands to take it in.
func (c *chiefFixture) pausedAt(t *testing.T, pct float64) {
	t.Helper()
	c.node.mu.Lock()
	c.node.snap.Usage = []model.AccountUsage{{Harness: "claude", FiveHour: &model.UsageWindow{UsedPercent: pct, ResetsAt: testNow.Add(time.Hour)}}}
	c.node.mu.Unlock()
	c.srv.Sync()
	c.srv.errands.Kick()
	waitFor(t, func() bool { return (c.srv.errands.Paused() != "") == (pct >= 80) })
}

// ~ or attn chief is a look of yours. After a night away it finds the
// shift change due; during the pause the change waits and the old desk
// opens; once the pause lifts, with nothing left to hand off, the new desk
// begins at once and opens, the old one ended as attn's act, never yours.
func TestShiftAtYourFirstLook(t *testing.T) {
	c := newChiefFixture(t)
	c.setting(model.ChiefSetting{Errands: model.ErrandKinds{Memory: true}})
	evening := testNow.Add(-11 * time.Hour)
	c.srv.opts.Now = func() time.Time { return evening }
	code, first, why := c.ask(t, "k-shift-desk", `{"new":true}`)
	if code != http.StatusCreated || first.Desk == nil {
		t.Fatalf("POST /v1/chief: %d %s", code, why)
	}
	if l := c.srv.opts.State.Looks(); !l.At.Equal(evening) {
		t.Errorf("starting the desk is no look: %+v", l)
	}
	left := testNow.Add(-10 * time.Hour)
	c.srv.opts.State.Look(left)
	c.srv.opts.Now = func() time.Time { return testNow }
	c.runErrands(t)

	c.pausedAt(t, 83)
	code, got, why := c.ask(t, "k-look-paused", "")
	if code != http.StatusOK || got.Desk == nil || got.Desk.ID != first.Desk.ID || len(c.node.Starts()) != 1 {
		t.Fatalf("your first look during the pause: %d %s, desk %+v, %d starts", code, why, got.Desk, len(c.node.Starts()))
	}
	if l := c.srv.opts.State.Looks(); !l.At.Equal(testNow) || !l.Away.Equal(left) {
		t.Errorf("~ after a night away: %+v", l)
	}

	c.pausedAt(t, 20)
	code, got, why = c.ask(t, "k-look-again", "")
	if code != http.StatusCreated || got.Desk == nil || got.Desk.ID == first.Desk.ID || len(c.node.Starts()) != 2 {
		t.Fatalf("your look once the pause lifts: %d %s, desk %+v, %d starts", code, why, got.Desk, len(c.node.Starts()))
	}
	events := decode[model.AgentEvents](t, c.do(t, http.MethodGet, "/v1/agents/"+first.Desk.ID+"/events", nil), "application/json")
	if !slices.ContainsFunc(events.Events, func(e model.AgentEvent) bool { return e.Type == "intent" && e.Source == "attn" }) ||
		slices.ContainsFunc(events.Events, func(e model.AgentEvent) bool { return e.Source == "you" }) {
		t.Errorf("the old desk's events: %+v", events.Events)
	}
}

// Starting an agent is a look of yours; a request the chief sends isn't.
func TestStartsAreLooks(t *testing.T) {
	f := newFixture(t, nil)
	h := http.Header{"Content-Type": {"application/json"}, "Idempotency-Key": {"k-chief-start"}, actorHeader: {chiefActor}}
	f.send(t, http.MethodPost, "/v1/runs", h, runBody(t, model.RunRequest{Dir: t.TempDir()}))
	if l := f.srv.opts.State.Looks(); !l.At.IsZero() {
		t.Errorf("the chief's start is a look: %+v", l)
	}
	if rec := f.startRun(t, "k-your-start", runBody(t, model.RunRequest{Dir: t.TempDir()})); rec.Code != http.StatusCreated {
		t.Fatalf("POST /v1/runs: %d %s", rec.Code, rec.Body)
	}
	if l := f.srv.opts.State.Looks(); !l.At.Equal(testNow) {
		t.Errorf("your start is no look: %+v", l)
	}
}
