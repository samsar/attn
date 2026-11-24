//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
)

// The ask for a star with the real binary: a fresh home with five agents
// has the board ask in its status bar, recorded at once so the daemon stops
// asking; a key other than * does what it does and the ask goes; a board
// opened again doesn't ask. * itself, which opens your browser, is the unit
// tests' (with a fake browser).
func TestStar(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAttn(t)
	h := shortHome(t)
	if err := os.WriteFile(h.Config(), []byte("view: full\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sessions := make([]session, 0, model.StarAgents)
	for i := range model.StarAgents {
		sessions = append(sessions, session{pid: startHelper(t, self).Process.Pid, cwd: fmt.Sprintf("/tmp/e2e/star%d", i), name: fmt.Sprintf("star-%d", i),
			sessionID: fmt.Sprintf("00000000-0000-4000-8000-0000000005%02d", i), status: "idle"})
	}
	stopDaemonAtEnd(t, h)
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+t.TempDir(),
		"ATTN_CLAUDE_BIN="+self,
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, sessions),
		"GORACE=atexit_sleep_ms=0",
		"TERM=xterm-256color",
	)
	if out, code := attn(t, bin, env, "agents", "--plain"); code != 0 || strings.Count(out, "\n") != len(sessions) {
		t.Fatalf("attn agents --plain: exit %d\n%s", code, out)
	}
	if !askStar(t, get(t, h, "/v1/views/board")) {
		t.Fatal("five agents in a fresh home, and the daemon doesn't say to ask")
	}

	b := startBoard(t, bin, env)
	b.waitForAgents(t, len(sessions))
	b.waitFor(t, "★ 5 agents in — if attn helps, a star helps it: github.com/samsar/attn    *  star ↗")
	waitForOutput(t, "the ask recorded", func() (string, bool) {
		body := get(t, h, "/v1/views/board")
		return string(body), !askStar(t, body)
	})
	b.send(t, "j")
	b.waitFor(t, "d  details →")
	if s := b.screen(); strings.Contains(s, "★") {
		t.Errorf("after j, the ask stayed:\n%s", s)
	}
	b.send(t, "q")
	b.wait(t)

	again := startBoard(t, bin, env)
	again.waitForAgents(t, len(sessions))
	again.waitFor(t, "d  details →")
	if s := again.screen(); strings.Contains(s, "★") {
		t.Errorf("a board opened again asks:\n%s", s)
	}
	again.send(t, "q")
	again.wait(t)

	stopDaemon(t, bin, env, h, daemonPID(t, h))
}

// askStar is a board answer's ask_star.
func askStar(t *testing.T, body []byte) bool {
	t.Helper()
	var b model.Board
	if err := json.Unmarshal(body, &b); err != nil {
		t.Fatal(err)
	}
	return b.AskStar
}
