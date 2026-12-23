package cmd

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/node/wire"
)

// loginCLI is hostsCLI in a home attn made.
func loginCLI(t *testing.T, config string, side *fakeSide) (*testCLI, string) {
	t.Helper()
	c, path := hostsCLI(t, config, side)
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), ".attn-home"), []byte(`{"format":1}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return c, path
}

// loginEnds is how ssh ends where its shell runs script.
func loginEnds(t *testing.T, script string) error {
	t.Helper()
	return exec.CommandContext(t.Context(), "/bin/sh", "-c", script).Run()
}

// attn host login runs ssh there in this terminal, the board's where asked,
// says it is logged in, and has the daemon dial the host. ssh says itself
// why it couldn't, and attn exits as it did, ctrl+c as an interrupt, the
// daemon asked nothing; the daemon's log says each and how it ended.
func TestHostLogin(t *testing.T) {
	const hosts = "hosts:\n  vm:\n    ssh: dev@vm.example\n  box: {exec: [docker, exec, -i, box]}\n"
	const loggedIn = "vm: logged in: attn asks for nothing there while the connection holds\n"
	for _, c := range []struct {
		name      string
		args      []string
		ends      error
		code      int
		out, err  string
		dials     int32
		ended     string
		reachedAt string
	}{
		{"held", []string{"vm"}, nil, 0, loggedIn, "", 1, "ok", "vm dev@vm.example"},
		{"held, by its destination", []string{"vm", "--ssh", "dev@vm.example"}, nil, 0, loggedIn, "", 1, "ok", "vm dev@vm.example"},
		{"for the board", []string{"vm", "--board"}, nil, 0, "", "", 1, "ok", "vm dev@vm.example"},
		{"offering no key", []string{"vm", "--no-keys"}, nil, 0, loggedIn, "", 1, "ok", "vm dev@vm.example"},
		{"not held yet", []string{"new", "--ssh", "me@new.example"}, nil, 0, "new" + strings.TrimPrefix(loggedIn, "vm"), "", 0, "ok", "new me@new.example"},
		{"wrong three times", []string{"vm"}, loginEnds(t, "exit 255"), 255, "", "", 0, "failed", "vm dev@vm.example"},
		{"ctrl+c", []string{"vm"}, loginEnds(t, "kill -INT $$"), exitInterrupted, "", "", 0, "left", "vm dev@vm.example"},
		{"nothing runs there", []string{"vm"}, loginEnds(t, "exit 1"), 1, "",
			"attn: vm: ssh logged in, but the host ran nothing for it (exit status 1)\n", 0, "failed", "vm dev@vm.example"},
		{"no shared login", []string{"vm"}, errors.New("a login here would be lost at once: its folder is too long"), 1, "",
			"attn: vm: a login here would be lost at once: its folder is too long\n", 0, "failed", "vm dev@vm.example"},
	} {
		t.Run(c.name, func(t *testing.T) {
			side := newFakeSide()
			side.loginErr = c.ends
			cli, config := loginCLI(t, hosts, side)
			board := slices.Contains(c.args, "--board")
			cli.stdinTerm, cli.term = true, !board
			code := cli.run(append([]string{"host", "login"}, c.args...)...)
			if code != c.code || cli.stdout.String() != c.out || cli.stderr.String() != c.err {
				t.Errorf("exit %d, want %d\n%s\nstderr %q", code, c.code, cli.stdout.String(), cli.stderr.String())
			}
			asked := login{board: board, noKeys: slices.Contains(c.args, "--no-keys")}
			if !slices.Equal(side.reached, []string{c.reachedAt}) || !slices.Equal(side.logins, []login{asked}) || len(side.steps) != 0 || cli.fleet.dials.Load() != c.dials {
				t.Errorf("reached %q, logins %v, steps %q, asked for %d dials", side.reached, side.logins, side.steps, cli.fleet.dials.Load())
			}
			log := readConfigFile(t, filepath.Join(filepath.Dir(config), "logs", "daemon.log"))
			name, _, _ := strings.Cut(c.reachedAt, " ")
			if !strings.HasSuffix(log, fmt.Sprintf(`"level":"INFO","msg":"host login","host":%q,"ended":%q}`, name, c.ended)+"\n") {
				t.Errorf("the daemon's log: %s", log)
			}
			if readConfigFile(t, config) != hosts {
				t.Errorf("config.yaml: %s", readConfigFile(t, config))
			}
		})
	}
}

// A login that worked is one, though the daemon doesn't hold the host yet,
// as config.yaml came to name it since the daemon started: what makes it so
// is said. Any other failure to have it dialed is one.
func TestHostLoginDialed(t *testing.T) {
	const loggedIn = ": logged in: attn asks for nothing there while the connection holds\n"
	side := newFakeSide()
	c, _ := loginCLI(t, "hosts:\n  late:\n    ssh: dev@late.example\n  vm:\n    ssh: dev@vm.example\n", side)
	c.stdinTerm, c.term = true, true
	if code := c.run("host", "login", "late"); code != 0 || c.stderr.String() != "" ||
		c.stdout.String() != "late"+loggedIn+"late: the daemon doesn't hold it yet: attn daemon restart reads config.yaml again\n" {
		t.Errorf("held by none: exit %d\n%s\nstderr %q", code, c.stdout.String(), c.stderr.String())
	}
	c.fleet.undialable.Store(true)
	if code := c.run("host", "login", "vm"); code == 0 || c.stdout.String() != "vm"+loggedIn ||
		!strings.HasPrefix(c.stderr.String(), "attn: vm: logged in, but the daemon wasn't asked to dial it: ") {
		t.Errorf("not dialed: exit %d\n%s\nstderr %q", code, c.stdout.String(), c.stderr.String())
	}
}

// A login attn can't do is refused in words, ssh run nowhere: no terminal,
// a host reached by its command, one attn holds nowhere, another host's
// destination, and names and destinations ssh would misread.
func TestHostLoginRefused(t *testing.T) {
	side := newFakeSide()
	c, _ := hostsCLI(t, "hosts:\n  vm:\n    ssh: dev@vm.example\n  box: {exec: [docker, exec, -i, box]}\n", side)
	const noTerminal = "attn: attn host login vm has ssh ask you in this terminal, and this isn't one: run it in a terminal\n"
	for _, r := range []struct {
		name        string
		stdin, term bool
		args        []string
		says        string
	}{
		{"no terminal", false, false, []string{"vm"}, noTerminal},
		{"a terminal for stdin alone", true, false, []string{"vm"}, noTerminal},
		{"--board, no terminal", false, false, []string{"vm", "--board"}, noTerminal},
		{"an exec host", true, true, []string{"box"}, "box is an exec host"},
		{"no such host", true, true, []string{"new"}, "config.yaml names no host new"},
		{"another host's destination", true, true, []string{"vm", "--ssh", "dev@other.example"},
			"attn: config.yaml names vm already, reached elsewhere: attn host login vm logs in to it\n"},
		{"an exec host by a destination", true, true, []string{"box", "--ssh", "dev@box.example"}, "box is an exec host"},
		{"a name", true, true, []string{"VM", "--ssh", "dev@vm.example"}, `attn: "VM" isn't a host's name`},
		{"a destination", true, true, []string{"new", "--ssh", "-oProxyCommand=id"}, `attn: "-oProxyCommand=id" isn't a destination attn passes to ssh`},
	} {
		c.stdinTerm, c.term = r.stdin, r.term
		if code := c.run(append([]string{"host", "login"}, r.args...)...); code == 0 || !strings.Contains(c.stderr.String(), r.says) {
			t.Errorf("%s: exit %d, %q; want %q", r.name, code, c.stderr.String(), r.says)
		}
	}
	if len(side.logins) != 0 || c.fleet.dials.Load() != 0 {
		t.Errorf("logged in %v, asked for %d dials", side.logins, c.fleet.dials.Load())
	}
}

// A first login finds no home of attn's, and makes one, that add then uses.
func TestHostLoginMakesTheHome(t *testing.T) {
	h := filepath.Join(t.TempDir(), "attn")
	t.Setenv("ATTN_HOME", h)
	c := &testCLI{t: t, term: true, side: newFakeSide()}
	if code := c.run("host", "login", "vm", "--ssh", "dev@vm.example"); code != 0 {
		t.Errorf("exit %d: %s", code, c.stderr.String())
	}
	if _, err := os.Stat(filepath.Join(h, ".attn-home")); err != nil {
		t.Errorf("no home: %v", err)
	}
}

// needsLogin is ssh's failure for a login it can't do at vm by itself.
type needsLogin struct{}

func (needsLogin) Error() string {
	return "needs you: ssh can't log in to dev@vm.example by itself (dev@vm.example: Permission denied (publickey,password).): attn host login vm --ssh dev@vm.example asks you"
}

func (needsLogin) Unwrap() []error { return []error{wire.ErrNeedsYou, wire.ErrLogin} }

// An add that ssh can't log in for by itself says so and names the command
// that asks you, writing nothing. One you logged in for first leaves that
// login up, which the daemon rides; one attn's own ssh could make is closed.
func TestHostAddNeedsALogin(t *testing.T) {
	side := newFakeSide()
	side.probeErr = needsLogin{}
	c, config := hostsCLI(t, "", side)
	c.term = true
	if code := c.run("host", "add", "vm", "ssh", "dev@vm.example"); code == 0 || !slices.Equal(side.steps, []string{"probe", "close"}) || len(side.logins) != 0 || readConfigFile(t, config) != "" ||
		c.stderr.String() != "attn: vm: "+side.probeErr.Error()+"\n" {
		t.Errorf("exit %d, steps %q\n%s", code, side.steps, c.stderr.String())
	}

	for _, before := range []bool{false, true} {
		side := newFakeSide()
		side.loggedIn = before
		c, _ := hostsCLI(t, "", side)
		if code := c.run("host", "add", "vm", "ssh", "dev@vm.example"); code != 0 || slices.Contains(side.steps, "close") == before {
			t.Errorf("logged in before %v: exit %d, steps %q\n%s", before, code, side.steps, c.stderr.String())
		}
	}
}

// The login a failure names is one that can be run as it is: with its
// destination for a host config.yaml doesn't name yet, and none for a
// provider's machine that isn't held, whose destination is never shown.
func TestTheLoginNamed(t *testing.T) {
	for _, c := range []struct {
		to   target
		want string
	}{
		{target{dest: "dev@vm.example"}, "attn host login vm"},
		{target{dest: "dev@vm.example", unheld: true}, "attn host login vm --ssh dev@vm.example"},
		{target{dest: "vm+k3y@vm.exe.example", shown: "exe's vm-3fa9c2"}, "attn host login vm"},
		{target{dest: "vm+k3y@vm.exe.example", shown: "exe's vm-3fa9c2", unheld: true}, ""},
	} {
		if got := c.to.login("vm"); got != c.want {
			t.Errorf("%+v: %q, want %q", c.to, got, c.want)
		}
	}
}
