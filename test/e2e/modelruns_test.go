//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

// The settings that had the chief run models by itself, which do nothing.
const unusedChief = "chief:\n  errands: on\n  rotate: context\n"

// noteRun writes args, a run of a fake's, in runsEnv's file, where it is set.
func noteRun(args ...string) error {
	if path := os.Getenv(runsEnv); path != "" {
		return appendLine(path, args)
	}
	return nil
}

// modelRuns is the runs noted in runsEnv's file, as env has it, that ran a
// model or would have: a claude -p but the usage check, a codex exec, and an
// app-server with settings of its own (-c), or asked for a thread or a turn. None
// noted at all fails the test.
func modelRuns(t *testing.T, env []string) []string {
	t.Helper()
	i := slices.IndexFunc(env, func(kv string) bool { return strings.HasPrefix(kv, runsEnv+"=") })
	b, err := os.ReadFile(strings.TrimPrefix(env[i], runsEnv+"="))
	if err != nil {
		t.Fatalf("the runs noted: %v", err)
	}
	var ran []string
	for line := range strings.Lines(string(b)) {
		var args []string
		if err := json.Unmarshal([]byte(line), &args); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(args, usageArgs) && slices.ContainsFunc(args, func(a string) bool {
			return slices.Contains([]string{"-p", "--print", "exec", "-c", "thread/start", "turn/start"}, a)
		}) {
			ran = append(ran, fmt.Sprintf("%q", args))
		}
	}
	return ran
}

// noModelRun fails the test if attn ran a model, over three polls more.
func noModelRun(t *testing.T, env []string) {
	t.Helper()
	time.Sleep(6 * time.Second)
	if ran := modelRuns(t, env); len(ran) != 0 {
		t.Errorf("attn ran a model %d times:\n%s", len(ran), strings.Join(ran, "\n"))
	}
}

// writeLoopingTurn gives s a turn in which one command fails the same way three
// times.
func writeLoopingTurn(t *testing.T, configDir string, s session) {
	t.Helper()
	dir := filepath.Join(configDir, "projects", strings.NewReplacer("/", "-", ".", "-").Replace(s.cwd))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var lines strings.Builder
	at := time.Now().Add(-10 * time.Minute)
	line := func(n int, typ, message string) {
		at = at.Add(time.Second)
		fmt.Fprintf(&lines, `{"parentUuid":null,"isSidechain":false,"type":%q,"uuid":"33333333-3333-4444-8555-%012d","timestamp":%q,"userType":"external","entrypoint":"cli",`+
			`"cwd":%q,"sessionId":%q,"version":"2.1.304","gitBranch":"main",%s}`+"\n", typ, n, at.UTC().Format(time.RFC3339Nano), s.cwd, s.sessionID, message)
	}
	line(1, "user", `"promptId":"p-1","message":{"role":"user","content":"e2e: make the sync safe"}`)
	for i := range 3 {
		line(2+2*i, "assistant", fmt.Sprintf(`"message":{"model":"claude-opus-5-5","id":"msg_%[1]d","type":"message","role":"assistant","content":[`+
			`{"type":"tool_use","id":"toolu_%[1]d","name":"Bash","input":{"command":"go test ./sync"}}],"stop_reason":"tool_use","usage":{"input_tokens":3,"output_tokens":20}}`, i))
		line(3+2*i, "user", fmt.Sprintf(`"message":{"role":"user","content":[{"tool_use_id":"toolu_%d","type":"tool_result","content":"--- FAIL: TestSync","is_error":true}]}`, i))
	}
	if err := os.WriteFile(filepath.Join(dir, s.sessionID+".jsonl"), []byte(lines.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

// attn runs no model as agents end their turns, fail the same way again and
// again and are opened, though config.yaml has the settings that did, which
// attn doctor says can go; it writes on none of their cards.
func TestNoModelRuns(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin, h := buildAttn(t), shortHome(t)
	if err := os.WriteFile(h.Config(), []byte(fullView+unusedChief), 0o600); err != nil {
		t.Fatal(err)
	}
	claudeDir, configDir, notes := t.TempDir(), t.TempDir(), t.TempDir()
	installVersion(t, self, claudeDir, "2.1.304")
	stopDaemonAtEnd(t, h)
	done := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/done", name: "done-name", sessionID: "00000000-0000-4000-8000-0000000e0001", status: "idle"}
	looping := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/looping", name: "looping-name", sessionID: "00000000-0000-4000-8000-0000000e0002", status: "busy"}
	writeTranscript(t, configDir, done, "done-title")
	writeRegistry(t, configDir, looping, time.Now().Add(-30*time.Minute))
	writeLoopingTurn(t, configDir, looping)
	agents := writeAgents(t, []session{done, looping})
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+filepath.Join(claudeDir, "claude"),
		modeEnv+"=claude",
		agentsEnv+"="+agents,
		runsEnv+"="+filepath.Join(notes, "runs"),
		refreshesEnv+"="+filepath.Join(notes, "refreshes"),
		"GORACE=atexit_sleep_ms=0",
	)
	if out, code := attn(t, bin, env, "agents", "--plain"); code != 0 {
		t.Fatalf("attn agents, which starts the daemon: exit %d\n%s", code, out)
	}
	c := client.New(h.Socket())
	watching(t, c)
	got := map[string]model.Agent{}
	await := func(what string, does func(done, looping model.Agent) bool) {
		t.Helper()
		waitUntil(t, what, func() bool {
			board, err := c.Board(t.Context(), "")
			if err != nil {
				t.Fatal(err)
			}
			for _, col := range board.Columns {
				for _, a := range col.Rows {
					got[a.SessionID] = a
				}
			}
			return does(got[done.sessionID], got[looping.sessionID])
		})
	}
	await("one done, one at work", func(done, looping model.Agent) bool {
		return done.Because == model.BecauseTurnDone && looping.Activity == model.ActivityRunning
	})
	looping.status = "idle"
	writeRegistry(t, configDir, looping, time.Now())
	writeAgentsTo(t, agents, []session{done, looping})
	await("both done", func(_, looping model.Agent) bool { return looping.Because == model.BecauseTurnDone })
	for _, s := range []session{done, looping} {
		if _, err := c.Act(t.Context(), got[s.sessionID].ID, model.ActionSeen, model.ActionRequest{}, client.NewIdempotencyKey()); err != nil {
			t.Fatal(err)
		}
	}
	noModelRun(t, env)
	for _, s := range []session{done, looping} {
		if card, err := c.Card(t.Context(), got[s.sessionID].ID, nil); err != nil || card.Version != 0 {
			t.Errorf("the card of %s: %+v, %v; want nothing written on it", s.name, card, err)
		}
	}
	const says = "chief: errands: and chief: rotate: in config.yaml do nothing: they can go"
	if out, _ := attn(t, bin, env, "doctor"); !strings.Contains(out, says) {
		t.Errorf("attn doctor doesn't say %q:\n%s", says, out)
	}
	stopDaemon(t, bin, env, h, daemonPID(t, h))
}

// Nor on Codex, where config.yaml has the chief there.
func TestNoModelRunsOnCodex(t *testing.T) {
	c := codexSetup(t)
	c.env = append(c.env, runsEnv+"="+filepath.Join(t.TempDir(), "runs"))
	if err := os.WriteFile(c.attnHome.Config(), []byte("harnesses:\n  codex:\n    enabled: true\nchief:\n  harness: codex\n  errands: cards\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.restart(t)
	dir := c.folder(t, "own")
	_, send := c.start(t, dir, true, "--no-daemon")
	send("open " + codexThread(1))
	c.write(t, 1, codexBegin(1, 0, dir), codexTurn, codexPrompt("e2e: make the sync safe"), codexSays("tests pass"), codexDone)
	a := c.await(t, "an agent whose turn ended", func(a map[string]model.Agent) bool { return a[codexThread(1)].Because == model.BecauseTurnDone })[codexThread(1)]
	if _, err := client.New(c.attnHome.Socket()).Act(t.Context(), a.ID, model.ActionSeen, model.ActionRequest{}, client.NewIdempotencyKey()); err != nil {
		t.Fatal(err)
	}
	noModelRun(t, c.env)
	stopDaemon(t, c.bin, c.env, c.attnHome, daemonPID(t, c.attnHome))
}
