//go:build e2e

package e2e

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// TestDoneEndsHostedClaude runs hosted agents and one of yours. done on a
// hosted agent at its prompt ends its Claude: the terminal showing it says
// so and lets go, its tmux session goes, and Events says attn ended it.
// done on one that works is refused, naming --end and --keep-running, and
// drop --keep-running leaves it running. With attn's tmux killed, neither
// is resumed; u brings the ended one back in the same session. done on
// yours ends nothing (--end refused). done on the last hosted agent ends
// it and then attn's idle server. The log names no folder or conversation.
func TestDoneEndsHostedClaude(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h := shortHome(t)
	srv := tmux.New(h.Tmux(), tmux.Options{Env: os.Environ()})
	installed, err := srv.Find(t.Context())
	if err != nil {
		t.Skipf("no tmux to test with: %v", err)
	}
	bin := buildAttn(t)
	stopDaemonAtEnd(t, h)
	t.Cleanup(func() { killTmux(t, h, srv, installed) })
	configDir, hostedDir, projects := t.TempDir(), t.TempDir(), t.TempDir()
	yours := startHelper(t, self)
	mine := session{pid: yours.Process.Pid, cwd: filepath.Join(projects, "yours"), name: "e2e yours", sessionID: "00000000-0000-4000-8000-0000000000aa", status: "idle"}
	env := append(slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "TMUX=") }),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+self,
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, []session{mine}),
		hostedEnv+"="+hostedDir,
		"TERM=xterm-256color",
		"GORACE=atexit_sleep_ms=0",
	)

	names := []string{"alpha", "beta"}
	dirs, ids, sessions := map[string]string{}, map[string]string{}, map[string]string{}
	for _, name := range names {
		dirs[name] = filepath.Join(projects, name)
		if err := os.Mkdir(dirs[name], 0o700); err != nil {
			t.Fatal(err)
		}
		out, code := attn(t, bin, env, "new", dirs[name])
		ids[name], _ = startedAgent(t, out, code)
		sessions[name] = hostedAgent(t, bin, env, ids[name]).SessionID
		writeTranscript(t, configDir, session{cwd: dirs[name], sessionID: sessions[name]}, "e2e "+name)
	}
	alpha := hostedAgent(t, bin, env, ids["alpha"])

	// done on alpha at its prompt, open in a terminal: attn ends its Claude,
	// and the terminal lets go of it as on ctrl+\.
	tm := attachIn(t, bin, env, ids["alpha"])
	tm.waitFor(t, "alpha's screen", func(s string) bool { return strings.Contains(s, hostedMark) })
	if out, code := attn(t, bin, env, "agent", "done", ids["alpha"]); code != 0 || !strings.Contains(out, "; attn is ending its Claude, "+alpha.RunID+")") {
		t.Fatalf("attn agent done: exit %d\n%s", code, out)
	}
	if err := tm.exited(t); err != nil || !tm.wrote("[exited]") {
		t.Errorf("the terminal showing alpha: exited %v, said so %v; want 0, [exited]", err, tm.wrote("[exited]"))
	}
	waitUntil(t, "alpha's Claude to end", func() bool { return !alive(alpha.PID) })
	if l, err := srv.List(t.Context()); err != nil || slices.ContainsFunc(l.Sessions, func(s tmux.Session) bool { return s.ID == alpha.RunID }) {
		t.Errorf("attn's tmux after: %+v, %v; want alpha's run gone", l, err)
	}
	waitUntil(t, "alpha's events to say attn ended its Claude", func() bool {
		out, _ := attn(t, bin, env, "agent", "events", ids["alpha"])
		return strings.Contains(out, "active → done · attn ended its Claude")
	})

	// done on beta as it works is refused, naming both flags; drop
	// --keep-running leaves it running.
	if err := os.WriteFile(filepath.Join(dirs["beta"], busyName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "beta to work", func() bool { return hostedAgent(t, bin, env, ids["beta"]).Busy == "is working" })
	beta := hostedAgent(t, bin, env, ids["beta"])
	if out, code := attn(t, bin, env, "agent", "done", ids["beta"]); code != 1 || !strings.Contains(out, "is working: --end ends its Claude anyway, and --keep-running leaves it running") {
		t.Errorf("attn agent done as beta works: exit %d\n%s", code, out)
	}
	if out, code := attn(t, bin, env, "agent", "drop", ids["beta"], "--keep-running"); code != 0 || strings.Contains(out, "ending") {
		t.Errorf("attn agent drop --keep-running: exit %d\n%s", code, out)
	}
	if !alive(beta.PID) {
		t.Fatal("beta's Claude ended, left running")
	}

	// With attn's tmux killed under the daemon, beta (archived) isn't resumed,
	// nor is alpha, which ended.
	killTmux(t, h, srv, installed)
	waitUntil(t, "beta to end with the server", func() bool { return !alive(beta.PID) })
	waitUntil(t, "attn to judge beta's run", func() bool {
		agentsOf(t, bin, env)
		return logged(t, h, `"msg":"not resuming an agent attn's tmux lost","agent":"`+ids["beta"]+`"`)
	})
	for _, name := range names {
		if got := startsOf(t, dirs[name]); len(got) != 1 {
			t.Errorf("%s started %d times, want once: it was resumed", name, len(got))
		}
	}

	// u brings alpha back: its conversation resumed, the same session.
	if out, code := attn(t, bin, env, "agent", "resume", ids["alpha"]); code != 0 {
		t.Fatalf("attn agent resume: exit %d\n%s", code, out)
	}
	waitBack(t, bin, env, ids, map[string]string{"alpha": alpha.RunID}, "alpha")
	if got := startsOf(t, dirs["alpha"]); len(got) != 2 || !slices.Equal(got[1], []string{"--resume", sessions["alpha"]}) {
		t.Errorf("alpha was started with %q, want once by attn new, then --resume its conversation", got)
	}
	back := hostedAgent(t, bin, env, ids["alpha"])
	if back.SessionID != sessions["alpha"] || back.Intent != model.IntentActive {
		t.Errorf("alpha back: its conversation %v, %s", back.SessionID == sessions["alpha"], back.Intent)
	}

	// done on one of yours ends nothing: --end refused.
	mineID := hostedAgentByCwd(t, bin, env, mine.cwd)
	if out, code := attn(t, bin, env, "agent", "done", mineID, "--end"); code != 1 || !strings.Contains(out, "attn never ends a Claude it didn't start") {
		t.Errorf("attn agent done --end of one of yours: exit %d\n%s", code, out)
	}
	if out, code := attn(t, bin, env, "agent", "done", mineID); code != 0 || strings.Contains(out, "ending") || !alive(yours.Process.Pid) {
		t.Errorf("attn agent done of one of yours: exit %d, alive %v\n%s", code, alive(yours.Process.Pid), out)
	}

	// done on alpha, the last hosted agent: attn ends it, then its idle
	// server.
	if out, code := attn(t, bin, env, "agent", "done", ids["alpha"]); code != 0 || !strings.Contains(out, "attn is ending its Claude") {
		t.Fatalf("attn agent done again: exit %d\n%s", code, out)
	}
	waitUntil(t, "attn to end its tmux server", func() bool {
		agentsOf(t, bin, env)
		_, err := srv.List(t.Context())
		return err != nil
	})

	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{projects, sessions["alpha"], sessions["beta"], "e2e alpha", "e2e beta"})
}

// hostedAgentByCwd is the id of the agent attn follows in cwd.
func hostedAgentByCwd(t *testing.T, bin string, env []string, cwd string) string {
	t.Helper()
	agents := agentsOf(t, bin, env)
	i := slices.IndexFunc(agents, func(a model.Agent) bool { return a.Cwd == cwd })
	if i < 0 {
		t.Fatalf("no agent in %s", cwd)
	}
	return agents[i].ID
}
