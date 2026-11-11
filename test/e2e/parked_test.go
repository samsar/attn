//go:build e2e

package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
)

// TestParkedSession parks a session as Claude Code 2.1.292 does when you
// press ← at its prompt: the conversation continues in a background job,
// a fork listed as its own session, while the original, still live in
// its pane, is no longer listed; its registry record names the job. Before
// the record is marked, attn sees the session vanish (shown as crashed)
// and the job as a new, duplicate agent. Once the record names the job,
// the duplicate merges into the session's agent (attn.db backed up first,
// the merge logged), which continues in the job: waiting for a prompt as
// the job's state says (Claude Code 2.1.304), at the pane's tty, the
// job's hooks its own, the pane's SessionEnd ignored. With the pane
// closed, it continues in the job with no tab.
func TestParkedSession(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAttn(t)
	h := shortHome(t)
	configDir := t.TempDir()
	settings, err := os.ReadFile("../../internal/adapter/claude/settings/testdata/settings.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "settings.json"), settings, 0o600); err != nil {
		t.Fatal(err)
	}
	stopDaemonAtEnd(t, h)
	agentsFile := filepath.Join(t.TempDir(), "agents.json")
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+self,
		"PATH="+filepath.Dir(bin)+":/usr/bin:/bin",
		"CLAUDE_CODE_ENTRYPOINT=cli",
		modeEnv+"=claude",
		agentsEnv+"="+agentsFile,
		"GORACE=atexit_sleep_ms=0",
	)
	if out, code := attn(t, bin, env, "install", "hooks"); code != 0 {
		t.Fatalf("attn install hooks: exit %d\n%s", code, out)
	}

	// The session runs in its own pane, and its hooks report.
	tty := openTTY(t)
	paneProc, paneHook := startHookSessionOn(t, exec.Command(self), env, tty)
	pane := session{pid: paneProc.Process.Pid, cwd: "/tmp/e2e/parked", name: "parked-name", sessionID: "00000000-0000-4000-8000-0000000000d4", status: "idle"}
	writeRegistry(t, configDir, pane, time.Now().Add(-time.Minute))
	writeEntries(t, agentsFile, interactiveEntry(pane))
	paneHook(`Stop {"session_id":"` + pane.sessionID + `","hook_event_name":"Stop","last_assistant_message":"done"}`)
	id := boardAgent(t, bin, env, pane.name).ID

	// ← parks it, but the record doesn't say so yet.
	jobProc, jobHook := startHookSession(t, self, env)
	const jobID, forkID = "5f3e9a1c", "5f3e9a1c-0000-4000-8000-0000000000d5"
	job := map[string]any{
		"pid": jobProc.Process.Pid, "id": jobID, "cwd": pane.cwd, "kind": "background", "startedAt": time.Now().UnixMilli(),
		"sessionId": forkID, "name": pane.name, "status": "idle", "state": "blocked",
	}
	writeEntries(t, agentsFile, job)
	writeJobState(t, configDir, jobID, "send a prompt to start")
	crashed := func(a model.Agent) bool { return a.Because == model.BecauseExited }
	if a := awaitShown(t, bin, env, id, crashed); a.Detail != "ended · it crashed or was killed" {
		t.Fatalf("the shape to heal, the session's agent: %+v", a)
	}
	rows := boardRows(t, bin, env)
	if len(rows) != 2 {
		t.Fatalf("%d agents on the board, want the session's and the job's", len(rows))
	}
	dup := rows[0].ID
	if dup == id {
		dup = rows[1].ID
	}

	// The record names the job: one agent, continuing in the job, at the
	// pane's tty.
	writeParkedRegistry(t, configDir, pane, jobID)
	inJob := func(a model.Agent) bool { return a.Kind == model.KindBackground && a.Because == model.BecauseTurnDone }
	a := awaitShown(t, bin, env, id, inJob)
	if !inJob(a) || a.TTY != tty.Name() || a.SessionID != forkID {
		t.Fatalf("merged: %+v; want the job waiting for a prompt at the pane's tty %s", a, tty.Name())
	}
	if rows := boardRows(t, bin, env); len(rows) != 1 || rows[0].ID != id {
		t.Fatalf("the board %+v; want the session's agent alone", rows)
	}
	// attn.db was copied before the merge.
	if backups, err := filepath.Glob(filepath.Join(h.BackupsDir(), "attn-*-before-merge.db")); err != nil || len(backups) != 1 {
		t.Errorf("backups before the merge: %q (%v), want one", backups, err)
	}

	// The job's hooks are the agent's; the pane's SessionEnd is ignored.
	jobHook(`PermissionRequest {"session_id":"` + forkID + `","hook_event_name":"PermissionRequest","tool_name":"Bash","tool_input":{"command":"make test"}}`)
	asks := func(a model.Agent) bool { return a.Because == model.BecauseApproval }
	if a := awaitShown(t, bin, env, id, asks); !asks(a) {
		t.Errorf("after the job's permission request: %+v", a)
	}
	paneHook(`SessionEnd {"session_id":"` + pane.sessionID + `","hook_event_name":"SessionEnd","reason":"other"}`)

	// The pane closes: the agent continues in the job, on no tty.
	stopProcess(t, paneProc)
	if err := os.Remove(filepath.Join(configDir, "sessions", strconv.Itoa(pane.pid)+".json")); err != nil {
		t.Fatal(err)
	}
	paneless := func(a model.Agent) bool { return a.TTY == "" }
	if a := awaitShown(t, bin, env, id, paneless); !paneless(a) || a.Activity == model.ActivityEnded || a.Kind != model.KindBackground {
		t.Errorf("with its pane closed: %+v", a)
	}
	if rows := boardRows(t, bin, env); len(rows) != 1 || rows[0].ID != id {
		t.Errorf("the board %+v; want the session's agent alone", rows)
	}
	if out, code := attn(t, bin, env, "status"); code != 0 || strings.Contains(out, "unmatched") {
		t.Errorf("attn status: exit %d\n%s", code, out)
	}
	stopDaemon(t, bin, env, h, daemonPID(t, h))

	// The merge is logged by ids and the job's run key alone.
	checkLog(t, h, []string{pane.name, pane.cwd, pane.sessionID, forkID, "gateway.test.invalid"})
	b, err := os.ReadFile(h.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	if want := `"msg":"merged agent","from":"` + dup + `","into":"` + id + `","run":"bg:` + jobID + `"`; !strings.Contains(string(b), want) {
		t.Errorf("the daemon log lacks %s", want)
	}
}

// interactiveEntry is s as `claude agents --json` lists an interactive
// session.
func interactiveEntry(s session) map[string]any {
	return map[string]any{
		"pid": s.pid, "cwd": s.cwd, "kind": "interactive", "startedAt": time.Now().UnixMilli(),
		"sessionId": s.sessionID, "name": s.name, "status": s.status,
	}
}

// writeEntries has the fake claude list entries.
func writeEntries(t *testing.T, path string, entries ...map[string]any) {
	t.Helper()
	b, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

// writeParkedRegistry writes s's record as Claude Code 2.1.292 keeps it
// once s is parked on job.
func writeParkedRegistry(t *testing.T, configDir string, s session, job string) {
	t.Helper()
	start, err := platform.ProcStart(s.pid)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := json.Marshal(map[string]any{
		"pid": s.pid, "sessionId": s.sessionID, "cwd": s.cwd, "procStart": start.UTC().Format("Mon Jan _2 15:04:05 2006"),
		"kind": "interactive", "entrypoint": "cli", "status": "idle", "statusUpdatedAt": time.Now().UnixMilli(),
		"parkedJobId": job,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "sessions", strconv.Itoa(s.pid)+".json"), rec, 0o600); err != nil {
		t.Fatal(err)
	}
}

// writeJobState writes job's state as Claude Code 2.1.304 keeps it for a
// job blocked on needs.
func writeJobState(t *testing.T, configDir, job, needs string) {
	t.Helper()
	dir := filepath.Join(configDir, "jobs", job)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(map[string]any{
		"state": "working", "tempo": "blocked", "needs": needs, "interactiveLineage": true, "daemonShort": job,
		"providerEnv": map[string]string{"ANTHROPIC_BASE_URL": "https://gateway.test.invalid"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func boardRows(t *testing.T, bin string, env []string) []model.Agent {
	t.Helper()
	out, code := attn(t, bin, env, "agents", "--json")
	if code != 0 {
		t.Fatalf("attn agents --json: exit %d\n%s", code, out)
	}
	var board model.Board
	if err := json.Unmarshal([]byte(out), &board); err != nil {
		t.Fatal(err)
	}
	var rows []model.Agent
	for _, c := range board.Columns {
		rows = append(rows, c.Rows...)
	}
	return rows
}
