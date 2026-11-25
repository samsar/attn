package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// memoryFixture is a chief fixture with memory's errands on and the desk
// running, in a project an agent works in.
func memoryFixture(t *testing.T) *chiefFixture {
	t.Helper()
	c := newChiefFixture(t, testRun("pid:71:71", model.ActivityRunning, ""))
	c.setting(model.ChiefSetting{Errands: model.ErrandKinds{Memory: true}})
	if code, _, why := c.ask(t, "k-mem-desk", `{"new":true}`); code != http.StatusCreated {
		t.Fatalf("POST /v1/chief: %d %s", code, why)
	}
	return c
}

// note is POST /v1/memory/notes with body, as actor where given.
func (c *chiefFixture) note(t *testing.T, actor, body string) (int, model.NoteAnswer, string) {
	t.Helper()
	h := http.Header{"Content-Type": {"application/json"}}
	if actor != "" {
		h.Set(actorHeader, actor)
	}
	rec := c.send(t, http.MethodPost, "/v1/memory/notes", h, body)
	if rec.Code >= 300 {
		return rec.Code, model.NoteAnswer{}, decode[model.Problem](t, rec, "application/problem+json").Detail
	}
	return rec.Code, decode[model.NoteAnswer](t, rec, "application/json"), ""
}

// forgetIt is POST /v1/memory/forget with body, as actor where given.
func (c *chiefFixture) forgetIt(t *testing.T, actor, body string) (int, string) {
	t.Helper()
	h := http.Header{"Content-Type": {"application/json"}}
	if actor != "" {
		h.Set(actorHeader, actor)
	}
	rec := c.send(t, http.MethodPost, "/v1/memory/forget", h, body)
	return rec.Code, rec.Body.String()
}

func jsonOf(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// A note is kept as yours, or as the chief's from its attn mcp, cleaned and
// scrubbed; a repeat is answered as kept; a project must be one an agent
// attn knows works in; past the chief's 3 a turn it is refused in words.
func TestMemoryNotes(t *testing.T) {
	c := memoryFixture(t)
	code, a, why := c.note(t, "", `{"text":"the user prefers squash merges \u001b[31m  "}`)
	if code != http.StatusCreated || a.Note.Scope != "you" || a.Note.Pos != 0 || a.Note.Source != "you" || a.Note.Text != "the user prefers squash merges" {
		t.Errorf("a note of yours: %d %+v %s", code, a, why)
	}
	if code, a, _ := c.note(t, "", `{"text":"the user prefers squash merges"}`); code != http.StatusOK || !a.Repeat || a.Note.Pos != 0 {
		t.Errorf("a repeat: %d %+v", code, a)
	}
	secret := "ghp_" + strings.Repeat("a", 36)
	if code, a, _ := c.note(t, chiefActor, jsonOf(model.NoteRequest{Text: "the token is " + secret})); code != http.StatusCreated ||
		a.Note.Source != "chief" || strings.Contains(a.Note.Text, secret) {
		t.Errorf("the chief's note: %d %+v", code, a)
	}
	if code, _, why := c.note(t, chiefActor, `{"scope":"project:/nowhere","text":"x"}`); code != http.StatusBadRequest || !strings.Contains(why, "no project") {
		t.Errorf("a project no agent works in: %d %s", code, why)
	}
	project := jsonOf(model.NoteRequest{Scope: "project:" + testRun("pid:71:71", "", "").Cwd, Text: "its tests need docker"})
	if code, a, why := c.note(t, chiefActor, project); code != http.StatusCreated || a.Note.Scope == "you" {
		t.Errorf("a project's note: %d %+v %s", code, a, why)
	}
	if code, _, why := c.note(t, "", `{"text":"  "}`); code != http.StatusBadRequest || !strings.Contains(why, "needs words") {
		t.Errorf("no words: %d %s", code, why)
	}
}

// The chief's notes count from its turn's start: 3 a turn, yours never
// against it.
func TestMemoryNotesATurn(t *testing.T) {
	c := memoryFixture(t)
	c.deskRunning()
	for i := range 3 {
		if code, _, why := c.note(t, chiefActor, jsonOf(model.NoteRequest{Text: fmt.Sprintf("decision %d", i)})); code != http.StatusCreated {
			t.Fatalf("note %d of the turn: %d %s", i, code, why)
		}
	}
	if code, _, why := c.note(t, chiefActor, `{"text":"one too many"}`); code != http.StatusConflict || !strings.Contains(why, "this turn") {
		t.Errorf("a fourth note this turn: %d %s", code, why)
	}
	if code, _, _ := c.note(t, "", `{"text":"yours aren't counted against the chief's turn"}`); code != http.StatusCreated {
		t.Errorf("your note past the chief's cap: %d", code)
	}
}

// deskRunning has the desk run a turn.
func (c *chiefFixture) deskRunning() {
	c.node.mu.Lock()
	for i, r := range c.node.snap.Runs {
		if r.Cwd == c.desk.Home() {
			c.node.snap.Runs[i].Activity, c.node.snap.Runs[i].Because = model.ActivityRunning, ""
		}
	}
	c.node.mu.Unlock()
	c.srv.Sync()
}

// promptedAt is a desk's transcript whose newest prompt came at at.
type promptedAt struct{ at time.Time }

func (p promptedAt) Read(_ context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	return model.Transcript{SessionID: q.SessionID, Records: []model.Record{{ID: "u1", At: p.at, Kind: model.RecordPrompt, Text: "tidy the cards"}}}, nil
}

// The desk's turn, which its caps count from, begins at its prompt, which a
// dialog mid-turn doesn't move, or when it began running where that is
// earlier.
func TestDeskTurnFromItsPrompt(t *testing.T) {
	c := memoryFixture(t)
	c.deskRunning()
	desk, ok := c.srv.opts.State.RunningDesk()
	if !ok || desk.Agent.Activity != model.ActivityRunning {
		t.Fatalf("the desk %+v, %v", desk.Agent, ok)
	}
	since := desk.Agent.Since
	for _, tt := range []struct {
		name         string
		prompt, want time.Time
	}{
		{"a dialog since its prompt", since.Add(-time.Hour), since.Add(-time.Hour)},
		{"a prompt queued since it began", since.Add(time.Minute), since},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c.node.mu.Lock()
			c.node.transcripts = promptedAt{tt.prompt}
			c.node.mu.Unlock()
			ref, turn := c.srv.deskRef(t.Context())
			if !turn.Equal(tt.want) || !strings.HasSuffix(ref, "#u1") {
				t.Errorf("deskRef = %q, %v; want its prompt's ref, from %v", ref, turn, tt.want)
			}
		})
	}
}

// Recall quotes every word, so search syntax is a word; zoom reads a
// summary's halves; wake renders the view.
func TestMemoryReads(t *testing.T) {
	c := memoryFixture(t)
	for _, text := range []string{"deploy on fridays is fine", "never deploy without the canary", "lunch at noon", "the canary is in us-east"} {
		if code, _, why := c.note(t, "", jsonOf(model.NoteRequest{Text: text})); code != http.StatusCreated {
			t.Fatalf("%q: %d %s", text, code, why)
		}
	}
	notes := decode[model.MemoryNotes](t, c.do(t, http.MethodGet, "/v1/memory/notes?q=canar+deplo", nil), "application/json")
	if len(notes.Notes) != 1 || notes.Notes[0].Pos != 1 {
		t.Errorf("recall: %+v", notes)
	}
	for _, q := range []string{`"canary`, "NEAR(deploy canary)", "text:canary", "-canary", "^deploy", "*"} {
		rec := c.do(t, http.MethodGet, "/v1/memory/notes?q="+strings.ReplaceAll(q, " ", "+"), nil)
		if rec.Code != http.StatusOK {
			t.Errorf("recall %q: %d %s", q, rec.Code, rec.Body)
		}
	}
	all := decode[model.MemoryNotes](t, c.do(t, http.MethodGet, "/v1/memory/notes?limit=3", nil), "application/json")
	if len(all.Notes) != 3 || all.Notes[0].Pos != 3 || all.Before == "" {
		t.Fatalf("the newest page: %+v", all)
	}
	more := decode[model.MemoryNotes](t, c.do(t, http.MethodGet, "/v1/memory/notes?limit=3&before="+all.Before, nil), "application/json")
	if len(more.Notes) != 1 || more.Notes[0].Pos != 0 || more.Before != "" {
		t.Errorf("the rest: %+v", more)
	}
	zoom := decode[model.MemoryZoom](t, c.do(t, http.MethodGet, "/v1/memory/zoom?scope=you&level=2&idx=0", nil), "application/json")
	if len(zoom.Children) != 2 || zoom.Children[0].Kind != "pending" || zoom.Children[0].Level != 1 {
		t.Errorf("zoom on 2:0: %+v", zoom)
	}
	if rec := c.do(t, http.MethodGet, "/v1/memory/zoom?scope=you&level=3&idx=0", nil); rec.Code != http.StatusNotFound {
		t.Errorf("zoom past the log: %d", rec.Code)
	}
	wake := decode[model.MemoryWake](t, c.do(t, http.MethodGet, "/v1/memory/wake?lines=1", nil), "application/json")
	if len(wake.Lines) != 1 || wake.Lines[0].Kind != "pending" || !strings.HasPrefix(wake.Lines[0].Line, "you notes 0–3") {
		t.Errorf("a view of a line, the summaries not merged: %+v", wake.Lines)
	}
	wake = decode[model.MemoryWake](t, c.do(t, http.MethodGet, "/v1/memory/wake?lines=4", nil), "application/json")
	if len(wake.Lines) != 4 || wake.Lines[3].Kind != "note" || !strings.HasPrefix(wake.Lines[3].Line, "you #3 · ") {
		t.Errorf("a view of 4 lines: %+v", wake.Lines)
	}
}

// A forget of a note the running desk's prompt holds writes the prompt
// again without it at once, and the desk reloads at its next safe point;
// the chief forgets one note at a time.
func TestForgetReachesTheDesk(t *testing.T) {
	c := newChiefFixture(t)
	c.setting(model.ChiefSetting{Errands: model.ErrandKinds{Memory: true}})
	for _, text := range []string{"zebracorn is the codename", "ship on tuesday"} {
		if code, _, why := c.note(t, "", jsonOf(model.NoteRequest{Text: text})); code != http.StatusCreated {
			t.Fatalf("%d %s", code, why)
		}
	}
	if code, _, why := c.ask(t, "k-forget-desk", `{"new":true}`); code != http.StatusCreated {
		t.Fatalf("POST /v1/chief: %d %s", code, why)
	}
	prompt := filepath.Join(c.desk.Config(), "system-prompt.md")
	if b, err := os.ReadFile(prompt); err != nil || !strings.Contains(string(b), "zebracorn") || !strings.Contains(string(b), "# Your memory") {
		t.Fatalf("the desk's prompt before: %v\n%s", err, b)
	}
	if code, body := c.forgetIt(t, chiefActor, `{"scope":"you"}`); code != http.StatusForbidden {
		t.Errorf("the chief forgetting a scope: %d %s", code, body)
	}
	if code, body := c.forgetIt(t, chiefActor, `{"scope":"you","pos":0}`); code != http.StatusOK || !strings.Contains(body, `"notes":1`) {
		t.Fatalf("forget: %d %s", code, body)
	}
	if code, body := c.forgetIt(t, "", `{"scope":"you","pos":0}`); code != http.StatusOK || !strings.Contains(body, `"notes":0`) {
		t.Errorf("forget again: %d %s", code, body)
	}
	if code, _ := c.forgetIt(t, "", `{"scope":"you","pos":9}`); code != http.StatusNotFound {
		t.Errorf("forget past the log: %d", code)
	}
	b, err := os.ReadFile(prompt)
	if err != nil || strings.Contains(string(b), "zebracorn") || !strings.Contains(string(b), "ship on tuesday") {
		t.Errorf("the desk's prompt after: %v\n%s", err, b)
	}
	if causes := c.srv.deskCauses(); !slices.Contains(causes, model.ReloadMemory) {
		t.Errorf("causes %v, want a memory reload", causes)
	}
	// The note forgotten before isn't counted again.
	if code, body := c.forgetIt(t, "", `{"all":true}`); code != http.StatusOK || !strings.Contains(body, `"notes":1`) {
		t.Errorf("forget all: %d %s", code, body)
	}
}

// With no desk running, a forget writes the last desk's prompt file again
// without the note, and a project forgotten whole leaves it unnamed there;
// no desk is asked to reload.
func TestForgetWithNoDeskRunning(t *testing.T) {
	agent := testRun("pid:71:71", model.ActivityRunning, "")
	c := newChiefFixture(t, agent)
	c.setting(model.ChiefSetting{Errands: model.ErrandKinds{Memory: true}})
	project := "project:" + agent.Cwd
	for _, n := range []model.NoteRequest{{Text: "zebracorn is the codename"}, {Scope: project, Text: "its tests need docker"}} {
		if code, _, why := c.note(t, "", jsonOf(n)); code != http.StatusCreated {
			t.Fatalf("%d %s", code, why)
		}
	}
	if code, _, why := c.ask(t, "k-ended-desk", `{"new":true}`); code != http.StatusCreated {
		t.Fatalf("POST /v1/chief: %d %s", code, why)
	}
	prompt := filepath.Join(c.desk.Config(), "system-prompt.md")
	if b, err := os.ReadFile(prompt); err != nil || !strings.Contains(string(b), "zebracorn") || !strings.Contains(string(b), agent.Cwd+" (1)") {
		t.Fatalf("the desk's prompt before: %v\n%s", err, b)
	}
	c.endDesk(t)
	if _, running := c.srv.opts.State.RunningDesk(); running {
		t.Fatal("the desk still runs")
	}
	if ch := c.chiefNowOf(t); ch.Lifecycle != nil || ch.Memory == nil || ch.Memory.Notes != 2 {
		t.Errorf("the chief with no desk running: lifecycle %+v, memory %+v; want memory's 2 notes alone", ch.Lifecycle, ch.Memory)
	}
	if code, body := c.forgetIt(t, "", `{"scope":"you","pos":0}`); code != http.StatusOK || !strings.Contains(body, `"notes":1`) {
		t.Fatalf("forget: %d %s", code, body)
	}
	if ch := c.chiefNowOf(t); ch.Memory == nil || ch.Memory.Notes != 1 {
		t.Errorf("memory with no desk running after a forget: %+v", ch.Memory)
	}
	if b, err := os.ReadFile(prompt); err != nil || strings.Contains(string(b), "zebracorn") || !strings.Contains(string(b), "# Your memory") {
		t.Errorf("the prompt after a forget with no desk running: %v\n%s", err, b)
	}
	if code, body := c.forgetIt(t, "", jsonOf(map[string]string{"scope": project})); code != http.StatusOK || !strings.Contains(body, `"notes":1`) {
		t.Fatalf("forget the project: %d %s", code, body)
	}
	if b, err := os.ReadFile(prompt); err != nil || strings.Contains(string(b), agent.Cwd) {
		t.Errorf("the prompt after the project's forget: %v\n%s", err, b)
	}
	if causes := c.srv.deskCauses(); slices.Contains(causes, model.ReloadMemory) {
		t.Errorf("causes %v with no desk running", causes)
	}
}

// With config.yaml naming a harness that can't host the desk, a forget
// still takes the note's words from the last desk's prompt: written again
// with the recipe of the harness that wrote it, or, where that one can't
// write it either, with memory taken out of it.
func TestForgetWhereTheDeskCantBeHosted(t *testing.T) {
	c := newChiefFixture(t)
	c.setting(model.ChiefSetting{Errands: model.ErrandKinds{Memory: true}})
	for _, text := range []string{"zebracorn is the codename", "quokkafish is the other", "ship on tuesday"} {
		if code, _, why := c.note(t, "", jsonOf(model.NoteRequest{Text: text})); code != http.StatusCreated {
			t.Fatalf("%d %s", code, why)
		}
	}
	if code, _, why := c.ask(t, "k-unhosted-desk", `{"new":true}`); code != http.StatusCreated {
		t.Fatalf("POST /v1/chief: %d %s", code, why)
	}
	prompt := filepath.Join(c.desk.Config(), "system-prompt.md")
	c.endDesk(t)
	c.setting(model.ChiefSetting{Harness: "pi", Errands: model.ErrandKinds{Memory: true}})
	if why := c.desk.CantStart(); why == "" {
		t.Fatal("the desk can start on pi")
	}
	if code, body := c.forgetIt(t, "", `{"scope":"you","pos":0}`); code != http.StatusOK || !strings.Contains(body, `"notes":1`) {
		t.Fatalf("forget: %d %s", code, body)
	}
	if b, err := os.ReadFile(prompt); err != nil || strings.Contains(string(b), "zebracorn") || !strings.Contains(string(b), "quokkafish") {
		t.Errorf("the prompt after a forget with pi named: %v\n%s", err, b)
	}
	c.harness.mu.Lock()
	c.harness.tooOld = "the chief needs Claude Code 2.1.304 or later"
	c.harness.mu.Unlock()
	if code, body := c.forgetIt(t, "", `{"scope":"you","pos":1}`); code != http.StatusOK || !strings.Contains(body, `"notes":1`) {
		t.Fatalf("forget: %d %s", code, body)
	}
	b, err := os.ReadFile(prompt)
	if err != nil || strings.Contains(string(b), "quokkafish") || strings.Contains(string(b), "What follows are notes and summaries") ||
		!strings.Contains(string(b), "# You are the chief of staff") {
		t.Errorf("the prompt after a forget its harness can't write: %v\n%s", err, b)
	}
}

// Notes past a page read on through before at the default limit, a
// recall's too, the last page saying none are left.
func TestMemoryNotesPageOn(t *testing.T) {
	c := memoryFixture(t)
	many := make([]store.NewNote, 120)
	for i := range many {
		many[i] = store.NewNote{Scope: memory.You, At: testNow, Text: fmt.Sprintf("filler note %d", i), Source: memory.SourceYou}
	}
	if _, _, err := c.db.AddNotes(t.Context(), many, nil); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"", "&q=filler"} {
		var pos []int
		before := ""
		for range 4 {
			got := decode[model.MemoryNotes](t, c.do(t, http.MethodGet, "/v1/memory/notes?before="+before+q, nil), "application/json")
			for _, n := range got.Notes {
				pos = append(pos, n.Pos)
			}
			if before = got.Before; before == "" {
				break
			}
			if len(got.Notes) != 50 {
				t.Errorf("q %q: a page of %d before more", q, len(got.Notes))
			}
		}
		if len(pos) != 120 || pos[0] != 119 || pos[119] != 0 || before != "" {
			t.Errorf("q %q: read %d notes, %v…, before %q at the end", q, len(pos), pos[:min(len(pos), 3)], before)
		}
	}
}

// memoryExchanges drives memory's routes, and a chief whose lifecycle
// shows a shift change due and under way, its last handoff failed and
// memory merged, for the spec's check.
func memoryExchanges(t *testing.T) []exchange {
	t.Helper()
	c := memoryFixture(t)
	var out []exchange
	keep := func(method, path string, code int, header http.Header, body string) {
		var rec = c.send(t, method, path, header, body)
		if code != 0 && rec.Code != code {
			t.Errorf("%s %s: %d, want %d: %s", method, path, rec.Code, code, rec.Body)
		}
		out = append(out, exchange{method, path, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String()})
	}
	js := http.Header{"Content-Type": {"application/json"}}
	chiefJS := http.Header{"Content-Type": {"application/json"}, actorHeader: {chiefActor}}
	for _, text := range []string{"a decision", "a preference", "a promise", "a fact"} {
		keep(http.MethodPost, "/v1/memory/notes", http.StatusCreated, js, jsonOf(model.NoteRequest{Text: text}))
	}
	keep(http.MethodPost, "/v1/memory/notes", http.StatusOK, js, `{"text":"a fact"}`)
	keep(http.MethodPost, "/v1/memory/notes", http.StatusBadRequest, js, `{"scope":"project:/nowhere","text":"x"}`)
	nodes, err := c.db.DueNodes(t.Context(), 32)
	if err != nil || len(nodes) == 0 {
		t.Fatalf("due: %v %v", nodes, err)
	}
	if _, err := c.db.Merge(t.Context(), []store.Merge{{Scope: nodes[0].Scope, Node: nodes[0].Node, Gen: nodes[0].Gen, Text: "decided and preferred",
		Model: "claude-haiku-4-5", At: testNow}}, nil); err != nil {
		t.Fatal(err)
	}
	keep(http.MethodGet, "/v1/memory", http.StatusOK, nil, "")
	keep(http.MethodGet, "/v1/memory/wake?lines=3", http.StatusOK, nil, "")
	keep(http.MethodGet, "/v1/memory/wake?lines=0", http.StatusBadRequest, nil, "")
	keep(http.MethodGet, "/v1/memory/notes?q=decis", http.StatusOK, nil, "")
	keep(http.MethodGet, "/v1/memory/notes?limit=2", http.StatusOK, nil, "")
	keep(http.MethodGet, "/v1/memory/notes?scope=nobody", http.StatusBadRequest, nil, "")
	keep(http.MethodGet, "/v1/memory/zoom?scope=you&level=1&idx=0", http.StatusOK, nil, "")
	keep(http.MethodGet, "/v1/memory/zoom?scope=you&level=4&idx=0", http.StatusNotFound, nil, "")
	keep(http.MethodPost, "/v1/memory/forget", http.StatusOK, js, `{"scope":"you","pos":3}`)
	keep(http.MethodGet, "/v1/memory/notes", http.StatusOK, nil, "")
	keep(http.MethodPost, "/v1/memory/forget", http.StatusForbidden, chiefJS, `{"all":true}`)
	keep(http.MethodPost, "/v1/memory/forget", http.StatusBadRequest, js, `{"all":true,"scope":"you"}`)
	keep(http.MethodPost, "/v1/memory/forget", http.StatusNotFound, js, `{"scope":"you","pos":40}`)

	// The compactor waits for its 10 minutes; past the day's 200 a note is
	// refused; with memory's errands off, memory says so.
	c.runErrands(t)
	waitFor(t, func() bool { return c.srv.errands.MemoryWaits() != "" })
	keep(http.MethodGet, "/v1/memory", http.StatusOK, nil, "")
	many := make([]store.NewNote, 200)
	for i := range many {
		many[i] = store.NewNote{Scope: memory.You, At: testNow, Text: fmt.Sprintf("note %d", i), Source: memory.SourceYou}
	}
	if _, _, err := c.db.AddNotes(t.Context(), many, nil); err != nil {
		t.Fatal(err)
	}
	keep(http.MethodPost, "/v1/memory/notes", http.StatusConflict, js, `{"text":"one past the day's"}`)
	c.setting(model.ChiefSetting{Errands: model.ErrandKinds{Cards: true}})
	keep(http.MethodGet, "/v1/memory", http.StatusOK, nil, "")
	c.setting(model.ChiefSetting{Errands: model.ErrandKinds{Memory: true}})

	// The desk before this one failed to hand off, and a shift change is due,
	// waiting for its turn to end, then under way.
	if err := c.db.Write(t.Context(), func(tx store.Tx) error {
		return tx.PutChiefDesk(store.ChiefDesk{Run: "r-0000000000e1", BeganAt: testNow.Add(-48 * time.Hour), BeganWhy: model.BeganFirst,
			Handoff: model.HandoffFailed, HandoffWhy: "its run failed"})
	}); err != nil {
		t.Fatal(err)
	}
	if !c.srv.opts.State.AskShift(model.BeganDaily, testNow.Add(-8*time.Hour), testNow) {
		t.Fatal("no shift change asked")
	}
	c.node.mu.Lock()
	for i, r := range c.node.snap.Runs {
		if r.Cwd == c.desk.Home() {
			c.node.snap.Runs[i].Activity, c.node.snap.Runs[i].Because = model.ActivityRunning, ""
		}
	}
	c.node.mu.Unlock()
	c.srv.Sync()
	keep(http.MethodGet, "/v1/chief", http.StatusOK, nil, "")
	c.node.mu.Lock()
	for i, r := range c.node.snap.Runs {
		if r.Cwd == c.desk.Home() {
			c.node.snap.Runs[i].Activity, c.node.snap.Runs[i].Because = model.ActivityNeedsYou, model.BecauseTurnDone
		}
	}
	c.node.mu.Unlock()
	c.srv.Sync()
	change, due := c.srv.opts.State.NewDeskDue(testNow)
	if !due || !change.Auto {
		t.Fatalf("the shift change at the desk's prompt: %+v, %v", change, due)
	}
	c.srv.opts.State.ShiftHanding(change.Key, testNow)
	keep(http.MethodGet, "/v1/chief", http.StatusOK, nil, "")
	return out
}

// TestMemoryRoutesWithoutAChief answers 404 from a daemon keeping no
// memory.
func TestMemoryRoutesWithoutAChief(t *testing.T) {
	f := newFixture(t, nil)
	for _, path := range []string{"/v1/memory", "/v1/memory/wake", "/v1/memory/notes", "/v1/memory/zoom?scope=you&level=1&idx=0"} {
		if rec := f.do(t, http.MethodGet, path, nil); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
}

// The request line names a note's route alone, never its words.
func TestMemoryLogsNoWords(t *testing.T) {
	var log bytes.Buffer
	c := memoryFixture(t)
	c.srv.log = slog.New(slog.NewJSONHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c.note(t, chiefActor, `{"text":"the planted zebracorn word"}`)
	c.do(t, http.MethodGet, "/v1/memory/notes?q=zebracorn", nil)
	if strings.Contains(log.String(), "zebracorn") || !strings.Contains(log.String(), "/v1/memory/notes") {
		t.Errorf("the log holds a note's words, or no request line:\n%s", log.String())
	}
}
