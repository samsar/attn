package sshconn

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/platform"
)

// fakeSSH writes an ssh that runs the remote command (the last word
// after the destination) under /bin/sh, as a host's login shell would,
// after body, which may print or exit first; it records its argv.
func fakeSSH(t *testing.T, body string) (path, argv string) {
	t.Helper()
	dir := t.TempDir()
	path, argv = filepath.Join(dir, "ssh"), filepath.Join(dir, "argv")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argv + "\n" + body + "\n" +
		"while [ \"$1\" != -- ]; do shift; done\nshift 2\nexec /bin/sh -c \"$1\"\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path, argv
}

// conn is a connection through ssh, its control sockets in a short
// folder.
func conn(t *testing.T, ssh string) *Conn {
	t.Helper()
	dir, err := os.MkdirTemp("", "ssh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return New(Options{Destination: "dev@box", ControlDir: dir, SSH: ssh, Env: []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()}})
}

// Every call is the system's ssh in batch mode, attn's master, nothing
// forwarded and no tty, -F where ATTN_SSH_CONFIG names a file, and --
// before the destination, then one command.
func TestTheArgv(t *testing.T) {
	c := New(Options{Destination: "dev@box", ControlDir: "/h/ssh"})
	want := []string{"/usr/bin/ssh", "-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=15", "-o", "ConnectionAttempts=1",
		"-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3", "-o", "ControlMaster=auto", "-o", "ControlPersist=10m",
		"-o", "ControlPath=/h/ssh/%C", "-o", "ForwardAgent=no", "-o", "ForwardX11=no", "-o", "ClearAllForwardings=yes",
		"-o", "PermitLocalCommand=no", "-o", "RemoteCommand=none", "-o", "RequestTTY=no", "-o", "LogLevel=ERROR",
		"--", "dev@box", "true"}
	if got := c.Argv("true"); !slices.Equal(got, want) {
		t.Errorf("argv\n got %q\nwant %q", got, want)
	}
	c = New(Options{Destination: "box", ControlDir: "/h/ssh", Config: "/tmp/t/config"})
	if got := c.Argv("true"); !slices.Equal(got[len(got)-5:], []string{"-F", "/tmp/t/config", "--", "box", "true"}) {
		t.Errorf("with a config: %q", got)
	}
	if got := c.control("check"); !slices.Equal(got[:3], []string{"/usr/bin/ssh", "-O", "check"}) || !slices.Equal(got[len(got)-2:], []string{"--", "box"}) {
		t.Errorf("-O check: %q", got)
	}
	if strings.Contains(strings.Join(c.Argv("true"), " "), "StrictHostKeyChecking") {
		t.Error("a host's key taken where nothing asked for it")
	}
}

// A machine attn made has ssh take a host key it hasn't seen, after batch
// mode, in every call and a terminal's ssh alike.
func TestANewKeyTaken(t *testing.T) {
	c := New(Options{Destination: "box", ControlDir: "/h/ssh", AcceptNewKey: true})
	argv := c.Argv("true")
	if !slices.Equal(argv[:6], []string{"/usr/bin/ssh", "-T", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=accept-new"}) {
		t.Errorf("argv %q", argv)
	}
	term, err := c.Terminal("attach")
	if err != nil || !strings.Contains(strings.Join(term, " "), "-o StrictHostKeyChecking=accept-new") {
		t.Errorf("a terminal's: %q, %v", term, err)
	}
}

// A terminal's ssh to a host takes the connection's options with a tty
// forced, no escape character, and attn's master ridden, never started;
// -- before the destination, then a command running attn's own words in
// the home attn put there. A word that isn't a token is refused.
func TestTheTerminalArgv(t *testing.T) {
	c := New(Options{Destination: "dev@box", ControlDir: "/h/ssh", Config: "/tmp/t/config"})
	got, err := c.Terminal("attach", "--board", "r-0123456789ab")
	want := []string{"/usr/bin/ssh", "-t", "-o", "BatchMode=yes", "-o", "ConnectTimeout=15", "-o", "ConnectionAttempts=1",
		"-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3", "-o", "ControlMaster=no",
		"-o", "ControlPath=/h/ssh/%C", "-o", "ForwardAgent=no", "-o", "ForwardX11=no", "-o", "ClearAllForwardings=yes",
		"-o", "PermitLocalCommand=no", "-o", "RemoteCommand=none", "-o", "RequestTTY=force", "-o", "LogLevel=ERROR",
		"-F", "/tmp/t/config", "-o", "EscapeChar=none", "--", "dev@box",
		`exec /bin/sh -c 'ATTN_HOME="$HOME/.attn"; export ATTN_HOME; exec "$ATTN_HOME/bin/attn" attach --board r-0123456789ab'`}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("argv, %v\n got %q\nwant %q", err, got, want)
	}
	long := New(Options{Destination: "box", ControlDir: "/" + strings.Repeat("a", platform.MaxSocketPath)})
	if argv, err := long.Terminal("node", "sign-in", "claude"); err != nil || !strings.Contains(strings.Join(argv, " "), "-o ControlMaster=no -o ControlPath=none") {
		t.Errorf("without multiplexing: %q, %v", argv, err)
	}
	for _, odd := range []string{"r-1'; rm -rf ~", "$(id)", ""} {
		if _, err := c.Terminal("attach", odd); err == nil {
			t.Errorf("%q passed", odd)
		}
	}
}

// A folder whose control socket, with what ssh adds as it makes it,
// would be too long to bind means no multiplexing, said once.
func TestAControlPathTooLong(t *testing.T) {
	fits := "/" + strings.Repeat("a", platform.MaxSocketPath-1-controlNameLen-tempSuffix-1)
	if ok, why := New(Options{Destination: "box", ControlDir: fits}).Multiplexed(); !ok {
		t.Errorf("a folder that fits: %s", why)
	}
	long := fits + "a"
	c := New(Options{Destination: "box", ControlDir: long})
	ok, why := c.Multiplexed()
	if ok || !strings.Contains(why, "ssh logs in on every call") {
		t.Errorf("a folder too long: %v, %q", ok, why)
	}
	if argv := strings.Join(c.Argv("true"), " "); !strings.Contains(argv, "-o ControlMaster=no -o ControlPath=none") {
		t.Errorf("without multiplexing: %s", argv)
	}
}

// A dial skips what a login shell prints before attn's line, and says it
// once; past 64 KiB first, it gives up.
func TestTheStreamSkipsWhatAShellPrints(t *testing.T) {
	ssh, _ := fakeSSH(t, `echo "welcome to box"; echo "attn dial-stdio"; exec cat`)
	var logs bytes.Buffer
	c := conn(t, ssh)
	c.opts.Log = slog.New(slog.NewTextHandler(&logs, nil))
	for range 2 {
		s, err := c.Dial(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(s, "ping\n"); err != nil {
			t.Fatal(err)
		}
		b := make([]byte, 5)
		if _, err := io.ReadFull(s, b); err != nil || string(b) != "ping\n" {
			t.Errorf("after the line: %q, %v", b, err)
		}
		s.Close()
	}
	if n := strings.Count(logs.String(), "attn skips it"); n != 1 {
		t.Errorf("said %d times:\n%s", n, logs.String())
	}
	flood, _ := fakeSSH(t, `head -c 70000 /dev/zero | tr "\0" x; echo; echo "attn dial-stdio"`)
	if _, err := conn(t, flood).Dial(t.Context()); !errors.Is(err, wire.ErrNoLine) {
		t.Errorf("past 64 KiB first: %v", err)
	}
}

// A script's output is what its frame holds, at most 64 KiB in all; what a
// shell prints around the frame is ignored; a call is cut at its timeout,
// its group killed.
func TestExecBounded(t *testing.T) {
	for _, c := range []struct {
		name, body, script string
		want, err          string
	}{
		{"framed", `echo "a greeting"`, "echo a=1", "a=1\n", ""},
		{"exits non-zero", "", "echo a=1; echo why >&2; exit 3", "a=1\n", "exit status 3: why"},
		{"floods", "", "head -c 70000 /dev/zero", "", "passed 65536 bytes"},
		{"sleeps", "", "sleep 30", "", "timed out"},
		{"never frames", "echo a=1; exit 0", "", "", "wasn't framed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ssh, _ := fakeSSH(t, c.body)
			start := time.Now()
			out, err := conn(t, ssh).Exec(t.Context(), Call{Script: c.script, Timeout: 2 * time.Second})
			if string(out) != c.want || (c.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.err)) {
				t.Errorf("Exec = %q, %v; want %q, %q", out, err, c.want, c.err)
			}
			if time.Since(start) > 10*time.Second {
				t.Errorf("took %s", time.Since(start))
			}
		})
	}
	c := conn(t, "/bin/false")
	if _, err := c.Exec(t.Context(), Call{Script: "echo 'x'", Timeout: time.Second}); err == nil {
		t.Error("a script with a quote ran")
	}
	if _, err := c.Exec(t.Context(), Call{Script: "true", Args: []string{"$(reboot)"}, Timeout: time.Second}); err == nil {
		t.Error("an argument that isn't a token went")
	}
}

// What ssh says as it exits 255 tells a login or a host key, which need
// you, from the network, a host key ssh doesn't know (not one that
// changed) from the rest; 127 is no attn there, 126 one that can't run.
// Each is told apart as well when ssh closes its stdout first and exits a
// moment later, as a real one does once the remote command ends.
func TestWhatNeedsYou(t *testing.T) {
	for _, c := range []struct {
		name, stderr string
		code         string
		is           error
		says         string
	}{
		{"a login", "dev@box: Permission denied (publickey).", "255", wire.ErrNeedsYou, "add your key to your agent (ssh-add), or run ssh dev@box once by hand"},
		{"an unknown host key", "Host key verification failed.", "255", wire.ErrNeedsYou, "run ssh dev@box once by hand to check and accept it"},
		{"a changed host key", "@ WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED! @", "255", wire.ErrNeedsYou, "host key has changed"},
		// OpenSSH 10.5's last lines with StrictHostKeyChecking=accept-new,
		// which refuses a changed key as strict checking does, a long
		// known_hosts path ahead of them.
		{"a changed host key, new keys taken", "Offending ED25519 key in /var/folders/yb/r_8l_g552yddpf51r5_jd35w0000gn/T/TestAnExeHost1148427952/003/a-folder-of-a-long-name/and-another-one/known_hosts:2" +
			"\nHost key for box has changed and you have requested strict checking.\nHost key verification failed.",
			"255", wire.ErrKeyChanged, "dev@box's host key has changed since ssh last saw it: find out why, then run ssh dev@box once by hand"},
		{"a revoked host key", "ED25519 host key for box was revoked and you have requested strict checking.\nHost key verification failed.",
			"255", wire.ErrNeedsYou, "dev@box's host key is marked revoked"},
		{"a key a file revokes", "Host key ED25519 SHA256:x revoked by file /etc/ssh/revoked\nHost key verification failed.", "255", wire.ErrNeedsYou, "is marked revoked"},
		{"too many keys", "Received disconnect from 192.0.2.7 port 22:2: Too many authentication failures\nDisconnected from 192.0.2.7 port 22", "255", wire.ErrNeedsYou,
			"set IdentitiesOnly yes (and the key to use, if any) for it in your ssh config"},
		{"the network", "ssh: connect to host box port 22: Connection refused", "255", nil, "ssh couldn't reach dev@box"},
		{"no attn", "sh: 1: exec: /home/dev/.attn/bin/attn: not found", "127", wire.ErrNoAttn, "not found"},
		{"a noexec home", "sh: 1: /home/dev/.attn/bin/attn: Permission denied", "126", ErrNoExec, "noexec"},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, first := range []string{"", "exec 1>&-; sleep 0.3; "} {
				ssh, _ := fakeSSH(t, first+"echo '"+c.stderr+"' >&2; exit "+c.code)
				conn := shortConn(t, ssh)
				_, dialErr := conn.Dial(t.Context())
				_, execErr := conn.Exec(t.Context(), Call{Script: "true", Timeout: 5 * time.Second})
				for _, err := range []error{dialErr, execErr} {
					if err == nil || !strings.Contains(err.Error(), c.says) || (c.is != nil && !errors.Is(err, c.is)) ||
						(c.is == nil && (errors.Is(err, wire.ErrNeedsYou) || errors.Is(err, wire.ErrNoAttn))) {
						t.Errorf("%q: %v; want %v saying %q", first, err, c.is, c.says)
					}
					if unknown := c.name == "an unknown host key"; errors.Is(err, ErrUnknownKey) != unknown {
						t.Errorf("%q: %v is ErrUnknownKey %v, want %v", first, err, !unknown, unknown)
					}
					if login := c.name == "a login"; errors.Is(err, wire.ErrLogin) != login {
						t.Errorf("%q: %v is ErrLogin %v, want %v", first, err, !login, login)
					}
					if changed := strings.HasPrefix(c.name, "a changed"); errors.Is(err, wire.ErrKeyChanged) != changed || changed && !errors.Is(err, wire.ErrNeedsYou) {
						t.Errorf("%q: %v is ErrKeyChanged %v, want %v", first, err, !changed, changed)
					}
				}
			}
		})
	}
}

// A changed key's failure names the command that shows both keys, where one
// does.
func TestTheHostKeyCommandNamed(t *testing.T) {
	ssh, _ := fakeSSH(t, "echo 'Host key for box has changed and you have requested strict checking.' >&2; exit 255")
	conn := conn(t, ssh)
	conn.opts.HostKey = "attn host key box"
	if _, err := conn.Dial(t.Context()); !errors.Is(err, wire.ErrKeyChanged) ||
		err.Error() != "needs you: dev@box's host key has changed since ssh last saw it: attn host key box shows both, and asks" {
		t.Error(err)
	}
}

// A connection with Shown set never names its destination in what a
// failure says, ssh's own words included: Shown stands for it, and what
// you do by hand is said without it, never as a command that can't run. A
// changed key's old line goes first, after which a machine attn made has
// its new one taken by attn.
func TestShownForTheDestination(t *testing.T) {
	changed := "Host key for box has changed and you have requested strict checking.\nHost key verification failed."
	for _, c := range []struct {
		name, stderr string
		newKey       bool
		says         string
	}{
		{"a login", "dev@box: Permission denied (publickey).", false,
			"ssh can't log in to exe's box by itself (exe's box: Permission denied (publickey).): add your key to your agent (ssh-add), or ssh to it once by hand"},
		{"an unknown key", "Host key verification failed.", false,
			"ssh doesn't know exe's box's host key (Host key verification failed.): ssh to it once by hand to check and accept it"},
		{"a changed key", changed, false,
			"exe's box's host key has changed since ssh last saw it: find out why; ssh-keygen -R <its host> removes the old one, then ssh to it by hand"},
		{"a changed key, new keys taken", changed, true,
			"exe's box's host key has changed since ssh last saw it: find out why; ssh-keygen -R <its host> removes the old one, and attn takes the new one"},
	} {
		ssh, _ := fakeSSH(t, "printf '%s\\n' '"+strings.ReplaceAll(c.stderr, "\n", "' '")+"' >&2; exit 255")
		conn := conn(t, ssh)
		conn.opts.Shown, conn.opts.AcceptNewKey = "exe's box", c.newKey
		_, dialErr := conn.Dial(t.Context())
		_, execErr := conn.Exec(t.Context(), Call{Script: "true", Timeout: 5 * time.Second})
		for _, err := range []error{dialErr, execErr} {
			if err == nil || !errors.Is(err, wire.ErrNeedsYou) || errors.Is(err, wire.ErrKeyChanged) || err.Error() != "needs you: "+c.says || strings.Contains(err.Error(), "dev@box") {
				t.Errorf("%s: %v", c.name, err)
			}
		}
	}
}

// The master's socket is the one ssh -G expands the control path to,
// within attn's folder; Exit asks the master to exit and removes it.
func TestControlSocket(t *testing.T) {
	dir := t.TempDir()
	ssh := filepath.Join(dir, "ssh")
	c := conn(t, ssh)
	socket := filepath.Join(c.opts.ControlDir, "0123")
	script := "#!/bin/sh\ncase $1 in -G) echo \"user dev\"; echo \"controlpath " + socket + "\" ;; -O) echo \"Exit request sent.\" >&2 ;; esac\n"
	if err := os.WriteFile(ssh, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := c.ControlSocket(t.Context()); err != nil || got != socket {
		t.Errorf("ControlSocket = %q, %v", got, err)
	}
	if err := c.Exit(t.Context()); err != nil {
		t.Errorf("Exit = %v", err)
	}
}
