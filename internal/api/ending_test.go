package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// Done on a hosted agent at its prompt ends its Claude: answered with the run
// attn ends, which the recovery loop the state wakes stops at once, then ends
// the now-empty server. Once its Claude has exited the run is judged ended
// and nothing is resumed.
func TestDoneEndsAHostedClaude(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, runs := hostingFixture(t, sqlitetest.Open(t), "pid:1:1")
		r := runs["pid:1:1"]
		f.node.idleEnds = true
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			f.srv.RunRecovery(ctx)
		}()
		synctest.Wait()

		rec := f.post(t, "pid:1:1", model.ActionDone, "k-done", "")
		res := decode[model.ActionResult](t, rec, "application/json")
		if rec.Code != http.StatusOK || res.Ending != r.RunID || res.Agent.State != model.StateDone {
			t.Fatalf("done: %d %+v; want its Claude ending", rec.Code, res)
		}
		synctest.Wait()
		f.node.mu.Lock()
		stops, idles := slices.Clone(f.node.stops), f.node.endIdles
		f.node.mu.Unlock()
		if !slices.Equal(stops, []string{r.RunID}) || !strings.Contains(f.log.String(), `"msg":"ending a run in attn's tmux","run":"`+r.RunID+`"`) {
			t.Errorf("stopped %q; want its run, logged:\n%s", stops, f.log.String())
		}
		if idles == 0 {
			t.Error("attn didn't end its server, which hosts nothing once the run stopped")
		}
		if !strings.Contains(f.log.String(), `"msg":"ending the Claude of an agent you archived"`) {
			t.Errorf("the log doesn't say why it ends:\n%s", f.log.String())
		}

		if !f.srv.opts.State.Stopping(r.RunID) {
			t.Error("its Claude still exiting, attn no longer ends its run")
		}

		// Its Claude exits.
		f.node.set()
		f.srv.Sync()
		synctest.Wait()
		if f.srv.opts.State.Stopping(r.RunID) || len(f.node.Starts()) != 0 {
			t.Errorf("once its Claude exited: stopping %v, started %+v; want it ended, nothing resumed", f.srv.opts.State.Stopping(r.RunID), f.node.Starts())
		}
		cancel()
		<-done
	})
}

// Done and drop of a working hosted agent ask what to do with its Claude.
// Without a process choice: 409 working, saying what it is doing, nothing
// changed. keep archives it and leaves its Claude running; end ends it, and
// it is no longer working; keep is then refused (409 ending). An agent you
// started in your own terminal is never ended: end is 409 cant-end, done
// works as before. An unknown process choice is a 400.
func TestDoneAsksOfAWorkingClaude(t *testing.T) {
	f, runs := hostingFixture(t, sqlitetest.Open(t), "pid:1:1")
	r := runs["pid:1:1"]
	r.Activity, r.Because = model.ActivityRunning, ""
	yours := testRun("pid:2:2", model.ActivityNeedsYou, model.BecauseTurnDone)
	yours.Terminal = model.TerminalGhostty
	f.node.set(r, yours)
	f.srv.Sync()
	if busy := f.agentOf(t, "pid:1:1").Busy; busy != "is working" {
		t.Errorf("busy %q, want it working", busy)
	}

	rec := f.post(t, "pid:1:1", model.ActionDone, "k-1", "")
	if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != http.StatusConflict || p.Type != model.ProblemWorking ||
		p.Detail != "“title pid:1:1” is working" {
		t.Errorf("done without a process: %d %+v", rec.Code, p)
	}
	if a := f.agentOf(t, "pid:1:1"); a.Intent != model.IntentActive {
		t.Errorf("refused, yet %s", a.Intent)
	}

	rec = f.post(t, "pid:1:1", model.ActionDone, "k-2", `{"process":"keep"}`)
	if res := decode[model.ActionResult](t, rec, "application/json"); rec.Code != http.StatusOK || res.Ending != "" || res.Agent.State != model.StateDone {
		t.Errorf("done, keep: %d %+v", rec.Code, res)
	}
	f.srv.recover(t.Context())
	if len(f.node.stops) != 0 {
		t.Errorf("done, keep, stopped %q", f.node.stops)
	}

	rec = f.post(t, "pid:1:1", model.ActionDrop, "k-3", `{"process":"end"}`)
	if res := decode[model.ActionResult](t, rec, "application/json"); rec.Code != http.StatusOK || res.Ending != r.RunID || res.Agent.State != model.StateDropped || res.Agent.Busy != "" {
		t.Errorf("drop, end: %d %+v; want it ending, its work no longer asked of", rec.Code, res)
	}
	f.srv.recover(t.Context())
	if !slices.Equal(f.node.stops, []string{r.RunID}) {
		t.Errorf("drop, end, stopped %q; want its run", f.node.stops)
	}
	rec = f.post(t, "pid:1:1", model.ActionDone, "k-6", `{"process":"keep"}`)
	if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != http.StatusConflict || p.Type != model.ProblemEnding ||
		p.Detail != "attn is ending its Claude already, as you archived it: it can't be left running" {
		t.Errorf("done, keep, as attn ends it: %d %+v", rec.Code, p)
	}

	rec = f.post(t, "pid:2:2", model.ActionDone, "k-4", `{"process":"end"}`)
	if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != http.StatusConflict || p.Type != model.ProblemCantEnd ||
		p.Detail != "attn never ends a Claude it didn't start: “title pid:2:2” runs in Ghostty" {
		t.Errorf("end of one of yours: %d %+v", rec.Code, p)
	}
	rec = f.post(t, "pid:2:2", model.ActionDone, "k-5", "")
	if res := decode[model.ActionResult](t, rec, "application/json"); rec.Code != http.StatusOK || res.Ending != "" {
		t.Errorf("done of one of yours: %d %+v", rec.Code, res)
	}

	for _, body := range []string{`{"process":"end"}`, `{"process":"kill"}`} {
		action := model.ActionPark
		if strings.Contains(body, "kill") {
			action = model.ActionDrop
		}
		if rec := f.post(t, "pid:2:2", action, "k-"+action, body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s with %s: %d %s", action, body, rec.Code, rec.Body)
		}
	}
	// Its run stopped but its Claude still listed as it exits: attn is ending it
	// until the poll sees it go.
	if !f.srv.opts.State.Stopping(r.RunID) {
		t.Error("its Claude still exiting, attn no longer ends its run")
	}
}
