package api

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/stats"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// fakeTokens is a token reader whose state is status.
type fakeTokens struct{ status model.TokensStatus }

func (f fakeTokens) Status() model.TokensStatus { return f.status }

// statsDB is a store of what the stats count, every value made up: an agent
// of yours that waited on you, the chief's desk, their tokens and Claude's
// totals, sampled usage windows, and a card errand.
func statsDB(t *testing.T) *sqlite.DB {
	t.Helper()
	db := sqlitetest.Open(t)
	day := testNow.Add(-24 * time.Hour)
	err := db.Write(t.Context(), func(tx store.Tx) error {
		for _, a := range []store.Agent{
			{ID: "a-api", Host: model.HostLocal, Harness: "claude", Cwd: "/Users/test/projects/api/.claude/worktrees/fix", Title: "fix the api", Kind: model.KindInteractive, TitleSource: model.TitleFromAITitle},
			{ID: "a-desk", Host: model.HostLocal, Harness: "claude", Cwd: "/tmp/attn/chief", Title: "chief", Kind: model.KindInteractive, TitleSource: model.TitleFromAITitle},
		} {
			a.Intent = store.Intent{Kind: model.IntentActive, At: day}
			if err := tx.PutAgent(a); err != nil {
				return err
			}
			if err := tx.PutConversation("s-"+a.ID, a.ID, day); err != nil {
				return err
			}
		}
		if err := tx.PutHosted(store.Hosted{RunID: "r-desk", AgentID: "a-desk", Harness: "claude", Dir: "/tmp/attn/chief", State: store.HostedLive, CreatedAt: day}); err != nil {
			return err
		}
		for _, e := range []store.Event{
			{At: day, Source: store.SourcePoll, Type: store.EventAdopted, AgentID: "a-api", Payload: json.RawMessage(`{"run":"pid:1:1","activity":"running"}`)},
			{At: day.Add(time.Hour), Source: store.SourceHook, Type: store.EventActivity, AgentID: "a-api", Payload: json.RawMessage(`{"activity":"needs_you","because":"turn_done"}`)},
			{At: day.Add(2 * time.Hour), Source: store.SourceYou, Type: store.EventSeen, AgentID: "a-api", Payload: json.RawMessage(`{"through":2}`)},
		} {
			if _, err := tx.Append(e); err != nil {
				return err
			}
		}
		for _, tk := range []store.Tokens{
			{SessionID: "s-a-api", Day: day.Format(time.DateOnly), Model: "claude-opus-5-5", Responses: 4, Input: 1, CacheWrite: 20, CacheRead: 300, Output: 40},
			{SessionID: "s-a-api", Day: day.Format(time.DateOnly), Model: "claude-haiku-4-5", Subagents: true, Responses: 2, Output: 5},
			{SessionID: "s-a-desk", Day: day.Format(time.DateOnly), Model: "claude-opus-5-5", Responses: 3, Output: 9},
		} {
			if err := tx.AddTokens(tk); err != nil {
				return err
			}
		}
		if err := tx.PutClaudeTotal(store.ClaudeTotal{SessionID: "s-a-api", Process: 1, CostUSD: 1.25, Input: 50, Output: 60, LinesAdded: 3, ReadAt: testNow}); err != nil {
			return err
		}
		if err := tx.PutErrand(model.Errand{
			ID: "e-000000000001", Agent: "a-api", Why: model.ErrandAfterTurn, Model: "sonnet", State: model.ErrandDone, TokensIn: 900,
			TokensOut: 80, TokensCached: 300, CostUSD: 0.02, Wrote: []string{model.FieldStands, model.FieldNextStep},
			Yours: []string{model.FieldGoal}, Verdict: model.VerdictFine, StartedAt: testNow.Add(-23 * time.Hour),
			EndedAt: testNow.Add(-23*time.Hour + 30*time.Second),
		}); err != nil {
			return err
		}
		for _, s := range []store.UsageSample{
			{Host: "local", Harness: "claude", ConfigDir: "/c", Limit: "claude", Window: "five_hour", Minutes: 300, ReportedAt: day, UsedPercent: 70, ResetsAt: day.Add(time.Hour)},
			{Host: "local", Harness: "claude", ConfigDir: "/c", Limit: "claude", Window: "seven_day", Minutes: 10080, ReportedAt: day, UsedPercent: 30, ResetsAt: testNow.Add(72 * time.Hour)},
			{Host: "box", Harness: "metered", ConfigDir: "/m", Limit: "main", Window: "primary", ReportedAt: day, UsedPercent: 104.5},
			{Host: "box", Harness: "metered", ConfigDir: "/m", Limit: "main", Window: "secondary", Minutes: 10080, ReportedAt: day, UsedPercent: 12, ResetsAt: day.Add(time.Hour)},
		} {
			if err := tx.PutUsageSample(s); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return db
}

// newStatsFixture is a server answering stats from statsDB, with a needs-you
// agent on its board, sql over a copy of it, and a token reader that last
// failed on a conversation; it logs at debug into log when given.
func newStatsFixture(t *testing.T, log io.Writer) *fixture {
	t.Helper()
	db := statsDB(t)
	sql, err := db.NewStatsSQL(filepath.Join(t.TempDir(), "stats"), "/tmp/attn/chief", slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	return newFixture(t, func(o *Options) {
		if log != nil {
			o.Log = slog.New(slog.NewJSONHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug}))
		}
		o.Stats = stats.New(stats.Options{Store: db, ChiefHome: "/tmp/attn/chief", HomeDir: "/Users/test", Now: func() time.Time { return testNow }, Loc: time.UTC})
		o.SQL = sql
		o.Tokens = fakeTokens{model.TokensStatus{
			Files: 12, FilesBehind: 2, BytesBehind: 4096, LastPassAt: testNow, LastPassMS: 900, SkippedLines: 1,
			LastError: "read a transcript: permission denied", ErrorSession: "00000000-0000-4000-8000-0000000000e1",
		}}
	}, testRun("pid:1:1", model.ActivityNeedsYou, model.BecauseApproval))
}

// statsExchanges is the stats and sql answers the contract test holds to the
// spec: every answer by every key, and the refusals.
func statsExchanges(t *testing.T) []exchange {
	t.Helper()
	f := newStatsFixture(t, nil)
	var out []exchange
	get := func(path string) {
		rec := f.do(t, http.MethodGet, path, nil)
		out = append(out, exchange{http.MethodGet, path, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String()})
	}
	day := testNow.Add(-24 * time.Hour).Format(time.DateOnly)
	for _, name := range []string{"time", "waits", "agents", "chief"} {
		get("/v1/stats/" + name + "?by=day,agent")
		get("/v1/stats/" + name + "?by=project&by=harness")
	}
	get("/v1/stats/tokens?by=agent,model")
	get("/v1/stats/tokens?by=day,project")
	get("/v1/stats/tokens?by=harness")
	get("/v1/stats/usage?from=" + day)
	get("/v1/stats/time?from=yesterday") // 400
	get("/v1/sql?" + url.Values{"q": {"WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n LIMIT 1500) SELECT i, 'x', 0.5, NULL, x'00' FROM n"}}.Encode())
	get("/v1/sql?" + url.Values{"q": {"PRAGMA query_only = 0"}}.Encode())      // 400
	get("/v1/sql?" + url.Values{"q": {"SELECT nothing FROM agents"}}.Encode()) // 422
	get("/v1/status")
	return out
}

// Each stats answer from its route; a range an answer doesn't take is refused,
// saying why; a daemon with no stats answers 404.
func TestStatsRoutes(t *testing.T) {
	f := newStatsFixture(t, nil)
	var waits model.WaitStats
	rec := f.do(t, http.MethodGet, "/v1/stats/waits?by=project", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &waits); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("waits: %d %s", rec.Code, rec.Body)
	}
	if len(waits.Rows) != 1 || waits.Rows[0].Project != "/Users/test/projects/api" || waits.Rows[0].Waits != 1 || waits.Rows[0].WaitS != 3600 || len(waits.Open) != 1 {
		t.Errorf("waits by project: %+v, open %+v", waits.Rows, waits.Open)
	}
	for path, want := range map[string]string{
		"/v1/stats/time?from=2026-10-03&to=2026-10-01": "is after",
		"/v1/stats/usage?by=day":                       "from and to alone",
		"/v1/stats/agents?by=model":                    `by is "model"`,
	} {
		rec := f.do(t, http.MethodGet, path, nil)
		var p model.Problem
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || rec.Code != http.StatusBadRequest || p.Type != model.ProblemBadStats || !strings.Contains(p.Detail, want) {
			t.Errorf("%s: %d %s; want bad-stats saying %q", path, rec.Code, rec.Body, want)
		}
	}
	if rec := f.do(t, http.MethodGet, "/v1/stats/costs", nil); rec.Code != http.StatusNotFound {
		t.Errorf("a stats name there isn't: %d", rec.Code)
	}
	bare := newFixture(t, nil)
	for _, path := range []string{"/v1/stats/time", "/v1/sql?q=SELECT+1"} {
		if rec := bare.do(t, http.MethodGet, path, nil); rec.Code != http.StatusNotFound {
			t.Errorf("%s of a daemon keeping no stats: %d", path, rec.Code)
		}
	}
	var st model.Status
	if err := json.Unmarshal(bare.do(t, http.MethodGet, "/v1/status", nil).Body.Bytes(), &st); err != nil || st.Tokens != nil {
		t.Errorf("the status of a daemon with no token reader: %+v, %v", st.Tokens, err)
	}
}

// sql answers a statement's rows; refuses anything but a SELECT or WITH
// (400); reports SQLite's refusal (422); and neither the statement nor
// SQLite's words about it reach the daemon's log, whose request line names
// only the route.
func TestSQLRoute(t *testing.T) {
	var log bytes.Buffer
	f := newStatsFixture(t, &log)
	const marker = "SECRETSTATEMENT"
	for _, tt := range []struct {
		q    string
		code int
		typ  string
	}{
		{"SELECT id AS " + marker + " FROM agents ORDER BY id", http.StatusOK, ""},
		{"SELECT 1; SELECT '" + marker + "'", http.StatusBadRequest, model.ProblemSQLRefused},
		{"SELECT " + marker + " FROM agents", http.StatusUnprocessableEntity, model.ProblemSQLError},
	} {
		rec := f.do(t, http.MethodGet, "/v1/sql?"+url.Values{"q": {tt.q}}.Encode(), nil)
		if rec.Code != tt.code {
			t.Errorf("%q: %d %s; want %d", tt.q, rec.Code, rec.Body, tt.code)
			continue
		}
		if tt.typ != "" {
			var p model.Problem
			if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || p.Type != tt.typ || p.Instance != "/v1/sql" {
				t.Errorf("%q: %+v, %v", tt.q, p, err)
			}
			continue
		}
		var res model.SQLResult
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || len(res.Rows) != 2 || res.Columns[0].Name != marker || res.AsOf.IsZero() {
			t.Errorf("%q: %+v, %v", tt.q, res, err)
		}
	}
	if lines := strings.Count(log.String(), `"route":"/v1/sql"`); lines != 3 || strings.Contains(log.String(), marker) || strings.Contains(log.String(), "SELECT") {
		t.Errorf("the log has %d request lines of sql, or holds a statement:\n%s", lines, log.String())
	}
}
