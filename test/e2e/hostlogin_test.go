//go:build e2e

package e2e

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/vt"

	"github.com/samsar/attn/internal/model"
)

// loginBack is how soon the board has its terminal back once a login ended.
// The master the login leaves up lives on for minutes: the board mustn't
// wait for it.
const loginBack = 2 * time.Second

// A host that asks you for what it wants, added, held and reconnected from
// the board. Its password first: the add fails needing a login, A has ssh
// ask for it on the board's own terminal, a wrong one said there and the
// right one going on with the add; the login's connection ended, the host
// needs one again, which N does, ctrl+c leaving it, and attn host login in a
// terminal too, the daemon dialing the host at once either way. Then a key
// with a passphrase, and an ssh agent of the test's: unlocked once, attn
// logs in by itself from then on. Last, an agent holding more keys than the
// host allows, which cuts ssh off before it could ask: A and N log in
// offering none. Neither password nor passphrase reaches attn's home, there
// or here, a command line or the terminal.
func TestAHostThatAsks(t *testing.T) {
	boardOnMacOS(t)
	arch := os.Getenv(sshLinuxEnv)
	if arch == "" {
		t.Skipf("%s isn't set; make test-ssh-linux sets it", sshLinuxEnv)
	}
	s := newSSHBox(t, "password", arch)
	password, wrong, passphrase := rand.Text(), rand.Text(), rand.Text()
	secrets := []string{password, wrong, passphrase}
	commandLines := watchCommandLines(t)
	port := strings.TrimSpace(fieldOf(t, s.config, "Port"))
	host := "Host box\n  HostName 127.0.0.1\n  Port " + port + "\n  User dev\n  HostKeyAlias attn-test-box\n  IdentitiesOnly yes\n" +
		"  UserKnownHostsFile " + s.known + "\n"

	s.passwordOf(t, password)
	writeFile(t, s.config, host+"  IdentityFile none\n  IdentityAgent none\n  PubkeyAuthentication no\n")
	before := s.homeListing(t)
	b := s.hostsBoard(t)
	addAsks(t, b, "needs you: ssh can't log in to box by itself", "logs in and tries again")
	b.send(t, "A")
	b.waitFor(t, "ssh asking in the board's place", asksIn("box", "dev@attn-test-box's password:"))
	b.send(t, wrong+"\r")
	b.waitFor(t, "a wrong password said", func(screen string) bool {
		return asksIn("box", "Permission denied, please try again.")(screen) && strings.Count(screen, "'s password:") == 2
	})
	b.send(t, password+"\r")
	b.waitRow(t, "box", "adding")
	s.cameBack(t, "ok", 1)
	s.added(t, b)

	s.endMaster(t)
	b.waitRow(t, "box", "offline", "needs a login")
	b.waitFor(t, "the status bar", showsAll("N log in"))
	if h := hostNamed(t, s.bin, s.env, "box", model.HostOffline); !h.NeedsLogin || !strings.HasSuffix(h.Why, ": attn host login box asks you") {
		t.Errorf("box, its login ended: %+v", h)
	}
	b.send(t, "N")
	b.waitFor(t, "ssh asking for the login", asksIn("box", "'s password:"))
	b.send(t, "\x03")
	b.waitFor(t, "Hosts again, the login left", showsAll("box still needs a login", "needs a login"))
	s.cameBack(t, "left", 1)
	b.send(t, "N")
	b.waitFor(t, "ssh asking for the login again", asksIn("box", "'s password:"))
	b.send(t, password+"\r")
	b.waitFor(t, "box connected", showsAll("box connected: N starts an agent there"))
	s.cameBack(t, "ok", 2)
	b.waitRow(t, "box", "connected")
	if err := s.conn().Check(t.Context()); err != nil {
		t.Errorf("the login's master, once the board is back: %v", err)
	}

	s.endMaster(t)
	b.waitRow(t, "box", "offline", "needs a login")
	login := runIn(t, exec.Command(s.bin, "host", "login", "box"), append(slices.Clone(s.env), "TERM=xterm-256color"))
	login.waitFor(t, "ssh asking in a terminal", showsAll("dev@attn-test-box's password:"))
	login.send(t, password+"\r")
	if err := login.exited(t); err != nil || !login.wrote("box: logged in: attn asks for nothing there while the connection holds") {
		t.Errorf("attn host login box: %v\n%s", err, login.written())
	}
	b.waitRow(t, "box", "connected")
	quitsClean(t, b, secrets)
	s.keepsNoSecrets(t, secrets)
	s.remove(t, before)

	// A key with a passphrase, which attn's own ssh can't unlock, and an
	// agent that holds nothing yet.
	key := s.lockedKey(t, passphrase)
	s.env = append(s.env, "SSH_AUTH_SOCK="+ownAgent(t, 0))
	before = s.homeListing(t)
	stopDaemon(t, s.bin, s.env, s.h, daemonPID(t, s.h))
	writeFile(t, s.config, host+"  IdentityFile "+key+"\n  PasswordAuthentication no\n")
	b = s.hostsBoard(t)
	addAsks(t, b, "needs you: ssh can't log in to box by itself", "logs in and tries again")
	b.send(t, "A")
	b.waitFor(t, "ssh asking for the passphrase", asksIn("box", "Enter passphrase for key '"))
	b.send(t, passphrase+"\r")
	b.waitRow(t, "box", "adding")
	s.cameBack(t, "ok", 4)
	s.added(t, b)
	connected := s.logged(t, "host connected")
	s.endMaster(t)
	waitUntil(t, "attn to log in by itself, the key in the agent", func() bool { return s.logged(t, "host connected") > connected })
	b.waitRow(t, "box", "connected")
	if n := s.logged(t, "host login"); n != 5 {
		t.Errorf("%d logins logged, want five: none of them attn's own", n)
	}
	quitsClean(t, b, secrets)
	s.keepsNoSecrets(t, secrets)
	s.remove(t, before)

	s.env = append(s.env, "SSH_AUTH_SOCK="+ownAgent(t, 8))
	before = s.homeListing(t)
	stopDaemon(t, s.bin, s.env, s.h, daemonPID(t, s.h))
	writeFile(t, s.config, strings.Replace(host, "IdentitiesOnly yes", "IdentitiesOnly no", 1))
	b = s.hostsBoard(t)
	addAsks(t, b, "needs you: ssh offers box more keys than it allows", "logs in, offering it none of your keys, and tries again")
	b.send(t, "A")
	b.waitFor(t, "ssh asking for the password, no key offered", asksIn("box", "'s password:"))
	b.send(t, password+"\r")
	b.waitRow(t, "box", "adding")
	s.added(t, b)
	s.endMaster(t)
	b.waitRow(t, "box", "offline", "needs a login")
	b.send(t, "N")
	b.waitFor(t, "ssh asking for the login, no key offered", asksIn("box", "'s password:"))
	b.send(t, password+"\r")
	b.waitFor(t, "box connected", showsAll("box connected: N starts an agent there"))
	quitsClean(t, b, secrets)
	s.keepsNoSecrets(t, secrets)
	s.remove(t, before)

	for _, line := range commandLines() {
		for i, secret := range secrets {
			if strings.Contains(line, secret) {
				t.Errorf("a command line held secret %d of the test's", i+1)
			}
		}
	}
}

// asksIn is ssh asking for a login of host in the board's place: none of
// Hosts, and each of texts.
func asksIn(host string, texts ...string) func(screen string) bool {
	all := showsAll(append([]string{"Logging in to " + host, "what you type goes to ssh alone", "ctrl+c goes back to the board"}, texts...)...)
	return func(screen string) bool { return all(screen) && !strings.Contains(screen, "NAME") }
}

// hostsBoard is the board in Hosts, on a terminal of 200 columns.
func (s *sshBox) hostsBoard(t *testing.T) *attached {
	t.Helper()
	b := runOn(t, exec.Command(s.bin), append(slices.Clone(s.env), "TERM=xterm-256color"), vt.NewSafeEmulator(200, 40))
	b.waitFor(t, "the board", showsAll("? keys"))
	b.send(t, "3")
	b.waitRow(t, model.HostLocal, "connected")
	return b
}

// addAsks adds box by ssh in the board's form, which fails for a login, as
// why says: its row, status bar and details say so, and what A does (fix).
func addAsks(t *testing.T, b *attached, why, fix string) {
	t.Helper()
	b.send(t, "A")
	b.waitFor(t, "the form", showsAll("Add a host"))
	b.send(t, "box\t\x1b[C\tbox")
	b.waitFor(t, "the form by ssh", showsAll("‹ one you reach by ssh ›", "destination box"))
	b.send(t, "\r")
	b.waitRow(t, "box", "failed", why)
	b.waitFor(t, "the status bar", showsAll("A log in"))
	b.waitFor(t, "the toast to go", func(screen string) bool { return !strings.Contains(screen, "Couldn't add box") })
	b.send(t, "d")
	b.waitFor(t, "its details", showsAll("fix A, with box selected, "+fix))
	b.send(t, "\x1b")
	b.waitRow(t, "box", "failed")
}

// added waits for the add the login let on to end with box connected, still
// by that login: nothing asked for another.
func (s *sshBox) added(t *testing.T, b *attached) {
	t.Helper()
	if h := hostWithin(t, s.bin, s.env, "box", model.HostConnected, 3*time.Minute); h.Kind != model.HostKindSSH || h.SSH != "box" || h.NeedsLogin {
		t.Errorf("box added: %+v", h)
	}
	b.waitRow(t, "box", "connected")
	b.waitFor(t, "the toast", showsAll("box added: connected"))
	b.waitFor(t, "the toast to go", func(screen string) bool { return !strings.Contains(screen, "box added") })
}

// cameBack checks the daemon's log says n logins ended so, the last no
// longer ago than the board may take to have its terminal back.
func (s *sshBox) cameBack(t *testing.T, ended string, n int) {
	t.Helper()
	now := time.Now()
	log, err := os.ReadFile(s.h.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	var logins []time.Time
	for line := range strings.Lines(string(log)) {
		var said struct {
			Time             time.Time
			Msg, Host, Ended string
		}
		if json.Unmarshal([]byte(line), &said) == nil && said.Msg == "host login" && said.Host == "box" && said.Ended == ended {
			logins = append(logins, said.Time)
		}
	}
	if len(logins) != n {
		t.Fatalf("the daemon's log says %d logins ended %s, want %d", len(logins), ended, n)
	}
	if took := now.Sub(logins[n-1]); took > loginBack {
		t.Errorf("the board came back %s after its login ended, want within %s", took, loginBack)
	}
}

// endMaster ends attn's connection to box, as a network that went does.
func (s *sshBox) endMaster(t *testing.T) {
	t.Helper()
	if err := s.conn().Exit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// quitsClean quits b, whose terminal then holds no prompt of ssh's, on its
// screen or scrolled off it, and was never sent one of secrets.
func quitsClean(t *testing.T, b *attached, secrets []string) {
	t.Helper()
	b.send(t, "\x03")
	if err := b.exited(t); err != nil {
		t.Errorf("the board ended: %v", err)
	}
	left := scrolled(b)
	for _, prompt := range []string{"Logging in to", "password:", "passphrase", "Permission denied, please"} {
		if strings.Contains(left, prompt) {
			t.Errorf("the terminal is left with %q:\n%s", prompt, left)
		}
	}
	for i, secret := range secrets {
		if b.wrote(secret) {
			t.Errorf("the terminal was sent secret %d of the test's", i+1)
		}
	}
}

// scrolled is what b's terminal holds: its screen, then what scrolled off it.
func scrolled(b *attached) string {
	var text strings.Builder
	text.WriteString(ansi.Strip(b.emu.Render()))
	for i := range b.emu.ScrollbackLen() {
		for x := range b.emu.Width() {
			if c := b.emu.ScrollbackCellAt(x, i); c != nil {
				text.WriteString(c.Content)
			}
		}
	}
	return text.String()
}

// keepsNoSecrets checks no file of attn's home here, its database and logs
// among them, nor of its home on box, holds one of secrets.
func (s *sshBox) keepsNoSecrets(t *testing.T, secrets []string) {
	t.Helper()
	held := map[string]string{"~/.attn on box": s.home(t, "find ~/.attn -type f ! -path '*/builds/*' -exec cat {} +")}
	err := filepath.WalkDir(s.h.Path, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(path)
		if os.IsNotExist(err) { // a temporary file the daemon was done with
			return nil
		}
		held[path] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{s.h.DB(), s.h.DaemonLog()} {
		if held[name] == "" {
			t.Errorf("%s wasn't looked at", name)
		}
	}
	for name, data := range held {
		for i, secret := range secrets {
			if strings.Contains(data, secret) {
				t.Errorf("%s holds secret %d of the test's", name, i+1)
			}
		}
	}
}

// passwordOf gives dev password in the container, by a pipe.
func (s *sshBox) passwordOf(t *testing.T, password string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), s.box.docker, "exec", "-i", s.box.name, "chpasswd")
	cmd.Stdin = strings.NewReader("dev:" + password + "\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("chpasswd: %v\n%s", err, out)
	}
}

// lockedKey is a new key box takes for dev, locked with passphrase, which
// ssh-keygen asks an SSH_ASKPASS of the test's for.
func (s *sshBox) lockedKey(t *testing.T, passphrase string) string {
	t.Helper()
	dir := t.TempDir()
	key, says, asks := filepath.Join(dir, "locked"), filepath.Join(dir, "says"), filepath.Join(dir, "asks")
	writeFile(t, says, passphrase+"\n")
	if err := os.WriteFile(asks, []byte("#!/bin/sh\nexec cat '"+says+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "ssh-keygen", "-q", "-t", "ed25519", "-C", "attn-test-locked", "-f", key)
	cmd.Env = append(os.Environ(), "SSH_ASKPASS="+asks, "SSH_ASKPASS_REQUIRE=force")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v\n%s", err, out)
	}
	pub, err := os.ReadFile(key + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	s.box.write(t, "/home/dev/.ssh/authorized_keys", string(pub))
	return key
}

// ownAgent runs an ssh-agent of the test's own until it ends, holding as many
// new keys as asked, which no host takes, and returns its socket.
func ownAgent(t *testing.T, keys int) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "attn")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "agent")
	agent := exec.Command("ssh-agent", "-D", "-a", socket)
	if err := agent.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = agent.Process.Kill()
		_ = agent.Wait()
	})
	waitUntil(t, "the test's ssh-agent", func() bool {
		_, err := os.Stat(socket)
		return err == nil
	})
	for i := range keys {
		key := filepath.Join(dir, "key"+strconv.Itoa(i))
		for _, argv := range [][]string{{"ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "attn-test", "-f", key}, {"ssh-add", "-q", key}} {
			cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...)
			cmd.Env = append(os.Environ(), "SSH_AUTH_SOCK="+socket)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%s: %v\n%s", argv[0], err, out)
			}
		}
	}
	return socket
}

// watchCommandLines reads every command line on this Mac again and again
// until the test asks for what it saw.
func watchCommandLines(t *testing.T) func() []string {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	seen := make(chan []string, 1)
	go func() {
		lines := map[string]bool{}
		for ctx.Err() == nil {
			out, err := exec.CommandContext(ctx, "ps", "-axww", "-o", "command=").Output()
			if err == nil {
				for line := range strings.Lines(string(out)) {
					lines[line] = true
				}
			}
			select {
			case <-ctx.Done():
			case <-time.After(100 * time.Millisecond):
			}
		}
		all := make([]string, 0, len(lines))
		for line := range lines {
			all = append(all, line)
		}
		seen <- all
	}()
	return func() []string {
		stop()
		all := <-seen
		if !slices.ContainsFunc(all, func(line string) bool { return strings.Contains(line, "BatchMode=no") }) {
			t.Error("the command lines seen hold no login's ssh")
		}
		return all
	}
}

// fieldOf is the value ssh config file gives key.
func fieldOf(t *testing.T, file, key string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(b)) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), key+" "); ok {
			return value
		}
	}
	t.Fatalf("%s names no %s", file, key)
	return ""
}

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}
