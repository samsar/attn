package config

import (
	"fmt"
	"regexp"
	"time"

	"go.yaml.in/yaml/v3"
)

// providersSetting gives the providers attn may reach machines through:
// whether attn is hands-off, and each provider's own block, by its name.
const providersSetting = "providers"

// handsOffKey is providers:'s kill switch for whatever attn would do with a
// machine by itself.
const handsOffKey = "hands_off"

// StaticProvider is attn's name for the provider of ssh: and exec: hosts,
// which config.yaml can't name.
const StaticProvider = "static"

// providerName is the shape of a provider's name (exe, substrate), and
// machineName of a provider's name for a machine, which becomes an argument
// to the provider's CLI and so never begins as an option does.
var (
	providerName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	machineName  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

// Providers is config.yaml's providers:. HandsOff, true unless providers:
// says false, keeps attn from acting on a machine by itself. Blocks are
// the names of its other keys, in order, each a mapping or nothing: a
// provider's own settings, or a setting of providers: a later build reads
// (ceiling:), which this one can't tell apart. What each holds is left
// unread.
type Providers struct {
	HandsOff bool
	Blocks   []string
}

// IdlePolicy is what attn may do with a provider host's machine once
// nothing runs there.
type IdlePolicy string

const (
	// IdleKeep leaves the machine as it is: the default.
	IdleKeep  IdlePolicy = "keep"
	IdleLetGo IdlePolicy = "let-go"
	IdlePause IdlePolicy = "pause"
	IdleStop  IdlePolicy = "stop"
)

// Idle is a provider host's idle:: its policy and, for pause and stop, how
// long nothing must run first. Nothing acts on it yet.
type Idle struct {
	Policy IdlePolicy
	After  time.Duration
}

// The bounds of idle:'s pause and stop.
const (
	minIdle = 5 * time.Minute
	maxIdle = 24 * time.Hour
)

// providers parses the providers: mapping: hands_off:, true or false, and
// each provider's block, a mapping or nothing, left for its provider.
func (p *parser) providers(n *yaml.Node) {
	switch {
	case isNull(n):
		return
	case n.Kind != yaml.MappingNode:
		p.problem(n, "providers: takes hands_off: and a provider's settings by its name, such as exe: {}")
		return
	}
	for name, value := range p.entries(n, "providers: ", "exe") {
		switch {
		case name.Value == handsOffKey:
			if on, ok := p.boolean(value, "providers: hands_off:"); ok {
				p.file.Providers.HandsOff = on
			}
		case name.Value == StaticProvider:
			p.problem(name, "providers: static is attn's name for ssh: and exec: hosts, which take no settings")
		case !providerName.MatchString(name.Value):
			p.problem(name, fmt.Sprintf("providers: %q isn't a provider's name: lower-case letters, digits and -, beginning with a letter, at most 32", name.Value))
		case !isNull(value) && value.Kind != yaml.MappingNode:
			p.problem(value, "providers: "+name.Value+": give it the provider's settings by name, or {} for none")
		default:
			p.file.Providers.Blocks = append(p.file.Providers.Blocks, name.Value)
		}
	}
}

// provider parses a host's provider:, the name of the provider it is a
// machine of.
func (p *parser) provider(host string, n *yaml.Node) string {
	switch {
	case n.Kind != yaml.ScalarNode || isNull(n) || isTagged(n) || n.Value == "":
		p.problem(n, host+": provider: give it a provider's name, such as exe")
	case n.Value == StaticProvider:
		p.problem(n, host+": provider: static is attn's name for ssh: and exec: hosts; give it ssh: or exec: instead")
	case !providerName.MatchString(n.Value):
		p.problem(n, fmt.Sprintf("%s: provider: %q isn't a provider's name: lower-case letters, digits and -, beginning with a letter, at most 32", host, n.Value))
	default:
		return n.Value
	}
	return ""
}

// machine parses a host's machine:, its provider's name for the machine.
func (p *parser) machine(host string, n *yaml.Node) string {
	switch {
	case n.Kind != yaml.ScalarNode || isNull(n) || isTagged(n) || n.Value == "":
		p.problem(n, host+": machine: give it the provider's name for the machine, such as box")
	case !machineName.MatchString(n.Value):
		p.problem(n, fmt.Sprintf("%s: machine: %q isn't a machine's name: letters, digits and ._-, beginning with a letter or digit, at most 128", host, n.Value))
	default:
		return n.Value
	}
	return ""
}

// idleWords is what idle: takes.
const idleWords = "keep, let-go, {pause: 30m} or {stop: 30m}"

// idle parses a host's idle:: keep, let-go, or {pause: <d>} or {stop: <d>},
// d from 5m to 24h.
func (p *parser) idle(host string, n *yaml.Node) (Idle, bool) {
	switch {
	case n.Kind == yaml.ScalarNode && !isTagged(n) && (n.Value == string(IdleKeep) || n.Value == string(IdleLetGo)):
		return Idle{Policy: IdlePolicy(n.Value)}, true
	case n.Kind != yaml.MappingNode || len(n.Content) != 2:
		p.problem(n, host+": idle: give it "+idleWords)
		return Idle{}, false
	}
	key, value := n.Content[0], n.Content[1]
	if key.Value != string(IdlePause) && key.Value != string(IdleStop) {
		p.problem(key, host+": idle: give it "+idleWords)
		return Idle{}, false
	}
	at := host + ": idle: " + key.Value + ": "
	if value.Kind != yaml.ScalarNode || isNull(value) || isTagged(value) {
		p.problem(value, at+"give it a time from 5m to 24h, such as 30m")
		return Idle{}, false
	}
	after, err := time.ParseDuration(value.Value)
	if err != nil || after < minIdle || after > maxIdle {
		p.problem(value, fmt.Sprintf("%s%q isn't a time from 5m to 24h, such as 30m", at, value.Value))
		return Idle{}, false
	}
	return Idle{Policy: IdlePolicy(key.Value), After: after}, true
}
