package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/adapter/adaptertest"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
)

// thirdHooks puts attn's hooks in a new third harness's home, returning their
// file; approve has it run them.
func thirdHooks(t *testing.T, k harness.Kind, attn string, onHost bool) (path string, approve func()) {
	t.Helper()
	dir := t.TempDir()
	path = filepath.Join(dir, "hooks.json")
	if _, err := k.Hooks.Put(harness.Site{In: path, Attn: attn, OnHost: onHost, Backups: t.TempDir(), Now: cliNow}); err != nil {
		t.Fatal(err)
	}
	return path, func() {
		if err := os.WriteFile(filepath.Join(dir, adaptertest.Approved), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// put writes an empty file named name in dir, for the third harness's
// executable to go by.
func put(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// garble has the third harness whose home is dir, broken until now, answer in a
// way its check can't read, and quotes, the account in it.
func garble(t *testing.T, dir string) {
	t.Helper()
	if err := os.Remove(filepath.Join(dir, adaptertest.Broken)); err != nil {
		t.Fatal(err)
	}
	put(t, dir, adaptertest.Garbled)
}

// attn doctor checks a harness attn has no checks for by where it is, how
// attn's hooks stand in it, after those it has checks for: not in, in and
// waiting for you, which says what to do, or run by it; and whether it is
// signed in, which it asks where the harness's own things are, saying nothing
// of what it answers with; nothing where config.yaml doesn't turn it on.
func TestDoctorOnAThirdHarness(t *testing.T) {
	k := adaptertest.Add(t)
	const on = "harnesses:\n  third:\n    enabled: true\n"
	line := func(t *testing.T, config string, set func(c *testCLI)) string {
		t.Helper()
		c, _ := harnessCLI(t, config)
		c.env = []string{adaptertest.HomeEnv + "=" + os.Getenv(adaptertest.HomeEnv)}
		set(c)
		c.run("doctor")
		if out := c.stdout.String() + c.stderr.String(); strings.Contains(out, adaptertest.Account) {
			t.Errorf("the doctor names the account:\n%s", out)
		}
		var topics []string
		var said string
		for l := range strings.SplitSeq(c.stdout.String(), "\n") {
			if fields := strings.Fields(l); len(fields) > 1 {
				topics = append(topics, fields[1])
				if fields[1] == adaptertest.ID {
					said = l
				}
			}
		}
		if i := slices.Index(topics, adaptertest.ID); said != "" && (topics[i-1] != "signin" || topics[i+1] != "daemon") {
			t.Errorf("topics %q", topics)
		}
		return said
	}
	bin := adaptertest.CLI(t, t.TempDir())
	here := func(c *testCLI) { c.onPath[adaptertest.Command] = bin }
	if got := line(t, "harnesses:\n  third:\n    enabled: false\n", here); got != "" {
		t.Errorf("off: %q", got)
	}
	want := "! third        third-cli isn't on your PATH; set ATTN_THIRD_BIN to its path, or give it in config.yaml (harnesses: third: path:)"
	if got := line(t, on, func(*testCLI) {}); got != want {
		t.Errorf("not on PATH: %q\nwant %q", got, want)
	}
	empty := t.TempDir()
	t.Setenv(adaptertest.HomeEnv, empty)
	want = "✗ third        " + bin + " (PATH); attn's hooks not installed in " + filepath.Join(empty, "hooks.json") + ": attn install hooks does it; not signed in: third-cli login --device signs it in"
	if got := line(t, on, here); got != want {
		t.Errorf("no hooks: %q\nwant %q", got, want)
	}
	c, _ := harnessCLI(t, on)
	path, approve := thirdHooks(t, k, c.onPath["attn"], false)
	t.Setenv(adaptertest.HomeEnv, filepath.Dir(path))
	attn := c.onPath["attn"]
	same := func(c *testCLI) { here(c); c.onPath["attn"] = attn }
	put(t, filepath.Dir(path), adaptertest.SignedIn)
	want = "! third        " + bin + " (PATH); attn's hooks in it wait for you: " + adaptertest.Approve + " (" + path + "); signed in"
	if got := line(t, on, same); got != want {
		t.Errorf("waiting: %q\nwant %q", got, want)
	}
	approve()
	want = "✓ third        " + bin + " (PATH); attn's hooks installed in " + path
	if got := line(t, on, same); got != want+"; signed in" {
		t.Errorf("approved: %q\nwant %q", got, want)
	}
	put(t, filepath.Dir(path), adaptertest.Broken)
	want = "! third        " + bin + " (PATH); attn's hooks installed in " + path + "; attn can't tell whether it is signed in: exit status 3"
	if got := line(t, on, same); got != want {
		t.Errorf("no answer: %q\nwant %q", got, want)
	}
	garble(t, filepath.Dir(path))
	want = "! third        " + bin + " (PATH); attn's hooks installed in " + path + "; attn can't tell whether it is signed in: it gave no answer attn can read"
	if got := line(t, on, same); got != want {
		t.Errorf("an answer its adapter quotes: %q\nwant %q", got, want)
	}
}

// A host's doctor looks at Claude and OpenCode, and at a harness it is asked
// of, side by side, in the login shell's environment.
func TestLookAtHost(t *testing.T) {
	k := adaptertest.Add(t)
	h := home.Home{Path: t.TempDir()}
	path, _ := thirdHooks(t, k, h.Bin(), true)
	bin, userHome := t.TempDir(), t.TempDir()
	shell := filepath.Join(bin, "fakesh")
	for file, script := range map[string]string{
		shell:                        "exec /bin/sh -c \"$4\"", // after -l -i -c
		filepath.Join(bin, "claude"): `echo '{"loggedIn": true, "authMethod": "claude.ai"}'`,
	} {
		if err := os.WriteFile(file, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	third := adaptertest.CLI(t, bin)
	put(t, filepath.Dir(path), adaptertest.SignedIn)
	for name, value := range map[string]string{"HOME": userHome, "SHELL": shell, "PATH": bin, "CLAUDE_CONFIG_DIR": "", adaptertest.HomeEnv: filepath.Dir(path)} {
		t.Setenv(name, value)
	}
	l := lookAtHost(t.Context(), h, "box", []string{adaptertest.ID, "unknown"})
	if l.envErr != nil || l.claude != filepath.Join(bin, "claude") || !l.auth.SignedIn || l.settings != filepath.Join(userHome, ".claude", "settings.json") || l.opencode.path != "" {
		t.Errorf("claude at %q (%+v, %v), its settings %q, opencode at %q; the environment: %v", l.claude, l.auth, l.authErr, l.settings, l.opencode.path, l.envErr)
	}
	want := []otherLook{{ID: adaptertest.ID, Name: "at " + third, HooksWaiting: adaptertest.Approve, SignedIn: new(true)}}
	if !reflect.DeepEqual(l.others, want) {
		t.Errorf("others %+v, want %+v", l.others, want)
	}
}

// A host's doctor, asked of a harness attn has no checks for, says where it is
// there, how attn's hooks stand in it, and whether it is signed in, after all
// else.
func TestTheNodeDoctorOnAThirdHarness(t *testing.T) {
	k := adaptertest.Add(t)
	h := home.Home{Path: t.TempDir()}
	path, approve := thirdHooks(t, k, h.Bin(), true)
	bin := adaptertest.CLI(t, t.TempDir())
	said := func(dir, hooksHome string) finding {
		l := theVM()
		l.others = append(l.others, lookAtOther(t.Context(), h, loginShell{path: dir, env: []string{adaptertest.HomeEnv + "=" + hooksHome}, userHome: t.TempDir()}, k))
		all := l.findings()
		if len(all) != len(theVM().findings())+1 {
			t.Errorf("findings %+v", all)
		}
		return all[len(all)-1]
	}
	put(t, filepath.Dir(path), adaptertest.SignedIn)
	at := "at " + bin + " · "
	const out = "not signed in: attn host signin box --harness third · "
	for _, c := range []struct {
		name string
		got  finding
		want finding
	}{
		{"not there", said(t.TempDir(), ""), finding{verdict: pass, topic: "third", text: "third · not installed"}},
		{"no hooks yet", said(filepath.Dir(bin), t.TempDir()), finding{verdict: fail, topic: "third", text: at + out + "attn's hooks go in as an agent starts"}},
		{"waiting", said(filepath.Dir(bin), filepath.Dir(path)), finding{verdict: warn, topic: "third", text: at + "signed in · attn's hooks in it wait for you: " + adaptertest.Approve}},
	} {
		if c.got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, c.got, c.want)
		}
	}
	approve()
	if got := said(filepath.Dir(bin), filepath.Dir(path)); got != (finding{verdict: pass, topic: "third", text: at + "signed in · attn's hooks in it"}) {
		t.Errorf("approved: %+v", got)
	}
	put(t, filepath.Dir(path), adaptertest.Broken)
	if got := said(filepath.Dir(bin), filepath.Dir(path)); got != (finding{verdict: warn, topic: "third", text: at + "attn's hooks in it · attn can't tell whether it is signed in: exit status 3"}) {
		t.Errorf("no answer: %+v", got)
	}
	garble(t, filepath.Dir(path))
	if got := said(filepath.Dir(bin), filepath.Dir(path)); got != (finding{verdict: warn, topic: "third", text: at + "attn's hooks in it · attn can't tell whether it is signed in: it gave no answer attn can read"}) {
		t.Errorf("an answer its adapter quotes: %+v", got)
	}

	// One attn has checks for is said only when asked for as well: an older Mac
	// refuses a topic it doesn't know.
	harnessChecks[k.ID] = harnessCheck{there: func(hostLook) []finding { return []finding{{verdict: pass, topic: k.ID, text: "checked"}} }}
	t.Cleanup(func() { delete(harnessChecks, k.ID) })
	l := theVM()
	if all := l.findings(); len(all) != len(theVM().findings()) || slices.ContainsFunc(all, func(f finding) bool { return f.topic == k.ID }) {
		t.Errorf("unasked: %+v", all)
	}
	l.with = []string{k.ID}
	if all := l.findings(); all[len(all)-1] != (finding{verdict: pass, topic: k.ID, text: "checked"}) {
		t.Errorf("asked: %+v", all)
	}
}

// A host's doctor calls a harness that is signed out there a failure only where nothing
// else can run, if a new sign-in may end one you have: it may be one you don't use there.
func TestSignedOutBesideAnother(t *testing.T) {
	agy := otherLook{ID: model.HarnessAntigravity, Name: "at /opt/agy", SignedIn: new(false)}
	in, out := harness.Auth{SignedIn: true}, harness.Auth{}
	for _, tt := range []struct {
		name string
		look hostLook
		want verdict
	}{
		{"a Claude signed in", hostLook{claude: "/opt/claude", auth: in}, warn},
		{"a Claude that doesn't say", hostLook{claude: "/opt/claude", authErr: errors.New("no answer")}, warn},
		{"a Claude signed out", hostLook{claude: "/opt/claude", auth: out}, fail},
		{"an OpenCode with a model", hostLook{opencode: openCodeLook{installed: true, path: "/opt/opencode", version: "2.6.7", accounts: harness.Accounts{Count: 1, Models: true}}}, warn},
		{"a Codex signed in", hostLook{codex: codexLook{installed: true, path: "/opt/codex", auth: harness.Auth{SignedIn: true}}}, warn},
		{"a Codex signed out", hostLook{codex: codexLook{installed: true, path: "/opt/codex"}}, fail},
		{"nothing else", hostLook{}, fail},
	} {
		l := tt.look
		l.host, l.others = "box", []otherLook{agy}
		found := l.harnessFindings()
		i := slices.IndexFunc(found, func(f finding) bool { return f.topic == model.HarnessAntigravity })
		if i < 0 || found[i].verdict != tt.want || !strings.Contains(found[i].text, "not signed in: attn host signin box --harness antigravity") {
			t.Errorf("beside %s: %+v, want its verdict %v", tt.name, found, tt.want)
		}
	}
}
