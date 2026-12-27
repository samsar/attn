//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

// A host of a provider this build lacks is held beside two exec hosts,
// which connect and show their agents as ever. It is offline from the
// start, saying why, its provider and machine in attn host list --json,
// and attn doctor --host says why too. attn host remove --forget takes it
// out of config.yaml alone. Adding and then reconnecting lab and releasing
// ghost all leave the original connection to box intact.
func TestAHostOfAProviderThisBuildLacks(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAttn(t)
	h := shortHome(t)
	stopDaemonAtEnd(t, h)
	names := []string{"box", "lab"}
	hosts := map[string][]string{}
	sessions := make([]session, 0, len(names))
	for i, name := range names {
		there := shortHome(t)
		stopNodeAtEnd(t, there)
		s := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/" + name, name: name + "-name",
			sessionID: fmt.Sprintf("00000000-0000-4000-8000-0000000000f%d", i), status: "busy"}
		sessions = append(sessions, s)
		hosts[name] = []string{"/usr/bin/env", "ATTN_HOME=" + there.Path, "ATTN_CLAUDE_BIN=" + self, "CLAUDE_CONFIG_DIR=" + t.TempDir(),
			agentsEnv + "=" + writeAgents(t, []session{s}), bin, "node", "dial-stdio"}
	}
	env := append(os.Environ(), "ATTN_HOME="+h.Path, "CLAUDE_CONFIG_DIR="+t.TempDir(), "ATTN_CLAUDE_BIN="+self, modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, nil), "GORACE=atexit_sleep_ms=0")
	writeConfig(t, h, map[string][]string{"box": hosts["box"]})
	box := hostNamed(t, bin, env, "box", model.HostConnected)
	before := daemonPID(t, h)
	writeAll := func() {
		writeConfig(t, h, hosts)
		config, err := os.OpenFile(h.Config(), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := config.WriteString("  ghost: {provider: nosuch, machine: m1}\n"); err != nil {
			t.Fatal(err)
		}
		if err := config.Close(); err != nil {
			t.Fatal(err)
		}
	}
	writeAll()
	c := client.New(h.Socket())
	for _, name := range []string{"lab", "ghost"} {
		if err := c.HoldHost(t.Context(), name); err != nil {
			t.Fatal(err)
		}
	}
	both := func(rows []model.Agent) bool {
		return slices.ContainsFunc(rows, func(a model.Agent) bool { return a.Host == "box" && a.PID == sessions[0].pid }) &&
			slices.ContainsFunc(rows, func(a model.Agent) bool { return a.Host == "lab" && a.PID == sessions[1].pid })
	}

	awaitRows(t, bin, env, "the exec hosts' agents", both)
	hostNamed(t, bin, env, "box", model.HostConnected)
	hostNamed(t, bin, env, "lab", model.HostConnected)
	ghost := hostNamed(t, bin, env, "ghost", model.HostOffline)
	if ghost.Kind != model.HostKindNone || ghost.Why != "no provider nosuch in this build" || ghost.Provider != "nosuch" || ghost.Machine != "m1" ||
		ghost.MachineState != model.MachineUnknown || ghost.Node != nil || ghost.SSH != "" {
		t.Errorf("ghost in attn host list --json: %+v", ghost)
	}
	if out, code := attn(t, bin, env, "doctor", "--host", "ghost"); code != 1 ||
		!strings.Contains(out, "ghost offline since") || !strings.Contains(out, "ghost is nosuch's machine m1; this build has no provider nosuch\n") {
		t.Errorf("attn doctor --host ghost: exit %d\n%s", code, out)
	}

	// Move lab to a different command reaching the same node.
	hosts["lab"] = slices.Insert(hosts["lab"], 1, "ATTN_TEST_MOVED=yes")
	writeAll()
	if err := c.HoldHost(t.Context(), "lab"); err != nil {
		t.Fatal(err)
	}
	hostNamed(t, bin, env, "lab", model.HostConnected)
	awaitRows(t, bin, env, "both agents after the move", both)

	if out, code := attn(t, bin, env, "host", "remove", "ghost", "--forget", "--yes"); code != 0 ||
		out != "ghost: out of config.yaml; released the host; whatever attn put on nosuch's machine m1 stays\n" {
		t.Errorf("attn host remove ghost --forget --yes: exit %d\n%s", code, out)
	}
	if after := daemonPID(t, h); after != before {
		t.Errorf("the daemon restarted: pid %d became %d", before, after)
	}
	if now := hostNamed(t, bin, env, "box", model.HostConnected); !now.Since.Equal(box.Since) {
		t.Errorf("box reconnected: %v became %v", box.Since, now.Since)
	}
	lab := hostNamed(t, bin, env, "lab", model.HostConnected)
	if lab.Provider != "" || lab.Machine != "" || lab.MachineState != "" {
		t.Errorf("an exec host shows a provider: %+v", lab)
	}
	if out, code := attn(t, bin, env, "host", "list"); code != 0 || strings.Contains(out, "ghost") {
		t.Errorf("attn host list after the remove: exit %d\n%s", code, out)
	}
	awaitRows(t, bin, env, "the exec hosts' agents after removal", both)
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{sessions[0].name, sessions[1].name, sessions[0].cwd, sessions[1].cwd})
}
