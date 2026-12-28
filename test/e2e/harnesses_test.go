//go:build e2e

package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
)

// config.yaml's harnesses: end to end. The daemon reads it at start, so a
// change applies at attn daemon restart; it runs the claude config.yaml
// names, though ATTN_CLAUDE_BIN still wins; attn status and doctor say
// what runs and from where; doctor warns while config.yaml disagrees with
// the daemon. The restarts ask a fake launchctl with no agent loaded.
func TestHarnessesInConfig(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	launchctl, _ := fakeLaunchctl(t)
	bin := filepath.Join(t.TempDir(), "attn")
	buildVersion(t, bin, "e2e-harnesses", launchctl)
	h := shortHome(t)
	named, other := t.TempDir(), t.TempDir()
	installVersion(t, self, named, "2.1.303")
	installVersion(t, self, other, "2.1.304")
	stopDaemonAtEnd(t, h)
	base := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+t.TempDir(),
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, nil),
		"GORACE=atexit_sleep_ms=0",
	)
	withBin := append(slices.Clone(base), "ATTN_CLAUDE_BIN="+filepath.Join(other, "claude"))
	// A home the daemon has made, for config.yaml to go in.
	if out, code := attn(t, bin, withBin, "agents", "--plain"); code != 0 {
		t.Fatalf("attn agents --plain: exit %d\n%s", code, out)
	}
	config := func(path string) {
		t.Helper()
		yaml := "harnesses:\n  default: claude\n  claude:\n    path: " + path + "\n"
		if err := os.WriteFile(h.Config(), []byte(yaml), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	config(filepath.Join(named, "claude"))

	// ATTN_CLAUDE_BIN wins over config.yaml.
	restart(t, bin, withBin)
	runs := runningClaude(t, bin, withBin)
	if runs.Path != filepath.Join(other, "claude") || runs.Version != "2.1.304" || !runs.Default {
		t.Errorf("with ATTN_CLAUDE_BIN: the daemon runs %+v", runs)
	}
	out, _ := attn(t, bin, withBin, "doctor")
	for _, want := range []string{
		"✓ harnesses    claude (Claude Code 2.1.304), the default (config.yaml); not found: OpenCode, Codex, Antigravity\n",
		"✓ claude       " + filepath.Join(other, "claude") + " (ATTN_CLAUDE_BIN); its home is ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("attn doctor with ATTN_CLAUDE_BIN: no %q in:\n%s", want, out)
		}
	}

	// Without it, config.yaml's claude, at the restart.
	restart(t, bin, base)
	runs = runningClaude(t, bin, base)
	if runs.Path != filepath.Join(named, "claude") || runs.Version != "2.1.303" {
		t.Errorf("from config.yaml: the daemon runs %+v", runs)
	}
	out, _ = attn(t, bin, base, "status")
	if !strings.Contains(out, "\nclaude     "+filepath.Join(named, "claude")+" (2.1.303) · config ") {
		t.Errorf("attn status:\n%s", out)
	}
	out, _ = attn(t, bin, base, "doctor")
	for _, want := range []string{
		"✓ harnesses    claude (Claude Code 2.1.303), the default (config.yaml); not found: OpenCode, Codex, Antigravity\n",
		"✓ claude       " + filepath.Join(named, "claude") + " (config.yaml); its home is ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("attn doctor from config.yaml: no %q in:\n%s", want, out)
		}
	}

	// config.yaml changed without a restart: doctor says so.
	config(filepath.Join(other, "claude"))
	out, _ = attn(t, bin, base, "doctor")
	if want := "! harnesses    claude (Claude Code 2.1.304), the default (config.yaml); not found: OpenCode, Codex, Antigravity; the daemon runs claude from " + filepath.Join(named, "claude") +
		", not as config.yaml says: attn daemon restart takes it\n"; !strings.Contains(out, want) {
		t.Errorf("attn doctor after config.yaml changed: no %q in:\n%s", want, out)
	}
	stopDaemon(t, bin, base, h, daemonPID(t, h))
}

func restart(t *testing.T, bin string, env []string) {
	t.Helper()
	if out, code := attn(t, bin, env, "daemon", "restart"); code != 0 {
		t.Fatalf("attn daemon restart: exit %d\n%s", code, out)
	}
}

// runningClaude is Claude's entry among the daemon's harnesses in attn
// status --json, once it has found its claude.
func runningClaude(t *testing.T, bin string, env []string) model.HarnessStatus {
	t.Helper()
	var hs model.HarnessStatus
	waitUntil(t, "the daemon to find its claude", func() bool {
		out, code := attn(t, bin, env, "status", "--json")
		var st model.Status
		if code != 0 || json.Unmarshal([]byte(out), &st) != nil || len(st.Harnesses) == 0 {
			return false
		}
		hs = st.Harnesses[0]
		return hs.Path != ""
	})
	return hs
}
