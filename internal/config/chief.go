package config

import (
	"fmt"
	"regexp"
	"strconv"

	"go.yaml.in/yaml/v3"

	"github.com/samsar/attn/internal/model"
)

// chief: configures the chief of staff: off stops attn starting its desk and
// its agents, on is the default, or settings by name (harness:, the harness
// it runs on; agents:, how many of its agents may be at work at once;
// starts_a_day:, how many tasks it may give in a day; review:, whether it goes
// through what you typed in all your sessions once a week). Whether a harness can
// host the desk is the daemon's call when it starts it, not the parser's, so
// a newer attn's harness name still parses.
const (
	chiefWords      = "off, on, or its settings by name (" + chiefSettings + ")"
	chiefHarness    = "harness"
	chiefAgents     = "agents"
	chiefStartsADay = "starts_a_day"
	chiefReview     = "review"
	chiefSettings   = "harness:, agents:, starts_a_day: and review:"
	// chiefErrands and chiefRotate are read, whatever they hold, and do
	// nothing: attn doctor says that they can go (Settings.Unused).
	chiefErrands = "errands"
	chiefRotate  = "rotate"
)

// harnessName is the shape of a harness name: claude, opencode.
var harnessName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// chiefCount is a count of the chief's settings: 1 to 9999.
var chiefCount = regexp.MustCompile(`^[1-9][0-9]{0,3}$`)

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

// chiefSettings reads chief:'s settings: harness:, a harness name; agents:
// and starts_a_day:, counts; review:, on or off; and those that do nothing.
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
		case chiefAgents:
			p.chiefCount(name.Value, value, model.ChiefAgents, &p.file.Chief.Agents)
		case chiefStartsADay:
			p.chiefCount(name.Value, value, model.ChiefStartsADay, &p.file.Chief.StartsADay)
		case chiefReview:
			if value.Kind != yaml.ScalarNode || isTagged(value) || value.Value != "on" && value.Value != "off" {
				p.problem(value, "chief: review: give it on or off")
				continue
			}
			p.file.Chief.NoReview = value.Value == "off"
		case chiefErrands, chiefRotate:
			p.file.Unused = append(p.file.Unused, "chief: "+name.Value+":")
		default:
			p.problem(name, fmt.Sprintf("chief: there is no setting %q: chief: has %s", name.Value, chiefSettings))
		}
	}
}

// chiefCount reads value, a count of the chief's setting name, into n; usual
// is its default.
func (p *parser) chiefCount(name string, value *yaml.Node, usual int, n *int) {
	if value.Kind != yaml.ScalarNode || isTagged(value) || !chiefCount.MatchString(value.Value) {
		p.problem(value, fmt.Sprintf("chief: %s: give it a whole number, 1 or more, such as %d", name, usual))
		return
	}
	*n, _ = strconv.Atoi(value.Value) // the pattern matched digits
}
