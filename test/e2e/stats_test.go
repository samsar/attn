//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The stats tools and sql end to end: the SDK's client starts attn mcp,
// which starts the daemon over the fake claude. An agent in a worktree
// asks for approval; its made-up transcript (Claude Code 2.1.305's shape)
// holds two responses, the first streamed in two records, plus Claude's
// totals, and its subagent's one more. Once answered, stats_waits by
// project counts the wait under the repository's folder; stats_tokens
// counts each response once, subagent's included, beside Claude's totals;
// stats_usage holds the sampled window; sql answers a SELECT and refuses
// the rest. The daemon served attn mcp only GETs, and no statement reached
// its log.
func TestStatsTools(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAttn(t)
	h := shortHome(t)
	configDir := t.TempDir()
	asking := session{
		pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/stats-api/.claude/worktrees/fix", name: "e2e stats name",
		sessionID: "00000000-0000-4000-8000-0000000000e5", status: "waiting", waitingFor: "permission prompt",
	}
	agentsFile := writeAgents(t, []session{asking})
	dir := filepath.Join(configDir, "projects", strings.NewReplacer("/", "-", ".", "-").Replace(asking.cwd))
	at := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	response := func(id, model string, out int) string {
		return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"sessionId":%q,"message":{"id":%q,"model":%q,"role":"assistant","content":[{"type":"text","text":"e2e words"}],"usage":{"input_tokens":2,"cache_creation_input_tokens":30,"cache_read_input_tokens":400,"output_tokens":%d}}}`,
			at, asking.sessionID, id, model, out) + "\n"
	}
	if err := os.MkdirAll(filepath.Join(dir, asking.sessionID, "subagents"), 0o700); err != nil {
		t.Fatal(err)
	}
	appendLines(t, filepath.Join(dir, asking.sessionID+".jsonl"),
		`{"type":"user","message":{"role":"user","content":"e2e tidy the widget"},"timestamp":"`+at+`","sessionId":"`+asking.sessionID+`"}`+"\n",
		response("msg_e1", "claude-opus-5-5", 1),
		response("msg_e1", "claude-opus-5-5", 40),
		response("msg_e2", "claude-opus-5-5", 5),
		`{"type":"cost-state","sessionId":"`+asking.sessionID+`","totalCostUSD":0.75,"totalAPIDuration":900,"totalAPIDurationWithoutRetries":800,"totalToolDuration":0,"totalLinesAdded":7,"totalLinesRemoved":2,"totalDuration":3000,"startTime":1760000000000,"modelUsage":{"claude-opus-5-5":{"inputTokens":50,"outputTokens":60,"cacheReadInputTokens":900,"cacheCreationInputTokens":70,"thinkingTokens":0,"webSearchRequests":0,"costUSD":0.75}},"hasUnknownModelCost":false}`+"\n",
	)
	appendLines(t, filepath.Join(dir, asking.sessionID, "subagents", "agent-a0e2e0e2e0e2e00e5.jsonl"), response("msg_s1", "claude-haiku-4-5", 3))
	if err := writeGlobalConfig(configDir, time.Now().Add(-time.Minute), 8, 80.4); err != nil {
		t.Fatal(err)
	}
	stopDaemonAtEnd(t, h)
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+self,
		"ATTN_LOG_LEVEL=debug",
		modeEnv+"=claude",
		agentsEnv+"="+agentsFile,
		"GORACE=atexit_sleep_ms=0",
	)
	cmd := exec.CommandContext(t.Context(), bin, "mcp")
	cmd.Env = env
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "v0"}, nil).Connect(t.Context(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	call := func(name string, args map[string]any, out any) (string, bool) {
		t.Helper()
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var texts []string
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				texts = append(texts, tc.Text)
			}
		}
		if out != nil && !res.IsError {
			if err := remarshalJSON(res.StructuredContent, out); err != nil {
				t.Fatal(err)
			}
		}
		return strings.Join(texts, "\n"), res.IsError
	}

	var board struct {
		Columns []struct {
			ID     string
			Agents []struct{ ID string }
		}
	}
	waitForOutput(t, "the agent needing you", func() (string, bool) {
		text, _ := call("board", nil, &board)
		return text, len(board.Columns) > 0 && board.Columns[0].ID == "needs_you" && len(board.Columns[0].Agents) == 1
	})
	asking.status, asking.waitingFor = "busy", ""
	writeAgentsTo(t, agentsFile, []session{asking})

	type waitRow struct {
		Project string
		Waits   int
	}
	var waits struct {
		Rows []waitRow
		Open []struct{ Agent string }
	}
	waitForOutput(t, "the wait counted, by project", func() (string, bool) {
		call("board", nil, &board)
		text, _ := call("stats_waits", map[string]any{"by": []string{"project"}}, &waits)
		return text, len(waits.Rows) == 1 && waits.Rows[0] == waitRow{"/tmp/e2e/stats-api", 1} && len(waits.Open) == 0
	})

	var tokens struct {
		Rows []struct {
			Project                      string
			Responses, Output, SubOutput int
			CacheRead                    int `json:"cache_read"`
			SubResponses                 int `json:"sub_responses"`
		}
		Claude []struct {
			CostUSD    float64 `json:"cost_usd"`
			LinesAdded int     `json:"lines_added"`
		}
		Covers struct{ Read int }
	}
	waitForOutputWithin(t, "the transcripts' tokens", 30*time.Second, func() (string, bool) {
		text, _ := call("stats_tokens", nil, &tokens)
		return text, len(tokens.Rows) == 1 && tokens.Rows[0].Responses == 3
	})
	if r := tokens.Rows[0]; r.Project != "/tmp/e2e/stats-api" || r.Output != 48 || r.CacheRead != 1200 || r.SubResponses != 1 ||
		len(tokens.Claude) != 1 || tokens.Claude[0].CostUSD != 0.75 || tokens.Claude[0].LinesAdded != 7 || tokens.Covers.Read != 1 {
		t.Errorf("tokens %+v", tokens)
	}

	var usage struct {
		Rows []struct{ Window string }
	}
	if text, _ := call("stats_usage", nil, &usage); !slices.ContainsFunc(usage.Rows, func(r struct{ Window string }) bool { return r.Window == "five_hour" }) {
		t.Errorf("stats_usage: %s", text)
	}

	var rows struct {
		Columns []struct{ Name string }
		Rows    [][]any
	}
	if text, isErr := call("sql", map[string]any{"statement": "SELECT project, COUNT(*) AS agents FROM agents GROUP BY project"}, &rows); isErr ||
		len(rows.Rows) != 1 || rows.Rows[0][0] != "/tmp/e2e/stats-api" || rows.Columns[1].Name != "agents" {
		t.Errorf("sql: %s", text)
	}
	for statement, want := range map[string]string{
		"PRAGMA query_only = 0":          "attn runs one SELECT or WITH statement, nothing else",
		"SELECT 1; DELETE FROM events":   "attn runs one SELECT or WITH statement, nothing else",
		"SELECT nope FROM agents":        "no such column",
		"SELECT args FROM runs":          "no such column",
		"SELECT * FROM transcript_reads": "no such table",
	} {
		if text, isErr := call("sql", map[string]any{"statement": statement}, nil); !isErr || !strings.Contains(text, want) {
			t.Errorf("sql %q: %v %q; want an error saying %q", statement, isErr, text, want)
		}
	}
	if err := cs.Close(); err != nil {
		t.Errorf("attn mcp's end: %v", err)
	}

	stopDaemon(t, bin, env, h, daemonPID(t, h))
	logs, err := os.ReadFile(h.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	served := map[string]bool{}
	for l := range strings.SplitSeq(strings.TrimSpace(string(logs)), "\n") {
		var rec struct{ Msg, Client, Method, Route string }
		if json.Unmarshal([]byte(l), &rec) != nil || rec.Msg != "request" || rec.Client != "attn-mcp" {
			continue
		}
		served[rec.Method+" "+rec.Route] = true
		if rec.Method != http.MethodGet && rec.Route != "/v1/mcp/tools/{name}" {
			t.Errorf("the daemon served attn mcp %s %s", rec.Method, rec.Route)
		}
	}
	for _, want := range []string{"GET /v1/stats/waits", "GET /v1/stats/tokens", "GET /v1/stats/usage", "GET /v1/sql"} {
		if !served[want] {
			t.Errorf("the log has no %s: %v", want, served)
		}
	}
	checkLog(t, h, []string{"SELECT", "PRAGMA", "nope", "e2e stats name", "e2e tidy", "/tmp/e2e/stats-api"})
}
