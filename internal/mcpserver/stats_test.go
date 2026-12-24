package mcpserver

import (
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

func claudeWindow(window string, minutes int) model.UsageKeys {
	return model.UsageKeys{Harness: "claude", ConfigDir: "/Users/test/.claude", Limit: "claude", Window: window, Minutes: minutes}
}

// statsFixture is the fake daemon's stats answers, every number made up.
func statsFixture() map[string]any {
	head := func(by ...string) model.StatsHead {
		return model.StatsHead{
			From: "2026-10-10", To: "2026-10-16", Zone: "Europe/London", By: by, MissingDays: []string{"2026-10-10"},
			Notes: []string{"attn counts only while its daemon runs."},
		}
	}
	api := model.StatsKeys{Project: "/Users/test/projects/api"}
	agentKeys := model.StatsKeys{Agent: "a-0000000000a1", Title: "fix token refresh race"}
	return map[string]any{
		model.StatsTime: model.TimeStats{StatsHead: head("project"), Rows: []model.TimeRow{
			{StatsKeys: api, RunningS: 7200, NeedsYouS: 1800, NeedsApprovalS: 600, NeedsTurnDoneS: 1200, PausedS: 300, Turns: 14},
		}},
		model.StatsWaits: model.WaitStats{
			StatsHead: head("project"),
			Rows: []model.WaitRow{{
				StatsKeys: api, Waits: 9, WaitS: 2700, From1To5m: 6, From15To60m: 3, NeedsApproval: 2, NeedsTurnDone: 7,
				Longest: &model.LongestWait{Seconds: 1500, Agent: "a-0000000000a1", Title: "fix token refresh race", EndedAt: now.Add(-3 * time.Hour)},
			}},
			Open: []model.OpenWait{{
				Agent: "a-0000000000b2", Title: "design the chief", Project: "/Users/test/projects/attn", Because: "turn_done",
				Since: now.Add(-2 * time.Hour), WaitedS: 7200,
			}},
		},
		model.StatsAgents: model.AgentStats{StatsHead: head("day"), Rows: []model.AgentRow{
			{Day: "2026-10-15", Begun: 3, LeftDone: 2, Seen: 11, Intents: 4, CardWritesYou: 1, Replies: 2},
			{Day: "2026-10-16", Begun: 1, LeftEnded: 1, Resumes: 1},
		}},
		model.StatsTokens: model.TokenStats{
			StatsHead: head("agent", "model"),
			Rows: []model.TokenRow{{
				StatsKeys: agentKeys, Model: "claude-opus-5-5", Responses: 120, Input: 400, CacheWrite: 90_000, CacheRead: 2_400_000,
				Output: 61_000, SubResponses: 40, SubCacheRead: 800_000, SubOutput: 20_000,
			}},
			Claude: []model.ClaudeTotalRow{{
				Agent: "a-0000000000a1", Title: "fix token refresh race", Project: "/Users/test/projects/api", Conversations: 2, CostUSD: 12.5,
				Input: 41_000, CacheWrite: 95_000, CacheRead: 2_700_000, Output: 63_000, LinesAdded: 220, LinesRemoved: 40,
			}},
			Covers: model.TokenCovers{Read: 2, NoTranscript: 1},
		},
		model.StatsUsage: model.UsageStats{
			StatsHead: head(),
			Rows: []model.UsageDay{
				{Day: "2026-10-15", UsageKeys: claudeWindow("five_hour", 300), Peak: 83, Last: 12, Samples: 30},
				{Day: "2026-10-15", UsageKeys: claudeWindow("seven_day", 10080), Peak: 41, Last: 41, Samples: 30},
			},
			Resets:  []model.UsageReset{{UsageKeys: claudeWindow("five_hour", 300), ResetsAt: now.Add(-20 * time.Hour), Peak: 83, Samples: 18}},
			Samples: []model.UsageSample{},
		},
		model.StatsChief: model.ChiefStats{
			StatsHead: head("day"),
			Rows: []model.ErrandRow{{
				Day: "2026-10-16", Errands: 14, Done: 12, Failed: 1, Stale: 1, ForTurn: 13, ForTripwire: 1,
				TokensIn: 120_000, TokensOut: 9_000, TokensCached: 80_000, CostUSD: 1.25, FieldsWritten: 30, FieldsYours: 2,
			}},
			Desk:      []model.DeskDay{{Day: "2026-10-16", Responses: 8, CacheRead: 300_000, Output: 4_000}},
			Proposals: []model.ProposalRow{{Kind: model.ProposalField, Made: 5, Accepted: 2, Declined: 1, Expired: 1, Open: 1}},
		},
	}
}

// sqlFixture is the fake daemon's answer to every statement.
func sqlFixture() model.SQLResult {
	return model.SQLResult{
		Columns: []model.SQLColumn{{Name: "project", Type: "TEXT"}, {Name: "waits", Type: "INTEGER"}, {Name: "share", Type: "REAL"}, {Name: "raw", Type: "BLOB"}},
		Rows: [][]any{
			{"/Users/test/projects/api", int64(9), 0.75, model.SQLBlob{Bytes: 12}},
			{"/Users/test/projects/attn", int64(3), nil, nil},
		},
		Cut: model.SQLCutRows, AsOf: now.Add(-30 * time.Second), TookMS: 4,
	}
}

// Each stats tool's and sql's text and structured content, as its golden
// file has them, and the one daemon read it made.
func TestStatsTools(t *testing.T) {
	tests := []struct {
		name string
		tool string
		args map[string]any
		read string
	}{
		{"stats_time", "stats_time", nil, `stats time from "" to "" by [] project "" agent ""`},
		{"stats_waits", "stats_waits", map[string]any{"from": "2026-10-10", "by": []string{"project"}},
			`stats waits from "2026-10-10" to "" by ["project"] project "" agent ""`},
		{"stats_agents", "stats_agents", map[string]any{"project": "~/projects/api"}, `stats agents from "" to "" by [] project "~/projects/api" agent ""`},
		{"stats_tokens", "stats_tokens", map[string]any{"to": "2026-10-16", "by": []string{"agent", "model"}},
			`stats tokens from "" to "2026-10-16" by ["agent" "model"] project "" agent ""`},
		{"stats_usage", "stats_usage", map[string]any{"from": "2026-10-15"}, `stats usage from "2026-10-15" to "" by [] project "" agent ""`},
		{"stats_chief", "stats_chief", map[string]any{"agent": "a-0000000000a1"}, `stats chief from "" to "" by [] project "" agent "a-0000000000a1"`},
		{"sql", "sql", map[string]any{"statement": "SELECT project, COUNT(*) FROM agents GROUP BY project"},
			"sql SELECT project, COUNT(*) FROM agents GROUP BY project"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := fixture()
			res := call(t, connect(t, r, ""), tt.tool, tt.args)
			if res.IsError {
				t.Fatalf("an error: %s", textOfResult(t, res))
			}
			structured, err := json.MarshalIndent(res.StructuredContent, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			golden(t, tt.name+".golden", textOfResult(t, res)+"---\n"+string(structured)+"\n")
			if !slices.Equal(r.reads, []string{tt.read}) {
				t.Errorf("read %q, want %q", r.reads, tt.read)
			}
		})
	}
}

// Agents' words in the stats arrive as the board draws them: titles,
// projects, open waits, sql's values and column names, and the daemon's
// messages.
func TestStatsTextIsStripped(t *testing.T) {
	const evil = "\x1b[31mred\x1b[0m \x1b]0;title\x07\u009b2J\u202eflip\x00\x7f hid\U000E0068\U000E0069den\u200b"
	r := fixture()
	poisonKeys := func(k *model.StatsKeys) { k.Project, k.Title, k.Agent = evil, evil, evil }
	ts := r.stats[model.StatsTime].(model.TimeStats)
	poisonKeys(&ts.Rows[0].StatsKeys)
	ts.Notes, ts.Zone = []string{evil}, evil
	r.stats[model.StatsTime] = ts
	ws := r.stats[model.StatsWaits].(model.WaitStats)
	poisonKeys(&ws.Rows[0].StatsKeys)
	ws.Rows[0].Longest.Title, ws.Open[0].Title, ws.Open[0].Project = evil, evil, evil
	r.stats[model.StatsWaits] = ws
	tk := r.stats[model.StatsTokens].(model.TokenStats)
	poisonKeys(&tk.Rows[0].StatsKeys)
	tk.Rows[0].Model, tk.Claude[0].Title, tk.Claude[0].Project = evil, evil, evil
	r.stats[model.StatsTokens] = tk
	r.sql.Columns[0].Name = evil
	r.sql.Rows[0][0] = evil
	cs := connect(t, r, "")
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"stats_time", nil}, {"stats_waits", nil}, {"stats_tokens", nil}, {"sql", map[string]any{"statement": "SELECT 1"}},
	} {
		res := call(t, cs, c.tool, c.args)
		structured, err := json.Marshal(res.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		text := textOfResult(t, res)
		for _, s := range []string{text, string(structured)} {
			if i := strings.IndexFunc(s, func(r rune) bool {
				return r < 0x20 && r != '\n' || r >= 0x7f && r <= 0x9f || r == 0x202e || r == 0x200b || r >= 0xe0000 && r <= 0xe01ef
			}); i >= 0 {
				t.Errorf("%s gives %q at %d: %q", c.tool, s[i:min(i+8, len(s))], i, s)
			}
			for _, rest := range []string{"[31m", "]0;", "2J"} {
				if strings.Contains(s, rest) {
					t.Errorf("%s leaves %q of an escape sequence: %q", c.tool, rest, s)
				}
			}
		}
		if !strings.Contains(text, "hidden") {
			t.Errorf("%s lost the text around the sequences: %q", c.tool, text)
		}
	}
}

// Stats and sql failures become a tool error in words: an argument the
// schema doesn't take, and the daemon's words for a range it refuses, a
// statement it won't run, or SQLite's refusal.
func TestStatsErrors(t *testing.T) {
	refused := func(status int, typ, detail string) error {
		return &client.APIError{Status: status, Problem: model.Problem{Type: typ, Status: status, Detail: detail}}
	}
	tests := []struct {
		name string
		err  error
		tool string
		args map[string]any
		want string
	}{
		{"a key it doesn't take", nil, "stats_time", map[string]any{"by": []string{"model"}}, "by"},
		{"three keys", nil, "stats_waits", map[string]any{"by": []string{"day", "project", "agent"}}, "by"},
		{"a key twice", nil, "stats_agents", map[string]any{"by": []string{"day", "day"}}, "by"},
		{"a date that isn't one", nil, "stats_chief", map[string]any{"from": "last week"}, "from"},
		{"usage by a key", nil, "stats_usage", map[string]any{"by": []string{"day"}}, "by"},
		{"no statement", nil, "sql", map[string]any{}, "statement"},
		{"a statement past its most", nil, "sql", map[string]any{"statement": "SELECT '" + strings.Repeat("x", 16<<10) + "'"}, "statement"},
		{"the daemon's range refused", refused(http.StatusBadRequest, model.ProblemBadStats, "the range is 500 days; 400 at most"), "stats_time",
			map[string]any{"from": "2025-01-01"}, "the range is 500 days; 400 at most"},
		{"a statement refused", refused(http.StatusBadRequest, model.ProblemSQLRefused, "attn runs one SELECT or WITH statement, nothing else"), "sql",
			map[string]any{"statement": "PRAGMA query_only = 0"}, "attn runs one SELECT or WITH statement, nothing else"},
		{"SQLite's refusal, cleaned", refused(http.StatusUnprocessableEntity, model.ProblemSQLError, "no such column: \x1b[31mwho\x1b[0m"), "sql",
			map[string]any{"statement": "SELECT who FROM agents"}, "no such column: who"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := fixture()
			r.err = tt.err
			res := call(t, connect(t, r, ""), tt.tool, tt.args)
			if text := textOfResult(t, res); !res.IsError || !strings.Contains(text, tt.want) || strings.ContainsRune(text, 0x1b) {
				t.Errorf("error %v, %q; want one saying %q", res.IsError, text, tt.want)
			}
		})
	}
}

// sql's description names every view of the copy and each view's columns,
// as the store's golden schema of the copy has them.
func TestSQLDescriptionNamesTheViews(t *testing.T) {
	b, err := os.ReadFile("../store/sqlite/testdata/copy_schema.golden")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(strings.TrimSpace(string(b)), "\n") {
		table, columns, ok := strings.Cut(line, ": ")
		if !ok {
			t.Fatalf("a line of the copy's schema: %q", line)
		}
		var names []string
		for c := range strings.SplitSeq(columns, ", ") {
			name, _, _ := strings.Cut(c, " ")
			names = append(names, name)
		}
		if want := "- " + table + " (" + strings.Join(names, ", ") + ")"; !strings.Contains(sqlDescription, want) {
			t.Errorf("sql's description doesn't name %s", want)
		}
	}
}
