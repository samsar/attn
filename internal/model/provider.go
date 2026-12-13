package model

import "slices"

// Providers is GET /v1/providers: the providers built into the daemon, by
// name.
type Providers struct {
	Providers []Provider `json:"providers"`
}

// Provider is a provider of machines: what it can do, how many machines
// attn makes there at most, and the options a form offers for a new one.
type Provider struct {
	Name         string           `json:"name"`
	Capabilities []string         `json:"capabilities"`
	MaxCreated   int              `json:"max_created,omitempty"`
	Options      []ProviderOption `json:"options,omitempty"`
}

// Creates reports whether the provider makes machines.
func (p Provider) Creates() bool { return slices.Contains(p.Capabilities, "create") }

// ProviderOption is an option for a new machine: its name, as attn host
// new --option takes it, what it takes, and what it means.
type ProviderOption struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	Words string `json:"words"`
}

// OptionFlag is the kind of an option that is on (true) or not given.
const OptionFlag = "flag"
