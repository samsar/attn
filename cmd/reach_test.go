package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/api"
	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// hostReach is the CLI's one way to a host: an ssh host's destination, by
// static; an exec host, a host of a provider this build lacks, a host
// config.yaml doesn't name, and a config.yaml with a problem each refused
// in their words. Static's reaches log at debug alone, so the daemon's log,
// at its default level, gains nothing.
func TestHostReach(t *testing.T) {
	h := home.Home{Path: t.TempDir()}
	if err := os.MkdirAll(h.LogsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(config string) {
		t.Helper()
		if err := os.WriteFile(h.Config(), []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("hosts:\n  vm: {ssh: dev@vm.example}\n  box: {ssh: vm+box@vm.exe.xyz}\n  lab: {exec: [ssh, lab]}\n  ghost: {provider: nosuch, machine: m1}\n")
	d := (&testCLI{t: t}).deps()
	for _, c := range []struct {
		host, dest, err string
		is              func(error) bool
	}{
		{host: "vm", dest: "dev@vm.example"},
		{host: "box", dest: "vm+box@vm.exe.xyz"},
		{host: "lab", err: "lab is an exec host, which attn reaches by its command alone: run what you need in its home",
			is: func(err error) bool { return errors.Is(err, errExecHost) }},
		{host: "ghost", err: "ghost: no provider nosuch in this build",
			is: func(err error) bool { _, ok := errors.AsType[*lackingError](err); return ok }},
		{host: "nowhere", err: "config.yaml names no host nowhere: attn host list lists them",
			is: func(err error) bool { _, ok := errors.AsType[*noHostError](err); return ok }},
	} {
		r, err := d.hostReach(t.Context(), h, c.host)
		if c.err != "" {
			if err == nil || err.Error() != c.err || !c.is(err) {
				t.Errorf("%s: %+v, %v; want %q", c.host, r, err, c.err)
			}
			continue
		}
		if dest, derr := r.destination(); err != nil || derr != nil || dest != c.dest || r.provider != "static" || r.host.Name != c.host {
			t.Errorf("%s: %+v, %v, %v; want %s by static", c.host, r, err, derr, c.dest)
		}
	}
	write("theme: purple\nhosts:\n  vm: {ssh: dev@vm.example}\n")
	if _, err := d.hostReach(t.Context(), h, "vm"); err == nil || !strings.HasPrefix(err.Error(), "config.yaml: line 1: theme: there is no \"purple\"") {
		t.Errorf("a config.yaml with a problem: %v", err)
	}
	if logged, err := os.ReadFile(h.DaemonLog()); err != nil || len(logged) != 0 {
		t.Errorf("the reaches wrote the daemon's log at its default level: %q, %v", logged, err)
	}
	// The log the reaches had is the daemon's, which takes a line at info.
	log, closeLog := hostLog(h)
	log.Info("a line at info")
	closeLog()
	if logged, err := os.ReadFile(h.DaemonLog()); err != nil || !strings.Contains(string(logged), `"msg":"a line at info"`) {
		t.Errorf("the daemon's log took no line: %q, %v", logged, err)
	}
}

// lackingFleet is the daemon's hosts with ghost, of a provider this build
// lacks, held offline beside the ssh host vm.
type lackingFleet struct{}

func (lackingFleet) For(string) (node.Node, bool) { return nil, false }

func (lackingFleet) Hosts() []model.Host {
	return []model.Host{
		{Name: model.HostLocal, Kind: model.HostKindLocal, State: model.HostConnected},
		{Name: "vm", Kind: model.HostKindSSH, State: model.HostConnected, SSH: "dev@vm.example"},
		{Name: "ghost", Kind: model.HostKindNone, State: model.HostOffline, Since: cliNow, Why: "no provider nosuch in this build",
			Provider: "nosuch", Machine: "m1", MachineState: model.MachineUnknown},
	}
}

// Every host command over a host of a provider this build lacks says so,
// reaching nothing there: Enter and attn host signin refuse it, attn shell
// leaves its shell to you, attn doctor --host says why, attn host remove
// refuses it unless --forget, which takes it out of config.yaml alone, and
// attn host add and take refuse its name.
func TestALackingHost(t *testing.T) {
	const both = "hosts:\n  vm:\n    ssh: dev@vm.example\n  ghost: {provider: nosuch, machine: m1}\n"
	s := apitest.Start(t, apitest.NewNode(node.Snapshot{Health: healthy}), apitest.Options{Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow },
		API: func(o *api.Options) { o.Hosts = lackingFleet{} }})
	t.Setenv("ATTN_HOME", s.Home)
	config := filepath.Join(s.Home, "config.yaml")
	if err := os.WriteFile(config, []byte(both), 0o600); err != nil {
		t.Fatal(err)
	}
	side := newFakeSide()
	c := &testCLI{t: t, term: true, side: side}
	for _, cmd := range []struct {
		args []string
		says string
	}{
		{[]string{"attach", "ghost/r-0123456789ab"}, "attn: r-0123456789ab runs on ghost: no provider nosuch in this build\n"},
		{[]string{"host", "signin", "ghost"}, "attn: ghost: no provider nosuch in this build\n"},
		{[]string{"host", "login", "ghost"}, "attn: ghost: no provider nosuch in this build\n"},
		{[]string{"host", "remove", "ghost", "--yes"},
			"attn: ghost: no provider nosuch in this build: attn host remove ghost --forget takes it out of config.yaml alone\n"},
		{[]string{"host", "add", "ghost", "ssh", "dev@ghost.example"}, "attn: ghost is nosuch's machine m1 in config.yaml: attn host remove ghost --forget first\n"},
		{[]string{"host", "add", "ghost"}, "attn: ghost is nosuch's machine m1 in config.yaml: attn host remove ghost --forget first\n"},
		{[]string{"host", "take", "ghost", "--yes"}, "attn: ghost is nosuch's machine m1 in config.yaml: attn host remove ghost --forget first\n"},
	} {
		if code := c.run(cmd.args...); code == 0 || c.stderr.String() != cmd.says {
			t.Errorf("attn %q: exit %d, %q; want %q", cmd.args, code, c.stderr.String(), cmd.says)
		}
	}
	if len(c.execs) != 0 || len(side.reached) != 0 || len(side.steps) != 0 || readConfigFile(t, config) != both {
		t.Errorf("ran %+v, reached %q, steps %q\n%s", c.execs, side.reached, side.steps, readConfigFile(t, config))
	}

	since := cliNow.Local().Format(time.TimeOnly)
	want := "✗ connection  ghost offline since " + since + " (none): no provider nosuch in this build\n" +
		"✗ provider    ghost is nosuch's machine m1; this build has no provider nosuch\n"
	if code := c.run("doctor", "--host", "ghost"); code != exitFailure || c.stdout.String() != want || len(side.reached) != 0 {
		t.Errorf("attn doctor --host ghost: exit %d\n%s\nwant\n%s%s", code, c.stdout.String(), want, c.stderr.String())
	}

	for host, how := range map[string]string{"ghost": "a shell there is yours to open", "vm": "ssh dev@vm.example opens a shell there"} {
		err := c.deps().remoteShell(t.Context(), model.Agent{ID: "a-0123456789ab", Host: host, Cwd: "/home/dev/proj"})
		if want := "a-0123456789ab runs on " + host + ", in /home/dev/proj: " + how; err == nil || err.Error() != want {
			t.Errorf("attn shell on %s: %v; want %q", host, err, want)
		}
	}

	c.term = false
	if code := c.run("host", "remove", "ghost", "--forget"); code == 0 || !strings.Contains(c.stderr.String(), "attn host remove asks first") ||
		readConfigFile(t, config) != both {
		t.Errorf("--forget with no terminal: exit %d, %s", code, c.stderr.String())
	}
	if code := c.run("host", "remove", "ghost", "--forget", "--yes"); code != 0 ||
		c.stdout.String() != "ghost: out of config.yaml; restarted the daemon; whatever attn put on nosuch's machine m1 stays\n" ||
		readConfigFile(t, config) != "hosts:\n  vm:\n    ssh: dev@vm.example\n" || !slices.Equal(side.steps, []string{"restart"}) || len(side.reached) != 0 {
		t.Errorf("--forget --yes: exit %d\n%s%s; steps %q\n%s", code, c.stdout.String(), c.stderr.String(), side.steps, readConfigFile(t, config))
	}
}

// attn host add takes exe.dev's destination, a + in its user, written
// quoted in config.yaml.
func TestHostAddAPlusDestination(t *testing.T) {
	side := newFakeSide()
	c, config := hostsCLI(t, "", side)
	if code := c.run("host", "add", "box", "ssh", "vm+box@vm.exe.xyz"); code != 0 || !slices.Equal(side.reached, []string{"box vm+box@vm.exe.xyz"}) {
		t.Errorf("exit %d, reached %q\n%s%s", code, side.reached, c.stdout.String(), c.stderr.String())
	}
	if got := readConfigFile(t, config); got != "hosts:\n  box:\n    ssh: \"vm+box@vm.exe.xyz\"\n" {
		t.Errorf("config.yaml:\n%s", got)
	}
}
