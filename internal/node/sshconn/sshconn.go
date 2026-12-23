// Package sshconn reaches a host's node over the system's ssh: Dial opens
// a stream to attn node dial-stdio there, and Exec runs one of attn's
// fixed scripts there, before a node exists. Every call goes through a
// ControlMaster of attn's, in batch mode: ssh never prompts, accepts no
// host key but a new one of a machine attn made, where asked, and carries
// nothing of the Mac's but the stream. A host key ssh doesn't know, attn
// fetches for a person to check, and adds to known_hosts only where they
// trust it (hostkey.go). A login that needs a person, they do in their own
// terminal (login.go).
package sshconn

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/textutil"
)

const (
	// Path is the ssh attn runs, the system's whatever the PATH, so the
	// command and the daemon reach a host alike.
	Path = "/usr/bin/ssh"
	// ConfigEnv names a config file for ssh to read instead of
	// ~/.ssh/config (its -F).
	ConfigEnv = "ATTN_SSH_CONFIG"

	// controlNameLen is the length of %C, a SHA-1 in hex, and tempSuffix
	// what ssh adds to a control path while it makes the socket.
	controlNameLen = 40
	tempSuffix     = 17

	// maxOutput caps what a script's call reads on stdout; maxStderr is how
	// much of its stderr explains a failure.
	maxOutput = 64 << 10
	maxStderr = 4 << 10
	// lineWait bounds the wait for attn's line on a dial: a login, and a
	// node started.
	lineWait = 30 * time.Second
	// controlWait bounds -O check and -O exit.
	controlWait = 5 * time.Second
	// waitDelay bounds how long a call reads ssh's output after it exits.
	waitDelay = 2 * time.Second

	// frameBegin and frameEnd frame a script's output, so what a login
	// shell prints around it is ignored.
	frameBegin = "attn-exec-begin"
	frameEnd   = "attn-exec-end"
)

// dialCommand runs attn node dial-stdio in the home attn put on the host.
const dialCommand = `exec /bin/sh -c 'ATTN_HOME="$HOME/.attn"; export ATTN_HOME; exec "$ATTN_HOME/bin/attn" node dial-stdio'`

// ErrNoExec means the host's home can't run programs (a noexec mount).
var ErrNoExec = errors.New("~/.attn can't run programs there")

// Options configure a Conn.
type Options struct {
	// Destination is as ssh takes it: an alias of your ssh config,
	// user@host, or ssh://user@host:port. Shown, where set, stands for it
	// in what a failure says: a provider's machine's destination is never
	// shown.
	Destination string
	Shown       string
	// AcceptNewKey has ssh take a host key it hasn't seen for the host,
	// still refusing one that changed: for a machine attn made through its
	// provider's own login, whose key nothing else could vouch for.
	AcceptNewKey bool
	// Login is the command that has ssh ask you for a login it can't do by
	// itself (attn host login box), which a failure for one names where it
	// would last (Multiplexed); empty, it has you ssh there by hand.
	Login string
	// HostKey is the command that shows you a host key that changed beside the
	// one you trust, and replaces it where you say so (attn host key box),
	// which a failure for one names; empty, it has you find out by hand.
	HostKey string
	// ControlDir holds attn's control sockets (0700); Config is the file
	// for -F, empty for ssh's own.
	ControlDir, Config string
	// Env is ssh's environment.
	Env []string
	// SSH is the ssh to run; empty means Path.
	SSH string
	// Log says, once, that a shell printed before attn's line.
	Log *slog.Logger
}

// Conn is a host reached by ssh.
type Conn struct {
	opts Options
	// controlPath is ssh's ControlPath, "" when a socket there would be
	// too long to bind, and ssh logs in on every call.
	controlPath string
	// skipped is set once a dial skipped what a shell printed first.
	skipped atomic.Bool
}

// New returns a connection to opts.Destination.
func New(opts Options) *Conn {
	if opts.SSH == "" {
		opts.SSH = Path
	}
	if opts.Log == nil {
		opts.Log = slog.New(slog.DiscardHandler)
	}
	c := &Conn{opts: opts}
	if len(opts.ControlDir)+1+controlNameLen+tempSuffix <= platform.MaxSocketPath {
		c.controlPath = filepath.Join(opts.ControlDir, "%C")
	}
	return c
}

// Destination is the host as ssh takes it.
func (c *Conn) Destination() string { return c.opts.Destination }

// shown is the host as a failure names it.
func (c *Conn) shown() string {
	if c.opts.Shown != "" {
		return c.opts.Shown
	}
	return c.opts.Destination
}

// Multiplexed reports whether calls share one login, else why not: a
// control socket in ControlDir would be too long to bind.
func (c *Conn) Multiplexed() (bool, string) {
	if c.controlPath != "" {
		return true, ""
	}
	return false, fmt.Sprintf("%s is too long a folder for ssh's control sockets (%d bytes a socket, past %d), so ssh logs in on every call",
		c.opts.ControlDir, len(c.opts.ControlDir)+1+controlNameLen+tempSuffix, platform.MaxSocketPath)
}

// Argv is ssh's argv for remote, one constant command, as every call runs
// it: batch mode, a new host key taken where AcceptNewKey says, attn's
// ControlMaster, nothing forwarded, no tty, and -- before the destination.
func (c *Conn) Argv(remote string) []string {
	argv := []string{c.opts.SSH, "-T", "-o", "BatchMode=yes"}
	if c.opts.AcceptNewKey {
		argv = append(argv, "-o", "StrictHostKeyChecking=accept-new")
	}
	argv = append(argv, "-o", "ConnectTimeout=15", "-o", "ConnectionAttempts=1", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3")
	if c.controlPath != "" {
		argv = append(argv, "-o", "ControlMaster=auto", "-o", "ControlPersist=10m", "-o", "ControlPath="+c.controlPath)
	} else {
		argv = append(argv, "-o", "ControlMaster=no", "-o", "ControlPath=none")
	}
	argv = append(argv, "-o", "ForwardAgent=no", "-o", "ForwardX11=no", "-o", "ClearAllForwardings=yes",
		"-o", "PermitLocalCommand=no", "-o", "RemoteCommand=none", "-o", "RequestTTY=no", "-o", "LogLevel=ERROR")
	if c.opts.Config != "" {
		argv = append(argv, "-F", c.opts.Config)
	}
	argv = append(argv, "--", c.opts.Destination)
	if remote != "" {
		argv = append(argv, remote)
	}
	return argv
}

// Terminal is ssh's argv to run attn there with args in this terminal:
// the connection's options, with a tty forced, no escape character (a ~.
// after a newline would otherwise end it, as typing into an agent may),
// and attn's master ridden where it runs but never started, so the
// session ends with this terminal. The command runs attn in the home attn
// put there, whatever the login shell; args are tokens, each checked.
func (c *Conn) Terminal(args ...string) ([]string, error) {
	for _, a := range args {
		if !token.MatchString(a) {
			return nil, fmt.Errorf("attn passes no %q to a host", a)
		}
	}
	argv := c.Argv("")
	options := slices.Clone(argv[1 : len(argv)-2])
	for i, o := range options {
		switch o {
		case "-T":
			options[i] = "-t"
		case "ControlMaster=auto":
			options[i] = "ControlMaster=no"
		case "ControlPersist=10m":
			options[i-1], options[i] = "", ""
		case "RequestTTY=no":
			options[i] = "RequestTTY=force"
		}
	}
	options = slices.DeleteFunc(options, func(o string) bool { return o == "" })
	options = append(options, "-o", "EscapeChar=none")
	remote := `exec /bin/sh -c 'ATTN_HOME="$HOME/.attn"; export ATTN_HOME; exec "$ATTN_HOME/bin/attn" ` + strings.Join(args, " ") + `'`
	return append(append(append([]string{argv[0]}, options...), argv[len(argv)-2:]...), remote), nil
}

// Dial runs attn node dial-stdio in the host's ~/.attn and returns the
// stream from just after attn's line, or why it failed in words:
// ErrNeedsYou for a login or host key ssh won't use by itself, ErrNoAttn
// where no attn is there, ErrNoExec for a home that can't run it. ctx
// bounds the wait for attn's line; the stream then lives as long as it is
// open, not ctx.
func (c *Conn) Dial(ctx context.Context) (io.ReadWriteCloser, error) {
	if err := c.ensureControlDir(); err != nil {
		return nil, err
	}
	s, err := procutil.StartStream(c.Argv(dialCommand), c.opts.Env)
	if err != nil {
		return nil, err
	}
	conn, skipped, err := wire.AfterLine(ctx, stream{s, c}, lineWait)
	if skipped > 0 && c.skipped.CompareAndSwap(false, true) {
		c.opts.Log.Info("the host's shell prints before attn's line; attn skips it", "bytes", skipped)
	}
	return conn, err
}

// stream is a dial's ssh, whose end is said in words.
type stream struct {
	*procutil.Stream
	c *Conn
}

func (s stream) EndedBecause() error {
	why := s.Stream.EndedBecause()
	if e, ok := errors.AsType[*procutil.Ended](why); ok {
		return s.c.inWords(e.Code, e.Words, why)
	}
	return why
}

// Call is one of attn's scripts run on the host by Exec.
type Call struct {
	// Script is run by /bin/sh with Args as its $1 and on. It holds no
	// single quote or backslash, so the login shell passes it on whole,
	// whether bash, dash, zsh or fish; Args are checked tokens.
	Script string
	Args   []string
	// Stdin is streamed to the script; nil gives it none.
	Stdin io.Reader
	// Timeout bounds the call.
	Timeout time.Duration
}

// Exec runs call on the host and returns its output between the frame's
// lines, at most 64 KiB in all, what a login shell printed around it
// ignored. A script exiting non-zero returns its output too, with an
// *ExitError; ssh failing returns the error in words, as Dial does.
func (c *Conn) Exec(ctx context.Context, call Call) ([]byte, error) {
	for _, a := range call.Args {
		if !token.MatchString(a) {
			return nil, fmt.Errorf("attn passes no %q to a host", a)
		}
	}
	if strings.ContainsAny(call.Script, `'\`) {
		return nil, errors.New("a host's script holds no single quote or backslash")
	}
	if err := c.ensureControlDir(); err != nil {
		return nil, err
	}
	remote := "exec /bin/sh -c '" + framed(call.Script) + "' attn"
	if len(call.Args) > 0 {
		remote += " " + strings.Join(call.Args, " ")
	}
	out, code, words, err := c.run(ctx, c.Argv(remote), call.Stdin, call.Timeout)
	if err != nil {
		return nil, err
	}
	inFrame, whole := frame(out)
	switch {
	case !whole && code != 0:
		return inFrame, c.inWords(code, words, &ExitError{Code: code, Stderr: words})
	case !whole:
		return nil, errors.New("the host's answer wasn't framed as attn frames it")
	case code != 0:
		return inFrame, &ExitError{Code: code, Stderr: words}
	}
	return inFrame, nil
}

// ExitError is a script that exited non-zero: its code, and the last
// lines of its stderr.
type ExitError struct {
	Code   int
	Stderr string
}

func (e *ExitError) Error() string {
	if e.Stderr == "" {
		return fmt.Sprintf("exit status %d", e.Code)
	}
	return fmt.Sprintf("exit status %d: %s", e.Code, e.Stderr)
}

// run runs argv with stdin, within timeout, in a process group of its
// own, returning its stdout (capped), exit code and stderr's last lines.
// Only a failure to run it, or a cut, is an error.
func (c *Conn) run(ctx context.Context, argv []string, stdin io.Reader, timeout time.Duration) (out []byte, code int, words string, err error) {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stdout, stderr := &capped{max: maxOutput}, &tail{max: maxStderr}
	cmd := exec.CommandContext(runCtx, argv[0], argv[1:]...) //nolint:gosec // G204: /usr/bin/ssh, its options and a fixed script
	cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = c.opts.Env, stdin, stdout, stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = waitDelay
	runErr := cmd.Run()
	words = lastLines(string(stderr.b))
	switch {
	case stdout.over:
		return nil, 0, words, fmt.Errorf("the host's answer passed %d bytes", maxOutput)
	case ctx.Err() != nil:
		return nil, 0, words, fmt.Errorf("interrupted: %w", ctx.Err())
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		return nil, 0, words, fmt.Errorf("%w after %s", procutil.ErrTimeout, timeout)
	}
	if exit, ok := errors.AsType[*exec.ExitError](runErr); ok {
		return stdout.b, exit.ExitCode(), words, nil
	}
	if runErr != nil && !errors.Is(runErr, exec.ErrWaitDelay) {
		return nil, 0, words, fmt.Errorf("run %s: %w", argv[0], runErr)
	}
	return stdout.b, 0, words, nil
}

// Check reports whether attn's master for the host runs (ssh -O check).
func (c *Conn) Check(ctx context.Context) error {
	if c.controlPath == "" {
		return errors.New("no master: ssh logs in on every call")
	}
	_, code, words, err := c.run(ctx, c.control("check"), nil, controlWait)
	if err == nil && code != 0 {
		err = fmt.Errorf("no master for %s: %s", c.shown(), words)
	}
	return err
}

// Exit closes attn's master for the host, if one runs (ssh -O exit), and
// removes its socket, which a master killed leaves behind.
func (c *Conn) Exit(ctx context.Context) error {
	if c.controlPath == "" {
		return nil
	}
	if _, _, _, err := c.run(ctx, c.control("exit"), nil, controlWait); err != nil {
		return err
	}
	socket, err := c.ControlSocket(ctx)
	if err != nil {
		return err
	}
	if info, err := os.Lstat(socket); err == nil && info.Mode().Type() == fs.ModeSocket {
		if err := os.Remove(socket); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove the control socket: %w", err)
		}
	}
	return nil
}

// ControlSocket is the master's socket for the host, as ssh expands its
// control path for it (ssh -G, which connects nowhere).
func (c *Conn) ControlSocket(ctx context.Context) (string, error) {
	out, err := c.resolved(ctx)
	if err != nil {
		return "", err
	}
	if path := option(out, "controlpath"); path != "" && filepath.Dir(path) == filepath.Clean(c.opts.ControlDir) {
		return path, nil
	}
	return "", errors.New("ssh -G names no control socket of attn's")
}

// resolved is what ssh -G says of the host with every call's options, its
// config resolved for it, connecting nowhere.
func (c *Conn) resolved(ctx context.Context) (string, error) {
	argv := c.Argv("")
	argv = append(append([]string{argv[0], "-G"}, argv[1:len(argv)-2]...), argv[len(argv)-2:]...)
	out, code, words, err := c.run(ctx, argv, nil, controlWait)
	switch {
	case err != nil:
		return "", err
	case code != 0:
		return "", fmt.Errorf("ssh -G %s: exit status %d: %s", c.shown(), code, words)
	}
	return string(out), nil
}

// control is ssh's argv for -O cmd.
func (c *Conn) control(cmd string) []string {
	argv := c.Argv("")
	return append(append([]string{argv[0], "-O", cmd}, argv[1:len(argv)-2]...), argv[len(argv)-2:]...)
}

// ensureControlDir makes the folder of attn's control sockets, 0700.
func (c *Conn) ensureControlDir() error {
	if c.controlPath == "" {
		return nil
	}
	if err := os.MkdirAll(c.opts.ControlDir, 0o700); err != nil {
		return fmt.Errorf("make the folder of attn's ssh sockets: %w", err)
	}
	return nil
}

// typed is a failure in words that is each of kinds too, for a caller to
// tell.
type typed struct {
	error
	kinds []error
}

func (e typed) Unwrap() []error { return append([]error{e.error}, e.kinds...) }

// inWords says why ssh to the host failed, given its exit code and stderr's
// last lines: a login or host key it won't use by itself needs you (exit
// 255, but for the network), saying what to do, and 127 and 126 are the
// host's shell finding no attn, or one it can't run. Anything else is err.
// Where Shown stands for the destination, ssh's own words name it so too.
// The lines are read whole, as a long known_hosts path ahead of ssh's last
// words would cut them off the words a failure shows.
func (c *Conn) inWords(code int, words string, err error) error {
	if c.opts.Shown != "" {
		words = strings.ReplaceAll(words, c.opts.Destination, c.opts.Shown)
	}
	said := textutil.OneLine(words)
	words = textutil.Clean(words, 200)
	saying := func(some ...string) bool {
		return slices.ContainsFunc(some, func(s string) bool { return strings.Contains(said, s) })
	}
	switch {
	case code == 127:
		return fmt.Errorf("%w: %s", wire.ErrNoAttn, words)
	case code == 126:
		return fmt.Errorf("%w (a home mounted noexec?): %s", ErrNoExec, words)
	case code != 255:
		return err
	case saying("was revoked and you have requested strict checking", revokedByFile):
		return c.revokedKey()
	case changesKey(said):
		return c.changedKey()
	case refusesKey(said):
		return typed{fmt.Errorf("%w: ssh doesn't know %s's host key (%s): %s to check and accept it", wire.ErrNeedsYou, c.shown(), words, c.byHand()),
			[]error{ErrUnknownKey}}
	case saying("Too many authentication failures"):
		return c.tooManyKeys()
	case saying("Permission denied"):
		return c.needsLogin(words)
	}
	return fmt.Errorf("ssh couldn't reach %s: %s", c.shown(), words)
}

// revokedByFile is ssh refusing a key that RevokedHostKeys names.
const revokedByFile = "revoked by file"

// heldByCommand is where ssh says the key it refuses a host's for is, if it
// had it of the KnownHostsCommand in your ssh config: in place of a file.
const heldByCommand = "key in KnownHostsCommand-"

// changesKey reports whether ssh said that a host's key is another than the
// one it knew, and refusesKey that it won't use a host's key, for whatever
// reason.
func changesKey(said string) bool {
	return strings.Contains(said, "REMOTE HOST IDENTIFICATION HAS CHANGED") || strings.Contains(said, "has changed and you have requested strict checking")
}

func refusesKey(said string) bool {
	return changesKey(said) || strings.Contains(said, "Host key verification failed")
}

// byHand is what you do by hand where ssh would ask you: ssh to the host
// once, at the destination its provider names where Shown stands for it,
// which attn doesn't show.
func (c *Conn) byHand() string {
	if c.opts.Shown != "" {
		return "ssh to it once by hand"
	}
	return "run ssh " + c.opts.Destination + " once by hand"
}

// changedKey is ssh refusing a host key that changed: HostKey's command
// shows both; else, once you found out why, ssh, whose warning says the rest.
// It is wire.ErrKeyChanged but where Shown stands for the destination: there
// ssh-keygen -R of the old one comes first, after which ssh takes the new one
// by itself where AcceptNewKey says.
func (c *Conn) changedKey() error {
	then := "find out why, then " + c.byHand()
	switch {
	case c.opts.Shown != "" && c.opts.AcceptNewKey:
		then = "find out why; ssh-keygen -R <its host> removes the old one, and attn takes the new one"
	case c.opts.Shown != "":
		then = "find out why; ssh-keygen -R <its host> removes the old one, then ssh to it by hand"
	case c.opts.HostKey != "":
		then = c.opts.HostKey + " shows both, and asks"
	}
	err := fmt.Errorf("%w: %s's host key has changed since ssh last saw it: %s", wire.ErrNeedsYou, c.shown(), then)
	if c.opts.Shown != "" {
		return err
	}
	return typed{err, []error{wire.ErrKeyChanged}}
}

// revokedKey is ssh refusing a host key marked as one never to trust.
func (c *Conn) revokedKey() error {
	return fmt.Errorf("%w: %s's host key is marked revoked (%s in a known hosts file, or RevokedHostKeys), so attn trusts it no more than ssh does: see to it by hand",
		wire.ErrNeedsYou, c.shown(), markRevoked)
}

// framed wraps script so its output is framed: a subshell runs it, and
// its exit status is the call's.
func framed(script string) string {
	return "echo " + frameBegin + "\n(\n" + script + "\n)\ns=$?\necho " + frameEnd + "\nexit $s"
}

// frame returns what out holds between the frame's lines, and whether it
// holds the whole frame. An unfinished frame returns what it holds.
func frame(out []byte) ([]byte, bool) {
	begin := []byte(frameBegin + "\n")
	i := bytes.Index(out, begin)
	if i < 0 || (i > 0 && out[i-1] != '\n') {
		return nil, false
	}
	rest := out[i+len(begin):]
	end := []byte(frameEnd + "\n")
	j := bytes.LastIndex(rest, end)
	if j < 0 || (j > 0 && rest[j-1] != '\n') {
		return rest, false
	}
	return rest[:j], true
}

// token is an argument attn passes to a host's script: hex, an id, a
// word or a flag.
var token = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// lastLines returns s's last three non-blank lines, joined on one line.
func lastLines(s string) string {
	var lines []string
	for line := range strings.SplitSeq(s, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			lines = append(lines, t)
		}
	}
	return strings.Join(lines[max(0, len(lines)-3):], " · ")
}

// capped keeps up to max bytes, noting whether more came.
type capped struct {
	b    []byte
	max  int
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	if len(c.b)+len(p) > c.max {
		c.over = true
		return 0, errors.New("past the cap")
	}
	c.b = append(c.b, p...)
	return len(p), nil
}

// tail keeps the last max bytes written to it.
type tail struct {
	b   []byte
	max int
}

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if over := len(t.b) - t.max; over > 0 {
		t.b = t.b[over:]
	}
	return len(p), nil
}
