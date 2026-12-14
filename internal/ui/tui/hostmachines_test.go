package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// someMachines is this Mac and a provider host in each state its machine
// may be in (made-up names and values): sb1 asleep an hour, attn's
// standalone VM; sb2 stopped; sb3 starting; sb4 missing; sb5 in error; sb6
// in a state attn doesn't know; box running and connected, moved onto
// exe; and fx, whose provider fails.
func someMachines() (local model.Host, hosts []model.Host) {
	local, _ = someHosts()
	at := testNow.Add(-time.Hour)
	since := at.Local().Format("15:04")
	machine := func(name string, state model.MachineState, why string) model.Host {
		return model.Host{Name: name, Kind: model.HostKindNone, State: model.HostOffline, Since: at, Why: why, Provider: "exe", Machine: name + "-3fa9c2",
			MachineState: state, MachineSince: at, Location: name + "-3fa9c2 (lon)", MachineKind: "standalone", Ours: true}
	}
	box := model.Host{Name: "box", Kind: model.HostKindSSH, State: model.HostConnected, Since: at, Home: "/home/dev", Provider: "exe", Machine: "box",
		MachineState: model.MachineRunning, MachineSince: at, Location: "box (lon)", MachineKind: "dedicated",
		Node: &model.HostNode{ID: "n-box", Machine: "box", OS: "linux", Arch: "amd64", Version: "v0.9.0", Commit: "d2d4c1f9a8b7c6d5"},
		Kept: &model.HostKept{By: model.KeptBySystemd, Unit: "attn-node.service"}, Tmux: &model.HostTmux{Version: "3.5a", Starts: true}}
	unknown := machine("sb6", model.MachineUnknown, "exe says sb6 is hibernating, which attn doesn't know; it isn't dialed")
	unknown.MachineWhy = "hibernating"
	failed := machine("sb5", model.MachineError, "exe says sb5 is in error: disk full")
	failed.MachineWhy = "disk full"
	failing := machine("fx", model.MachineRunning, "exe isn't answering (exe.dev unreachable); attn doesn't dial fx until it does")
	failing.ProviderFailing = "exe.dev unreachable"
	hosts = []model.Host{
		machine("sb1", model.MachineAsleep, "sb1 is asleep since "+since+": attn host start sb1 wakes it"),
		machine("sb2", model.MachineStopped, "sb2 is stopped since "+since+": attn host start sb2 starts it"),
		machine("sb3", model.MachineStarting, "sb3 is starting"),
		machine("sb4", model.MachineMissing, "exe lists no sb4 since "+since+": attn host forget sb4 once it's gone"),
		failed, unknown, box, failing,
	}
	return local, hosts
}

// machinesModel is Hosts at w×h holding someMachines.
func machinesModel(t *testing.T, w, h int) Model {
	t.Helper()
	m, api := viewsModel(t, w, h)
	local, hosts := someMachines()
	api.mu.Lock()
	api.local, api.hosts = &local, hosts
	api.f.Status.Claude.Version, api.f.Status.Hooks.Installed = "2.1.304", true
	api.mu.Unlock()
	m = run(t, m, m.fetchCmd())
	m.homeDir = pickerHome
	return switchBy(t, m, "3")
}

// A provider host's STATE is its machine's while it isn't running, for how
// long; LOCATION its provider and where it says the machine is; STATUS its
// provider failing, its machine missing, in error, or in a state attn
// doesn't know. Its details say whose machine it is, never how attn
// reaches it, its state as its provider says it, its idle policy, and the
// command that fixes it.
func TestHostsMachines(t *testing.T) {
	m := machinesModel(t, 240, 40)
	since := testNow.Add(-time.Hour).Local().Format("15:04")
	screen := ansi.Strip(m.View().Content)
	for _, want := range []string{
		"sb1     asleep 1h", "exe sb1-3fa9c2 (lon)",
		"sb2     stopped 1h", "sb3     starting 1h", "sb4     missing 1h", "missing: exe lists no sb4 since " + since,
		"sb5     error 1h", "in error: disk full", "sb6     unknown 1h", "exe says hibernating",
		"box     connected", "exe box (lon)", "fx      offline 1h", "provider failing: exe.dev unreachable",
	} {
		if !strings.Contains(screen, want) {
			t.Errorf("Hosts lack %q:\n%s", want, screen)
		}
	}
	for _, c := range []struct {
		host string
		want []string
		not  []string
	}{
		{"sb1", []string{"fix       u resumes it, as attn host start sb1 does", "state     asleep since " + since + ", as exe says",
			"location  exe sb1-3fa9c2 (lon) · standalone · attn's", "idle      keep: attn pauses and stops no machine by itself"}, []string{"why "}},
		{"sb2", []string{"fix       u resumes it, as attn host start sb2 does", "state     stopped since " + since + ", as exe says"}, nil},
		{"sb3", []string{"state     starting since " + since + ", as exe says"}, []string{"fix "}},
		{"sb4", []string{"why       missing: exe lists no sb4 since " + since, "fix       attn host forget sb4"}, nil},
		{"sb5", []string{"why       exe says sb5 is in error: disk full", "fix       attn doctor --host sb5"}, nil},
		{"sb6", []string{"why       exe says sb6 is hibernating, which attn doesn't know; it isn't dialed"}, nil},
		{"box", []string{"state     connected", "location  exe box (lon) · dedicated · kept by systemd (attn-node.service)", "machine   box · linux/amd64"},
			[]string{"why ", "fix "}},
		{"fx", []string{"why       exe isn't answering: exe.dev unreachable", "fix       attn doctor --host fx"}, nil},
	} {
		at := switchBy(t, onHost(t, m, c.host), "d")
		screen := ansi.Strip(at.View().Content)
		for _, want := range c.want {
			if !strings.Contains(screen, want) {
				t.Errorf("%s's details lack %q:\n%s", c.host, want, screen)
			}
		}
		for _, not := range c.not {
			if strings.Contains(screen, not) {
				t.Errorf("%s's details have %q:\n%s", c.host, not, screen)
			}
		}
		if strings.Contains(screen, ".exe.xyz") || strings.Contains(screen, "vm+") {
			t.Errorf("%s's details show a destination:\n%s", c.host, screen)
		}
	}
}

// The machine's colors: asleep and stopped faint, starting subtle, missing
// in the needs-you color, error in the error color, a failing provider in
// the error color.
func TestHostsMachineColors(t *testing.T) {
	m := machinesModel(t, 240, 40)
	for text, want := range map[string]any{
		"asleep 1h": m.pal.faint, "stopped 1h": m.pal.faint, "starting 1h": m.pal.subtle, "missing 1h": m.pal.needs, "error 1h": m.pal.errored,
		"provider failing": m.pal.errored,
	} {
		if got := styleAt(t, m, text).Fg; fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%q in %v, want %v", text, got, want)
		}
	}
}

// A machine its provider's lists don't name says so in the needs-you
// color, as config.yaml's name for it may be wrong, its details the why;
// one its provider hasn't listed yet is merely not listed yet.
func TestHostsUnlistedMachine(t *testing.T) {
	m, api := viewsModel(t, 240, 40)
	local, _ := someMachines()
	at := testNow.Add(-time.Hour)
	unlisted := model.Host{Name: "sbx", Kind: model.HostKindNone, State: model.HostOffline, Since: at, Provider: "exe", Machine: "sbx-3fa9c2",
		MachineState: model.MachineUnknown, MachineUnlisted: true,
		Why: "exe lists no sbx-3fa9c2, sbx's machine: check its name in config.yaml, or attn host remove sbx --forget once it's gone"}
	unheard := model.Host{Name: "sby", Kind: model.HostKindNone, State: model.HostOffline, Since: at, Provider: "exe", Machine: "sby-3fa9c2",
		MachineState: model.MachineUnknown, Why: "waiting for exe to say how attn reaches it"}
	api.mu.Lock()
	api.local, api.hosts = &local, []model.Host{unlisted, unheard}
	api.mu.Unlock()
	m = switchBy(t, run(t, m, m.fetchCmd()), "3")
	for text, want := range map[string]any{"exe lists no sbx-3fa9c2": m.pal.needs, "not listed yet": m.pal.subtle} {
		if got := styleAt(t, m, text).Fg; fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%q in %v, want %v", text, got, want)
		}
	}
	screen := ansi.Strip(switchBy(t, onHost(t, m, "sbx"), "d").View().Content)
	if !strings.Contains(screen, "why       exe lists no sbx-3fa9c2, sbx's machine: check its name in config.yaml") {
		t.Errorf("sbx's details lack the why:\n%s", screen)
	}
}

// Hosts with a provider host in each state, and each one's details.
func TestHostsMachinesGolden(t *testing.T) {
	m := machinesModel(t, 120, 32)
	golden(t, "hosts_machines_120x32", m)
	for _, host := range []string{"sb1", "sb4", "sb5", "box", "fx"} {
		golden(t, "hosts_machine_"+host+"_details_120x32", switchBy(t, onHost(t, m, host), "d"))
	}
}
