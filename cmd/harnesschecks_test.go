package cmd

import (
	"os"
	"path/filepath"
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

// executableAt writes an executable file named name in a folder of its own.
func executableAt(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// attn doctor checks a harness attn has no checks for by where it is and how
// attn's hooks stand in it, after those it has checks for: not in, in and
// waiting for you, which says what to do, or run by it; nothing where
// config.yaml doesn't turn it on.
func TestDoctorOnAThirdHarness(t *testing.T) {
	k := adaptertest.Add(t)
	const on = "harnesses:\n  third:\n    enabled: true\n"
	line := func(t *testing.T, config string, set func(c *testCLI)) string {
		t.Helper()
		c, _ := harnessCLI(t, config)
		set(c)
		c.run("doctor")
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
	bin := executableAt(t, adaptertest.Command)
	here := func(c *testCLI) { c.onPath[adaptertest.Command] = bin }
	if got := line(t, "", here); got != "" {
		t.Errorf("off: %q", got)
	}
	want := "! third        third-cli isn't on your PATH; set ATTN_THIRD_BIN to its path, or give it in config.yaml (harnesses: third: path:)"
	if got := line(t, on, func(*testCLI) {}); got != want {
		t.Errorf("not on PATH: %q\nwant %q", got, want)
	}
	empty := t.TempDir()
	t.Setenv(adaptertest.HomeEnv, empty)
	want = "! third        " + bin + " (PATH); attn's hooks not installed in " + filepath.Join(empty, "hooks.json") + ": attn install hooks does it"
	if got := line(t, on, here); got != want {
		t.Errorf("no hooks: %q\nwant %q", got, want)
	}
	c, _ := harnessCLI(t, on)
	path, approve := thirdHooks(t, k, c.onPath["attn"], false)
	t.Setenv(adaptertest.HomeEnv, filepath.Dir(path))
	attn := c.onPath["attn"]
	same := func(c *testCLI) { here(c); c.onPath["attn"] = attn }
	want = "! third        " + bin + " (PATH); attn's hooks in it wait for you: " + adaptertest.Approve + " (" + path + ")"
	if got := line(t, on, same); got != want {
		t.Errorf("waiting: %q\nwant %q", got, want)
	}
	approve()
	want = "✓ third        " + bin + " (PATH); attn's hooks installed in " + path
	if got := line(t, on, same); got != want {
		t.Errorf("approved: %q\nwant %q", got, want)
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
		shell:                                   "exec /bin/sh -c \"$4\"", // after -l -i -c
		filepath.Join(bin, "claude"):            `echo '{"loggedIn": true, "authMethod": "claude.ai"}'`,
		filepath.Join(bin, adaptertest.Command): "exit 1",
	} {
		if err := os.WriteFile(file, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, value := range map[string]string{"HOME": userHome, "SHELL": shell, "PATH": bin, "CLAUDE_CONFIG_DIR": "", adaptertest.HomeEnv: filepath.Dir(path)} {
		t.Setenv(name, value)
	}
	l := lookAtHost(t.Context(), h, "box", []string{adaptertest.ID, "unknown"})
	if l.envErr != nil || l.claude != filepath.Join(bin, "claude") || !l.auth.SignedIn || l.settings != filepath.Join(userHome, ".claude", "settings.json") || l.opencode.path != "" {
		t.Errorf("claude at %q (%+v, %v), its settings %q, opencode at %q; the environment: %v", l.claude, l.auth, l.authErr, l.settings, l.opencode.path, l.envErr)
	}
	if want := (model.HostHarness{ID: adaptertest.ID, Name: "at " + filepath.Join(bin, adaptertest.Command), HooksWaiting: adaptertest.Approve}); !slices.Equal(l.others, []model.HostHarness{want}) {
		t.Errorf("others %+v, want %+v", l.others, want)
	}
}

// A host's doctor, asked of a harness attn has no checks for, says where it is
// there and how attn's hooks stand in it, after all else.
func TestTheNodeDoctorOnAThirdHarness(t *testing.T) {
	k := adaptertest.Add(t)
	h := home.Home{Path: t.TempDir()}
	path, approve := thirdHooks(t, k, h.Bin(), true)
	bin := executableAt(t, adaptertest.Command)
	said := func(dir, hooksHome string) finding {
		l := theVM()
		l.others = append(l.others, lookAtOther(h, loginShell{path: dir, env: []string{adaptertest.HomeEnv + "=" + hooksHome}, userHome: t.TempDir()}, k))
		all := l.findings()
		if len(all) != len(theVM().findings())+1 {
			t.Errorf("findings %+v", all)
		}
		return all[len(all)-1]
	}
	at := "at " + bin + " · "
	for _, c := range []struct {
		name string
		got  finding
		want finding
	}{
		{"not there", said(t.TempDir(), ""), finding{pass, "third", "third · not installed"}},
		{"no hooks yet", said(filepath.Dir(bin), t.TempDir()), finding{pass, "third", at + "attn's hooks go in as an agent starts"}},
		{"waiting", said(filepath.Dir(bin), filepath.Dir(path)), finding{warn, "third", at + "attn's hooks in it wait for you: " + adaptertest.Approve}},
	} {
		if c.got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, c.got, c.want)
		}
	}
	approve()
	if got := said(filepath.Dir(bin), filepath.Dir(path)); got != (finding{pass, "third", at + "attn's hooks in it"}) {
		t.Errorf("approved: %+v", got)
	}

	// One attn has checks for is said only when asked for as well: an older Mac
	// refuses a topic it doesn't know.
	harnessChecks[k.ID] = harnessCheck{there: func(hostLook) []finding { return []finding{{pass, k.ID, "checked"}} }}
	t.Cleanup(func() { delete(harnessChecks, k.ID) })
	l := theVM()
	if all := l.findings(); len(all) != len(theVM().findings()) || slices.ContainsFunc(all, func(f finding) bool { return f.topic == k.ID }) {
		t.Errorf("unasked: %+v", all)
	}
	l.with = []string{k.ID}
	if all := l.findings(); all[len(all)-1] != (finding{pass, k.ID, "checked"}) {
		t.Errorf("asked: %+v", all)
	}
}
