package cmd

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/sshconn"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/provider"
	"github.com/samsar/attn/internal/safefile"
	"github.com/samsar/attn/internal/textutil"
)

const (
	// moveWait bounds the wait, once the daemon restarted, for a host moved
	// onto a provider or back to be connected with the same node.
	moveWait = 90 * time.Second
	// resolveWait bounds ssh -G, which connects nowhere.
	resolveWait = 5 * time.Second
)

// onMachine is attn host add <name> <provider> <machine>: over an ssh: host
// config.yaml names, the move onto the provider's machine; over a provider
// host already on it, nothing to change; for a new name, attn put on the
// machine through its provider's way in.
func (d deps) onMachine(ctx context.Context, p putting, force bool) error {
	h, err := home.Resolve()
	if err != nil {
		return err
	}
	p.h, p.out = h, d.stdout
	if !config.ValidHostName(p.name) {
		return fmt.Errorf("%q isn't a host's name: lower-case letters, digits and -, at most 32, and not local", p.name)
	}
	// The home is made, and its daemon running, before attn's id is written
	// into it.
	if _, p.c, err = d.connect(ctx); err != nil {
		return err
	}
	data, file, err := configIn(h)
	if err != nil {
		return err
	}
	id, err := daemon.AttnID(h)
	if err != nil {
		return err
	}
	calls, closeLog := d.callsOf(h, p.provider, id)
	defer closeLog()
	if calls == nil {
		return fmt.Errorf("attn host add takes ssh hosts and providers' machines, and this build has no provider %s: attn host add %s ssh <destination>, "+
			"or attn host add %s exe <machine>; an exec host is written in config.yaml by hand", p.provider, p.name, p.name)
	}
	i := slices.IndexFunc(file.Hosts, func(x config.Host) bool { return x.Name == p.name })
	if i < 0 {
		if _, err := config.EditHosts(data, p.name, new(p.entry())); err != nil {
			return err
		}
		return d.putOnMachine(ctx, p, calls)
	}
	switch from := file.Hosts[i]; {
	case from.Provider == p.provider && from.Machine == p.machine:
		p.say("%s's machine %s in config.yaml already; nothing to change", p.provider, p.machine)
		return nil
	case from.Provider != "":
		return fmt.Errorf("%s is %s's machine %s in config.yaml: attn host remove %s first", p.name, from.Provider, from.Machine, p.name)
	case from.SSH == "":
		return fmt.Errorf("%s is an exec host in config.yaml, which attn doesn't move onto a provider", p.name)
	default:
		return d.move(ctx, p, data, from, calls, force)
	}
}

// putOnMachine puts attn on p's machine, which must run, through its
// provider's way in, as attn host add puts it on an ssh host, and holds it
// as the provider's; one its provider reaches by a command it holds alone.
// ssh takes the host key of a machine attn made on first sight: its
// provider's own login vouched for it as attn made it.
func (d deps) putOnMachine(ctx context.Context, p putting, calls *provider.Calls) error {
	to := p.entry()
	m, err := machineOf(ctx, calls, to)
	switch {
	case err != nil:
		return err
	case m.State != model.MachineRunning:
		return fmt.Errorf("%s: %s's machine %s is %s: attn puts itself on a machine that runs", p.name, p.provider, p.machine, m.State)
	}
	reach, err := calls.Reach(ctx, p.name, p.machine)
	if err != nil {
		return fmt.Errorf("%s: %w", p.name, err)
	}
	if reach.SSH == nil {
		return d.holdByCommand(ctx, p)
	}
	if p.dest, err = reach.SSH.Plain(); err != nil {
		return fmt.Errorf("%s: %w", p.name, err)
	}
	p.shown, p.newKey = p.provider+"'s "+p.machine, m.Ours
	return d.putThere(ctx, p)
}

// holdByCommand holds p's machine, which its provider reaches by running a
// command, as an exec: host is held: the command runs attn's node there,
// so attn puts nothing there.
func (d deps) holdByCommand(ctx context.Context, p putting) error {
	p.say("%s reaches %s by a command, which runs attn's node there: attn puts nothing there", p.provider, p.machine)
	if p.hooks {
		p.say("attn puts no hooks on a machine it reaches by a command: attn install hooks there")
	}
	lock, err := d.lockHost(ctx, p.h, p.name)
	if err != nil {
		return err
	}
	defer lock.Release()
	log, closeLog := hostLog(p.h)
	defer closeLog()
	start := time.Now()
	if err := d.hold(ctx, &p); err != nil {
		log.Warn("host add failed", "host", p.name, "why", textutil.Clean(err.Error(), 200))
		return err
	}
	log.Info("host added", "host", p.name, "provider", p.provider, "machine", p.machine, "took", time.Since(start).Round(time.Millisecond).String())
	return nil
}

// move moves from, an ssh: host, onto p's machine, keeping its ssh: and
// its node, after checks that touch nothing: config.yaml takes the edit,
// the machine runs, ssh: reaches it (unless force), and the host is
// connected, so its node can be checked the same after. config.yaml is
// kept first as it was, once; once the daemon restarted, a host that isn't
// connected with the same node within moveWait has the edit undone.
func (d deps) move(ctx context.Context, p putting, data []byte, from config.Host, calls *provider.Calls, force bool) error {
	to := config.Host{Name: p.name, Provider: p.provider, Machine: p.machine, SSH: from.SSH}
	if _, err := config.EditHosts(data, p.name, &to); err != nil {
		return err
	}
	m, err := machineOf(ctx, calls, to)
	switch {
	case err != nil:
		return err
	case m.State != model.MachineRunning:
		return fmt.Errorf("%s: %s's machine %s is %s: attn moves a host onto a machine that runs", p.name, p.provider, p.machine, m.State)
	}
	if !force {
		if err := d.sameMachine(ctx, calls, to); err != nil {
			return err
		}
	}
	node, err := d.nodeOf(ctx, p.c, p.name)
	if err != nil {
		return err
	}
	if node == "" {
		return fmt.Errorf("%s isn't connected after %s: attn moves a host it can check is the same node after", p.name, moveWait)
	}
	start := time.Now()
	if _, err := d.switchHost(ctx, p.h, p.c, from, to, node, true); err != nil {
		return err
	}
	log, closeLog := hostLog(p.h)
	defer closeLog()
	log.Info("host moved onto a provider", "host", p.name, "provider", p.provider, "took", time.Since(start).Round(time.Millisecond).String())
	p.say("moved onto %s (%s); node %s as before; %s; to put it back: attn host add %s ssh %s", p.provider, m.Location, node,
		agentsOn(ctx, p.c, p.name), p.name, from.SSH)
	return nil
}

// wayBack is attn host add <name> ssh <destination> over a provider host
// whose kept ssh: is destination: the host is put back as an ssh: host,
// its node as before where it was connected to say; where it wasn't, it
// stays put back, connected or not. back is false for any other add.
func (d deps) wayBack(ctx context.Context, p putting) (back bool, err error) {
	if p.dest == "" {
		return false, nil
	}
	_, file, err := configIn(p.h)
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(file.Hosts, func(x config.Host) bool { return x.Name == p.name })
	if i < 0 || file.Hosts[i].Provider == "" {
		return false, nil
	}
	from := file.Hosts[i]
	calls, closeLog := d.callsOf(p.h, from.Provider, "")
	closeLog()
	if calls == nil {
		return false, nil
	}
	if from.SSH != p.dest {
		return true, fmt.Errorf("%s is %s's machine %s in config.yaml, its ssh: another: attn host remove %s first", p.name, from.Provider, from.Machine, p.name)
	}
	_, c, err := d.connect(ctx)
	if err != nil {
		return true, err
	}
	node, err := d.nodeBefore(ctx, c, p.name)
	if err != nil {
		return true, err
	}
	start := time.Now()
	host, err := d.switchHost(ctx, p.h, c, from, config.Host{Name: p.name, SSH: p.dest}, node, false)
	if err != nil {
		return true, err
	}
	log, closeLog := hostLog(p.h)
	defer closeLog()
	log.Info("host put back as an ssh: host", "host", p.name, "provider", from.Provider, "took", time.Since(start).Round(time.Millisecond).String())
	switch {
	case node != "":
		p.say("back to ssh: %s; node %s as before", p.dest, node)
	case host.State == model.HostConnected:
		p.say("back to ssh: %s; connected", p.dest)
	default:
		p.say("back to ssh: %s; %s isn't connected after %s: %s", p.dest, p.name, moveWait, cmp.Or(host.Why, host.StateWords()))
		return true, exitCode(1)
	}
	return true, nil
}

// switchHost writes to in place of from in config.yaml, keeping the file
// as it was first where keep says, restarts the daemon, and waits for the
// host connected, returning it as it stands then. With a node to check,
// a host not connected with that node has config.yaml put back as it was,
// unless it changed meanwhile, and the daemon restarted again, saying
// why; with none (""), the edit stays.
func (d deps) switchHost(ctx context.Context, h home.Home, c *client.Client, from, to config.Host, node string, keep bool) (model.Host, error) {
	var was, edited []byte
	var backup func(safefile.File) error
	if keep {
		backup = func(f safefile.File) error {
			_, err := config.KeepBeforeProvider(h.Config(), f.Data)
			return err
		}
	}
	if _, err := safefile.Edit(h.Config(), 0o600, func(f safefile.File) ([]byte, error) {
		out, err := config.EditHosts(f.Data, to.Name, &to)
		was, edited = f.Data, out
		return out, err
	}, backup); err != nil {
		return model.Host{}, fmt.Errorf("%s: editing config.yaml: %w", to.Name, err)
	}
	if _, err := d.restartDaemon(ctx, h); err != nil {
		return model.Host{}, fmt.Errorf("%s: restarting the daemon: %w", to.Name, err)
	}
	host, err := d.awaitHost(ctx, c, to.Name, moveWait)
	switch {
	case err != nil:
		return model.Host{}, err
	case node == "", host.State == model.HostConnected && host.Node != nil && host.Node.ID == node:
		return host, nil
	}
	why := fmt.Sprintf("%s isn't connected with node %s after %s: %s", to.Name, node, moveWait, cmp.Or(host.Why, host.StateWords()))
	if host.State == model.HostConnected {
		why = fmt.Sprintf("%s's node isn't %s", to.Name, node)
	}
	if _, err := safefile.Edit(h.Config(), 0o600, func(f safefile.File) ([]byte, error) {
		if !bytes.Equal(f.Data, edited) {
			return nil, errors.New("config.yaml changed since attn edited it, so attn leaves it")
		}
		return was, nil
	}, nil); err != nil {
		return model.Host{}, fmt.Errorf("%s; putting %s back as it was: %w", why, from.Name, err)
	}
	if _, err := d.restartDaemon(ctx, h); err != nil {
		return model.Host{}, fmt.Errorf("%s; put back as it was, but restarting the daemon: %w", why, err)
	}
	return model.Host{}, fmt.Errorf("%s; config.yaml is as it was, and the daemon restarted", why)
}

// nodeBefore is host name's node id, to check the same after the way
// back: "" at once where the daemon holds it for what a wait won't
// change, its machine at rest or its provider failing; else as nodeOf
// has it, a daemon just restarted not having heard of its machine yet.
func (d deps) nodeBefore(ctx context.Context, c *client.Client, name string) (string, error) {
	held, err := c.Hosts(ctx)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(held.Hosts, func(x model.Host) bool { return x.Name == name })
	if i >= 0 && (slices.Contains(atRest, held.Hosts[i].MachineState) || held.Hosts[i].ProviderFailing != "") {
		return "", nil
	}
	return d.nodeOf(ctx, c, name)
}

// atRest are the states a machine stays in until someone acts.
var atRest = []model.MachineState{model.MachineAsleep, model.MachineStopped, model.MachineMissing, model.MachineError}

// nodeOf is host name's node id once the daemon holds it connected,
// waiting up to moveWait (a daemon just restarted reaches it anew); ""
// where it isn't connected by then.
func (d deps) nodeOf(ctx context.Context, c *client.Client, name string) (string, error) {
	host, err := d.awaitHost(ctx, c, name, moveWait)
	if err != nil || host.State != model.HostConnected || host.Node == nil {
		return "", err
	}
	return host.Node.ID, nil
}

// agentsOn says how many agents the board has on host: 3 agents.
func agentsOn(ctx context.Context, c *client.Client, host string) string {
	list, err := c.Agents(ctx)
	if err != nil {
		return "its agents as before"
	}
	n := 0
	for _, a := range list.Agents {
		if a.Host == host {
			n++
		}
	}
	return plural(n, "agent", "agents")
}

// sameMachine refuses to tie to's kept ssh: to its provider's machine
// unless ssh -G resolves it to the host of the machine's destination, or
// of one of its aliases, and to its user where that names one: so a slip
// of a machine's name can't tie a host to another machine's state.
func (d deps) sameMachine(ctx context.Context, calls *provider.Calls, to config.Host) error {
	reach, err := calls.Reach(ctx, to.Name, to.Machine)
	if err != nil {
		return fmt.Errorf("%s: %w", to.Name, err)
	}
	if reach.SSH == nil {
		return fmt.Errorf("%s: %s reaches its machine %s by a command, not ssh: attn can't check its ssh: reaches it (--force moves it all the same)",
			to.Name, to.Provider, to.Machine)
	}
	dest, err := reach.SSH.Plain()
	if err != nil {
		return fmt.Errorf("%s: %w", to.Name, err)
	}
	keptUser, keptHost, err := d.resolve(ctx, to.SSH)
	if err != nil {
		return fmt.Errorf("%s: resolving its ssh:: %w", to.Name, err)
	}
	for _, name := range append([]string{dest}, calls.Aliases(to.Machine)...) {
		user, host, err := d.resolve(ctx, name)
		if err != nil {
			return fmt.Errorf("%s: resolving %s's machine %s: %w", to.Name, to.Provider, to.Machine, err)
		}
		if keptHost == host && (!strings.Contains(name, "@") || keptUser == user) {
			return nil
		}
	}
	return fmt.Errorf("%s: its ssh: doesn't reach %s's machine %s as ssh resolves them: check the machine's name (--force moves it all the same)",
		to.Name, to.Provider, to.Machine)
}

// resolveSSH is where ssh takes dest, as ssh -G says, connecting nowhere:
// the user and the host's name, as ATTN_SSH_CONFIG's file, else yours,
// has them.
func resolveSSH(ctx context.Context, dest string) (user, hostname string, err error) {
	args := []string{"-G"}
	if file := os.Getenv(sshconn.ConfigEnv); file != "" {
		args = append(args, "-F", file)
	}
	out, err := procutil.Run(ctx, procutil.Cmd{Path: sshconn.Path, Args: append(args, "--", dest), Env: daemon.HostEnv(os.Environ()),
		Timeout: resolveWait, MaxStdout: 1 << 20, MaxStderr: 4 << 10})
	if err != nil {
		return "", "", fmt.Errorf("ssh -G: %s", procutil.ExitCause(err))
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		if v, ok := strings.CutPrefix(line, "user "); ok {
			user = v
		}
		if v, ok := strings.CutPrefix(line, "hostname "); ok {
			hostname = v
		}
	}
	if hostname == "" {
		return "", "", errors.New("ssh -G names no hostname")
	}
	return user, hostname, nil
}
