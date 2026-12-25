package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// Two made-up lines of a Claude Code 2.1.292 transcript: a prompt, and
// Claude's words.
const (
	promptLine = `{"parentUuid":null,"isSidechain":false,"promptId":"p-1","type":"user","message":{"role":"user","content":"tidy the parser"},"uuid":"u-1","timestamp":"2026-10-02T11:00:00.000Z","sessionId":"00000000-0000-4000-8000-000000000001"}` + "\n"
	textLine   = `{"parentUuid":"u-1","isSidechain":false,"message":{"model":"claude-opus-5-5","id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"Tidied: two helpers fewer."}]},"type":"assistant","uuid":"u-2","timestamp":"2026-10-02T11:00:05.000Z","sessionId":"00000000-0000-4000-8000-000000000001"}` + "\n"
)

// transcriptFixture serves an agent whose transcript, in a config dir of the
// test's, the Claude adapter's reader reads.
func transcriptFixture(t *testing.T) (*fixture, string, string) {
	t.Helper()
	config := t.TempDir()
	r := testRun("pid:1:1", model.ActivityRunning, "")
	path := filepath.Join(config, "projects", "-Users-test-projects-pid-1-1", r.Conversation.SessionID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(promptLine), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, nil, r)
	f.node.mu.Lock()
	f.node.transcripts = claude.NewTranscriptReader(config, slog.New(slog.DiscardHandler))
	f.node.mu.Unlock()
	return f, "/v1/agents/" + state.AgentID("local", "pid:1:1") + "/transcript", path
}

// A transcript's end, then what is written after it, read by the node in the
// folder and conversation the state says, with the content left out of the
// log.
func TestTranscriptHandler(t *testing.T) {
	f, path, file := transcriptFixture(t)
	rec := f.do(t, http.MethodGet, path, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	tr := decode[model.Transcript](t, rec, "application/json")
	if tr.Agent != state.AgentID("local", "pid:1:1") || len(tr.Records) != 1 || tr.Records[0].Text != "tidy the parser" || tr.End == "" {
		t.Fatalf("the end: %+v", tr)
	}
	if q := f.node.queries[0]; q.SessionID != "00000000-0000-4000-8000-000000000001" || q.Cwd != "/Users/test/projects/pid:1:1" {
		t.Errorf("the node was asked %+v", q)
	}

	appendLine(t, file, textLine)
	rec = f.do(t, http.MethodGet, path+"?after="+tr.End+"&wait=1&limit=10", nil)
	next := decode[model.Transcript](t, rec, "application/json")
	if len(next.Records) != 1 || next.Records[0].Kind != model.RecordText || next.Records[0].Text != "Tidied: two helpers fewer." {
		t.Errorf("after the end: %+v", next)
	}
	if q := f.node.queries[1]; q.After != tr.End || q.Wait.Seconds() != 1 || q.Limit != 10 {
		t.Errorf("following asked %+v", q)
	}
	for _, secret := range []string{"tidy", "Tidied", "projects"} {
		if strings.Contains(f.log.String(), secret) {
			t.Errorf("the log holds %q:\n%s", secret, f.log)
		}
	}

	// Nothing new: no records, still an array, as the spec has it.
	rec = f.do(t, http.MethodGet, path+"?after="+next.End, nil)
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, `"records":[]`) || !strings.Contains(body, `"end":"`+next.End+`"`) {
		t.Errorf("nothing new: %d %s", rec.Code, body)
	}
}

// A waiting read ends as the daemon begins to stop, answering at once with
// nothing new so its client asks again: a stop doesn't wait it out.
func TestTranscriptHandlerShutdown(t *testing.T) {
	f, path, _ := transcriptFixture(t)
	c := f.serveSocket(t)
	end := decode[model.Transcript](t, f.do(t, http.MethodGet, path, nil), "application/json").End
	type answer struct {
		status int
		body   string
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://attn"+path+"?after="+end+"&wait=5", nil)
		if err != nil {
			answered <- answer{err: err}
			return
		}
		resp, err := c.Do(req)
		if err != nil {
			answered <- answer{err: err}
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		answered <- answer{status: resp.StatusCode, body: string(body), err: err}
	}()
	waitFor(t, func() bool {
		f.node.mu.Lock()
		defer f.node.mu.Unlock()
		return len(f.node.queries) == 2
	})

	start := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := f.srv.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("shutdown with a read waiting took %s", took)
	}
	a := <-answered
	var tr model.Transcript
	if a.err != nil || a.status != http.StatusOK || json.Unmarshal([]byte(a.body), &tr) != nil || tr.End != end || !strings.Contains(a.body, `"records":[]`) {
		t.Errorf("the read that waited: %d %v %s", a.status, a.err, a.body)
	}
	if strings.Contains(f.log.String(), "request failed") {
		t.Errorf("a read ended by the stop was logged as failed:\n%s", f.log)
	}
}

// busyTranscripts refuses every read, as a node with too many waiting does.
type busyTranscripts struct{}

func (busyTranscripts) Read(context.Context, node.TranscriptQuery) (model.Transcript, error) {
	return model.Transcript{}, node.ErrBusy
}

// A read refused because too many wait is a 503 saying when to retry, not a
// failure the log reports.
func TestTranscriptHandlerBusy(t *testing.T) {
	f, path, _ := transcriptFixture(t)
	f.node.mu.Lock()
	f.node.transcripts = busyTranscripts{}
	f.node.mu.Unlock()
	rec := f.do(t, http.MethodGet, path+"?after=c.1&wait=5", nil)
	p := decode[model.Problem](t, rec, "application/problem+json")
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "2" || p.Type != problemTooManyWaiting {
		t.Errorf("busy: %d, Retry-After %q, %+v", rec.Code, rec.Header().Get("Retry-After"), p)
	}
	if strings.Contains(f.log.String(), "request failed") {
		t.Errorf("a busy read was logged as failed:\n%s", f.log)
	}
}

// refusedReads reads nothing, and says err.
type refusedReads struct{ err error }

func (r refusedReads) Read(context.Context, node.TranscriptQuery) (model.Transcript, error) {
	return model.Transcript{}, r.err
}
func (r refusedReads) Work(context.Context, node.WorkQuery) (model.Work, error) {
	return model.Work{}, r.err
}
func (r refusedReads) Facts(context.Context, node.FactsQuery) (model.Facts, error) {
	return model.Facts{}, r.err
}

// A read of sessions their harness holds locked, as OpenCode's are while it writes
// its database, or of files that don't answer, is a 503 saying when to retry, in the
// node's words: not a daemon failure, which the node logs only now and then, since
// each open view retries.
func TestReadsRefusedForNow(t *testing.T) {
	for problem, err := range map[string]error{
		problemLocked:         fmt.Errorf("%w: read opencode.db: database is locked (5) (SQLITE_BUSY)", node.ErrLocked),
		problemTooManyWaiting: fmt.Errorf("its files don't answer in time: %w", node.ErrBusy),
	} {
		f, path, _ := transcriptFixture(t)
		f.node.mu.Lock()
		f.node.transcripts, f.node.works, f.node.facts = refusedReads{err}, refusedReads{err}, refusedReads{err}
		f.node.mu.Unlock()
		of := strings.TrimSuffix(path, "/transcript")
		for _, tab := range []string{"/transcript", "/transcript?after=c.1&wait=1", "/work", "/facts"} {
			rec := f.do(t, http.MethodGet, of+tab, nil)
			p := decode[model.Problem](t, rec, "application/problem+json")
			if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "2" || p.Type != problem || p.Detail != err.Error() {
				t.Errorf("%s: %d, Retry-After %q, %+v", tab, rec.Code, rec.Header().Get("Retry-After"), p)
			}
		}
		if logs := f.log.String(); strings.Contains(logs, "level=ERROR") || strings.Contains(logs, "request failed") {
			t.Errorf("%v was logged as a failure:\n%s", err, logs)
		}
	}
}

// What the transcript endpoint refuses, and how.
func TestTranscriptHandlerRefuses(t *testing.T) {
	f, path, _ := transcriptFixture(t)
	for _, tt := range []struct {
		query  string
		status int
		detail string
	}{
		{"?before=a&after=b", http.StatusBadRequest, "before and after can't both be given"},
		{"?wait=2", http.StatusBadRequest, "wait goes with after"},
		{"?after=x.1&wait=6", http.StatusBadRequest, "wait must be a number from 0 to 5"},
		{"?limit=0", http.StatusBadRequest, "limit must be a number from 1 to 500"},
		{"?after=nonsense", http.StatusBadRequest, "not a transcript cursor"},
		{"?session=00000000-0000-4000-8000-0000000000ff", http.StatusNotFound, "has no conversation"},
	} {
		rec := f.do(t, http.MethodGet, path+tt.query, nil)
		p := decode[model.Problem](t, rec, "application/problem+json")
		if rec.Code != tt.status || !strings.Contains(p.Detail, tt.detail) {
			t.Errorf("%s: %d %q, want %d %q", tt.query, rec.Code, p.Detail, tt.status, tt.detail)
		}
	}
	if rec := f.do(t, http.MethodGet, "/v1/agents/a-ffffffffffff/transcript", nil); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown agent: %d", rec.Code)
	}
}

// A transcript the reader can't open is a 500 whose log line names no path:
// it would name the user, their project and the session.
func TestTranscriptHandlerLogsNoPath(t *testing.T) {
	f, path, file := transcriptFixture(t)
	if err := os.Chmod(file, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(file, 0o600) })
	rec := f.do(t, http.MethodGet, path, nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("an unreadable transcript: %d %s", rec.Code, rec.Body)
	}
	for _, s := range []string{file, "projects", "00000000-0000-4000-8000-000000000001"} {
		if strings.Contains(f.log.String(), s) || strings.Contains(rec.Body.String(), s) {
			t.Errorf("%q in the log or the answer:\n%s\n%s", s, f.log, rec.Body)
		}
	}
	if !strings.Contains(f.log.String(), "permission denied") {
		t.Errorf("the log doesn't say why:\n%s", f.log)
	}
}

func appendLine(t *testing.T, path, line string) {
	t.Helper()
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	if _, err := out.WriteString(line); err != nil {
		t.Fatal(err)
	}
}

// An agent of a harness the node doesn't run (an attn.db a later attn wrote)
// has its node reads refused, 409 no-harness, naming its harness, never a
// 500.
func TestReadsOfAHarnessTheNodeDoesntRun(t *testing.T) {
	f, id := foreignFixture(t)
	want := id + ` is an agent of "opencode", which attn doesn't run here: it runs claude`
	for _, tab := range []string{"transcript", "work", "facts"} {
		rec := f.do(t, http.MethodGet, "/v1/agents/"+id+"/"+tab, nil)
		p := decode[model.Problem](t, rec, "application/problem+json")
		if rec.Code != http.StatusConflict || p.Type != problemNoHarness || p.Detail != want {
			t.Errorf("%s: %d %s %q; want 409 no-harness %q", tab, rec.Code, p.Type, p.Detail, want)
		}
	}
	if strings.Contains(f.log.String(), "request failed") {
		t.Errorf("a refusal logged as a server error:\n%s", f.log)
	}
}

// foreignFixture is a fixture whose attn.db holds an opencode agent, a
// harness the node doesn't run, its run live and conversation begun, as an
// attn.db a later attn wrote can; it also returns that agent's id. A node run
// of that harness would be skipped, never an agent.
func foreignFixture(t *testing.T) (*fixture, string) {
	t.Helper()
	db := sqlitetest.Open(t)
	id := state.AgentID("local", "pid:19:19")
	rec := store.Agent{
		ID: id, Host: "local", Harness: "opencode", Kind: model.KindInteractive, Cwd: "/Users/test/projects/pid:19:19",
		SessionID: "00000000-0000-4000-8000-000000000019", Begun: true, CreatedAt: testStart,
		Intent: store.Intent{Kind: model.IntentActive, At: testStart},
	}
	if err := db.Write(t.Context(), func(tx store.Tx) error {
		return errors.Join(tx.PutAgent(rec), tx.PutRun(store.Run{Key: "pid:19:19", AgentID: id, PID: 19, StartedAt: testStart}))
	}); err != nil {
		t.Fatal(err)
	}
	return newFixture(t, func(o *Options) { o.State = newTestState(t, db) }), id
}

// An agent's conversations and events, and what they refuse.
func TestConversationsAndEventsHandlers(t *testing.T) {
	r := testRun("pid:1:1", model.ActivityRunning, "")
	f := newFixture(t, nil, r)
	cleared := r
	cleared.Conversation.SessionID = "00000000-0000-4000-8000-000000000002"
	f.node.set(cleared)
	f.srv.Sync()
	agent := "/v1/agents/" + state.AgentID("local", "pid:1:1")

	cs := decode[model.Conversations](t, f.do(t, http.MethodGet, agent+"/conversations", nil), "application/json")
	if len(cs.Conversations) != 2 || cs.Conversations[0].End != model.EndCurrent || cs.Conversations[1].End != model.EndNext || cs.Conversations[1].Number != 1 {
		t.Errorf("conversations: %+v", cs)
	}
	page := decode[model.AgentEvents](t, f.do(t, http.MethodGet, agent+"/events?limit=1", nil), "application/json")
	if len(page.Events) != 1 || !page.More || page.Events[0].Type != "conversation.started" {
		t.Fatalf("the newest event: %+v", page)
	}
	older := decode[model.AgentEvents](t, f.do(t, http.MethodGet, agent+"/events?before="+strconv.FormatInt(page.Events[0].Seq, 10), nil), "application/json")
	if len(older.Events) != 1 || older.More || older.Events[0].Type != "agent.adopted" {
		t.Errorf("before it: %+v", older)
	}
	for _, q := range []string{"?before=-1", "?before=x", "?limit=501"} {
		if rec := f.do(t, http.MethodGet, agent+"/events"+q, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("events%s: %d", q, rec.Code)
		}
	}
	for _, tab := range []string{"/conversations", "/events"} {
		if rec := f.do(t, http.MethodGet, "/v1/agents/a-ffffffffffff"+tab, nil); rec.Code != http.StatusNotFound {
			t.Errorf("%s of an unknown agent: %d", tab, rec.Code)
		}
	}
}
