//go:build e2e

package e2e

import (
	"encoding/json"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
)

// p, u and X in Hosts pause, resume and destroy the host selected, the
// board running attn host pause, start and destroy: its row goes asleep,
// connected again, then asleep once more, and, after a question that y
// alone answers, out of Hosts, config.yaml and the fake provider's
// machines, the agent attn started there ended though it slept. What can't
// be done says why: pausing a host asleep, or destroying this Mac or a
// machine attn didn't make. exe is never asked.
func TestPauseResumeAndDestroyFromHosts(t *testing.T) {
	boardOnMacOS(t)
	r := newRented(t)
	const sb1, theirs = "sb1-0a1b2c", "theirs"
	r.edit(t, func(f *rentedFile) {
		f.Machines = []rentedMachine{{sb1, model.MachineRunning, r.dial(t, "sb1"), true}, {theirs, model.MachineRunning, []string{"/usr/bin/false"}, false}}
	})
	if err := r.daemon.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.daemon.Config(), []byte("view: full\nhosts:\n  sb1:\n    provider: fake\n    machine: "+sb1+"\n  their:\n    provider: fake\n    machine: "+theirs+"\n"),
		0o600); err != nil {
		t.Fatal(err)
	}
	hostNamed(t, r.bin, r.env, "sb1", model.HostConnected)
	var res model.RunResult
	if out, code := attn(t, r.bin, r.env, "new", "--host", "sb1", "--dir", t.TempDir(), "--json"); code != 0 || json.Unmarshal([]byte(out), &res) != nil {
		t.Fatalf("attn new --host sb1: exit %d\n%s", code, out)
	}
	var agent model.Agent
	awaitRows(t, r.bin, r.env, "the agent on sb1", func(rows []model.Agent) bool {
		i := slices.IndexFunc(rows, func(a model.Agent) bool { return a.RunID == res.Run.ID })
		if i >= 0 {
			agent = rows[i]
		}
		return i >= 0
	})
	state := func() model.MachineState {
		ms := r.read(t).Machines
		if i := slices.IndexFunc(ms, func(m rentedMachine) bool { return m.ID == sb1 }); i >= 0 {
			return ms[i].State
		}
		return "gone"
	}

	b := r.openHosts(t)
	b.send(t, "X")
	b.waitFor(t, "this Mac spared", showsAll("attn can't destroy this Mac"))
	b.send(t, "j")
	b.waitFor(t, "sb1 selected, its keys", showsAll("▌ sb1 connected 1 ", "p pause", "X destroy"))
	b.send(t, "p")
	b.waitFor(t, "sb1 paused", showsAll("sb1 paused", "u resumes it", "▌ sb1 asleep ", "u resume"))
	if got := state(); got != model.MachineAsleep {
		t.Errorf("fake has sb1 %s once paused", got)
	}
	b.send(t, "p")
	b.waitFor(t, "a second pause refused", showsAll("sb1 is asleep already"))
	b.send(t, "u")
	b.waitFor(t, "sb1 resumed", showsAll("sb1 resumed: connected", "▌ sb1 connected 1 "))
	if got := state(); got != model.MachineRunning {
		t.Errorf("fake has sb1 %s once resumed", got)
	}

	b.send(t, "p")
	b.waitFor(t, "sb1 asleep again", showsAll("▌ sb1 asleep "))
	b.send(t, "X")
	asks := showsAll("Destroy a host sb1", "Destroy sb1, fake's machine "+sb1+"?", "Its agent ends, and everything on it goes", "y destroy")
	b.waitFor(t, "the question", asks)
	b.send(t, "\r")
	b.send(t, "n")
	b.waitFor(t, "the question closed", func(s string) bool { return !strings.Contains(s, "Destroy a host") })
	if got := state(); got != model.MachineAsleep {
		t.Errorf("fake has sb1 %s after Enter, then n", got)
	}
	b.send(t, "X")
	b.waitFor(t, "the question again", asks)
	b.send(t, "y")
	b.waitFor(t, "sb1 destroyed", func(s string) bool { return showsAll("sb1 destroyed")(s) && !strings.Contains(s, sb1) })
	if got := state(); got != "gone" {
		t.Errorf("fake has sb1 %s once destroyed", got)
	}
	if got := r.config(t); strings.Contains(got, "sb1") || !strings.Contains(got, "  their:\n") {
		t.Errorf("config.yaml:\n%s", got)
	}
	// Its transcript went with the machine, which exit 3 says.
	var shown model.AgentDetail
	out, code := attn(t, r.bin, r.env, "agent", "show", agent.ID, "--json")
	if code != 3 || json.NewDecoder(strings.NewReader(out)).Decode(&shown) != nil || shown.Agent.State != model.StateDropped || shown.Agent.Activity != model.ActivityEnded {
		t.Errorf("the agent on sb1 once it was destroyed: exit %d\n%s", code, out)
	}

	// The daemon, restarted, asks fake whose theirs is; until then the command
	// would be the one to refuse.
	b.waitFor(t, "their selected, not attn's", func(s string) bool {
		return showsAll("▌ their ", "p pause")(s) && !strings.Contains(oneSpace(s), "X destroy")
	})
	b.send(t, "X")
	b.waitFor(t, "a machine attn didn't make spared", showsAll("attn didn't make their's machine", "--force"))
	if n := len(r.read(t).Machines); n != 1 {
		t.Errorf("%d machines left, want theirs", n)
	}
	b.send(t, "\x03")
	if err := b.exited(t); err != nil {
		t.Errorf("the board ended: %v", err)
	}

	stopDaemon(t, r.bin, r.env, r.daemon, daemonPID(t, r.daemon))
	checkLog(t, r.daemon, append([]string{"dial-stdio", r.dir}, r.homes...))
	log, err := os.ReadFile(r.daemon.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(log), `"msg":"host destroyed"`); n != 1 || strings.Contains(string(log), `"provider":"exe"`) {
		t.Errorf("the log says %d hosts were destroyed, want 1, and exe never asked", n)
	}
}
