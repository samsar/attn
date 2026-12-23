package sshconn

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// keySSH writes an ssh that answers -G with known as the first of its
// UserKnownHostsFile, and otherwise, as a fetch, appends the file key
// names to the UserKnownHostsFile its options give, then says body's
// words and exits as body does. It records its argv, the fetch's file and
// that file's folder as ls -ld lists it.
type keySSH struct {
	path, argv, fetchedTo, folder string
}

func newKeySSH(t *testing.T, known, key, body string) keySSH {
	t.Helper()
	dir := t.TempDir()
	k := keySSH{path: filepath.Join(dir, "ssh"), argv: filepath.Join(dir, "argv"), fetchedTo: filepath.Join(dir, "to"), folder: filepath.Join(dir, "folder")}
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + k.argv + "\n" +
		"if [ \"$1\" = -G ]; then printf 'user dev\\nuserknownhostsfile %s %s2\\n' '" + known + "' '" + known + "'; exit 0; fi\n" +
		"kh=\nfor a in \"$@\"; do case $a in UserKnownHostsFile=*) kh=${a#UserKnownHostsFile=} ;; esac; done\n" +
		"printf '%s\\n' \"$kh\" > " + k.fetchedTo + "\nls -ld \"$(dirname \"$kh\")\" > " + k.folder + "\n" +
		"[ -f '" + key + "' ] && cat '" + key + "' >> \"$kh\"\n" + body + "\n"
	if err := os.WriteFile(k.path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return k
}

// keygen makes a throwaway key of typ in dir and returns its public half
// as a known_hosts line's type and key, and its fingerprint as ssh-keygen
// -l prints it.
func keygen(t *testing.T, dir, typ string) (pub, fp string) {
	t.Helper()
	key := filepath.Join(dir, "key-"+typ)
	sshKeygen(t, dir, "-q", "-t", typ, "-N", "", "-C", "attn-test", "-f", key)
	b, err := os.ReadFile(key + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(b))
	out := strings.Fields(sshKeygen(t, dir, "-l", "-f", key+".pub"))
	return fields[0] + " " + fields[1], out[1]
}

// sshKeygen runs ssh-keygen with args, in dir and with it for a home, and
// returns what it printed.
func sshKeygen(t *testing.T, dir string, args ...string) string {
	t.Helper()
	path, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("no ssh-keygen")
	}
	cmd := exec.CommandContext(t.Context(), path, args...)
	cmd.Dir, cmd.Env = dir, []string{"HOME=" + dir, "PATH=/usr/bin:/bin"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ssh-keygen %q: %v\n%s", args, err, out)
	}
	return string(out)
}

// A fetch is ssh with a key it hasn't seen taken into a file of attn's
// alone, offering no way to log in, through no master, nothing forwarded,
// -F where a config is named, whatever the connection takes for its other
// calls.
func TestTheFetchArgv(t *testing.T) {
	want := []string{"/usr/bin/ssh", "-T", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=accept-new",
		"-o", "UserKnownHostsFile=/t/k/known_hosts", "-o", "GlobalKnownHostsFile=/dev/null", "-o", "UpdateHostKeys=no",
		"-o", "PreferredAuthentications=none", "-o", "ConnectTimeout=15", "-o", "ConnectionAttempts=1",
		"-o", "ControlMaster=no", "-o", "ControlPath=none", "-o", "ForwardAgent=no", "-o", "ForwardX11=no", "-o", "ClearAllForwardings=yes",
		"-o", "PermitLocalCommand=no", "-o", "RemoteCommand=none", "-o", "RequestTTY=no", "-o", "LogLevel=ERROR",
		"--", "dev@box", "true"}
	for _, newKey := range []bool{false, true} {
		c := New(Options{Destination: "dev@box", ControlDir: "/h/ssh", AcceptNewKey: newKey})
		if got := c.fetchArgv("/t/k/known_hosts"); !slices.Equal(got, want) {
			t.Errorf("new keys taken %v:\n got %q\nwant %q", newKey, got, want)
		}
	}
	c := New(Options{Destination: "box", ControlDir: "/h/ssh", Config: "/tmp/t/config"})
	if got := c.fetchArgv("/t/k/known_hosts"); !slices.Equal(got[len(got)-5:], []string{"-F", "/tmp/t/config", "--", "box", "true"}) {
		t.Errorf("with a config: %q", got)
	}
}

// A fingerprint is ssh-keygen -l's, for an ed25519 key and an RSA one,
// written for a host, a host and port, or hashed; a line that isn't a key
// as ssh writes one is refused.
func TestFingerprints(t *testing.T) {
	dir := t.TempDir()
	ed, edFP := keygen(t, dir, "ed25519")
	rsa, rsaFP := keygen(t, dir, "rsa")
	known := filepath.Join(dir, "known_hosts")
	lines := []string{"box " + ed, "[127.0.0.1]:2222 " + rsa, "box,10.0.0.7 " + ed}
	if err := os.WriteFile(known, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	listed := sshKeygen(t, dir, "-l", "-f", known)
	if !strings.Contains(listed, edFP) || !strings.Contains(listed, rsaFP) || !ValidFingerprint(edFP) || ValidFingerprint(edFP+"=") {
		t.Errorf("ssh-keygen -l:\n%s\nthe keys' own %s, %s", listed, edFP, rsaFP)
	}
	for _, hash := range []bool{false, true} {
		if hash {
			sshKeygen(t, dir, "-H", "-f", known)
			listed = sshKeygen(t, dir, "-l", "-f", known)
		}
		lines := strings.Split(strings.TrimSpace(read(t, known)), "\n")
		said := strings.Split(strings.TrimSpace(listed), "\n")
		if len(lines) != len(said) || len(lines) < 3 {
			t.Fatalf("hashed %v: %q, listed %q", hash, lines, said)
		}
		for i, line := range lines {
			typ, fp, err := lineKey(line)
			want := strings.Fields(said[i])
			if err != nil || fp != want[1] || "("+typ+")" != want[len(want)-1] || (hash && !strings.HasPrefix(line, "|1|")) {
				t.Errorf("%q: %s %s, %v; ssh-keygen -l says %q", line, typ, fp, err, want)
			}
		}
	}
	other := strings.Fields(ed)[1]
	for _, odd := range []string{"box", "box ssh-ed25519", "@cert-authority *.example " + ed, "box ssh-rsa " + other, "box ssh-ed25519 !!!", "box\t" + ed + "\x1b[2J"} {
		if typ, fp, err := lineKey(odd); err == nil {
			t.Errorf("%q read as %s %s", odd, typ, fp)
		}
	}
}

// A fetch is the line or lines ssh wrote, whatever its exit, in a folder of
// its own (0700) that is gone after; two keys are refused, and none is a
// failure in ssh's words.
func TestFetchKey(t *testing.T) {
	dir := t.TempDir()
	ed, fp := keygen(t, dir, "ed25519")
	one, two := filepath.Join(dir, "one"), filepath.Join(dir, "two")
	if err := os.WriteFile(one, []byte("[box]:2222 "+ed+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rsa, _ := keygen(t, dir, "rsa")
	if err := os.WriteFile(two, []byte("box "+ed+"\nbox "+rsa+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	denied := "echo 'dev@box: Permission denied (publickey).' >&2; exit 255"
	k := newKeySSH(t, "/nowhere", one, denied)
	key, err := conn(t, k.path).FetchKey(t.Context())
	if err != nil || key.Fingerprint != fp || key.Type != "ED25519" || !slices.Equal(key.Lines, []string{"[box]:2222 " + ed}) || key.String() != "ED25519 "+fp {
		t.Errorf("FetchKey = %+v, %v", key, err)
	}
	to := strings.TrimSpace(read(t, k.fetchedTo))
	if _, err := os.Stat(filepath.Dir(to)); !errors.Is(err, os.ErrNotExist) || !strings.HasPrefix(read(t, k.folder), "drwx------") {
		t.Errorf("the fetch's folder %s, after it: %v; as it ran: %s", to, err, read(t, k.folder))
	}
	if _, err := conn(t, newKeySSH(t, "/nowhere", one, "exit 0").path).FetchKey(t.Context()); err != nil {
		t.Errorf("a host that lets anyone in: %v", err)
	}
	if _, err := conn(t, newKeySSH(t, "/nowhere", two, denied).path).FetchKey(t.Context()); err == nil || !strings.Contains(err.Error(), "two keys") {
		t.Errorf("two keys: %v", err)
	}
	for body, says := range map[string]string{
		"echo 'ssh: connect to host box port 22: Connection refused' >&2; exit 255": "ssh couldn't fetch dev@box's host key: ssh: connect to host box port 22: Connection refused",
		"exit 255": "ssh couldn't fetch dev@box's host key: it wrote none (exit status 255)",
		"printf 'Host key for gw.example has changed and you have requested strict checking.\\nHost key verification failed.\\nConnection closed by UNKNOWN port 65535\\n' >&2; exit 255": "needs you: ssh refuses the key of a host on the way to dev@box (ProxyJump), not its own: " +
			"Host key for gw.example has changed and you have requested strict checking. · Host key verification failed. · Connection closed by UNKNOWN port 65535: ssh to that one by hand first",
		"printf 'Offending ED25519 key in KnownHostsCommand-HOSTNAME:1\\nHost key for box has changed and you have requested strict checking.\\nHost key verification failed.\\n' >&2; exit 255": "needs you: ssh refuses a host key on reaching dev@box, as KnownHostsCommand in your ssh config gives another, which attn doesn't write: " +
			"Offending ED25519 key in KnownHostsCommand-HOSTNAME:1 · Host key for box has changed and you have requested strict checking. · Host key verification failed.: put that right by hand once you know why it changed",
		"printf 'Host key ED25519 SHA256:x revoked by file /k\\nHost key verification failed.\\n' >&2; exit 255": "ssh couldn't fetch dev@box's host key: Host key ED25519 SHA256:x revoked by file /k · Host key verification failed.",
	} {
		if _, err := conn(t, newKeySSH(t, "/nowhere", "/no-key", body).path).FetchKey(t.Context()); err == nil || err.Error() != says {
			t.Errorf("no key fetched: %v, want %q", err, says)
		}
	}
}

// Trusting fetches the key again and appends exactly ssh's line to the
// first known hosts file, its folder made 0700 and the file 0600 where
// missing, after a newline where the file doesn't end in one, and says
// where from ~; another key than the one shown writes nothing.
func TestTrustKey(t *testing.T) {
	keys := t.TempDir()
	ed, fp := keygen(t, keys, "ed25519")
	line := "[box]:2222 " + ed
	fetched := filepath.Join(keys, "fetched")
	if err := os.WriteFile(fetched, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, before, after string
		exists              bool
	}{
		{"no file, no folder", "", line + "\n", false},
		{"an empty file", "", line + "\n", true},
		{"a file ending in a newline", "other ssh-ed25519 AAAA\n", "other ssh-ed25519 AAAA\n" + line + "\n", true},
		{"a file without one", "other ssh-ed25519 AAAA", "other ssh-ed25519 AAAA\n" + line + "\n", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			cn := conn(t, "/no-ssh")
			known := filepath.Join(cn.home(), ".ssh", "known_hosts")
			cn.opts.SSH = newKeySSH(t, known, fetched, "exit 255").path
			if c.exists {
				if err := os.MkdirAll(filepath.Dir(known), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(known, []byte(c.before), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			trusted, err := cn.TrustKey(t.Context(), fp)
			if err != nil || trusted.File != known || trusted.Shown != "~/.ssh/known_hosts" || trusted.Key.Fingerprint != fp {
				t.Fatalf("TrustKey = %+v, %v", trusted, err)
			}
			if got := read(t, known); got != c.after {
				t.Errorf("known_hosts:\n%q\nwant\n%q", got, c.after)
			}
			file, err := os.Stat(known)
			folder, ferr := os.Stat(filepath.Dir(known))
			if err != nil || ferr != nil || (!c.exists && (file.Mode().Perm() != 0o600 || folder.Mode().Perm() != 0o700)) ||
				(c.exists && file.Mode().Perm() != 0o644) {
				t.Errorf("modes: %v %v, %v %v", file.Mode(), err, folder.Mode(), ferr)
			}
		})
	}

	cn := conn(t, "/no-ssh")
	known := filepath.Join(cn.home(), "known_hosts")
	cn.opts.SSH = newKeySSH(t, known, fetched, "exit 255").path
	other := "SHA256:" + strings.Repeat("A", 43)
	_, err := cn.TrustKey(t.Context(), other)
	if wrong, ok := errors.AsType[*OtherKeyError](err); !ok || wrong.Key.Fingerprint != fp || wrong.Want != other {
		t.Errorf("another key: %v", err)
	}
	if _, err := os.Stat(known); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("another key wrote %s: %v", known, err)
	}
	if err := os.WriteFile(known, []byte("kept\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := cn.TrustKey(t.Context(), other); err == nil || read(t, known) != "kept\n" {
		t.Errorf("another key, a file there: %v, %q", err, read(t, known))
	}
}

// The file a key is added to is the first ssh -G names, expanded as ssh
// prints it, a ~ ssh left taken as the home; a path with a space in it is
// one; none, /dev/null, and a path that isn't absolute are refused.
func TestFirstKnownHosts(t *testing.T) {
	for _, c := range []struct{ files, want string }{
		{"/h/.ssh/known_hosts /h/.ssh/known_hosts2", "/h/.ssh/known_hosts"},
		{"~/.ssh/known_hosts ~/.ssh/known_hosts2", "/home/dev/.ssh/known_hosts"},
		{"/Users/Dev Name/.ssh/known_hosts /Users/Dev Name/.ssh/known_hosts2", "/Users/Dev Name/.ssh/known_hosts"},
		{"/a/kh", "/a/kh"},
		{"none", ""},
		{"/dev/null", ""},
		{"known_hosts", ""},
	} {
		got, err := firstKnownHosts(c.files, "/home/dev")
		if got != c.want || (c.want == "") != (err != nil) {
			t.Errorf("%q: %q, %v; want %q", c.files, got, err, c.want)
		}
	}
}

// The system's ssh -G, given a config of the test's alone, names the file
// that config gives, never one of yours; it writes nothing.
func TestKnownHostsAsSSHSays(t *testing.T) {
	if _, err := os.Stat(Path); err != nil {
		t.Skip("no " + Path)
	}
	dir := t.TempDir()
	config := filepath.Join(dir, "config")
	text := "Host box\n  UserKnownHostsFile \"" + dir + "/a b/kh\" " + dir + "/kh2\nHost nothing\n  UserKnownHostsFile /dev/null\n"
	if err := os.WriteFile(config, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	c := conn(t, Path)
	c.opts.Destination, c.opts.Config = "box", config
	if got, err := c.KnownHosts(t.Context()); err != nil || got != filepath.Join(dir, "a b", "kh") {
		t.Errorf("KnownHosts = %q, %v", got, err)
	}
	c.opts.Destination = "nothing"
	if got, err := c.KnownHosts(t.Context()); err == nil {
		t.Errorf("UserKnownHostsFile /dev/null: %q", got)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Errorf("the test's folder after: %v, %v", entries, err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
