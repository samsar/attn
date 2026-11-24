package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// A host of a provider names it and its machine, ssh: beside them as the
// destination's override, and idle:, keep by default; never exec: beside
// them. Each problem is reported at its line and column, and a provider
// this build lacks is none.
func TestParseProviderHosts(t *testing.T) {
	keep := Idle{Policy: IdleKeep}
	sb := func(idle Idle) []Host { return []Host{{Name: "sb", Provider: "exe", Machine: "box", Idle: idle}} }
	tests := []struct {
		name, file string
		hosts      []Host
		errs       []string
	}{
		{name: "a provider's machine", file: "hosts:\n  sb: {provider: exe, machine: box}\n", hosts: sb(keep)},
		{name: "a provider this build lacks", file: "hosts:\n  sb: {provider: nosuch, machine: m1}\n",
			hosts: []Host{{Name: "sb", Provider: "nosuch", Machine: "m1", Idle: keep}}},
		{name: "ssh: beside them", file: "hosts:\n  box:\n    provider: exe\n    machine: box\n    ssh: vm+box@vm.exe.xyz\n",
			hosts: []Host{{Name: "box", Provider: "exe", Machine: "box", SSH: "vm+box@vm.exe.xyz", Idle: keep}}},
		{name: "beside an ssh host and an exec host", file: "hosts:\n  vm: {ssh: dev@vm}\n  sb: {provider: exe, machine: box}\n  lab: {exec: [ssh, lab]}\n",
			hosts: []Host{{Name: "vm", SSH: "dev@vm"}, {Name: "sb", Provider: "exe", Machine: "box", Idle: keep}, {Name: "lab", Exec: []string{"ssh", "lab"}}}},
		{name: "one machine name of two providers", file: "hosts:\n  a: {provider: exe, machine: box}\n  b: {provider: substrate, machine: box}\n",
			hosts: []Host{{Name: "a", Provider: "exe", Machine: "box", Idle: keep}, {Name: "b", Provider: "substrate", Machine: "box", Idle: keep}}},
		{name: "a machine's name with dots", file: "hosts:\n  sb: {provider: exe, machine: Box.2_a-b}\n",
			hosts: []Host{{Name: "sb", Provider: "exe", Machine: "Box.2_a-b", Idle: keep}}},
		{name: "exec: beside them", file: "hosts:\n  sb:\n    provider: exe\n    machine: box\n    exec: [ssh, box]\n",
			errs: []string{"5:5: sb: give it exec: or provider:, not both"}},
		{name: "provider: after exec:", file: "hosts:\n  sb:\n    exec: [ssh, box]\n    provider: exe\n    machine: box\n",
			errs: []string{"4:5: sb: give it exec: or provider:, not both"}},
		{name: "machine: alone", file: "hosts:\n  sb: {machine: box}\n", errs: []string{"2:17: sb: machine: names a provider's machine; give it provider: too"}},
		{name: "provider: alone", file: "hosts:\n  sb: {provider: exe}\n",
			errs: []string{"2:18: sb: provider: give it machine: too, the provider's name for the machine"}},
		{name: "provider: static", file: "hosts:\n  sb: {provider: static, machine: box}\n",
			errs: []string{"2:18: sb: provider: static is attn's name for ssh: and exec: hosts; give it ssh: or exec: instead"}},
		{name: "provider: static alone", file: "hosts:\n  sb: {provider: static}\n",
			errs: []string{"2:18: sb: provider: static is attn's name for ssh: and exec: hosts; give it ssh: or exec: instead"}},
		{name: "a provider's name in capitals", file: "hosts:\n  sb: {provider: Exe, machine: box}\n",
			errs: []string{`2:18: sb: provider: "Exe" isn't a provider's name: lower-case letters, digits and -, beginning with a letter, at most 32`}},
		{name: "a provider of no name", file: "hosts:\n  sb: {provider: '', machine: box}\n", errs: []string{"2:18: sb: provider: give it a provider's name, such as exe"}},
		{name: "a machine as an option", file: "hosts:\n  sb:\n    provider: exe\n    machine: -box\n",
			errs: []string{`4:14: sb: machine: "-box" isn't a machine's name: letters, digits and ._-, beginning with a letter or digit, at most 128`}},
		{name: "a machine with a space", file: "hosts:\n  sb: {provider: exe, machine: 'my box'}\n",
			errs: []string{`2:32: sb: machine: "my box" isn't a machine's name: letters, digits and ._-, beginning with a letter or digit, at most 128`}},
		{name: "a machine past 128", file: "hosts:\n  sb: {provider: exe, machine: " + strings.Repeat("m", 129) + "}\n",
			errs: []string{`2:32: sb: machine: "` + strings.Repeat("m", 129) + `" isn't a machine's name: letters, digits and ._-, beginning with a letter or digit, at most 128`}},
		{name: "a machine that is a list", file: "hosts:\n  sb: {provider: exe, machine: [box]}\n",
			errs: []string{"2:32: sb: machine: give it the provider's name for the machine, such as box"}},
		{name: "one machine named by two hosts", file: "hosts:\n  a: {provider: exe, machine: box}\n  b: {provider: exe, machine: box}\n",
			errs: []string{"3:31: b: machine: exe's machine box is a's already; a machine is one host's"}},
		{name: "provider: twice", file: "hosts:\n  sb:\n    provider: exe\n    machine: box\n    provider: exe\n",
			errs: []string{"5:5: sb: provider: is given twice"}},
		{name: "an unknown key", file: "hosts:\n  sb: {provider: exe, machine: box, port: 22}\n",
			errs: []string{`2:37: sb: there is no "port"; a host has ssh: or exec:`}},
		{name: "a bad destination beside them", file: "hosts:\n  sb: {provider: exe, machine: box, ssh: 'dev box'}\n",
			errs: []string{`2:42: sb: ssh: "dev box" isn't a destination attn passes to ssh: letters, digits and ._-+@:[]/, not beginning with -, at most 255`}},
		{name: "idle: on an ssh host", file: "hosts:\n  box:\n    ssh: box\n    idle: keep\n",
			errs: []string{"4:11: box: idle: is for a provider's machine, given with provider: and machine:"}},
		{name: "idle: alone", file: "hosts:\n  box: {idle: keep}\n", errs: []string{
			"2:3: box: give it ssh:, where ssh reaches it, or exec:, the command that reaches attn node dial-stdio there",
		}},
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

// idle: is keep, let-go, or {pause: d} or {stop: d}, d from 5m to 24h.
func TestParseIdle(t *testing.T) {
	const host = "hosts:\n  sb:\n    provider: exe\n    machine: box\n    idle: "
	tests := []struct {
		idle string
		want Idle
		err  string // "line:column: message"
	}{
		{idle: "keep", want: Idle{Policy: IdleKeep}},
		{idle: "let-go", want: Idle{Policy: IdleLetGo}},
		{idle: "{pause: 30m}", want: Idle{Policy: IdlePause, After: 30 * time.Minute}},
		{idle: "{stop: 2h}", want: Idle{Policy: IdleStop, After: 2 * time.Hour}},
		{idle: "{pause: 5m}", want: Idle{Policy: IdlePause, After: 5 * time.Minute}},
		{idle: "{stop: 24h}", want: Idle{Policy: IdleStop, After: 24 * time.Hour}},
		{idle: "{stop: 1h30m}", want: Idle{Policy: IdleStop, After: 90 * time.Minute}},
		{idle: "{pause: 4m59s}", err: `5:19: sb: idle: pause: "4m59s" isn't a time from 5m to 24h, such as 30m`},
		{idle: "{stop: 25h}", err: `5:18: sb: idle: stop: "25h" isn't a time from 5m to 24h, such as 30m`},
		{idle: "{pause: soon}", err: `5:19: sb: idle: pause: "soon" isn't a time from 5m to 24h, such as 30m`},
		{idle: "{pause: [30m]}", err: "5:19: sb: idle: pause: give it a time from 5m to 24h, such as 30m"},
		{idle: "{nap: 30m}", err: "5:12: sb: idle: give it keep, let-go, {pause: 30m} or {stop: 30m}"},
		{idle: "{pause: 30m, stop: 1h}", err: "5:11: sb: idle: give it keep, let-go, {pause: 30m} or {stop: 30m}"},
		{idle: "forever", err: "5:11: sb: idle: give it keep, let-go, {pause: 30m} or {stop: 30m}"},
		{idle: "pause", err: "5:11: sb: idle: give it keep, let-go, {pause: 30m} or {stop: 30m}"},
	}
	for _, tt := range tests {
		t.Run(tt.idle, func(t *testing.T) {
			f, problems := Parse([]byte(host + tt.idle + "\n"))
			var errs []string
			for _, p := range problems {
				errs = append(errs, fmt.Sprintf("%d:%d: %s", p.Line, p.Column, p.Message))
			}
			switch {
			case tt.err != "" && !slices.Equal(errs, []string{tt.err}):
				t.Errorf("problems %q, want %q", errs, tt.err)
			case tt.err == "" && (len(errs) > 0 || len(f.Hosts) != 1 || f.Hosts[0].Idle != tt.want):
				t.Errorf("%+v, %q; want idle %+v", f.Hosts, errs, tt.want)
			}
		})
	}
}

// providers: takes hands_off:, true by default, and each provider's block,
// a mapping or nothing, left unread; a problem in it never leaves hosts:
// unread.
func TestParseProviders(t *testing.T) {
	tests := []struct {
		name, file string
		want       Providers
		errs       []string
	}{
		{name: "none", file: "theme: dark\n", want: Providers{HandsOff: true}},
		{name: "nothing in it", file: "providers:\n", want: Providers{HandsOff: true}},
		{name: "hands-off", file: "providers:\n  hands_off: true\n", want: Providers{HandsOff: true}},
		{name: "not hands-off", file: "providers:\n  hands_off: false\n", want: Providers{}},
		{name: "providers' blocks", file: "providers:\n  exe: {}\n  substrate:\n    atespace: attn\n    template: attn-claude\n  empty:\n",
			want: Providers{HandsOff: true, Blocks: []string{"exe", "substrate", "empty"}}},
		{name: "a later build's setting", file: "providers:\n  hands_off: false\n  ceiling: {awake_without_you: 4h, max_created: 3}\n",
			want: Providers{Blocks: []string{"ceiling"}}},
		{name: "hands_off: neither", file: "providers:\n  hands_off: maybe\n", want: Providers{HandsOff: true},
			errs: []string{"2:14: providers: hands_off: give it true or false"}},
		{name: "a block that isn't one", file: "providers:\n  exe: on\n", want: Providers{HandsOff: true},
			errs: []string{"2:8: providers: exe: give it the provider's settings by name, or {} for none"}},
		{name: "static", file: "providers:\n  static: {}\n", want: Providers{HandsOff: true},
			errs: []string{"2:3: providers: static is attn's name for ssh: and exec: hosts, which take no settings"}},
		{name: "a name that isn't one", file: "providers:\n  Exe: {}\n", want: Providers{HandsOff: true},
			errs: []string{`2:3: providers: "Exe" isn't a provider's name: lower-case letters, digits and -, beginning with a letter, at most 32`}},
		{name: "a block twice", file: "providers:\n  exe: {}\n  exe: {}\n", want: Providers{HandsOff: true, Blocks: []string{"exe"}},
			errs: []string{"3:3: providers: exe: is given twice"}},
		{name: "not a mapping", file: "providers: [exe]\n", want: Providers{HandsOff: true},
			errs: []string{"1:12: providers: takes hands_off: and a provider's settings by its name, such as exe: {}"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, problems := Parse([]byte(tt.file))
			if f.Providers.HandsOff != tt.want.HandsOff || !slices.Equal(f.Providers.Blocks, tt.want.Blocks) {
				t.Errorf("providers = %+v, want %+v", f.Providers, tt.want)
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

// A problem in providers: is the file's, keeping the live settings at
// their last good as any problem does, but never hosts: unread.
func TestAProblemInProvidersLeavesHostsRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("providers:\n  static: {}\nhosts:\n  box: {ssh: dev@box}\n  sb: {provider: nosuch, machine: m1}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := ReadStartup(path)
	if len(s.Hosts) != 2 || s.Unread != nil || len(s.Problems) != 1 || !s.Providers.HandsOff {
		t.Errorf("%+v", s)
	}
}

// ReadStartup reads hosts: and providers: from one read of the file, a
// problem in either leaving the other read.
func TestReadStartup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	for _, c := range []struct {
		name, file string
		hosts      int
		unread     bool
		providers  Providers
	}{
		{"both", "providers:\n  hands_off: false\n  exe: {}\nhosts:\n  box: {ssh: dev@box}\n  sb: {provider: exe, machine: m1}\n", 2, false,
			Providers{Blocks: []string{"exe"}}},
		{"a problem in hosts:", "providers:\n  hands_off: false\nhosts:\n  Box: {ssh: dev@box}\n", 0, true, Providers{}},
		{"a problem in providers:", "providers:\n  hands_off: false\n  static: {}\nhosts:\n  box: {ssh: dev@box}\n", 1, false,
			Providers{HandsOff: true}},
	} {
		if err := os.WriteFile(path, []byte(c.file), 0o600); err != nil {
			t.Fatal(err)
		}
		s := ReadStartup(path)
		if len(s.Hosts) != c.hosts || (s.Unread != nil) != c.unread || s.Providers.HandsOff != c.providers.HandsOff ||
			!slices.Equal(s.Providers.Blocks, c.providers.Blocks) {
			t.Errorf("%s: %+v", c.name, s)
		}
	}
}

// ReadStartup's providers fail safe: hands-off unless the file reads and
// providers: says false with no problem of its own.
func TestProvidersIn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	providersIn := func(path string) Providers { return ReadStartup(path).Providers }
	if p := providersIn(path); !p.HandsOff || p.Blocks != nil {
		t.Errorf("no file: %+v", p)
	}
	for _, c := range []struct {
		name, file string
		handsOff   bool
	}{
		{"no providers:", "theme: dark\n", true},
		{"false", "providers:\n  hands_off: false\n  exe: {}\n", false},
		{"false, a problem elsewhere in the file", "colors: dark\nproviders:\n  hands_off: false\n", false},
		{"a value neither true nor false", "providers:\n  hands_off: no\n", true},
		{"a problem in providers:", "providers:\n  hands_off: false\n  static: {}\n", true},
		{"providers: twice", "providers:\n  hands_off: false\nproviders:\n  hands_off: false\n", true},
		{"YAML it can't read", "providers:\n  hands_off: false\n keys: [\n", true},
	} {
		if err := os.WriteFile(path, []byte(c.file), 0o600); err != nil {
			t.Fatal(err)
		}
		if p := providersIn(path); p.HandsOff != c.handsOff {
			t.Errorf("%s: %+v, want hands-off %t", c.name, p, c.handsOff)
		}
	}
	if err := os.WriteFile(path, []byte("providers:\n  hands_off: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if p := providersIn(path); !p.HandsOff {
		t.Errorf("a file it can't read: %+v", p)
	}
}

// EditHosts adds an ssh host beside a provider host and providers:, both
// left byte for byte, and drops a provider host; a destination with a +
// is written quoted and reads back as written.
func TestEditHostsBesideAProvider(t *testing.T) {
	const yours = `providers:
  hands_off: true   # mine
  exe: {}
hosts:
  sb:
    provider: exe
    machine: box
    ssh: vm+box@vm.exe.xyz
    idle: {stop: 2h}
`
	out, err := EditHosts([]byte(yours), "vm", &Host{Name: "vm", SSH: "vm+vm@vm.exe.xyz"})
	if want := yours + "  vm:\n    ssh: \"vm+vm@vm.exe.xyz\"\n"; err != nil || string(out) != want {
		t.Fatalf("EditHosts = %q, %v; want %q", out, err, want)
	}
	f, problems := Parse(out)
	if len(problems) > 0 || len(f.Hosts) != 2 || f.Hosts[1].SSH != "vm+vm@vm.exe.xyz" || f.Hosts[0].Idle != (Idle{Policy: IdleStop, After: 2 * time.Hour}) {
		t.Errorf("read back: %+v, %v", f.Hosts, problems)
	}
	out, err = EditHosts(out, "sb", nil)
	if want := "providers:\n  hands_off: true   # mine\n  exe: {}\nhosts:\n  vm:\n    ssh: \"vm+vm@vm.exe.xyz\"\n"; err != nil || string(out) != want {
		t.Errorf("sb dropped: %q, %v; want %q", out, err, want)
	}
}

// An edit that would change a provider host's or providers:'s meaning
// doesn't read back as made.
func TestSameSettingsSeesProviders(t *testing.T) {
	base, _ := Parse([]byte("providers:\n  exe: {}\nhosts:\n  sb: {provider: exe, machine: box, idle: {pause: 30m}}\n"))
	for name, change := range map[string]func(*File){
		"hands_off": func(f *File) { f.Providers.HandsOff = false },
		"a block":   func(f *File) { f.Providers.Blocks = append(f.Providers.Blocks, "substrate") },
		"provider":  func(f *File) { f.Hosts[0].Provider = "substrate" },
		"machine":   func(f *File) { f.Hosts[0].Machine = "other" },
		"idle":      func(f *File) { f.Hosts[0].Idle.After = time.Hour },
	} {
		changed := base
		changed.Hosts = slices.Clone(base.Hosts)
		changed.Providers.Blocks = slices.Clone(base.Providers.Blocks)
		change(&changed)
		if sameSettings(base, changed, "") {
			t.Errorf("%s changed unnoticed", name)
		}
	}
	if !sameSettings(base, base, "") {
		t.Error("the same file isn't the same")
	}
}
