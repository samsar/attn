package mcpserver

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
)

// hostsFixture is this Mac; an ssh host offline with every fact a node
// says, its why naming its destination in attn's words and ssh's, with an
// escape sequence in it; an ssh host by an alias, offline, its why naming
// the login and address ssh tried; and an exec host connected.
func hostsFixture() model.Hosts {
	signedOut, signedIn := false, true
	return model.Hosts{Hosts: []model.Host{
		{Name: model.HostLocal, Kind: model.HostKindLocal, State: model.HostConnected},
		{
			Name: "vm", Kind: model.HostKindSSH, State: model.HostOffline, Since: now.Add(-20 * time.Minute),
			Why: "ssh couldn't reach dev@vm.example.com: ssh: connect to host vm.example.com port 22: \x1b[31mConnection refused\x1b[0m", SSH: "dev@vm.example.com", Home: "/home/dev",
			Node: &model.HostNode{ID: "n-0123456789ab", Machine: "vm", OS: "linux", Arch: "amd64", Version: "v0.3.0", Commit: "0123456789abcdef", Hash: "6abdffedcd664c1b0000"},
			Kept: &model.HostKept{By: model.KeptBySystemd, Unit: "attn-node.service"},
			Tmux: &model.HostTmux{Version: "3.4", Why: "too old for attn to start agents (3.5 or later)"},
			Harnesses: []model.HostHarness{{ID: "claude", Name: "Claude Code", Version: "2.1.322", SignedIn: &signedOut, Hooks: true},
				{ID: "opencode", Name: "OpenCode", Version: "2.6.7", SignedIn: &signedIn, Accounts: &model.HostAccounts{Count: 1, To: []string{"anthropic"}}, Hooks: true}},
			Upgrade: &model.HostUpgrade{To: "v0.4.0 (55cfe8f)", Step: "pushing", Since: now.Add(-15 * time.Minute), Failed: "no room left in /home/dev/.attn"},
			Gap:     &model.HostGap{From: now.Add(-time.Hour), To: now.Add(-50 * time.Minute), Records: 12, Why: "its log passed its cap"},
		},
		{
			Name: "lab", Kind: model.HostKindSSH, State: model.HostOffline, Since: now.Add(-10 * time.Minute), SSH: "lab-alias",
			Why: "ssh can't log in to lab-alias by itself (sam@10.1.2.3: Permission denied (publickey).): add your key to your agent (ssh-add), or run ssh lab-alias once by hand",
		},
		{
			Name: "box", Kind: model.HostKindExec, State: model.HostConnected,
			Tmux:      &model.HostTmux{Version: "3.8a", Starts: true, Own: "the system's 3.4 is too old"},
			Harnesses: []model.HostHarness{{ID: "claude", Name: "Claude Code", Version: "2.1.331", SignedIn: &signedIn, Method: "claude.ai"}},
		},
	}}
}

// diagnosisFixture is attn doctor as the daemon ran it 4 seconds before,
// its words holding the person's home, and the ssh hosts' destinations in
// attn's words and ssh's, the second host's cut short inside its
// destination.
func diagnosisFixture() model.Diagnosis {
	return model.Diagnosis{RanAt: now.Add(-4 * time.Second), TookMS: 900, Findings: []model.Finding{
		{Verdict: model.VerdictPass, Topic: "attn", Text: testHome + "/.local/bin/attn on your PATH is this attn"},
		{Verdict: model.VerdictPass, Topic: "hooks", Text: "installed in " + testHome + "/.claude/settings.json (11 events)"},
		{Verdict: model.VerdictPass, Topic: "signin", Text: "signed in (claude.ai)"},
		{Verdict: model.VerdictPass, Topic: "chief", Text: "running on claude; a shift change (rotate: daily) once you're away 6 hours"},
		{Verdict: model.VerdictWarn, Topic: "errands", Text: "off: config.yaml leaves the chief's errands off (the default); set chief: {errands: on} to turn them on"},
		{Verdict: model.VerdictWarn, Topic: "hosts", Text: "vm offline since 11:40:00: ssh couldn't reach dev@vm.example.com: ssh: connect to host vm.example.com port 22: Connection refused; " +
			"lab offline since 11:50:00: ssh can't log in to lab-alias by itself (sam@10.1.2.3: Permission denied (publickey).): add your key to your agent (ssh-add), or run ssh lab-al…; " +
			"attn doctor --host <name> says more of each"},
	}}
}

// doctorCases are the calls of doctor whose answers the golden files
// hold: this Mac's findings read GET /v1/hosts beside GET /v1/doctor, to
// leave out each host's destination; a host's, GET /v1/hosts alone.
var doctorCases = []toolCase{
	{"doctor", "doctor", nil, []string{"hosts", "doctor"}},
	{"doctor_host", "doctor", map[string]any{"host": "vm"}, []string{"hosts"}},
	{"doctor_alias_host", "doctor", map[string]any{"host": "lab"}, []string{"hosts"}},
	{"doctor_exec_host", "doctor", map[string]any{"host": "box"}, []string{"hosts"}},
}

// doctor answers as its golden files have it: the person's home as ~, no
// host's destination or home, every string cleaned, within its cap, each
// answer ending in its note.
func TestDoctorTool(t *testing.T) {
	for _, tt := range doctorCases {
		t.Run(tt.name, func(t *testing.T) {
			r := fixture()
			res := call(t, connectWith(t, r, "", Options{Home: testHome}), tt.tool, tt.args)
			checkGolden(t, tt.name, res)
			if !slices.Equal(r.reads, tt.reads) {
				t.Errorf("read %q, want %q", r.reads, tt.reads)
			}
			structured, err := json.Marshal(res.StructuredContent)
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range []string{textOfResult(t, res), string(structured)} {
				for _, never := range []string{"/Users/", "/home/dev", "vm.example.com", "lab-al", "sam@", "10.1.2.3", "\x1b", `\u001b`, "[31m"} {
					if strings.Contains(s, never) {
						t.Errorf("the answer holds %q:\n%s", never, s)
					}
				}
				if !strings.Contains(s, "attn doctor --host") {
					t.Errorf("the answer ends in no note: %s", s)
				}
			}
			if size := structuredSize(t, res); size > maxDoctorAnswer {
				t.Errorf("%d bytes of structured content, past %d", size, maxDoctorAnswer)
			}
		})
	}
}

// A host attn doesn't hold, this Mac's local among them, is an error
// naming those it does; a long answer is cut, counting what it left out.
func TestDoctorToolRefuses(t *testing.T) {
	cs := connectWith(t, fixture(), "", Options{Home: testHome})
	for host, want := range map[string]string{
		"nowhere": "attn holds no host nowhere; it holds vm, lab, box",
		"local":   "local is this machine: doctor with no host gives its findings",
	} {
		res := call(t, cs, "doctor", map[string]any{"host": host})
		if text := textOfResult(t, res); !res.IsError || !strings.Contains(text, want) {
			t.Errorf("host %s: error %v, %q; want one saying %q", host, res.IsError, text, want)
		}
	}
	r := fixture()
	r.hosts.Hosts = r.hosts.Hosts[:1]
	if res := call(t, connectWith(t, r, "", Options{}), "doctor", map[string]any{"host": "vm"}); !strings.Contains(textOfResult(t, res), "config.yaml names none") {
		t.Errorf("no host at all: %s", textOfResult(t, res))
	}

	out := doctorOut{Findings: []findingOut{{Text: strings.Repeat("x", 100)}, {Text: strings.Repeat("y", 100)}}}
	fits, err := json.Marshal(doctorOut{Findings: out.Findings[:1], More: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := fit(&out, len(fits), out.drop); err != nil {
		t.Fatal(err)
	}
	if len(out.Findings) != 1 || out.More != 1 {
		t.Errorf("a cut answer: %+v", out)
	}
}

// A host's ssh destination is named by its host wherever it stands alone,
// as written, without its port or as its host, never inside a longer word,
// though inside a longer dotted name when it is one; a destination that is
// a host's name stays. What ssh's own words name (the host it dialed, the
// address an alias resolved to, the login it tried), and any IP address or
// login, is hidden; so is a destination, an address or a home cut short.
func TestScrub(t *testing.T) {
	s := scrubber{home: testHome, hosts: []model.Host{
		{Name: "vm", SSH: "dev@vm.example.com", Home: "/home/dev"},
		{Name: "lab", SSH: "box"},
		{Name: "nas", SSH: "nas-alias"},
		{Name: "edge", SSH: "ssh://ops@[fe80::1]:2222"},
		{Name: "pi", SSH: "pi"},
	}}
	for _, tt := range []struct{ in, want string }{
		{"ssh couldn't reach dev@vm.example.com: refused", "ssh couldn't reach <vm's ssh destination>: refused"},
		{"run ssh dev@vm.example.com once by hand", "run ssh <vm's ssh destination> once by hand"},
		{"ssh box, sandbox, box2", "ssh <lab's ssh destination>, sandbox, box2"},
		{"pi connected", "pi connected"},
		{"edge offline: ssh couldn't reach ssh://ops@[fe80::1]:2222: ssh: connect to host fe80::1 port 2222: Connection refused",
			"edge offline: ssh couldn't reach <edge's ssh destination>: ssh: connect to host <edge's ssh destination> port 2222: Connection refused"},
		{"ssh couldn't reach dev@vm.example.com: ssh: connect to host vm.example.com port 22: Connection refused",
			"ssh couldn't reach <vm's ssh destination>: ssh: connect to host <vm's ssh destination> port 22: Connection refused"},
		{"ssh couldn't reach nas-alias: ssh: Could not resolve hostname nas.internal: nodename nor servname provided, or not known",
			"ssh couldn't reach <nas's ssh destination>: ssh: Could not resolve hostname <an address>: nodename nor servname provided, or not known"},
		{"ssh couldn't reach nas-alias: ssh: connect to host 10.1.2.3 port 22: Operation timed out",
			"ssh couldn't reach <nas's ssh destination>: ssh: connect to host <an address> port 22: Operation timed out"},
		{"ssh can't log in to nas-alias by itself (sam@10.1.2.3: Permission denied (publickey).): run ssh nas-alias once by hand",
			"ssh can't log in to <nas's ssh destination> by itself (<an address>: Permission denied (publickey).): run ssh <nas's ssh destination> once by hand"},
		{"ssh doesn't know nas-alias's host key (The authenticity of host 'nas.internal (10.1.2.3)' can't be established.)",
			"ssh doesn't know <nas's ssh destination>'s host key (The authenticity of host '<an address>' can't be established.)"},
		{"No ED25519 host key is known for nas.internal and you have requested strict checking. Host key for nas.internal has changed",
			"No ED25519 host key is known for <an address> and you have requested strict checking. Host key for <an address> has changed"},
		{"Warning: Permanently added 'nas.internal' (ED25519) to the list of known hosts.",
			"Warning: Permanently added '<an address>' (ED25519) to the list of known hosts."},
		{"Connection closed by authenticating user sam 10.1.2.3 port 22 [preauth]",
			"Connection closed by authenticating user <an address> <an address> port 22 [preauth]"},
		{"Received disconnect from 10.1.2.3 port 22:2: Too many authentication failures",
			"Received disconnect from <an address> port 22:2: Too many authentication failures"},
		{"Connection to nas.internal closed by remote host. kex_exchange_identification: Connection closed by remote host; Connection reset by peer",
			"Connection to <an address> closed by remote host. kex_exchange_identification: Connection closed by remote host; Connection reset by peer"},
		{"it exited: dial tcp 10.1.2.3:22: connect: connection refused; [fe80::2]:22 and fe80::3%en0 too",
			"it exited: dial tcp <an address>: connect: connection refused; <an address> and <an address> too"},
		{"xdev@vm.example.com and dev@vm.example.com.local", "<an address> and <vm's ssh destination>.local"},
		{"boxbox box", "boxbox <lab's ssh destination>"},
		{"ssh couldn't reach dev@vm.exa…; nas-al…", "ssh couldn't reach <vm's ssh destination>…; <nas's ssh destination>…"},
		{"ssh: connect to host nas.inter…; sam@10.1…; 10.1.2…", "ssh: connect to host <an address>…; <an address>…; <an address>…"},
		{"no room left in /home/dev/.attn", "no room left in ~/.attn"},
		{"installed in /Users/test/.claude/settings.json", "installed in ~/.claude/settings.json"},
		{"attn at /Users/te…", "attn at ~…"},
		{"vm offline since 11:40:00 (ssh): attn v0.3.0 (0123456), Claude Code 2.1.322, sha256 6abdffedcd664c1b, its log passed its ca…",
			"vm offline since 11:40:00 (ssh): attn v0.3.0 (0123456), Claude Code 2.1.322, sha256 6abdffedcd664c1b, its log passed its ca…"},
	} {
		if got := s.scrub(tt.in); got != tt.want {
			t.Errorf("scrub(%q)\n got %q\nwant %q", tt.in, got, tt.want)
		}
	}
}

// A destination attn knows goes in any words around it, not only ssh's:
// a ProxyCommand's (nc, ncat, socat), a ProxyJump's, words no pattern
// knows, in double quotes, none, brackets, another case, with a port, as
// IPv6, and its user alone where that names a person. A host known by an
// ssh config alias alone keeps the patterns: what nc, ncat, socat and a
// resolver say of the name the alias resolved to is hidden, and a tool's
// own words stay.
func TestScrubAnyWording(t *testing.T) {
	s := scrubber{home: testHome, hosts: []model.Host{
		{Name: "vm", SSH: "dev@vm.example.com"},
		{Name: "db", SSH: "jdoe@db.example.org"},
		{Name: "edge", SSH: "ssh://ops@[fe80::1]:2222"},
		{Name: "nas", SSH: "nas-alias"},
	}}
	for _, tt := range []struct{ in, want string }{
		// Known destinations, whatever the words.
		{`nc: getaddrinfo for host "vm.example.com" port 22: nodename nor servname provided, or not known`,
			`nc: getaddrinfo for host "<vm's ssh destination>" port 22: nodename nor servname provided, or not known`},
		{"nc: connect to VM.Example.COM port 22 (tcp) failed: Connection refused",
			"nc: connect to <vm's ssh destination> port 22 (tcp) failed: Connection refused"},
		{`socat[4242] E getaddrinfo("vm.example.com", "22", {1,0,1,6}, {}): Name or service not known`,
			`socat[4242] E getaddrinfo("<vm's ssh destination>", "22", {1,0,1,6}, {}): Name or service not known`},
		{"socat[4242] E vm.example.com:22: Name or service not known",
			"socat[4242] E <vm's ssh destination>:22: Name or service not known"},
		{"proxy: vm.example.com is down, try VM.EXAMPLE.COM later",
			"proxy: <vm's ssh destination> is down, try <vm's ssh destination> later"},
		{"ssh -W [vm.example.com]:22 bastion: stdio forwarding failed",
			"ssh -W [<vm's ssh destination>]:22 bastion: stdio forwarding failed"},
		{"cloudflared: bastion.vm.example.com refused", "cloudflared: bastion.<vm's ssh destination> refused"},
		{"nc: connect to FE80::1 port 2222 (tcp) failed: Connection refused",
			"nc: connect to <edge's ssh destination> port 2222 (tcp) failed: Connection refused"},
		{"socat[7] E connect(5, AF=10 [fe80::1]:2222, 28): Connection refused",
			"socat[7] E connect(5, AF=10 [<edge's ssh destination>]:2222, 28): Connection refused"},
		{"nc: fe80::1%en0: No route to host", "nc: <edge's ssh destination>%en0: No route to host"},
		{"jdoe@db.example.org: Permission denied (publickey).", "<db's ssh destination>: Permission denied (publickey)."},
		{`Authenticated to DB.example.org ([192.0.2.7]:22) using "publickey".`,
			`Authenticated to <db's ssh destination> (<an address>) using "publickey".`},
		{"Invalid user jdoe from 192.0.2.7 port 22; 'jdoe' and jdoe's key; jdoe2 stays",
			"Invalid user <db's ssh user> from <an address> port 22; '<db's ssh user>' and <db's ssh user>'s key; jdoe2 stays"},
		{"dev of /dev/null stays", "dev of /dev/null stays"},
		{"channel 0: open failed: connect failed: Name or service not known; stdio forwarding failed; Connection closed by UNKNOWN port 65535",
			"channel 0: open failed: connect failed: Name or service not known; stdio forwarding failed; Connection closed by UNKNOWN port 65535"},
		// An alias's real name, from the words around it.
		{"ssh: Could not resolve hostname NAS-ALIAS: nodename nor servname provided, or not known",
			"ssh: Could not resolve hostname <nas's ssh destination>: nodename nor servname provided, or not known"},
		{`nc: getaddrinfo for host "nas.internal" port 22: Name or service not known`,
			`nc: getaddrinfo for host "<an address>" port 22: Name or service not known`},
		{"nc: connect to nas.internal port 22 (tcp) failed: Operation timed out",
			"nc: connect to <an address> port 22 (tcp) failed: Operation timed out"},
		{"Connection to nas.internal port 22 [tcp/ssh] succeeded!", "Connection to <an address> port 22 [tcp/ssh] succeeded!"},
		{`Ncat: Could not resolve hostname "nas.internal": nodename nor servname provided, or not known. QUITTING.`,
			`Ncat: Could not resolve hostname "<an address>": nodename nor servname provided, or not known. QUITTING.`},
		{`socat[4242] E getaddrinfo("nas.internal", "22", {1,0,1,6}, {}): Name or service not known`,
			`socat[4242] E getaddrinfo("<an address>", "22", {1,0,1,6}, {}): Name or service not known`},
		{"socat[4242] E nas.internal:22: Name or service not known", "socat[4242] E <an address>:22: Name or service not known"},
		{"nas: forward host lookup failed: Unknown host", "<an address>: forward host lookup failed: Unknown host"},
		{"dial tcp: lookup nas.internal: no such host", "dial tcp: lookup <an address>: no such host"},
		{`Authenticated to nas.internal ([10.1.2.3]:22) using "publickey".`,
			`Authenticated to <an address> (<an address>) using "publickey".`},
		{"Connecting to nas.internal [10.1.2.3] port 22.", "Connecting to <an address> <an address> port 22."},
		{"attn couldn't connect to the daemon; getaddrinfo(NULL, 22) failed",
			"attn couldn't connect to the daemon; getaddrinfo(NULL, 22) failed"},
	} {
		if got := s.scrub(tt.in); got != tt.want {
			t.Errorf("scrub(%q)\n got %q\nwant %q", tt.in, got, tt.want)
		}
	}
}

// A destination's user is hidden alone where it names a person: three
// characters or more, no common login in any case, no host's name.
func TestLoginUser(t *testing.T) {
	names := []string{"vm"}
	for dest, want := range map[string]string{
		"jdoe@db.example.org":       "jdoe",
		"ssh://first.last@box:2222": "first.last",
		"dev@vm.example.com":        "",
		"Root@box":                  "",
		"ec2-user@box":              "",
		"jo@box":                    "",
		"vm@box":                    "",
		"nas-alias":                 "",
		"":                          "",
	} {
		if got := loginUser(dest, names); got != want {
			t.Errorf("loginUser(%q) = %q, want %q", dest, got, want)
		}
	}
}

// A host's note says what attn doctor --host does for its kind: over ssh,
// the host's own checks; for an exec host, none there, pointing at attn
// node doctor; for a kind it doesn't know, nothing it might not do.
func TestHostNote(t *testing.T) {
	for kind, want := range map[model.HostKind]string{
		model.HostKindSSH:     "attn doctor --host h also runs the host's own checks there (its login shell, tmux, Claude, OpenCode, Codex, Antigravity, git, disk), over ssh.",
		model.HostKindExec:    "are attn node doctor, run in its home where its node runs: for an exec host, attn doctor --host h runs none there.",
		model.HostKind("new"): "attn doctor --host h says how this machine reaches it.",
	} {
		out, err := hostFindings([]model.Host{{Name: "h", Kind: kind, State: model.HostConnected}}, "h")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(out.Note, want) {
			t.Errorf("%s host's note %q, want one ending %q", kind, out.Note, want)
		}
		if kind != model.HostKindSSH && strings.Contains(out.Note, "over ssh") {
			t.Errorf("%s host's note says ssh: %q", kind, out.Note)
		}
	}
}

// A destination is written whole, without its scheme or port, and as its
// host alone, longest first; none is a host's name.
func TestDestinations(t *testing.T) {
	names := []string{"vm", "box"}
	for dest, want := range map[string][]string{
		"dev@vm.example.com":       {"dev@vm.example.com", "vm.example.com"},
		"ssh://dev@box:2222":       {"ssh://dev@box:2222", "dev@box:2222", "dev@box"},
		"ssh://ops@[fe80::1]:2222": {"ssh://ops@[fe80::1]:2222", "ops@[fe80::1]:2222", "ops@[fe80::1]", "fe80::1"},
		"dev@fe80::1":              {"dev@fe80::1", "fe80::1"},
		"nas-alias":                {"nas-alias"},
		"vm":                       nil,
		"":                         nil,
	} {
		if got := destinations(dest, names); !slices.Equal(got, want) {
			t.Errorf("destinations(%q) = %q, want %q", dest, got, want)
		}
	}
}
