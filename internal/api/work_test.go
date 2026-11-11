package api

import (
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/state"
)

// Made-up lines of a Claude Code 2.1.295 transcript: a subagent launched and
// its end queued, and a claude --bg session started.
const (
	agentCall   = `{"parentUuid":null,"isSidechain":false,"message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"Agent","input":{"description":"Survey the tests","subagent_type":"Explore","prompt":"find them"}}]},"type":"assistant","timestamp":"2026-10-02T11:00:00.000Z"}` + "\n"
	agentResult = `{"parentUuid":null,"isSidechain":false,"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_1","type":"tool_result","content":"launched"}]},"timestamp":"2026-10-02T11:00:01.000Z","toolUseResult":{"isAsync":true,"status":"async_launched","agentId":"a0b1c2d3e4f500001"}}` + "\n"
	agentEnd    = `{"type":"queue-operation","operation":"enqueue","timestamp":"2026-10-02T11:05:00.000Z","content":"<task-notification>\n<task-id>a0b1c2d3e4f500001</task-id>\n<status>completed</status>\n<summary>Agent \"Survey the tests\" finished</summary>\n</task-notification>"}` + "\n"
	jobCall     = `{"parentUuid":null,"isSidechain":false,"message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_2","name":"Bash","input":{"command":"claude --bg \"triage it\"","description":"Start a session"}}]},"type":"assistant","timestamp":"2026-10-02T11:06:00.000Z"}` + "\n"
	jobResult   = `{"parentUuid":null,"isSidechain":false,"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_2","type":"tool_result","content":"backgrounded · 7c0ffee1"}]},"timestamp":"2026-10-02T11:06:01.000Z","toolUseResult":{"stdout":"backgrounded · 7c0ffee1 · triage it","stderr":""}}` + "\n"
	sideLine    = `{"parentUuid":null,"isSidechain":true,"agentId":"a0b1c2d3e4f500001","type":"user","message":{"role":"user","content":"find them"},"timestamp":"2026-10-02T11:00:01.000Z"}` + "\n"
	jobSession  = "7c0ffee1-0000-4000-8000-000000000009"
)

// workFixture serves an agent whose conversation started a subagent and a
// background job, with the job's own agent beside it, read by the Claude
// adapter's reader from a config dir of the test's.
func workFixture(t *testing.T) (*fixture, string) {
	t.Helper()
	config := t.TempDir()
	parent := testRun("pid:1:1", model.ActivityRunning, "")
	job := testRun("bg:7c0ffee1", model.ActivityRunning, "")
	job.Kind, job.StartedBy, job.Conversation.SessionID = model.KindBackground, "pid:1:1", jobSession
	project := filepath.Join(config, "projects", "-Users-test-projects-pid-1-1")
	session := filepath.Join(project, parent.Conversation.SessionID)
	for path, text := range map[string]string{
		session + ".jsonl": agentCall + agentResult + agentEnd + jobCall + jobResult,
		filepath.Join(session, "subagents", "agent-a0b1c2d3e4f500001.jsonl"):                       sideLine,
		filepath.Join(config, "projects", "-Users-test-projects-bg-7c0ffee1", jobSession+".jsonl"): promptLine,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f := newFixture(t, nil, parent, job)
	reader := claude.NewTranscriptReader(config, slog.New(slog.DiscardHandler))
	f.node.mu.Lock()
	f.node.transcripts, f.node.works = reader, reader
	f.node.mu.Unlock()
	return f, "/v1/agents/" + state.AgentID("local", "pid:1:1")
}

// The work of an agent's current conversation, the job it started as that
// job's agent shows it, and each piece's transcript (the subagent's own, the
// job's conversation), with the content left out of the log.
func TestWorkHandler(t *testing.T) {
	f, agent := workFixture(t)
	rec := f.do(t, http.MethodGet, agent+"/work", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	w := decode[model.Work](t, rec, "application/json")
	jobAgent := state.AgentID("local", "bg:7c0ffee1")
	if len(w.Items) != 2 || w.Agent != state.AgentID("local", "pid:1:1") {
		t.Fatalf("work: %+v", w)
	}
	if job := w.Items[0]; job.Kind != model.WorkJob || job.Status != model.WorkRunning || job.Agent != jobAgent || job.Label != "title bg:7c0ffee1" || !job.Readable {
		t.Errorf("the job: %+v", job)
	}
	if sub := w.Items[1]; sub.Kind != model.WorkSubagent || sub.Status != model.WorkFinished || !sub.Readable || sub.Type != "Explore" {
		t.Errorf("the subagent: %+v", sub)
	}
	if w.Running != (model.WorkCounts{Jobs: 1}) {
		t.Errorf("running %+v", w.Running)
	}
	if q := f.node.workQueries[0]; q.SessionID != "00000000-0000-4000-8000-000000000001" || q.Cwd != "/Users/test/projects/pid:1:1" {
		t.Errorf("the node was asked %+v", q)
	}

	sub := decode[model.Transcript](t, f.do(t, http.MethodGet, agent+"/transcript?item=a0b1c2d3e4f500001", nil), "application/json")
	if sub.Item != "a0b1c2d3e4f500001" || len(sub.Records) != 1 || sub.Records[0].Text != "find them" {
		t.Errorf("the subagent's transcript: %+v", sub)
	}
	job := decode[model.Transcript](t, f.do(t, http.MethodGet, agent+"/transcript?item=7c0ffee1", nil), "application/json")
	if job.Item != "7c0ffee1" || job.SessionID != jobSession || len(job.Records) != 1 || job.Records[0].Text != "tidy the parser" {
		t.Errorf("the job's transcript: %+v", job)
	}
	if q := f.node.queries[len(f.node.queries)-1]; q.Item != "" || q.SessionID != jobSession {
		t.Errorf("the job's transcript was asked as %+v", q)
	}
	missing := decode[model.Transcript](t, f.do(t, http.MethodGet, agent+"/transcript?item=bsh000404", nil), "application/json")
	if !missing.Missing || len(missing.Records) != 0 {
		t.Errorf("an item it never started: %+v", missing)
	}
	for _, bad := range []string{"?item=../../x", "?item=a0b1c2d3e4f500001&session=00000000-0000-4000-8000-000000000001"} {
		if rec := f.do(t, http.MethodGet, agent+"/transcript"+bad, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", bad, rec.Code)
		}
	}
	if rec := f.do(t, http.MethodGet, "/v1/agents/a-ffffffffffff/work", nil); rec.Code != http.StatusNotFound {
		t.Errorf("an agent attn doesn't know: %d", rec.Code)
	}
	for _, secret := range []string{"Survey", "find them", "triage", "projects"} {
		if strings.Contains(f.log.String(), secret) {
			t.Errorf("the log holds %q:\n%s", secret, f.log)
		}
	}
	// The job sits under its agent: the board shows only the agent.
	b := decode[model.Board](t, f.do(t, http.MethodGet, "/v1/views/board", nil), "application/json")
	if b.Counts.Total != 1 {
		t.Errorf("the board has %d agents, want the one that started the job alone", b.Counts.Total)
	}
}
