package config

import (
	"fmt"
	"regexp"

	"go.yaml.in/yaml/v3"

	"github.com/samsar/attn/internal/model"
)

// chief: configures the chief of staff: off stops attn starting its desk,
// on is the default, or settings by name (harness:, the harness it runs
// on; errands:, which of its errands run; rotate:, when its desk changes
// shift). The errands are off unless errands: says otherwise, since each
// sends a packet of text to the provider: on runs every kind, or name
// them (cards, memory, or a list of both). Whether a harness can host the
// desk is the daemon's call when it starts it, not the parser's, so a
// newer attn's harness name still parses.
const (
	chiefWords    = "off, on, or its settings by name (harness:, errands:, rotate:)"
	chiefHarness  = "harness"
	chiefErrands  = "errands"
	chiefRotate   = "rotate"
	chiefSettings = "harness:, errands:, rotate:"
	errandsWords  = "give it off, on, cards, memory, or a list of them ([cards, memory])"
	rotateWords   = "give it daily, context or never"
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
			if kinds, ok := p.errandKinds(value); ok {
				p.file.Chief.Errands = kinds
			}
		case chiefRotate:
			switch r := model.Rotate(value.Value); {
			case value.Kind != yaml.ScalarNode || isNull(value) || isTagged(value) ||
				(r != model.RotateDaily && r != model.RotateContext && r != model.RotateNever):
				p.problem(value, "chief: rotate: "+rotateWords)
			default:
				p.file.Chief.Rotate = r
			}
		default:
			p.problem(name, fmt.Sprintf("chief: there is no setting %q: chief: has %s", name.Value, chiefSettings))
		}
	}
}

// errandKinds reads errands:: off, on, a kind, or a list of kinds. It
// reports false, with a problem, for anything else.
func (p *parser) errandKinds(n *yaml.Node) (model.ErrandKinds, bool) {
	var kinds model.ErrandKinds
	words := []*yaml.Node{n}
	switch {
	case n.Kind == yaml.ScalarNode && !isNull(n) && !isTagged(n) && n.Value == "off":
		return kinds, true
	case n.Kind == yaml.ScalarNode && !isNull(n) && !isTagged(n) && n.Value == "on":
		return model.AllErrands, true
	case n.Kind == yaml.SequenceNode && len(n.Content) > 0:
		words = n.Content
	case n.Kind != yaml.ScalarNode || isNull(n) || isTagged(n):
		p.problem(n, "chief: errands: "+errandsWords)
		return kinds, false
	}
	for _, w := range words {
		switch {
		case w.Kind == yaml.ScalarNode && !isTagged(w) && w.Value == "cards":
			kinds.Cards = true
		case w.Kind == yaml.ScalarNode && !isTagged(w) && w.Value == "memory":
			kinds.Memory = true
		default:
			p.problem(w, "chief: errands: "+errandsWords)
			return model.ErrandKinds{}, false
		}
	}
	return kinds, true
}
