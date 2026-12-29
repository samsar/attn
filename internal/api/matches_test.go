package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/search/searchtest"
	"github.com/samsar/attn/internal/state"
)

// searching answers each search with what answer says.
type searching struct {
	present
	answer func(context.Context, node.SearchQuery) (model.Matches, error)
}

func (s searching) Search(ctx context.Context, q node.SearchQuery) (model.Matches, error) {
	return s.answer(ctx, q)
}

func matchesPath(of, q string) string {
	return of + "/transcript/matches?" + url.Values{"q": {q}}.Encode()
}

// A search of an agent's transcript is answered from the transcript itself,
// with no index, and what was searched for and found is in no log line.
func TestTranscriptMatches(t *testing.T) {
	f, path, file := transcriptFixture(t)
	appendLine(t, file, textLine)
	of := strings.TrimSuffix(path, "/transcript")
	records := decode[model.Transcript](t, f.do(t, http.MethodGet, path, nil), "application/json").Records
	m := decode[model.Matches](t, f.do(t, http.MethodGet, matchesPath(of, "TIDY pars"), nil), "application/json")
	if len(m.Matches) != 1 || m.Matches[0].Record != records[0].ID || m.Total != 1 || m.Agent != state.AgentID("local", "pid:1:1") || m.End == "" || m.Missing {
		t.Fatalf("found %+v", m)
	}
	if q := f.node.searches[0]; q.SessionID != "00000000-0000-4000-8000-000000000001" || q.Cwd != "/Users/test/projects/pid:1:1" || q.Search != "TIDY pars" {
		t.Errorf("the node was asked %+v", q)
	}
	appendLine(t, file, promptLine)
	on := decode[model.Matches](t, f.do(t, http.MethodGet, matchesPath(of, "tidy")+"&after="+m.End, nil), "application/json")
	if len(on.Matches) != 1 || on.Matches[0].Record == m.Matches[0].Record || on.Reset {
		t.Errorf("since: %+v", on)
	}
	if rec := f.do(t, http.MethodGet, matchesPath(of, "zebra"), nil); !strings.Contains(rec.Body.String(), `"matches":[]`) {
		t.Errorf("none: %s", rec.Body)
	}
	for _, secret := range []string{"tidy", "TIDY", "zebra", "projects"} {
		if strings.Contains(f.log.String(), secret) {
			t.Errorf("the log holds %q:\n%s", secret, f.log)
		}
	}
}

// What a search refuses, and what its node does, in words for whoever asked.
func TestTranscriptMatchesRefused(t *testing.T) {
	f, path, _ := transcriptFixture(t)
	of := strings.TrimSuffix(path, "/transcript")
	for _, tt := range []struct {
		name, path string
		answer     error
		status     int
		problem    string
		detail     string
	}{
		{"no word", matchesPath(of, " .-"), nil, http.StatusBadRequest, problemBadRequest, "q must have a word"},
		{"no such item", matchesPath(of, "zebra") + "&item=../x", nil, http.StatusBadRequest, problemBadRequest, "item must be"},
		{"another's conversation", matchesPath(of, "zebra") + "&session=" + searchtest.Session(9), nil, http.StatusNotFound, problemNotFound, "has no conversation"},
		{"no such agent", matchesPath("/v1/agents/a-ffffffffffff", "zebra"), nil, http.StatusNotFound, problemNotFound, ""},
		{"a bad cursor", matchesPath(of, "zebra") + "&after=x", fmt.Errorf("%w: %q", node.ErrBadCursor, "x"), http.StatusBadRequest, problemBadRequest, "cursor"},
		{"too many", matchesPath(of, "zebra"), node.ErrBusy, http.StatusServiceUnavailable, problemTooManyWaiting, ""},
		{"locked", matchesPath(of, "zebra"), fmt.Errorf("%w: read opencode.db: database is locked", node.ErrLocked), http.StatusServiceUnavailable, problemLocked, ""},
		{"a host that isn't answering", matchesPath(of, "zebra"), errBoxDown, http.StatusServiceUnavailable, problemHostNotAnswering, "box offline"},
		{"an older attn's host", matchesPath(of, "zebra"), fmt.Errorf("box: %w", node.ErrOlder), http.StatusConflict, problemHostOlder, "its host's attn is older"},
		{"a harness attn can't search", matchesPath(of, "zebra"), fmt.Errorf("%w: Codex", node.ErrNotSearched), http.StatusConflict, problemNotSearched, "attn can't search Claude Code's transcripts yet"},
		{"one too long", matchesPath(of, "zebra"), fmt.Errorf("box: %w", node.ErrTooLong), http.StatusConflict, problemTooLong, "this transcript is too long to search"},
		{"a failure", matchesPath(of, "zebra"), errors.New("a disk filled up"), http.StatusInternalServerError, problemInternal, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f.node.mu.Lock()
			f.node.transcripts = searching{answer: func(context.Context, node.SearchQuery) (model.Matches, error) { return model.Matches{}, tt.answer }}
			f.node.mu.Unlock()
			rec := f.do(t, http.MethodGet, tt.path, nil)
			p := decode[model.Problem](t, rec, "application/problem+json")
			if rec.Code != tt.status || p.Type != tt.problem || !strings.Contains(p.Detail, tt.detail) {
				t.Errorf("%d %+v, want %d %s, %q", rec.Code, p, tt.status, tt.problem, tt.detail)
			}
			if retry := rec.Header().Get("Retry-After"); (retry != "") != (tt.status == http.StatusServiceUnavailable) {
				t.Errorf("Retry-After %q with %d", retry, rec.Code)
			}
			if strings.Contains(rec.Body.String(), "zebra") {
				t.Errorf("the answer repeats what was searched for: %s", rec.Body)
			}
		})
	}
	if strings.Contains(f.log.String(), "zebra") {
		t.Errorf("the log holds what was searched for:\n%s", f.log)
	}
}

// A search stops as its client goes, and as the daemon does, which it doesn't
// hold up.
func TestTranscriptMatchesGivenUp(t *testing.T) {
	f, path, _ := transcriptFixture(t)
	of := strings.TrimSuffix(path, "/transcript")
	began, ended := make(chan struct{}), make(chan struct{}, 2)
	f.node.mu.Lock()
	f.node.transcripts = searching{answer: func(ctx context.Context, _ node.SearchQuery) (model.Matches, error) {
		began <- struct{}{}
		<-ctx.Done()
		ended <- struct{}{}
		return model.Matches{}, ctx.Err()
	}}
	f.node.mu.Unlock()
	c := f.serveSocket(t)
	ask := func(ctx context.Context) (int, string) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://attn"+matchesPath(of, "zebra"), nil)
		if err != nil {
			t.Error(err)
			return 0, ""
		}
		resp, err := c.Do(req)
		if err != nil {
			return 0, ""
		}
		defer resp.Body.Close()
		var p model.Problem
		if err := json.NewDecoder(resp.Body).Decode(&p); err != nil {
			t.Error(err)
		}
		return resp.StatusCode, p.Type
	}
	ctx, typedOn := context.WithCancel(t.Context())
	go ask(ctx)
	<-began
	typedOn()
	<-ended

	type answer struct {
		status  int
		problem string
	}
	answered := make(chan answer, 1)
	go func() {
		status, problem := ask(t.Context())
		answered <- answer{status, problem}
	}()
	<-began
	stop, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := f.srv.Shutdown(stop); err != nil {
		t.Fatal(err)
	}
	if a := <-answered; a.status != http.StatusServiceUnavailable || a.problem != problemShuttingDown {
		t.Errorf("a search as the daemon stops: %+v", a)
	}
	if strings.Contains(f.log.String(), "request failed") {
		t.Errorf("a search given up on was logged as failed:\n%s", f.log)
	}
}

// The log says that a search was slow, refused or left something out, and never
// what for; of the many that go well it says nothing.
func TestTranscriptMatchesLogged(t *testing.T) {
	f, path, _ := transcriptFixture(t)
	f.srv.log = slog.New(slog.NewTextHandler(f.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	const says = "a transcript's search was slow, refused or cut short"
	for _, tt := range []struct {
		name  string
		after string
		took  time.Duration
		found model.Matches
		err   error
		want  string
	}{
		{"one that goes well", "", time.Millisecond, model.Matches{Total: 3}, nil, ""},
		{"slow", "x", 2 * time.Second, model.Matches{Total: 3}, nil, "ms=2000 total=3 more=false too_long=0 busy=false"},
		{"cut short", "x", 0, model.Matches{Total: 3, More: true}, nil, "total=3 more=true"},
		{"a line too long", "", 0, model.Matches{TooLong: 1}, nil, "too_long=1"},
		{"a line too long, again", "x", 0, model.Matches{TooLong: 1}, nil, ""},
		{"one too many", "x", 0, model.Matches{}, node.ErrBusy, "busy=true"},
		{"a failure, logged as one", "", 2 * time.Second, model.Matches{}, errors.New("a disk filled up"), ""},
	} {
		f.log.Reset()
		f.srv.noteSearch(t.Context(), "a-1", tt.after == "", tt.took, tt.found, tt.err)
		if got := f.log.String(); strings.Contains(got, says) != (tt.want != "") || !strings.Contains(got, tt.want) {
			t.Errorf("%s: logged %q, want %q", tt.name, got, tt.want)
		}
	}
	f.node.mu.Lock()
	f.node.transcripts = searching{answer: func(context.Context, node.SearchQuery) (model.Matches, error) { return model.Matches{More: true}, nil }}
	f.node.mu.Unlock()
	f.log.Reset()
	f.do(t, http.MethodGet, matchesPath(strings.TrimSuffix(path, "/transcript"), "zebra"), nil)
	if got := f.log.String(); !strings.Contains(got, says) || !strings.Contains(got, "agent=a-") || strings.Contains(got, "zebra") {
		t.Errorf("logged %q", got)
	}
}

// A conversation is searched by itself where attn knows no agent of it, and one
// whose transcript is gone in what the index kept, page by page.
func TestConversationMatches(t *testing.T) {
	run := testRun("pid:1:1", model.ActivityRunning, "")
	f := newSearchFixture(t, run)
	session := run.Conversation.SessionID
	texts := make([]string, 2*indexedPageSize+9)
	for i := range texts {
		texts[i] = fmt.Sprintf("message %d", i)
	}
	texts[3], texts[2*indexedPageSize+5] = "a zebra", strings.Repeat("long line\n", 800)+"the Zebra crossing"
	f.say(session, texts...)
	f.said.Update()
	of := []string{"/v1/agents/" + state.AgentID("local", "pid:1:1"), "/v1/conversations/" + session}
	get := func(path string) model.Matches {
		return decode[model.Matches](t, f.do(t, http.MethodGet, path, nil), "application/json")
	}
	records := func(m model.Matches) []string {
		out := make([]string, len(m.Matches))
		for i, match := range m.Matches {
			out[i] = match.Record
		}
		return out
	}
	whole := get(matchesPath(of[1], "zebra"))
	if whole.Total != 2 || whole.Indexed || whole.Agent != "" || whole.Matches[1].Past == nil || whole.Matches[1].Past.Line != 799 || whole.Matches[1].Past.Of != 801 {
		t.Fatalf("its transcript: %+v", whole)
	}

	f.said.Delete(session)
	f.said.Update()
	for _, of := range of {
		kept := get(matchesPath(of, "zebra"))
		if !slices.Equal(records(kept), records(whole)) || !kept.Indexed || kept.Missing || kept.More || kept.Total != 2 {
			t.Errorf("what the index kept: %+v", kept)
		}
		if p := kept.Matches[1].Past; p == nil || !slices.Equal(p.Lines, whole.Matches[1].Past.Lines) {
			t.Errorf("past what a record of it shows: %+v", p)
		}
		if on := get(matchesPath(of, "zebra") + "&after=" + kept.End); on.Total != 0 || on.End != kept.End || on.Reset || !on.Indexed {
			t.Errorf("on from its end: %+v", on)
		}
		if again := get(matchesPath(of, "zebra") + "&after=" + url.QueryEscape(whole.End)); again.Total != 2 || !again.Reset {
			t.Errorf("on from where the transcript ended: %+v", again)
		}
		if rec := f.do(t, http.MethodGet, matchesPath(of, "zebra")+"&after=index:x", nil); rec.Code != http.StatusBadRequest {
			t.Errorf("a bad cursor: %d", rec.Code)
		}
	}
	if none := get(matchesPath(of[0], "zebra") + "&item=a0b1c2d3e4f500001"); !none.Missing || none.Indexed || none.Matches == nil {
		t.Errorf("an item the index has nothing of: %+v", none)
	}
	if strings.Contains(strings.ToLower(f.log.String()), "zebra") {
		t.Errorf("the log holds what was searched for:\n%s", f.log)
	}
}

// An agent's transcript is searched with search: off, and a conversation of no
// agent's, which the index alone knows, isn't.
func TestMatchesWithoutTheIndex(t *testing.T) {
	run := testRun("pid:1:1", model.ActivityRunning, "")
	f := newSearchFixture(t, run)
	f.say(run.Conversation.SessionID, "a zebra")
	f.said.Setting = model.SearchOff
	f.said.Update()
	of := "/v1/agents/" + state.AgentID("local", "pid:1:1")
	if m := decode[model.Matches](t, f.do(t, http.MethodGet, matchesPath(of, "zebra"), nil), "application/json"); m.Total != 1 {
		t.Errorf("an agent's: %+v", m)
	}
	if err := os.Remove(f.said.Transcript(run.Conversation.SessionID)); err != nil {
		t.Fatal(err)
	}
	if m := decode[model.Matches](t, f.do(t, http.MethodGet, matchesPath(of, "zebra"), nil), "application/json"); !m.Missing {
		t.Errorf("one that is gone: %+v", m)
	}
	rec := f.do(t, http.MethodGet, matchesPath("/v1/conversations/"+run.Conversation.SessionID, "zebra"), nil)
	if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != http.StatusConflict || p.Type != problemSearchOff {
		t.Errorf("a conversation's: %d %+v", rec.Code, p)
	}
}
