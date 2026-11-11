package cmd

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

// restartAPI serves the fixture board with a hosted agent at its prompt on
// a Claude older than the installed one, attn's hooks installed, and one
// of your agents on it too.
func restartAPI(t *testing.T) {
	t.Helper()
	h := withClaude(healthy, func(c *node.HarnessHealth) { c.Hooks.Installed, c.Version = true, "2.1.301" })
	runs := boardRuns()
	runs[0].Version = "2.1.300"
	hosted := hostedFixtureRun()
	hosted.Version = "2.1.300"
	startAPI(t, append(runs, hosted), h)
}

// labeled is what attn agent show's out says after label, words joined by
// single spaces.
func labeled(out, label string) string {
	for line := range strings.SplitSeq(out, "\n") {
		if f := strings.Fields(line); len(f) > 1 && f[0] == label {
			return strings.Join(f[1:], " ")
		}
	}
	return ""
}

// attn agent restart restarts a hosted agent, saving first unless
// --no-save, and says where it is; --cancel calls it off; all restarts
// every hosted agent that is behind; --json prints the operations. Daemon
// refusals and conflicting flags are errors.
func TestAgentRestart(t *testing.T) {
	restartAPI(t)
	id, yours := state.AgentID("local", "pid:5:5"), state.AgentID("local", "pid:1:1")
	c := &testCLI{t: t}

	if code := c.run("agent", "restart", id, "--no-save"); code != 0 {
		t.Fatalf("restart --no-save: exit %d: %s", code, c.stderr.String())
	}
	if want := id + "  restart on Claude 2.1.301, without saving: about to begin  design attn  (o-"; !strings.HasPrefix(c.stdout.String(), want) {
		t.Errorf("printed %q, want it to start %q", c.stdout.String(), want)
	}
	if code := c.run("agent", "show", id); code != 0 || labeled(c.stdout.String(), "claude") != "2.1.300" ||
		labeled(c.stdout.String(), "restart") != "on Claude 2.1.301, without saving: about to begin" {
		t.Errorf("show: exit %d:\n%s", code, c.stdout.String())
	}
	if code := c.run("agent", "restart", id); code != exitFailure || c.stderr.String() != "attn: restart "+id+": attn is restarting it already\n" {
		t.Errorf("a second restart: exit %d, %q", code, c.stderr.String())
	}
	if code := c.run("agent", "restart", id, "--cancel"); code != 0 || !strings.HasPrefix(c.stdout.String(), id+"  restart called off  (o-") {
		t.Errorf("--cancel: exit %d, %q, %q", code, c.stdout.String(), c.stderr.String())
	}
	if code := c.run("agent", "restart", id, "--cancel"); code != exitFailure || !strings.Contains(c.stderr.String(), "attn has no restart of it open") {
		t.Errorf("--cancel again: exit %d, %q", code, c.stderr.String())
	}
	if code := c.run("agent", "restart", yours); code != exitFailure || !strings.Contains(c.stderr.String(), "attn restarts only the agents it started") {
		t.Errorf("one of yours: exit %d, %q", code, c.stderr.String())
	}

	if code := c.run("agent", "restart", "all", "--json"); code != 0 {
		t.Fatalf("restart all: exit %d: %s", code, c.stderr.String())
	}
	var rs model.Restarts
	if err := json.Unmarshal(c.stdout.Bytes(), &rs); err != nil || len(rs.Operations) != 1 || rs.Operations[0].Agent != id || !rs.Operations[0].Save {
		t.Errorf("restart all --json: %v %+v", err, rs)
	}
	if code := c.run("agent", "restart", "all"); code != exitFailure || !strings.Contains(c.stderr.String(), "no agent attn started runs an older Claude") {
		t.Errorf("restart all with none left: exit %d, %q", code, c.stderr.String())
	}

	for _, args := range [][]string{
		{"agent", "restart", "all", "--cancel"},
		{"agent", "restart", id, "--cancel", "--no-save"},
		{"agent", "restart", "r-0123456789ab"},
	} {
		if code := c.run(args...); code != exitUsage {
			t.Errorf("%q: exit %d, %q", args, code, c.stderr.String())
		}
	}
}
