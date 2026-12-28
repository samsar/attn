package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
)

// Parse reads hosts:, each host's name and exec:, reporting every problem
// at its line and column; one bad host leaves them all out.
func TestParseHosts(t *testing.T) {
	tests := []struct {
		name, file string
		hosts      []Host
		errs       []string // "line:column: message"
	}{
		{name: "none", file: "theme: dark\n"},
		{name: "hosts with nothing", file: "hosts:\n"},
		{name: "two hosts", file: "hosts:\n  box:   # the Linux box\n    exec: [/usr/local/bin/docker, exec, -i, attn-box, /opt/attn/attn, node, dial-stdio]\n" +
			"  dev-2:\n    exec:\n      - ssh\n      - dev-2\n      - attn node dial-stdio\n",
			hosts: []Host{
				{Name: "box", Exec: []string{"/usr/local/bin/docker", "exec", "-i", "attn-box", "/opt/attn/attn", "node", "dial-stdio"}},
				{Name: "dev-2", Exec: []string{"ssh", "dev-2", "attn node dial-stdio"}},
			}},
		{name: "beside the other settings", file: "keys:\n  archived: A\nhosts:\n  box: {exec: [ssh, box]}\nmouse: on\n",
			hosts: []Host{{Name: "box", Exec: []string{"ssh", "box"}}}},
		{name: "not a mapping", file: "hosts: [box]\n",
			errs: []string{"1:8: hosts: names each host with how attn reaches it, such as box: {ssh: dev@box}"}},
		{name: "local", file: "hosts:\n  local:\n    exec: [ssh, mac]\n", errs: []string{"2:3: hosts: local is this machine's name in attn; give the host another"}},
		{name: "capitals", file: "hosts:\n  Box:\n    exec: [ssh, box]\n",
			errs: []string{`2:3: hosts: "Box" isn't a host's name: lower-case letters, digits and -, at most 32`}},
		{name: "too long", file: "hosts:\n  " + fmt.Sprintf("%033d", 0) + ":\n    exec: [ssh, box]\n",
			errs: []string{`2:3: hosts: "` + fmt.Sprintf("%033d", 0) + `" isn't a host's name: lower-case letters, digits and -, at most 32`}},
		{name: "a name that is a list", file: "hosts:\n  [box]: {exec: [ssh]}\n",
			errs: []string{"2:3: hosts: a host's name is a word of lower-case letters, digits and -, such as box"}},
		{name: "twice", file: "hosts:\n  box: {exec: [ssh, box]}\n  box: {exec: [ssh, box2]}\n", errs: []string{"3:3: hosts: box is given twice"}},
		{name: "a host that is a list", file: "hosts:\n  box: [ssh, box]\n", errs: []string{"2:8: box" + giveIt}},
		{name: "no way in", file: "hosts:\n  box: {}\n", errs: []string{"2:3: box" + giveIt}},
		{name: "another kind", file: "hosts:\n  box:\n    docker: box\n",
			errs: []string{`3:5: box: there is no "docker"; a host has ssh: or exec:`, "2:3: box" + giveIt}},
		{name: "exec twice", file: "hosts:\n  box:\n    exec: [ssh, box]\n    exec: [ssh, box2]\n", errs: []string{"4:5: box: exec: is given twice"}},
		{name: "exec of nothing", file: "hosts:\n  box:\n    exec: []\n",
			errs: []string{"3:11: box: exec: give it the command as a list, such as [ssh, box, attn, node, dial-stdio]"}},
		{name: "exec as one string", file: "hosts:\n  box:\n    exec: ssh box\n",
			errs: []string{"3:11: box: exec: give it the command as a list, such as [ssh, box, attn, node, dial-stdio]"}},
		{name: "a word that isn't text", file: "hosts:\n  box:\n    exec: [ssh, [box]]\n", errs: []string{"3:17: box: exec: each of its words is text"}},
		{name: "an empty word", file: "hosts:\n  box:\n    exec: [ssh, '']\n", errs: []string{"3:17: box: exec: each of its words is text"}},
		{name: "a relative path", file: "hosts:\n  box:\n    exec: [./bin/reach, box]\n",
			errs: []string{`3:12: box: exec: "./bin/reach" is neither an absolute path nor a command the daemon finds on its PATH`}},
		{name: "one bad host leaves them all out", file: "hosts:\n  good: {exec: [ssh, good]}\n  bad: {exec: []}\n",
			errs: []string{"3:15: bad: exec: give it the command as a list, such as [ssh, box, attn, node, dial-stdio]"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, problems := Parse([]byte(tt.file))
			if !slices.EqualFunc(f.Hosts, tt.hosts, Host.same) {
				t.Errorf("hosts = %+v, want %+v", f.Hosts, tt.hosts)
			}
			var errs []string
			for _, p := range problems {
				errs = append(errs, fmt.Sprintf("%d:%d: %s", p.Line, p.Column, p.Message))
			}
			if !slices.Equal(errs, tt.errs) {
				t.Errorf("problems:\n got %q\nwant %q", errs, tt.errs)
			}
		})
	}
}

// A host's ssh: is a destination as ssh takes it, which attn passes on
// whole: never an option, nor anything but letters, digits and ._-+@:[]/;
// a host has it or exec:, never both. Each problem at its line and column.
func TestParseSSHHosts(t *testing.T) {
	long := strings.Repeat("a", 256)
	tests := []struct {
		name, file string
		hosts      []Host
		errs       []string
	}{
		{name: "an alias", file: "hosts:\n  box:\n    ssh: box\n", hosts: []Host{{Name: "box", SSH: "box"}}},
		{name: "user and host", file: "hosts:\n  box: {ssh: dev@box.exe.xyz}\n", hosts: []Host{{Name: "box", SSH: "dev@box.exe.xyz"}}},
		{name: "a URL", file: "hosts:\n  box: {ssh: \"ssh://dev@[fe80::1]:2222\"}\n", hosts: []Host{{Name: "box", SSH: "ssh://dev@[fe80::1]:2222"}}},
		{name: "beside an exec host", file: "hosts:\n  box: {ssh: box}\n  dev: {exec: [ssh, dev]}\n",
			hosts: []Host{{Name: "box", SSH: "box"}, {Name: "dev", Exec: []string{"ssh", "dev"}}}},
		{name: "an option", file: "hosts:\n  box: {ssh: -oProxyCommand=evil}\n",
			errs: []string{`2:14: box: ssh: "-oProxyCommand=evil" isn't a destination attn passes to ssh: letters, digits and ._-+@:[]/, not beginning with -, at most 255`}},
		{name: "spaces", file: "hosts:\n  box: {ssh: dev box}\n",
			errs: []string{`2:14: box: ssh: "dev box" isn't a destination attn passes to ssh: letters, digits and ._-+@:[]/, not beginning with -, at most 255`}},
		{name: "empty", file: "hosts:\n  box: {ssh: ''}\n", errs: []string{"2:14: box: ssh: give it a destination as ssh takes it, such as dev@box"}},
		{name: "nothing", file: "hosts:\n  box:\n    ssh:\n", errs: []string{"3:9: box: ssh: give it a destination as ssh takes it, such as dev@box"}},
		{name: "a list", file: "hosts:\n  box: {ssh: [dev, box]}\n", errs: []string{"2:14: box: ssh: give it a destination as ssh takes it, such as dev@box"}},
		{name: "too long", file: "hosts:\n  box: {ssh: " + long + "}\n",
			errs: []string{`2:14: box: ssh: "` + long + `" isn't a destination attn passes to ssh: letters, digits and ._-+@:[]/, not beginning with -, at most 255`}},
		{name: "both", file: "hosts:\n  box:\n    ssh: box\n    exec: [ssh, box]\n", errs: []string{"4:5: box: give it ssh: or exec:, not both"}},
		{name: "ssh twice", file: "hosts:\n  box:\n    ssh: box\n    ssh: box2\n", errs: []string{"4:5: box: ssh: is given twice"}},
		{name: "an unknown key", file: "hosts:\n  box:\n    ssh: box\n    port: 22\n", errs: []string{`4:5: box: there is no "port"; a host has ssh: or exec:`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, problems := Parse([]byte(tt.file))
			if !slices.EqualFunc(f.Hosts, tt.hosts, Host.same) {
				t.Errorf("hosts = %+v, want %+v", f.Hosts, tt.hosts)
			}
			var errs []string
			for _, p := range problems {
				errs = append(errs, fmt.Sprintf("%d:%d: %s", p.Line, p.Column, p.Message))
			}
			if !slices.Equal(errs, tt.errs) {
				t.Errorf("problems:\n got %q\nwant %q", errs, tt.errs)
			}
		})
	}
}

// ReadStartup's hosts at daemon start: no file or no hosts: gives none,
// read; a valid hosts: is read, with problems elsewhere reported
// alongside; unreadable YAML, a problem in hosts:, hosts: given twice, or
// an unreadable file give none, unread, naming the problem.
func TestReadHosts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	readHosts := func(path string) ([]Host, *model.ConfigProblem, []model.ConfigProblem) {
		s := ReadStartup(path)
		return s.Hosts, s.Unread, s.Problems
	}
	if hosts, unread, problems := readHosts(path); hosts != nil || unread != nil || problems != nil {
		t.Errorf("no file: %+v, unread %v, %v", hosts, unread, problems)
	}
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name, file string
		hosts      int
		unread     string // "line:column: message", "" while hosts: reads well
		problems   int
	}{
		{"no hosts:", "theme: dark\n", 0, "", 0},
		{"comments alone", "# nothing yet\n", 0, "", 0},
		{"YAML it can't read", "keys:\n  archived: [A\nhosts: {box: {exec: [ssh, box]}}\n", 0,
			"1:0: not YAML attn can read: did not find expected ',' or ']'", 1},
		{"YAML it can't read under hosts:", "hosts:\n  box:\n    exec: [ssh, box]\n   dev: {}\n", 0,
			"1:0: not YAML attn can read: did not find expected key", 1},
		{"not settings", "- hosts\n", 0, "1:1: config.yaml holds settings by name, such as keys:", 1},
		{"a problem in hosts:", "hosts:\n  box: {exec: [ssh, box]}\n  Dev: {exec: [ssh, dev]}\n", 0,
			`3:3: hosts: "Dev" isn't a host's name: lower-case letters, digits and -, at most 32`, 1},
		{"hosts: given twice", "hosts:\n  box: {exec: [ssh, box]}\nhosts:\n  dev: {exec: [ssh, dev]}\n", 0,
			"3:1: hosts: is given twice", 1},
		// The problem that keeps hosts: unread is its own, never an earlier one
		// elsewhere in the file.
		{"a problem in hosts: after one elsewhere", "colors: dark\ntheme: purple\nhosts:\n  box: {exec: [ssh, box]}\n  local: {exec: [ssh, mac]}\n", 0,
			"5:3: hosts: local is this machine's name in attn; give the host another", 3},
		{"hosts: given twice after a problem elsewhere", "colors: dark\nhosts:\n  box: {exec: [ssh, box]}\nhosts:\n  dev: {exec: [ssh, dev]}\n", 0,
			"4:1: hosts: is given twice", 2},
	} {
		write(c.file)
		hosts, unread, problems := readHosts(path)
		got := ""
		if unread != nil {
			got = fmt.Sprintf("%d:%d: %s", unread.Line, unread.Column, unread.Message)
		}
		if len(hosts) != c.hosts || !strings.HasPrefix(got, c.unread) || (got == "") != (c.unread == "") || len(problems) != c.problems {
			t.Errorf("%s: %+v, unread %q, %v; want %d hosts, unread %q, %d problems", c.name, hosts, got, problems, c.hosts, c.unread, c.problems)
		}
	}
	write("keys:\n  no_such_binding: A\ncolors: dark\nhosts:\n  box:\n    exec: [ssh, box]\n")
	hosts, unread, problems := readHosts(path)
	if len(hosts) != 1 || hosts[0].Name != "box" || unread != nil || len(problems) != 1 || problems[0] != (model.ConfigProblem{Line: 3, Column: 1,
		Message: `there is no setting "colors": config.yaml has keys:, mouse:, theme:, status_line:, view:, harnesses:, chief:, transcripts:, search:, hosts: and ask_star:`}) {
		t.Errorf("a problem elsewhere: %+v, unread %v, %v", hosts, unread, problems)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if hosts, unread, problems := readHosts(path); hosts != nil || unread == nil || !strings.HasPrefix(unread.Message, "attn can't read it: ") ||
		len(problems) != 1 {
		t.Errorf("a file it can't read: %+v, unread %v, %v", hosts, unread, problems)
	}
}

// The host of a destination is it without its user, or the ssh:// of one
// written so: what you type to say you mean it.
func TestDestinationHost(t *testing.T) {
	for dest, want := range map[string]string{
		"vm.example":                  "vm.example",
		"box":                         "box",
		"dev@vm.example":              "vm.example",
		"vm+box@vm.exe.xyz":           "vm.exe.xyz",
		"dev@corp@vm.example":         "vm.example",
		"ssh://dev@vm.example:2222":   "vm.example:2222",
		"ssh://vm.example/":           "vm.example",
		"ssh://dev@[2001:db8::7]:222": "[2001:db8::7]:222",
	} {
		if got := DestinationHost(dest); got != want {
			t.Errorf("%s: %q, want %q", dest, got, want)
		}
	}
}
