package cmd

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/node/hostinstall"
	"github.com/samsar/attn/internal/node/sshconn"
)

// wasKey is the key you trust for vm where vmKey is another it has now.
var wasKey = sshconn.HostKey{Type: "ED25519", Fingerprint: "SHA256:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"}

const (
	vmHeld     = "hosts:\n  vm: {ssh: dev@vm.example}\n"
	keyShown   = "vm: dev@vm.example's host key changed\n  was  ED25519 SHA256:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB\n  now  ED25519 SHA256:uNiVztksCsDhcc0u9e8BujQXVUpKZIDTMczCvj3tD2s\n" + "A rebuilt machine has a new key; so does someone in between.\nvm: type vm.example to trust the new key: "
	keyDone    = "vm: dev@vm.example's host key replaced in ~/.ssh/known_hosts by ED25519 SHA256:uNiVztksCsDhcc0u9e8BujQXVUpKZIDTMczCvj3tD2s; the file as it was is ~/.ssh/known_hosts.attn-20261222-120000.000\n"
	keyTrusted = "vm: dev@vm.example's host key is one you trust, ED25519 SHA256:uNiVztksCsDhcc0u9e8BujQXVUpKZIDTMczCvj3tD2s: there is nothing to replace\n"
	keyRefused = "attn: vm: needs you: dev@vm.example's host key changed: ED25519 SHA256:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB, now ED25519 SHA256:uNiVztksCsDhcc0u9e8BujQXVUpKZIDTMczCvj3tD2s" +
		". A rebuilt machine has a new key; so does someone in between; if it is the host's, --replace-host-key " + vmPrint + " replaces it\n"
)

// A host key that changed is shown beside the one you trust, and replaced
// only for the host's name typed whole, or the new key's fingerprint given;
// --host-key, --yes and any other answer replace nothing, and neither does a
// key other than the one shown. attn host add then goes on; attn host key has
// the daemon dial the host.
func TestAChangedHostKey(t *testing.T) {
	const other = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	otherKey := sshconn.HostKey{Type: "ED25519", Fingerprint: other}
	notSaid := func(now, said string) string {
		return strings.Replace(strings.ReplaceAll(keyRefused, vmKey.Fingerprint, now), now+". ", now+", not "+said+", which you said to trust. ", 1)
	}
	for _, c := range []struct {
		name     string
		flags    []string
		term     bool
		answer   string
		later    *sshconn.HostKey
		replaced bool
		said     string // the start of what it says on stdout
		err      string
	}{
		{"asked, the host typed", nil, true, "vm.example\n", nil, true, keyShown + keyDone, ""},
		{"asked, y", nil, true, "y\n", nil, false, keyShown, "attn: nothing changed\n"},
		{"asked, attn's name for it", nil, true, "vm\n", nil, false, keyShown, "attn: nothing changed\n"},
		{"asked, its user too", nil, true, "dev@vm.example\n", nil, false, keyShown, "attn: nothing changed\n"},
		{"asked, in capitals", nil, true, "VM.example\n", nil, false, keyShown, "attn: nothing changed\n"},
		{"asked, nothing typed", nil, true, "", nil, false, keyShown, "attn: nothing changed\n"},
		{"no terminal", nil, false, "", nil, false, "", keyRefused},
		{"named", []string{"--replace-host-key", vmKey.Fingerprint}, false, "", nil, true, keyDone, ""},
		{"another named", []string{"--replace-host-key", other}, true, "vm.example\n", nil, false, "", notSaid(vmKey.Fingerprint, other)},
		{"another key as it is replaced", nil, true, "vm.example\n", &otherKey, false, keyShown, notSaid(other, vmKey.Fingerprint)},
	} {
		for _, args := range [][]string{{"host", "key", "vm"}, {"host", "add", "vm"}} {
			t.Run(args[1]+": "+c.name, func(t *testing.T) {
				side := newFakeSide()
				side.key, side.old, side.later = vmKey, []sshconn.HostKey{wasKey}, c.later
				cli, _ := loginCLI(t, vmHeld, side)
				cli.term, cli.stdin = c.term, c.answer
				code := cli.run(append(slices.Clone(args), c.flags...)...)
				said := cli.stdout.String()
				if (code == 0) != (c.err == "") || cli.stderr.String() != c.err || !strings.HasPrefix(said, c.said) || (side.old == nil) != c.replaced {
					t.Errorf("exit %d, steps %q\n%s%s\nwant\n%s%s", code, side.steps, said, cli.stderr.String(), c.said, c.err)
				}
				switch adding := args[1] == "add"; {
				case !adding && (cli.fleet.dials.Load() == 1) != c.replaced:
					t.Errorf("the daemon dialed vm %d times", cli.fleet.dials.Load())
				case adding && slices.Contains(side.steps, "push") != c.replaced:
					t.Errorf("the add's steps: %q", side.steps)
				}
			})
		}
	}
}

// What was replaced is in the daemon's log, by fingerprint, and so is a key
// refused as another than the one shown.
func TestAHostKeyReplacedIsLogged(t *testing.T) {
	const other = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	otherKey := sshconn.HostKey{Type: "ED25519", Fingerprint: other}
	refused := func(shown, fetched string) string {
		return `"level":"WARN","msg":"host key not replaced: it isn't the one shown","host":"vm","shown":"` + shown + `","fetched":"` + fetched + `"`
	}
	for _, c := range []struct {
		name, fingerprint string
		later             *sshconn.HostKey
		want              string
	}{
		{"replaced", vmKey.Fingerprint, nil, `"msg":"host key replaced","host":"vm","old":"` + wasKey.String() + `","new":"` + vmKey.String() + `"`},
		{"another than the one named", other, nil, refused(other, vmKey.String())},
		{"another as it is replaced", vmKey.Fingerprint, &otherKey, refused(vmKey.Fingerprint, otherKey.String())},
	} {
		t.Run(c.name, func(t *testing.T) {
			side := newFakeSide()
			side.key, side.old, side.later = vmKey, []sshconn.HostKey{wasKey}, c.later
			cli, _ := loginCLI(t, vmHeld, side)
			cli.run("host", "key", "vm", "--replace-host-key", c.fingerprint)
			h, err := home.Resolve()
			if err != nil {
				t.Fatal(err)
			}
			if log, err := os.ReadFile(h.DaemonLog()); err != nil || !strings.Contains(string(log), c.want) {
				t.Errorf("the daemon's log: %v\n%s\nwant %s", err, log, c.want)
			}
		})
	}
}

// While another attn replaces a key, this one waits to, holding its answer.
func TestReplacingAKeyWaits(t *testing.T) {
	side := newFakeSide()
	side.key, side.old = vmKey, []sshconn.HostKey{wasKey}
	cli, _ := loginCLI(t, vmHeld, side)
	h, err := home.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	lock, err := hostinstall.Lock(t.Context(), h.SSHDir(), knownHostsLock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), lockQuiet+500*time.Millisecond)
	defer cancel()
	want := "vm: waiting while another attn replaces a key in your known hosts\n"
	if code := cli.runIn(ctx, "host", "key", "vm", "--replace-host-key", vmKey.Fingerprint); code == 0 || side.old == nil || cli.stdout.String() != want {
		t.Errorf("held: exit %d, steps %q\n%s%s", code, side.steps, cli.stdout.String(), cli.stderr.String())
	}
	lock.Release()
	if code := cli.run("host", "key", "vm", "--replace-host-key", vmKey.Fingerprint); code != 0 || side.old != nil {
		t.Errorf("released: exit %d, steps %q\n%s", code, side.steps, cli.stderr.String())
	}
}

// Copies of the known hosts file that couldn't be removed are said, before
// the replacement, which was made.
func TestOldCopiesLeft(t *testing.T) {
	side := newFakeSide()
	side.key, side.old, side.unpruned = vmKey, []sshconn.HostKey{wasKey}, errors.New("permission denied")
	cli, _ := loginCLI(t, vmHeld, side)
	want := "vm: older copies of ~/.ssh/known_hosts are left: permission denied\n" + keyDone
	if code := cli.run("host", "key", "vm", "--replace-host-key", vmKey.Fingerprint); code != 0 || cli.stdout.String() != want {
		t.Errorf("exit %d\n%s%s\nwant\n%s", code, cli.stdout.String(), cli.stderr.String(), want)
	}
}

// The key said to be one you trust is the one you do, whichever ssh fetched.
func TestTheHostKeyYouTrust(t *testing.T) {
	side := newFakeSide()
	rsa := sshconn.HostKey{Type: "RSA", Fingerprint: wasKey.Fingerprint}
	side.key, side.trusted = vmKey, &rsa
	cli, _ := loginCLI(t, vmHeld, side)
	want := "vm: dev@vm.example's host key is one you trust, " + rsa.String() + ": there is nothing to replace; its " + vmKey.String() + " is new to ssh\n"
	if code := cli.run("host", "key", "vm"); code != 0 || cli.stdout.String() != want {
		t.Errorf("exit %d\n%s%s\nwant\n%s", code, cli.stdout.String(), cli.stderr.String(), want)
	}
}

// Where there is nothing to replace, attn host key says so: a key you trust,
// which the daemon is asked to dial with all the same; one new to ssh, which
// attn host add shows; and a host that isn't yours to reach by ssh.
func TestNoHostKeyToReplace(t *testing.T) {
	side := newFakeSide()
	side.key = vmKey
	cli, _ := loginCLI(t, vmHeld, side)
	if code := cli.run("host", "key", "vm"); code != 0 || cli.stdout.String() != keyTrusted || cli.fleet.dials.Load() != 1 {
		t.Errorf("a key you trust: exit %d, %d dials\n%s%s", code, cli.fleet.dials.Load(), cli.stdout.String(), cli.stderr.String())
	}
	for _, c := range []struct {
		name, config string
		args         []string
		says         string
	}{
		{"new to ssh", vmHeld, []string{"host", "key", "vm"}, "attn: vm: needs you: ssh knows no key for dev@vm.example yet: attn host add vm shows it, and asks\n"},
		{"not held", "", []string{"host", "key", "vm"}, "attn: config.yaml names no host vm: attn host list lists them\n"},
		{"an exec host", "hosts:\n  vm: {exec: [ssh, vm]}\n", []string{"host", "key", "vm"}, "attn: vm is an exec host"},
		{"a fingerprint that isn't one", vmHeld, []string{"host", "key", "vm", "--replace-host-key", "yes"},
			`attn: --replace-host-key takes a key's fingerprint as ssh-keygen -l prints it, SHA256: and 43 characters, not "yes"`},
		{"a provider's machine", "", []string{"host", "add", "vm", "exe", "vm-3fa9c2", "--replace-host-key", vmKey.Fingerprint},
			"attn: --replace-host-key replaces the key of a host you reach by ssh: attn host add vm ssh <destination> --replace-host-key " + vmKey.Fingerprint + "\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			side := newFakeSide()
			side.key, side.unknown = vmKey, true
			cli, _ := loginCLI(t, c.config, side)
			if code := cli.run(c.args...); code == 0 || !strings.HasPrefix(cli.stderr.String(), c.says) || slices.Contains(side.steps, "replace key") {
				t.Errorf("exit %d, steps %q\n%s%s\nwant %s", code, side.steps, cli.stdout.String(), cli.stderr.String(), c.says)
			}
		})
	}
}

// Only a host attn holds, reached by the destination you gave, has a failure
// for a changed key name the command that replaces it.
func TestTheHostKeyCommandNamed(t *testing.T) {
	for _, c := range []struct {
		to   target
		want string
	}{
		{target{dest: "dev@vm"}, "attn host key vm"},
		{target{dest: "dev@vm", unheld: true}, ""},
		{target{dest: "dev@vm", shown: "exe's vm"}, ""},
	} {
		if got := c.to.hostKey("vm"); got != c.want {
			t.Errorf("%+v: %q, want %q", c.to, got, c.want)
		}
	}
}
