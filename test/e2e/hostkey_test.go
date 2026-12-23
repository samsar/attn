//go:build e2e

package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
)

// A host held whose machine is rebuilt under the same name: ssh refuses its
// key, Hosts says it changed, and N shows both keys, sshd's own ssh-keygen -l
// agreeing on the new one. Nothing is written for a name typed wrong; typed
// right, the host's old lines, one of them hashed, are gone from the known
// hosts file, the new key's is there, every other line is as it was, a copy
// of the file as it was is kept, and the host connects. Rebuilt again, attn
// host key asks the same in a terminal. Known by its RSA key alone, that is
// the key said to be trusted. The machine under a second name is known by its
// first. Taken off and rebuilt once more, the add that fails for its key goes
// on by A, both keys seen and the host typed.
func TestAHostKeyThatChanged(t *testing.T) {
	boardOnMacOS(t)
	arch := os.Getenv(sshLinuxEnv)
	if arch == "" {
		t.Skipf("%s isn't set; make test-ssh-linux sets it", sshLinuxEnv)
	}
	s := newSSHBox(t, "plain", arch)
	before := s.homeListing(t)
	others := s.knowsMore(t)
	if out, code := s.attn(t, "host", "add", "box", "ssh", "box"); code != 0 {
		t.Fatalf("attn host add: exit %d\n%s", code, out)
	}

	was, known := s.hostKey(t), s.readKnown(t)
	now := s.rebuilt(t)
	b := s.hostsBoard(t)
	b.waitRow(t, "box", "offline", "host key changed")
	b.send(t, "j") // from this Mac to box
	b.waitFor(t, "the status bar", showsAll("N replace its key"))
	if h := hostNamed(t, s.bin, s.env, "box", model.HostOffline); !h.KeyChanged || h.NeedsLogin ||
		h.Why != "needs you: box's host key has changed since ssh last saw it: attn host key box shows both, and asks" {
		t.Errorf("box, rebuilt: %+v", h)
	}
	b.send(t, "N")
	b.waitFor(t, "both keys", showsAll("Replace box's host key", "was "+was, "now "+now, "Type box to trust the new key:", "esc cancel"))
	b.send(t, "dev@box\r")
	b.waitFor(t, "a wrong name typed", showsAll("dev@box", "esc cancel"))
	if got := s.readKnown(t); got != known {
		t.Errorf("a wrong name wrote the known hosts file:\n%s", got)
	}
	b.send(t, "\x15box")
	b.waitFor(t, "the right one", showsAll("enter replace it"))
	b.send(t, "\r")
	b.waitFor(t, "box connected", showsAll("box connected: N starts an agent there"))
	b.waitRow(t, "box", "connected")
	s.knows(t, others, 1, known)

	if out, code := s.attn(t, "host", "key", "box"); code != 0 || !strings.Contains(out, "box: box's host key is one you trust, "+now+": there is nothing to replace\n") {
		t.Errorf("attn host key, nothing changed: exit %d\n%s", code, out)
	}

	was, known = now, s.readKnown(t)
	now = s.rebuilt(t)
	b.waitRow(t, "box", "offline", "host key changed")
	asks := runIn(t, exec.Command(s.bin, "host", "key", "box"), append(slices.Clone(s.env), "TERM=xterm-256color"))
	asks.waitFor(t, "both keys in a terminal", showsAll("box: box's host key changed", "was "+was, "now "+now, "box: type box to trust the new key:"))
	asks.send(t, "box\r")
	if err := asks.exited(t); err != nil || !asks.wrote("host key replaced in ") {
		t.Errorf("attn host key box: %v\n%s", err, asks.written())
	}
	b.waitRow(t, "box", "connected")
	s.knows(t, others, 2, known)
	s.knownByRSA(t, now)

	s.remove(t, before)
	s.againKnown(t, now) // box's connection, which it would ride, is gone
	was, known = now, s.readKnown(t)
	now = s.rebuilt(t)
	_, wasFP, _ := strings.Cut(was, " ")
	_, nowFP, _ := strings.Cut(now, " ")
	changed := "needs you: box's host key changed: " + was + ", now " + now
	if out, code := s.attn(t, "host", "add", "box", "ssh", "box", "--replace-host-key", wasFP); code == 0 ||
		!strings.Contains(out, "attn: box: "+changed+", not "+wasFP+", which you said to trust. ") || !strings.Contains(out, "; if it is the host's, --replace-host-key "+nowFP+" replaces it\n") {
		t.Errorf("another key named: exit %d\n%s", code, out)
	}
	if got := s.readKnown(t); got != known {
		t.Errorf("another key named wrote the known hosts file:\n%s", got)
	}
	s.noAttnThere(t, before)
	b.send(t, "A")
	b.waitFor(t, "the form", showsAll("Add a host"))
	b.send(t, "box\t\x1b[C\tbox")
	b.waitFor(t, "the form by ssh", showsAll("‹ one you reach by ssh ›", "destination box"))
	b.send(t, "\r")
	b.waitRow(t, "box", "failed", "needs you: box's host key changed: ")
	b.waitFor(t, "the status bar", showsAll("A replace its key"))
	b.waitFor(t, "the toast to go", func(screen string) bool { return !strings.Contains(screen, "Couldn't add box") })
	b.send(t, "A")
	b.waitFor(t, "both keys", showsAll("was "+was, "now "+now))
	b.send(t, "box\r")
	b.waitRow(t, "box", "adding")
	if h := hostWithin(t, s.bin, s.env, "box", model.HostConnected, 3*time.Minute); h.KeyChanged {
		t.Errorf("box added: %+v", h)
	}
	b.waitRow(t, "box", "connected")
	s.knows(t, others, 3, known)
	quitsClean(t, b, nil)
	if n := s.logged(t, "host key replaced"); n != 3 {
		t.Errorf("the log says %d host keys replaced, want 3", n)
	}
	s.remove(t, before)
}

// knowsMore adds lines to the known hosts file, box's RSA key hashed among
// them, and returns what of it is another's: kept whatever becomes of box's
// keys.
func (s *sshBox) knowsMore(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	hashed := filepath.Join(dir, "hashed")
	rsa := strings.Fields(s.box.run(t, "cat", "/etc/ssh/ssh_host_rsa_key.pub"))
	writeFile(t, hashed, "attn-test-box "+rsa[0]+" "+rsa[1]+"\n")
	if out, err := exec.CommandContext(t.Context(), "ssh-keygen", "-H", "-f", hashed).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen -H: %v\n%s", err, out)
	}
	line, err := os.ReadFile(hashed)
	if err != nil {
		t.Fatal(err)
	}
	key := s.awaitHostKey(t)
	head, tail := "# the test's own\n\nold.example,192.0.2.7 "+key+" its comment\n", "[attn-test-box]:2222 "+rsa[0]+" "+rsa[1]+"\n"
	writeFile(t, s.known, head+"attn-test-box "+key+"\n"+string(line)+tail)
	return head + tail
}

// knownByRSA has box known by its RSA key alone, now being the ed25519 one
// ssh fetches: attn says that the RSA one is the key you trust, and, where
// the ssh config has ssh ask for the other first and so refuse box, that and
// not that all is well. The known hosts file and the config are put back.
func (s *sshBox) knownByRSA(t *testing.T, now string) {
	t.Helper()
	known := s.readKnown(t)
	b, err := os.ReadFile(s.config)
	if err != nil {
		t.Fatal(err)
	}
	config := string(b)
	pub := strings.Fields(s.box.run(t, "cat", "/etc/ssh/ssh_host_rsa_key.pub"))
	rsa := "RSA " + strings.Fields(s.box.run(t, "ssh-keygen", "-l", "-f", "/etc/ssh/ssh_host_rsa_key.pub"))[1]
	rsaAlone := "attn-test-box " + pub[0] + " " + pub[1] + "\n"
	writeFile(t, s.known, rsaAlone)
	want := "box: box's host key is one you trust, " + rsa + ": there is nothing to replace; its " + now + " is new to ssh\n"
	if out, code := s.attn(t, "host", "key", "box"); code != 0 || !strings.Contains(out, want) {
		t.Errorf("known by its RSA key: exit %d\n%s\nwant %s", code, out, want)
	}
	writeFile(t, s.config, strings.Replace(config, "Host box\n", "Host box\n  HostKeyAlgorithms ssh-ed25519,rsa-sha2-512,rsa-sha2-256\n", 1))
	want = "attn: box: needs you: ssh knows box by " + rsa + ", which is its key still, but HostKeyAlgorithms in your ssh config has ssh ask for its " + now + ", which you don't trust: "
	_, nowFP, _ := strings.Cut(now, " ")
	for _, args := range [][]string{{"host", "key", "box"}, {"host", "key", "box", "--replace-host-key", nowFP}} {
		if out, code := s.attn(t, args...); code == 0 || !strings.Contains(out, want) {
			t.Errorf("attn %q, asked for another: exit %d\n%s\nwant %s", args, code, out, want)
		}
	}
	if got := s.readKnown(t); got != rsaAlone {
		t.Errorf("a key you trust wrote the known hosts file:\n%s", got)
	}
	writeFile(t, s.known, known)
	writeFile(t, s.config, config)
}

// rebuilt gives sshd in the container new host keys, as a machine rebuilt
// has, ends attn's connection to it, and returns its new ed25519 key as
// hostKey does.
func (s *sshBox) rebuilt(t *testing.T) string {
	t.Helper()
	was := s.hostKey(t)
	s.box.run(t, "sh", "-c", "rm /etc/ssh/ssh_host_*_key* && ssh-keygen -A && pkill -HUP -o -x sshd")
	s.endMaster(t)
	now := s.hostKey(t)
	if now == was {
		t.Fatal("sshd has the same key still")
	}
	return now
}

// hostKey is the container's ed25519 host key as its own ssh-keygen -l says
// it: its type and fingerprint.
func (s *sshBox) hostKey(t *testing.T) string {
	t.Helper()
	listed := strings.Fields(s.box.run(t, "ssh-keygen", "-l", "-f", "/etc/ssh/ssh_host_ed25519_key.pub"))
	if len(listed) < 2 || !strings.HasPrefix(listed[1], "SHA256:") {
		t.Fatalf("sshd's ssh-keygen -l: %q", listed)
	}
	return "ED25519 " + listed[1]
}

func (s *sshBox) readKnown(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(s.known)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// knows checks the known hosts file holds others, as they were, then box's
// key alone, and that n copies of it are kept, the newest as it was (was).
func (s *sshBox) knows(t *testing.T, others string, n int, was string) {
	t.Helper()
	if got, want := s.readKnown(t), others+"attn-test-box "+s.awaitHostKey(t)+"\n"; got != want {
		t.Errorf("the known hosts file:\n%s\nwant\n%s", got, want)
	}
	kept, err := filepath.Glob(s.known + ".attn-*")
	if err != nil || len(kept) != n {
		t.Fatalf("the copies kept: %q, %v; want %d", kept, err, n)
	}
	if b, err := os.ReadFile(slices.Max(kept)); err != nil || string(b) != was {
		t.Errorf("the newest copy: %q, %v; want %q", b, err, was)
	}
}

// againKnown adds the machine under a second name, which ssh doesn't know:
// it is refused for want of a yes, now said to be the key trusted for its
// first name, and nothing is written.
func (s *sshBox) againKnown(t *testing.T, now string) {
	t.Helper()
	was := s.readKnown(t)
	appendTo(t, s.config, "Host again\n  HostName 127.0.0.1\n  Port "+strings.TrimSpace(fieldOf(t, s.config, "Port"))+"\n  User dev\n  IdentityFile "+s.secrets+
		"\n  IdentitiesOnly yes\n  IdentityAgent none\n  UserKnownHostsFile "+s.known+"\n")
	want := "attn: again: needs you: again's host key is new to ssh: " + now + ", the key you trust for attn-test-box; if it is the host's, --host-key "
	if out, code := s.attn(t, "host", "add", "again", "ssh", "again"); code == 0 || !strings.Contains(out, want) {
		t.Errorf("a second name: exit %d\n%s\nwant %s", code, out, want)
	}
	if got := s.readKnown(t); got != was {
		t.Errorf("a second name wrote the known hosts file:\n%s", got)
	}
}
