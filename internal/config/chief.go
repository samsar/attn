package config

import (
	"fmt"
	"regexp"

	"go.yaml.in/yaml/v3"
)

// chief: configures the chief of staff: off stops attn starting its desk,
// on is the default, or settings by name (harness:, the harness it runs
// on; errands:, whether its errands run). The errands are off unless
// errands: on says otherwise, since each sends a packet of the agent's
// text to the provider. Whether a harness can host the desk is the
// daemon's call when it starts it, not the parser's, so a newer attn's
// harness name still parses.
const (
	chiefWords    = "off, on, or its settings by name (harness:, errands:)"
	chiefHarness  = "harness"
	chiefErrands  = "errands"
	chiefSettings = "harness:, errands:"
)

// harnessName is the shape of a harness name: claude, opencode.
var harnessName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// chief reads chief:'s value: off, on, settings by name, or nothing (the
// default).
func (p *parser) chief(n *yaml.Node) {
	switch {
	case isNull(n):
	case n.Kind == yaml.ScalarNode && !isTagged(n) && (n.Value == "off" || n.Value == "on"):
		p.file.Chief.Off = n.Value == "off"
	case n.Kind == yaml.ScalarNode && !isTagged(n):
		p.problem(n, fmt.Sprintf("chief: there is no %q; give it %s", n.Value, chiefWords))
	case n.Kind == yaml.MappingNode:
		p.chiefSettings(n)
	default:
		p.problem(n, "chief: give it "+chiefWords)
	}
}

// chiefSettings reads chief:'s settings: harness:, a harness name, and
// errands:, on or off.
func (p *parser) chiefSettings(n *yaml.Node) {
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		name, value := n.Content[i], n.Content[i+1]
		if seen[name.Value] {
			p.problem(name, "chief: "+name.Value+": is given twice")
			continue
		}
		seen[name.Value] = true
		switch name.Value {
		case chiefHarness:
			switch {
			case value.Kind != yaml.ScalarNode || isNull(value) || isTagged(value) || !harnessName.MatchString(value.Value):
				p.problem(value, "chief: harness: give it a harness's name, such as claude")
			default:
				p.file.Chief.Harness = value.Value
			}
		case chiefErrands:
			switch {
			case value.Kind != yaml.ScalarNode || isNull(value) || isTagged(value) || (value.Value != "on" && value.Value != "off"):
				p.problem(value, "chief: errands: give it on or off")
			default:
				p.file.Chief.Errands = value.Value == "on"
			}
		default:
			p.problem(name, fmt.Sprintf("chief: there is no setting %q: chief: has %s", name.Value, chiefSettings))
		}
	}
}
