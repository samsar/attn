package exe

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/provider"
)

// listing is ls --json's answer, ls --group=tag --json's with its groups:
// only the fields attn reads, the rest ignored.
type listing struct {
	Groups []group  `json:"groups"`
	VMs    []vmJSON `json:"vms"`
}

// group is one of ls --group=tag's groups: a tag, marked #attn-c-…, or
// Untagged for none, and the VMs that carry it.
type group struct {
	Label   string   `json:"label"`
	VMNames []string `json:"vm_names"`
}

// vmJSON is a VM as ls --json says it: ssh_dest the destination ssh
// takes, ssh_host the host it dials.
type vmJSON struct {
	Name    string `json:"vm_name"`
	Status  string `json:"status"`
	Type    string `json:"type"`
	SSHDest string `json:"ssh_dest"`
	SSHHost string `json:"ssh_host"`
	Region  string `json:"region"`
}

// untagged is the group of VMs that carry no tag, never attn's; tagMark
// begins a tag's label, telling it from that group.
const (
	untagged = "Untagged"
	tagMark  = "#"
)

var errNotAListing = &provider.Error{Type: provider.Broken, Why: "exe's answer isn't the list attn expects"}

// decodeListing reads out, one JSON object of vms and, where grouped,
// groups by tag. Anything else is broken: another shape, more after it, a
// VM without a name, or grouped VMs without their groups.
func decodeListing(out []byte, grouped bool) (listing, error) {
	var raw struct {
		Groups []group   `json:"groups"`
		VMs    *[]vmJSON `json:"vms"`
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	if err := dec.Decode(&raw); err != nil || raw.VMs == nil {
		return listing{}, errNotAListing
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return listing{}, errNotAListing
	}
	l := listing{Groups: raw.Groups, VMs: *raw.VMs}
	if grouped && l.Groups == nil && len(l.VMs) > 0 {
		return listing{}, errNotAListing
	}
	for _, v := range l.VMs {
		if v.Name == "" {
			return listing{}, &provider.Error{Type: provider.Broken, Why: "exe listed a machine without a name"}
		}
	}
	return l, nil
}

// tagged is the names of the VMs that carry tag, none for no tag. A
// group is tag's labelled #tag, as exe.dev marks a tag, or tag bare: a
// group named for attn's own id is no one else's, and missing it would
// make attn host new make a machine on every run.
func (l listing) tagged(tag string) map[string]bool {
	out := map[string]bool{}
	if tag == "" || tag == untagged {
		return out
	}
	for _, g := range l.Groups {
		if strings.TrimPrefix(g.Label, tagMark) == tag {
			for _, name := range g.VMNames {
				out[name] = true
			}
		}
	}
	return out
}

// jsonError is the words of an answer that is a JSON error, {"error":
// …}: the error's text, or its JSON where it isn't text.
func jsonError(out []byte) (string, bool) {
	var e struct {
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(out, &e); err != nil || len(e.Error) == 0 || string(e.Error) == "null" {
		return "", false
	}
	var words string
	if err := json.Unmarshal(e.Error, &words); err != nil {
		words = string(e.Error)
	}
	if words == "" {
		words = "exe answered with an error and no words"
	}
	return words, true
}

// states are exe.dev's status words as attn reads them, but paused and
// pausing, which are pausedState's; any other is unknown.
var states = map[string]model.MachineState{
	"running":    model.MachineRunning,
	"stopped":    model.MachineStopped,
	"stopping":   model.MachineStopped,
	"creating":   model.MachineStarting,
	"starting":   model.MachineStarting,
	"resuming":   model.MachineStarting,
	"restarting": model.MachineStarting,
	"deleting":   model.MachineMissing,
	"error":      model.MachineError,
	"failed":     model.MachineError,
}

// stateOf is status, exe.dev's word for a VM's state, as attn reads it:
// paused and pausing by what a pause keeps, keeps.
func stateOf(status, keeps string) model.MachineState {
	if status == "paused" || status == "pausing" {
		return pausedState(keeps)
	}
	if s, ok := states[status]; ok {
		return s
	}
	return model.MachineUnknown
}

// pausedState is a paused VM's state: asleep where a pause keeps memory,
// else stopped.
func pausedState(keeps string) model.MachineState {
	if keeps == "memory" {
		return model.MachineAsleep
	}
	return model.MachineStopped
}
