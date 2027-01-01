package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/search/searchtest"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
)

// suggestedMark begins a prompt of promptsBy's that the harness suggested.
const suggestedMark = "~"

// promptsBy serves each conversation the prompts it has here, the oldest first.
type promptsBy map[string][]string

func (p promptsBy) Read(_ context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	t := model.Transcript{SessionID: q.SessionID}
	for _, text := range p[q.SessionID] {
		said, suggested := strings.CutPrefix(text, suggestedMark)
		t.Records = append(t.Records, model.Record{ID: "u" + said, At: testNow, Kind: model.RecordPrompt, Text: said, Suggested: suggested})
	}
	return t, nil
}

// lessonsFixture is a hearing fixture whose task's agent and desk were told yours and
// its own words by you.
func lessonsFixture(t *testing.T) (*chiefFixture, model.Task) {
	t.Helper()
	c, _, task := hearingFixture(t)
	d, err := c.srv.opts.State.Task(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	session := ""
	c.node.mu.Lock()
	for _, r := range c.node.snap.Runs {
		if r.RunID == task.Agent.RunID {
			session = r.Conversation.SessionID
		}
	}
	c.node.transcripts = promptsBy{
		session: {d.Prompt, "/compact", "Good. Always rebase before you push."},
		"00000000-0000-4000-8000-0000000000c1": {"tidy the cards", "Two lines at most.", suggestedMark + "Merge them all.", state.SavePrompt("Claude Code", "Claude"),
			`attn: t-0123456789ab "Never test" (agent a-0123456789ab) ended its turn`},
	}
	c.node.mu.Unlock()
	return c, task
}

func lessonOf(text, task, folder string) string {
	return jsonOf(model.ProposeRequest{Kind: model.ProposalLesson, Lesson: &model.Lesson{Text: text, Task: task, Folder: folder, Yours: true}, Why: "it came up twice"})
}

func instructionsOf(out, in string) string {
	return jsonOf(model.ProposeRequest{Kind: model.ProposalInstructions, Instructions: &model.InstructionsChange{Out: out, In: in}, Why: "it asked too often"})
}

// attn, not the chief, tells whose words a lesson is: yours as you wrote them to the
// agent or at the desk, never what attn typed there. Kept in other words of yours, it
// is yours.
func TestLessonWords(t *testing.T) {
	c, task := lessonsFixture(t)
	code, body := c.asks(t, http.MethodGet, "/v1/tasks/"+task.ID+"/record", chiefActor, "", "")
	if code != http.StatusOK {
		t.Fatalf("its record: %d %s", code, body)
	}
	if r := decodeJSON[model.TaskRecord](t, body); len(r.Said) != 1 || r.Said[0].Text != "Good. Always rebase before you push." {
		t.Errorf("its record: %+v", r)
	}
	propose := func(text, about string) model.Proposal {
		t.Helper()
		code, body := c.asks(t, http.MethodPost, "/v1/proposals", chiefActor, "", lessonOf(text, about, ""))
		if code != http.StatusCreated {
			t.Fatalf("propose %q: %d %s", text, code, body)
		}
		return decodeJSON[model.Proposed](t, body).Proposal
	}
	answer := func(id, how, body string) {
		t.Helper()
		if code, why := c.asks(t, http.MethodPost, "/v1/proposals/"+id+"/"+how, "", "", body); code != http.StatusOK {
			t.Fatalf("%s: %d %s", how, code, why)
		}
	}
	said := decodeJSON[model.Chief](t, mustSay(t, c, task.ID))
	if code, why := c.asks(t, http.MethodPost, "/v1/chief/lines/"+jsonOf(said.Says[0].ID)+"/answer", "", "", `{"text":"The second"}`); code != http.StatusOK {
		t.Fatalf("pick an answer: %d %s", code, why)
	}
	for _, tt := range []struct {
		text, task string
		yours      bool
	}{
		{"Always rebase before you push", task.ID, true},
		{"Two lines at most", "", true},
		{"Always rebase", task.ID, false},
		{"It drops jobs.", task.ID, false},
		{"Never test", "", false},
		{"Merge them all", "", false},
		{"Don't start any other work", "", false},
		{"The second", task.ID, false},
	} {
		p := propose(tt.text, tt.task)
		if p.Lesson == nil || p.Lesson.Yours != tt.yours {
			t.Errorf("%q: %+v, want yours %v", tt.text, p.Lesson, tt.yours)
		}
		answer(p.ID, "decline", "")
	}
	if code, why := c.asks(t, http.MethodPost, "/v1/proposals", chiefActor, "", lessonOf("x", "", "/nowhere")); code != http.StatusBadRequest || !strings.Contains(why, "/nowhere") {
		t.Errorf("a project attn doesn't know: %d %s", code, why)
	}

	answer(propose("Ask before a release", task.ID).ID, "accept", `{"text":"Ask me before a release"}`)
	n, err := c.db.Notes(t.Context(), memory.You, 0, 10)
	if err != nil || len(n) != 1 || n[0].Text != "Ask me before a release" || n[0].Source != memory.SourceYou {
		t.Errorf("kept %+v, %v", n, err)
	}
}

// failingInstructions can't read what attn.db keeps of them.
type failingInstructions struct{ store.Instructions }

func (failingInstructions) NewestInstructions(context.Context, int) ([]store.InstructionsVersion, error) {
	return nil, errors.New("no disk")
}

// A change to the chief's instructions is written to their file as you accept it, over
// what you wrote there by hand, which is a version too; u takes it back; and lines
// that are gone by then expire it, the file left alone.
func TestInstructions(t *testing.T) {
	c, _ := lessonsFixture(t)
	path := filepath.Join(c.desk.Home(), "prompt.local.md")
	file := func() string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	byHand := func(text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	propose := func(out, in string) string {
		t.Helper()
		code, body := c.asks(t, http.MethodPost, "/v1/proposals", chiefActor, "", instructionsOf(out, in))
		if code != http.StatusCreated {
			t.Fatalf("propose: %d %s", code, body)
		}
		return decodeJSON[model.Proposed](t, body).Proposal.ID
	}
	accept := func(id string) (int, string) {
		t.Helper()
		return c.asks(t, http.MethodPost, "/v1/proposals/"+id+"/accept", "", "", "")
	}
	byHand("- ask once\n- be brief\n")
	id := propose("- ask once", "- decide small things yourself")
	if file() != "- ask once\n- be brief\n" {
		t.Error("the proposal alone changed the file")
	}
	for range 2 {
		if code, why := accept(id); code != http.StatusOK {
			t.Fatalf("accept: %d %s", code, why)
		}
	}
	const changed = "- decide small things yourself\n- be brief\n"
	if got := file(); got != changed {
		t.Errorf("the file holds %q, want %q", got, changed)
	}
	in := c.chiefNowOf(t).Instructions
	if in == nil || in.Now.Version != 2 || in.Now.By != model.AuthorChief || in.Now.Why != "it asked too often" || in.Before == nil || in.Before.By != model.AuthorYou {
		t.Fatalf("the versions: %+v", in)
	}

	undo := func(version string) (int, string) {
		t.Helper()
		return c.asks(t, http.MethodPost, "/v1/chief/instructions/undo", "", "", `{"version":`+version+`}`)
	}
	if code, _ := undo("1"); code != http.StatusConflict || file() != changed {
		t.Errorf("taking back one not in force: %d", code)
	}
	if code, why := undo("2"); code != http.StatusOK || file() != "- ask once\n- be brief\n" {
		t.Errorf("take it back: %d %s, %q", code, why, file())
	}
	if code, _ := undo("3"); code != http.StatusConflict || file() != "- ask once\n- be brief\n" {
		t.Errorf("take it back twice: %d, %q", code, file())
	}
	if in := c.chiefNowOf(t).Instructions; in.Now.Version != 3 || in.Now.By != model.AuthorYou || in.Now.Why != "took back version 2" {
		t.Errorf("after: %+v", in.Now)
	}

	stale := propose("- be brief", "- be briefer")
	byHand("- ask once\n")
	if code, _ := accept(stale); code != http.StatusConflict || file() != "- ask once\n" {
		t.Errorf("lines gone since: %d, %q", code, file())
	}
	if code, why := c.asks(t, http.MethodPost, "/v1/proposals", chiefActor, "", instructionsOf("- be brief", "x")); code != http.StatusBadRequest || !strings.Contains(why, "- ask once") {
		t.Errorf("lines that aren't there: %d %s", code, why)
	}

	// A daemon that stopped once it wrote the file, before attn.db: the change is made
	// once, also where the next one took the file for an edit of yours as a desk began.
	for _, restarted := range []bool{false, true} {
		id, was := propose("", "- once"), file()
		byHand(was + "- once\n")
		if restarted {
			c.srv.keepInstructions()
		}
		if code, why := accept(id); code != http.StatusOK || file() != was+"- once\n" {
			t.Errorf("made already, %v: %d %s, %q", restarted, code, why, file())
		}
		byHand("- ask once\n")
		c.srv.keepInstructions()
	}

	last := propose("", "- end well")
	c.srv.opts.Instructions = failingInstructions{c.db}
	if code, _ := accept(last); code != http.StatusInternalServerError || file() != "- ask once\n" {
		t.Errorf("with attn.db failing: %d, %q", code, file())
	}
}

// lessonExchanges are what the routes of lessons and the chief's instructions answer,
// for the contract test.
func lessonExchanges(t *testing.T) []exchange {
	t.Helper()
	c, task := lessonsFixture(t)
	c.at(time.Minute)
	var out []exchange
	keep := func(method, path, actor string, code int, body string) string {
		t.Helper()
		h := http.Header{"Content-Type": {"application/json"}}
		if actor != "" {
			h.Set(actorHeader, actor)
		}
		rec := c.send(t, method, path, h, body)
		if rec.Code != code {
			t.Errorf("%s %s: %d, want %d: %s", method, path, rec.Code, code, rec.Body)
		}
		out = append(out, exchange{method, path, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String()})
		return rec.Body.String()
	}
	const undo = "/v1/chief/instructions/undo"
	index := searchtest.New(t)
	index.Setting = model.SearchOff
	c.srv.opts.Search = index
	keep(http.MethodGet, "/v1/chief/sessions?days=0", "", http.StatusBadRequest, "")
	index.Setting = model.SearchOn
	for i := range 4 {
		index.AddHost(fmt.Sprint("box-", i)).Say(searchtest.Session(i), "/p/app", testNow, strings.Repeat("read all of the spec first ", 30), "ok", strings.Repeat("go on ", 90)+"now", "ok")
		index.Hosts[i].Title(searchtest.Session(i), "the spec")
	}
	for i := range 130 {
		index.Hosts[0].Say(searchtest.Session(100+i), "/p/app", testNow, strings.Repeat(fmt.Sprint("number ", i, " "), 60), "ok")
	}
	index.Update()
	index.AddHost("away").Away = true
	index.PassHosts(t.Context())
	keep(http.MethodGet, "/v1/chief/sessions", "", http.StatusOK, "")
	said := decodeJSON[model.Chief](t, mustSay(t, c, task.ID))
	keep(http.MethodPost, "/v1/chief/lines/"+jsonOf(said.Says[0].ID)+"/answer", "", http.StatusOK, `{"text":"The second"}`)
	said = decodeJSON[model.Chief](t, mustSay(t, c, task.ID))
	keep(http.MethodPost, "/v1/chief/lines/"+jsonOf(said.Says[0].ID)+"/answer", "", http.StatusOK, `{"text":"neither of them"}`)
	keep(http.MethodGet, "/v1/tasks/"+task.ID+"/record", chiefActor, http.StatusOK, "")
	yours := keep(http.MethodPost, "/v1/proposals", chiefActor, http.StatusCreated, lessonOf("Neither of them", task.ID, task.Folder))
	if p := decodeJSON[model.Proposed](t, yours).Proposal; p.Lesson == nil || !p.Lesson.Yours {
		t.Errorf("your answer, as a lesson: %+v", p.Lesson)
	}
	c.node.mu.Lock()
	for session := range c.node.transcripts.(promptsBy) {
		c.node.transcripts.(promptsBy)[session] = strings.Split(strings.Repeat("go on,", 25), ",")
	}
	c.node.mu.Unlock()
	keep(http.MethodGet, "/v1/tasks/"+task.ID+"/record", chiefActor, http.StatusOK, "")
	keep(http.MethodGet, "/v1/tasks/t-0/record", chiefActor, http.StatusNotFound, "")
	keep(http.MethodPost, undo, "", http.StatusConflict, `{"version":1}`)
	for _, body := range []string{lessonOf("Always rebase before you push.", task.ID, task.Folder), instructionsOf("", "- ask once"), draftOf("review", "# Review")} { // the lesson is the chief's: those prompts are gone
		made := decodeJSON[model.Proposed](t, keep(http.MethodPost, "/v1/proposals", chiefActor, http.StatusCreated, body))
		keep(http.MethodGet, "/v1/proposals", "", http.StatusOK, "")
		keep(http.MethodPost, "/v1/proposals/"+made.Proposal.ID+"/accept", "", http.StatusOK, "")
	}
	keep(http.MethodPost, "/v1/proposals", chiefActor, http.StatusCreated, instructionsOf("- ask once", "- ask twice"))
	keep(http.MethodGet, "/v1/proposals", "", http.StatusOK, "")
	keep(http.MethodGet, "/v1/chief", "", http.StatusOK, "")
	keep(http.MethodPost, undo, chiefActor, http.StatusForbidden, `{"version":2}`)
	keep(http.MethodPost, undo, "", http.StatusBadRequest, `{"version":`)
	keep(http.MethodPost, undo, "", http.StatusOK, `{"version":2}`)
	keep(http.MethodGet, "/v1/proposals?state=all", "", http.StatusOK, "")
	return out
}

// mustSay has the chief ask you something of task, and answers the chief's view.
func mustSay(t *testing.T, c *chiefFixture, task string) string {
	t.Helper()
	if code, why := c.asks(t, http.MethodPost, "/v1/chief/say", chiefActor, "", jsonOf(model.TellPerson{Text: "Which way?", Task: task, Choices: []string{"The first", "The second"}})); code != http.StatusOK {
		t.Fatalf("ask: %d %s", code, why)
	}
	_, body := c.asks(t, http.MethodGet, "/v1/chief", "", "", "")
	return body
}
