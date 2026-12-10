//go:build e2e

package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/wire"
)

// exeBox is an sshBox whose container is exe.dev too: ssh exe.dev reaches
// a fake of its CLI there, which lists box, the container's dev, as a VM
// of its own, and reaches a VM it makes as vm1.
type exeBox struct {
	*sshBox
}

// newExeBox is the exe target's container, attn built with the attnfake
// tag and listing every second, the fake CLI built for the container and
// put there, keys for exe and vm1, and an ssh config naming exe.dev and vm1
// beside box.
func newExeBox(t *testing.T, arch string) *exeBox {
	t.Helper()
	s := newSSHBoxWith(t, "exe", arch, "")
	s.tags = "attnfake"
	s.build(t, "e2e-exe-1", "2026-12-10T10:00:00Z")
	s.env = append(s.env, "ATTN_PROVIDER_EVERY=1s")

	fake := filepath.Join(s.dir, "fakeexe")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", fake, "github.com/samsar/attn/test/linux/fakeexe")
	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the fake exe CLI: %v\n%s", err, out)
	}
	if out, err := exec.CommandContext(t.Context(), s.box.docker, "cp", fake, s.box.name+":/opt/exe/fakeexe").CombinedOutput(); err != nil {
		t.Fatalf("docker cp: %v\n%s", err, out)
	}
	s.box.run(t, "chmod", "755", "/opt/exe/fakeexe")
	pub, err := os.ReadFile(s.secrets + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	for _, user := range []string{"exe", "vm1"} {
		s.box.write(t, "/home/"+user+"/.ssh/authorized_keys", string(pub))
		s.box.run(t, "sh", "-c", "chown "+user+":"+user+" /home/"+user+"/.ssh/authorized_keys && chmod 600 /home/"+user+"/.ssh/authorized_keys")
	}
	vms := `{"vms":[{"vm_name":"box","status":"running","type":"dedicated","ssh_dest":"box","region":"e2e"}],"pool":["vm1"]}`
	s.box.write(t, "/home/exe/vms.json", vms)
	s.box.run(t, "sh", "-c", "chown exe:exe /home/exe/vms.json && chmod 600 /home/exe/vms.json")

	b, err := os.ReadFile(s.config)
	if err != nil {
		t.Fatal(err)
	}
	box := string(b)
	as := func(alias, user string) string {
		return strings.Replace(strings.Replace(box, "Host box\n", "Host "+alias+"\n", 1), "User dev", "User "+user, 1)
	}
	if err := os.WriteFile(s.config, []byte(box+as("exe.dev", "exe")+as("vm1", "vm1")), 0o600); err != nil {
		t.Fatal(err)
	}
	return &exeBox{s}
}

// calls is every command line the fake exe CLI ran, in order.
func (e *exeBox) calls(t *testing.T) []string {
	t.Helper()
	out := strings.TrimSpace(e.box.run(t, "sh", "-c", "cat /home/exe/calls.log 2>/dev/null || true"))
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

// logins counts sshd's logins of user so far.
func (e *exeBox) logins(t *testing.T, user string) int {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), e.box.docker, "logs", e.box.name).CombinedOutput()
	if err != nil {
		t.Fatalf("docker logs: %v", err)
	}
	return strings.Count(string(out), "Accepted publickey for "+user+" ")
}

// hostOf is host name as attn host list --json says it, waiting up to a
// minute for ok to hold.
func (e *exeBox) hostOf(t *testing.T, name string, ok func(model.Host) bool) model.Host {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		out, code := e.attn(t, "host", "list", "--json")
		var hosts model.Hosts
		if code != 0 || json.Unmarshal([]byte(out), &hosts) != nil {
			t.Fatalf("attn host list --json: exit %d\n%s", code, out)
		}
		i := slices.IndexFunc(hosts.Hosts, func(h model.Host) bool { return h.Name == name })
		if i >= 0 && ok(hosts.Hosts[i]) {
			return hosts.Hosts[i]
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s doesn't stand as the test waits for after a minute:\n%s", name, out)
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// connectedAs waits for name connected on node id, its machine running.
func (e *exeBox) connectedAs(t *testing.T, name, id string) model.Host {
	t.Helper()
	return e.hostOf(t, name, func(h model.Host) bool {
		return h.State == model.HostConnected && h.Node != nil && (id == "" || h.Node.ID == id) && (h.Provider == "" || h.MachineState == model.MachineRunning)
	})
}

// An sshd container standing in for exe.dev: box, added as an ssh: host,
// is moved onto exe with its node, the backup written; paused, it is
// asleep and never dialed; started, connected again on the same node; a
// rebuild upgrades it by hash through the gate. attn host new makes sb1,
// puts attn there and holds it; destroy refuses box, which attn didn't
// make, and destroys sb1. box goes back to ssh:, then forward and back
// again from the backup by hand, the same node throughout. By itself attn
// ran only ls against exe.dev, and neither log holds a destination.
func TestAnExeHost(t *testing.T) {
	arch := os.Getenv(sshLinuxEnv)
	if arch == "" {
		t.Skip("make test-ssh-linux runs it, in a container of each architecture")
	}
	e := newExeBox(t, arch)
	if out, code := e.attn(t, "host", "add", "box", "ssh", "box"); code != 0 {
		t.Fatalf("attn host add box ssh box: exit %d\n%s", code, out)
	}
	node := e.connectedAs(t, "box", "").Node.ID
	before, err := os.ReadFile(e.h.Config())
	if err != nil {
		t.Fatal(err)
	}

	out, code := e.attn(t, "host", "add", "box", "exe", "box")
	if code != 0 || !strings.Contains(out, "box: moved onto exe (box (e2e)); node "+node+" as before;") {
		t.Fatalf("the move: exit %d\n%s", code, out)
	}
	if kept, err := os.ReadFile(config.BeforeProvider(e.h.Config())); err != nil || string(kept) != string(before) {
		t.Errorf("the backup: %q, %v", kept, err)
	}
	if got, _ := os.ReadFile(e.h.Config()); !strings.Contains(string(got), "  box:\n    provider: exe\n    machine: box\n    ssh: box\n") {
		t.Errorf("config.yaml:\n%s", got)
	}
	moved := e.connectedAs(t, "box", node)
	if moved.Location != "box (e2e)" || moved.MachineKind != "dedicated" || moved.Ours || moved.SSH != "" || moved.Kind != model.HostKindSSH {
		t.Errorf("box moved: %+v", moved)
	}

	// A pause: the VM's stream is cut as a frozen VM's would be, and box
	// shows asleep, never dialed while it is.
	if out, code := e.attn(t, "host", "pause", "box"); code != 0 || !strings.Contains(out, "box: asleep since") {
		t.Fatalf("attn host pause box: exit %d\n%s", code, out)
	}
	e.box.run(t, "pkill", "-KILL", "-u", "dev", "-x", "sshd")
	e.hostOf(t, "box", func(h model.Host) bool { return h.MachineState == model.MachineAsleep && h.State == model.HostOffline })
	logins := e.logins(t, "dev")
	time.Sleep(10 * time.Second)
	if got := e.logins(t, "dev"); got != logins {
		t.Errorf("box was dialed %d times asleep", got-logins)
	}
	if out, code := e.attn(t, "host", "start", "box"); code != 0 || out != "box: running; connected\n" {
		t.Fatalf("attn host start box: exit %d\n%s", code, out)
	}
	e.connectedAs(t, "box", node)

	// A rebuild: the next command's daemon upgrades box by hash.
	e.build(t, "e2e-exe-2", "2026-12-10T11:00:00Z")
	if out, code := e.attn(t, "host", "list"); code != 0 || !strings.Contains(out, "replaced the daemon") {
		t.Errorf("after a rebuild: exit %d\n%s", code, out)
	}
	hash, err := wire.HashFile(e.linux)
	if err != nil {
		t.Fatal(err)
	}
	if upgraded := e.hostOf(t, "box", func(h model.Host) bool { return h.State == model.HostConnected && h.Node != nil && h.Node.Hash == hash }); upgraded.Node.ID != node ||
		upgraded.Node.Version != "e2e-exe-2" {
		t.Errorf("after the upgrade: %+v", upgraded.Node)
	}

	// A new machine, attn's.
	out, code = e.attn(t, "host", "new", "sb1", "exe", "--option", "standalone=true", "--hooks")
	if code != 0 || !strings.Contains(out, "sb1: exe made sb1-") || !strings.Contains(out, "sb1: added to config.yaml; restarted the daemon; sb1 connected\n") {
		t.Fatalf("attn host new sb1 exe: exit %d\n%s", code, out)
	}
	sb1 := e.connectedAs(t, "sb1", "")
	if !sb1.Ours || sb1.MachineKind != "standalone" || sb1.Node.ID == node {
		t.Errorf("sb1: %+v", sb1)
	}
	if out, code := e.attn(t, "host", "destroy", "box", "--yes"); code == 0 || !strings.Contains(out, "exe's machine box isn't one attn made") {
		t.Errorf("destroy box: exit %d\n%s", code, out)
	}
	if out, code := e.attn(t, "host", "destroy", "sb1", "--yes"); code != 0 || !strings.Contains(out, "sb1: out of config.yaml; restarted the daemon; exe's machine "+sb1.Machine+" destroyed") {
		t.Errorf("destroy sb1: exit %d\n%s", code, out)
	}

	// Back to ssh:, forward again, then back by hand from the backup.
	if out, code := e.attn(t, "host", "add", "box", "ssh", "box"); code != 0 || out != "box: back to ssh: box; node "+node+" as before\n" {
		t.Errorf("the way back: exit %d\n%s", code, out)
	}
	if out, code := e.attn(t, "host", "add", "box", "exe", "box"); code != 0 {
		t.Errorf("forward again: exit %d\n%s", code, out)
	}
	kept, err := os.ReadFile(config.BeforeProvider(e.h.Config()))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.h.Config(), kept, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, code := e.attn(t, "daemon", "restart"); code != 0 {
		t.Fatalf("attn daemon restart: exit %d\n%s", code, out)
	}
	if back := e.connectedAs(t, "box", node); back.Provider != "" || back.SSH != "box" {
		t.Errorf("box from the backup: %+v", back)
	}

	// By itself attn ran ls alone: every other call is a command's above.
	byCommand := []string{"new", "pause", "resume", "rm"}
	for _, call := range e.calls(t) {
		verb, _, _ := strings.Cut(call, " ")
		if verb != "ls" && !slices.Contains(byCommand, verb) {
			t.Errorf("exe.dev was asked %q", call)
		}
	}
	if n := countVerbs(e.calls(t)); n["pause"] != 1 || n["resume"] != 1 || n["new"] != 1 || n["rm"] != 1 {
		t.Errorf("the commands' calls: %v", n)
	}
	daemonLog, err := os.ReadFile(e.h.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"vm1", `"ssh_dest"`, "Untagged"} {
		if strings.Contains(string(daemonLog), secret) {
			t.Errorf("the daemon's log holds %q", secret)
		}
	}
	e.logsHoldNoSecrets(t)
}

// countVerbs counts the calls by their verb.
func countVerbs(calls []string) map[string]int {
	n := map[string]int{}
	for _, call := range calls {
		verb, _, _ := strings.Cut(call, " ")
		n[verb]++
	}
	return n
}
