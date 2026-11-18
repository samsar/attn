package state

import (
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// Your looks are your acts and your prompts; a poll's events and the
// chief's writes aren't, nor a reply attn typed. One 6 hours or more after
// the last marks when you went away; they are kept across a restart.
func TestLooks(t *testing.T) {
	f := newFixture(t)
	r := run("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone)
	f.Apply(snapshot(r), t0)
	if l := f.Looks(); !l.At.IsZero() {
		t.Fatalf("a poll is a look: %+v", l)
	}
	id := AgentID("local", "pid:7:7")
	if _, err := f.Act(id, model.ActionSeen, model.ActionRequest{}, "k-look-1", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if l := f.Looks(); !l.At.Equal(t0.Add(time.Minute)) || !l.Away.IsZero() {
		t.Fatalf("after a look: %+v", l)
	}
	if _, err := f.WriteErrandCard(id, 0, model.CardPatch{Stands: new("tests pass")}, "e-1", 0, t0.Add(8*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if l := f.Looks(); !l.At.Equal(t0.Add(time.Minute)) {
		t.Errorf("the chief's write is a look: %+v", l)
	}
	morning := t0.Add(9 * time.Hour)
	prompted := r
	snap := snapshot(prompted)
	snap.Prompts = map[string][]node.Prompt{"pid:7:7": {{Hash: model.PromptHash("good morning"), At: morning}}}
	f.Apply(snap, morning)
	if l := f.Looks(); !l.At.Equal(morning) || !l.Away.Equal(t0.Add(time.Minute)) {
		t.Errorf("a prompt after a night away: %+v", l)
	}
	f.restart()
	if l := f.Looks(); !l.At.Equal(morning) || !l.Away.Equal(t0.Add(time.Minute)) {
		t.Errorf("after a restart: %+v", l)
	}
}

// A reply attn types is no look of yours.
func TestRepliesAreNoLooks(t *testing.T) {
	f := replyFixture(t)
	f.reply("go on", "k-reply", t0.Add(time.Second))
	f.Apply(withReplyHooks(snapshot(atPromptRun()), node.Prompt{Hash: model.PromptHash("go on"), At: t0.Add(7 * time.Hour)}), t0.Add(7*time.Hour))
	if l := f.Looks(); !l.At.Before(t0.Add(7*time.Hour)) || !l.Away.IsZero() {
		t.Errorf("the prompt of attn's reply is a look: %+v", l)
	}
}

// A shift change attn asks for begins at the desk's safe point, calling off
// a reload; it is called off when its rule no longer holds or by a prompt
// in the desk, unless its handoff has begun; one that didn't begin isn't
// asked again for the same absence.
func TestShiftAsked(t *testing.T) {
	f, desk := chiefFixture(t)
	away := t0.Add(-8 * time.Hour)
	if !f.AskShift(model.BeganDaily, away, t0) {
		t.Fatal("no shift change asked")
	}
	why, waits, handing, ok := f.Shift(t0)
	if !ok || why != model.BeganDaily || waits != "" || !handing.IsZero() {
		t.Errorf("Shift = %q, %q, %v, %v", why, waits, handing, ok)
	}
	change, due := f.NewDeskDue(t0)
	if !due || !change.Auto || change.Why != model.BeganDaily || change.Desk == "" {
		t.Fatalf("due: %+v, %v", change, due)
	}
	if l := f.DeskLifecycle(t0); l == nil || l.NewDesk != nil {
		t.Errorf("a shift change shows as a new desk you asked for: %+v", l)
	}
	f.CallOffShift(t0)
	if _, _, _, ok := f.Shift(t0); ok {
		t.Error("the shift change wasn't called off")
	}

	f.AskShift(model.BeganDaily, away, t0)
	f.ShiftHanding(change.Key, t0)
	if c, _ := f.NewDeskDue(t0); c.Key == "" {
		t.Fatal("no change")
	} else {
		f.ShiftHanding(c.Key, t0)
	}
	snap := snapshot(desk, run("pid:43:1", model.ActivityRunning, ""))
	snap.Prompts = map[string][]node.Prompt{"pid:42:1": {{Hash: model.PromptHash("hi"), At: t0.Add(time.Minute)}}}
	f.Apply(snap, t0.Add(time.Minute))
	if _, _, _, ok := f.Shift(t0.Add(time.Minute)); !ok {
		t.Error("a prompt in the desk called off a shift change under way")
	}
	c, _ := f.NewDeskDue(t0.Add(time.Minute))
	f.NewDeskEnded(c.Key, "its Claude exited", t0.Add(2*time.Minute))
	if f.ShiftFailed() == "" || f.AskShift(model.BeganDaily, away, t0.Add(3*time.Minute)) {
		t.Errorf("a failed shift change asked again for the same absence: %q", f.ShiftFailed())
	}
	if !f.AskShift(model.BeganDaily, away.Add(24*time.Hour), t0.Add(3*time.Minute)) {
		t.Error("no shift change for the next absence")
	}
}

// A prompt typed in the desk calls off the shift change attn asked for, and
// takes up the absence it was for.
func TestDeskPromptCallsOffTheShift(t *testing.T) {
	f, desk := chiefFixture(t)
	f.look(t0.Add(-10*time.Hour), newBatch())
	snap := snapshot(desk, run("pid:43:1", model.ActivityRunning, ""))
	snap.Prompts = map[string][]node.Prompt{"pid:43:1": {{Hash: model.PromptHash("elsewhere"), At: t0}}}
	f.Apply(snap, t0)
	if l := f.Looks(); l.Away.IsZero() {
		t.Fatalf("no absence: %+v", l)
	}
	f.AskShift(model.BeganDaily, f.Looks().Away, t0)
	snap.Prompts = map[string][]node.Prompt{"pid:42:1": {{Hash: model.PromptHash("still here"), At: t0.Add(time.Minute)}}}
	f.Apply(snap, t0.Add(time.Minute))
	if _, _, _, ok := f.Shift(t0.Add(time.Minute)); ok {
		t.Error("a prompt in the desk didn't call off its shift change")
	}
	if l := f.Looks(); !l.Away.IsZero() {
		t.Errorf("the absence wasn't taken up: %+v", l)
	}
}

// A desk prompt older than the newest look, as a hook spooled before a
// restart arrives after it, takes up no absence.
func TestAnOldDeskPromptKeepsTheAbsence(t *testing.T) {
	f, desk := chiefFixture(t)
	f.look(t0.Add(-10*time.Hour), newBatch())
	snap := snapshot(desk, run("pid:43:1", model.ActivityRunning, ""))
	snap.Prompts = map[string][]node.Prompt{"pid:43:1": {{Hash: model.PromptHash("elsewhere"), At: t0}}}
	f.Apply(snap, t0)
	f.restart()
	snap.Prompts["pid:42:1"] = []node.Prompt{{Hash: model.PromptHash("last night"), At: t0.Add(-10 * time.Hour)}}
	f.Apply(snap, t0.Add(time.Minute))
	if l := f.Looks(); !l.Away.Equal(t0.Add(-10 * time.Hour)) {
		t.Errorf("an old prompt in the desk took up the absence: %+v", l)
	}
}

// Asking for the desk or starting an agent is a look (Look); attn's own
// acts aren't, nor news: a shift change calling off a waiting reload, and
// ending the desk before as attn.
func TestAttnsOwnActsAreNoLooks(t *testing.T) {
	f, _ := chiefFixture(t)
	f.Look(t0.Add(time.Minute))
	if l := f.Looks(); !l.At.Equal(t0.Add(time.Minute)) || !l.Away.IsZero() {
		t.Fatalf("after ~: %+v", l)
	}
	night := t0.Add(8 * time.Hour)
	f.Apply(deskSnap(f.deskDoing(model.ActivityRunning, ""), "2.1.200"), night)
	f.ReloadDesk([]model.ReloadCause{model.ReloadPrompt}, "v2", night)
	if !f.AskShift(model.BeganDaily, t0.Add(time.Minute), night) {
		t.Fatal("no shift change asked")
	}
	skipped := f.rec.eventsOf(deskID, store.EventRestartSkipped)
	if len(skipped) != 1 || skipped[0].Source != store.SourceAttn {
		t.Errorf("the reload called off: %+v", skipped)
	}
	if _, err := f.ActAs(store.SourceAttn, deskID, model.ActionDone, model.ActionRequest{Process: model.ProcessKeep}, "k-shift-done", night); err != nil {
		t.Fatal(err)
	}
	done := f.rec.eventsOf(deskID, store.EventIntent)
	if len(done) == 0 || done[len(done)-1].Source != store.SourceAttn {
		t.Errorf("the desk ended as attn: %+v", done)
	}
	if l := f.Looks(); !l.At.Equal(t0.Add(time.Minute)) || !l.Away.IsZero() {
		t.Errorf("attn's own acts moved your looks: %+v", l)
	}
	if rec, err := f.rec.Agent(t.Context(), deskID); err != nil || rec.AttentionSeq == done[len(done)-1].Seq {
		t.Errorf("attn's own act is news: attention at %d, %v", rec.AttentionSeq, err)
	}
	f.Look(t0.Add(9 * time.Hour))
	if l := f.Looks(); !l.At.Equal(t0.Add(9*time.Hour)) || !l.Away.Equal(t0.Add(time.Minute)) {
		t.Errorf("~ after a night away: %+v", l)
	}
}
