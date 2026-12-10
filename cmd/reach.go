package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/provider"
	"github.com/samsar/attn/internal/provider/builtins"
	"github.com/samsar/attn/internal/safefile"
)

// errExecHost means a host config.yaml names is an exec host, reached by
// its command alone.
var errExecHost = errors.New("an exec host, which attn reaches by its command alone")

// noHostError is config.yaml naming no host by a name.
type noHostError struct{ name string }

func (e *noHostError) Error() string {
	return "config.yaml names no host " + e.name + ": attn host list lists them"
}

// lackingError is a host of a provider this build lacks, which attn can't
// reach.
type lackingError struct{ host config.Host }

func (e *lackingError) Error() string { return e.host.Name + ": " + e.why() }

// why is e's words without the host's name, for a caller that names it.
func (e *lackingError) why() string { return "no provider " + e.host.Provider + " in this build" }

// notRunningError is a provider host whose machine isn't running, or
// whose way in attn doesn't have now, and why. The CLI never reaches it,
// so no ssh of the CLI's wakes a machine.
type notRunningError struct{ host, why string }

func (e *notRunningError) Error() string { return e.host + ": " + e.why }

// reached is a host config.yaml names, as the CLI reaches it: its config,
// its provider's name, and its reach.
type reached struct {
	host     config.Host
	provider string
	reach    provider.Reach
}

// daemonWait bounds the CLI's ask of whether a daemon answers.
const daemonWait = 2 * time.Second

// hostReach is host name as h's config.yaml names it, bound to its
// provider: the one way the CLI reaches a host. It refuses any problem in
// config.yaml. A provider host is reached only while its machine runs: as
// the daemon says, where one answers, else as its provider's own list
// says. Errors: *noHostError, errExecHost in its words, *lackingError and
// *notRunningError.
func (d deps) hostReach(ctx context.Context, h home.Home, name string) (reached, error) {
	_, file, err := configIn(h)
	if err != nil {
		return reached{}, err
	}
	return d.reachIn(ctx, h, file, name)
}

// configIn reads h's config.yaml, refusing any problem in it.
func configIn(h home.Home) ([]byte, config.File, error) {
	f, err := safefile.Read(h.Config(), 0o600)
	if err != nil {
		return nil, config.File{}, fmt.Errorf("read config.yaml: %w", err)
	}
	file, problems := config.Parse(f.Data)
	if len(problems) > 0 {
		return nil, config.File{}, fmt.Errorf("config.yaml: line %d: %s", problems[0].Line, problems[0].Message)
	}
	return f.Data, file, nil
}

// reachIn is hostReach of file, config.yaml as read. A provider's calls are
// logged to the daemon's log, as attn host add's lines are.
func (d deps) reachIn(ctx context.Context, h home.Home, file config.File, name string) (reached, error) {
	i := slices.IndexFunc(file.Hosts, func(x config.Host) bool { return x.Name == name })
	if i < 0 {
		return reached{}, &noHostError{name: name}
	}
	host := file.Hosts[i]
	if host.Provider == "" {
		return staticReach(ctx, file, host)
	}
	calls, closeLog := d.callsOf(h, host.Provider, "")
	defer closeLog()
	if calls == nil {
		return reached{}, &lackingError{host: host}
	}
	var r provider.Reach
	var err error
	if c, up := d.daemonUp(ctx, h); up {
		r, err = reachByDaemon(ctx, c, host)
	} else {
		r, err = reachByProvider(ctx, calls, host)
	}
	switch {
	case err != nil:
		return reached{}, err
	case r.Exec != nil:
		return reached{}, fmt.Errorf("%s is reached by %s's command: %w", name, host.Provider, errExecHost)
	}
	return reached{host: host, provider: host.Provider, reach: r}, nil
}

// staticReach is host, an ssh: or exec: host, as config.yaml gives it.
func staticReach(ctx context.Context, file config.File, host config.Host) (reached, error) {
	set := provider.ForHosts(file.Hosts, file.Providers, nil, slog.New(slog.DiscardHandler))
	reach, err := set.Reach(ctx, host.Name)
	switch {
	case err != nil:
		return reached{}, fmt.Errorf("%s: %w", host.Name, err)
	case reach.Exec != nil:
		return reached{}, fmt.Errorf("%s is %w: run what you need in its home", host.Name, errExecHost)
	}
	return reached{host: host, provider: config.StaticProvider, reach: reach}, nil
}

// callsOf is provider name, built in and made for this attn's id ("" where
// it needn't tell its machines), as the CLI calls it, its calls logged to
// the daemon's log until closeLog: nil where this build lacks it.
func (d deps) callsOf(h home.Home, name, attn string) (calls *provider.Calls, closeLog func()) {
	log, closeLog := hostLog(h)
	p, ok := d.providers(builtins.Options{Env: daemon.HostEnv(os.Environ()), Log: log, Attn: attn})[name]
	if !ok {
		return nil, closeLog
	}
	return provider.NewCalls(name, p, log), closeLog
}

// daemonUp is h's daemon where one answers, never starting one.
func (d deps) daemonUp(ctx context.Context, h home.Home) (*client.Client, bool) {
	c := d.newClient(h.Socket())
	ctx, cancel := context.WithTimeout(ctx, daemonWait)
	defer cancel()
	if _, err := c.Healthz(ctx); err != nil {
		return nil, false
	}
	return c, true
}

// reachByDaemon is host's reach as the daemon dials it, its ssh: override
// included, while the daemon would dial it: its machine running, and its
// provider answering where a dial might wake it.
func reachByDaemon(ctx context.Context, c *client.Client, host config.Host) (provider.Reach, error) {
	held, err := c.Hosts(ctx)
	if err != nil {
		return provider.Reach{}, err
	}
	i := slices.IndexFunc(held.Hosts, func(x model.Host) bool { return x.Name == host.Name })
	switch {
	case i < 0:
		return provider.Reach{}, fmt.Errorf("the daemon doesn't hold %s yet: attn daemon restart reads config.yaml again", host.Name)
	case held.Hosts[i].MachineState != model.MachineRunning:
		st := held.Hosts[i]
		return provider.Reach{}, &notRunningError{host: host.Name, why: cmp.Or(st.Why,
			daemon.MachineWhy(host, provider.Seen{State: st.MachineState, Since: st.MachineSince, Why: st.MachineWhy}))}
	}
	r, err := c.HostReach(ctx, host.Name)
	if apiErr, ok := errors.AsType[*client.APIError](err); ok && apiErr.Status == http.StatusConflict {
		return provider.Reach{}, &notRunningError{host: host.Name, why: apiErr.Problem.Detail}
	}
	return r, err
}

// reachByProvider is host's reach as its provider's own list says, the
// daemon down: its ssh: override, else its provider's reach, while its
// machine runs.
func reachByProvider(ctx context.Context, calls *provider.Calls, host config.Host) (provider.Reach, error) {
	m, err := machineOf(ctx, calls, host)
	switch {
	case err != nil:
		return provider.Reach{}, err
	case m.State != model.MachineRunning:
		return provider.Reach{}, &notRunningError{host: host.Name, why: daemon.MachineWhy(host, provider.Seen{State: m.State, Why: m.Why})}
	case host.SSH != "":
		return provider.Reach{SSH: &provider.SSHReach{Destination: host.SSH}}, nil
	}
	r, err := calls.Reach(ctx, host.Name, host.Machine)
	if err != nil {
		return provider.Reach{}, fmt.Errorf("%s: %w", host.Name, err)
	}
	return r, nil
}

// machineOf is host's machine as its provider's list says it.
func machineOf(ctx context.Context, calls *provider.Calls, host config.Host) (provider.Machine, error) {
	machines, err := calls.List(ctx)
	if err != nil {
		return provider.Machine{}, fmt.Errorf("%s: %s didn't say how its machine is: %w", host.Name, host.Provider, err)
	}
	i := slices.IndexFunc(machines, func(m provider.Machine) bool { return m.ID == host.Machine })
	if i < 0 {
		return provider.Machine{}, &notRunningError{host: host.Name, why: host.Provider + " lists no " + host.Machine}
	}
	return machines[i], nil
}

// destination is r's ssh destination, as ssh takes it.
func (r reached) destination() (string, error) {
	dest, err := r.reach.SSH.Plain()
	if err != nil {
		return "", fmt.Errorf("%s: %w", r.host.Name, err)
	}
	return dest, nil
}

// shown is how a failure of ssh to r's host names it: "" for an ssh: host,
// named by its destination, never a provider machine's.
func (r reached) shown() string {
	if r.provider == config.StaticProvider {
		return ""
	}
	return r.provider + "'s " + r.host.Machine
}
