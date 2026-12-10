package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/provider"
	"github.com/samsar/attn/internal/provider/providertest"
)

// A host of a provider this build lacks is held alone, offline from the
// start and never dialed: kind none, its provider and machine shown, its
// machine unknown, saying why, and its agents unknown, not answering, so
// none ends; its ssh: override, which may hold a credential, is neither
// shown nor logged. The ssh and exec hosts beside it are held as before,
// and the daemon says what providers: holds.
func TestWithAProviderThisBuildLacks(t *testing.T) {
	const planted = "0123456789abcdef0123456789abcdef01234567" // a credential, made up
	h := shortHome(t)
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	config := "providers:\n  hands_off: false\n  exe: {}\nhosts:\n  vm:\n    ssh: dev@vm.example\n  lab:\n    exec: [/usr/bin/false]\n" +
		"  ghost:\n    provider: nosuch\n    machine: m1\n    ssh: " + planted + "@ssh.example\n"
	synctest.Test(t, func(t *testing.T) {
		logs := &lockedBuffer{}
		served, hosts, n := withHostsIn(t, h, config, followed{"ghost"}, logs)
		if served == n {
			t.Fatal("the hosts aren't held")
		}
		ctx, cancel := context.WithCancel(t.Context())
		ran := make(chan struct{})
		go func() {
			defer close(ran)
			_ = served.Run(ctx)
		}()
		synctest.Wait()
		list := hosts.Hosts()
		if len(list) != 4 || list[1].Name != "vm" || list[1].Kind != model.HostKindSSH || list[1].SSH != "dev@vm.example" || list[1].Provider != "" ||
			list[2].Name != "lab" || list[2].Kind != model.HostKindExec || list[2].Provider != "" {
			t.Fatalf("hosts %+v", list)
		}
		ghost := list[3]
		want := model.Host{Name: "ghost", Kind: model.HostKindNone, State: model.HostOffline, Since: ghost.Since, Why: "no provider nosuch in this build",
			Provider: "nosuch", Machine: "m1", MachineState: model.MachineUnknown}
		if ghost.Node != nil || ghost.Kept != nil || !hostsEqual(ghost, want) {
			t.Errorf("ghost %+v\nwant %+v", ghost, want)
		}
		answer, err := json.Marshal(model.Hosts{Hosts: list})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(answer), planted) || strings.Contains(logs.String(), planted) {
			t.Errorf("the override's token is served or logged:\n%s\n%s", answer, logs)
		}
		if !strings.Contains(logs.String(), `"msg":"providers read","hands_off":false,"blocks":["exe"],"lacking":["nosuch"]`) {
			t.Errorf("log %s", logs)
		}
		snap := served.Snapshot()
		if i := slices.IndexFunc(snap.Hosts, func(h node.Host) bool { return h.Name == "ghost" }); i < 0 || snap.Hosts[i].Answering ||
			snap.Hosts[i].Why != "no provider nosuch in this build" {
			t.Errorf("the snapshot's hosts %+v, want ghost not answering", snap.Hosts)
		}
		cancel()
		<-ran
	})
}

// The daemon's start asks no provider anything: a host of a provider built
// in is held offline, kind none, saying it waits for its provider, which
// is never asked, however long it would take to answer; a static host is
// held by the reach the set resolved as it was built. No provider call is
// logged, even at debug.
func TestNoProviderOnTheStartPath(t *testing.T) {
	h := shortHome(t)
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.Config(), []byte("hosts:\n  lab:\n    exec: [/usr/bin/false]\n  sb:\n    provider: fake\n    machine: m1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := &providertest.Fake{
		About:   provider.Info{Name: "fake"},
		Reaches: map[string]provider.Reach{"m1": {Exec: &provider.ExecReach{Dial: []string{"/usr/bin/false"}}}},
		Faults: map[provider.Verb]providertest.Fault{
			provider.VerbInfo: {Hang: true}, provider.VerbList: {Hang: true}, provider.VerbReach: {Hang: true},
		},
	}
	synctest.Test(t, func(t *testing.T) {
		logs := &lockedBuffer{}
		start := time.Now()
		served, hosts, _, err := withProviders(t.Context(), newGatedNode(), Options{Home: h, Executable: model.Executable{Path: os.Args[0]}}, followed(nil),
			start, testLogger(t, logs), func(string) provider.Registry { return provider.Registry{"fake": fake} })
		if err != nil {
			t.Fatal(err)
		}
		if took := time.Since(start); took != 0 {
			t.Errorf("the start took %s", took)
		}
		if list := hosts.Hosts(); len(list) != 3 || list[1].Name != "lab" || list[1].Kind != model.HostKindExec || list[2].Name != "sb" {
			t.Fatalf("hosts %+v", list)
		}
		ctx, cancel := context.WithCancel(t.Context())
		ran := make(chan struct{})
		go func() {
			defer close(ran)
			_ = served.Run(ctx)
		}()
		synctest.Wait()
		sb := hosts.Hosts()[2]
		want := model.Host{Name: "sb", Kind: model.HostKindNone, State: model.HostOffline, Since: sb.Since, Why: "waiting for fake to say how attn reaches it",
			Provider: "fake", Machine: "m1", MachineState: model.MachineUnknown}
		if !hostsEqual(sb, want) {
			t.Errorf("sb %+v\nwant %+v", sb, want)
		}
		if asked := fake.Asked(); len(asked) != 0 {
			t.Errorf("the start asked the provider %q", asked)
		}
		if strings.Contains(logs.String(), `"provider call"`) {
			t.Errorf("a provider was called:\n%s", logs)
		}
		cancel()
		<-ran
	})
}

// While hosts: can't be read (here, a provider: without its machine:), its
// placeholders show no provider, as before; a problem in hosts: never
// spoils providers:, which is read as it says (hands_off false here).
func TestPlaceholdersNameNoProvider(t *testing.T) {
	h := shortHome(t)
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	logs := &lockedBuffer{}
	_, hosts, _ := withHostsIn(t, h, "providers:\n  hands_off: false\nhosts:\n  ghost: {provider: nosuch}\n", followed{"ghost"}, logs)
	list := hosts.Hosts()
	if len(list) != 2 || list[1].Name != "ghost" || list[1].Kind != model.HostKindExec || list[1].Provider != "" || list[1].Machine != "" ||
		list[1].MachineState != "" {
		t.Errorf("hosts %+v", list)
	}
	if !strings.Contains(logs.String(), `"msg":"providers read","hands_off":false,"blocks":null,"lacking":null`) {
		t.Errorf("log %s", logs)
	}
}

// hostsEqual compares the fields a host held offline has.
func hostsEqual(a, b model.Host) bool {
	a.Node, a.Gap, a.Kept, a.Tmux, a.Upgrade, a.Harnesses = nil, nil, nil, nil, nil, nil
	x, errX := json.Marshal(a)
	y, errY := json.Marshal(b)
	return errX == nil && errY == nil && string(x) == string(y)
}
