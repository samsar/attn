//go:build e2e

package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
)

// An agent's background work with the real binary, from a made-up
// transcript shaped as Claude Code 2.1.295 writes it. A session whose own
// turn is over (Claude's record says shell) started a subagent, a shell
// command and a claude --bg job; the job sits under it, not on the board.
// With no hooks, the card reads turn done plus what still runs. The
// Background tab lists the work, Enter opens the subagent's transcript,
// and its end, appended meanwhile, shows above it and then on the tab.
// attn agent work and log --item read the same; the daemon's log holds
// none of it.
func TestBackgroundWork(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAttn(t)
	h := shortHome(t)
	configDir := t.TempDir()
	s := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/echo", name: "echo-name", sessionID: "00000000-0000-4000-8000-0000000000e5", status: "busy"}
	const agentID, jobID = "a0e2e0e2e0e2e0001", "7c0ffee1"
	jobSession := jobID + "-0000-4000-8000-0000000000e6"
	jobPID := startHelper(t, self).Process.Pid
	agentsFile := filepath.Join(t.TempDir(), "agents.json")
	writeEntries(t, agentsFile, interactiveEntry(s), map[string]any{
		"pid": jobPID, "id": jobID, "cwd": s.cwd, "kind": "background", "startedAt": time.Now().UnixMilli(),
		"sessionId": jobSession, "name": "the e2e job", "status": "busy", "state": "working",
	})
	writeShellRegistry(t, configDir, s)

	project := filepath.Join(configDir, "projects", strings.NewReplacer("/", "-", ".", "-").Replace(s.cwd))
	path := filepath.Join(project, s.sessionID+".jsonl")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	// Written as the session runs, after its process began.
	line := lineWriter{t: t, session: s.sessionID, cwd: s.cwd, from: time.Now()}
	appendLines(t, path,
		line.user(`"survey the e2e tests"`),
		line.assistant(`[{"type":"tool_use","id":"toolu_a","name":"Agent","input":{"description":"Survey the e2e tests","subagent_type":"Explore","prompt":"e2e subagent prompt","run_in_background":"true"}}]`),
		line.result("toolu_a", `{"isAsync":true,"status":"async_launched","agentId":"`+agentID+`"}`),
		line.assistant(`[{"type":"tool_use","id":"toolu_s","name":"Bash","input":{"command":"go test ./e2e/...","description":"Run the e2e tests","run_in_background":true}}]`),
		line.result("toolu_s", `{"stdout":"","stderr":"","backgroundTaskId":"be2e00001"}`),
		line.assistant(`[{"type":"tool_use","id":"toolu_j","name":"Bash","input":{"command":"claude --bg \"triage the e2e flake\"","description":"Start a session"}}]`),
		line.result("toolu_j", `{"stdout":"backgrounded · `+jobID+` · triage the e2e flake","stderr":""}`),
	)
	sidechain := filepath.Join(project, s.sessionID, "subagents", "agent-"+agentID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(sidechain), 0o700); err != nil {
		t.Fatal(err)
	}
	appendLines(t, sidechain,
		`{"parentUuid":null,"isSidechain":true,"agentId":"`+agentID+`","type":"user","message":{"role":"user","content":"e2e subagent prompt"},"timestamp":"2026-10-08T10:00:00.000Z"}`+"\n",
		`{"parentUuid":null,"isSidechain":true,"agentId":"`+agentID+`","message":{"model":"claude-opus-5-5","role":"assistant","content":[{"type":"text","text":"e2e subagent words"}]},"type":"assistant","timestamp":"2026-10-08T10:00:01.000Z"}`+"\n",
	)
	stopDaemonAtEnd(t, h)
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+self,
		modeEnv+"=claude",
		agentsEnv+"="+agentsFile,
		"GORACE=atexit_sleep_ms=0",
		"TERM=xterm-256color",
	)

	// One agent on the board, the job under it, the card in words.
	words := "turn done · 1 subagent · 1 shell · 1 job running"
	var id string
	waitForOutput(t, "the card's words", func() (string, bool) {
		rows := boardRows(t, bin, env)
		if len(rows) != 1 {
			return strconv.Itoa(len(rows)) + " agents on the board", false
		}
		id = rows[0].ID
		return rows[0].Detail, rows[0].Detail == words
	})
	out, code := attn(t, bin, env, "agent", "work", id, "--json")
	var w model.Work
	if err := json.Unmarshal([]byte(out), &w); code != 0 || err != nil || len(w.Items) != 3 {
		t.Fatalf("attn agent work --json: exit %d, %v\n%s", code, err, out)
	}
	if job := w.Items[0]; job.Kind != model.WorkJob || job.Status != model.WorkRunning || job.Agent == "" || job.Agent == id {
		t.Errorf("the job: %+v", job)
	}

	b := startBoard(t, bin, env)
	b.waitForAgents(t, 1)
	b.waitFor(t, "turn done · 1 su…    –") // the card cuts the rest, beside its context
	b.waitFor(t, "ctrl+z  show less")
	b.send(t, "d") // in Needs you, the first column
	b.waitFor(t, "5 Background")
	b.send(t, "5")
	b.waitFor(t, "Survey the e2e tests")
	b.waitFor(t, "Run the e2e tests")
	b.waitFor(t, "3 running · 3 in all")
	b.send(t, "G")
	b.send(t, "\r")
	b.waitFor(t, "e2e subagent words")
	b.waitFor(t, "subagent Survey the e2e tests")
	b.waitFor(t, "Survey the e2e tests · running for")

	// The subagent ends while its transcript is open.
	appendLines(t, path, `{"type":"queue-operation","operation":"enqueue","timestamp":"2026-10-08T10:05:00.000Z","sessionId":"`+s.sessionID+`","content":"<task-notification>\n<task-id>`+agentID+`</task-id>\n<status>completed</status>\n<summary>Agent \"Survey the e2e tests\" finished</summary>\n</task-notification>"}`+"\n")
	b.waitFor(t, "Survey the e2e tests · finished · ran")
	b.send(t, "\x1b")
	b.waitFor(t, "✓ finished")
	b.waitFor(t, "2 running · 3 in all")
	b.send(t, "\x1b")
	b.waitForAgents(t, 1)
	b.send(t, "\x03")
	b.wait(t)

	out, code = attn(t, bin, env, "agent", "log", id, "--item", agentID)
	if code != 0 || out != "> e2e subagent prompt\n⏺ e2e subagent words\n" {
		t.Errorf("attn agent log --item: exit %d\n%s", code, out)
	}
	out, code = attn(t, bin, env, "agent", "work", id)
	if code != 0 || !strings.Contains(out, "✓ finished  subagent") || !strings.Contains(out, "running: 1 shell · 1 job") {
		t.Errorf("attn agent work: exit %d\n%s", code, out)
	}
	out, code = attn(t, bin, env, "--snapshot", "120x30", "--snapshot-agent", id, "--snapshot-tab", "background")
	if code != 0 || !strings.Contains(out, "Survey the e2e tests") {
		t.Errorf("the Background tab's snapshot: exit %d\n%s", code, out)
	}

	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{s.name, s.cwd, "e2e tests", "e2e subagent", "go test", "triage", "the e2e job"})
}

// writeShellRegistry writes s's session registry record as Claude does
// for a session whose own turn is over but whose background work runs:
// status shell.
func writeShellRegistry(t *testing.T, configDir string, s session) {
	t.Helper()
	start, err := platform.ProcStart(s.pid)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := json.Marshal(map[string]any{
		"pid": s.pid, "sessionId": s.sessionID, "cwd": s.cwd, "procStart": start.UTC().Format("Mon Jan _2 15:04:05 2006"),
		"kind": "interactive", "entrypoint": "cli", "status": "shell", "statusUpdatedAt": time.Now().UnixMilli(),
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(configDir, "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(s.pid)+".json"), rec, 0o600); err != nil {
		t.Fatal(err)
	}
}

// result is a tool's result with the result's record beside it.
func (l *lineWriter) result(callID, record string) string {
	uuid, at := l.next()
	return `{"parentUuid":null,"isSidechain":false,"promptId":"p-1","type":"user","message":{"role":"user","content":[{"tool_use_id":"` + callID +
		`","type":"tool_result","content":"ok"}]},"uuid":"` + uuid + `","timestamp":"` + at + `","toolUseResult":` + record +
		`,"cwd":"` + l.cwd + `","sessionId":"` + l.session + `","version":"2.1.295"}` + "\n"
}
