//go:build e2e

package e2e

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/client"
)

// Usage end to end: the daemon reads Claude's cache from a throwaway
// CLAUDE_CONFIG_DIR's global config, dated by Claude's fetch, and has the
// fake claude refresh it exactly once a board watches.
func TestUsage(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAttn(t)
	h := shortHome(t)
	configDir := t.TempDir()
	refreshes := filepath.Join(t.TempDir(), "refreshes")
	stopDaemonAtEnd(t, h)
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+self,
		"ATTN_LOG_LEVEL=debug",
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, nil),
		refreshesEnv+"="+refreshes,
		"GORACE=atexit_sleep_ms=0",
	)
	if err := writeGlobalConfig(configDir, time.Now().Add(-time.Hour), 8, 80.4); err != nil {
		t.Fatal(err)
	}
	// Named in config.yaml, Claude may ask Anthropic with no hooks of attn's in it.
	if err := os.WriteFile(h.Config(), []byte(fullView+"harnesses:\n  claude:\n    path: "+self+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	out, code := attn(t, bin, env, "usage")
	if code != 0 || !strings.Contains(out, "5h      8% used · resets ") || !strings.Contains(out, "7d      80% used · resets ") || !strings.Contains(out, "as of   1h ago\n") {
		t.Fatalf("attn usage: exit %d\n%s", code, out)
	}
	if _, err := os.Stat(refreshes); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refreshed with no board open: %v", err)
	}

	// A board opens: the daemon has claude fetch the usage anew.
	stream, err := client.New(h.Socket()).Watch(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(out, "5h      12% used") && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
		out, _ = attn(t, bin, env, "usage")
	}
	if !strings.Contains(out, "5h      12% used") || !strings.Contains(out, "7d      81% used") || !regexp.MustCompile(`\nas of   \d+s ago\n`).MatchString(out) {
		t.Fatalf("after the refresh:\n%s", out)
	}
	out, code = attn(t, bin, env, "status")
	file := filepath.Join(configDir, ".claude.json")
	if code != 0 || !regexp.MustCompile(`\nusage +cached in `+regexp.QuoteMeta(file)+`, fetched \d+s ago · refreshed \d+s ago\n`).MatchString(out) {
		t.Errorf("attn status: exit %d\n%s", code, out)
	}

	// Polls every 2 s while the board watches, and one refresh.
	time.Sleep(5 * time.Second)
	if b, err := os.ReadFile(refreshes); err != nil || string(b) != "/usage\n" {
		t.Errorf("refreshes %q, %v; want one", b, err)
	}
	stream.Close()
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{fakeAccountUUID, fakeEmail})
}
