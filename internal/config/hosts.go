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
// at, where attn puts itself; providerKey and machineKey, a provider and its
// name for the machine, beside which ssh: may stand to override the
// provider's destination. idleKey is a provider host's idle policy.
const (
	execKey     = "exec"
	sshKey      = "ssh"
	providerKey = "provider"
	machineKey  = "machine"
	idleKey     = "idle"
)

// hostKeys are the keys a host takes.
var hostKeys = []string{execKey, sshKey, providerKey, machineKey, idleKey}

// hostName is the shape of a host name, and destination of an ssh
// destination attn passes to ssh: an alias, user@host, or
// ssh://user@host:port, never an option.
var (
	hostName    = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
	destination = regexp.MustCompile(`^[A-Za-z0-9._+@:\[\]/-]{1,255}$`)
)

// Host is a host config.yaml names, reached by running Exec exactly as
// given, which must run attn node dial-stdio at the far end, by ssh at SSH,
// where attn puts itself, or as Provider says it reaches its machine
// Machine. On a provider host, SSH overrides the provider's destination,
// and Idle is what attn may do with the machine once nothing runs there.
type Host struct {
	Name     string
	Exec     []string
	SSH      string
	Provider string
	Machine  string
	Idle     Idle
}

// ValidHostName reports whether name is one hosts: takes: lower-case
// letters, digits and -, at most 32, and not local.
func ValidHostName(name string) bool { return hostName.MatchString(name) && name != model.HostLocal }

// ValidDestination reports whether dest is an ssh destination attn takes:
// letters, digits and ._-+@:[]/, not beginning with -, at most 255.
func ValidDestination(dest string) bool {
	return destination.MatchString(dest) && !strings.HasPrefix(dest, "-")
}

// DestinationHost is the host of dest, an ssh destination, as you reach it:
// dest without its user, nor the ssh:// of one written so.
func DestinationHost(dest string) string {
	dest = strings.TrimPrefix(dest, "ssh://")
	return strings.TrimSuffix(dest[strings.LastIndex(dest, "@")+1:], "/")
}

// same reports whether a and b are the same host, reached the same way.
func (a Host) same(b Host) bool {
	return a.Name == b.Name && a.SSH == b.SSH && slices.Equal(a.Exec, b.Exec) && a.Provider == b.Provider && a.Machine == b.Machine &&
		a.Idle == b.Idle
}

// Startup is config.yaml as the daemon takes it as it starts, its hosts:
// and its providers: from one read of the file, so the two can't come
// from two versions of it.
type Startup struct {
	// Hosts are the hosts it names, none where Unread is set: the first
	// problem inside hosts: when that section can't be read (bad YAML, a
	// non-mapping top level, a problem in hosts:). Problems elsewhere leave
	// hosts read, since a mistyped key mustn't end every host's agents.
	Hosts  []Host
	Unread *model.ConfigProblem
	// Problems are every problem with the file.
	Problems []model.ConfigProblem
	// Providers is providers:, failing safe: HandsOff is true unless the
	// file reads and providers: says false with no problem of its own.
	Providers Providers
}

// ReadStartup reads config.yaml at path once, as the daemon starts.
func ReadStartup(path string) Startup {
	f, problem := readConfig(path)
	if problem != nil {
		return Startup{Unread: problem, Problems: []model.ConfigProblem{*problem}, Providers: Providers{HandsOff: true}}
	}
	p := parse(f.Data)
	s := Startup{Hosts: p.file.Hosts, Problems: p.problems, Providers: p.file.Providers}
	if p.hostsBad != nil {
		s.Hosts, s.Unread = nil, p.hostsBad
	}
	if p.providersBad != nil {
		s.Providers = Providers{HandsOff: true}
	}
	return s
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
	machines := map[providerMachine]string{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		name, value := n.Content[i], n.Content[i+1]
		if !p.hostName(name, seen) {
			continue
		}
		if h, ok := p.host(name.Value, name, value, machines); ok {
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
		p.problem(n, "hosts: local is this machine's name in attn; give the host another")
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

// providerMachine is a machine as hosts: names it: by its provider, and
// the provider's name for it.
type providerMachine struct{ provider, machine string }

// host returns host's way in: its exec:, its ssh:, or its provider: and
// machine:, beside which ssh: may stand; and a provider host's idle:, keep
// unless given. name is the host's name node; machines holds the host that
// names each machine so far, as a machine is one host's.
func (p *parser) host(host string, name, value *yaml.Node, machines map[providerMachine]string) (Host, bool) {
	if value.Kind != yaml.MappingNode {
		p.problem(value, host+giveIt)
		return Host{}, false
	}
	h := Host{Name: host}
	given := map[string]*yaml.Node{} // each host key given, by name: its first value
	ok := true
	for i := 0; i+1 < len(value.Content); i += 2 {
		key, v := value.Content[i], value.Content[i+1]
		took := p.hostKey(host, key, given)
		if slices.Contains(hostKeys, key.Value) && given[key.Value] == nil {
			given[key.Value] = v
		}
		if !took {
			ok = false
			continue
		}
		switch key.Value {
		case execKey:
			h.Exec = p.argv(host, v)
			ok = ok && h.Exec != nil
		case sshKey:
			h.SSH = p.destination(host, v)
			ok = ok && h.SSH != ""
		case providerKey:
			h.Provider = p.provider(host, v)
			ok = ok && h.Provider != ""
		case machineKey:
			h.Machine = p.machine(host, v)
			ok = ok && h.Machine != ""
		case idleKey:
			// Read once the host is known to be a provider's.
		}
	}
	if given[execKey] == nil && given[sshKey] == nil && given[providerKey] == nil && given[machineKey] == nil {
		p.problem(name, host+giveIt)
		return Host{}, false
	}
	return h, p.providerHost(&h, given, machines) && ok
}

// hostKey reports whether key is one host takes, once, and with the keys
// given before it, recording a problem otherwise.
func (p *parser) hostKey(host string, key *yaml.Node, given map[string]*yaml.Node) bool {
	switch k := key.Value; {
	case !slices.Contains(hostKeys, k):
		p.problem(key, fmt.Sprintf("%s: there is no %q; a host has ssh: or exec:", host, k))
	case given[k] != nil:
		p.problem(key, host+": "+k+": is given twice")
	case (k == execKey && given[sshKey] != nil) || (k == sshKey && given[execKey] != nil):
		p.problem(key, host+": give it ssh: or exec:, not both")
	case (k == execKey && given[providerKey] != nil) || (k == providerKey && given[execKey] != nil):
		p.problem(key, host+": give it exec: or provider:, not both")
	default:
		return true
	}
	return false
}

// providerHost checks what h, its keys given, needs as a provider's host:
// provider: and machine: together, idle: on none but such a host, and a
// machine no other host names. It reads idle:, keep by default, and
// reports whether all is well.
func (p *parser) providerHost(h *Host, given map[string]*yaml.Node, machines map[providerMachine]string) bool {
	switch {
	case given[providerKey] != nil && given[machineKey] == nil:
		if h.Provider != "" {
			p.problem(given[providerKey], h.Name+": provider: give it machine: too, the provider's name for the machine")
		}
		return false
	case given[machineKey] != nil && given[providerKey] == nil:
		p.problem(given[machineKey], h.Name+": machine: names a provider's machine; give it provider: too")
		return false
	case given[providerKey] == nil:
		if given[idleKey] != nil {
			p.problem(given[idleKey], h.Name+": idle: is for a provider's machine, given with provider: and machine:")
			return false
		}
		return true
	}
	ok := true
	h.Idle = Idle{Policy: IdleKeep}
	if n := given[idleKey]; n != nil {
		h.Idle, ok = p.idle(h.Name, n)
	}
	if h.Provider == "" || h.Machine == "" {
		return false
	}
	m := providerMachine{h.Provider, h.Machine}
	if other, taken := machines[m]; taken {
		p.problem(given[machineKey], fmt.Sprintf("%s: machine: %s's machine %s is %s's already; a machine is one host's", h.Name, h.Provider, h.Machine, other))
		return false
	}
	machines[m] = h.Name
	return ok
}

// destination parses a host's ssh:.
func (p *parser) destination(host string, n *yaml.Node) string {
	switch {
	case n.Kind != yaml.ScalarNode || isNull(n) || isTagged(n) || n.Value == "":
		p.problem(n, host+": ssh: give it a destination as ssh takes it, such as dev@box")
	case !ValidDestination(n.Value):
		p.problem(n, fmt.Sprintf("%s: ssh: %q isn't a destination attn passes to ssh: letters, digits and ._-+@:[]/, not beginning with -, at most 255", host, n.Value))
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
