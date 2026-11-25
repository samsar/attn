//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samsar/attn/internal/model"
)

// attn mcp end to end: the SDK's client starts the real binary, which
// starts the daemon and relays its tools, saying they change; it lists them
// (internal/mcpserver's testdata/tools.golden) and calls each against the
// fake claude's sessions: one asking for approval, its title full of escape
// sequences, its made-up transcript (shaped as Claude Code 2.1.295 writes
// it) holding tool output, thinking, an attachment and a subagent; and one
// at work. The tools that explain attn answer from this build's docs, the
// keys config.yaml rebinds, attn doctor as the daemon runs it (the fake
// claude signed in) and an exec host that can't start, and the spec. No
// tool output, thinking or attachment reaches the client, nor the person's
// home or the account's email; nothing it gets holds a control character,
// and the daemon's log names each request's client (attn-mcp, attn's own
// start and stop checks, or the attn doctor the daemon ran) and no agent:
// attn mcp asked for its tools and posted each call, naming a read tool,
// and beneath them the daemon served its tools only reads, as it did attn
// doctor.
func TestMCP(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAttn(t)
	h := shortHome(t)
	configDir := t.TempDir()
	userHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	asking := session{
		pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/kilo", name: "e2e \x1b[31mred\x1b[0m title\x1b]0;pwned\x07\u009b2J",
		sessionID: "00000000-0000-4000-8000-0000000000f6", status: "waiting", waitingFor: "permission prompt",
	}
	busy := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/lima", name: "e2e busy name", sessionID: "00000000-0000-4000-8000-0000000000f7", status: "busy"}
	agentsFile := writeAgents(t, []session{asking, busy})
	project := filepath.Join(configDir, "projects", strings.NewReplacer("/", "-", ".", "-").Replace(asking.cwd))
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	const subagent = "a0e2e0e2e0e2e00f6"
	line := lineWriter{t: t, session: asking.sessionID, cwd: asking.cwd, from: time.Now()}
	appendLines(t, filepath.Join(project, asking.sessionID+".jsonl"),
		line.user(`"e2e tidy the \u001b[2Jwidget"`),
		line.assistant(`[{"type":"thinking","thinking":"e2e private thoughts","signature":"c2ln"}]`),
		line.assistant(`[{"type":"text","text":"e2e first answer"}]`),
		line.assistant(`[{"type":"tool_use","id":"toolu_m1","name":"Bash","input":{"command":"go test ./widget/..."}}]`),
		line.user(`[{"tool_use_id":"toolu_m1","type":"tool_result","content":"E2E-TOOL-OUTPUT one\nE2E-TOOL-OUTPUT two"}]`),
		`{"type":"attachment","attachment":{"type":"file","filename":"notes.md","content":"E2E-ATTACHMENT"},"sessionId":"`+asking.sessionID+`"}`+"\n",
		line.assistant(`[{"type":"tool_use","id":"toolu_m2","name":"Agent","input":{"description":"Survey the e2e widget","subagent_type":"Explore","prompt":"E2E-SUBAGENT-PROMPT","run_in_background":"true"}}]`),
		line.result("toolu_m2", `{"isAsync":true,"status":"async_launched","agentId":"`+subagent+`"}`),
		line.assistant(`[{"type":"text","text":"e2e waiting on your approval"}]`),
	)
	if err := writeGlobalConfig(configDir, time.Now().Add(-time.Minute), 8, 80.4); err != nil {
		t.Fatal(err)
	}
	stopDaemonAtEnd(t, h)
	config := fullView + "keys:\n  chief: K\nhosts:\n  nowhere:\n    exec: [/usr/bin/false]\n"
	if err := os.WriteFile(h.Config(), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+self,
		"ATTN_LOG_LEVEL=debug",
		modeEnv+"=claude",
		agentsEnv+"="+agentsFile,
		"GORACE=atexit_sleep_ms=0",
	)

	// The client starts attn mcp, which starts the daemon.
	cmd := exec.CommandContext(t.Context(), bin, "mcp")
	cmd.Env = env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "v0"}, nil).Connect(t.Context(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect: %v\n%s", err, stderr.String())
	}
	tools, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(tools.Tools, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if want, err := os.ReadFile("../../internal/mcpserver/testdata/tools.golden"); err != nil || string(got)+"\n" != string(want) {
		t.Errorf("the tools differ from internal/mcpserver's golden file (%v):\n%s", err, got)
	}
	if caps, err := json.Marshal(cs.InitializeResult().Capabilities); err != nil || string(caps) != `{"tools":{"listChanged":true}}` {
		t.Errorf("capabilities %s (%v), want tools that change", caps, err)
	}
	readTools := make([]string, 0, len(tools.Tools))
	for _, tool := range tools.Tools {
		readTools = append(readTools, tool.Name)
	}

	// Every answer, text and structured content alike, holds no control
	// character and nothing the model mustn't see.
	callTool := func(name string, args map[string]any, out any) string {
		t.Helper()
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		b, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		var texts []string
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				texts = append(texts, tc.Text)
			}
		}
		text := strings.Join(texts, "\n")
		if res.IsError {
			t.Fatalf("%s: %s", name, text)
		}
		for _, s := range []string{string(b), text} {
			for _, never := range []string{"E2E-TOOL-OUTPUT", "private thoughts", "E2E-ATTACHMENT", "E2E-SUBAGENT-PROMPT", `\u001b`, `\u0007`, `\u009b`, accountEmail, userHome + "/"} {
				if strings.Contains(s, never) {
					t.Errorf("%s gives %q:\n%s", name, never, s)
				}
			}
			if strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 && r != '\n' || r >= 0x7f && r <= 0x9f }) {
				t.Errorf("%s gives a control character: %q", name, s)
			}
		}
		if err := remarshalJSON(res.StructuredContent, out); err != nil {
			t.Fatal(err)
		}
		return text
	}

	type row struct {
		ID, Title, Status, Because, Detail, Folder string
	}
	var board struct {
		Trust   struct{ Level string }
		Columns []struct {
			ID     string
			Agents []row
		}
	}
	var askingID, busyID string
	waitForOutput(t, "both agents on the board", func() (string, bool) {
		text := callTool("board", nil, &board)
		askingID, busyID = "", ""
		for _, c := range board.Columns {
			for _, a := range c.Agents {
				switch {
				case c.ID == "needs_you" && a.Because == "approval" && a.Folder == asking.cwd && strings.Contains(a.Title, "red") && strings.Contains(a.Title, "title"):
					askingID = a.ID
				case c.ID == "running" && a.Title == busy.name:
					busyID = a.ID
				}
			}
		}
		return text, askingID != "" && busyID != "" && board.Trust.Level == "ok"
	})

	var archived struct{ Total int }
	callTool("archived", map[string]any{"search": "nothing matches this"}, &archived)
	var agent struct {
		Card struct {
			Version int64
			Title   struct{ Value, By string }
		}
		Run *struct{ PID int }
	}
	if callTool("agent", map[string]any{"id": askingID}, &agent); agent.Run == nil || agent.Run.PID != asking.pid ||
		!strings.Contains(agent.Card.Title.Value, "red") || agent.Card.Title.By != "claude" || agent.Card.Version != 0 {
		t.Errorf("agent: %+v", agent)
	}
	type changed struct {
		ID     string
		Events int
	}
	var changes struct {
		Through int64
		Agents  []changed
	}
	if callTool("changes_since", map[string]any{"after": 1}, &changes); changes.Through < 2 ||
		!slices.ContainsFunc(changes.Agents, func(a changed) bool { return a.ID == askingID || a.ID == busyID }) {
		t.Errorf("changes_since: %+v", changes)
	}
	var events struct{ Events []struct{ Summary string } }
	if callTool("agent_events", map[string]any{"id": askingID}, &events); len(events.Events) == 0 {
		t.Error("agent_events: none")
	}
	var work struct {
		Items []struct{ ID, Kind, Label string }
	}
	if callTool("agent_work", map[string]any{"id": askingID}, &work); len(work.Items) != 1 || work.Items[0].ID != subagent || work.Items[0].Label != "Survey the e2e widget" {
		t.Errorf("agent_work: %+v", work)
	}
	var text struct {
		Records []struct{ Kind, Text string }
		Before  string
	}
	callTool("agent_text", map[string]any{"id": askingID}, &text)
	records := make([]string, 0, len(text.Records))
	for _, r := range text.Records {
		records = append(records, r.Kind+" "+r.Text)
	}
	if want := []string{"prompt e2e tidy the widget", "reply e2e first answer", "tool Bash: go test ./widget/...", "tool Agent: Survey the e2e widget", "reply e2e waiting on your approval"}; !slices.Equal(records, want) || text.Before != "" {
		t.Errorf("agent_text: %q, before %q; want %q", records, text.Before, want)
	}
	var usage struct {
		Accounts []struct {
			FiveHour *struct {
				UsedPercent int `json:"used_percent"`
			} `json:"five_hour"`
		}
	}
	if callTool("usage", nil, &usage); len(usage.Accounts) != 1 || usage.Accounts[0].FiveHour == nil || usage.Accounts[0].FiveHour.UsedPercent != 8 {
		t.Errorf("usage: %+v", usage)
	}
	var status struct {
		Agents struct{ Total int }
	}
	if callTool("status", nil, &status); status.Agents.Total != 2 {
		t.Errorf("status: %+v", status)
	}

	explain(t, callTool)

	// The client closes stdin: attn mcp ends cleanly with nothing on stderr.
	if err := cs.Close(); err != nil || stderr.Len() != 0 {
		t.Errorf("attn mcp's end: %v, stderr %q", err, stderr.String())
	}

	stopDaemon(t, bin, env, h, daemonPID(t, h))
	logs, err := os.ReadFile(h.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	served, called, doctored := map[string]bool{}, map[string]bool{}, map[string]bool{}
	asked := 0
	for l := range strings.SplitSeq(strings.TrimSpace(string(logs)), "\n") {
		var rec struct{ Msg, Client, Method, Route, Tool string }
		if json.Unmarshal([]byte(l), &rec) != nil || rec.Msg != "request" {
			continue
		}
		switch request := rec.Method + " " + rec.Route; {
		case rec.Client == "attn-mcp" && request == "GET /v1/mcp/tools":
			asked++
		case rec.Client == "attn-mcp" && request == "POST /v1/mcp/tools/{name}":
			if !slices.Contains(readTools, rec.Tool) {
				t.Errorf("attn mcp posted a call of %q, not one of its read tools", rec.Tool)
			}
			called[rec.Tool] = true
		case rec.Client == "attn-mcp":
			served[request] = true
		case rec.Client == "attn" && request == "GET /v1/healthz":
		case rec.Client == "attn" && rec.Method == http.MethodGet:
			doctored[request] = true
		default:
			t.Errorf("the daemon served %s to %q, not attn mcp's, attn doctor's nor a check of the daemon", request, rec.Client)
		}
	}
	if want := []string{"GET /v1/chief", "GET /v1/chief/errands", "GET /v1/hosts", "GET /v1/status"}; !slices.Equal(slices.Sorted(maps.Keys(doctored)), want) {
		t.Errorf("attn doctor, as the daemon ran it, read %v, want %q", doctored, want)
	}
	if asked < 2 {
		t.Errorf("attn mcp asked for its tools %d times, want as it started and then held", asked)
	}
	for _, tool := range []string{"board", "archived", "agent", "changes_since", "agent_events", "agent_work", "agent_text", "usage", "status", "docs", "keys", "doctor", "api"} {
		if !called[tool] {
			t.Errorf("the daemon's log names no call of %s: %v", tool, called)
		}
	}
	reads := []string{
		"GET /v1/views/{name}", "GET /v1/status", "GET /v1/agents/{id}", "GET /v1/agents/{id}/conversations",
		"GET /v1/agents/{id}/events", "GET /v1/agents/{id}/work", "GET /v1/agents/{id}/transcript", "GET /v1/usage",
		"GET /v1/agents/{id}/card", "GET /v1/changes", "GET /v1/keys", "GET /v1/doctor", "GET /v1/hosts",
	}
	for r := range served {
		if !slices.Contains(reads, r) {
			t.Errorf("the daemon served attn mcp %s, which isn't a read of its tools", r)
		}
	}
	for _, r := range reads {
		if !served[r] {
			t.Errorf("the daemon's log has no %s: %v", r, served)
		}
	}
	checkLog(t, h, []string{"pwned", busy.name, asking.cwd, busy.cwd, "e2e tidy", "widget", "first answer", "E2E-TOOL-OUTPUT", "private thoughts", "E2E-ATTACHMENT", "go test", accountEmail})
}

// A claude whose auth status never answers costs GET /v1/doctor its
// signin line alone: the daemon's run of attn doctor answers within its 9
// s (and a second to start), long before the daemon would stop it, with
// every other finding, and the claude it asked is gone by then, not left
// running on its own.
func TestDoctorClaudeHangs(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAttn(t)
	h := shortHome(t)
	stopDaemonAtEnd(t, h)
	pidFile := filepath.Join(t.TempDir(), "claude.pid")
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+t.TempDir(),
		"ATTN_CLAUDE_BIN="+self,
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, nil),
		authHangsEnv+"="+pidFile,
		"GORACE=atexit_sleep_ms=0",
	)
	if out, code := attn(t, bin, env, "agents", "--plain"); code != 0 {
		t.Fatalf("attn agents --plain: exit %d\n%s", code, out)
	}

	began := time.Now()
	body := get(t, h, "/v1/doctor")
	took := time.Since(began)
	var d model.Diagnosis
	if err := json.Unmarshal(body, &d); err != nil {
		t.Fatalf("GET /v1/doctor: %v\n%s", err, body)
	}
	i := slices.IndexFunc(d.Findings, func(f model.Finding) bool { return f.Topic == "signin" })
	switch {
	case took >= 10*time.Second:
		t.Errorf("GET /v1/doctor took %s", took)
	case i < 0 || d.Findings[i].Verdict != model.VerdictWarn || !strings.Contains(d.Findings[i].Text, "didn't answer in time"):
		t.Errorf("no signin warning saying it ran out of time: %+v", d.Findings)
	case slices.ContainsFunc(d.Findings, func(f model.Finding) bool { return f.Topic == "doctor" }) || len(d.Findings) < 10:
		t.Errorf("the run lost more than its signin line: %+v", d.Findings)
	}

	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("the fake claude was never asked: %v", err)
	}
	pid, err := strconv.Atoi(string(b))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		syscall.Kill(pid, syscall.SIGKILL)
		t.Errorf("the claude attn doctor asked outlived its answer: %v", err)
	}
}

// explain calls the tools that explain attn through call: docs' contents, a
// search and a section; the chief's key, rebound in config.yaml; attn
// doctor, signed in and the exec host offline, and that host alone; and an
// operation of the API.
func explain(t *testing.T, call func(name string, args map[string]any, out any) string) {
	t.Helper()
	var contents struct{ Pages []struct{ Page string } }
	if call("docs", nil, &contents); len(contents.Pages) != 6 {
		t.Errorf("docs: %+v", contents)
	}
	var search struct {
		Search struct{ Sections []struct{ ID string } }
	}
	call("docs", map[string]any{"words": "rebind"}, &search)
	if !slices.ContainsFunc(search.Search.Sections, func(s struct{ ID string }) bool { return s.ID == "ui#rebinding" }) {
		t.Errorf("docs rebind: %+v", search)
	}
	var section struct{ Section struct{ ID, Text string } }
	if call("docs", map[string]any{"section": "ui#rebinding"}, &section); !strings.Contains(section.Section.Text, "press `r`") {
		t.Errorf("docs ui#rebinding: %+v", section)
	}
	var keys struct {
		Bindings []struct {
			Name  string
			Keys  []string
			Yours bool
		}
		Config struct{ Path string }
	}
	call("keys", map[string]any{"words": "chief staff"}, &keys)
	if b := keys.Bindings; len(b) != 1 || b[0].Name != "chief" || !b[0].Yours || !slices.Equal(b[0].Keys, []string{"K"}) || !strings.HasSuffix(keys.Config.Path, "config.yaml") {
		t.Errorf("keys chief: %+v", keys)
	}
	type finding struct{ Verdict, Topic, Text string }
	var doctor struct{ Findings []finding }
	waitForOutput(t, "attn doctor to find the host offline", func() (string, bool) {
		text := call("doctor", nil, &doctor)
		return text, slices.ContainsFunc(doctor.Findings, func(f finding) bool {
			return f.Topic == "hosts" && f.Verdict == "warn" && strings.Contains(f.Text, "nowhere offline since")
		})
	})
	if !slices.Contains(doctor.Findings, finding{"pass", "signin", "signed in (claude.ai)"}) {
		t.Errorf("doctor: %+v", doctor.Findings)
	}
	var host struct{ Findings []finding }
	call("doctor", map[string]any{"host": "nowhere"}, &host)
	if len(host.Findings) == 0 || host.Findings[0].Topic != "connection" || !strings.HasPrefix(host.Findings[0].Text, "nowhere offline since") {
		t.Errorf("doctor nowhere: %+v", host.Findings)
	}
	var api struct {
		Operation struct{ ID, Method, Path string }
	}
	if call("api", map[string]any{"operation": "act"}, &api); api.Operation.Method != http.MethodPost || api.Operation.Path != "/v1/agents/{id}/actions/{action}" {
		t.Errorf("api act: %+v", api)
	}
}

// remarshalJSON round-trips from, already decoded JSON, into to.
func remarshalJSON(from, to any) error {
	b, err := json.Marshal(from)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, to)
}
