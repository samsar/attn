package config

import (
	"fmt"
	"regexp"

	"go.yaml.in/yaml/v3"
)

// chief: configures the chief of staff: off stops attn starting its desk,
// on is the default, or settings by name (harness:, the harness it runs
// on). Whether a harness can host it is the daemon's call when it starts
// the desk, not the parser's, so a newer attn's harness name still parses.
const (
	chiefWords    = "off, on, or its settings by name (harness:)"
	chiefHarness  = "harness"
	chiefSettings = "harness:"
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

// chiefSettings reads chief:'s settings: harness:, a harness name.
func (p *parser) chiefSettings(n *yaml.Node) {
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		name, value := n.Content[i], n.Content[i+1]
		switch {
		case name.Value != chiefHarness:
			p.problem(name, fmt.Sprintf("chief: there is no setting %q: chief: has %s", name.Value, chiefSettings))
		case seen[name.Value]:
			p.problem(name, "chief: "+name.Value+": is given twice")
		case value.Kind != yaml.ScalarNode || isNull(value) || isTagged(value) || !harnessName.MatchString(value.Value):
			p.problem(value, "chief: harness: give it a harness's name, such as claude")
		default:
			p.file.Chief.Harness = value.Value
		}
		seen[name.Value] = true
	}
}
