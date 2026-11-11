//go:build e2e

package e2e

import (
	"os"
	"strings"
	"testing"
)

// The board's search with the real binary: / narrows the board to what
// the daemon matches as you type in the status bar, each column counting
// its matches. The keys a Mac sends move the cursor by word (option+left,
// Esc b as iTerm2 sends it) and delete forward (fn+delete); Enter keeps
// the search at the location bar's left, and Esc clears it.
func TestSearchTheBoard(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAttn(t)
	h := shortHome(t)
	alpha := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/alpha", name: "alpha-name", sessionID: "00000000-0000-4000-8000-0000000000a1", status: "idle"}
	beta := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/beta", name: "beta-name", sessionID: "00000000-0000-4000-8000-0000000000b1", status: "busy"}
	agentsFile := writeAgents(t, []session{alpha, beta})
	stopDaemonAtEnd(t, h)
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+t.TempDir(),
		"ATTN_CLAUDE_BIN="+self,
		modeEnv+"=claude",
		agentsEnv+"="+agentsFile,
		"GORACE=atexit_sleep_ms=0",
		"TERM=xterm-256color",
	)
	if out, code := attn(t, bin, env, "agents", "--plain"); code != 0 || strings.Count(out, "\n") != 2 {
		t.Fatalf("attn agents: exit %d\n%s", code, out)
	}

	b := startBoard(t, bin, env)
	b.waitForAgents(t, 2)
	b.send(t, "/beta")
	b.waitFor(t, "1 of 2 match")
	b.waitFor(t, "/beta")
	if s := b.screen(); !strings.Contains(s, "0 of 1") || !strings.Contains(s, "1 of 1") || !strings.Contains(s, "no matches") || !strings.Contains(s, beta.name) || strings.Contains(s, alpha.name) {
		t.Errorf("searching for beta:\n%s", s)
	}
	// Option+← to the word's start (the block cursor shows where the deletes
	// land), then delete forward four times.
	b.send(t, "\x1bb")
	b.send(t, strings.Repeat("\x1b[3~", 4))
	b.waitForAgents(t, 2)
	b.send(t, "alpha\r")
	b.waitFor(t, "/alpha · 1 of 2 match")
	if s := b.screen(); !strings.Contains(s, "1 of 2 match") || !strings.Contains(s, alpha.name) || strings.Contains(s, beta.name) {
		t.Errorf("searching for alpha:\n%s", s)
	}
	b.send(t, "\x1b")
	b.waitForAgents(t, 2)
	b.send(t, "\x03")
	b.wait(t)

	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{alpha.name, beta.name, alpha.cwd, beta.cwd})
}
