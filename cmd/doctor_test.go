package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/adapter/adaptertest"
	"github.com/samsar/attn/internal/api"
	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/procutil"
)

// attn doctor --json answers its findings as JSON alone, each with its
// verdict, topic and words, those with no words left out, and exits 0
// even with a failure among them; with --host it is refused.
func TestDoctorJSON(t *testing.T) {
	c := doctorCLI(t)
	c.signedOut = true
	if code := c.run("doctor", "--json"); code != 0 {
		t.Fatalf("exit %d with a failure answered: %s", code, c.stderr.String())
	}
	dec := json.NewDecoder(bytes.NewReader(c.stdout.Bytes()))
	dec.DisallowUnknownFields()
	var d model.Diagnosis
	if err := dec.Decode(&d); err != nil {
		t.Fatalf("not the findings: %v\n%s", err, c.stdout.String())
	}
	if rest := strings.TrimSpace(c.stdout.String()[dec.InputOffset():]); rest != "" {
		t.Errorf("more than the findings on stdout: %q", rest)
	}
	topics := make([]string, 0, len(d.Findings))
	for _, f := range d.Findings {
		topics = append(topics, f.Topic)
		if f.Text == "" || !slices.Contains([]string{model.VerdictPass, model.VerdictWarn, model.VerdictFail}, f.Verdict) {
			t.Errorf("a finding: %+v", f)
		}
	}
	if want := []string{"attn", "hooks", "harnesses", "claude", "signin", "daemon", "login", "transcripts", "transcripts", "search", "keys", "tmux", "hosted"}; !slices.Equal(topics, want) {
		t.Errorf("topics %q, want %q: no chief, errands or hosts with no daemon", topics, want)
	}
	if f := d.Findings[slices.Index(topics, "signin")]; f.Verdict != model.VerdictFail || f.Fix == nil || *f.Fix != (model.Fix{Command: "claude auth login", By: model.FixPerson}) {
		t.Errorf("signed out: %+v, fix %+v", f, f.Fix)
	}
	if f := d.Findings[slices.Index(topics, "hooks")]; f.Fix == nil || *f.Fix != (model.Fix{Command: "attn install hooks", By: model.FixAnyone}) {
		t.Errorf("no hooks: %+v, fix %+v", f, f.Fix)
	}

	c, _ = harnessCLI(t, "")
	if code := c.run("doctor", "--json", "--host", "vm"); code != exitUsage || !strings.Contains(c.stderr.String(), "--json answers for this machine alone") || c.stdout.Len() != 0 {
		t.Errorf("--json with --host: exit %d, stderr %q, stdout %q", code, c.stderr.String(), c.stdout.String())
	}
}

// attn doctor --json answers within the time the daemon gives it: every
// check shares jsonTimeout, Claude's sign-in signInTimeout of it at most,
// and a claude auth status that runs out of time costs the signin line
// alone. Without --json, the sign-in is bound alone.
func TestDoctorJSONInTime(t *testing.T) {
	c := doctorCLI(t)
	c.authTimesOut = true
	if code := c.run("doctor", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
	var d model.Diagnosis
	if err := json.Unmarshal(c.stdout.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	topics := make([]string, 0, len(d.Findings))
	for _, f := range d.Findings {
		topics = append(topics, f.Topic)
	}
	want := model.Finding{Verdict: model.VerdictWarn, Topic: "signin", Text: "can't tell: claude auth status didn't answer in time; run it in a terminal to see why"}
	if !slices.Contains(d.Findings, want) || len(topics) != 13 {
		t.Errorf("findings %+v, want the 13 with %+v", d.Findings, want)
	}
	if left := c.tmux.findLeft; left <= 0 || left > jsonTimeout {
		t.Errorf("tmux found with %s left, want at most %s", left, jsonTimeout)
	}
	if left := c.authLeft; left <= 0 || left > signInTimeout {
		t.Errorf("claude asked with %s left, want at most %s", left, signInTimeout)
	}

	c = doctorCLI(t)
	c.run("doctor")
	if c.tmux.findLeft != 0 || c.authLeft <= 0 || c.authLeft > signInTimeout {
		t.Errorf("without --json, tmux found with %s left, claude asked with %s", c.tmux.findLeft, c.authLeft)
	}
}

// The signin line says what claude auth status says of the claude the
// claude line found: signed in and how, signed out (a failure, which the
// exit says), or that it can't tell; nothing where no claude was found.
func TestDoctorSignIn(t *testing.T) {
	for _, tt := range []struct {
		name      string
		signedOut bool
		authErr   error
		noClaude  bool
		want      string
		code      int
	}{
		{name: "signed in", want: "✓ signin       signed in (claude.ai)\n"},
		{name: "signed out", signedOut: true, want: "✗ signin       not signed in: claude auth login signs it in\n", code: exitFailure},
		{name: "an answer it can't read", authErr: &harness.NoAnswer{Err: errors.New("claude auth status says nothing attn reads of the sign-in")},
			want: "! signin       can't tell: claude auth status says nothing attn reads of the sign-in\n"},
		{name: "an error that may quote it", authErr: errors.New(adaptertest.Account), want: "! signin       can't tell: it gave no answer attn can read\n"},
		{name: "no claude", noClaude: true, code: exitFailure},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := doctorCLI(t)
			c.signedOut, c.authErr = tt.signedOut, tt.authErr
			if tt.noClaude {
				delete(c.onPath, "claude")
			}
			if code := c.run("doctor"); code != tt.code {
				t.Errorf("exit %d, want %d", code, tt.code)
			}
			out := c.stdout.String()
			switch {
			case tt.noClaude && (strings.Contains(out, "signin") || len(c.authAsked) != 0):
				t.Errorf("with no claude, asked %q:\n%s", c.authAsked, out)
			case !tt.noClaude && (!strings.Contains(out, tt.want) || !slices.Equal(c.authAsked, []string{"/opt/test/claude"})):
				t.Errorf("asked %q; no %q in:\n%s", c.authAsked, tt.want, out)
			}
		})
	}
}

// Where the daemon runs, doctor says how its chief is and its errands as
// the daemon says them: off (its errands off with it, whatever they say
// yet), can't start, or not running; a daemon that hosts no chief says
// nothing of either.
func TestDoctorChief(t *testing.T) {
	for _, tt := range []struct {
		name    string
		setting model.ChiefSetting
		tooOld  string
		want    []string
	}{
		{"off", model.ChiefSetting{Off: true}, "", []string{
			"✓ chief        off: config.yaml says chief: off\n",
			"✓ errands      off, since the chief is\n",
		}},
		{"can't start", model.ChiefSetting{}, "Claude 2.1.200 is too old for the desk: upgrade it", []string{
			"! chief        can't start: Claude 2.1.200 is too old for the desk: upgrade it\n",
		}},
		{"not running", model.ChiefSetting{}, "", []string{
			"✓ chief        not running; attn chief starts it, on claude\n",
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := doctorCLI(t)
			set := tt.setting
			s := chiefAPI(t, &deskHarness{tooOld: tt.tooOld}, &set)
			holdLock(t, s.Home)
			c.run("doctor")
			for _, want := range tt.want {
				if !strings.Contains(c.stdout.String(), want) {
					t.Errorf("no %q in:\n%s", want, c.stdout.String())
				}
			}
		})
	}
	c := doctorCLI(t)
	s := startAPI(t, boardRuns(), healthy)
	holdLock(t, s.Home)
	c.run("doctor")
	if out := c.stdout.String(); strings.Contains(out, "chief  ") || strings.Contains(out, "errands  ") {
		t.Errorf("a daemon with no chief:\n%s", out)
	}
}

// The chief's line says how it runs and, while it runs, when it next changes
// shift and why memory's errands wait, where its shift change doesn't say
// so already.
func TestChiefFinding(t *testing.T) {
	running := func(shift model.ChiefShift, waits string) model.Chief {
		return model.Chief{Harness: "claude", Running: true, Lifecycle: &model.ChiefLifecycle{Shift: shift}, Memory: &model.ChiefMemory{Waits: waits}}
	}
	for _, tt := range []struct {
		name string
		ch   model.Chief
		want string
	}{
		{"daily", running(model.ChiefShift{Rule: model.RotateDaily}, ""), "running on claude; a shift change (rotate: daily) once you're away 6 hours"},
		{"due", running(model.ChiefShift{Rule: model.RotateDaily, Due: model.BeganDaily, Waits: "its turn to end"}, "3 to merge"),
			"running on claude; a shift change due, waiting for its turn to end; memory's errands: 3 to merge"},
		{"no shift without memory", running(model.ChiefShift{Rule: model.RotateDaily, Off: "memory's errands are off: chief: errands: in config.yaml"}, "memory's errands are off"),
			"running on claude; no shift change by itself: memory's errands are off: chief: errands: in config.yaml"},
		{"never", running(model.ChiefShift{Rule: model.RotateNever}, ""), "running on claude; no shift change by itself (rotate: never): attn chief --new begins a desk"},
		{"context", running(model.ChiefShift{Rule: model.RotateContext}, ""), "running on claude; a shift change (rotate: context) once its context passes 60% and it is quiet"},
		{"handing off", running(model.ChiefShift{HandingOff: cliNow}, ""), "running on claude; a shift change under way, handing the conversation into memory"},
		{"not running", model.Chief{Harness: "opencode", Memory: &model.ChiefMemory{Waits: "config.yaml leaves memory's errands off"}},
			"not running; attn chief starts it, on opencode"},
	} {
		if got := chiefFinding(tt.ch); got.verdict != pass || got.text != tt.want {
			t.Errorf("%s: %+v, want %q", tt.name, got, tt.want)
		}
	}
}

// The errands line: off, a warning only while the desk runs; paused, a
// warning saying why; on, today's count against the cap.
func TestErrandsFinding(t *testing.T) {
	today := model.ErrandsDay{Count: 12, Cap: 150}
	for _, tt := range []struct {
		name     string
		e        model.Errands
		deskRuns bool
		want     finding
	}{
		{"off, the desk running", model.Errands{Off: "chief: errands: turns them on", Today: today}, true, finding{verdict: warn, topic: "errands", text: "off: chief: errands: turns them on"}},
		{"off, no desk", model.Errands{Off: "chief: errands: turns them on", Today: today}, false, finding{verdict: pass, topic: "errands", text: "off: chief: errands: turns them on"}},
		{"paused", model.Errands{Paused: "5h at 83%", Today: today}, true, finding{verdict: warn, topic: "errands", text: "paused: 5h at 83%; 12 of 150 today"}},
		{"refused, and paused for it", model.Errands{Paused: "codex is signed out: codex login signs in; attn tries again at 15:04", Refused: "codex is signed out: codex login signs in", Today: today}, true,
			finding{verdict: warn, topic: "errands", text: "paused: codex is signed out: codex login signs in; attn tries again at 15:04; 12 of 150 today"}},
		{"refused, its pause over", model.Errands{Refused: "codex is signed out: codex login signs in", Today: today}, true,
			finding{verdict: warn, topic: "errands", text: "the last one was refused: codex is signed out: codex login signs in; the next one due tries again; 12 of 150 today"}},
		{"on", model.Errands{Today: today}, true, finding{verdict: pass, topic: "errands", text: "on: 12 of 150 today"}},
	} {
		if got := errandsFinding(model.Chief{Harness: "claude", Running: tt.deskRuns}, tt.e); got != tt.want {
			t.Errorf("%s: %+v, want %+v", tt.name, got, tt.want)
		}
		// On Codex it says, unless they are off, who gets what they read.
		want := tt.want
		if tt.e.Off == "" {
			want.text += "; on Codex: what they read, Claude agents' text included, goes to OpenAI"
		}
		if got := errandsFinding(model.Chief{Harness: "codex", Running: tt.deskRuns}, tt.e); got != want {
			t.Errorf("on Codex, %s: %+v, want %+v", tt.name, got, want)
		}
	}
}

// heldHosts is a daemon's hosts as a test sets them.
type heldHosts []model.Host

func (heldHosts) For(string) (node.Node, bool) { return nil, false }
func (h heldHosts) Hosts() []model.Host        { return h }

// Where the daemon runs, the hosts line says each host is connected, or
// names each that isn't with its state and why, cut short and cleaned, and
// the command that says more; with no host, nothing. However many are
// down, the line fits the daemon's cut of a finding, naming four and
// counting the rest.
func TestDoctorHosts(t *testing.T) {
	local := model.Host{Name: model.HostLocal, Kind: model.HostKindLocal, State: model.HostConnected}
	since := time.Date(2026, 10, 2, 14, 2, 3, 0, time.UTC)
	vm := model.Host{Name: "vm", Kind: model.HostKindSSH, State: model.HostConnected, SSH: "dev@vm.example"}
	box := model.Host{Name: "box", Kind: model.HostKindExec, State: model.HostConnected}
	offline := box
	offline.State, offline.Since, offline.Why = model.HostOffline, since, "it exited: \x1b[31mexit status 1\x1b[0m "+strings.Repeat("x", 400)
	refused := vm
	refused.State, refused.Why = model.HostRefused, "another attn's node"
	many := heldHosts{local, offline, offline, offline, offline, offline, offline}
	for i := range many[1:] {
		many[i+1].Name = fmt.Sprintf("h%d", i+1)
	}
	for _, tt := range []struct {
		name  string
		hosts heldHosts
		want  string
	}{
		{"none", heldHosts{local}, ""},
		{"all connected", heldHosts{local, vm, box}, "✓ hosts        vm connected; box connected\n"},
		{"one offline", heldHosts{local, vm, offline}, "! hosts        box offline since 14:02:03: it exited: "},
		{"two down", heldHosts{local, refused, offline}, "! hosts        vm refused: another attn's node; box offline since 14:02:03: it exited"},
		{"six down", many, "! hosts        h1 offline since 14:02:03: it exited: "},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := doctorCLI(t)
			n := apitest.NewNode(node.Snapshot{Runs: boardRuns(), Health: healthy})
			s := apitest.Start(t, n, apitest.Options{Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow },
				API: func(o *api.Options) { o.Hosts = tt.hosts }})
			t.Setenv("ATTN_HOME", s.Home)
			holdLock(t, s.Home)
			c.run("doctor")
			out := c.stdout.String()
			line := ""
			for l := range strings.SplitSeq(out, "\n") {
				if strings.Contains(l, " hosts ") {
					line = l + "\n"
				}
			}
			switch {
			case tt.want == "" && line != "":
				t.Errorf("a hosts line with no host: %q", line)
			case !strings.HasPrefix(line, tt.want):
				t.Errorf("hosts line %q, want it to begin %q", line, tt.want)
			case strings.ContainsRune(line, 0x1b) || strings.Contains(line, "dev@vm.example"):
				t.Errorf("hosts line %q holds an escape or a destination", line)
			}
			switch tt.name {
			case "one offline":
				why, _, _ := strings.Cut(strings.TrimPrefix(line, "! hosts        "), "; attn doctor")
				if n := len([]rune(why)); n > maxHostRunes || !strings.HasSuffix(line, "; attn doctor --host box says more\n") {
					t.Errorf("one host down, %d runes: %q", n, line)
				}
			case "two down":
				if !strings.HasSuffix(line, "; attn doctor --host <name> says more of each\n") {
					t.Errorf("two down: %q", line)
				}
			case "six down":
				text := strings.TrimSuffix(strings.TrimPrefix(line, "! hosts        "), "\n")
				if n := len([]rune(text)); n > model.MaxFindingRunes || strings.Contains(text, "h5") ||
					!strings.HasSuffix(text, "; and 2 more not connected; attn doctor --host <name> says more of each") {
					t.Errorf("six down, %d runes: %q", n, text)
				}
			}
		})
	}
}

// doctorCLI is a CLI whose attn and claude are on PATH, over a fresh attn
// home and user home, the claude the environment names, and its home,
// left out, so doctor reads nothing of yours.
func doctorCLI(t *testing.T) *testCLI {
	t.Helper()
	c, _ := harnessCLI(t, "")
	t.Setenv("ATTN_CLAUDE_BIN", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	return c
}

// holdLock holds the daemon's lock of the home at path, as a running
// daemon does, until the test ends.
func holdLock(t *testing.T, path string) {
	t.Helper()
	lock, err := daemon.AcquireLock(home.Home{Path: path}.PIDFile())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lock.Release(); err != nil {
			t.Error(err)
		}
	})
}

// The daemon takes every topic attn doctor says with every harness on: GET
// /v1/doctor serves each finding of a run, and the run says every topic of a
// harness that attn doctor has.
func TestDoctorReadByTheDaemon(t *testing.T) {
	c := doctorCLI(t)
	t.Setenv("CODEX_HOME", t.TempDir()) // without a home, nothing is said of its hooks
	answer := make(chan []byte, 1)
	s := apitest.Start(t, apitest.NewNode(node.Snapshot{Runs: boardRuns(), Health: healthy}), apitest.Options{Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow },
		API: func(o *api.Options) {
			o.Doctor = api.Doctor{Run: func(context.Context, procutil.Cmd) ([]byte, error) { return <-answer, nil }}
		}})
	t.Setenv("ATTN_HOME", s.Home)
	holdLock(t, s.Home)
	var on strings.Builder
	on.WriteString("harnesses:\n")
	for _, k := range config.Known {
		if !k.Always {
			on.WriteString("  " + k.ID + ":\n    enabled: true\n")
		}
	}
	if err := os.WriteFile(home.Home{Path: s.Home}.Config(), []byte(on.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := c.run("doctor", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
	topicsOf := func(findings []model.Finding) []string {
		topics := make([]string, 0, len(findings))
		for _, f := range findings {
			topics = append(topics, f.Topic)
		}
		return topics
	}
	var said model.Diagnosis
	if err := json.Unmarshal(c.stdout.Bytes(), &said); err != nil {
		t.Fatal(err)
	}
	topics := topicsOf(said.Findings)
	for _, topic := range append(adapter.Kinds.IDs(), macTopics...) {
		if !slices.Contains(topics, topic) {
			t.Errorf("attn doctor said %q, nothing of %s", topics, topic)
		}
	}
	answer <- c.stdout.Bytes()
	d, err := s.Client.Doctor(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := topicsOf(d.Findings); !slices.Equal(got, topics) {
		t.Errorf("the daemon read %q of %q: %+v", got, topics, d.Findings)
	}
}

// attn doctor says each harness but Claude of each host connected, where this
// Mac takes it: nothing to fix where it isn't installed or has no account, a
// warning where it has no model to run, or attn's hooks in it wait for you.
func TestDoctorHostsOpenCode(t *testing.T) {
	host := func(name string, hh model.HostHarness) model.Host {
		hh.ID, hh.Name = "opencode", "OpenCode"
		return model.Host{Name: name, Kind: model.HostKindSSH, State: model.HostConnected, SSH: "dev@" + name + ".example",
			Harnesses: []model.HostHarness{{ID: "claude", Name: "Claude Code"}, hh}}
	}
	c := doctorCLI(t)
	n := apitest.NewNode(node.Snapshot{Runs: boardRuns(), Health: healthy})
	s := apitest.Start(t, n, apitest.Options{Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow },
		API: func(o *api.Options) {
			o.Hosts = heldHosts{
				{Name: model.HostLocal, Kind: model.HostKindLocal, State: model.HostConnected},
				host("vm", model.HostHarness{Version: "2.6.7", SignedIn: new(true), Accounts: &model.HostAccounts{Count: 1, To: []string{"anthropic"}}, Hooks: true}),
				{Name: "arc", Kind: model.HostKindSSH, State: model.HostConnected, SSH: "dev@arc.example", Harnesses: []model.HostHarness{
					{ID: "claude", Name: "Claude Code"}, {ID: "third", Name: "Third", Version: "1.1", HooksWaiting: "run third-cli and approve attn's hooks"}}},
				host("lab", model.HostHarness{Missing: true}),
				host("bare", model.HostHarness{Version: "2.6.7", SignedIn: new(false), Accounts: &model.HostAccounts{}}),
				{Name: "old", Kind: model.HostKindSSH, State: model.HostConnected, SSH: "dev@old.example", Harnesses: []model.HostHarness{{ID: "claude", Name: "Claude Code"}}},
			}
		}})
	t.Setenv("ATTN_HOME", s.Home)
	holdLock(t, s.Home)
	c.run("doctor")
	var got []string
	for l := range strings.SplitSeq(c.stdout.String(), "\n") {
		if strings.Contains(l, " opencode ") || strings.Contains(l, " third ") {
			got = append(got, l)
		}
	}
	want := []string{
		"✓ opencode     vm: OpenCode 2.6.7 · 1 account connected (anthropic) · attn's plugin in it",
		"! third        arc: Third 1.1 · attn's hooks in it wait for you: run third-cli and approve attn's hooks",
		"✓ opencode     lab: OpenCode · not installed",
		"! opencode     bare: OpenCode 2.6.7 · no account connected, and no model to run: attn host signin bare --harness opencode · attn's plugin goes in as an agent starts",
	}
	if !slices.Equal(got, want) {
		t.Errorf("printed %q, want %q", got, want)
	}
}
