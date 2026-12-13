package provider

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// Calls is one provider as attn calls it. Every call goes through call,
// which checks a lifecycle verb against the provider's capabilities,
// bounds it by its verb's time limit and its caller's ctx, types and
// redacts its error, and logs it. An answer attn can't use is broken.
// Safe for concurrent use: it holds no lock, so no call waits on another.
type Calls struct {
	name string
	p    Provider
	log  *slog.Logger
}

// NewCalls is provider p, named name, as attn calls it, its calls logged
// to log.
func NewCalls(name string, p Provider, log *slog.Logger) *Calls {
	return &Calls{name: name, p: p, log: log}
}

// Name is the provider's name, as config.yaml gives it.
func (c *Calls) Name() string { return c.name }

func (c *Calls) Info(ctx context.Context) (Info, error) {
	var info Info
	err := c.call(ctx, "", VerbInfo, func(ctx context.Context) (err error) {
		if info, err = c.p.Info(ctx); err == nil && info.Name == "" {
			err = &Error{Type: Broken, Why: "it said nothing of itself"}
		}
		return err
	})
	if err != nil {
		return Info{}, err
	}
	return info, nil
}

// List is the provider's machines, a state attn doesn't know read as
// unknown and each why redacted. Machines without an id, or two of one,
// are broken.
func (c *Calls) List(ctx context.Context) ([]Machine, error) {
	var machines []Machine
	err := c.call(ctx, "", VerbList, func(ctx context.Context) (err error) {
		if machines, err = c.p.List(ctx); err == nil {
			machines = slices.Clone(machines) // the provider's own slice stays as it is
			err = clean(machines)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return machines, nil
}

// The caps on a machine's location and kind, which attn shows.
const (
	maxLocationRunes = 100
	maxKindRunes     = 32
)

// clean readies machines for attn, or refuses them: a state attn doesn't
// know read as unknown, its location and kind cleaned, its why redacted.
func clean(machines []Machine) error {
	ids := make(map[string]bool, len(machines))
	for i, m := range machines {
		switch {
		case m.ID == "":
			return &Error{Type: Broken, Why: "a machine without an id"}
		case ids[m.ID]:
			return &Error{Type: Broken, Why: "two machines of one id"}
		}
		ids[m.ID] = true
		if !m.State.Known() {
			machines[i].State = model.MachineUnknown
		}
		machines[i].Location, machines[i].Kind = textutil.Clean(m.Location, maxLocationRunes), textutil.Clean(m.Kind, maxKindRunes)
		machines[i].Why = Redact(m.Why)
	}
	return nil
}

// Reach is how attn reaches machine id, host's. A reach that gives neither
// way in, or both, is broken.
func (c *Calls) Reach(ctx context.Context, host, id string) (Reach, error) {
	var r Reach
	err := c.call(ctx, host, VerbReach, func(ctx context.Context) (err error) {
		if r, err = c.p.Reach(ctx, id); err == nil {
			err = r.check()
		}
		return err
	})
	if err != nil {
		return Reach{}, err
	}
	return r, nil
}

// Aliases is the other destinations ssh reaches machine id by, as the
// provider last named them, each one config.yaml's ssh: would take: none
// where it names none. It asks the provider nothing, so nothing is logged.
func (c *Calls) Aliases(id string) []string {
	a, ok := c.p.(Aliaser)
	if !ok {
		return nil
	}
	return slices.DeleteFunc(a.Aliases(id), func(dest string) bool { return !config.ValidDestination(dest) })
}

// CheckOptions refuses options the provider would refuse, before any call:
// nil where the provider checks them only as it creates.
func (c *Calls) CheckOptions(options map[string]string) error {
	o, ok := c.p.(OptionChecker)
	if !ok {
		return nil
	}
	if err := o.CheckOptions(options); err != nil {
		return typed(err)
	}
	return nil
}

// Options are the options the provider offers for a new machine, none where
// it offers none. Like CheckOptions, it runs no process and logs nothing.
func (c *Calls) Options() []Option {
	o, ok := c.p.(OptionLister)
	if !ok {
		return nil
	}
	return o.Options()
}

func (c *Calls) Create(ctx context.Context, spec Spec) (Machine, error) {
	made := make([]Machine, 1)
	err := c.call(ctx, "", VerbCreate, func(ctx context.Context) (err error) {
		if made[0], err = c.p.Create(ctx, spec); err == nil {
			err = clean(made)
		}
		return err
	})
	if err != nil {
		return Machine{}, err
	}
	return made[0], nil
}

func (c *Calls) Start(ctx context.Context, host, id string) error {
	return c.call(ctx, host, VerbStart, func(ctx context.Context) error { return c.p.Start(ctx, id) })
}

func (c *Calls) Pause(ctx context.Context, host, id string) error {
	return c.call(ctx, host, VerbPause, func(ctx context.Context) error { return c.p.Pause(ctx, id) })
}

func (c *Calls) Stop(ctx context.Context, host, id string) error {
	return c.call(ctx, host, VerbStop, func(ctx context.Context) error { return c.p.Stop(ctx, id) })
}

func (c *Calls) Destroy(ctx context.Context, host, id string) error {
	return c.call(ctx, host, VerbDestroy, func(ctx context.Context) error { return c.p.Destroy(ctx, id) })
}

func (c *Calls) Extend(ctx context.Context, host, id string, by time.Duration) error {
	return c.call(ctx, host, VerbExtend, func(ctx context.Context) error { return c.p.Extend(ctx, id, by) })
}

// call runs do, the provider's verb about host ("" for the provider as a
// whole), and logs it. It returns nil, ctx's error where the caller ended
// it, ErrNoSlot where it got no slot within its time, or an *Error.
func (c *Calls) call(ctx context.Context, host string, verb Verb, do func(context.Context) error) error {
	start := time.Now()
	err := c.bounded(ctx, verb, do)
	c.logged(ctx, host, verb, time.Since(start), err)
	return err
}

// bounded runs do within verb's time limit and ctx, once a lifecycle verb
// is found among the provider's capabilities.
func (c *Calls) bounded(ctx context.Context, verb Verb, do func(context.Context) error) error {
	limit := verb.limit()
	callCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	err := c.capable(callCtx, verb)
	if err == nil {
		err = do(callCtx)
	}
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, ErrNoSlot):
		return ErrNoSlot
	case callCtx.Err() != nil:
		return &Error{Type: Broken, Why: "timed out after " + limit.String()}
	}
	return typed(err)
}

// capable refuses a lifecycle verb the provider's Info doesn't name.
func (c *Calls) capable(ctx context.Context, verb Verb) error {
	if !slices.Contains(Lifecycle(), verb) {
		return nil
	}
	info, err := c.p.Info(ctx)
	switch {
	case err != nil:
		return err
	case !slices.Contains(info.Capabilities, verb):
		return &Error{Type: Unsupported, Why: c.name + " can't " + string(verb) + " a machine"}
	}
	return nil
}

// logged logs a call: a read that succeeds at debug, a change at info, and
// any failure at warn with its redacted why. A call its caller ended logs
// as it would have succeeded, except one its caller's deadline ended, or
// one that got no slot, at info at least: a provider slower than its
// caller waits, or a process cap reached, shows at the log's default
// level. Nothing of a reach, a spec or the provider's output beyond
// that why is logged.
func (c *Calls) logged(ctx context.Context, host string, verb Verb, took time.Duration, err error) {
	attrs := []slog.Attr{slog.String("provider", c.name)}
	if host != "" {
		attrs = append(attrs, slog.String("host", host))
	}
	attrs = append(attrs, slog.String("verb", string(verb)), slog.String("took", took.Round(time.Millisecond).String()))
	level := slog.LevelInfo
	if verb.read() {
		level = slog.LevelDebug
	}
	switch t := TypeOf(err); {
	case err == nil:
		attrs = append(attrs, slog.String("outcome", "ok"))
	case errors.Is(err, ErrNoSlot):
		level = max(level, slog.LevelInfo)
		attrs = append(attrs, slog.String("outcome", "no slot"))
	case t == "":
		if errors.Is(err, context.DeadlineExceeded) {
			level = max(level, slog.LevelInfo)
		}
		attrs = append(attrs, slog.String("outcome", "canceled"))
	default:
		level = slog.LevelWarn
		attrs = append(attrs, slog.String("outcome", "error"), slog.String("error_type", string(t)), slog.String("why", err.Error()))
	}
	c.log.LogAttrs(ctx, level, "provider call", attrs...)
}
