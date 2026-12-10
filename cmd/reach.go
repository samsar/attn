package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/home"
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

// reached is a host config.yaml names, as the CLI reaches it: its config,
// its provider's name, and its reach.
type reached struct {
	host     config.Host
	provider string
	reach    provider.Reach
}

// hostReach is host name as h's config.yaml names it, bound to its
// provider: the one way the CLI reaches a host. It refuses any problem in
// config.yaml. Errors: *noHostError, errExecHost in its words, and
// *lackingError.
func hostReach(ctx context.Context, h home.Home, name string) (reached, error) {
	_, file, err := configIn(h)
	if err != nil {
		return reached{}, err
	}
	return reachIn(ctx, h, file, name)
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

// reachIn is hostReach of file, config.yaml as read. Its provider's calls
// are logged to the daemon's log, as attn host add's lines are.
func reachIn(ctx context.Context, h home.Home, file config.File, name string) (reached, error) {
	i := slices.IndexFunc(file.Hosts, func(x config.Host) bool { return x.Name == name })
	if i < 0 {
		return reached{}, &noHostError{name: name}
	}
	host := file.Hosts[i]
	log, closeLog := hostLog(h)
	defer closeLog()
	set := provider.ForHosts(file.Hosts, file.Providers, builtins.All(builtins.Options{Env: daemon.HostEnv(os.Environ()), Log: log}), log)
	p, lacks := set.Lacking(name)
	if lacks {
		return reached{}, &lackingError{host: host}
	}
	reach, err := set.Reach(ctx, name)
	switch {
	case err != nil:
		return reached{}, fmt.Errorf("%s: %w", name, err)
	case reach.Exec != nil:
		return reached{}, fmt.Errorf("%s is %w: run what you need in its home", name, errExecHost)
	}
	return reached{host: host, provider: p, reach: reach}, nil
}

// destination is r's ssh destination, as ssh takes it.
func (r reached) destination() (string, error) {
	dest, err := r.reach.SSH.Plain()
	if err != nil {
		return "", fmt.Errorf("%s: %w", r.host.Name, err)
	}
	return dest, nil
}
