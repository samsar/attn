package cmd

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/hostinstall"
	"github.com/samsar/attn/internal/node/sshconn"
	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/safefile"
	"github.com/samsar/attn/internal/textutil"
	"github.com/samsar/attn/internal/version"
)

const (
	// connectWait bounds the wait for a host put there to be connected.
	connectWait = 30 * time.Second
	// helloWait bounds the new node's handshake; cleanupWait the removal
	// of what a failed add made, and cutOffCleanupWait that once the add is
	// cut off: with the seconds each stalled ssh takes to be given up on, it
	// ends within the 10 s a board that quits gives it.
	helloWait         = 30 * time.Second
	cleanupWait       = time.Minute
	cutOffCleanupWait = 4 * time.Second
	// lockQuiet is how long a command waits for the host's lock before
	// saying it waits.
	lockQuiet = time.Second
)

// errDeclined means you answered no: nothing changed.
var errDeclined = errors.New("nothing changed")

// hostSide is attn's reach into one ssh host, for attn host add, take and
// remove: hostinstall's steps there, the node's handshake, and attn's
// master for it.
type hostSide interface {
	Probe(ctx context.Context) (hostinstall.Probe, error)
	Refusal(p hostinstall.Probe, take bool) error
	Build(arch string) (hostinstall.Build, error)
	Push(ctx context.Context, p hostinstall.Probe, b hostinstall.Build, progress func(sent int64)) (hostinstall.Pushed, error)
	Install(ctx context.Context, b hostinstall.Build, take, linger bool) (hostinstall.Installed, error)
	Hooks(ctx context.Context, do hostinstall.HooksDo, harnesses []string) (hostinstall.HookedAll, error)
	Doctor(ctx context.Context, with []string) (hostinstall.Diagnosis, error)
	Remove(ctx context.Context) (hostinstall.Removed, error)
	// Hello dials the host's node and returns its handshake.
	Hello(ctx context.Context) (wire.Hello, error)
	// Close closes attn's master for the host and removes its socket.
	Close(ctx context.Context) error
	// Terminal is ssh's argv to run attn with args there in this terminal
	// (sshconn.Conn.Terminal).
	Terminal(args ...string) ([]string, error)
	// HostKey fetches the host's key, logging in nowhere; TrustKey fetches
	// it again and adds it to your known hosts where it has the fingerprint
	// given (sshconn.Conn.FetchKey and TrustKey).
	HostKey(ctx context.Context) (sshconn.HostKey, error)
	TrustKey(ctx context.Context, fingerprint string) (sshconn.Trusted, error)
	// ChangedKey fetches the host's key too, and finds the ones you trust
	// for it that it no longer has; ReplaceKey puts it in their place where,
	// fetched again, it is the same (sshconn.Conn.ChangedKey and ReplaceKey).
	ChangedKey(ctx context.Context) (sshconn.KeyChange, error)
	ReplaceKey(ctx context.Context, change sshconn.KeyChange) (sshconn.Replaced, error)
	// LogIn runs ssh to the host in this terminal, which asks you for what
	// it needs, and leaves attn's master up (sshconn.Conn.LogIn), offering
	// none of your keys with noKeys. For the board (board) the terminal is
	// stdin alone. LoggedIn reports whether attn's master runs.
	LogIn(ctx context.Context, board, noKeys bool) error
	LoggedIn(ctx context.Context) bool
}

// sshSide is hostSide over the system's ssh.
type sshSide struct {
	*hostinstall.Host
	conn *sshconn.Conn
}

// target is a host as attn's ssh reaches it: its destination; shown,
// where set, naming it in ssh's failures in the destination's place, a
// provider's machine's never shown; newKey, set for a machine attn made,
// ssh taking a host key it hasn't seen, refusing a changed one still; and
// unheld, set for a host config.yaml doesn't name yet.
type target struct {
	dest, shown    string
	newKey, unheld bool
}

// login is the command that logs ssh in to host name at to, which a failure
// for a login names: none for a machine config.yaml doesn't name, as its
// destination, which the command would take, is never shown.
func (to target) login(name string) string {
	switch {
	case !to.unheld:
		return "attn host login " + name
	case to.shown != "":
		return ""
	}
	return "attn host login " + name + " --ssh " + to.dest
}

// hostKey is the command that replaces host name's key where it changed,
// which a failure for one names: none for a host config.yaml doesn't name,
// whose add asks, nor for a provider's machine.
func (to target) hostKey(name string) string {
	if to.unheld || to.shown != "" {
		return ""
	}
	return "attn host key " + name
}

// newSSHSide reaches host name as to says with this attn's Linux builds.
func newSSHSide(h home.Home, name string, to target) (hostSide, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("find the attn binary: %w", err)
	}
	builds, err := hostinstall.FindBuilds(exe)
	if err != nil {
		return nil, err
	}
	id, err := daemon.AttnID(h)
	if err != nil {
		return nil, err
	}
	conn := sshconn.New(sshconn.Options{Destination: to.dest, Shown: to.shown, AcceptNewKey: to.newKey, Login: to.login(name), HostKey: to.hostKey(name),
		ControlDir: h.SSHDir(), Config: os.Getenv(sshconn.ConfigEnv), Env: daemon.HostEnv(os.Environ())})
	return &sshSide{conn: conn, Host: &hostinstall.Host{
		Name: name, Conn: conn, Builds: builds, Self: hostinstall.SelfRevision(), Attn: id, Version: version.Version, Commit: version.Commit,
	}}, nil
}

func (s *sshSide) Build(arch string) (hostinstall.Build, error) { return s.Builds.For(arch) }

func (s *sshSide) Hello(ctx context.Context) (wire.Hello, error) {
	stream, err := s.conn.Dial(ctx)
	if err != nil {
		return wire.Hello{}, err
	}
	c, err := wire.Connect(ctx, stream)
	if err != nil {
		return wire.Hello{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, helloWait)
	defer cancel()
	hello, err := c.Hello(ctx)
	return hello, errors.Join(err, c.Close())
}

func (s *sshSide) Close(ctx context.Context) error { return s.conn.Exit(ctx) }

func (s *sshSide) Terminal(args ...string) ([]string, error) { return s.conn.Terminal(args...) }

func (s *sshSide) HostKey(ctx context.Context) (sshconn.HostKey, error) { return s.conn.FetchKey(ctx) }

func (s *sshSide) TrustKey(ctx context.Context, fingerprint string) (sshconn.Trusted, error) {
	return s.conn.TrustKey(ctx, fingerprint)
}

func (s *sshSide) ChangedKey(ctx context.Context) (sshconn.KeyChange, error) {
	return s.conn.ChangedKey(ctx)
}

func (s *sshSide) ReplaceKey(ctx context.Context, change sshconn.KeyChange) (sshconn.Replaced, error) {
	return s.conn.ReplaceKey(ctx, change)
}

func (s *sshSide) LogIn(ctx context.Context, board, noKeys bool) error {
	terminal := os.Stderr
	if board {
		terminal = os.Stdin
	}
	return s.conn.LogIn(ctx, terminal, noKeys)
}

func (s *sshSide) LoggedIn(ctx context.Context) bool { return s.conn.Check(ctx) == nil }

func newHostAddCmd(d deps) *cobra.Command {
	var linger, hooks, force bool
	var keys keysTrusted
	cmd := &cobra.Command{
		Use:   "add <name> [ssh <destination> | <provider> <machine>]",
		Short: "Put attn on a Linux host over ssh, and hold it beside this Mac",
		Long: `Put attn on a Linux host (x86_64 or aarch64) that your ssh reaches, and
hold it beside this Mac. The destination is as ssh takes it: an alias of
your ~/.ssh/config, user@host, or ssh://user@host:port. ssh runs in batch
mode: it never asks for a password, a passphrase or a code, so where it
would, attn host login <name> --ssh <destination> logs in first. A host
key ssh doesn't know yet, attn fetches, logging in nowhere, and shows
(ED25519 SHA256:…): in a terminal it asks whether to trust it, as ssh's
own yes would, and --host-key SHA256:… trusts that key alone. Trusted, its
line goes in your known hosts file as ssh writes it. One you trust under
another name already is said to be. A host key that changed is shown beside
the one you trust, and replaced once you type the host's name, or by
--replace-host-key SHA256:… alone (attn host key --help says how).

attn looks at the host, pushes this Mac's Linux build for it (attn-linux-
<arch>, beside this attn) into ~/.attn there, checks it, and starts its
node: kept by a systemd user unit where lingering is on, else detached.
Lingering off, it asks to turn it on (--linger answers yes). Once the
node answers, it adds the host to config.yaml and restarts the daemon.
It asks to put attn's hooks in Claude's settings there, and attn's plugin
in OpenCode and its hooks in Codex where each is there and on in
config.yaml here, so each agent's turn reaches the board at once (--hooks
answers yes; with no terminal the answer is no); attn host remove takes
out exactly what it put in. Codex runs them once you trust them, which an
agent asks as it opens there. Last, it says what the host has for agents,
as attn doctor --host does. Nothing of attn's goes outside ~/.attn there
but lingering, the hooks and the plugin, if you say so. Run again, it puts right what it
finds wrong: for a host config.yaml names, its name alone will do (attn
host add <name> --hooks).

With a provider and a machine (attn host add box exe box), attn takes a
machine that exists. Over an ssh host config.yaml names, it moves the host
onto the provider, keeping its ssh: and its node: it checks the machine
runs and is the one ssh: reaches (ssh -G, connecting nowhere; --force
skips that), keeps config.yaml as it was in config.yaml.before-provider
(once), restarts the daemon, and checks the host's node is the same, else
puts config.yaml back. attn host add <name> ssh <destination>, its kept
ssh:, puts it back. A new name puts attn on the machine as above, through
the provider's way in.`,
		Args: cobra.RangeArgs(1, 3),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := keys.check(); err != nil {
				return err
			}
			p := putting{name: args[0], linger: linger, hooks: hooks, keys: keys}
			switch {
			case len(args) == 3 && args[1] == "ssh":
				p.dest = args[2]
			case len(args) == 3 && keys != (keysTrusted{}):
				return fmt.Errorf("%s: attn host add %s ssh <destination> %s", keys.forSSH(), args[0], keys)
			case len(args) == 3:
				p.provider, p.machine = args[1], args[2]
				return d.onMachine(cmd.Context(), p, force)
			case len(args) != 1:
				return fmt.Errorf("attn host add takes ssh hosts and providers' machines: attn host add %s ssh <destination>, or attn host add %s exe <machine>; "+
					"an exec host is written in config.yaml by hand", args[0], args[0])
			}
			return d.putOn(cmd.Context(), p)
		},
	}
	cmd.Flags().BoolVar(&linger, "linger", false, "turn lingering on there without asking")
	cmd.Flags().BoolVar(&hooks, "hooks", false, "put attn's hooks in Claude's settings there, and in OpenCode and Codex, without asking")
	cmd.Flags().BoolVar(&force, "force", false, "move the host onto the machine though ssh: doesn't resolve to it")
	keys.flags(cmd)
	return cmd
}

func newHostTakeCmd(d deps) *cobra.Command {
	var linger, hooks, yes bool
	var keys keysTrusted
	cmd := &cobra.Command{
		Use:   "take <name> [ssh <destination>]",
		Short: "Follow a host's node another attn follows, from this Mac",
		Long: `Follow a host's node that another attn (another Mac's, or another home's)
follows: attn stops that node and removes its log, so the other attn
loses what it hadn't read, then goes on as attn host add does. The host
is the one config.yaml names, or a new one given as add takes it. It asks
first (--yes answers yes). A host key ssh doesn't know yet, or one that
changed, is asked about as add asks, which --yes doesn't answer: --host-key
and --replace-host-key do.`,
		Args: cobra.RangeArgs(1, 3),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := keys.check(); err != nil {
				return err
			}
			p := putting{name: args[0], take: true, linger: linger, hooks: hooks, yes: yes, keys: keys}
			switch {
			case len(args) == 3 && args[1] == "ssh":
				p.dest = args[2]
			case len(args) != 1:
				return fmt.Errorf("attn host take %s, or attn host take %s ssh <destination>", args[0], args[0])
			}
			return d.putOn(cmd.Context(), p)
		},
	}
	cmd.Flags().BoolVar(&linger, "linger", false, "turn lingering on there without asking")
	cmd.Flags().BoolVar(&hooks, "hooks", false, "put attn's hooks in Claude's settings there, and in OpenCode and Codex, without asking")
	cmd.Flags().BoolVar(&yes, "yes", false, "take it without asking")
	keys.flags(cmd)
	return cmd
}

// putting is attn host add, take or new under way: the host and what was
// asked, the host keys you trust among it; for a provider's machine, the provider, its name for it,
// how a failure names it, never by its destination, and whether attn made
// it, so ssh takes its host key on first sight; whether config.yaml has the
// host already (repair), whether this run made ~/.attn there (made), and
// attn's ssh master there (began), which ran before it where you logged in;
// the build put there and the bytes sent; the host, this Mac's home and its
// daemon; how long the host may take to connect once held; and, for attn
// host new, the machine to go on with, where it is to make none, and
// what says, once, where the machine is left as it is cut off.
type putting struct {
	name, dest               string
	provider, machine, shown string
	newKey                   bool
	keys                     keysTrusted
	take, linger, hooks, yes bool
	repair, made, began      bool
	build                    string
	sent                     int64
	side                     hostSide
	out                      io.Writer
	h                        home.Home
	c                        *client.Client
	wait                     time.Duration
	goesOn                   string
	sayKept                  func()
}

// entry is the host as config.yaml holds it once attn is there: an ssh
// host by its destination, a provider's by its machine.
func (p *putting) entry() config.Host {
	if p.provider != "" {
		return config.Host{Name: p.name, Provider: p.provider, Machine: p.machine}
	}
	return config.Host{Name: p.name, SSH: p.dest}
}

// hostLog appends to the daemon's log, where a person reads what attn did
// to a host: the commands' lines beside the daemon's own. Nothing is
// logged where it can't be opened.
func hostLog(h home.Home) (*slog.Logger, func()) {
	f, err := os.OpenFile(h.DaemonLog(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return slog.New(slog.DiscardHandler), func() {}
	}
	return slog.New(slog.NewJSONHandler(f, nil)), func() { _ = f.Close() } // each line is written whole as it is logged
}

// putOn puts attn on a host and holds it: checks touching nothing, the
// probe and its refusals, the push where the build isn't there, attn node
// install, the new node's handshake, then config.yaml and the daemon.
// What a failed add made there, it removes. The daemon's log says the
// host added, or the step that failed.
func (d deps) putOn(ctx context.Context, p putting) error {
	h, err := home.Resolve()
	if err != nil {
		return err
	}
	p.h, p.out = h, d.stdout
	if back, err := d.wayBack(ctx, p); back || err != nil {
		return err
	}
	if err := d.checkConfig(ctx, &p); err != nil {
		return err
	}
	return d.putThere(ctx, p)
}

// putThere puts attn on the host p names, its config checked, under the
// host's lock: the steps there, then config.yaml and the daemon. What a
// failed put made there, it removes, and the ssh master it began, it closes;
// one cut off says first where it leaves a machine attn made, as the removal
// may outlast whoever waits. The
// daemon's log says the host added, or the step that failed.
func (d deps) putThere(ctx context.Context, p putting) error {
	h := p.h
	var err error
	// The home is made, and its daemon running, before the host's lock or
	// attn's id is written into it.
	if _, p.c, err = d.connect(ctx); err != nil {
		return err
	}
	lock, err := d.lockHost(ctx, h, p.name)
	if err != nil {
		return err
	}
	defer lock.Release()
	if p.side, err = d.host(h, p.name, target{dest: p.dest, shown: p.shown, newKey: p.newKey, unheld: !p.repair}); err != nil {
		return err
	}
	log, closeLog := hostLog(h)
	defer closeLog()
	start := time.Now()
	err = d.putSteps(ctx, &p)
	if err != nil {
		log.Warn("host add failed", "host", p.name, "why", textutil.Clean(err.Error(), 200))
	} else {
		log.Info("host added", "host", p.name, "version", version.Version, "commit", version.Commit, "hash", p.build,
			"bytes", p.sent, "took", time.Since(start).Round(time.Millisecond).String(), "take", p.take)
	}
	if err == nil {
		return nil
	}
	if ctx.Err() != nil && p.sayKept != nil {
		p.sayKept()
	}
	cleanup, cancel := cleanupContext(ctx)
	defer cancel()
	if p.made {
		if _, rerr := p.side.Remove(cleanup); rerr != nil {
			if ctx.Err() != nil && p.sayKept == nil {
				p.say("cut off; the ~/.attn it made there is left: the same attn host add again goes on with it") // the error isn't printed
			}
			err = fmt.Errorf("%w; the ~/.attn it made there is left: %w", err, rerr)
		} else {
			err = fmt.Errorf("%w; it took away the ~/.attn it made there", err)
		}
	}
	if p.began {
		// Left up, it would pass for a login of yours, which the next add
		// leaves for the daemon.
		if cerr := p.side.Close(cleanup); cerr != nil {
			log.Warn("attn's ssh master is left", "host", p.name, "why", textutil.Clean(cerr.Error(), 200))
		}
	}
	return err
}

// cleanupContext is what a failed add removes what it made in: it outlives
// ctx, for cleanupWait at most, and for cutOffCleanupWait once ctx ends.
func cleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupWait)
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(cutOffCleanupWait, cancel) })
	return cleanup, func() {
		stop()
		cancel()
	}
}

// lockHost takes host name's lock, which attn holds while it changes the
// host (the daemon's upgrade, or another attn host command).
func (d deps) lockHost(ctx context.Context, h home.Home, name string) (*hostinstall.HostLock, error) {
	return d.lock(ctx, name, "attn changes it already (an upgrade by the daemon, or another attn host command)", func(ctx context.Context) (*hostinstall.HostLock, error) {
		return hostinstall.Lock(ctx, h.SSHDir(), name)
	})
}

// lock takes a lock by take for host name, waiting until ctx ends while
// another has it, and saying after lockQuiet that it waits, while what, and,
// in a terminal, what stops it.
func (d deps) lock(ctx context.Context, name, what string, take func(context.Context) (*hostinstall.HostLock, error)) (*hostinstall.HostLock, error) {
	quiet, cancel := context.WithTimeout(ctx, lockQuiet)
	lock, err := take(quiet)
	cancel()
	if !errors.Is(err, wire.ErrBusy) || ctx.Err() != nil {
		return lock, err
	}
	stops := ""
	if d.isTerminal() {
		stops = "; ctrl+c stops" // not on the board, whose row says this too: there it quits the board
	}
	fmt.Fprintf(d.stdout, "%s: waiting while %s%s\n", name, what, stops)
	return take(ctx)
}

// checkConfig checks, touching nothing, the name, the destination and
// config.yaml: a host there by that name must be this one (which is put
// right, a provider's through its way in while its machine runs), and
// config.yaml one attn can add it to.
func (d deps) checkConfig(ctx context.Context, p *putting) error {
	if !config.ValidHostName(p.name) {
		return notAHostName(p.name)
	}
	data, file, err := configIn(p.h)
	if err != nil {
		return err
	}
	there, err := d.reachIn(ctx, p.h, file, p.name)
	_, gone := errors.AsType[*noHostError](err)
	lacking, lacks := errors.AsType[*lackingError](err)
	switch {
	case gone:
		// A new host, which add puts in config.yaml.
	case lacks:
		return fmt.Errorf("%s is %s's machine %s in config.yaml: attn host remove %s --forget first", p.name, lacking.host.Provider, lacking.host.Machine, p.name)
	case errors.Is(err, errExecHost):
		return fmt.Errorf("%s is an exec host in config.yaml, which attn doesn't put itself on", p.name)
	case err != nil:
		return err
	default:
		dest, err := there.destination()
		switch {
		case err != nil:
			return err
		case p.dest == "":
			p.dest = dest
		case dest != p.dest:
			return fmt.Errorf("%s is ssh %s in config.yaml: attn host remove %s first", p.name, dest, p.name)
		}
		if there.provider != config.StaticProvider {
			p.provider, p.machine, p.shown = there.provider, there.host.Machine, there.shown()
		}
		p.repair = true
	}
	if p.dest == "" {
		verb := "add"
		if p.take {
			verb = "take"
		}
		return fmt.Errorf("config.yaml names no %s: attn host %s %s ssh <destination>", p.name, verb, p.name)
	}
	if !config.ValidDestination(p.dest) {
		return notADestination(p.dest)
	}
	if p.keys != (keysTrusted{}) && p.shown != "" {
		return fmt.Errorf("%s <destination>, and %s is %s's machine %s", p.keys.forSSH(), p.name, p.provider, p.machine)
	}
	if !p.repair {
		if _, err := config.EditHosts(data, p.name, &config.Host{Name: p.name, SSH: p.dest}); err != nil {
			return err
		}
	}
	return nil
}

func notAHostName(name string) error {
	return fmt.Errorf("%q isn't a host's name: lower-case letters, digits and -, at most 32, and not local", name)
}

func notADestination(dest string) error {
	return fmt.Errorf("%q isn't a destination attn passes to ssh: letters, digits and ._-+@:[]/, not beginning with -, at most 255", dest)
}

// putSteps runs the steps on the host, then the writes on this Mac. A host
// key ssh won't take, of a host reached by the destination you gave, is yours
// to settle first (settleKey), and a login ssh can't do by itself yours to do
// (attn host login), which its failure names.
func (d deps) putSteps(ctx context.Context, p *putting) error {
	p.began = !p.side.LoggedIn(ctx)
	probe, err := p.side.Probe(ctx)
	switch settled, keyErr := d.settleKey(ctx, p, err); {
	case errors.Is(keyErr, errDeclined):
		return keyErr
	case keyErr != nil:
		return fmt.Errorf("%s: %w", p.name, keyErr)
	case settled:
		probe, err = p.side.Probe(ctx)
	}
	switch {
	case errors.Is(err, wire.ErrLogin):
		return fmt.Errorf("%s: %w", p.name, err)
	case err != nil:
		return fmt.Errorf("%s: looking at the host: %w", p.name, err)
	}
	p.say("%s %s (%s); %s", probe.OS, probe.Arch, filepath.Base(probe.Shell), homeWords(probe))
	if err := p.side.Refusal(probe, p.take); err != nil {
		return err
	}
	if err := p.secondName(ctx, probe); err != nil {
		return err
	}
	if p.take {
		if err := d.confirm(fmt.Sprintf("attn host take %s stops the node there, another attn's (%s), and removes its log: that attn loses what it hadn't read. Take %s?",
			p.name, cmp.Or(probe.Owner(), "none"), p.name), p.yes, "attn host take"); err != nil {
			return err
		}
	}
	b, err := p.side.Build(probe.GOArch)
	if err != nil {
		return err
	}
	p.build = b.Name()
	if !probe.Holds(b) {
		if err := d.push(ctx, p, probe, b); err != nil {
			return err
		}
	}
	p.say("checked (sha256 %s), in place at ~/.attn/builds/%s", b.Short(), b.Name())
	in, err := p.side.Install(ctx, b, p.take, d.lingers(p, probe))
	if err != nil {
		return fmt.Errorf("%s: installing it there: %w", p.name, err)
	}
	p.say("%s", keptLine(in, probe))
	d.putHooks(ctx, p, probe)
	if in.Left > 0 {
		p.say("a node attn didn't start runs there (pid %d), which attn left: kill %d there stops it", in.Left, in.Left)
	}
	hello, err := p.side.Hello(ctx)
	switch {
	case err != nil:
		return fmt.Errorf("%s: starting the node: %w", p.name, err)
	case hello.Hash != b.Hash:
		return fmt.Errorf("%s: its node runs sha256 %.16s…, not the build attn pushed (%s)", p.name, hello.Hash, b.Short())
	case hello.Version != version.Version || hello.Commit != version.Commit:
		return fmt.Errorf("%s: its node runs %s, but that is attn %s (%s), not this Mac's %s (%s): make build writes both, then run this again", p.name, b.Path,
			hello.Version, shortCommit(hello.Commit), version.Version, shortCommit(version.Commit))
	}
	p.made = false // the node answers: what's there stays
	if err := d.hold(ctx, p); err != nil {
		return err
	}
	d.sayDoctor(ctx, p.name, p.side, askedOf(harnessesOf(p.h)))
	return nil
}

// settleKey has you settle the host's key where refused, how reaching the
// host failed, is ssh not taking it: one new to it, or another than the one
// you trust. settled reports that it was, so the host can be reached again.
func (d deps) settleKey(ctx context.Context, p *putting, refused error) (settled bool, err error) {
	switch {
	case p.shown != "":
		return false, nil
	case errors.Is(refused, sshconn.ErrUnknownKey):
		return true, d.trustKey(ctx, p)
	case errors.Is(refused, wire.ErrKeyChanged):
		return true, d.replaceKey(ctx, p.h, p.side, p.name, p.dest, p.keys.replace)
	}
	return false, nil
}

// trustKey has you trust the host's key, which ssh doesn't know yet, as
// ssh's own yes would, then adds it to your known hosts: attn fetches it,
// logging in nowhere, and shows it. --host-key trusts that key alone, a
// terminal asks, and with neither it needs you, naming the key and the
// flag; --yes trusts none. Trusting fetches it again, and a key other than
// the one shown is refused, writing nothing.
func (d deps) trustKey(ctx context.Context, p *putting) error {
	key, err := p.side.HostKey(ctx)
	if err != nil {
		return err
	}
	switch {
	case p.keys.trust == key.Fingerprint:
	case p.keys.trust != "":
		return newKeyNeedsYou(p.dest, key, p.keys.trust)
	case !d.isTerminal():
		return newKeyNeedsYou(p.dest, key, "")
	default:
		p.say("%s", newKeyWords(p.dest, key))
		if err := d.confirm(p.name+": trust it and go on, as ssh's own yes would?", false, ""); err != nil {
			return err
		}
	}
	trusted, err := p.side.TrustKey(ctx, key.Fingerprint)
	if other, ok := errors.AsType[*sshconn.OtherKeyError](err); ok {
		return newKeyNeedsYou(p.dest, other.Key, key.Fingerprint)
	}
	if err != nil {
		return fmt.Errorf("trusting %s's host key: %w", p.dest, err)
	}
	lines := "its line"
	if n := len(trusted.Key.Lines); n > 1 {
		lines = fmt.Sprintf("its %d lines", n)
	}
	p.say("%s's %s key trusted: %s added to %s", p.dest, trusted.Key.Type, lines, trusted.Shown)
	return nil
}

// newKeyWords says a host key ssh doesn't know yet, as you check it, and
// which other hosts you trust it for already: the board reads its type and
// fingerprint from these words.
func newKeyWords(dest string, key sshconn.HostKey) string {
	words := dest + "'s host key is new to ssh: " + key.String()
	if also := key.Also.Words(); also != "" {
		words += ", " + also
	}
	return words
}

// newKeyNeedsYou is a host key new to ssh that you haven't trusted: not
// the one you said to trust, where you named one, and what trusts it.
func newKeyNeedsYou(dest string, key sshconn.HostKey, said string) error {
	words := newKeyWords(dest, key)
	if said != "" {
		words += ", not " + said + ", which you said to trust"
	}
	return fmt.Errorf("%w: %s; if it is the host's, %s %s trusts it", wire.ErrNeedsYou, words, hostKeyFlag, key.Fingerprint)
}

// sayDoctor prints what host has for agents, those of the harnesses with
// names among them, as its doctor says, under a line naming it.
func (d deps) sayDoctor(ctx context.Context, host string, side hostSide, with []string) {
	fmt.Fprintf(d.stdout, "on %s:\n", host)
	_ = printFindings(d.stdout, hostDoctor(ctx, side, with)) // stdout's own failure has nowhere to go
}

// hostDoctor is what a host has for agents, those of the harnesses with names
// among them, as its doctor says there; where its doctor can't answer, why.
func hostDoctor(ctx context.Context, side hostSide, with []string) []finding {
	found, err := side.Doctor(ctx, with)
	if err != nil {
		return []finding{{warn, "doctor", fmt.Sprintf("attn node doctor there didn't answer: %s", textutil.Clean(err.Error(), 200))}}
	}
	findings := make([]finding, 0, len(found.Findings))
	for _, f := range found.Findings {
		findings = append(findings, finding{verdictOf[f.Verdict], f.Topic, f.Text})
	}
	return findings
}

// verdictOf is each verdict a host's doctor says, as attn doctor shows it.
var verdictOf = map[string]verdict{hostinstall.VerdictPass: pass, hostinstall.VerdictWarn: warn, hostinstall.VerdictFail: fail}

// putHooks has attn's hooks put in the harness attn always runs there
// (Claude), and in each other that is there and that config.yaml turns on here,
// where you say so: a terminal asks once for all (--hooks answers yes; without
// one the answer is no), unless Claude's are there already, attn's or someone
// else's, which an add again puts right without asking. A yes to Claude's alone,
// before another harness was there, is none to that one's: its first start there
// asks. The answer is recorded there; a failure leaves the add going on without
// them, saying so. One whose hooks attn holds back (HooksHeld) is left out.
func (d deps) putHooks(ctx context.Context, p *putting, probe hostinstall.Probe) {
	var rec hostinstall.Record
	if probe.Record != nil {
		rec = *probe.Record
	}
	var always, on, others harness.Kinds // on: those config.yaml turns on; others: of on, those to put hooks in
	install := p.hooks
	cfg := harnessesOf(p.h)
	for _, k := range adapter.Kinds {
		stand := rec.HooksOf(k.ID).Hooks
		switch known, _ := config.HarnessOf(k.ID); {
		case known.Always:
			always = append(always, k)
			install = install || stand == hostinstall.HooksAttn || stand == hostinstall.HooksTheirs
		case cfg.Runs(k.ID) && model.HarnessFactsOf(k.ID).OnHosts() && model.HooksHeldWords(k.ID) == "":
			on = append(on, k)
			if p.hooks || stand == hostinstall.HooksAttn {
				others = append(others, k)
			}
		}
	}
	if !install && d.isTerminal() {
		what := "attn's hooks in Claude's settings there"
		if len(on) > 0 {
			// Unanswered, the question is Claude's alone.
			if stand, err := p.side.Hooks(ctx, hostinstall.HooksStatus, slices.Concat(always, on).IDs()); err == nil {
				var too []string
				others, too = askedToo(on, others, stand)
				if len(too) > 0 {
					what += ", and " + strings.Join(too, " and ")
				}
			}
		}
		install = d.confirm(fmt.Sprintf("%s: put %s, so each agent's turn reaches the board at once? attn host remove takes them out", p.name, what), false, "") == nil
	}
	do := hostinstall.HooksInstall
	if !install {
		do, others = hostinstall.HooksUninstall, nil
	}
	hooked, err := p.side.Hooks(ctx, do, slices.Concat(always, others).IDs())
	if err != nil {
		p.say("attn's hooks didn't all go in there: %s; attn host add %s again puts them there", textutil.Clean(err.Error(), 200), p.name)
		return
	}
	switch {
	case hooked.Changed && hooked.Hooks == hostinstall.HooksAttn:
		p.say("attn's hooks put in %s, which attn backed up first", hooked.Path)
	case hooked.Changed:
		p.say("attn's hooks taken out of %s", hooked.Path)
	}
	for _, k := range others {
		if words := hookedWords(k.ID, hooked.Of(k.ID)); words != "" {
			p.say("%s", words)
		}
	}
}

// hookedWords says what putting attn's hooks in harness id on a host came to,
// one being its part of the answer, nil where it isn't there; "" where that
// changed nothing.
func hookedWords(id string, one *hostinstall.Hooked) string {
	facts, name := model.HarnessFactsOf(id), model.HarnessWord(id)
	switch {
	case one == nil:
		return ""
	case facts.Plugin && one.Hooks == hostinstall.HooksTheirs:
		return one.Path + " holds a plugin this attn didn't write, which attn left alone"
	case one.Hooks == hostinstall.HooksOff:
		return fmt.Sprintf("%s has no home there yet: attn's %s go in as an agent starts", name, facts.HooksWord())
	case !one.Changed:
		return ""
	}
	words := fmt.Sprintf("attn's %s put in %s, at %s", facts.HooksWord(), name, one.Path)
	if facts.HooksTrusted {
		words += "; it runs them once you trust them, which an agent asks as it opens there"
	}
	return words
}

// askedToo are the harnesses of on that stand says are there, beside those
// already in others, and each in words, for the question to name.
func askedToo(on, others harness.Kinds, stand hostinstall.HookedAll) (harness.Kinds, []string) {
	var words []string
	for _, k := range on {
		if stand.Of(k.ID) == nil {
			continue
		}
		if _, already := others.Get(k.ID); !already {
			others = append(others, k)
		}
		words = append(words, "its "+model.HarnessFactsOf(k.ID).HooksWord()+" in "+model.HarnessWord(k.ID))
	}
	return others, words
}

// secondName refuses a host whose node another host already reaches.
func (p *putting) secondName(ctx context.Context, probe hostinstall.Probe) error {
	if probe.Node == "" {
		return nil
	}
	held, err := p.c.Hosts(ctx)
	if err != nil {
		return err
	}
	for _, other := range held.Hosts {
		if other.Name != p.name && other.Node != nil && other.Node.ID == probe.Node {
			return fmt.Errorf("%w: %s's node (%s) is the one %s reaches already: attn holds a node by one name", hostinstall.ErrRefused, p.name, probe.Node, other.Name)
		}
	}
	return nil
}

// push pushes b, saying so as it starts and showing its progress on a
// terminal.
func (d deps) push(ctx context.Context, p *putting, probe hostinstall.Probe, b hostinstall.Build) error {
	what := fmt.Sprintf("pushing attn %s (%s) for linux/%s", version.Version, shortCommit(version.Commit), b.Arch)
	line := p.name + ": " + what + ": "
	var progress func(int64)
	if !d.isTerminal() {
		p.say("%s", what)
	} else {
		progress = func(sent int64) { fmt.Fprintf(p.out, "\r%s%s", line, hostinstall.Megabytes(sent)) }
	}
	pushed, err := p.side.Push(ctx, probe, b, progress)
	p.made, p.sent = pushed.Made, pushed.Sent
	if progress != nil {
		fmt.Fprint(p.out, "\r")
	}
	if err != nil {
		fmt.Fprintf(p.out, "%s%s, cut off\n", line, hostinstall.Megabytes(pushed.Sent))
		return fmt.Errorf("%s: pushing the build: %w", p.name, err)
	}
	fmt.Fprintf(p.out, "%s%s … %.1f s\n", line, hostinstall.Megabytes(pushed.Sent), pushed.Took.Seconds())
	return nil
}

// lingers asks whether to turn lingering on, where systemd is there and
// lingering off: --linger answers yes, a terminal asks, and without one
// the answer is no.
func (d deps) lingers(p *putting, probe hostinstall.Probe) bool {
	switch {
	case probe.Linger || !probe.SystemdRun:
		return false
	case p.linger:
		return true
	case !d.isTerminal():
		return false
	}
	return d.confirm(fmt.Sprintf("%s: lingering is off for %s there, so systemd keeps no node without a login. Turn it on (loginctl enable-linger)?",
		p.name, probe.User), false, "") == nil
}

// hold writes the host into config.yaml, closes the master the command
// began, where it did, and restarts the daemon, so the daemon logs in by
// itself; one that ran before may be a login of yours, which the daemon
// couldn't do again, and stays for it to ride. It then waits for the host to
// be connected and says where it stands. A host config.yaml had already is
// restarted only where the daemon doesn't hold it connected: one it holds as
// needing you, or refused after an upgrade failed, would otherwise wait out
// minutes before it is asked again.
func (d deps) hold(ctx context.Context, p *putting) error {
	did := []string{"in config.yaml already"}
	restart := true
	if p.repair {
		connected, err := heldConnected(ctx, p.c, p.name)
		if err != nil {
			return err
		}
		restart = !connected
	} else {
		entry := p.entry()
		if _, err := safefile.Edit(p.h.Config(), 0o600, func(f safefile.File) ([]byte, error) {
			return config.EditHosts(f.Data, p.name, &entry)
		}, nil); err != nil {
			return fmt.Errorf("%s: adding it to config.yaml: %w", p.name, err)
		}
		did = []string{"added to config.yaml"}
	}
	if p.began {
		if err := p.side.Close(ctx); err != nil {
			return fmt.Errorf("%s: closing attn's ssh master: %w", p.name, err)
		}
		p.began = false
	}
	if restart {
		p.say("holding it: restarting the daemon")
		if _, err := d.restartDaemon(ctx, p.h); err != nil {
			return fmt.Errorf("%s: restarting the daemon: %w", p.name, err)
		}
		did = append(did, "restarted the daemon")
	}
	wait := cmp.Or(p.wait, connectWait)
	host, err := d.awaitHost(ctx, p.c, p.name, wait)
	if err != nil {
		return err
	}
	if host.State != model.HostConnected {
		p.say("%s; %s isn't connected after %s: %s", strings.Join(did, "; "), p.name, wait, cmp.Or(host.Why, host.StateWords()))
		return exitCode(1)
	}
	p.say("%s; %s connected", strings.Join(did, "; "), p.name)
	return nil
}

// heldConnected reports whether the daemon holds host name connected.
func heldConnected(ctx context.Context, c *client.Client, name string) (bool, error) {
	held, err := heldHost(ctx, c, name)
	return held.State == model.HostConnected, err
}

// heldHost is host name as the daemon holds it, zero where it doesn't.
func heldHost(ctx context.Context, c *client.Client, name string) (model.Host, error) {
	held, err := c.Hosts(ctx)
	if err != nil {
		return model.Host{}, err
	}
	i := slices.IndexFunc(held.Hosts, func(h model.Host) bool { return h.Name == name })
	if i < 0 {
		return model.Host{}, nil
	}
	return held.Hosts[i], nil
}

// awaitHost waits up to wait for host name to be connected, and returns it
// as it stands then. The wait counts its pauses, so a test's pause that
// returns at once doesn't spin.
func (d deps) awaitHost(ctx context.Context, c *client.Client, name string, wait time.Duration) (model.Host, error) {
	const every = 200 * time.Millisecond
	for waited := time.Duration(0); ; waited += every {
		hosts, err := c.Hosts(ctx)
		if err != nil {
			return model.Host{}, err
		}
		i := slices.IndexFunc(hosts.Hosts, func(h model.Host) bool { return h.Name == name })
		switch {
		case i >= 0 && (hosts.Hosts[i].State == model.HostConnected || waited >= wait):
			return hosts.Hosts[i], nil
		case waited >= wait:
			return model.Host{Name: name, State: model.HostConnecting, Why: "the daemon doesn't hold it"}, nil
		}
		if err := d.pause(ctx, every); err != nil {
			return model.Host{}, err
		}
	}
}

func (p *putting) say(format string, a ...any) {
	fmt.Fprintf(p.out, "%s: %s\n", p.name, fmt.Sprintf(format, a...))
}

// homeWords says what ~/.attn is on a host.
func homeWords(p hostinstall.Probe) string {
	switch {
	case p.Attn == hostinstall.HomeAbsent:
		return "nothing of attn's there yet"
	case p.Attn != hostinstall.HomeAttn:
		return "a ~/.attn that isn't attn's"
	case p.Current != "":
		return "attn there, its build " + filepath.Base(filepath.Dir(p.Current)) + " current"
	}
	return "attn's ~/.attn there, no build current"
}

// keptLine says how the node will be kept, and lingering.
func keptLine(in hostinstall.Installed, probe hostinstall.Probe) string {
	lingering := "lingering is on"
	if in.Linger == hostinstall.LingerOff {
		lingering = "lingering is off"
	}
	switch {
	case in.Kept.By == model.KeptBySystemd:
		return in.Kept.Words() + "; " + lingering
	case !probe.SystemdRun:
		return "kept detached: no systemd there"
	case in.Linger == hostinstall.LingerOff:
		return fmt.Sprintf("kept detached; lingering is off, so systemd can't keep it: sudo loginctl enable-linger %s there turns it on", probe.User)
	}
	return "kept detached; " + lingering + ", but systemd's user manager doesn't answer there yet"
}

// confirm asks question on a terminal, yes answering it for you; without
// a terminal or yes it refuses, saying how command asks.
func (d deps) confirm(question string, yes bool, command string) error {
	if yes {
		return nil
	}
	if !d.isTerminal() {
		return fmt.Errorf("%s asks first: run it in a terminal, or pass --yes", command)
	}
	fmt.Fprint(d.stdout, question+" [y/N] ")
	answer, err := bufio.NewReader(d.stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if a := strings.ToLower(strings.TrimSpace(answer)); a == "y" || a == "yes" {
		return nil
	}
	return errDeclined
}
