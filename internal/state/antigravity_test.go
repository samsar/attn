package state

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// attn starts no Antigravity, so one that ended is yours to pick up, and nothing
// is recorded of a resume it refuses.
func TestAnAntigravityIsYoursToPickUp(t *testing.T) {
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true, harnesses: []node.HarnessInfo{
		{ID: "claude", Name: "Claude Code", Capabilities: []string{"hooks", "transcripts", "restart", "move", "reply"}},
		{ID: model.HarnessAntigravity, Name: "Antigravity", Capabilities: []string{"hooks", "versions"}},
	}}
	f.restart()
	health := node.Health{Interval: 15 * time.Second, Harnesses: []node.HarnessHealth{
		{Harness: "claude", LastAttempt: t0, LastSuccess: t0, Version: "2.1.304"},
		{Harness: model.HarnessAntigravity, LastAttempt: t0, LastSuccess: t0, Version: "1.6.4"},
	}}
	const conversation = "00000000-0000-4000-8000-0000000000a6"
	r := run("pid:77:1", model.ActivityNeedsYou, model.BecauseTurnDone)
	r.Harness, r.Cwd, r.Conversation = model.HarnessAntigravity, "/Users/test/projects/x", node.Conversation{SessionID: conversation}
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: health}, t0)
	id := AgentID("local", r.Key)
	f.act(r.Key, model.ActionPark, model.ActionRequest{}, t0.Add(time.Second))
	f.Apply(node.Snapshot{Exits: map[string]model.Exit{r.Key: model.ExitClosed}, Health: health}, t0.Add(2*time.Second))
	a, ok := f.find(r.Key)
	if !ok || a.Activity != model.ActivityEnded || slices.Contains(a.Actions, model.ActionResume) {
		t.Errorf("ended: %+v, %v; want no resume offered", a, ok)
	}
	const want = "its process has ended, and attn can't start Antigravity here; to pick it up, run this in a terminal: " +
		"cd /Users/test/projects/x && agy --conversation " + conversation
	if _, started, err := f.BeginResume(id, nextKey(), t0.Add(3*time.Second)); started || !errors.Is(err, ErrEnded) || err.Error() != want {
		t.Errorf("resume: %v, %v\nwant %s", started, err, want)
	}
	if a := f.agent(r.Key); a.Intent != model.IntentPaused {
		t.Errorf("a refused resume left it %s", a.Intent)
	}
}
