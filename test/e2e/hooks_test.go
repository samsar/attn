//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/model"
)

// TestHooks drives hooks as Claude Code runs them. attn install hooks puts
// them into a realistic settings file; a fake session runs `attn hook
// <event>` through sh with attn on PATH. Each hook's word shows at once,
// ahead of the poll, and lasts while Claude's record agrees; an unexpected
// exit needs you; doctor is happy; attn uninstall hooks restores the file
// byte for byte. Then it measures the hook's own cost.
func TestHooks(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAttn(t)
	h := shortHome(t)
	configDir := t.TempDir()
	settingsPath := filepath.Join(configDir, "settings.json")
	original, err := os.ReadFile("../../internal/adapter/claude/settings/testdata/settings.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settingsPath, original, 0o600); err != nil {
		t.Fatal(err)
	}
	stopDaemonAtEnd(t, h)

	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+self,
		"PATH="+filepath.Dir(bin)+":/usr/bin:/bin",
		// An interactive session's environment; a print session's hooks are
		// dropped.
		"CLAUDE_CODE_ENTRYPOINT=cli",
		modeEnv+"=claude",
		"GORACE=atexit_sleep_ms=0",
	)
	out, code := attn(t, bin, env, "install", "hooks")
	if code != 0 || !strings.Contains(out, "installed hooks for 11 events in "+settingsPath) {
		t.Fatalf("attn install hooks: exit %d\n%s", code, out)
	}
	installed := readSettings(t, settingsPath)
	for _, event := range []string{"SessionStart", "UserPromptSubmit", "PermissionRequest", "Notification", "PostToolUse",
		"PostToolUseFailure", "PreCompact", "Stop", "SubagentStop", "StopFailure", "SessionEnd"} {
		if !runsHook(installed, event) {
			t.Errorf("settings don't run attn hook %s", event)
		}
	}

	// A session the poll sees as busy, whose hooks the test fires. Claude's
	// record dates each status, as Claude's does.
	sess, send := startHookSession(t, self, env)
	s := session{pid: sess.Process.Pid, cwd: "/tmp/e2e/hooked", name: "hooked-name", sessionID: "00000000-0000-4000-8000-0000000000d4", status: "busy"}
	agentsFile := writeAgents(t, []session{s})
	writeRegistry(t, configDir, s, time.Now().Add(-time.Minute))
	env = append(env, agentsEnv+"="+agentsFile)
	// setStatus has Claude record s's status as of now.
	setStatus := func(status, waitingFor string) {
		s.status, s.waitingFor = status, waitingFor
		writeAgentsTo(t, agentsFile, []session{s})
		writeRegistry(t, configDir, s, time.Now())
	}
	if out, code := attn(t, bin, env, "agents", "--plain"); code != 0 || !strings.HasPrefix(out, "running\t") {
		t.Fatalf("before the hooks: exit %d\n%s", code, out)
	}
	resume := func(id string) {
		t.Helper()
		if out, code := attn(t, bin, env, "agent", "resume", id); code != 0 {
			t.Fatalf("attn agent resume: exit %d\n%s", code, out)
		}
	}

	// Its turn ends: the Stop hook says so before Claude's record does.
	send(`Stop {"session_id":"` + s.sessionID + `","hook_event_name":"Stop","last_assistant_message":"done"}`)
	if a := hookedAgent(t, bin, env); a.State != model.StateNeedsYou || a.Because != model.BecauseTurnDone || a.HeardAt.IsZero() {
		t.Errorf("after Stop: %+v", a)
	}
	// It asks to run a command, and what it wants shows.
	send(`PermissionRequest {"session_id":"` + s.sessionID + `","hook_event_name":"PermissionRequest","tool_name":"Bash","tool_input":{"command":"git push"}}`)
	a := hookedAgent(t, bin, env)
	if a.Because != model.BecauseApproval || a.Detail != "approve Bash: git push" || a.Pending == nil || a.Pending.Wants != "git push" {
		t.Errorf("after PermissionRequest: %+v", a)
	}
	// Claude shows its dialog. Tools that end meanwhile, run alongside or by
	// a background agent, don't hide it.
	setStatus("waiting", "permission prompt")
	send(`PostToolUse {"session_id":"` + s.sessionID + `","hook_event_name":"PostToolUse","tool_name":"Read","tool_response":"x"}`)
	send(`PostToolUse {"session_id":"` + s.sessionID + `","hook_event_name":"PostToolUse","agent_id":"a1","tool_name":"Grep"}`)
	if a := hookedAgent(t, bin, env); a.Because != model.BecauseApproval || a.Pending == nil || a.Pending.Wants != "git push" {
		t.Errorf("after other tools ended: %+v", a)
	}
	// You approve, and the poll shows it.
	setStatus("busy", "")
	if a := awaitAgent(t, bin, env, func(a model.Agent) bool { return a.Activity == model.ActivityRunning }); a.Activity != model.ActivityRunning || a.Pending != nil {
		t.Errorf("after you approved: %+v", a)
	}
	// A request one of your hooks settles opens no dialog: Claude's record
	// never shows the session waiting, and soon the board doesn't either.
	send(`PermissionRequest {"session_id":"` + s.sessionID + `","hook_event_name":"PermissionRequest","tool_name":"Bash","tool_input":{"command":"make test"}}`)
	if a := hookedAgent(t, bin, env); a.Detail != "approve Bash: make test" {
		t.Errorf("after a request: %+v", a)
	}
	if a := awaitAgent(t, bin, env, func(a model.Agent) bool { return a.Activity == model.ActivityRunning }); a.Activity != model.ActivityRunning || a.Pending != nil {
		t.Errorf("after a request settled without you: %+v", a)
	}

	// You park it during its own turn. A background workflow's agent ends
	// meanwhile and the turn calls its next tool: the session ran its own
	// turn throughout, so it stays parked.
	if out, code := attn(t, bin, env, "agent", "park", a.ID); code != 0 {
		t.Fatalf("attn agent park: exit %d\n%s", code, out)
	}
	send(`SubagentStop {"session_id":"` + s.sessionID + `","hook_event_name":"SubagentStop","agent_id":"w1a1","agent_type":"general-purpose",` +
		`"stop_hook_active":false,"last_assistant_message":"step done",` +
		`"background_tasks":[{"id":"w1","type":"workflow","status":"running","description":"review","name":"review"}],"session_crons":[]}`)
	send(`PostToolUse {"session_id":"` + s.sessionID + `","hook_event_name":"PostToolUse","tool_name":"Edit","tool_response":"x"}`)
	if a := hookedAgent(t, bin, env); a.Intent != model.IntentPaused || a.Activity != model.ActivityRunning {
		t.Errorf("parked in its turn, after a background agent's end and a tool call: %+v", a)
	}
	resume(a.ID)

	// Its turn ends with two background agents and a dev server still
	// running. Claude's record stays busy from before the Stop, which lists
	// them: the session works in the background.
	tasks := func(agents ...string) string {
		list := make([]string, 0, 1+len(agents))
		list = append(list, `{"id":"b1","type":"shell","status":"running","description":"dev server","command":"npm run dev"}`)
		for _, a := range agents {
			list = append(list, `{"id":"`+a+`","type":"subagent","status":"running","description":"look around","agent_type":"Explore"}`)
		}
		return `"background_tasks":[` + strings.Join(list, ",") + `],"session_crons":[]`
	}
	send(`Stop {"session_id":"` + s.sessionID + `","hook_event_name":"Stop","last_assistant_message":"started",` + tasks("a7", "a8") + `}`)
	inBackground := func(a model.Agent) bool {
		return a.State == model.StateRunning && a.Detail == "working in the background"
	}
	if a := hookedAgent(t, bin, env); !inBackground(a) {
		t.Errorf("after its turn ended with work in the background: %+v", a)
	}
	// A background agent asks to run a command: the session needs you.
	send(`PermissionRequest {"session_id":"` + s.sessionID + `","hook_event_name":"PermissionRequest","agent_id":"a7",` +
		`"tool_name":"Bash","tool_input":{"command":"go vet ./..."}}`)
	setStatus("waiting", "permission prompt")
	if a := hookedAgent(t, bin, env); a.Because != model.BecauseApproval || a.Detail != "approve Bash: go vet ./..." {
		t.Errorf("after the background agent's request: %+v", a)
	}
	// You approve: Claude records it busy again, and the next background
	// agent's end lists the other still at work.
	setStatus("busy", "")
	if a := awaitAgent(t, bin, env, func(a model.Agent) bool { return a.Activity == model.ActivityRunning }); a.Activity != model.ActivityRunning {
		t.Errorf("after you approved the background agent's request: %+v", a)
	}
	send(`SubagentStop {"session_id":"` + s.sessionID + `","hook_event_name":"SubagentStop","agent_id":"a7","agent_type":"Explore",` +
		`"stop_hook_active":false,"last_assistant_message":"found it",` + tasks("a7", "a8") + `}`)
	if a := hookedAgent(t, bin, env); !inBackground(a) {
		t.Errorf("after one background agent stopped: %+v", a)
	}
	// You park it. The other agent stops too, listing no work left. Claude's
	// record says nothing new yet, so it still works in the background, which
	// is no new turn: it stays parked.
	if out, code := attn(t, bin, env, "agent", "park", a.ID); code != 0 {
		t.Fatalf("attn agent park: exit %d\n%s", code, out)
	}
	send(`SubagentStop {"session_id":"` + s.sessionID + `","hook_event_name":"SubagentStop","agent_id":"a8","agent_type":"Explore",` +
		`"stop_hook_active":false,"last_assistant_message":"done too",` + tasks("a8") + `}`)
	if a := hookedAgent(t, bin, env); a.Intent != model.IntentPaused || a.Activity != model.ActivityRunning {
		t.Errorf("parked, after the last background agent's end: %+v", a)
	}
	resume(a.ID)
	// Claude records it idle: no turn will report back, so it needs you.
	setStatus("idle", "")
	a = awaitAgent(t, bin, env, func(a model.Agent) bool { return a.State == model.StateNeedsYou })
	if a.Because != model.BecauseTurnDone {
		t.Errorf("after its background work stopped: %+v", a)
	}

	// Its next turn ends with the dev server running in the background.
	// Claude records the session as shell after the Stop. A minute on,
	// Claude's idle prompt says the turn is done: it needs you, saying what
	// still runs, until the command ends and Claude records it idle.
	send(`UserPromptSubmit {"session_id":"` + s.sessionID + `","hook_event_name":"UserPromptSubmit","prompt":"start the dev server"}`)
	setStatus("busy", "")
	project := filepath.Join(configDir, "projects", strings.NewReplacer("/", "-", ".", "-").Replace(s.cwd))
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(project, s.sessionID+".jsonl")
	line := lineWriter{t: t, session: s.sessionID, cwd: s.cwd, from: time.Now()}
	appendLines(t, transcript,
		line.assistant(`[{"type":"tool_use","id":"toolu_d","name":"Bash","input":{"command":"npm run dev","description":"dev server","run_in_background":true}}]`),
		line.result("toolu_d", `{"stdout":"","stderr":"","backgroundTaskId":"bd0000001"}`),
	)
	send(`Stop {"session_id":"` + s.sessionID + `","hook_event_name":"Stop","last_assistant_message":"started",` + tasks() + `}`)
	writeShellRegistry(t, configDir, s)
	if a := awaitAgent(t, bin, env, func(a model.Agent) bool { return a.Detail == "1 shell" }); a.State != model.StateRunning || a.Detail != "1 shell" {
		t.Errorf("running for the dev server: %+v", a)
	}
	send(`Notification {"session_id":"` + s.sessionID + `","hook_event_name":"Notification","notification_type":"idle_prompt","message":"Claude is waiting for your input"}`)
	if a := hookedAgent(t, bin, env); a.State != model.StateNeedsYou || a.Because != model.BecauseTurnDone || a.Detail != "turn done · 1 shell running" {
		t.Errorf("after the idle prompt: %+v", a)
	}
	// Idle, Claude auto-compacts: PreCompact, its record busy meanwhile, then
	// SessionStart and a shell record again. No turn ran, so no Stop or idle
	// prompt comes: it still needs you, saying what runs.
	send(`PreCompact {"session_id":"` + s.sessionID + `","hook_event_name":"PreCompact","trigger":"auto"}`)
	setStatus("busy", "")
	if a := awaitAgent(t, bin, env, func(a model.Agent) bool { return a.Detail == "compacting" }); a.State != model.StateRunning || a.Detail != "compacting" {
		t.Errorf("compacting: %+v", a)
	}
	send(`SessionStart {"session_id":"` + s.sessionID + `","hook_event_name":"SessionStart","source":"compact"}`)
	writeShellRegistry(t, configDir, s)
	if a := awaitAgent(t, bin, env, func(a model.Agent) bool { return a.State == model.StateNeedsYou }); a.Because != model.BecauseTurnDone || a.Detail != "turn done · 1 shell running" {
		t.Errorf("once the compaction ended: %+v", a)
	}
	// The daemon restarts and heard nothing of the turn: Claude's record alone
	// says it is done with the command running, and a hook that says nothing
	// of activity (a background agent's end) leaves it so.
	if out, code := attn(t, bin, env, "daemon", "restart"); code != 0 {
		t.Fatalf("attn daemon restart: exit %d\n%s", code, out)
	}
	if a := awaitAgent(t, bin, env, func(a model.Agent) bool { return a.State == model.StateNeedsYou }); a.Because != model.BecauseTurnDone || a.Detail != "turn done · 1 shell running" {
		t.Errorf("after a daemon restart: %+v", a)
	}
	send(`SubagentStop {"session_id":"` + s.sessionID + `","hook_event_name":"SubagentStop","agent_id":"a1"}`)
	if a := hookedAgent(t, bin, env); a.State != model.StateNeedsYou || a.Detail != "turn done · 1 shell running" || a.HeardAt.IsZero() {
		t.Errorf("after a background agent's end: %+v", a)
	}
	_, ended := line.next()
	appendLines(t, transcript, line.typed("queue-operation", `"operation":"enqueue","timestamp":"`+ended+`","content":"<task-notification>\n<task-id>bd0000001</task-id>\n<status>completed</status>\n<summary>Background command \"dev server\" completed</summary>\n</task-notification>"`))
	setStatus("idle", "")
	if a := awaitAgent(t, bin, env, func(a model.Agent) bool { return a.Detail == "turn done" }); a.State != model.StateNeedsYou || a.Detail != "turn done" {
		t.Errorf("once the dev server ended: %+v", a)
	}

	out, code = attn(t, bin, env, "doctor")
	if code != 0 || !strings.Contains(out, "✓ attn         "+bin+" on your PATH is this attn") || !strings.Contains(out, "✓ events       last heard") {
		t.Errorf("attn doctor: exit %d\n%s", code, out)
	}

	// Its terminal closes: SessionEnd says so, then the process is gone.
	send(`SessionEnd {"session_id":"` + s.sessionID + `","hook_event_name":"SessionEnd","reason":"other"}`)
	sess.Process.Kill()
	sess.Wait()
	writeAgentsTo(t, agentsFile, nil)
	a = awaitAgent(t, bin, env, func(a model.Agent) bool { return a.Activity == model.ActivityEnded })
	if a.State != model.StateNeedsYou || a.Because != model.BecauseExited || a.Detail != "ended · its terminal closed, or it was stopped" {
		t.Errorf("after its terminal closed: %+v", a)
	}

	out, code = attn(t, bin, env, "uninstall", "hooks")
	if code != 0 || !strings.Contains(out, "removed attn's hooks from "+settingsPath) {
		t.Fatalf("attn uninstall hooks: exit %d\n%s", code, out)
	}
	if got, _ := os.ReadFile(settingsPath); string(got) != string(original) {
		t.Errorf("after uninstall the settings differ:\n%s", got)
	}

	measureHook(t, env)
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{s.name, s.cwd, "git push", "make test", "go vet", "npm run dev", "dev server", "look around"})
}

// TestHooksThroughTheSpool runs a hook with no daemon to take its event:
// the hook spools it, and the next daemon takes it in at its first
// observation, the agent showing it and the status counting it.
func TestHooksThroughTheSpool(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAttn(t)
	h := shortHome(t)
	configDir := t.TempDir()
	stopDaemonAtEnd(t, h)
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+self,
		"PATH="+filepath.Dir(bin)+":/usr/bin:/bin",
		"CLAUDE_CODE_ENTRYPOINT=cli",
		modeEnv+"=claude",
		"GORACE=atexit_sleep_ms=0",
	)
	sess, send := startHookSession(t, self, env)
	s := session{pid: sess.Process.Pid, cwd: "/tmp/e2e/spooled", name: "spooled-name", sessionID: "00000000-0000-4000-8000-0000000000d5", status: "busy"}
	env = append(env, agentsEnv+"="+writeAgents(t, []session{s}))
	writeRegistry(t, configDir, s, time.Now().Add(-time.Minute))
	if a := hookedAgent(t, bin, env); a.Activity != model.ActivityRunning {
		t.Fatalf("before the hook: %+v", a)
	}
	stopDaemon(t, bin, env, h, daemonPID(t, h))

	send(`Stop {"session_id":"` + s.sessionID + `","hook_event_name":"Stop","last_assistant_message":"done"}`)
	if info, err := os.Stat(h.HookSpool()); err != nil || info.Size() == 0 {
		t.Fatalf("the spool, after a hook with no daemon: %v", err)
	}
	a := awaitAgent(t, bin, env, func(a model.Agent) bool { return a.State == model.StateNeedsYou })
	if a.State != model.StateNeedsYou || a.Because != model.BecauseTurnDone || a.HeardAt.IsZero() {
		t.Errorf("after the next daemon drained the spool: %+v", a)
	}
	if out, code := attn(t, bin, env, "status"); code != 0 || !strings.Contains(out, "1 event, 1 from the spool") {
		t.Errorf("attn status: exit %d\n%s", code, out)
	}
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{s.name, s.cwd})
}

// awaitAgent returns the one agent once done holds, or after 10 s as last
// read. Reads poll again at most 2 s apart.
func awaitAgent(t *testing.T, bin string, env []string, done func(model.Agent) bool) model.Agent {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	a := hookedAgent(t, bin, env)
	for !done(a) && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
		a = hookedAgent(t, bin, env)
	}
	return a
}

// startHookSession starts a fake session that runs the hooks send hands
// it, as Claude would, waiting for each to finish.
func startHookSession(t *testing.T, self string, env []string) (*exec.Cmd, func(line string)) {
	t.Helper()
	return startHookSessionOn(t, exec.Command(self), env, nil)
}

// startHookSessionOn is startHookSession run by cmd (this test binary, or
// a fake terminal app running it), on tty when not nil, as a session in a
// tab is.
func startHookSessionOn(t *testing.T, cmd *exec.Cmd, env []string, tty *os.File) (*exec.Cmd, func(line string)) {
	t.Helper()
	return startFIFOHelper(t, cmd, env, tty, "hooks")
}

// startFIFOHelper starts cmd, this test binary, in mode (hooks or
// opencode), on tty when not nil, and returns a function that hands it a
// line and waits for its ack.
func startFIFOHelper(t *testing.T, cmd *exec.Cmd, env []string, tty *os.File, mode string) (*exec.Cmd, func(line string)) {
	t.Helper()
	dir := t.TempDir()
	fifo, acks := filepath.Join(dir, "hooks"), filepath.Join(dir, "acks")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd.Env = append(slices.Clone(env), modeEnv+"="+mode, hooksEnv+"="+fifo, acksEnv+"="+acks)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if tty != nil {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = tty, tty, tty
		cmd.SysProcAttr.Setctty = true
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	w, err := os.OpenFile(fifo, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() })
	sent := 0
	return cmd, func(line string) {
		t.Helper()
		if _, err := fmt.Fprintln(w, line); err != nil {
			t.Fatal(err)
		}
		sent++
		deadline := time.Now().Add(5 * time.Second)
		for {
			b, _ := os.ReadFile(acks)
			got := strings.Split(strings.TrimSpace(string(b)), "\n")
			if len(b) > 0 && len(got) >= sent {
				if last := got[sent-1]; !strings.HasSuffix(last, `exit=<nil> output=""`) {
					t.Errorf("the hook failed or printed: %s", last)
				}
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("the hook %q didn't finish", line)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func hookedAgent(t *testing.T, bin string, env []string) model.Agent {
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
	if len(rows) != 1 {
		t.Fatalf("%d agents on the board:\n%s", len(rows), out)
	}
	return rows[0]
}

func readSettings(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("settings aren't JSON: %v\n%s", err, b)
	}
	return v
}

// runsHook reports whether settings run attn's hook for event, by the
// absolute path install writes or an older attn's PATH command.
func runsHook(settings map[string]any, event string) bool {
	groups, _ := settings["hooks"].(map[string]any)[event].([]any)
	for _, g := range groups {
		hooks, _ := g.(map[string]any)["hooks"].([]any)
		for _, h := range hooks {
			command, _ := h.(map[string]any)["command"].(string)
			if claude.IsHookCommand(command) && strings.Contains(command, " hook "+event+" ") {
				return true
			}
		}
	}
	return false
}

// measureHook times attn's PostToolUse hook as Claude runs it, through sh,
// with a 64 KiB tool output, against the running daemon, and logs the
// spread (go test -v). The budget is 15ms at p99, and PostToolUse is async
// so Claude doesn't wait. The check is loose, to catch a slow hook, not to
// time this machine: 100ms at p99 on macOS; elsewhere, possibly emulated
// (~80ms per process start), 100ms over the cost of starting the hook,
// timed with ATTN_INTERNAL set so it hands nothing on.
func measureHook(t *testing.T, env []string) {
	t.Helper()
	input := `{"session_id":"s","hook_event_name":"PostToolUse","tool_name":"Read","tool_input":{"file_path":"/x"},"tool_response":"` +
		strings.Repeat("x", 64<<10) + `"}`
	const runs = 200
	took := timeHook(t, env, input, runs)
	started := timeHook(t, append(slices.Clone(env), "ATTN_INTERNAL=1"), input, runs)
	p := func(sorted []time.Duration, q float64) time.Duration { return sorted[int(q*float64(runs-1))] }
	t.Logf("attn hook PostToolUse, %d runs through sh: p50 %s, p90 %s, p99 %s, max %s; starting it, p99 %s",
		runs, p(took, 0.5).Round(10*time.Microsecond), p(took, 0.9).Round(10*time.Microsecond), p(took, 0.99).Round(10*time.Microsecond),
		took[runs-1].Round(10*time.Microsecond), p(started, 0.99).Round(10*time.Microsecond))
	limit := 100 * time.Millisecond
	if runtime.GOOS != "darwin" {
		limit += p(started, 0.99)
	}
	if p(took, 0.99) > limit {
		t.Errorf("attn hook takes %s at p99, starting it %s; want %s at most", p(took, 0.99), p(started, 0.99), limit)
	}
}

// timeHook runs attn's PostToolUse hook runs times through sh and returns
// each duration, shortest first.
func timeHook(t *testing.T, env []string, input string, runs int) []time.Duration {
	t.Helper()
	took := make([]time.Duration, 0, runs)
	for range runs {
		cmd := exec.Command("/bin/sh", "-c", claude.HookCommand("PostToolUse"))
		cmd.Env, cmd.Stdin = env, strings.NewReader(input)
		began := time.Now()
		if out, err := cmd.CombinedOutput(); err != nil || len(out) > 0 {
			t.Fatalf("attn hook: %v %q", err, out)
		}
		took = append(took, time.Since(began))
	}
	slices.Sort(took)
	return took
}
