package state

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

// The conversations attn may keep are every one of this machine's agents,
// earlier ones too, on the board or archived; the chief's desk's and those on
// other hosts aren't among them. (The fixture's other agent left as it began.)
func TestLocalConversations(t *testing.T) {
	f, desk := chiefFixture(t)
	held := run("held", model.ActivityNeedsYou, model.BecauseTurnDone)
	quiet := untitled(run("quiet", model.ActivityNeedsYou, model.BecauseTurnDone))
	left := run("left", model.ActivityNeedsYou, model.BecauseTurnDone)
	f.Apply(snapshot(desk, held, quiet, left), t0)
	held = withSession(held, "session-held-2")
	f.Apply(snapshot(desk, held, quiet, left), t0.Add(time.Minute))
	f.act("left", model.ActionDone, model.ActionRequest{}, t0.Add(2*time.Minute))
	f.Apply(snapshot(desk, held, quiet), t0.Add(3*time.Minute))
	elsewhere := store.Agent{ID: "a-00000000000e", Harness: "claude", Host: "box", Cwd: "/home/me", Intent: store.Intent{Kind: model.IntentActive, At: t0}, CreatedAt: t0}
	if err := f.rec.Write(t.Context(), func(tx store.Tx) error {
		if err := tx.PutAgent(elsewhere); err != nil {
			return err
		}
		return tx.PutConversation("session-elsewhere", elsewhere.ID, t0)
	}); err != nil {
		t.Fatal(err)
	}

	check := func(when string) {
		t.Helper()
		got, err := f.LocalConversations()
		if err != nil {
			t.Fatal(err)
		}
		of := func(key, title, session string, current, begun, onBoard bool) LocalConversation {
			return LocalConversation{SessionID: session, AgentID: AgentID("local", key), Title: title, Harness: "claude", Cwd: "/Users/test/projects/" + key,
				Current: current, Begun: begun, OnBoard: onBoard}
		}
		want := []LocalConversation{
			of("held", "title held", "session-held", false, false, true),
			of("held", "title held", "session-held-2", true, true, true),
			of("quiet", "quiet-name", "session-quiet", true, false, true),
			of("left", "title left", "session-left", true, true, false),
			of("pid:43:1", "title pid:43:1", "session-pid:43:1", true, true, false),
		}
		sort := func(a, b LocalConversation) int { return strings.Compare(a.SessionID, b.SessionID) }
		slices.SortFunc(got, sort)
		slices.SortFunc(want, sort)
		if !slices.Equal(got, want) {
			t.Errorf("%s:\n %+v\nwant\n %+v", when, got, want)
		}
	}
	check("running")
	f.restart()
	f.Apply(snapshot(held, quiet), t0.Add(4*time.Minute))
	check("after a restart")
}

// A card says its agent's transcript is gone, or goes soon, after its own
// words, while its process has ended and it is on the board; a change of the
// notes is a change of the board.
func TestTranscriptNotes(t *testing.T) {
	f := newFixture(t)
	a := run("a", model.ActivityNeedsYou, model.BecauseTurnDone)
	live := run("live", model.ActivityNeedsYou, model.BecauseTurnDone)
	done := run("done", model.ActivityNeedsYou, model.BecauseTurnDone)
	f.Apply(snapshot(a, live, done), t0)
	f.act("a", model.ActionPark, model.ActionRequest{}, t0.Add(time.Minute))
	f.act("done", model.ActionDone, model.ActionRequest{}, t0.Add(time.Minute))
	f.Apply(snapshot(live), t0.Add(2*time.Minute))

	for _, tt := range []struct {
		note TranscriptNote
		want string
	}{
		{TranscriptNote{Days: 3}, "paused · ended · transcript goes in 3d"},
		{TranscriptNote{Days: 1}, "paused · ended · transcript goes in 1d"},
		{TranscriptNote{}, "paused · ended · transcript goes today"},
		{TranscriptNote{Gone: true}, "paused · ended · transcript gone"},
	} {
		notes := map[string]TranscriptNote{"session-a": tt.note, "session-live": tt.note, "session-done": tt.note}
		before := f.Seq()
		if !f.NoteTranscripts(notes) || f.Seq() == before {
			t.Errorf("%+v changed nothing", tt.note)
		}
		if f.NoteTranscripts(notes) {
			t.Errorf("%+v again is a change", tt.note)
		}
		if got := f.agent("a").Detail; got != tt.want {
			t.Errorf("detail %q, want %q", got, tt.want)
		}
		if got := f.agent("live").Detail; got != live.Detail {
			t.Errorf("a live agent's detail: %q", got)
		}
		if got := f.archived("").Agents[0].Detail; got != "done · ended" {
			t.Errorf("an archived agent's detail: %q", got)
		}
	}
	if !f.NoteTranscripts(nil) || f.agent("a").Detail != "paused · ended" {
		t.Errorf("with no notes: %q", f.agent("a").Detail)
	}
}

// An agent whose resume failed for want of its transcript says so once.
func TestTranscriptNoteAfterAFailedResume(t *testing.T) {
	f := newFixture(t)
	f.hosts = true
	f.restart()
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
	f.Apply(snapshot(), t0.Add(time.Minute))
	res, ok, err := f.BeginResume(AgentID("local", "a"), nextKey(), t0.Add(2*time.Minute))
	if err != nil || !ok {
		t.Fatalf("resume: %v, %v", ok, err)
	}
	f.ResumeFailed(res.Op.ID, Reason{Cause: "no_transcript", Text: WhyNoTranscript}, t0.Add(3*time.Minute))
	f.NoteTranscripts(map[string]TranscriptNote{"session-a": {Gone: true}})
	if got := f.agent("a").Detail; got != "couldn't resume: its conversation's transcript is gone" {
		t.Errorf("detail %q", got)
	}
}
