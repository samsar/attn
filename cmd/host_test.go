package cmd

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/samsar/attn/internal/api"
	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// hostsServed is this Mac and five hosts: one offline, one connected
// (clock a little behind, a gap in its log), one refused, and two ssh
// hosts, one kept by systemd and one upgrading.
type hostsServed struct{}

func (hostsServed) For(string) (node.Node, bool) { return nil, false }

func (hostsServed) Hosts() []model.Host {
	build := func(id, machine, os, arch string, skew int64) *model.HostNode {
		return &model.HostNode{ID: id, Machine: machine, OS: os, Arch: arch, Version: "dev", Commit: "abc1234def", SkewMS: skew}
	}
	old := build("n-ba9876543210", "old", "linux", "amd64", 0)
	old.Version = "0.9.0"
	yes, no := true, false
	return []model.Host{
		{Name: model.HostLocal, Kind: model.HostKindLocal, State: model.HostConnected, Node: build("local", "test-mac", "darwin", "arm64", 0)},
		{Name: "dev", Kind: model.HostKindExec, State: model.HostOffline, Since: cliNow.Add(-time.Hour),
			Why: "ssh exited (exit status 255): ssh: connect to host dev port 22: Connection refused"},
		{Name: "box", Kind: model.HostKindExec, State: model.HostConnected, Node: build("n-0123456789ab", "box", "linux", "arm64", -1240),
			Gap: &model.HostGap{From: cliNow.Add(-2 * time.Hour), To: cliNow.Add(-time.Hour), Records: 37,
				Why: "the node's log passed its 16 MiB cap with no attn acknowledging it"}},
		{Name: "old", Kind: model.HostKindExec, State: model.HostRefused, Since: cliNow, Node: old,
			Why: "refused: old runs attn 0.9.0 (abc1234), this machine dev (abc1234): /node/v0 needs the same build"},
		{Name: "vm", Kind: model.HostKindSSH, State: model.HostConnected, Node: build("n-0123456789cd", "vm", "linux", "amd64", 0), SSH: "dev@vm.exe.xyz",
			Kept:      &model.HostKept{By: model.KeptBySystemd, Unit: "attn-node.service"},
			Tmux:      &model.HostTmux{Version: "3.4", Why: "too old for attn to start agents (3.5 or later)"},
			Harnesses: []model.HostHarness{{ID: "claude", Name: "Claude Code", Version: "2.1.322", SignedIn: &no, Hooks: true}, {ID: "opencode", Name: "OpenCode", Version: "2.6.7", SignedIn: &yes, Accounts: &model.HostAccounts{}}}},
		{Name: "pi", Kind: model.HostKindSSH, State: model.HostUpgrading, Since: cliNow, Why: "upgrading attn there", SSH: "pi", Node: old,
			Kept: &model.HostKept{By: model.KeptDetached}, Tmux: &model.HostTmux{Version: "3.8a", Starts: true, Own: "the system's 3.4 is too old"},
			Harnesses: []model.HostHarness{{ID: "claude", Name: "Claude Code", Version: "2.1.322", SignedIn: &yes, Method: "claude.ai"}, {ID: "opencode", Name: "OpenCode", Missing: true}},
			Upgrade:   &model.HostUpgrade{To: "dev (abc1234)", Step: "pushing the build", Since: cliNow}},
	}
}

// attn host list prints each host, this Mac first: how attn reaches it,
// its state, machine, system, build and clock skew, aligned; then how
// each ssh host runs, why each disconnected host is down (or what its
// upgrade is doing), and each host's last gap. --json prints it as the
// API serves it.
func TestHostList(t *testing.T) {
	n := apitest.NewNode(node.Snapshot{Health: healthy})
	s := apitest.Start(t, n, apitest.Options{Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow },
		API: func(o *api.Options) { o.Hosts = hostsServed{} }})
	t.Setenv("ATTN_HOME", s.Home)
	c := &testCLI{t: t}
	since := cliNow.Add(-time.Hour).Local().Format(time.TimeOnly)
	from := cliNow.Add(-2 * time.Hour).Local().Format(time.TimeOnly)
	want := "HOST   KIND   STATE                   MACHINE   SYSTEM        BUILD            CLOCK\n" +
		"local  local  connected               test-mac  darwin/arm64  dev (abc1234)    –\n" +
		"dev    exec   offline since " + since + "  –         –             –                –\n" +
		"box    exec   connected               box       linux/arm64   dev (abc1234)    1.2s behind\n" +
		"old    exec   refused                 old       linux/amd64   0.9.0 (abc1234)  in step\n" +
		"vm     ssh    connected               vm        linux/amd64   dev (abc1234)    in step\n" +
		"pi     ssh    upgrading               old       linux/amd64   0.9.0 (abc1234)  in step\n" +
		"\n" +
		"vm: ssh dev@vm.exe.xyz · kept by systemd (attn-node.service) · tmux 3.4 there is too old for attn to start agents (3.5 or later)\n" +
		"vm: Claude Code 2.1.322 · not signed in: attn host signin vm\n" +
		"vm: OpenCode 2.6.7 · no account connected\n" +
		"pi: ssh pi · kept detached · tmux 3.8a, attn's own: the system's 3.4 is too old\n" +
		"pi: Claude Code 2.1.322 · signed in (claude.ai)\n" +
		"pi: OpenCode · not installed\n" +
		"dev: ssh exited (exit status 255): ssh: connect to host dev port 22: Connection refused\n" +
		"old: refused: old runs attn 0.9.0 (abc1234), this machine dev (abc1234): /node/v0 needs the same build\n" +
		"pi: upgrading attn there to dev (abc1234): pushing the build\n" +
		"box: a gap from " + from + " to " + since + ", 37 records: the node's log passed its 16 MiB cap with no attn acknowledging it\n"
	if code := c.run("host", "list"); code != 0 || c.stdout.String() != want {
		t.Errorf("attn host list: exit %d\n%s\nwant\n%s\nstderr %s", code, c.stdout.String(), want, c.stderr.String())
	}
	c = &testCLI{t: t}
	var got model.Hosts
	if code := c.run("host", "list", "--json"); code != 0 || json.Unmarshal(c.stdout.Bytes(), &got) != nil || len(got.Hosts) != 6 || got.Hosts[1].Why == "" {
		t.Errorf("attn host list --json: exit %d\n%s", code, c.stdout.String())
	}
}

// A provider host's STATE is its machine's while it isn't running, for how
// long, and a line under the table says where its machine is and what it
// is, and why its provider fails; last, each machine attn made that no host
// holds, and both ways on. --json carries the machines' fields.
func TestHostListOfProviderHosts(t *testing.T) {
	fleet := &machinesFleet{hosts: []model.Host{
		{Name: "sb1", Kind: model.HostKindNone, State: model.HostOffline, Since: cliNow, Why: "sb1 is asleep since 11:00: attn host start sb1 wakes it",
			Provider: "exe", Machine: "sb1-3fa9c2", MachineState: model.MachineAsleep, MachineSince: cliNow.Add(-time.Hour), Location: "sb1-3fa9c2 (lon)",
			MachineKind: "standalone", Ours: true},
		{Name: "box", Kind: model.HostKindSSH, State: model.HostConnected, Provider: "exe", Machine: "box", MachineState: model.MachineRunning,
			Location: "box (lon)", MachineKind: "dedicated", ProviderFailing: "exe.dev unreachable"},
	}, kept: []model.KeptMachine{
		{Provider: "exe", Machine: "sb3-3fa9c2", Name: "sb3", State: model.MachineRunning, Location: "sb3-3fa9c2 (lon)", Kind: "standalone"},
		{Provider: "fx", Machine: "odd", State: model.MachineAsleep},
	}}
	s := apitest.Start(t, apitest.NewNode(node.Snapshot{Health: healthy}), apitest.Options{Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow },
		API: func(o *api.Options) { o.Hosts, o.Machines = fleet, fleet }})
	t.Setenv("ATTN_HOME", s.Home)
	c := &testCLI{t: t}
	want := "HOST   KIND   STATE      MACHINE  SYSTEM  BUILD  CLOCK\n" +
		"local  local  connected  –        –       –      –\n" +
		"sb1    none   asleep 1h  –        –       –      –\n" +
		"box    ssh    connected  –        –       –      –\n" +
		"\n" +
		"sb1: exe sb1-3fa9c2 (lon) · standalone · attn's\n" +
		"box: exe box (lon) · dedicated\n" +
		"box: exe failing: exe.dev unreachable\n" +
		"sb1: sb1 is asleep since 11:00: attn host start sb1 wakes it\n" +
		"exe keeps sb3-3fa9c2 (lon), which attn made and no host holds: attn host new sb3 exe goes on with it, or ssh exe.dev rm sb3-3fa9c2 removes it\n" +
		"fx keeps odd, which attn made and no host holds: attn host add <name> fx odd holds it, or fx's own tools remove it\n"
	if code := c.run("host", "list"); code != 0 || c.stdout.String() != want {
		t.Errorf("attn host list: exit %d\n%s\nwant\n%s%s", code, c.stdout.String(), want, c.stderr.String())
	}
	var got model.Hosts
	if code := c.run("host", "list", "--json"); code != 0 || json.Unmarshal(c.stdout.Bytes(), &got) != nil || got.Hosts[1].Location != "sb1-3fa9c2 (lon)" ||
		!got.Hosts[1].Ours || got.Hosts[2].ProviderFailing != "exe.dev unreachable" || len(got.Kept) != 2 || got.Kept[0].Name != "sb3" {
		t.Errorf("attn host list --json: exit %d\n%s", code, c.stdout.String())
	}
}
