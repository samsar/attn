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

// hostsServed is this Mac and three hosts: one offline, one connected
// (clock a little behind, a gap in its log), one refused.
type hostsServed struct{}

func (hostsServed) For(string) (node.Node, bool) { return nil, false }

func (hostsServed) Hosts() []model.Host {
	build := func(id, machine, os, arch string, skew int64) *model.HostNode {
		return &model.HostNode{ID: id, Machine: machine, OS: os, Arch: arch, Version: "dev", Commit: "abc1234def", SkewMS: skew}
	}
	old := build("n-ba9876543210", "old", "linux", "amd64", 0)
	old.Version = "0.9.0"
	return []model.Host{
		{Name: model.HostLocal, Kind: model.HostKindLocal, State: model.HostConnected, Node: build("local", "test-mac", "darwin", "arm64", 0)},
		{Name: "dev", Kind: model.HostKindExec, State: model.HostOffline, Since: cliNow.Add(-time.Hour),
			Why: "ssh exited (exit status 255): ssh: connect to host dev port 22: Connection refused"},
		{Name: "box", Kind: model.HostKindExec, State: model.HostConnected, Node: build("n-0123456789ab", "box", "linux", "arm64", -1240),
			Gap: &model.HostGap{From: cliNow.Add(-2 * time.Hour), To: cliNow.Add(-time.Hour), Records: 37,
				Why: "the node's log passed its 16 MiB cap with no attn acknowledging it"}},
		{Name: "old", Kind: model.HostKindExec, State: model.HostRefused, Since: cliNow, Node: old,
			Why: "refused: old runs attn 0.9.0 (abc1234), this Mac dev (abc1234): /node/v0 needs the same build"},
	}
}

// attn host list prints each host, this Mac first: how attn reaches it,
// its state, machine, system, build and clock skew, aligned; then why
// each disconnected host is down and each host's last gap. --json prints
// it as the API serves it.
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
		"\n" +
		"dev: ssh exited (exit status 255): ssh: connect to host dev port 22: Connection refused\n" +
		"old: refused: old runs attn 0.9.0 (abc1234), this Mac dev (abc1234): /node/v0 needs the same build\n" +
		"box: a gap from " + from + " to " + since + ", 37 records: the node's log passed its 16 MiB cap with no attn acknowledging it\n"
	if code := c.run("host", "list"); code != 0 || c.stdout.String() != want {
		t.Errorf("attn host list: exit %d\n%s\nwant\n%s\nstderr %s", code, c.stdout.String(), want, c.stderr.String())
	}
	c = &testCLI{t: t}
	var got model.Hosts
	if code := c.run("host", "list", "--json"); code != 0 || json.Unmarshal(c.stdout.Bytes(), &got) != nil || len(got.Hosts) != 4 || got.Hosts[1].Why == "" {
		t.Errorf("attn host list --json: exit %d\n%s", code, c.stdout.String())
	}
}
