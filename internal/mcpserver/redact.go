package mcpserver

import (
	"cmp"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// The doctor tool's answers go to a model's provider, so they hold no
// host's ssh destination, in whatever words stand around it, nor what the
// words in a host's why name of it (ssh's own, or those of a ProxyCommand
// it ran: the host dialed, the address an alias resolved to, the login
// tried), and they read the person's home and each host's as ~.

// anAddress stands for an address left out.
const anAddress = "<an address>"

// scrubber writes a string as the doctor tool answers it: cleaned, homes
// as ~, each host's ssh destination named by its host wherever it stands,
// and the addresses words name hidden, whole or cut short.
type scrubber struct {
	home  string
	hosts []model.Host
}

// scrub takes the homes first, so a login in a home's path goes with it;
// then each host's destination, whatever its wording, case or quoting;
// then what the words around a name say it is, for a host attn knows by
// an alias alone, whose real name it never sees.
func (s scrubber) scrub(text string) string {
	text = tilde(clean(text), s.home)
	names := make([]string, 0, len(s.hosts))
	for _, h := range s.hosts {
		text = tilde(text, h.Home)
		names = append(names, h.Name)
	}
	for _, h := range s.hosts {
		text = hideDestination(text, h, names)
	}
	return hideAddresses(text)
}

// tilde is text with home written as ~, also where text was cut short
// inside it.
func tilde(text, home string) string {
	if home == "" {
		return text
	}
	return replaceCut(textutil.Tilde(text, home), "~", func(w string) bool { return strings.HasPrefix(home, w) })
}

// hideDestination is text with h's ssh destination named by its host
// wherever it stands alone, in any case, as written, without its scheme
// or port, or as its host alone; its user alone where loginUser says so;
// and either cut short.
func hideDestination(text string, h model.Host, names []string) string {
	named := "<" + h.Name + "'s ssh destination>"
	forms := destinations(h.SSH, names)
	for _, f := range forms {
		text = replaceName(text, f, named, true)
	}
	text = replaceCut(text, named, func(w string) bool {
		w = asciiLower(w)
		return slices.ContainsFunc(forms, func(f string) bool { return strings.HasPrefix(asciiLower(f), w) })
	})
	user := loginUser(h.SSH, names)
	if user == "" {
		return text
	}
	named = "<" + h.Name + "'s ssh user>"
	return replaceCut(replaceName(text, user, named, false), named, func(w string) bool { return strings.HasPrefix(user, w) })
}

// destinations are the ways ssh destination dest is written: whole
// (ssh://dev@box:2222), without its scheme, without its port, and its host
// alone, longest first. A host's name is none of them: names are said
// anyway.
func destinations(dest string, names []string) []string {
	if dest == "" {
		return nil
	}
	rest := strings.TrimPrefix(dest, "ssh://")
	login := withoutPort(rest)
	host := strings.TrimSuffix(strings.TrimPrefix(login[strings.LastIndexByte(login, '@')+1:], "["), "]")
	forms := []string{dest, rest, login, host}
	slices.SortFunc(forms, func(a, b string) int { return cmp.Or(cmp.Compare(len(b), len(a)), strings.Compare(a, b)) })
	return slices.DeleteFunc(slices.Compact(forms), func(f string) bool { return f == "" || slices.Contains(names, f) })
}

// commonLogins are logins that name no person, most of them words a
// finding says anyway (root, git, dev of /dev, node, host, user): hiding
// one alone would cut those words out of an answer and hide no one.
var commonLogins = []string{
	"admin", "administrator", "alpine", "arch", "attn", "azureuser", "centos", "claude", "cloud-user", "core",
	"debian", "deploy", "dev", "docker", "ec2-user", "fedora", "git", "guest", "host", "nixos", "node", "opc",
	"ops", "root", "runner", "ssh", "test", "tmux", "ubuntu", "user", "vagrant",
}

// loginUser is ssh destination dest's user where it is worth hiding
// alone, apart from its host: three characters or more, none of
// commonLogins and no host's name, so a person's own login (jdoe) goes
// and the words a finding says stay; "" otherwise. It is matched in its
// case, as a login is.
func loginUser(dest string, names []string) string {
	user, _, ok := strings.CutLast(strings.TrimPrefix(dest, "ssh://"), "@")
	if !ok || len(user) < 3 || slices.Contains(commonLogins, asciiLower(user)) || slices.Contains(names, user) {
		return ""
	}
	return user
}

// withoutPort is login (user@host:port) without its port: user@[::1]:22
// is user@[::1], and a bare IPv6 address keeps its colons.
func withoutPort(login string) string {
	at := strings.LastIndexByte(login, '@') + 1
	host := login[at:]
	if i := strings.LastIndexByte(host, ']'); i >= 0 {
		return login[:at+i+1]
	}
	if strings.Count(host, ":") == 1 {
		return login[:at+strings.IndexByte(host, ':')]
	}
	return login
}

// standIn is what the scrubber writes in a name's place.
var standIn = regexp.MustCompile(`<[a-z0-9-]+'s ssh (?:destination|user)>|` + regexp.QuoteMeta(anAddress))

// replaceName is s with each name that stands alone replaced by with, in
// any case where fold says so, never inside a stand-in written before.
func replaceName(s, name, with string, fold bool) string {
	if name == "" {
		return s
	}
	dotted := strings.Contains(name, ".")
	var b strings.Builder
	last := 0
	for _, loc := range standIn.FindAllStringIndex(s, -1) {
		b.WriteString(replaceWhole(s[last:loc[0]], name, with, fold, dotted))
		b.WriteString(s[loc[0]:loc[1]])
		last = loc[1]
	}
	b.WriteString(replaceWhole(s[last:], name, with, fold, dotted))
	return b.String()
}

// replaceWhole is s with each old that stands alone replaced by with, its
// case folded where fold says so: not inside a longer word, name or
// address, though a port may follow it (box:22), and a dotted name may
// stand inside a longer dotted one (bastion.vm.example.com), which still
// names it.
func replaceWhole(s, old, with string, fold, dotted bool) string {
	find := s
	if fold {
		find, old = asciiLower(s), asciiLower(old)
	}
	var b strings.Builder
	done, from := 0, 0
	for {
		j := strings.Index(find[from:], old)
		if j < 0 {
			b.WriteString(s[done:])
			return b.String()
		}
		i, end := from+j, from+j+len(old)
		if standsAlone(s, i, end, dotted) {
			b.WriteString(s[done:i] + with)
			done, from = end, end
		} else {
			from = i + 1
		}
	}
}

// standsAlone reports whether s[i:end] is a name of its own: no name or
// address goes on before or after it, but for a port, or for more of a
// dotted name around a dotted one.
func standsAlone(s string, i, end int, dotted bool) bool {
	if i > 0 && (nameByte(s[i-1]) || (s[i-1] == '.' && !dotted)) {
		return false
	}
	switch {
	case end == len(s):
		return true
	case s[end] == ':' && end+1 < len(s) && s[end+1] >= '0' && s[end+1] <= '9':
		return true
	case s[end] == '.' && dotted:
		return true
	case s[end] == '.' || s[end] == ':':
		return end+1 == len(s) || !nameByte(s[end+1])
	}
	return !nameByte(s[end])
}

// nameByte reports whether c can be part of a host's name or address.
func nameByte(c byte) bool {
	return c == '@' || c == '_' || c == '-' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

// asciiLower is s with its ASCII letters in lower case, as host names
// compare, keeping its length.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// cutWord is a word cut short, as textutil.Clean cuts one: what stands
// before its "…", back to a space, a quote or a bracket.
var cutWord = regexp.MustCompile(`[^\s'"()<>]+…`)

// replaceCut replaces each word cut short that hides says is, as far as it
// goes, one to hide, keeping its "…".
func replaceCut(text, with string, hides func(string) bool) string {
	return cutWord.ReplaceAllStringFunc(text, func(m string) string {
		if hides(strings.TrimSuffix(m, "…")) {
			return with + "…"
		}
		return m
	})
}

// nameAfter is the words before a host or login they name, and the name,
// quoted or a word. ssh's: "connect to host box port 22", "Could not
// resolve hostname box", "Host key for box has changed", "Connection
// closed by authenticating user dev 10.0.0.1 port 22", and, at a higher
// LogLevel, "Authenticated to box ([10.0.0.1]:22)". A ProxyCommand's: nc's
// `getaddrinfo for host "box" port 22` and "Connection to box 22 port",
// ncat's `Could not resolve hostname "box"`, socat's
// `getaddrinfo("box", "22", …)`.
var nameAfter = regexp.MustCompile(`(connect to host |resolve host(?:name)?:? |Connection (?:closed|reset) by(?: (?:authenticating|invalid) user)? |Connection to |[Dd]isconnect(?:ed)? from |negotiate with |[Hh]ost key for |is known for |authenticity of host |[Pp]ermanently added |Timeout, server |Authenticated to |Connecting to |getaddrinfo for host |getaddrinfo\()("[^"]*"|'[^']*'|['"]?[^\s'"]+)`)

// portAfter is a name a port follows, as nc says it: "connect to box port
// 22 (tcp) failed".
var portAfter = regexp.MustCompile(`(connect to )([^\s'"]+)( port \d)`)

// resolverAfter is a name a resolver's error follows: "box.lan: Name or
// service not known", socat's "box.lan:22: …", Go's "lookup box.lan: no
// such host", traditional nc's "box: forward host lookup failed".
var resolverAfter = regexp.MustCompile(`([^\s'"()<>\[\],;=:]+)((?::\d+)?: (?:forward host lookup failed|Name or service not known|nodename nor servname provided|Temporary failure in name resolution|No address associated with hostname|[Nn]o such host|Unknown host))`)

// notNamed are words where a name could stand: "Connection closed by
// remote host", "reset by peer", "closed by UNKNOWN port 65535", socat's
// "getaddrinfo(NULL, …)".
var notNamed = []string{"remote", "peer", "UNKNOWN", "NULL"}

// word is a word that may be an address: what stands between spaces,
// quotes, parentheses and the punctuation around a name.
var word = regexp.MustCompile(`[^\s'"(),;=<>]+`)

// hideAddresses hides what words name of a host (the name it was given or
// resolved, its address, the login tried), and every word that is an IP
// address or a login (user@host), whole or cut short.
func hideAddresses(text string) string {
	text = nameAfter.ReplaceAllStringFunc(text, func(m string) string {
		sub := nameAfter.FindStringSubmatch(m)
		return sub[1] + hideName(sub[2])
	})
	text = portAfter.ReplaceAllStringFunc(text, func(m string) string {
		sub := portAfter.FindStringSubmatch(m)
		return sub[1] + hideName(sub[2]) + sub[3]
	})
	// A word with no dot before a resolver's error is as often a tool's
	// own (connect failed: Name or service not known) as a name;
	// traditional nc's alone always puts a name there.
	text = resolverAfter.ReplaceAllStringFunc(text, func(m string) string {
		sub := resolverAfter.FindStringSubmatch(m)
		if !strings.Contains(sub[1], ".") && !strings.HasPrefix(sub[2], ": forward") {
			return m
		}
		return hideName(sub[1]) + sub[2]
	})
	text = word.ReplaceAllStringFunc(text, hideWord)
	return replaceCut(text, anAddress, func(w string) bool { return strings.ContainsAny(w, ".:@") && !strings.Contains(w, "/") })
}

// hideName hides a name words give, keeping its quotes and the
// punctuation that ends its clause; a name already left out stays.
func hideName(name string) string {
	bare := strings.TrimRight(strings.Trim(name, `'"`), ".,:;…")
	switch {
	case bare == "" || strings.HasPrefix(bare, "<") || slices.Contains(notNamed, bare):
		return name
	case len(name) > 1 && (name[0] == '\'' || name[0] == '"') && name[len(name)-1] == name[0]:
		return name[:1] + anAddress + name[:1]
	}
	quote := ""
	if name[0] == '\'' || name[0] == '"' {
		quote, name = name[:1], name[1:]
	}
	return quote + anAddress + name[len(strings.TrimRight(name, ".,:;…")):]
}

// hideWord hides w where it is an address, keeping the punctuation after
// it.
func hideWord(w string) string {
	for _, a := range []string{strings.TrimRight(w, ".:…"), w} {
		if isAddress(a) {
			return anAddress + w[len(a):]
		}
	}
	return w
}

// isAddress reports whether w is an IP address, with or without a port
// ([::1]:22, and [10.0.0.1]:22 as ssh writes one), or a login, user@host.
func isAddress(w string) bool {
	if i := strings.IndexByte(w, '@'); i > 0 && i < len(w)-1 {
		return true
	}
	if host, _, err := net.SplitHostPort(w); err == nil {
		w = host
	}
	_, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(w, "["), "]"))
	return err == nil
}
