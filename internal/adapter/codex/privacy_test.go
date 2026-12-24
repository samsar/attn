package codex

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/node"
)

const planted = "PLANTED"

// Every fixture holds, where Codex keeps what attn must never show, a
// marker: the ids of who made a thread, its system prompt and developer
// messages, encrypted reasoning. None may come out of anything the package
// returns or logs.
func TestNothingPlantedComesOut(t *testing.T) {
	w := newWorld(t)
	h := w.testHome
	d := w.daemon(10)
	for id, name := range recorded {
		h.rollout(id, fixture(t, "rollouts-0.180.0/"+name+".jsonl"))
		w.opens(d, id)
	}
	for _, name := range []string{"turns", "root", "child", "fork", "guardian", "killed"} {
		if !strings.Contains(fixture(t, "rollouts-0.180.0/"+name+".jsonl"), planted) {
			t.Errorf("%s.jsonl holds no marker", name)
		}
	}
	results, looked := 0, 0
	for id := range recorded {
		tr, err := h.read.Read(t.Context(), node.TranscriptQuery{SessionID: id})
		unplanted(t, "transcript", tr, err)
		for _, r := range tr.Records {
			if r.Tool != nil && r.Tool.Result != nil {
				results += len(r.Tool.Result.Head)
			}
		}
		s, err := h.read.Status(t.Context(), id)
		unplanted(t, "status", s, err)
		work, err := h.read.Work(t.Context(), node.WorkQuery{SessionID: id})
		unplanted(t, "work", work, err)
		for _, it := range work.Items {
			tr, err := h.read.Read(t.Context(), node.TranscriptQuery{SessionID: id, Item: it.ID})
			unplanted(t, "what "+string(it.Kind)+" "+it.ID+" did", tr, err)
			looked += len(tr.Records)
		}
		f, err := h.read.Facts(t.Context(), node.FactsQuery{SessionID: id})
		unplanted(t, "facts", f, err)
		for _, f := range w.tokenFiles(id) {
			unplanted(t, "tokens", w.readTokens(f, harness.TokenPlace{}, allBytes), nil)
		}
	}
	if results == 0 || looked == 0 {
		t.Error("no call's result was looked at, or nothing that ran behind a turn")
	}
	obs, err := w.a.Observe(t.Context())
	unplanted(t, "a look", obs, err)
	if len(obs.Runs) == 0 {
		t.Error("no run was looked at")
	}
	fromRollouts, err := h.read.Threads(t.Context())
	unplanted(t, "threads, from the rollouts", fromRollouts, err)
	h.index("wal", row{id: turnsThread, source: "cli", prompt: "fake"})
	indexed, err := h.read.Threads(t.Context())
	unplanted(t, "threads, from the index", indexed, err)
	if indexed.NoIndex != "" {
		t.Error("the index wasn't read")
	}
	unplanted(t, "usage", h.limits(), nil)
	if log := h.log.String(); strings.Contains(log, planted) || strings.Contains(log, h.dir) {
		t.Errorf("the log: %s", log)
	}
}

// unplanted checks v as JSON, which follows every pointer in it.
func unplanted(t *testing.T, what string, v any, err error) {
	t.Helper()
	if err != nil {
		t.Errorf("%s: %v", what, err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Errorf("%s: %v", what, err)
	}
	if _, found, ok := strings.Cut(string(b), planted); ok {
		t.Errorf("%s holds %s%.12s…", what, planted, found)
	}
}

// Of a hook's input, what attn has no use for stays out of its event: a
// prompt, a patch, a call's output, an error's words, paths, and any field
// it doesn't know.
func TestNothingPlantedComesOutOfAHook(t *testing.T) {
	const everywhere = `"transcript_path":"/PLANTED/path","cwd":"/PLANTED/cwd","turn_id":"PLANTED","agent_type":"PLANTED","user_email":"PLANTED",` +
		`"prompt":"PLANTED","tool_response":{"output":"PLANTED"},"error":{"message":"PLANTED"},"last_assistant_message":"PLANTED","tool_name":"apply_patch",` +
		`"tool_input":{"command":"PLANTED","description":"PLANTED"},"trigger":"manual","status":"failed"`
	for _, event := range HookEvents {
		for _, agent := range []string{"", `"agent_id":"PLANTED",`} {
			e := readHook(t, `{"hook_event_name":"`+event+`","session_id":"`+turnsThread+`",`+agent+everywhere+`}`, ReviewerYou)
			unplanted(t, event, e, nil)
			unplanted(t, event+"'s signal", Interpret(e), nil)
		}
	}
	for _, r := range (&StatusReader{}).Read([]byte("\x1b]7501;state=blocked:app=codex:kind=PLANTED:id=PLANTED:title=PLANTED\x07")) {
		unplanted(t, "a program status's signal", r.Signal(), nil)
	}
}
