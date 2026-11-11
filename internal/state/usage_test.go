package state

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

func withContext(r node.Run, tokens, window int64) node.Run {
	r.Conversation.Context = node.Context{Tokens: tokens, Window: window}
	return r
}

// An agent's context is how full its live conversation's window is, rounded
// as Claude rounds it; none while either number is unknown or once its run
// has ended. A change is one clients refetch for, and writes nothing.
func TestAgentContext(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(withContext(run("a", model.ActivityRunning, ""), 124_500, 200_000)), t0)
	if got := f.agent("a").Context; got == nil || *got != (model.Context{UsedTokens: 124_500, WindowTokens: 200_000, UsedPercent: 62}) {
		t.Fatalf("context %+v", got)
	}
	seq, events := f.Seq(), len(f.rec.eventsOf(AgentID("local", "a")))
	f.Apply(snapshot(withContext(run("a", model.ActivityRunning, ""), 150_000, 200_000)), t0.Add(time.Second))
	if got := f.agent("a").Context; got == nil || got.UsedPercent != 75 {
		t.Errorf("after the next response: %+v", got)
	}
	if f.Seq() == seq {
		t.Error("the context changed, and the sequence didn't")
	}
	if n := len(f.rec.eventsOf(AgentID("local", "a"))); n != events {
		t.Errorf("%d events written for a new context", n-events)
	}

	for _, r := range []node.Run{
		withContext(run("a", model.ActivityRunning, ""), 0, 200_000),       // compacted: no response since
		withContext(run("a", model.ActivityRunning, ""), 150_000, 0),       // a model attn can't size
		withContext(run("a", model.ActivityRunning, ""), 900_000, 200_000), // over: capped, as Claude caps it
	} {
		f.Apply(snapshot(r), t0.Add(2*time.Second))
		got := f.agent("a").Context
		switch c := r.Conversation.Context; {
		case c.Tokens == 0 || c.Window == 0:
			if got != nil {
				t.Errorf("%+v: context %+v, want none", c, got)
			}
		case got == nil || got.UsedPercent != 100:
			t.Errorf("%+v: context %+v, want 100%%", c, got)
		}
	}

	f.act("a", model.ActionPark, model.ActionRequest{}, t0.Add(3*time.Second))
	f.Apply(snapshot(), t0.Add(4*time.Second))
	if a := f.agent("a"); a.Activity != model.ActivityEnded || a.Context != nil {
		t.Errorf("after its run ended: %s, context %+v", a.Activity, a.Context)
	}
}

func TestUsage(t *testing.T) {
	f := newFixture(t)
	if got := f.Usage(); len(got.Accounts) != 1 || got.Accounts[0] != (model.AccountUsage{Harness: "claude", ConfigDir: "/Users/test/.claude"}) {
		t.Fatalf("before any numbers: %+v", got)
	}
	five := &model.UsageWindow{UsedPercent: 61.4, ResetsAt: t0.Add(2 * time.Hour), ReportedAt: t0}
	snap := snapshot()
	snap.Usage = []model.AccountUsage{{Harness: "claude", ConfigDir: "/elsewhere", FiveHour: five}}
	seq := f.Seq()
	if !f.Apply(snap, t0) || f.Seq() == seq {
		t.Error("new usage isn't a change")
	}
	got := f.Usage().Accounts[0]
	if got.ConfigDir != "/Users/test/.claude" || got.FiveHour == nil || *got.FiveHour != *five || got.SevenDay != nil {
		t.Errorf("usage %+v", got)
	}
	seq = f.Seq()
	if f.Apply(snap, t0.Add(time.Second)) || f.Seq() != seq {
		t.Error("the same usage again is a change")
	}
	later := *five
	later.ReportedAt = t0.Add(time.Minute)
	snap.Usage = []model.AccountUsage{{Harness: "claude", ConfigDir: "/elsewhere", FiveHour: &later}}
	if !f.Apply(snap, t0.Add(time.Minute)) || !f.Usage().Accounts[0].FiveHour.ReportedAt.Equal(later.ReportedAt) {
		t.Error("the same numbers fetched anew, which the board ages by, aren't a change")
	}
}

// A window Claude fetched anew is a sample kept in the observation's write:
// one per window and fetch, none when the same numbers are seen again. A
// failed write keeps them for the next one that works, and a restarted
// daemon's first look at the same numbers doesn't keep them twice.
func TestUsageSamples(t *testing.T) {
	f := newFixture(t)
	at := func(five, seven time.Time, used float64) node.Snapshot {
		snap := snapshot()
		snap.Usage = []model.AccountUsage{{
			Harness:  "claude",
			FiveHour: &model.UsageWindow{UsedPercent: used, ResetsAt: t0.Add(2 * time.Hour), ReportedAt: five},
			SevenDay: &model.UsageWindow{UsedPercent: 30, ResetsAt: t0.Add(90 * time.Hour), ReportedAt: seven},
		}}
		return snap
	}
	samples := func() []string {
		t.Helper()
		got, err := f.rec.UsageSamples(t.Context(), t0.Add(-time.Hour), t0.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, 0, len(got))
		for _, s := range got {
			out = append(out, fmt.Sprintf("%s %s %g %s", s.Window, s.ReportedAt.Sub(t0), s.UsedPercent, s.ConfigDir))
		}
		return out
	}
	f.Apply(at(t0, t0, 40), t0)
	f.Apply(at(t0, t0, 40), t0.Add(time.Second))
	f.rec.fail(errors.New("disk full"))
	f.Apply(at(t0.Add(10*time.Minute), t0, 42), t0.Add(10*time.Minute))
	f.rec.fail(nil)
	f.Apply(at(t0.Add(10*time.Minute), t0, 42), t0.Add(11*time.Minute))
	f.restart()
	f.Apply(at(t0.Add(10*time.Minute), t0, 42), t0.Add(12*time.Minute))
	want := []string{"five_hour 0s 40 /Users/test/.claude", "seven_day 0s 30 /Users/test/.claude", "five_hour 10m0s 42 /Users/test/.claude"}
	if got := samples(); !slices.Equal(got, want) {
		t.Errorf("samples %q, want %q", got, want)
	}
}
