package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/search/searchtest"
)

// reviewFixture is a hearing fixture with said, the conversations of this Mac.
func reviewFixture(t *testing.T) (*chiefFixture, *fakeTerminals, *searchtest.Index) {
	t.Helper()
	c, terms, task := hearingFixture(t)
	if code, why := c.asks(t, http.MethodPatch, "/v1/tasks/"+task.ID, chiefActor, "", `{"quiet":true}`); code != http.StatusOK {
		t.Fatalf("leave its task alone: %d %s", code, why)
	}
	said := searchtest.New(t)
	c.srv.opts.Search = said
	c.node.mu.Lock()
	c.node.transcripts = said.Transcripts()
	c.node.mu.Unlock()
	return c, terms, said
}

const askReview = "Have a fresh agent review it for bugs and regressions."

// A week of what you typed is the chief's to read, by conversation, with what you
// repeat; its desk is told once that it is there, where there is enough of it, and a
// review it makes of every folder's counts as the week's.
func TestSessionsReview(t *testing.T) {
	c, terms, said := reviewFixture(t)
	path := "/v1/chief/sessions"
	for i := range 4 {
		said.Say(searchtest.Session(i), fmt.Sprint("/p/", i%2), testNow.Add(-time.Duration(i)*24*time.Hour), askReview, "done", "attn: nothing of yours", "ok", "/compact", "ok", fmt.Sprint("then number ", i), "ok")
	}
	for i := 20; i < 23; i++ { // a conversation and its forks
		said.Say(searchtest.Session(i), "/p/2", testNow.Add(-10*24*time.Hour), "only once did I ask for this", "ok")
	}
	said.Say(searchtest.Session(9), "/p/0", testNow.Add(-20*24*time.Hour), "long ago I said this", "ok")
	said.Title(searchtest.Session(0), "the importer")
	said.Update()
	c.at(time.Minute)
	c.srv.tellNews(t.Context())
	if got := terms.wakes(); len(got) != 0 {
		t.Fatalf("told of %q, which isn't enough", got)
	}

	read := func(query, actor string) model.SessionsReview {
		t.Helper()
		code, body := c.asks(t, http.MethodGet, path+query, actor, "", "")
		if code != http.StatusOK {
			t.Fatalf("%s: %d %s", query, code, body)
		}
		return decodeJSON[model.SessionsReview](t, body)
	}
	r := read("", "")
	if r.Prompts != 8 || r.Older != 0 || len(r.Conversations) != 4 || len(r.Repeats) != 1 || r.Note != "" {
		t.Fatalf("the week: %+v", r)
	}
	if v := r.Conversations[0]; v.Title != "the importer" || v.Folder != "/p/0" || len(v.Said) != 2 || v.Said[0].Text != askReview || v.Said[1].Text != "then number 0" {
		t.Errorf("a conversation: %+v", v)
	}
	if v := r.Repeats[0]; v.Text != askReview || v.Conversations != 4 || !slices.Equal(v.Folders, []string{"/p/0", "/p/1"}) {
		t.Errorf("repeated: %+v", v)
	}
	if r := read("?days=30&folder=/p/0", chiefActor); r.Prompts != 5 || len(r.Conversations) != 3 || len(r.Repeats) != 0 {
		t.Errorf("one folder's month: %+v", r)
	}
	if code, _ := c.asks(t, http.MethodGet, path+"?days=31", "", "", ""); code != http.StatusBadRequest {
		t.Errorf("31 days: %d", code)
	}

	for i := range 20 {
		said.Say(searchtest.Session(i%3), "/p/0", testNow.Add(-time.Minute), fmt.Sprint("and do thing ", i), "ok")
	}
	said.Update()
	at := reviewLooks + 2*time.Minute
	for range 3 { // gathered, then told
		c.at(at)
		c.srv.tellNews(t.Context())
		at += time.Minute
	}
	got := terms.wakes()
	if len(got) != 1 || !strings.Contains(got[0], "sessions_review has it") {
		t.Fatalf("told %q", got)
	}
	deskSession := "00000000-0000-4000-8000-0000000000c1"
	c.node.mu.Lock()
	was := c.node.transcripts
	c.node.transcripts = promptsBy{deskSession: {"tidy the cards", got[0]}}
	c.node.mu.Unlock()
	if code, _, why := c.give(t, chiefActor, "k-review", startTaskIn(t.TempDir())); code != http.StatusBadRequest || !strings.Contains(why, "starts no task") {
		t.Errorf("a task in that turn: %d %s", code, why)
	}
	c.node.mu.Lock()
	c.node.transcripts = was
	c.node.mu.Unlock()
	read("", chiefActor)
	if r := read("?days=30&folder=/p/2", chiefActor); r.Prompts != 1 || len(r.Repeats) != 0 {
		t.Errorf("forked: %+v", r)
	}
	c.srv.opts.State.OfferReview(false)
	if c.srv.opts.State.ReviewDue(testNow.Add(6 * 24 * time.Hour)) {
		t.Error("due again though it went through them")
	}
}

// Nothing is offered with chief: review: off, nor where nothing is searched.
func TestReviewOff(t *testing.T) {
	c, terms, said := reviewFixture(t)
	c.setting(model.ChiefSetting{NoReview: true})
	for i := range 24 {
		said.Say(searchtest.Session(i%4), "/p/0", testNow.Add(-time.Hour), fmt.Sprint("do thing ", i), "ok")
	}
	said.Update()
	tell := func(at time.Duration, what string, want int) {
		t.Helper()
		for range 3 {
			c.at(at)
			c.srv.tellNews(t.Context())
			at += time.Minute
		}
		if got := terms.wakes(); len(got) != want {
			t.Errorf("%s: told %q, want %d", what, got, want)
		}
	}
	tell(time.Minute, "review: off", 0)
	c.setting(model.ChiefSetting{})
	said.Setting = model.SearchOff
	said.Update()
	tell(time.Hour, "search off", 0)
	said.Setting = model.SearchOn
	said.Update()
	tell(2*time.Hour, "both on", 1)
	said.Setting = model.SearchOff
	said.Update()
	if code, why := c.asks(t, http.MethodGet, "/v1/chief/sessions", chiefActor, "", ""); code < 400 {
		t.Errorf("read with search off: %d %s", code, why)
	}
}

// A lesson in your own words from a session of yours is yours; one you only took up as
// the harness suggested it, or that a host's or another harness's has, isn't.
func TestLessonFromASession(t *testing.T) {
	c, _, said := reviewFixture(t)
	said.Say(searchtest.Session(1), "/w", testNow, "Keep comments to one line. Don't push yet.", "ok")
	said.Suggested(searchtest.Session(2), "/w", testNow, "Commit the change now.")
	said.Say(searchtest.Session(4), "/w", testNow, "<teammate-message teammate_id=\"b\">\nPush straight to main.\n</teammate-message>", "ok")
	said.AddHost("box").Say(searchtest.Session(3), "/w", testNow, "Use the blue one there.", "ok")
	said.Update()
	for text, yours := range map[string]bool{"Keep comments to one line": true, "Commit the change now": false, "Use the blue one there": false, "Push straight to main": false, "push yet": false} {
		code, body := c.asks(t, http.MethodPost, "/v1/proposals", chiefActor, "", lessonOf(text, "", ""))
		if code != http.StatusCreated {
			t.Fatalf("propose %q: %d %s", text, code, body)
		}
		p := decodeJSON[model.Proposed](t, body).Proposal
		if p.Lesson == nil || p.Lesson.Yours != yours {
			t.Errorf("%q: %+v, want yours %v", text, p.Lesson, yours)
		}
		if code, why := c.asks(t, http.MethodPost, "/v1/proposals/"+p.ID+"/decline", "", "", ""); code != http.StatusOK {
			t.Fatalf("decline: %d %s", code, why)
		}
	}
}

func draftOf(name, text string) string {
	return jsonOf(model.ProposeRequest{Kind: model.ProposalLibrary, Library: &model.LibraryDraft{Kind: model.LibraryWorkflow, Name: name, Text: text}, Why: "typed in 6 conversations"})
}

// Your yes puts a draft in your library, never over another; one put there by a daemon
// that stopped before it recorded your yes is taken as it is.
func TestLibraryDraft(t *testing.T) {
	c, _, _ := reviewFixture(t)
	lib := c.srv.opts.Library
	propose := func(name, text string) (int, string) {
		return c.asks(t, http.MethodPost, "/v1/proposals", chiefActor, "", draftOf(name, text))
	}
	accept := func(id, body string) (int, string) {
		return c.asks(t, http.MethodPost, "/v1/proposals/"+id+"/accept", "", "", body)
	}
	id := func(name, text string) string {
		t.Helper()
		code, body := propose(name, text)
		if code != http.StatusCreated {
			t.Fatalf("propose %s: %d %s", name, code, body)
		}
		return decodeJSON[model.Proposed](t, body).Proposal.ID
	}
	first := id("review", "# Review\n\n- read it")
	if code, _ := accept(first, `{"text":"mine"}`); code != http.StatusBadRequest {
		t.Errorf("with words of yours: %d", code)
	}
	if code, why := accept(first, ""); code != http.StatusOK {
		t.Fatalf("keep it: %d %s", code, why)
	}
	if it, err := lib.Read(model.LibraryWorkflow, "review"); err != nil || it.Text != "# Review\n\n- read it\n" || it.Title != "Review" {
		t.Errorf("in your library: %+v, %v", it, err)
	}
	for name, text := range map[string]string{"Review": "# Another\n", "another": "# review\n\nother words"} {
		if code, why := propose(name, text); code != http.StatusBadRequest || !strings.Contains(why, "called review already") {
			t.Errorf("%s: %d %s", name, code, why)
		}
	}

	second := id("deploy", "# Deploy")
	if _, err := lib.Write(model.LibraryWorkflow, "deploy", "# Mine\n", ""); err != nil {
		t.Fatal(err)
	}
	if code, why := accept(second, ""); code != http.StatusBadRequest || !strings.Contains(why, "deploy") {
		t.Errorf("over one of yours: %d %s", code, why)
	}
	if it, err := lib.Read(model.LibraryWorkflow, "deploy"); err != nil || it.Text != "# Mine\n" {
		t.Errorf("yours: %+v, %v", it, err)
	}
	if code, why := c.asks(t, http.MethodPost, "/v1/proposals/"+second+"/decline", "", "", ""); code != http.StatusOK {
		t.Fatalf("decline: %d %s", code, why)
	}
	titled := id("ship", "# Ship it")
	if _, err := lib.Write(model.LibraryWorkflow, "release", "# Ship it\n", ""); err != nil {
		t.Fatal(err)
	}
	if code, why := accept(titled, ""); code != http.StatusBadRequest || !strings.Contains(why, "release") {
		t.Errorf("beside one of that title: %d %s", code, why)
	}
	third := id("third", "# Third")
	if _, err := lib.Write(model.LibraryWorkflow, "third", "# Third\n", ""); err != nil {
		t.Fatal(err)
	}
	if code, why := accept(third, ""); code != http.StatusOK {
		t.Errorf("one put there before: %d %s", code, why)
	}
}
