package exe

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"

	"github.com/samsar/attn/internal/provider"
)

// option is one of new's options attn passes: the flag it becomes, given
// a value check passes.
type option struct {
	flag  string
	check func(string) bool
	// bare passes the flag alone for a true value; words say what it means
	// to one offered it.
	bare  bool
	words string
}

var (
	imageName = regexp.MustCompile(`^[A-Za-z0-9._/:@-]{1,200}$`)
	size      = regexp.MustCompile(`^[0-9]{1,5}(M|G|MB|GB|MiB|GiB)$`)
)

// options are the ones attn passes to new, by name.
var options = map[string]option{
	"standalone": {flag: "--standalone", check: func(v string) bool { return v == "true" }, bare: true,
		words: "billed by the second while it runs, not for CPU and memory while paused; your plan must allow it"},
	"image": {flag: "--image", check: imageName.MatchString},
	"cpu": {flag: "--cpu", check: func(v string) bool {
		n, err := strconv.Atoi(v)
		return err == nil && n >= 1 && n <= 32 && strconv.Itoa(n) == v
	}},
	"memory": {flag: "--memory", check: size.MatchString},
	"disk":   {flag: "--disk", check: size.MatchString},
	"egress": {flag: "--egress", check: func(v string) bool { return v == "all" || v == "integrations" }},
}

// Options are new's flags a person may turn on; the options that take a
// value stay --option's.
func (*Exe) Options() []provider.Option {
	var flags []provider.Option
	for _, name := range slices.Sorted(maps.Keys(options)) {
		if o := options[name]; o.bare {
			flags = append(flags, provider.Option{Name: name, Kind: provider.OptionFlag, Words: o.words})
		}
	}
	return flags
}

// refusedOptions are new's options attn never passes: each can carry a
// credential or run code attn didn't write, and none is needed to put
// attn there.
var refusedOptions = []string{"setup-script", "env", "prompt", "integration", "registry-auth", "comment", "pool"}

// newOptions are spec's options as new's flags, in the order of their
// names, or why one is refused.
func newOptions(spec map[string]string) ([]string, error) {
	flags := make([]string, 0, len(spec))
	for _, name := range slices.Sorted(maps.Keys(spec)) {
		value := spec[name]
		o, ok := options[name]
		switch {
		case slices.Contains(refusedOptions, name):
			return nil, &provider.Error{Type: provider.Refused,
				Why: "attn doesn't pass " + name + " to exe: it can carry a credential or run code attn didn't write"}
		case !ok:
			return nil, &provider.Error{Type: provider.Refused,
				Why: fmt.Sprintf("exe takes no option %q from attn: standalone, image, cpu, memory, disk or egress", name)}
		case !o.check(value):
			return nil, &provider.Error{Type: provider.Refused, Why: "exe takes no such " + name + " from attn"}
		case o.bare:
			flags = append(flags, o.flag)
		default:
			flags = append(flags, o.flag+"="+value)
		}
	}
	return flags, nil
}
