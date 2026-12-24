package cmd

import (
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/adapter/adaptertest"
	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// theVM is an Ubuntu VM as its doctor reads it: 2 CPUs and 3.8 GB, bash,
// tmux 3.8 first on the login PATH with 3.4 after, Claude on the login
// PATH alone and signed in, no hooks, git, room on disk, systemd keeping
// the node.
func theVM() hostLook {
	return hostLook{
		host: "box", shell: "/bin/bash", userHome: "/home/dev", env: []string{"PATH=/home/dev/.local/bin:/usr/local/bin:/usr/bin"},
		took: 300 * time.Millisecond, path: "/home/dev/.local/bin:/usr/local/bin:/usr/bin", ownPath: "/nowhere",
		cpus: 2, memory: 3_999_996 << 10, free: 20 << 30,
		tmux: []tmux.Candidate{
			{Path: "/usr/local/bin/tmux", Version: tmux.Version{Major: 3, Minor: 8, Name: "3.8"}},
			{Path: "/usr/bin/tmux", Version: tmux.Version{Major: 3, Minor: 4, Name: "3.4"}, Why: "/usr/bin/tmux is tmux 3.4"},
		},
		claude: "/home/dev/.local/bin/claude", version: "2.1.322", auth: harness.Auth{SignedIn: true, Method: "claude.ai"},
		settings: "/home/dev/.claude/settings.json", doc: []byte(`{"theme":"dark"}`), git: "2.43.0",
		keeping: daemon.Keeping{User: "dev", Systemd: true, Lingers: true, Keeps: true, Running: true},
	}
}

// The host's doctor names what it has for agents, a ✗ for what keeps one
// from starting: no login shell, no tmux new enough, attn's own neither
// (naming the fix), no claude, Claude signed out (naming attn host signin); a ! for less than
// it could be: under 4 GB, replies off below tmux 3.7, no hooks, no git,
// little disk, lingering off, an OpenCode attn can start nothing in. No
// OpenCode there, or one with no account or without attn's plugin yet, is
// nothing to fix.
func TestTheNodeDoctorsFindings(t *testing.T) {
	// What it says, each run of spaces one, as columns of any width.
	said := func(l hostLook) string {
		var b strings.Builder
		if err := printFindings(&b, l.findings()); err != nil {
			t.Fatal(err)
		}
		return oneSpace(b.String())
	}
	there := openCodeLook{installed: true, path: "/home/dev/.opencode/bin/opencode", version: "2.6.7", accounts: harness.Accounts{Models: true},
		plugins: "/home/dev/.config/opencode/plugins/attn"}
	got := said(theVM())
	for _, want := range []string{
		"✓ system    " + runtime.GOOS + "/" + runtime.GOARCH + "\n",
		"! machine   2 CPUs and 3.8 GB of memory, where Claude asks for 4 GB\n",
		"✓ shell     bash (/bin/bash), its environment read in 0.3 s, which agents here start in\n",
		"✓ tmux      /usr/local/bin/tmux, tmux 3.8: attn starts agents with it, replies included\n",
		"✓ tmux      /usr/bin/tmux, not used: /usr/bin/tmux is tmux 3.4\n",
		"✓ claude    claude 2.1.322 at /home/dev/.local/bin/claude (on the login PATH alone), signed in (claude.ai)\n",
		"! hooks     not installed in /home/dev/.claude/settings.json; attn host add box --hooks has sessions report",
		"✓ git       git 2.43.0\n",
		"✓ disk      20.0 GB free in /home/dev\n",
		"✓ node      kept by systemd (attn-node.service), lingering on; attn's tmux runs in a scope of its own (attn-tmux-*.scope)\n",
		"✓ opencode  not on the login PATH: https://opencode.ai says how to install it, for its agents here\n",
	} {
		if !strings.Contains(got, oneSpace(want)) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	for _, c := range []struct {
		name string
		set  func(*hostLook)
		want string
	}{
		{"3.4 alone", func(l *hostLook) { l.tmux = l.tmux[1:] },
			"✗ tmux      /usr/bin/tmux is tmux 3.4: attn starts agents in tmux 3.5 or later: put one on the login PATH, which attn tries in order\n"},
		{"3.5", func(l *hostLook) {
			l.tmux = []tmux.Candidate{{Path: "/usr/bin/tmux", Version: tmux.Version{Major: 3, Minor: 5, Name: "3.5a"}}}
		},
			"! tmux      /usr/bin/tmux, tmux 3.5a: attn starts agents with it, but replies need 3.7 or later"},
		{"none", func(l *hostLook) { l.tmux = nil }, "✗ tmux      none on the login PATH"},
		{"attn's own, past 3.4", func(l *hostLook) {
			l.tmux = append(l.tmux[1:], tmux.Candidate{Path: "/home/dev/.attn/tmux/own/3.8a-0123456789ab/tmux",
				Version: tmux.Version{Major: 3, Minor: 8, Name: "3.8a"}, Own: "the system's 3.4 is too old"})
		}, "✓ tmux      /usr/bin/tmux, not used: /usr/bin/tmux is tmux 3.4\n" +
			"✓ tmux      tmux 3.8a, attn's own: the system's 3.4 is too old; attn starts agents with it, replies included\n✓ claude"},
		{"attn's own alone", func(l *hostLook) {
			l.tmux = []tmux.Candidate{{Version: tmux.Version{Major: 3, Minor: 8, Name: "3.8a"}, Own: "the system has none"}}
		}, "which agents here start in\n✓ tmux      tmux 3.8a, attn's own: the system has none; attn starts agents with it, replies included\n✓ claude"},
		{"attn's own can't run", func(l *hostLook) {
			l.tmux = append(l.tmux[1:], tmux.Candidate{Version: tmux.Version{Name: "3.8a"}, Own: "the system's 3.4 is too old", Why: "can't run: exec format error"})
		}, "✗ tmux      /usr/bin/tmux is tmux 3.4: attn starts agents in tmux 3.5 or later: put one on the login PATH, which attn tries in order\n" +
			"✗ tmux      attn's own, 3.8a, can't run: exec format error\n✓ claude"},
		{"none, and attn's own can't run", func(l *hostLook) {
			l.tmux = []tmux.Candidate{{Version: tmux.Version{Name: "3.8a"}, Own: "the system has none", Why: "can't run: exec format error"}}
		}, "✗ tmux      none on the login PATH: install tmux 3.5 or later there (3.7 or later for replies)\n✗ tmux      attn's own, 3.8a, can't run: exec format error\n"},
		{"signed out", func(l *hostLook) { l.auth = harness.Auth{} }, "not signed in: attn host signin box signs it in\n"},
		{"can't tell", func(l *hostLook) {
			l.authErr = &harness.NoAnswer{Err: errors.New("claude auth status exited with status 2")}
		},
			"! claude    claude 2.1.322 at /home/dev/.local/bin/claude (on the login PATH alone); attn can't tell whether it is signed in: claude auth status exited with status 2\n"},
		{"an error that may quote the account", func(l *hostLook) { l.authErr = errors.New(adaptertest.Account) },
			"attn can't tell whether it is signed in: it gave no answer attn can read\n"},
		{"no claude", func(l *hostLook) { l.claude = "" }, "✗ claude    not on the login PATH"},
		{"no login shell", func(l *hostLook) { l.envErr = errors.New("bash timed out") }, "✗ shell     can't read the login shell's environment"},
		{"no git", func(l *hostLook) { l.git = "" }, "! git       not on the login PATH"},
		{"little disk", func(l *hostLook) { l.free = 512 << 20 }, "! disk      0.5 GB free in /home/dev, under 1 GB"},
		{"lingering off", func(l *hostLook) { l.keeping.Lingers, l.keeping.Keeps, l.keeping.Running = false, false, false },
			"! node      lingering is off, so systemd keeps no node: it runs detached; sudo loginctl enable-linger dev there turns it on"},
		{"no systemd", func(l *hostLook) { l.keeping = daemon.Keeping{} }, "✓ node      no systemd: the node runs detached"},
		{"OpenCode", func(l *hostLook) { l.opencode = there },
			"✓ opencode  opencode 2.6.7 at /home/dev/.opencode/bin/opencode; no account connected; attn's plugin goes in as an agent starts\n"},
		{"OpenCode with attn's plugin", func(l *hostLook) {
			l.opencode = there
			l.opencode.accounts, l.opencode.plugin = harness.Accounts{Count: 2, To: []string{"anthropic", "openai"}, Models: true}, opencode.PluginCurrent
		}, "✓ opencode  opencode 2.6.7 at /home/dev/.opencode/bin/opencode; 2 accounts connected (anthropic, openai); attn's plugin in it\n"},
		{"OpenCode where attn didn't install itself", func(l *hostLook) { l.opencode = there; l.opencode.installed = false },
			"✓ opencode  at /home/dev/.opencode/bin/opencode; attn runs its agents only on a host it installed itself on, as attn host add does\n"},
		{"OpenCode 1", func(l *hostLook) { l.opencode = there; l.opencode.version = "1.4.2" },
			"! opencode  opencode 1.4.2 at /home/dev/.opencode/bin/opencode isn't OpenCode 2, which attn supports alone: upgrade it\n"},
		{"OpenCode with no model", func(l *hostLook) { l.opencode = there; l.opencode.accounts = harness.Accounts{} },
			"! opencode  opencode 2.6.7 at /home/dev/.opencode/bin/opencode; no account connected, and no model to run: attn host signin box --harness opencode connects one;"},
		{"OpenCode that won't answer", func(l *hostLook) {
			l.opencode = there
			l.opencode.versionErr, l.opencode.accountsErr = errors.New("it timed out"), &harness.NoAnswer{Err: errors.New("opencode auth exited with status 1")}
		}, "! opencode  /home/dev/.opencode/bin/opencode, which didn't say its version (it timed out); attn can't tell what it has connected: opencode auth exited with status 1;"},
		{"another's plugin in OpenCode", func(l *hostLook) { l.opencode = there; l.opencode.plugin = opencode.PluginForeign },
			"; /home/dev/.config/opencode/plugins/attn holds files attn didn't write, which attn leaves alone: no agent of it starts until they are moved away\n"},
		{"another attn's plugin in OpenCode", func(l *hostLook) { l.opencode = there; l.opencode.plugin = opencode.PluginOther },
			"; another attn's plugin in /home/dev/.config/opencode/plugins/attn: attn host add box --hooks writes this one's where that was attn's own\n"},
	} {
		l := theVM()
		c.set(&l)
		if got := said(l); !strings.Contains(got, oneSpace(c.want)) {
			t.Errorf("%s: no %q in\n%s", c.name, c.want, got)
		}
	}
	if d := diagnosisOf(theVM().findings()); len(d.Findings) != 11 || d.Findings[1].Verdict != "warn" || d.Findings[3].Topic != "tmux" {
		t.Errorf("--json: %+v", d)
	}
}

// attn node doctor is a host's: on a Mac attn doctor checks attn, and a
// daemon's home is the daemon's.
func TestTheNodeDoctorsHome(t *testing.T) {
	h := home.Home{Path: t.TempDir()}
	if err := checkNodeHome(h, "darwin"); err == nil {
		t.Error("on a Mac")
	}
	if err := checkNodeHome(h, "linux"); err != nil {
		t.Errorf("on Linux: %v", err)
	}
	if err := os.WriteFile(h.DB(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkNodeHome(h, "linux"); err == nil {
		t.Error("in a daemon's home")
	}
}

// oneSpace is s with each run of spaces one space.
func oneSpace(s string) string {
	for strings.Contains(s, "  ") {
		s = strings.ReplaceAll(s, "  ", " ")
	}
	return s
}

// Free space is the free blocks times their size, whichever type the
// system gives the size; a negative size is an error, never a huge number.
func TestBytesOf(t *testing.T) {
	if n, err := bytesOf(uint64(10), int64(4096)); err != nil || n != 40960 {
		t.Errorf("Linux's int64: %d, %v", n, err)
	}
	if n, err := bytesOf(uint64(10), uint32(4096)); err != nil || n != 40960 {
		t.Errorf("macOS's uint32: %d, %v", n, err)
	}
	if n, err := bytesOf(uint64(10), int64(-1)); err == nil {
		t.Errorf("a negative size: %d", n)
	}
}
