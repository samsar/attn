package config

import (
	"fmt"
	"regexp"
	"strconv"

	"go.yaml.in/yaml/v3"

	"github.com/samsar/attn/internal/model"
)

// transcripts: says which of the transcripts Claude Code deletes attn keeps
// a copy of: keep:, whose, and max:, the most the copies take, compressed.
const (
	keepName         = "keep"
	maxName          = "max"
	keepWords        = "all, board or off (all by default)" //nolint:gosec // G101: a setting's values, not credentials
	maxWords         = "a size, such as 1GiB or 500MB (1GiB by default)"
	transcriptsWords = "transcripts: takes its settings by name (keep:, max:)"
)

var (
	sizeShape = regexp.MustCompile(`^([1-9][0-9]{0,5}) ?(MB|MiB|GB|GiB)$`)
	sizeUnits = map[string]int64{"MB": 1e6, "MiB": 1 << 20, "GB": 1e9, "GiB": 1 << 30}
)

// transcripts reads transcripts:'s settings; nothing after it is the
// default.
func (p *parser) transcripts(n *yaml.Node) {
	switch {
	case isNull(n):
		return
	case n.Kind != yaml.MappingNode:
		p.problem(n, transcriptsWords)
		return
	}
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		name, value := n.Content[i], n.Content[i+1]
		if seen[name.Value] {
			p.problem(name, "transcripts: "+name.Value+": is given twice")
			continue
		}
		seen[name.Value] = true
		switch name.Value {
		case keepName:
			if p.oneOf(value, "transcripts: keep", keepWords, model.Keep(value.Value).Known()) {
				p.file.Transcripts.Keep = model.Keep(value.Value)
			}
		case maxName:
			size, ok := parseSize(value)
			if !ok {
				p.problem(value, "transcripts: max: give it "+maxWords)
				continue
			}
			p.file.Transcripts.Max = size
		default:
			p.problem(name, fmt.Sprintf("transcripts: there is no setting %q: transcripts: has keep: and max:", name.Value))
		}
	}
}

// parseSize reads n as a size, a whole number and its unit.
func parseSize(n *yaml.Node) (int64, bool) {
	if n.Kind != yaml.ScalarNode || isTagged(n) {
		return 0, false
	}
	m := sizeShape.FindStringSubmatch(n.Value)
	if m == nil {
		return 0, false
	}
	count, err := strconv.ParseInt(m[1], 10, 64)
	return count * sizeUnits[m[2]], err == nil
}
