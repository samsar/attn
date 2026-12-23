package sshconn

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/platform"
)

// A login is every call's ssh, but that it may ask, says what the server
// says, and asks nothing of a host key; a key you unlock goes to your agent,
// unless your config says what becomes of it. What your config says of a new
// host key, where it asks nothing, stays.
func TestTheLoginArgv(t *testing.T) {
	c := New(Options{Destination: "dev@box", ControlDir: "/h/ssh", Config: "/tmp/t/config"})
	const added, strict = "AddKeysToAgent=yes", "StrictHostKeyChecking=yes"
	for _, yours := range []struct {
		name, resolved string
		also           []string
	}{
		{"nothing", "user dev\nstricthostkeychecking ask\naddkeystoagent false\n", []string{"-o", strict, "-o", added}},
		{"keys added", "stricthostkeychecking ask\naddkeystoagent true\n", []string{"-o", strict}},
		{"keys confirmed", "stricthostkeychecking ask\naddkeystoagent confirm\n", []string{"-o", strict}},
		{"keys for an hour", "stricthostkeychecking ask\naddkeystoagent 3600\n", []string{"-o", strict}},
		{"new host keys taken", "stricthostkeychecking accept-new\naddkeystoagent false\n", []string{"-o", added}},
		{"any host key taken", "stricthostkeychecking false\naddkeystoagent false\n", []string{"-o", added}},
		{"strict already", "stricthostkeychecking true\naddkeystoagent confirm\n", nil},
	} {
		want := slices.Concat([]string{"/usr/bin/ssh", "-T", "-o", "BatchMode=no", "-o", "ConnectTimeout=15", "-o", "ConnectionAttempts=1",
			"-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3", "-o", "ControlMaster=auto", "-o", "ControlPersist=10m",
			"-o", "ControlPath=/h/ssh/%C", "-o", "ForwardAgent=no", "-o", "ForwardX11=no", "-o", "ClearAllForwardings=yes",
			"-o", "PermitLocalCommand=no", "-o", "RemoteCommand=none", "-o", "RequestTTY=no", "-o", "LogLevel=INFO",
			"-F", "/tmp/t/config"}, yours.also, []string{"--", "dev@box", "true"})
		if got := c.loginArgv(yours.resolved, false); !slices.Equal(got, want) {
			t.Errorf("%s: argv\n got %q\nwant %q", yours.name, got, want)
		}
		want = slices.Insert(want, len(want)-3, "-o", "PubkeyAuthentication=no")
		if got := c.loginArgv(yours.resolved, true); !slices.Equal(got, want) {
			t.Errorf("%s, offering no key: argv\n got %q\nwant %q", yours.name, got, want)
		}
	}
}

// loginSSH writes an ssh that says config as -G does, records any other
// call's argv, then runs body.
func loginSSH(t *testing.T, config, body string) (path, argv string) {
	t.Helper()
	dir := t.TempDir()
	path, argv = filepath.Join(dir, "ssh"), filepath.Join(dir, "argv")
	script := "#!/bin/sh\ncase $1 in -G) printf '" + config + "'; exit 0 ;; esac\nprintf '%s\\n' \"$@\" > " + argv + "\n" + body + "\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path, argv
}

// shortConn is conn's connection with a control folder short enough for ssh's sockets on
// any system, not yet made.
func shortConn(t *testing.T, ssh string) *Conn {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "attn-ssh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return New(Options{Destination: "dev@box", ControlDir: filepath.Join(dir, "ssh"), SSH: ssh, Env: []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()}})
}

// LogIn runs that ssh with the terminal as its stderr, whole, and returns as
// it ends, whatever its master goes on holding; ssh's failure is its exit
// status, attn saying nothing of what it said.
func TestLogIn(t *testing.T) {
	const asks = `stricthostkeychecking ask\naddkeystoagent false\n`
	terminal := func(t *testing.T) *os.File {
		f, err := os.Create(filepath.Join(t.TempDir(), "terminal"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		return f
	}
	// The master a login leaves holds its stderr, as sleep does here.
	ssh, argv := loginSSH(t, asks, "sleep 30 & echo $! > \"$0.master\"; echo 'the banner' >&2")
	term, began := terminal(t), time.Now()
	c := shortConn(t, ssh)
	if err := c.LogIn(t.Context(), term, false); err != nil {
		t.Errorf("LogIn = %v", err)
	}
	if took := time.Since(began); took > waitDelay+5*time.Second {
		t.Errorf("LogIn waited %s for the master", took)
	}
	if out, err := exec.Command("/bin/sh", "-c", `kill "$(cat "$0")"`, ssh+".master").CombinedOutput(); err != nil {
		t.Errorf("ending the master: %v: %s", err, out)
	}
	ran, err := os.ReadFile(argv)
	if err != nil || !strings.Contains(string(ran), "BatchMode=no\n") || !strings.HasSuffix(string(ran), "StrictHostKeyChecking=yes\n-o\nAddKeysToAgent=yes\n--\ndev@box\ntrue\n") {
		t.Errorf("ran %q, %v", ran, err)
	}
	if info, err := os.Stat(c.opts.ControlDir); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the control sockets' folder: %v, %v", info, err)
	}
	if _, err := term.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if said, err := io.ReadAll(term); err != nil || !bytes.Equal(said, []byte("the banner\n")) {
		t.Errorf("the terminal shows %q, %v", said, err)
	}

	refused, _ := loginSSH(t, asks, "echo 'dev@box: Permission denied (password).' >&2; exit 255")
	err = shortConn(t, refused).LogIn(t.Context(), terminal(t), false)
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 255 || strings.Contains(err.Error(), "Permission denied") {
		t.Errorf("refused: %v, want its exit status alone", err)
	}

	// A login no later call could ride is refused before ssh asks anything.
	alone := New(Options{Destination: "box", ControlDir: "/" + strings.Repeat("a", platform.MaxSocketPath), SSH: filepath.Join(t.TempDir(), "none")})
	if err := alone.LogIn(t.Context(), terminal(t), false); err == nil || !strings.HasPrefix(err.Error(), "a login here would be lost at once: ") {
		t.Errorf("without multiplexing: %v", err)
	}
}

// Where attn can have ssh ask you, a failure for a login names the command
// that does, whether or not it shows the destination, and is wire.ErrLogin;
// for a host ssh offers too many keys, that command offers none, after the
// remedy in your ssh config. Where no login would last, as the home is too
// long for ssh's sockets, neither names it. Every other failure's words are
// as they were.
func TestTheLoginNamed(t *testing.T) {
	const denied, tooMany = "dev@box: Permission denied (publickey,password).", "Received disconnect from 192.0.2.7 port 22:2: Too many authentication failures"
	for _, c := range []struct {
		shown, login, stderr string
		long                 bool
		says                 string
		is                   []error
	}{
		{"", "attn host login box", denied, false, "ssh can't log in to dev@box by itself (" + denied + "): attn host login box asks you", []error{wire.ErrLogin}},
		{"exe's box", "attn host login box", "dev@box: Permission denied (publickey).", false,
			"ssh can't log in to exe's box by itself (exe's box: Permission denied (publickey).): attn host login box asks you", []error{wire.ErrLogin}},
		{"", "", denied, false, "ssh can't log in to dev@box by itself (" + denied + "): add your key to your agent (ssh-add), or run ssh dev@box once by hand", []error{wire.ErrLogin}},
		{"", "attn host login box", denied, true, "ssh can't log in to dev@box by itself (" + denied + "): add your key to your agent (ssh-add), or run ssh dev@box once by hand", nil},
		{"", "attn host login box", tooMany, false, "ssh offers dev@box more keys than it allows: set IdentitiesOnly yes (and the key to use, if any) for it in your ssh config, " +
			"or attn host login box --no-keys asks you", []error{wire.ErrLogin, wire.ErrTooManyKeys}},
		{"exe's box", "attn host login box", tooMany, false, "ssh offers exe's box more keys than it allows: set IdentitiesOnly yes (and the key to use, if any) for it in your ssh config, " +
			"or attn host login box --no-keys asks you", []error{wire.ErrLogin, wire.ErrTooManyKeys}},
		{"", "attn host login box", tooMany, true, "ssh offers dev@box more keys than it allows: set IdentitiesOnly yes (and the key to use, if any) for it in your ssh config", nil},
		{"", "", tooMany, false, "ssh offers dev@box more keys than it allows: set IdentitiesOnly yes (and the key to use, if any) for it in your ssh config", nil},
		{"", "attn host login box", "Host key verification failed.", false,
			"ssh doesn't know dev@box's host key (Host key verification failed.): run ssh dev@box once by hand to check and accept it", nil},
	} {
		ssh, _ := fakeSSH(t, "echo '"+c.stderr+"' >&2; exit 255")
		conn := shortConn(t, ssh)
		opts := conn.opts
		opts.Shown, opts.Login = c.shown, c.login
		if c.long {
			opts.ControlDir = filepath.Join(opts.ControlDir, strings.Repeat("a", platform.MaxSocketPath))
		}
		_, err := New(opts).Exec(t.Context(), Call{Script: "true", Timeout: 5 * time.Second})
		if err == nil || err.Error() != "needs you: "+c.says || !errors.Is(err, wire.ErrNeedsYou) {
			t.Errorf("%q, a long home %v: %v; want %q", c.stderr, c.long, err, c.says)
		}
		for _, kind := range []error{wire.ErrLogin, wire.ErrTooManyKeys} {
			if is := errors.Is(err, kind); is != slices.Contains(c.is, kind) {
				t.Errorf("%q, a long home %v: is %q: %v", c.stderr, c.long, kind, is)
			}
		}
	}
}
