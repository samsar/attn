package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/hostinstall"
	"github.com/samsar/attn/internal/provider"
)

const (
	// runningWait bounds the wait for a machine made to run, asking its
	// provider every runningEvery, each failure in a row doubling that
	// to maxRunningEvery; newConnectWait the wait, once it is held, for it
	// to be connected.
	runningWait     = 5 * time.Minute
	runningEvery    = 10 * time.Second
	maxRunningEvery = 80 * time.Second
	newConnectWait  = time.Minute
)

func newHostNewCmd(d deps) *cobra.Command {
	var options []string
	var machine string
	var linger, hooks bool
	cmd := &cobra.Command{
		Use:   "new <name> <provider> [--option key=value]...",
		Short: "Make a machine with a provider, put attn on it, and hold it",
		Long: `Make a machine with a provider (exe: exe.dev), named <name>-<6 hex>, as
provider names are global; tag it as this attn's; wait for it to run; put
attn on it as attn host add does, through the provider's way in; and hold
it as <name>. It costs what the provider bills: it refuses past 3 machines
attn made with the provider (attn host destroy one first, or remove one no
host holds, which attn host list names), and only one attn host new makes a
machine with a provider at a time, the next waiting.
A machine its provider reaches by a command, which runs attn's node there,
is held as it is: attn puts nothing there.

exe's options: standalone=true (a standalone VM, billed by the second while
it runs, not for CPU and memory while paused, if your plan allows them),
image, cpu (1 to 32), memory and disk (8GiB), egress (all or
integrations). attn passes none that could carry a credential or run code
it didn't write.

Cut off (ctrl+c) once it asked for the machine, or failed after, it says so
and the machine is kept: run it again to go on with the same one, waking it
where it sleeps. Until then attn host list and Hosts show it. --machine
names the one to go on with: where it is gone, nothing is made.`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			spec, err := specOf(options)
			if err != nil {
				return err
			}
			return d.newHost(cmd.Context(), putting{name: args[0], provider: args[1], goesOn: machine, linger: linger, hooks: hooks, wait: newConnectWait}, spec)
		},
	}
	cmd.Flags().StringArrayVar(&options, "option", nil, "a provider's option, key=value (exe: standalone=true, image, cpu, memory, disk, egress)")
	cmd.Flags().StringVar(&machine, "machine", "", "go on with this machine, which attn made for <name> before, and make none")
	cmd.Flags().BoolVar(&linger, "linger", false, "turn lingering on there without asking")
	cmd.Flags().BoolVar(&hooks, "hooks", false, "put attn's hooks in Claude's settings there without asking")
	cmd.MarkFlagsMutuallyExclusive("option", "machine") // an option is for a new machine
	return cmd
}

// specOf is --option's key=value pairs, each key once.
func specOf(options []string) (map[string]string, error) {
	spec := map[string]string{}
	for _, o := range options {
		k, v, ok := strings.Cut(o, "=")
		switch {
		case !ok || k == "":
			return nil, fmt.Errorf("--option takes key=value, not %q", k)
		case spec[k] != "":
			return nil, fmt.Errorf("--option %s is given twice", k)
		}
		spec[k] = v
	}
	return spec, nil
}

// newHost makes a machine for p with its provider, waits for it to run,
// and puts attn there. A machine an earlier new made for p's name and was
// cut off from is gone on with instead: so a new that failed, run again,
// makes no second machine. A host config.yaml holds by p's name is gone on
// with only where it may be such a machine and the daemon doesn't hold it
// connected.
func (d deps) newHost(ctx context.Context, p putting, options map[string]string) error {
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
	taken := fmt.Errorf("config.yaml names %s already: attn host new makes a host by a new name", p.name)
	i := slices.IndexFunc(file.Hosts, func(x config.Host) bool { return x.Name == p.name })
	if i >= 0 && (file.Hosts[i].Provider != p.provider || file.Hosts[i].SSH != "") {
		return taken
	}
	if i >= 0 {
		held, err := heldHost(ctx, p.c, p.name)
		switch {
		case err != nil:
			return err
		case held.State == model.HostConnected:
			return fmt.Errorf("config.yaml names %s already, connected: attn host new makes a host by a new name; attn host add %s puts this one right",
				p.name, p.name)
		case slices.Contains(atRest, held.MachineState):
			return fmt.Errorf("config.yaml holds %s, whose machine is %s", p.name, wayOn(held))
		}
	}
	id, err := daemon.AttnID(h)
	if err != nil {
		return err
	}
	calls, closeLog := d.callsOf(h, p.provider, id)
	defer closeLog()
	if calls == nil {
		return fmt.Errorf("%s: no provider %s in this build", p.name, p.provider)
	}
	if err := calls.CheckOptions(options); err != nil {
		return fmt.Errorf("%s: %w", p.name, err)
	}
	m, err := d.machineFor(ctx, p, calls, file.Hosts, options)
	switch {
	case err != nil:
		return err
	case m.ID == "":
		return taken
	}
	p.machine, p.repair = m.ID, i >= 0
	kept := fmt.Sprintf("%s's machine %s is kept, attn's: attn host new %s %s again goes on with it, or %s", p.provider, p.machine, p.name, p.provider,
		model.RemovalWords(p.provider, p.machine))
	p.sayKept = sync.OnceFunc(func() { p.say("cut off; %s", kept) })
	if err = d.putOnMade(ctx, p, calls, m, data); err == nil {
		return nil
	}
	if ctx.Err() != nil {
		p.sayKept() // the command's error isn't printed once it is cut off
		return err
	}
	return fmt.Errorf("%w; %s", err, kept)
}

// machineFor is the machine to put p on: one attn made for p's name that
// an earlier new was cut off from, else a new one, unless config.yaml,
// whose hosts are hosts, names p already: then none, its id "". Where p
// goes on with a machine that is gone, it makes none. It looks and makes
// under the provider's create lock, so of two commands at once the second
// sees what the first made.
func (d deps) machineFor(ctx context.Context, p putting, calls *provider.Calls, hosts []config.Host, options map[string]string) (provider.Machine, error) {
	lock, err := d.lock(ctx, p.name, "attn makes another machine at "+p.provider, func(ctx context.Context) (*hostinstall.HostLock, error) {
		return daemon.CreateLock(ctx, p.h, p.provider)
	})
	if err != nil {
		return provider.Machine{}, err
	}
	defer lock.Release()
	machines, err := calls.List(ctx)
	if err != nil {
		return provider.Machine{}, fmt.Errorf("%s: %s didn't list its machines: %w", p.name, p.provider, err)
	}
	if m, found := cutOff(machines, hosts, p); found {
		p.say("%s's machine %s, which attn made before and didn't put attn on, goes on", p.provider, m.ID)
		return m, nil
	}
	if p.goesOn != "" {
		return provider.Machine{}, p.gone()
	}
	if slices.ContainsFunc(hosts, func(x config.Host) bool { return x.Name == p.name }) {
		return provider.Machine{}, nil
	}
	return create(ctx, p, calls, hosts, machines, options)
}

// gone refuses to go on with a machine its provider doesn't list as attn's,
// or another host holds by now. The mark, made anew, has the daemon list
// the provider within a minute, so Hosts stops offering it.
func (p *putting) gone() error {
	return errors.Join(fmt.Errorf("%s: %s's machine %s is gone, or another host's, so nothing is made: attn host new %s %s makes a new one",
		p.name, p.provider, p.goesOn, p.name, p.provider), daemon.MarkCreate(p.h, p.provider))
}

// putOnMade puts attn on m, p's machine, once it runs: one asleep or
// stopped, as one gone on with may be by now, is started. data is
// config.yaml, checked first to take the host.
func (d deps) putOnMade(ctx context.Context, p putting, calls *provider.Calls, m provider.Machine, data []byte) error {
	if _, err := config.EditHosts(data, p.name, new(p.entry())); err != nil {
		return err
	}
	if m.State == model.MachineAsleep || m.State == model.MachineStopped {
		p.say("%s is %s: starting it", m.ID, m.State)
		if err := calls.Start(ctx, p.name, m.ID); err != nil {
			return fmt.Errorf("%s: %s didn't start %s: %w", p.name, p.provider, m.ID, err)
		}
	}
	if err := d.awaitRunning(ctx, calls, p); err != nil {
		return err
	}
	return d.putOnMachine(ctx, p, calls)
}

// wayOn says the state h's machine is at rest in, and what moves it on.
func wayOn(h model.Host) string {
	switch h.MachineState {
	case model.MachineAsleep:
		return "asleep: attn host start " + h.Name + " wakes it"
	case model.MachineMissing:
		return "missing: attn host forget " + h.Name + " once it's gone"
	case model.MachineError:
		return "in error: attn doctor --host " + h.Name + " says more"
	case model.MachineStopped, model.MachineRunning, model.MachineStarting, model.MachineUnknown:
	}
	return string(h.MachineState) + ": attn host start " + h.Name + " starts it"
}

// cutOff is a machine attn made for p's name, <name>-<6 hex>, that an
// earlier new was cut off from, the one p goes on with where it names one:
// where config.yaml names p, the one it holds as p, as a put that failed
// after writing the host leaves it; else one no host holds.
func cutOff(machines []provider.Machine, hosts []config.Host, p putting) (provider.Machine, bool) {
	holder := "" // none
	if slices.ContainsFunc(hosts, func(x config.Host) bool { return x.Name == p.name }) {
		holder = p.name
	}
	for _, m := range machines {
		if m.Ours && provider.MadeFor(m.ID) == p.name && holderOf(hosts, p.provider, m.ID) == holder && (p.goesOn == "" || m.ID == p.goesOn) {
			return m, true
		}
	}
	return provider.Machine{}, false
}

// holderOf is the host config.yaml holds a provider's machine as, "" for
// none.
func holderOf(hosts []config.Host, providerName, machine string) string {
	i := slices.IndexFunc(hosts, func(x config.Host) bool { return x.Provider == providerName && x.Machine == machine })
	if i < 0 {
		return ""
	}
	return hosts[i].Name
}

// create makes a machine for p with its provider, unless attn made
// provider.MaxCreated with it already. It marks that it does first, so one
// it is cut off from is found again: where it can't, it makes none. Refused
// over a machine no host holds, it marks the provider too, so attn host
// list, which the refusal names, shows that machine.
func create(ctx context.Context, p putting, calls *provider.Calls, hosts []config.Host, machines []provider.Machine, options map[string]string) (provider.Machine, error) {
	made, unheld := 0, false
	for _, m := range machines {
		if m.Ours {
			made++
			unheld = unheld || holderOf(hosts, p.provider, m.ID) == ""
		}
	}
	if made >= provider.MaxCreated {
		full := fmt.Errorf("%s has %d machines attn made: attn host destroy one first", p.provider, made)
		if !unheld {
			return provider.Machine{}, full
		}
		return provider.Machine{}, errors.Join(fmt.Errorf("%w, or remove one no host holds, which attn host list names within a minute", full),
			daemon.MarkCreate(p.h, p.provider))
	}
	name, err := provider.NameFor(p.name)
	if err != nil {
		return provider.Machine{}, err
	}
	if err := daemon.MarkCreate(p.h, p.provider); err != nil {
		return provider.Machine{}, fmt.Errorf("%s: nothing is made, as attn couldn't note it would be, to find it again: %w", p.name, err)
	}
	log, closeLog := hostLog(p.h)
	defer closeLog()
	p.say("asking %s for a machine, %s", p.provider, name)
	start := time.Now()
	m, err := calls.Create(ctx, provider.Spec{Name: name, Options: options})
	if err != nil {
		log.Warn("host new failed", "host", p.name, "provider", p.provider, "error_type", string(provider.TypeOf(err)))
		if ctx.Err() != nil {
			p.say("cut off while %s made %s: if it was made, it is attn's, and attn host new %s %s again goes on with it", p.provider, name, p.name, p.provider)
		}
		return provider.Machine{}, fmt.Errorf("%s: %s didn't make %s: %w", p.name, p.provider, name, err)
	}
	log.Info("host new: machine made", "host", p.name, "provider", p.provider, "machine", m.ID, "took", time.Since(start).Round(time.Millisecond).String())
	if !m.Ours {
		return provider.Machine{}, fmt.Errorf("%s: %s made %s, but doesn't list it as attn's, so attn host new wouldn't know it again: it stops here, and %s",
			p.name, p.provider, m.ID, model.RemovalWords(p.provider, m.ID))
	}
	p.say("%s made %s, attn's", p.provider, strings.Join(nonEmpty([]string{cmp.Or(m.Location, m.ID), m.Kind}), " · "))
	return m, nil
}

// awaitRunning waits up to runningWait for p's machine to run, asking its
// provider every runningEvery. A list that fails in a way that passes (a
// rate limit, a failure worth asking again, no slot) is asked again after
// a wait that doubles with each in a row, or the provider's retry-after
// where longer; any other failure ends the wait.
func (d deps) awaitRunning(ctx context.Context, calls *provider.Calls, p putting) error {
	every := runningEvery
	for waited := time.Duration(0); ; waited += every {
		m, err := machineOf(ctx, calls, p.entry())
		_, unlisted := errors.AsType[*notRunningError](err)
		switch {
		case err == nil && m.State == model.MachineRunning:
			return nil
		case err == nil || unlisted:
			every = runningEvery
		case passes(err):
			every = min(2*every, maxRunningEvery)
			if e, ok := errors.AsType[*provider.Error](err); ok {
				every = max(every, e.RetryAfter)
			}
		default:
			return err
		}
		if waited+every > runningWait {
			if err != nil && !unlisted {
				return err
			}
			return fmt.Errorf("%s: %s's machine %s isn't running after %s", p.name, p.provider, p.machine, runningWait)
		}
		if waited == 0 {
			p.say("waiting for %s to run", p.machine)
		}
		if err := d.pause(ctx, every); err != nil {
			return err
		}
	}
}

// passes reports whether err, a provider call's failure, may pass by
// itself: a rate limit, a failure worth asking again, a machine busy, or
// no slot within its time.
func passes(err error) bool {
	return errors.Is(err, provider.ErrNoSlot) || slices.Contains([]provider.ErrorType{provider.Limit, provider.Transient, provider.Busy}, provider.TypeOf(err))
}
