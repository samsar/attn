// Package provider is what attn needs of anything that makes machines: a
// provider lists its machines, says how attn reaches each, and may create,
// start, pause, stop, destroy or extend them. What a provider can do is
// data (Info.Capabilities), and every type it answers with crosses JSON, so
// a provider can answer from another process without the interface
// changing. The static provider serves the hosts config.yaml reaches by
// ssh: or exec:. Every call goes through Calls, which checks it against
// the provider's capabilities, bounds it and logs it.
package provider

import (
	"cmp"
	"context"
	"encoding/json"
	"time"

	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/model"
)

// Provider makes machines. Every call returns once ctx ends, within
// seconds (providertest.Contract allows 5): Calls runs no goroutine of its
// own, so a call is bounded by its ctx alone. A provider that drives a CLI
// runs it by exec.CommandContext with a WaitDelay.
type Provider interface {
	// Info, List and Reach are every provider's, the static one's too.
	Info(ctx context.Context) (Info, error)
	List(ctx context.Context) ([]Machine, error)
	Reach(ctx context.Context, id string) (Reach, error)

	// The lifecycle, as Info.Capabilities says; Calls answers any other
	// verb unsupported without asking the provider. Create is idempotent by
	// spec.Name. Extend has the provider keep the machine for by from now
	// before it ends it by itself: a duration, so a provider's clock is
	// never compared with the Mac's.
	Create(ctx context.Context, spec Spec) (Machine, error)
	Start(ctx context.Context, id string) error
	Pause(ctx context.Context, id string) error
	Stop(ctx context.Context, id string) error
	Destroy(ctx context.Context, id string) error
	Extend(ctx context.Context, id string, by time.Duration) error
}

// What a built-in provider may do beside Provider, in attn's process and
// without a call: Calls asks it where it can, and goes without where not.
type (
	// Aliaser names the other destinations ssh reaches a machine by, beside
	// its reach's, from the provider's last answer that named it: what an
	// ssh: kept beside provider: may be, checked against them.
	Aliaser interface {
		Aliases(id string) []string
	}
	// OptionChecker refuses a spec's options before anything is asked of
	// the provider.
	OptionChecker interface {
		CheckOptions(options map[string]string) error
	}
	// OptionLister names the options a person may be offered as they ask
	// for a machine, in the order to offer them.
	OptionLister interface {
		Options() []Option
	}
)

// Option is one of a provider's options for a new machine, as a form
// offers it: its name in Spec.Options, what it takes, and what it means, in
// a line.
type Option struct {
	Name  string
	Kind  OptionKind
	Words string
}

// OptionKind is what an option takes.
type OptionKind string

// OptionFlag is an option that is on, its value true, or not given.
const OptionFlag OptionKind = "flag"

// Verb is one of a provider's calls, by the word Info.Capabilities and
// the log use.
type Verb string

const (
	VerbInfo    Verb = "info"
	VerbList    Verb = "list"
	VerbReach   Verb = "reach"
	VerbCreate  Verb = "create"
	VerbStart   Verb = "start"
	VerbPause   Verb = "pause"
	VerbStop    Verb = "stop"
	VerbDestroy Verb = "destroy"
	VerbExtend  Verb = "extend"
)

// Lifecycle returns the verbs a provider has only as its capabilities say.
func Lifecycle() []Verb {
	return []Verb{VerbCreate, VerbStart, VerbPause, VerbStop, VerbDestroy, VerbExtend}
}

// Each verb's time limit: a read's, a change's, and create's.
const (
	readLimit   = 30 * time.Second
	changeLimit = 5 * time.Minute
	createLimit = 10 * time.Minute
)

// read reports whether v only reads.
func (v Verb) read() bool { return v == VerbInfo || v == VerbList || v == VerbReach }

// limit is how long a call of v may take.
func (v Verb) limit() time.Duration {
	switch {
	case v.read():
		return readLimit
	case v == VerbCreate:
		return createLimit
	}
	return changeLimit
}

// Info is what a provider says of itself: its name and version, the
// lifecycle verbs it has, and how its machines behave.
type Info struct {
	Name         string `json:"name"`
	Version      string `json:"version,omitempty"`
	Capabilities []Verb `json:"capabilities,omitempty"`
	Facts        Facts  `json:"facts"`
}

// Facts are how a provider's machines behave, so attn knows what a pause
// or stop keeps and what keeps a machine awake.
type Facts struct {
	// PauseKeeps is memory or disk, empty without a pause; StopKeeps is
	// disk or nothing, empty without a stop.
	PauseKeeps string
	StopKeeps  string
	// SleepsAfter is how long idle a machine goes to sleep by itself
	// after; zero for never.
	SleepsAfter time.Duration
	// AwakeWhile is what counts as activity: stream, api or inside.
	AwakeWhile []string
	// WakesOnDial: a dial resumes a sleeping machine.
	WakesOnDial bool
}

// factsJSON is Facts as JSON, its duration in whole seconds.
type factsJSON struct {
	PauseKeeps   string   `json:"pause_keeps,omitempty"`
	StopKeeps    string   `json:"stop_keeps,omitempty"`
	SleepsAfterS int64    `json:"sleeps_after_s,omitempty"`
	AwakeWhile   []string `json:"awake_while,omitempty"`
	WakesOnDial  bool     `json:"wakes_on_dial,omitempty"`
}

func (f Facts) MarshalJSON() ([]byte, error) {
	return json.Marshal(factsJSON{PauseKeeps: f.PauseKeeps, StopKeeps: f.StopKeeps, SleepsAfterS: seconds(f.SleepsAfter), AwakeWhile: f.AwakeWhile,
		WakesOnDial: f.WakesOnDial})
}

func (f *Facts) UnmarshalJSON(b []byte) error {
	var j factsJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return err
	}
	*f = Facts{PauseKeeps: j.PauseKeeps, StopKeeps: j.StopKeeps, SleepsAfter: time.Duration(j.SleepsAfterS) * time.Second, AwakeWhile: j.AwakeWhile,
		WakesOnDial: j.WakesOnDial}
	return nil
}

// Machine is one of a provider's machines, as its provider says.
type Machine struct {
	// ID is the provider's name for it, as a host's machine: gives it.
	ID   string
	Name string
	// State is unknown where the provider names one attn doesn't know.
	State model.MachineState
	// For is how long it has been in its state, and Left how long until the
	// provider pauses, stops or ends it by itself (zero for never), as of
	// the answer.
	For, Left time.Duration
	// Location is where it is, in the provider's words: scratch (lon);
	// Kind what kind of machine it is, in its words: standalone.
	Location string
	Kind     string
	// Ours: this attn made it.
	Ours bool
	// Why is the provider's own word on its state, redacted.
	Why string
}

// machineJSON is Machine as JSON, its durations in whole seconds.
type machineJSON struct {
	ID       string             `json:"id"`
	Name     string             `json:"name,omitempty"`
	State    model.MachineState `json:"state"`
	ForS     int64              `json:"for_s,omitempty"`
	LeftS    int64              `json:"left_s,omitempty"`
	Location string             `json:"location,omitempty"`
	Kind     string             `json:"kind,omitempty"`
	Ours     bool               `json:"ours,omitempty"`
	Why      string             `json:"why,omitempty"`
}

func (m Machine) MarshalJSON() ([]byte, error) {
	return json.Marshal(machineJSON{ID: m.ID, Name: m.Name, State: m.State, ForS: seconds(m.For), LeftS: seconds(m.Left), Location: m.Location,
		Kind: m.Kind, Ours: m.Ours, Why: m.Why})
}

func (m *Machine) UnmarshalJSON(b []byte) error {
	var j machineJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return err
	}
	*m = Machine{ID: j.ID, Name: j.Name, State: cmp.Or(j.State, model.MachineUnknown), For: time.Duration(j.ForS) * time.Second,
		Left: time.Duration(j.LeftS) * time.Second, Location: j.Location, Kind: j.Kind, Ours: j.Ours, Why: j.Why}
	return nil
}

func seconds(d time.Duration) int64 { return int64(d / time.Second) }

// Spec is a machine to create: its name, by which a create is idempotent,
// and the provider's own options. Options are never logged.
type Spec struct {
	Name    string            `json:"name"`
	Options map[string]string `json:"options,omitempty"`
}

// Reach is how attn reaches a machine: by ssh, as an ssh: host is, or by a
// command, as an exec: host is. One of the two is set. A reach may hold a
// credential, so it is never logged or served.
type Reach struct {
	SSH  *SSHReach  `json:"ssh,omitempty"`
	Exec *ExecReach `json:"exec,omitempty"`
}

// SSHReach is an ssh destination, checked as config.yaml's ssh: is, and the
// user, port and ProxyCommand argv ssh takes beside it.
type SSHReach struct {
	Destination string   `json:"destination"`
	User        string   `json:"user,omitempty"`
	Port        string   `json:"port,omitempty"`
	Proxy       []string `json:"proxy,omitempty"`
}

// ExecReach is the command whose stdin and stdout reach attn node
// dial-stdio on the machine.
type ExecReach struct {
	Dial []string `json:"dial"`
}

// check refuses a reach attn can't use: neither way in or both, or one
// with nothing in it.
func (r Reach) check() error {
	switch {
	case (r.SSH == nil) == (r.Exec == nil):
		return &Error{Type: Broken, Why: "a reach gives ssh or exec, one of them"}
	case r.SSH != nil && r.SSH.Destination == "":
		return &Error{Type: Broken, Why: "an ssh reach without a destination"}
	case r.Exec != nil && len(r.Exec.Dial) == 0:
		return &Error{Type: Broken, Why: "an exec reach without a command"}
	}
	return nil
}

// Plain returns r's destination where ssh takes it as config.yaml's ssh:
// is: no user, port or proxy beside it, which attn doesn't take yet, and
// a destination config.yaml would take. Its words never name the
// destination, which may hold a credential.
func (r SSHReach) Plain() (string, error) {
	switch {
	case r.User != "" || r.Port != "" || len(r.Proxy) > 0:
		return "", &Error{Type: Broken, Why: "an ssh reach with its own user, port or proxy, which attn doesn't take yet"}
	case !config.ValidDestination(r.Destination):
		return "", &Error{Type: Broken, Why: "an ssh reach whose destination attn doesn't pass to ssh"}
	}
	return r.Destination, nil
}
