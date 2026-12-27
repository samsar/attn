package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/provider"
)

const (
	// lifeWait bounds the wait, once a machine's provider took a start,
	// pause or stop, for the host to stand as asked; lookEvery is how
	// often the daemon is asked to list its provider meanwhile.
	lifeWait  = 2 * time.Minute
	lookEvery = 10 * time.Second
)

// lifeVerbs are the commands that change a provider host's machine's
// state: each its verb, its words, and what it waits for.
var lifeVerbs = []struct {
	verb  provider.Verb
	short string
	long  string
}{
	{provider.VerbStart, "Start or wake a provider host's machine", `Start a provider host's machine, or wake it where it sleeps (exe: resume
it), then wait two minutes at most for its node to be connected. The
daemon never wakes a machine by itself.`},
	{provider.VerbPause, "Pause a provider host's machine, keeping what its provider keeps", `Pause a provider host's machine: exe keeps its memory, so its agents
freeze mid-turn and go on at attn host start. It says how many it
freezes, and asks nothing, since a start undoes it; then waits two
minutes at most for the machine to be asleep.`},
	{provider.VerbStop, "Stop a provider host's machine", `Stop a provider host's machine, where its provider can, then wait two
minutes at most for it to be stopped. exe can't stop a machine: attn
host pause keeps its memory.`},
}

func newHostLifeCmds(d deps) []*cobra.Command {
	cmds := make([]*cobra.Command, 0, len(lifeVerbs)+2)
	for _, v := range lifeVerbs {
		cmds = append(cmds, &cobra.Command{
			Use:   string(v.verb) + " <name>",
			Short: v.short,
			Long:  v.long,
			Args:  cobra.ExactArgs(1),
			RunE:  func(cmd *cobra.Command, args []string) error { return d.lifecycle(cmd.Context(), args[0], v.verb) },
		})
	}
	return append(cmds, newHostDestroyCmd(d), newHostForgetCmd(d))
}

// providerHost is host name of h's config.yaml, a provider's, with its
// provider's calls, made for this attn's id so it tells the machines this
// attn made: an ssh: or exec: host is refused, as is one of a provider
// this build lacks.
func (d deps) providerHost(h home.Home, name string) (config.Host, *provider.Calls, func(), error) {
	_, file, err := configIn(h)
	if err != nil {
		return config.Host{}, nil, nil, err
	}
	i := slices.IndexFunc(file.Hosts, func(x config.Host) bool { return x.Name == name })
	switch {
	case i < 0:
		return config.Host{}, nil, nil, &noHostError{name: name}
	case file.Hosts[i].Provider == "":
		return config.Host{}, nil, nil, fmt.Errorf("%s is reached as config.yaml's ssh: or exec: says, not a provider's machine: attn host start, pause, stop, "+
			"destroy and forget take a provider's", name)
	}
	host := file.Hosts[i]
	id, err := daemon.AttnID(h)
	if err != nil {
		return config.Host{}, nil, nil, err
	}
	calls, closeLog := d.callsOf(h, host.Provider, id)
	if calls == nil {
		closeLog()
		return config.Host{}, nil, nil, &lackingError{host: host}
	}
	return host, calls, closeLog, nil
}

// lifecycle starts, pauses or stops host name's machine under the host's
// lock, then has the daemon list its provider and waits for the host to
// stand as asked, saying where it stands. A verb its provider lacks is
// refused in its words.
func (d deps) lifecycle(ctx context.Context, name string, verb provider.Verb) error {
	h, err := home.Resolve()
	if err != nil {
		return err
	}
	host, calls, closeLog, err := d.providerHost(h, name)
	if err != nil {
		return err
	}
	defer closeLog()
	info, err := calls.Info(ctx)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if !slices.Contains(info.Capabilities, verb) {
		return fmt.Errorf("%s can't %s a machine%s", host.Provider, verb, instead(verb, info))
	}
	_, c, err := d.connect(ctx)
	if err != nil {
		return err
	}
	var paused string
	if verb == provider.VerbPause {
		list, err := c.Agents(ctx)
		paused = pausedWords(name, list.Agents, err == nil)
	}
	lock, err := d.lockHost(ctx, h, name)
	if err != nil {
		return err
	}
	start := time.Now()
	err = map[provider.Verb]func(context.Context, string, string) error{
		provider.VerbStart: calls.Start, provider.VerbPause: calls.Pause, provider.VerbStop: calls.Stop,
	}[verb](ctx, name, host.Machine)
	lock.Release()
	log, closeHostLog := hostLog(h)
	defer closeHostLog()
	if err != nil {
		log.Warn("host "+string(verb)+" failed", "host", name, "provider", host.Provider, "error_type", string(provider.TypeOf(err)))
		return fmt.Errorf("%s: %s didn't %s its machine %s: %w", name, host.Provider, verb, host.Machine, err)
	}
	log.Info("host "+string(verb), "host", name, "provider", host.Provider, "took", time.Since(start).Round(time.Millisecond).String())
	fmt.Fprintf(d.stdout, "%s: %s\n", name, cmp.Or(paused, tookWords[verb]))
	st, err := d.awaitMachine(ctx, c, name, verb)
	if err != nil {
		return err
	}
	fmt.Fprintf(d.stdout, "%s: %s\n", name, standing(st))
	if !stands(st, verb) {
		return exitCode(1)
	}
	return nil
}

// tookWords is said once a provider took a verb, before the wait for the
// host to stand as asked: the board, which runs these commands, tells by it
// that quitting cuts off no more than the wait. A pause says its own
// (pausedWords).
var tookWords = map[provider.Verb]string{
	provider.VerbStart: "starting; attn connects once it runs",
	provider.VerbStop:  "stopping",
}

// instead is what a provider's verbs offer for verb, which it lacks.
func instead(verb provider.Verb, info provider.Info) string {
	switch {
	case verb == provider.VerbStop && slices.Contains(info.Capabilities, provider.VerbPause) && info.Facts.PauseKeeps != "":
		return ": attn host pause keeps its " + info.Facts.PauseKeeps
	case verb == provider.VerbPause && slices.Contains(info.Capabilities, provider.VerbStop):
		return ": attn host stop stops it"
	}
	return ""
}

// pausedWords says host paused and what goes on with it, and how many of
// agents, as they were before it, the pause froze mid-turn there; known is
// whether they could be read.
func pausedWords(host string, agents []model.Agent, known bool) string {
	n := 0
	for _, a := range agents {
		if a.Host == host && a.State == model.StateRunning {
			n++
		}
	}
	frozen := "its agents"
	switch {
	case known && n == 0:
		return "paused; attn host start " + host + " goes on with it"
	case known:
		frozen = plural(n, "agent", "agents")
	}
	return fmt.Sprintf("paused, freezing %s mid-turn; attn host start %s goes on with them", frozen, host)
}

// awaitMachine waits up to lifeWait for host name to stand as verb asks,
// asking the daemon to list its provider every lookEvery, and returns it
// as it stands then.
func (d deps) awaitMachine(ctx context.Context, c *client.Client, name string, verb provider.Verb) (model.Host, error) {
	for waited := time.Duration(0); ; waited += time.Second {
		if waited%lookEvery == 0 {
			if err := c.LookHost(ctx, name); err != nil {
				return model.Host{}, err
			}
		}
		held, err := c.Hosts(ctx)
		if err != nil {
			return model.Host{}, err
		}
		i := slices.IndexFunc(held.Hosts, func(x model.Host) bool { return x.Name == name })
		if i < 0 {
			return model.Host{}, fmt.Errorf("the daemon doesn't hold %s: attn daemon restart reads config.yaml again", name)
		}
		if stands(held.Hosts[i], verb) || waited >= lifeWait {
			return held.Hosts[i], nil
		}
		if err := d.pause(ctx, time.Second); err != nil {
			return model.Host{}, err
		}
	}
}

// stands reports whether h stands as verb asked: running and connected
// once started, asleep (or stopped, where a pause keeps no memory) once
// paused, stopped once stopped.
func stands(h model.Host, verb provider.Verb) bool {
	if verb == provider.VerbStart {
		return h.MachineState == model.MachineRunning && h.State == model.HostConnected
	}
	return h.MachineState == model.MachineStopped || (verb == provider.VerbPause && h.MachineState == model.MachineAsleep)
}

// standing says where h stands: its machine's state while it isn't
// running, else its connection.
func standing(h model.Host) string {
	if h.MachineShown() {
		return h.MachineSinceWords() + ", as " + h.Provider + " says"
	}
	words := "running; " + h.StateWords()
	if h.State != model.HostConnected && h.Why != "" {
		words += ": " + h.Why
	}
	return words
}

func newHostDestroyCmd(d deps) *cobra.Command {
	var how destroying
	cmd := &cobra.Command{
		Use:   "destroy <name>",
		Short: "Destroy a provider host's machine, and take the host out of config.yaml",
		Long: `Destroy a provider host's machine with its provider (exe: rm it), take
the host out of config.yaml and close its connection. Everything on the
machine goes, transcripts included, and its agents end. It asks first
(--yes answers yes). It refuses while agents attn started run there
(--end ends them first) and for a machine attn didn't make, such as one
you moved onto a provider (--force destroys it all the same). With
--machine it destroys that machine or none. One cut off goes on from
where it stopped when run again.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return d.destroyHost(cmd.Context(), args[0], how)
		},
	}
	cmd.Flags().StringVar(&how.machine, "machine", "", "the machine to destroy, refused where it isn't the host's")
	cmd.Flags().BoolVar(&how.yes, "yes", false, "destroy it without asking")
	cmd.Flags().BoolVar(&how.end, "end", false, "end the agents attn started there first; their transcripts go with the machine")
	cmd.Flags().BoolVar(&how.force, "force", false, "destroy a machine attn didn't make")
	return cmd
}

// destroying is how a host is destroyed: its machine where one was asked
// about ("" for whichever it is), and the questions answered already.
type destroying struct {
	machine         string
	yes, end, force bool
}

// allows refuses host name's machine, at provider from, where it isn't the
// one asked about.
func (w destroying) allows(name, from, machine string) error {
	if w.machine == "" || w.machine == machine {
		return nil
	}
	return fmt.Errorf("%s is %s's machine %s, not %s: nothing is destroyed", name, from, machine, w.machine)
}

// destroyHost destroys host name's machine, after the checks that touch
// nothing, then takes the host off this Mac. One cut off goes on from where
// it stopped, its machine gone already or config.yaml naming it no more
// (finishDestroy).
func (d deps) destroyHost(ctx context.Context, name string, how destroying) error {
	h, err := home.Resolve()
	if err != nil {
		return err
	}
	host, calls, closeLog, err := d.providerHost(h, name)
	if _, out := errors.AsType[*noHostError](err); out {
		return d.finishDestroy(ctx, h, name, how)
	}
	if err != nil {
		return err
	}
	defer closeLog()
	if err := how.allows(name, host.Provider, host.Machine); err != nil {
		return err
	}
	m, err := machineOf(ctx, calls, host)
	_, gone := errors.AsType[*notRunningError](err)
	switch {
	case err != nil && !gone:
		return err
	case !gone && !m.Ours && !how.force:
		return fmt.Errorf("%s's machine %s isn't one attn made: attn host destroy destroys only those (--force destroys it all the same)", host.Provider, host.Machine)
	}
	_, c, err := d.connect(ctx)
	if err != nil {
		return err
	}
	live, err := hostedOn(ctx, c, name)
	if err != nil {
		return err
	}
	if len(live) > 0 && !how.end {
		return fmt.Errorf("%s runs %s attn started: attn host destroy %s --end ends them first, and their transcripts go with the machine",
			name, plural(len(live), "agent", "agents"), name)
	}
	question := fmt.Sprintf("attn host destroy %s destroys %s's machine %s, and everything on it. Destroy it?", name, host.Provider, host.Machine)
	if len(live) > 0 {
		question = fmt.Sprintf("attn host destroy %s ends %s there, then destroys %s's machine %s and everything on it, their transcripts too. Destroy it?",
			name, plural(len(live), "agent", "agents"), host.Provider, host.Machine)
	}
	if err := d.confirm(question, how.yes, "attn host destroy"); err != nil {
		return err
	}
	lock, err := d.lockHost(ctx, h, name)
	if err != nil {
		return err
	}
	defer lock.Release()
	// Another command may have moved the host to another machine meanwhile,
	// which nobody was asked about; none can while the lock is held.
	_, file, err := configIn(h)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(file.Hosts, func(x config.Host) bool {
		return x.Name == name && x.Provider == host.Provider && x.Machine == host.Machine
	}) {
		return fmt.Errorf("%s is no longer %s's machine %s in config.yaml: nothing is destroyed", name, host.Provider, host.Machine)
	}
	for _, a := range live {
		if _, err := c.Act(ctx, a.ID, model.ActionDrop, model.ActionRequest{Process: model.ProcessEnd}, "destroy:"+name+":"+a.ID); err != nil {
			return fmt.Errorf("%s: ending %s: %w", name, a.ID, err)
		}
	}
	log, closeHostLog := hostLog(h)
	defer closeHostLog()
	start := time.Now()
	if err := calls.Destroy(ctx, name, host.Machine); err != nil {
		log.Warn("host destroy failed", "host", name, "provider", host.Provider, "error_type", string(provider.TypeOf(err)))
		return fmt.Errorf("%s: %s didn't destroy its machine %s: %w", name, host.Provider, host.Machine, err)
	}
	log.Info("host destroyed", "host", name, "provider", host.Provider, "listed", !gone, "took", time.Since(start).Round(time.Millisecond).String())
	did := "; " + host.Provider + "'s machine " + host.Machine + " destroyed"
	if gone {
		did = "; " + unlistedWords(host)
	}
	return d.unhold(ctx, h, name, nil, lock, did)
}

// unlistedWords says what a list without host's machine can mean: the
// provider lists only those of the account it was asked through.
func unlistedWords(host config.Host) string {
	return host.Provider + " lists no " + host.Machine + ", gone already or another account's"
}

// finishDestroy finishes a destroy cut off once config.yaml named host name
// no more and before the daemon, which still holds it, restarted. Its
// machine is gone then: one its provider still lists was never destroyed,
// as where the host was taken out of config.yaml by hand.
func (d deps) finishDestroy(ctx context.Context, h home.Home, name string, how destroying) error {
	held, err := d.heldHost(ctx, name)
	if err != nil {
		return err
	}
	if held.Provider == "" {
		return fmt.Errorf("config.yaml names no host %s, and the one the daemon holds isn't a provider's machine: attn host remove %s takes it off", name, name)
	}
	if err := how.allows(name, held.Provider, held.Machine); err != nil {
		return err
	}
	id, err := daemon.AttnID(h)
	if err != nil {
		return err
	}
	host := config.Host{Name: name, Provider: held.Provider, Machine: held.Machine}
	calls, closeLog := d.callsOf(h, host.Provider, id)
	defer closeLog()
	if calls == nil {
		return &lackingError{host: host}
	}
	_, err = machineOf(ctx, calls, host)
	_, gone := errors.AsType[*notRunningError](err)
	switch {
	case err != nil && !gone:
		return err
	case !gone:
		return fmt.Errorf("config.yaml names no host %s, so %s's machine %s isn't destroyed: attn daemon restart takes %s off attn, and %s",
			name, host.Provider, host.Machine, name, model.RemovalWords(host.Provider, host.Machine))
	}
	log, closeHostLog := hostLog(h)
	defer closeHostLog()
	log.Info("host destroy finished", "host", name, "provider", host.Provider)
	return d.dropHeld(ctx, h, name, "; "+unlistedWords(host))
}

// hostedOn is the agents attn started that run on host.
func hostedOn(ctx context.Context, c *client.Client, host string) ([]model.Agent, error) {
	list, err := c.Agents(ctx)
	if err != nil {
		return nil, err
	}
	return liveOn(list, host), nil
}

// liveOn is list's agents attn started on host whose process runs.
func liveOn(list model.AgentList, host string) []model.Agent {
	var live []model.Agent
	for _, a := range list.Agents {
		if a.Host == host && a.RunID != "" && a.Activity != model.ActivityEnded {
			live = append(live, a)
		}
	}
	return live
}

func newHostForgetCmd(d deps) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "forget <name>",
		Short: "Confirm a provider host's missing machine gone, and forget the host",
		Long: `Confirm a provider host's machine gone, once attn host list shows it
missing (its provider has listed it no more for ten minutes and more):
its agents end, dropped, their notes saying the machine is gone, and the
host leaves config.yaml and the daemon releases it. attn ends no process
there, as it can't reach the machine. It asks first (--yes answers yes).`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return d.forgetHost(cmd.Context(), args[0], yes) },
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "forget it without asking")
	return cmd
}

// forgetHost ends host name's agents as gone, once the daemon shows its
// machine missing, and takes the host off this Mac.
func (d deps) forgetHost(ctx context.Context, name string, yes bool) error {
	h, err := home.Resolve()
	if err != nil {
		return err
	}
	host, _, closeLog, err := d.providerHost(h, name)
	if err != nil {
		return err
	}
	closeLog()
	_, c, err := d.connect(ctx)
	if err != nil {
		return err
	}
	held, err := c.Hosts(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(held.Hosts, func(x model.Host) bool { return x.Name == name })
	if i < 0 || held.Hosts[i].MachineState != model.MachineMissing {
		state := "not held"
		if i >= 0 {
			state = cmp.Or(string(held.Hosts[i].MachineState), "unknown")
		}
		return fmt.Errorf("%s's machine is %s, not missing: attn host forget takes a host whose provider lists its machine no more", name, state)
	}
	if err := d.confirm(fmt.Sprintf("%s lists %s's machine %s no more. attn host forget %s ends its agents there as gone and takes it out of config.yaml. Forget it?",
		host.Provider, name, host.Machine, name), yes, "attn host forget"); err != nil {
		return err
	}
	forgotten, err := c.ForgetHost(ctx, name)
	if err != nil {
		return err
	}
	return d.unhold(ctx, h, name, nil, nil, fmt.Sprintf("; ended %s as gone", plural(forgotten.Ended, "agent", "agents")))
}
