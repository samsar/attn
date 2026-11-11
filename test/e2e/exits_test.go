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

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/model"
)

// TestExitAfterThePoll ends sessions as Claude Code 2.1.289 does: it drops
// a session from its list as shutdown begins and runs SessionEnd hooks
// only after cleanup, so a poll comes between. An /exit whose SessionEnd
// arrives after that poll is done, whether from the session's own hook or
// from one whose walk no longer reaches it; a session that vanishes
// without SessionEnd needs you; a SessionEnd too late is counted, never
// dropped unseen.
func TestExitAfterThePoll(t *testing.T) {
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
	if out, code := attn(t, bin, env, "install", "hooks"); code != 0 {
		t.Fatalf("attn install hooks: exit %d\n%s", code, out)
	}

	// Three idle sessions whose hooks report: one you exit, one you exit whose
	// process is gone by the time its hook looks, and one that crashes.
	names := []string{"exited", "orphaned", "crashed"}
	sessions := make([]session, len(names))
	procs := make([]*exec.Cmd, len(names))
	sends := make([]func(string), len(names))
	for i, name := range names {
		procs[i], sends[i] = startHookSession(t, self, env)
		sessions[i] = session{pid: procs[i].Process.Pid, cwd: "/tmp/e2e/" + name, name: name + "-name",
			sessionID: "00000000-0000-4000-8000-00000000e00" + strconv.Itoa(i), status: "idle"}
		writeRegistry(t, configDir, sessions[i], time.Now().Add(-time.Minute))
	}
	agentsFile := writeAgents(t, sessions)
	env = append(env, agentsEnv+"="+agentsFile)
	ids := make([]string, len(names))
	for i, s := range sessions {
		sends[i](`Stop {"session_id":"` + s.sessionID + `","hook_event_name":"Stop","last_assistant_message":"done"}`)
		ids[i] = boardAgent(t, bin, env, s.name).ID
	}
	sessionEnd := func(s session) string {
		return `{"session_id":"` + s.sessionID + `","hook_event_name":"SessionEnd","reason":"prompt_input_exit"}`
	}

	// Their shutdowns begin: Claude lists none of them, and a poll sees it.
	// They stay on the board as they were while attn waits to learn how each
	// ended.
	writeAgentsTo(t, agentsFile, nil)
	for _, s := range sessions {
		if err := os.Remove(filepath.Join(configDir, "sessions", strconv.Itoa(s.pid)+".json")); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(2500 * time.Millisecond) // past the 2 s a poll stays fresh, so the next read polls anew
	for i, s := range sessions {
		if a := boardAgent(t, bin, env, s.name); a.Because != model.BecauseTurnDone {
			t.Errorf("%s, off Claude's list: %+v", names[i], a)
		}
	}

	// The first runs its SessionEnd hook from its own process.
	sends[0]("SessionEnd " + sessionEnd(sessions[0]))
	if a := awaitShown(t, bin, env, ids[0], func(a model.Agent) bool { return a.State == model.StateDone }); a.State != model.StateDone {
		t.Errorf("exited after the poll: %+v", a)
	}

	// The second's process is gone when its hook looks: the hook's walk
	// reaches launchd, not Claude, and its session id says whose it is.
	stopProcess(t, procs[1])
	orphanHook(t, env, claude.HookSessionEnd, sessionEnd(sessions[1]))
	if a := awaitShown(t, bin, env, ids[1], func(a model.Agent) bool { return a.State == model.StateDone }); a.State != model.StateDone {
		t.Errorf("exited, its hook's parent gone: %+v", a)
	}

	// The third vanished without a SessionEnd: it crashed.
	stopProcess(t, procs[2])
	crashed := func(a model.Agent) bool { return a.Because == model.BecauseExited }
	if a := awaitShown(t, bin, env, ids[2], crashed); a.State != model.StateNeedsYou || a.Detail != "ended · it crashed or was killed" {
		t.Errorf("crashed: %+v", a)
	}
	// A SessionEnd after that is lost, and attn status says so.
	orphanHook(t, env, claude.HookSessionEnd, sessionEnd(sessions[2]))
	deadline := time.Now().Add(5 * time.Second)
	for {
		out, code := attn(t, bin, env, "status")
		if code == 0 && strings.Contains(out, "1 unmatched: 1 after its session ended") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("attn status: exit %d\n%s", code, out)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if a := awaitShown(t, bin, env, ids[2], crashed); a.Detail != "ended · it crashed or was killed" {
		t.Errorf("after its late SessionEnd: %+v", a)
	}
	stopDaemon(t, bin, env, h, daemonPID(t, h))
}

// boardAgent is the agent named name on the board.
func boardAgent(t *testing.T, bin string, env []string, name string) model.Agent {
	t.Helper()
	out, code := attn(t, bin, env, "agents", "--json")
	if code != 0 {
		t.Fatalf("attn agents --json: exit %d\n%s", code, out)
	}
	var board model.Board
	if err := json.Unmarshal([]byte(out), &board); err != nil {
		t.Fatal(err)
	}
	for _, c := range board.Columns {
		for _, a := range c.Rows {
			if strings.HasPrefix(a.Title, name) {
				return a
			}
		}
	}
	t.Fatalf("no agent %s on the board:\n%s", name, out)
	return model.Agent{}
}

// awaitShown returns agent id from attn agent show once done holds, or
// after 15 s as last read.
func awaitShown(t *testing.T, bin string, env []string, id string, done func(model.Agent) bool) model.Agent {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		out, code := attn(t, bin, env, "agent", "show", id, "--json")
		if code != 0 && code != 3 {
			t.Fatalf("attn agent show: exit %d\n%s", code, out)
		}
		var d model.AgentDetail
		if err := json.Unmarshal([]byte(out), &d); err != nil {
			t.Fatal(err)
		}
		if done(d.Agent) || time.Now().After(deadline) {
			return d.Agent
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// stopProcess kills a fake session and waits until it has gone.
func stopProcess(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
}

// orphanHook runs attn's hook for event as a shell whose parent has exited
// would, so the hook's walk reaches launchd, never a Claude. It waits
// until the hook has run.
func orphanHook(t *testing.T, env []string, event, input string) {
	t.Helper()
	dir := t.TempDir()
	in, ran := filepath.Join(dir, "input.json"), filepath.Join(dir, "ran")
	if err := os.WriteFile(in, []byte(input), 0o600); err != nil {
		t.Fatal(err)
	}
	// The outer shell exits at once, leaving the subshell to launchd before it
	// runs the hook.
	script := `( sleep 0.2; ` + claude.HookCommand(event) + `; : >"$2" ) <"$1" >/dev/null 2>&1 & exit 0`
	cmd := exec.Command("/bin/sh", "-c", script, "sh", in, ran)
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the orphaned hook: %v\n%s", err, out)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(ran); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the orphaned hook didn't run")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
