package config

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/samsar/attn/internal/model"
)

// hostsSetting lists hosts by name, each with how attn reaches its node.
const hostsSetting = "hosts"

// A host's way in: execKey gives the command whose stdin and stdout reach
// attn node dial-stdio on the host; sshKey, the destination ssh reaches it
// at, where attn puts itself.
const (
	execKey = "exec"
	sshKey  = "ssh"
)

// hostName is the shape of a host name, and destination of an ssh
// destination attn passes to ssh: an alias, user@host, or
// ssh://user@host:port, never an option.
var (
	hostName    = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
	destination = regexp.MustCompile(`^[A-Za-z0-9._@:\[\]/-]{1,255}$`)
)

// Host is a host config.yaml names, reached either by running Exec exactly
// as given, which must run attn node dial-stdio at the far end, or by ssh
// at SSH, where attn puts itself.
type Host struct {
	Name string
	Exec []string
	SSH  string
}

// ValidHostName reports whether name is one hosts: takes: lower-case
// letters, digits and -, at most 32, and not local.
func ValidHostName(name string) bool { return hostName.MatchString(name) && name != model.HostLocal }

// ValidDestination reports whether dest is an ssh destination attn takes:
// letters, digits and ._-@:[]/, not beginning with -, at most 255.
func ValidDestination(dest string) bool {
	return destination.MatchString(dest) && !strings.HasPrefix(dest, "-")
}

// same reports whether a and b are the same host, reached the same way.
func (a Host) same(b Host) bool {
	return a.Name == b.Name && a.SSH == b.SSH && slices.Equal(a.Exec, b.Exec)
}

// ReadHosts returns the hosts config.yaml at path names, as the daemon
// reads them at startup, plus every problem with the file. unread is set
// to the first problem inside hosts: when that section can't be read (bad
// YAML, a non-mapping top level, a problem in hosts:), in which case no
// hosts are returned; problems elsewhere leave hosts read, since a
// mistyped key mustn't end every host's agents.
func ReadHosts(path string) (hosts []Host, unread *model.ConfigProblem, problems []model.ConfigProblem) {
	f, problem := readConfig(path)
	if problem != nil {
		return nil, problem, []model.ConfigProblem{*problem}
	}
	p := parse(f.Data)
	if p.hostsBad != nil {
		return nil, p.hostsBad, p.problems
	}
	return p.file.Hosts, nil, p.problems
}

// hosts parses the hosts: mapping of host names to how attn reaches them.
// An empty hosts: names none; one bad host leaves them all out, as a bad
// file leaves its other settings.
func (p *parser) hosts(n *yaml.Node) {
	switch {
	case isNull(n):
		return
	case n.Kind != yaml.MappingNode:
		p.problem(n, "hosts: names each host with how attn reaches it, such as box: {ssh: dev@box}")
		p.unread(&p.hostsBad, len(p.problems)-1)
		return
	}
	before := len(p.problems)
	var hosts []Host
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		name, value := n.Content[i], n.Content[i+1]
		if !p.hostName(name, seen) {
			continue
		}
		if h, ok := p.host(name.Value, name, value); ok {
			hosts = append(hosts, h)
		}
	}
	if len(p.problems) > before {
		p.unread(&p.hostsBad, before)
		return
	}
	p.file.Hosts = hosts
}

// hostName reports whether n is a valid host name not seen before.
func (p *parser) hostName(n *yaml.Node, seen map[string]bool) bool {
	switch {
	case n.Kind != yaml.ScalarNode || isNull(n) || isTagged(n):
		p.problem(n, "hosts: a host's name is a word of lower-case letters, digits and -, such as box")
	case n.Value == model.HostLocal:
		p.problem(n, "hosts: local is this Mac's name in attn; give the host another")
	case !hostName.MatchString(n.Value):
		p.problem(n, fmt.Sprintf("hosts: %q isn't a host's name: lower-case letters, digits and -, at most 32", n.Value))
	case seen[n.Value]:
		p.problem(n, "hosts: "+n.Value+" is given twice")
	default:
		seen[n.Value] = true
		return true
	}
	return false
}

// giveIt says what a host needs: one way in.
const giveIt = ": give it ssh:, where ssh reaches it, or exec:, the command that reaches attn node dial-stdio there"

// host returns host's way in, its exec: or its ssh:, exactly one; name is
// the host's name node.
func (p *parser) host(host string, name, value *yaml.Node) (Host, bool) {
	if value.Kind != yaml.MappingNode {
		p.problem(value, host+giveIt)
		return Host{}, false
	}
	h := Host{Name: host}
	seen := map[string]bool{}
	ok := true
	for i := 0; i+1 < len(value.Content); i += 2 {
		key, v := value.Content[i], value.Content[i+1]
		switch {
		case key.Value != execKey && key.Value != sshKey:
			p.problem(key, fmt.Sprintf("%s: there is no %q; a host has ssh: or exec:", host, key.Value))
			ok = false
		case seen[key.Value]:
			p.problem(key, host+": "+key.Value+": is given twice")
			ok = false
		case seen[execKey] || seen[sshKey]:
			p.problem(key, host+": give it ssh: or exec:, not both")
			ok = false
		case key.Value == execKey:
			h.Exec = p.argv(host, v)
			ok = ok && h.Exec != nil
		default:
			h.SSH = p.destination(host, v)
			ok = ok && h.SSH != ""
		}
		seen[key.Value] = true
	}
	if !seen[execKey] && !seen[sshKey] {
		p.problem(name, host+giveIt)
		return Host{}, false
	}
	return h, ok
}

// destination parses a host's ssh:.
func (p *parser) destination(host string, n *yaml.Node) string {
	switch {
	case n.Kind != yaml.ScalarNode || isNull(n) || isTagged(n) || n.Value == "":
		p.problem(n, host+": ssh: give it a destination as ssh takes it, such as dev@box")
	case !ValidDestination(n.Value):
		p.problem(n, fmt.Sprintf("%s: ssh: %q isn't a destination attn passes to ssh: letters, digits and ._-@:[]/, not beginning with -, at most 255", host, n.Value))
	default:
		return n.Value
	}
	return ""
}

// argv parses a host's exec: as a list of words, the first an absolute
// path or a command name the daemon finds on its PATH.
func (p *parser) argv(host string, n *yaml.Node) []string {
	if n.Kind != yaml.SequenceNode || len(n.Content) == 0 {
		p.problem(n, host+": exec: give it the command as a list, such as [ssh, box, attn, node, dial-stdio]")
		return nil
	}
	argv := make([]string, 0, len(n.Content))
	for _, word := range n.Content {
		if word.Kind != yaml.ScalarNode || isNull(word) || isTagged(word) || word.Value == "" {
			p.problem(word, host+": exec: each of its words is text")
			return nil
		}
		argv = append(argv, word.Value)
	}
	if first := argv[0]; !filepath.IsAbs(first) && strings.ContainsRune(first, '/') {
		p.problem(n.Content[0], fmt.Sprintf("%s: exec: %q is neither an absolute path nor a command the daemon finds on its PATH", host, first))
		return nil
	}
	return argv
}
