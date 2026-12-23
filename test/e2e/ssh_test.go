//go:build e2e

package e2e

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/vt"
	_ "modernc.org/sqlite"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/sshconn"
	"github.com/samsar/attn/internal/node/wire"
)

// The architecture make test-ssh-linux runs TestAnSSHHost for, and the
// one make test-ssh-linux-systemd runs TestAnSSHHostUnderSystemd for;
// without it, or without Docker, each is skipped.
const (
	sshLinuxEnv   = "ATTN_E2E_SSH_LINUX"
	sshSystemdEnv = "ATTN_E2E_SSH_SYSTEMD"
	// sshImage is make's image of test/linux/sshd.Dockerfile, by target and
	// architecture: attn-test-sshd:plain-arm64.
	sshImage = "attn-test-sshd"
	// profileBin is the folder dev's ~/.bashrc puts first on PATH after
	// its early return for a shell that isn't interactive, as a command
	// ssh runs is: only a login shell's PATH holds it.
	profileBin = "/home/dev/.local/profile-bin"
)

// An Ubuntu 24.04 sshd container with nothing of attn's, reached through
// an ssh config of the test's alone: a push cut off leaves nothing; attn
// host add puts attn there, detached, in the login shell's PATH, its
// doctor saying that its agents start in attn's own tmux, the system's 3.4
// being too old; a node killed is started again in the same epoch; a
// bin/attn taken away is put back at once; a rebuild of another version,
// then one of only another date, is put there by the daemon by itself, by
// hash, the build before kept and the one before it pruned; attn host
// take from another home moves the node to it, this home's daemon then
// refused, and back; attn host remove asks first, then leaves nothing of
// attn's there, the rest of the home byte for byte as it was, and nothing
// of the host on this Mac. Then A in the board's Hosts adds it again by
// ssh, trusting its host key, new to ssh, in attn (addFromHosts).
func TestAnSSHHost(t *testing.T) {
	arch := os.Getenv(sshLinuxEnv)
	if arch == "" {
		t.Skip("make test-ssh-linux runs it, in a container of each architecture")
	}
	s := newSSHBox(t, "plain", arch)
	before := s.homeListing(t)

	// A push cut off: the host's gzip killed as it starts.
	s.box.run(t, "-d", "sh", "-c", "until pkill -KILL -x gzip; do sleep 0.01; done")
	if out, code := s.attn(t, "host", "add", "box", "ssh", "box"); code == 0 || !strings.Contains(out, "box: pushing the build: ") ||
		!strings.Contains(out, "took away the ~/.attn it made there") {
		t.Fatalf("a push cut off: exit %d\n%s", code, out)
	}
	s.noAttnThere(t, before)
	if b, err := os.ReadFile(s.h.Config()); err != nil || strings.Contains(string(b), "box") {
		t.Errorf("config.yaml after a push cut off: %q, %v", b, err)
	}

	out, code := s.attn(t, "host", "add", "box", "ssh", "box")
	if code != 0 || !strings.Contains(out, "box: kept detached: no systemd there\n") ||
		!strings.Contains(out, "box: added to config.yaml; restarted the daemon; box connected\non box:\n") ||
		!strings.Contains(oneSpace(out), "✓ tmux tmux 3.8a, attn's own: the system's 3.4 is too old; attn starts agents with it, replies included\n") {
		t.Fatalf("attn host add: exit %d\n%s", code, out)
	}
	first := s.connectedOn(t, s.linux)
	s.layout(t, first.Hash, 1)
	if path := s.pathOf(t, strings.TrimSpace(s.home(t, "pgrep -u dev -o -f 'attn node [s]erve'"))); !slices.Contains(path, profileBin) {
		t.Errorf("the node's PATH is %q, without the login shell's %s", path, profileBin)
	}
	if got := s.homeListing(t); got != before {
		t.Errorf("the home outside ~/.attn changed:\n%s\nwas\n%s", got, before)
	}
	if err := s.conn().Check(t.Context()); err != nil {
		t.Errorf("the daemon's master: %v", err)
	}
	epoch := s.epoch(t)

	// A node killed: the next dial starts it, in the same epoch.
	s.box.run(t, "pkill", "-KILL", "-f", "attn node serve")
	hostNamed(t, s.bin, s.env, "box", model.HostOffline)
	s.connectedOn(t, s.linux)
	if got := s.epoch(t); got != epoch {
		t.Errorf("the epoch after the node was killed: %s, was %s", got, epoch)
	}

	// bin/attn taken away by hand, then the node killed: the next dial
	// finds no attn there, and the daemon puts it right at once, not after
	// minutes of backoff.
	upgrades := s.logged(t, "host upgraded")
	s.box.run(t, "rm", "/home/dev/.attn/bin/attn")
	s.box.run(t, "pkill", "-KILL", "-f", "attn node serve")
	repairing := time.Now()
	for s.logged(t, "host upgraded") == upgrades {
		if time.Since(repairing) > 30*time.Second {
			t.Fatal("bin/attn isn't put back 30 s after the node was killed")
		}
		time.Sleep(200 * time.Millisecond)
	}
	s.connectedOn(t, s.linux)

	// A rebuild of another version, then a dirty one: only its date
	// differs. The next command's daemon upgrades the node by itself.
	s.build(t, "e2e-ssh-2", "2026-11-17T11:00:00Z")
	if out, code := s.attn(t, "host", "list"); code != 0 || !strings.Contains(out, "replaced the daemon") {
		t.Errorf("after a rebuild: exit %d\n%s", code, out)
	}
	second := s.connectedOn(t, s.linux)
	s.layout(t, second.Hash, 2)
	s.build(t, "e2e-ssh-2", "2026-11-17T12:00:00Z")
	if _, code := s.attn(t, "host", "list"); code != 0 {
		t.Errorf("after a dirty rebuild: exit %d", code)
	}
	third := s.connectedOn(t, s.linux)
	s.layout(t, third.Hash, 2)
	if builds := strings.Fields(s.home(t, "ls ~/.attn/builds")); third.Version != second.Version || third.Hash == second.Hash ||
		!slices.Contains(builds, second.Hash[:16]) || !slices.Contains(builds, third.Hash[:16]) {
		t.Errorf("after a dirty rebuild: %+v, builds %q", third, builds)
	}
	if got := s.epoch(t); got != epoch {
		t.Errorf("the epoch after the upgrades: %s, was %s", got, epoch)
	}
	if b, err := os.ReadFile(s.h.DaemonLog()); err != nil || !strings.Contains(string(b), `"msg":"host upgraded"`) {
		t.Errorf("the daemon's log says no host upgraded: %v", err)
	}
	s.logsHoldNoSecrets(t)
	s.takenByAnother(t)

	if out, code := s.attn(t, "host", "remove", "box"); code == 0 || !strings.Contains(out, "attn host remove asks first") {
		t.Errorf("remove with no terminal: exit %d\n%s", code, out)
	}
	s.connectedOn(t, s.linux)
	s.remove(t, before)
	s.addFromHosts(t)
}

// addFromHosts adds vm, reached as dev@box, with attn's hooks, from the
// board's Hosts, its known hosts file empty: the add fails, its why the
// container's key and fingerprint as sshd's own ssh-keygen -l says them,
// and leaves nothing there or here; A on its row trusts that key, and vm
// is connected, attn's hooks in Claude's settings there, the file holding
// the key's line alone. Before it, attn host add with another fingerprint
// for --host-key is refused, the file untouched. attn host remove then
// leaves the home, those settings included, as it was.
func (s *sshBox) addFromHosts(t *testing.T) {
	t.Helper()
	const settings = "/home/dev/.claude/settings.json"
	appendTo(t, s.config, "Host exe.dev *.exe.xyz\n  ProxyCommand false\n")
	s.box.run(t, "install", "-d", "-m", "700", "-o", "dev", "-g", "dev", filepath.Dir(settings))
	s.box.write(t, settings, "{\n  \"theme\": \"dark\"\n}\n")
	s.box.run(t, "sh", "-c", "chown dev:dev "+settings+" && chmod 600 "+settings)
	before, claude := s.homeListing(t), s.box.run(t, "cat", settings)
	known, err := os.ReadFile(s.known)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.known, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	listed := strings.Fields(s.box.run(t, "ssh-keygen", "-l", "-f", "/etc/ssh/ssh_host_ed25519_key.pub"))
	if len(listed) < 2 || !strings.HasPrefix(listed[1], "SHA256:") {
		t.Fatalf("sshd's ssh-keygen -l: %q", listed)
	}
	fingerprint, newKey := listed[1], "needs you: dev@box's host key is new to ssh: ED25519 "+listed[1]

	wrong := "SHA256:" + strings.Repeat("A", 43)
	if out, code := s.attn(t, "host", "add", "vm", "ssh", "dev@box", "--host-key", wrong); code == 0 ||
		!strings.Contains(out, "attn: vm: "+newKey+", not "+wrong+", which you said to trust; if it is the host's, --host-key "+fingerprint+" trusts it\n") {
		t.Errorf("another key's --host-key: exit %d\n%s", code, out)
	}
	if got, err := os.ReadFile(s.known); err != nil || len(got) != 0 {
		t.Errorf("the known hosts file after another key's --host-key: %q, %v", got, err)
	}
	s.noAttnThere(t, before)

	b := runOn(t, exec.Command(s.bin), append(slices.Clone(s.env), "TERM=xterm-256color"), vt.NewSafeEmulator(200, 40))
	b.waitFor(t, "the board", showsAll("? keys"))
	b.send(t, "3")
	b.waitRow(t, model.HostLocal, "connected")
	b.send(t, "A")
	b.waitFor(t, "the form", showsAll("Add a host", "‹ a new one at exe ›"))
	b.send(t, "vm\t\x1b[C\tdev@box")
	b.waitFor(t, "the form by ssh", showsAll("‹ one you reach by ssh ›", "destination dev@box", "attn puts itself on dev@box over your ssh, and holds it as vm"))
	b.send(t, "\r")
	b.waitRow(t, "vm", "failed", "dev@box", "needs you: dev@box's host key")
	b.waitFor(t, "the toast to go", func(screen string) bool { return !strings.Contains(screen, "Couldn't add vm") })
	b.waitFor(t, "the status bar", showsAll("A trust its key"))
	b.send(t, "d")
	b.waitFor(t, "its details", showsAll("fix A, with vm selected, trusts this key and tries again", "machine one you reach by ssh", "location ssh dev@box"))
	_, details, _ := strings.Cut(detailsText(ansi.Strip(b.emu.Render())), " why ")
	if why, _, _ := strings.Cut(details, " fix "); why != newKey {
		t.Errorf("the failed add's why: %q, want %q", why, newKey)
	}
	s.noAttnThere(t, before)
	if got, err := os.ReadFile(s.h.Config()); err != nil || strings.Contains(string(got), "vm") {
		t.Errorf("config.yaml after the add failed: %q, %v", got, err)
	}
	if got, err := os.ReadFile(s.known); err != nil || len(got) != 0 {
		t.Errorf("the known hosts file after the add failed: %q, %v", got, err)
	}

	b.send(t, "\x1b")
	b.waitRow(t, "vm", "failed")
	b.send(t, "A")
	b.waitRow(t, "vm", "adding", "dev@box")
	if h := hostWithin(t, s.bin, s.env, "vm", model.HostConnected, 3*time.Minute); h.Kind != model.HostKindSSH || h.SSH != "dev@box" {
		t.Errorf("vm added from Hosts: %+v", h)
	}
	b.waitRow(t, "vm", "connected", "dev@box")
	b.waitFor(t, "the toast", showsAll("vm added: connected"))
	b.send(t, "\x03")
	if err := b.exited(t); err != nil {
		t.Errorf("the board ended: %v", err)
	}
	if hooks := s.box.run(t, "cat", settings); !strings.Contains(hooks, `"theme": "dark"`) || !strings.Contains(hooks, "/home/dev/.attn/bin/attn hook Stop") {
		t.Errorf("Claude's settings on vm:\n%s", hooks)
	}
	if got, err := os.ReadFile(s.known); err != nil || string(got) != string(known) {
		t.Errorf("the known hosts file after A trusted the key:\n%q, %v\nwant\n%q", got, err, known)
	}

	if out, code := s.attn(t, "host", "remove", "vm", "--yes"); code != 0 || !strings.Contains(out, "vm: attn's hooks taken out of "+settings) {
		t.Fatalf("attn host remove vm: exit %d\n%s", code, out)
	}
	if got := s.box.run(t, "cat", settings); got != claude {
		t.Errorf("Claude's settings after the remove:\n%s\nwere\n%s", got, claude)
	}
	s.noAttnThere(t, before)
}

// detailsText is a details screen's text inside its box, its lines joined
// by a space, runs of spaces one.
func detailsText(screen string) string {
	var lines []string
	for line := range strings.SplitSeq(screen, "\n") {
		lines = append(lines, strings.Trim(line, " │"))
	}
	return oneSpace(strings.Join(lines, " "))
}

// The same container with systemd as its init, lingering on and no user
// D-Bus: attn host add keeps the node by its transient unit, in the login
// shell's PATH, which starts it again when it is killed and runs the new
// build after an upgrade, in the PATH the login shell then sets; a
// bin/attn taken away, the unit restarted, is put back at once; no file
// of attn's goes to ~/.config. attn host remove leaves no unit,
// lingering as it was, and the home as it was. With lingering off, an add
// without a terminal runs the node detached, naming sudo loginctl.
func TestAnSSHHostUnderSystemd(t *testing.T) {
	arch := os.Getenv(sshSystemdEnv)
	if arch == "" {
		t.Skip("make test-ssh-linux-systemd runs it, in a privileged container")
	}
	s := newSSHBox(t, "systemd", arch)
	before := s.homeListing(t)
	out, code := s.attn(t, "host", "add", "box", "ssh", "box")
	if code != 0 || !strings.Contains(out, "box: kept by systemd (attn-node.service); lingering is on\n") {
		t.Fatalf("attn host add: exit %d\n%s", code, out)
	}
	h := s.connectedOn(t, s.linux)
	if listed := hostNamed(t, s.bin, s.env, "box", model.HostConnected); listed.Kept == nil || listed.Kept.By != model.KeptBySystemd {
		t.Errorf("the handshake: %+v", listed.Kept)
	}
	pid := s.unitPID(t)
	if got := s.home(t, "readlink /proc/"+pid+"/exe"); !strings.Contains(got, "/.attn/builds/"+h.Hash[:16]+"/attn") {
		t.Errorf("the unit runs %q", got)
	}
	if path := s.pathOf(t, pid); !slices.Contains(path, profileBin) {
		t.Errorf("the unit's PATH is %q, without the login shell's %s", path, profileBin)
	}
	if got := s.home(t, "ls -A ~/.config"); got != "theirs.conf\n" {
		t.Errorf("~/.config holds %q", got)
	}

	s.box.run(t, "kill", "-KILL", pid)
	deadline := time.Now().Add(10 * time.Second)
	for s.unitPID(t) == pid || s.unitPID(t) == "0" {
		if time.Now().After(deadline) {
			t.Fatal("systemd didn't start the node again within 10 s")
		}
		time.Sleep(200 * time.Millisecond)
	}

	// A check of a repair: bin/attn taken away and the unit
	// restarted, which drops the stream; the Mac's next dial finds no
	// bin/attn, and the daemon puts it back at once.
	upgrades := s.logged(t, "host upgraded")
	s.home(t, "rm ~/.attn/bin/attn && systemctl --user restart attn-node.service")
	repairing := time.Now()
	for s.logged(t, "host upgraded") == upgrades {
		if time.Since(repairing) > 30*time.Second {
			t.Fatal("bin/attn isn't put back 30 s after the unit restarted")
		}
		time.Sleep(200 * time.Millisecond)
	}
	s.connectedOn(t, s.linux)
	s.layout(t, h.Hash, 1)

	// The profile changes, then an upgrade: the unit is started anew, in
	// the PATH the login shell sets now.
	s.box.run(t, "sh", "-c", `printf '%s\n' 'export PATH="/opt/upgrade-bin:$PATH"' >> /etc/bash.bashrc`)
	s.build(t, "e2e-ssh-2", "2026-11-17T11:00:00Z")
	s.attn(t, "host", "list")
	upgraded := s.connectedOn(t, s.linux)
	if got := s.home(t, "readlink /proc/"+s.unitPID(t)+"/exe"); !strings.Contains(got, "/.attn/builds/"+upgraded.Hash[:16]+"/attn") {
		t.Errorf("after the upgrade the unit runs %q", got)
	}
	if path := s.pathOf(t, s.unitPID(t)); !slices.Contains(path, profileBin) || !slices.Contains(path, "/opt/upgrade-bin") {
		t.Errorf("after the upgrade the unit's PATH is %q", path)
	}
	s.logsHoldNoSecrets(t)
	s.remove(t, before)
	if got := s.home(t, "systemctl --user list-units --all --no-legend attn-node.service"); got != "" {
		t.Errorf("a unit left: %q", got)
	}
	s.box.run(t, "test", "-e", "/var/lib/systemd/linger/dev")

	s.box.run(t, "loginctl", "disable-linger", "dev")
	out, code = s.attn(t, "host", "add", "box", "ssh", "box")
	if code != 0 || !strings.Contains(out, "box: kept detached; lingering is off, so systemd can't keep it: sudo loginctl enable-linger dev there turns it on\n") {
		t.Fatalf("attn host add, lingering off: exit %d\n%s", code, out)
	}
	if listed := hostNamed(t, s.bin, s.env, "box", model.HostConnected); listed.Kept == nil || listed.Kept.By != model.KeptDetached {
		t.Errorf("the handshake: %+v", listed.Kept)
	}
	s.remove(t, before)
}

// takenByAnother has another home take box (attn host take, as another
// Mac would): its daemon holds the node, and this home's, whose stream
// dropped as the node stopped, is refused as soon as it dials again, the
// node another attn's. Taken back, the other home's daemon is refused in
// turn, then stopped and its master closed.
func (s *sshBox) takenByAnother(t *testing.T) {
	t.Helper()
	tmp, err := os.MkdirTemp("/tmp", "attn")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(tmp) })
	other := home.Home{Path: filepath.Join(tmp, "h")}
	if err := other.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other.Config(), []byte(fullView), 0o600); err != nil {
		t.Fatal(err)
	}
	stopDaemonAtEnd(t, other)
	otherEnv := append(slices.Clone(s.env), "ATTN_HOME="+other.Path)
	otherConn := sshconn.New(sshconn.Options{Destination: "box", ControlDir: other.SSHDir(), Config: s.config, Env: otherEnv})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = otherConn.Exit(ctx)
	})
	id := func(h home.Home) string {
		b, err := os.ReadFile(h.AttnIDFile())
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	ours := id(s.h)

	if out, code := attn(t, s.bin, otherEnv, "host", "take", "box", "ssh", "box", "--yes"); code != 0 || !strings.Contains(out, "; box connected\non box:\n") {
		t.Fatalf("attn host take from another home: exit %d\n%s", code, out)
	}
	theirs := id(other)
	if refused := hostNamed(t, s.bin, s.env, "box", model.HostRefused); !strings.Contains(refused.Why, "another attn") ||
		!strings.Contains(refused.Why, "("+theirs+")") || !strings.HasSuffix(refused.Why, "attn host take box follows it from this Mac") {
		t.Errorf("this home's daemon after another took box: %q", refused.Why)
	}
	hostNamed(t, s.bin, otherEnv, "box", model.HostConnected)

	if out, code := s.attn(t, "host", "take", "box", "--yes"); code != 0 || !strings.Contains(out, "restarted the daemon; box connected\non box:\n") {
		t.Fatalf("attn host take back: exit %d\n%s", code, out)
	}
	if refused := hostNamed(t, s.bin, otherEnv, "box", model.HostRefused); !strings.Contains(refused.Why, "("+ours+")") {
		t.Errorf("the other home's daemon after box was taken back: %q", refused.Why)
	}
	stopDaemon(t, s.bin, otherEnv, other, daemonPID(t, other))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := otherConn.Exit(ctx); err != nil {
		t.Logf("closing the other home's master: %v", err)
	}
}

// sshBox is an sshd container the test's ssh reaches as box, and this
// Mac's attn and its Linux build for the container's architecture, in one
// folder.
type sshBox struct {
	box             *container
	arch, dir       string
	bin, linux      string
	h               home.Home
	config, secrets string
	// known is the known_hosts file its ssh config names.
	known     string
	env       []string
	launchctl string
	// tags are the build tags of its builds, none where empty.
	tags string
}

func newSSHBox(t *testing.T, target, arch string) *sshBox {
	t.Helper()
	return newSSHBoxWith(t, target, arch, "")
}

// newSSHBoxWith is newSSHBox, with claude, where set, a fake claude built
// for the container, mounted read-only where Claude's native installer
// keeps a version (claudeAt), which the agents image links on the login
// PATH alone.
func newSSHBoxWith(t *testing.T, target, arch, claude string) *sshBox {
	t.Helper()
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Skip("no Docker on PATH")
	}
	if out, err := exec.CommandContext(t.Context(), docker, "version").CombinedOutput(); err != nil {
		t.Skipf("Docker isn't running: %v\n%s", err, out)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s := &sshBox{arch: arch, dir: t.TempDir()}
	s.bin, s.linux = filepath.Join(s.dir, "attn"), filepath.Join(s.dir, "attn-linux-"+arch)
	s.launchctl, _ = fakeLaunchctl(t)
	s.build(t, "e2e-ssh-1", "2026-11-17T10:00:00Z")

	s.box = &container{docker: docker, name: "attn-test-ssh-" + strings.ToLower(rand.Text()[:12])}
	args := []string{"run", "-d", "--rm", "--platform", "linux/" + arch, "--name", s.box.name, "-p", "127.0.0.1::22"}
	if target == "systemd" {
		args = append(args, "--privileged", "--cgroupns=private", "--tmpfs", "/run", "--tmpfs", "/run/lock")
	} else {
		args = append(args, "--init")
	}
	if claude != "" {
		args = append(args, "--mount", "type=bind,src="+claude+",dst="+claudeAt+",readonly")
	}
	if out, err := exec.CommandContext(t.Context(), docker, append(args, sshImage+":"+target+"-"+arch)...).CombinedOutput(); err != nil {
		t.Fatalf("docker run: %v\n%s", err, out)
	}
	t.Cleanup(func() { s.box.stop(t) })

	// A throwaway key and an ssh config of the test's: nothing of this
	// Mac's ~/.ssh, agent or keys.
	keys := t.TempDir()
	key := filepath.Join(keys, "key")
	if out, err := exec.CommandContext(t.Context(), "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "attn-test", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v\n%s", err, out)
	}
	pub, err := os.ReadFile(key + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	s.box.write(t, "/home/dev/.ssh/authorized_keys", string(pub))
	s.box.run(t, "sh", "-c", "chown dev:dev /home/dev/.ssh/authorized_keys && chmod 600 /home/dev/.ssh/authorized_keys")
	// Ubuntu's ~/.bashrc returns at once for a shell that isn't
	// interactive; what it sets after that reaches only a login shell.
	s.box.run(t, "grep", "-q", `\*) return;;`, "/home/dev/.bashrc")
	s.box.run(t, "sh", "-c", `printf '%s\n' 'export PATH="`+profileBin+`:$PATH"' >> /home/dev/.bashrc`)
	mapped, err := exec.CommandContext(t.Context(), docker, "port", s.box.name, "22/tcp").Output()
	if err != nil {
		t.Fatalf("docker port: %v", err)
	}
	first := strings.TrimSpace(strings.SplitN(string(mapped), "\n", 2)[0])
	port := first[strings.LastIndex(first, ":")+1:]
	hostKey := s.awaitHostKey(t)
	known := filepath.Join(keys, "known_hosts")
	if err := os.WriteFile(known, []byte("attn-test-box "+hostKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.config, s.secrets, s.known = filepath.Join(keys, "config"), key, known
	config := fmt.Sprintf("Host box\n  HostName 127.0.0.1\n  Port %s\n  User dev\n  HostKeyAlias attn-test-box\n  IdentityFile %s\n"+
		"  IdentitiesOnly yes\n  IdentityAgent none\n  UserKnownHostsFile %s\n  StrictHostKeyChecking yes\n", port, key, known)
	if err := os.WriteFile(s.config, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}

	// Under /tmp, so the master's socket fits.
	tmp, err := os.MkdirTemp("/tmp", "attn")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(tmp) })
	s.h = home.Home{Path: filepath.Join(tmp, "h")}
	if err := s.h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.h.Config(), []byte(fullView), 0o600); err != nil {
		t.Fatal(err)
	}
	stopDaemonAtEnd(t, s.h)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := s.conn().Exit(ctx); err != nil {
			t.Logf("closing the master: %v", err)
		}
	})
	s.env = slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "SSH_AUTH_SOCK=") })
	s.env = append(s.env,
		"ATTN_HOME="+s.h.Path,
		sshconn.ConfigEnv+"="+s.config,
		"CLAUDE_CONFIG_DIR="+t.TempDir(),
		"ATTN_CLAUDE_BIN="+self,
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, nil),
		"GORACE=atexit_sleep_ms=0",
	)
	// One login before the home is listed, so what a login makes is there:
	// under systemd, sshd may make its host key before it listens. Its master
	// goes, so attn's own logins are the only ones.
	deadline := time.Now().Add(30 * time.Second)
	for {
		_, err := s.conn().Exec(t.Context(), sshconn.Call{Script: "true", Timeout: time.Minute})
		if err == nil {
			if err := s.conn().Exit(t.Context()); err != nil {
				t.Fatal(err)
			}
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("ssh to the container: %v", err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// build builds the Linux build for the container's architecture, then
// this Mac's attn, of one version, commit and date, at their paths, in
// make build's order.
func (s *sshBox) build(t *testing.T, version, date string) {
	t.Helper()
	x := "-X github.com/samsar/attn/internal/version."
	ldflags := x + "Version=" + version + " " + x + "Commit=e2e1234 " + x + "Date=" + date
	mac := exec.CommandContext(t.Context(), "go", "build", "-o", s.bin, "-tags", s.tags, "-ldflags", ldflags+" -X github.com/samsar/attn/cmd.launchctl="+s.launchctl,
		"github.com/samsar/attn")
	linux := exec.CommandContext(t.Context(), "go", "build", "-o", s.linux, "-tags", s.tags, "-ldflags", ldflags, "github.com/samsar/attn")
	linux.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+s.arch, "CGO_ENABLED=0")
	for _, cmd := range []*exec.Cmd{linux, mac} {
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", version, err, out)
		}
	}
}

func (s *sshBox) attn(t *testing.T, args ...string) (string, int) {
	t.Helper()
	return attn(t, s.bin, s.env, args...)
}

// conn is ssh to box as the daemon reaches it.
func (s *sshBox) conn() *sshconn.Conn {
	return sshconn.New(sshconn.Options{Destination: "box", ControlDir: s.h.SSHDir(), Config: s.config, Env: s.env})
}

// home runs script as dev in the container, its systemd manager reached.
func (s *sshBox) home(t *testing.T, script string) string {
	t.Helper()
	uid := strings.TrimSpace(s.box.run(t, "id", "-u", "dev"))
	cmd := exec.CommandContext(t.Context(), s.box.docker, "exec", "-u", "dev", "-e", "XDG_RUNTIME_DIR=/run/user/"+uid, "-w", "/home/dev",
		s.box.name, "sh", "-c", script)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("in the container, %q: %v", script, err)
	}
	return string(out)
}

// homeListing lists dev's home outside ~/.attn: each path, type, mode and
// size, and each file's SHA-256.
func (s *sshBox) homeListing(t *testing.T) string {
	t.Helper()
	return s.home(t, `find . -path ./.attn -prune -o -printf "%p %y %m %s\n" | sort; `+
		`find . -path ./.attn -prune -o -type f -exec sha256sum {} + | sort`)
}

// noAttnThere checks nothing of attn's is on the host: no ~/.attn, no
// attn process, and the rest of the home as it was.
func (s *sshBox) noAttnThere(t *testing.T, before string) {
	t.Helper()
	if got := s.home(t, "test -e ~/.attn && echo there; pgrep -u dev -x attn || true"); got != "" {
		t.Errorf("attn left on the host: %q", got)
	}
	if got := s.homeListing(t); got != before {
		t.Errorf("the home changed:\n%s\nwas\n%s", got, before)
	}
}

// connectedOn waits for box connected on a node hashing to the Linux
// build at path, and returns that node: within 3 minutes, as an upgrade
// under amd64's emulation takes a minute or more.
func (s *sshBox) connectedOn(t *testing.T, path string) model.HostNode {
	t.Helper()
	hash, err := wire.HashFile(path)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Minute)
	for {
		out, code := s.attn(t, "host", "list", "--json")
		var hosts model.Hosts
		if code != 0 || json.Unmarshal([]byte(out), &hosts) != nil {
			t.Fatalf("attn host list --json: exit %d\n%s", code, out)
		}
		i := slices.IndexFunc(hosts.Hosts, func(h model.Host) bool { return h.Name == "box" })
		if i >= 0 {
			h := hosts.Hosts[i]
			if h.State == model.HostConnected && h.Node != nil && h.Node.Hash == hash && h.Kind == model.HostKindSSH && h.SSH == "box" &&
				h.Node.OS == "linux" && h.Node.Arch == s.arch {
				return *h.Node
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("box isn't connected on sha256 %.16s… after 3 minutes:\n%s", hash, out)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// layout checks ~/.attn: 0700, builds builds there, bin/attn naming hash's
// relatively, install.json 0600.
func (s *sshBox) layout(t *testing.T, hash string, builds int) {
	t.Helper()
	got := s.home(t, `stat -c "%a" ~/.attn ~/.attn/builds/`+hash[:16]+`/attn ~/.attn/node/install.json; readlink ~/.attn/bin/attn; ls ~/.attn/builds | wc -l`)
	if want := fmt.Sprintf("700\n700\n600\n../builds/%s/attn\n%d\n", hash[:16], builds); got != want {
		t.Errorf("the layout:\n%s\nwant\n%s", got, want)
	}
}

// epoch is the epoch of the node's log there.
func (s *sshBox) epoch(t *testing.T) string {
	t.Helper()
	var m struct {
		Epoch string `json:"epoch"`
	}
	if err := json.Unmarshal([]byte(s.home(t, "cat ~/.attn/node/log/log.json")), &m); err != nil || m.Epoch == "" {
		t.Fatalf("the node's log.json: %v", err)
	}
	return m.Epoch
}

// logged counts the daemon's log lines saying msg.
func (s *sshBox) logged(t *testing.T, msg string) int {
	t.Helper()
	b, err := os.ReadFile(s.h.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), `"msg":"`+msg+`"`)
}

// unitPID is the unit's main pid, "0" for none.
func (s *sshBox) unitPID(t *testing.T) string {
	t.Helper()
	return strings.TrimSpace(s.home(t, "systemctl --user show attn-node.service -p MainPID --value"))
}

// pathOf is the PATH process pid runs in there, folder by folder.
func (s *sshBox) pathOf(t *testing.T, pid string) []string {
	t.Helper()
	return filepath.SplitList(strings.TrimSpace(s.home(t, `tr '\0' '\n' < /proc/`+pid+`/environ | sed -n 's/^PATH=//p'`)))
}

// awaitHostKey returns the container's ed25519 host key once sshd made it.
func (s *sshBox) awaitHostKey(t *testing.T) string {
	t.Helper()
	for range 300 {
		out, err := exec.CommandContext(t.Context(), s.box.docker, "exec", s.box.name, "cat", "/etc/ssh/ssh_host_ed25519_key.pub").Output()
		if fields := strings.Fields(string(out)); err == nil && len(fields) >= 2 {
			return fields[0] + " " + fields[1]
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("the container has no host key")
	return ""
}

// logsHoldNoSecrets checks neither the daemon's log nor the node's holds
// the environment, the key or its path.
func (s *sshBox) logsHoldNoSecrets(t *testing.T) {
	t.Helper()
	key, err := os.ReadFile(s.secrets)
	if err != nil {
		t.Fatal(err)
	}
	daemonLog, err := os.ReadFile(s.h.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	nodeLog := s.home(t, "cat ~/.attn/logs/node.log")
	for _, secret := range []string{s.secrets, filepath.Dir(s.secrets), strings.Split(string(key), "\n")[1], "PATH=", "HOME="} {
		if strings.Contains(string(daemonLog), secret) || strings.Contains(nodeLog, secret) {
			t.Errorf("a log holds %q", secret)
		}
	}
}

// remove runs attn host remove --yes, then checks nothing of attn's is
// left there or of box here: no host in config.yaml or the list, no
// master, control socket or lock, and no position in attn.db.
func (s *sshBox) remove(t *testing.T, before string) {
	t.Helper()
	socket, err := s.conn().ControlSocket(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if out, code := s.attn(t, "host", "remove", "box", "--yes"); code != 0 || !strings.Contains(out, "box: out of config.yaml; restarted the daemon; ") {
		t.Fatalf("attn host remove: exit %d\n%s", code, out)
	}
	s.noAttnThere(t, before)
	if b, err := os.ReadFile(s.h.Config()); err != nil || strings.Contains(string(b), "box") {
		t.Errorf("config.yaml after the remove: %q, %v", b, err)
	}
	if out, code := s.attn(t, "host", "list", "--json"); code != 0 || strings.Contains(out, `"box"`) {
		t.Errorf("attn host list after the remove: exit %d\n%s", code, out)
	}
	if _, err := os.Lstat(socket); !os.IsNotExist(err) {
		t.Errorf("the control socket is there: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(s.h.SSHDir(), "box.lock")); !os.IsNotExist(err) {
		t.Errorf("box's lock is there: %v", err)
	}
	if err := s.conn().Check(t.Context()); err == nil {
		t.Error("a master for box runs after the remove")
	}
	db, err := sql.Open("sqlite", "file:"+s.h.DB()+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var n int
		if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM host_logs WHERE host = 'box'").Scan(&n); err == nil && n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("attn.db holds a position for box 30 s after the remove")
		}
		time.Sleep(200 * time.Millisecond)
	}
}
