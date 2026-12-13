package exe

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/provider"
	"github.com/samsar/attn/internal/provider/providertest"
)

// attnID is this attn's id in the tests, whose tag the fixture's sb1-3fa9c2
// carries.
const attnID = "c-0123456789ab"

// fakeCLI is exe.dev's CLI as a test sets it: each verb's answer, by the
// words after exe.dev, and every argv it was asked to run.
type fakeCLI struct {
	mu      sync.Mutex
	argvs   [][]string
	answers map[string]answer
}

// answer is a call's stdout, and for a failure its exit status and the
// end of its stderr; or err, as procutil.Run would fail.
type answer struct {
	out    string
	code   int
	stderr string
	err    error
}

func (f *fakeCLI) run(_ context.Context, argv, _ []string, _ time.Duration) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.argvs = append(f.argvs, slices.Clone(argv))
	verb := strings.Join(argv[slices.Index(argv, frontDoor)+1:], " ")
	a, ok := f.answers[verb]
	if !ok {
		a = f.answers[strings.Fields(verb)[0]]
	}
	switch {
	case a.err != nil:
		return nil, a.err
	case a.code != 0:
		return nil, &procutil.ExitError{Code: a.code, Tail: a.stderr, Stdout: []byte(a.out)}
	}
	return []byte(a.out), nil
}

// verbs is each call's words after exe.dev, in order.
func (f *fakeCLI) verbs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.argvs))
	for _, argv := range f.argvs {
		out = append(out, strings.Join(argv[slices.Index(argv, frontDoor)+1:], " "))
	}
	return out
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// newFake is exe over a fake CLI listing the fixture, its log to logs.
func newFake(t *testing.T, logs *bytes.Buffer, env ...string) (*Exe, *fakeCLI) {
	t.Helper()
	cli := &fakeCLI{answers: map[string]answer{"ls": {out: fixture(t, "ls-group-tag.json")}}}
	log := slog.New(slog.DiscardHandler)
	if logs != nil {
		log = slog.New(slog.NewTextHandler(logs, nil))
	}
	return newExe(Options{Env: env, Attn: attnID, Slots: provider.NewSlots(4), Log: log}, cli.run), cli
}

// Every call is ssh in batch mode to exe.dev, its options before -- and
// the host, -F where ATTN_SSH_CONFIG names a file, and only checked tokens
// after; a VM's name or an option that fails its pattern is refused before
// any process runs.
func TestTheArgv(t *testing.T) {
	e, cli := newFake(t, nil, "PATH=/usr/bin", "ATTN_SSH_CONFIG=/tmp/attn-test/ssh_config")
	if _, err := e.List(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := []string{"/usr/bin/ssh", "-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=15", "-o", "ConnectionAttempts=1",
		"-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3", "-o", "ControlMaster=no", "-o", "ControlPath=none",
		"-o", "ForwardAgent=no", "-o", "ForwardX11=no", "-o", "ClearAllForwardings=yes", "-o", "PermitLocalCommand=no",
		"-o", "RemoteCommand=none", "-o", "RequestTTY=no", "-o", "LogLevel=ERROR", "-F", "/tmp/attn-test/ssh_config",
		"--", "exe.dev", "ls", "--group=tag", "--json"}
	if !slices.Equal(cli.argvs[0], want) {
		t.Errorf("argv\n%q\nwant\n%q", cli.argvs[0], want)
	}
	plain, plainCLI := newFake(t, nil, "PATH=/usr/bin")
	if _, err := plain.List(t.Context()); err != nil || slices.Contains(plainCLI.argvs[0], "-F") {
		t.Errorf("without ATTN_SSH_CONFIG: %q, %v", plainCLI.argvs[0], err)
	}

	cli.answers["new"] = answer{out: `{"vm_name":"sb2-0a1b2c"}`}
	if _, err := e.Create(t.Context(), provider.Spec{Name: "sb2-0a1b2c", Options: map[string]string{"standalone": "true", "cpu": "4", "memory": "8GiB"}}); err != nil {
		t.Fatal(err)
	}
	if got := cli.verbs()[2]; got != "new --json --no-email --tag=attn-c-0123456789ab --name=sb2-0a1b2c --cpu=4 --memory=8GiB --standalone" {
		t.Errorf("new: %s", got)
	}
	for _, id := range []string{"box", "sb1-3fa9c2"} {
		_ = e.Start(t.Context(), id)
		_ = e.Pause(t.Context(), id)
		_ = e.Destroy(t.Context(), id)
	}
	for _, v := range cli.verbs() {
		for word := range strings.FieldsSeq(v) {
			if !isToken(word) {
				t.Errorf("%q isn't a checked token, in %q", word, v)
			}
		}
	}

	before := len(cli.verbs())
	for _, id := range []string{"-oProxyCommand=x", "Box", "a b", "box;rm", "", strings.Repeat("a", 64), "x'y"} {
		if err := e.Start(t.Context(), id); provider.TypeOf(err) != provider.Refused {
			t.Errorf("start %q: %v", id, err)
		}
		if _, err := e.Reach(t.Context(), id); provider.TypeOf(err) != provider.Refused {
			t.Errorf("reach %q: %v", id, err)
		}
		if _, err := e.Create(t.Context(), provider.Spec{Name: id}); provider.TypeOf(err) != provider.Refused {
			t.Errorf("create %q: %v", id, err)
		}
	}
	if _, err := e.Create(t.Context(), provider.Spec{Name: "sb3-0a1b2c", Options: map[string]string{"image": "x y"}}); provider.TypeOf(err) != provider.Refused {
		t.Errorf("an image with a space: %v", err)
	}
	if after := len(cli.verbs()); after != before {
		t.Errorf("a refused name or option ran %q", cli.verbs()[before:])
	}
}

// isToken reports whether s is a token attn may pass: no space, quote,
// backslash or shell character, and a leading - only as a flag's --.
func isToken(s string) bool {
	return s != "" && !strings.ContainsAny(s, " \t\n'\"\\;&|$`<>()*?") && (!strings.HasPrefix(s, "-") || strings.HasPrefix(s, "--"))
}

// Each status word reads as its table says; paused and pausing read
// asleep where a pause keeps memory and stopped where it keeps the disk; a
// word attn doesn't know reads unknown, its why the word, logged once.
func TestStates(t *testing.T) {
	for _, c := range []struct {
		status string
		keeps  string
		want   model.MachineState
	}{
		{"running", pauseKeeps, model.MachineRunning},
		{"paused", "memory", model.MachineAsleep},
		{"pausing", "memory", model.MachineAsleep},
		{"paused", "disk", model.MachineStopped},
		{"pausing", "disk", model.MachineStopped},
		{"stopped", pauseKeeps, model.MachineStopped},
		{"stopping", pauseKeeps, model.MachineStopped},
		{"creating", pauseKeeps, model.MachineStarting},
		{"starting", pauseKeeps, model.MachineStarting},
		{"resuming", pauseKeeps, model.MachineStarting},
		{"restarting", pauseKeeps, model.MachineStarting},
		{"deleting", pauseKeeps, model.MachineMissing},
		{"error", pauseKeeps, model.MachineError},
		{"failed", pauseKeeps, model.MachineError},
		{"hibernating", pauseKeeps, model.MachineUnknown},
		{"Running", pauseKeeps, model.MachineUnknown},
		{"", pauseKeeps, model.MachineUnknown},
	} {
		if got := stateOf(c.status, c.keeps); got != c.want {
			t.Errorf("%q with a pause keeping %s: %s, want %s", c.status, c.keeps, got, c.want)
		}
	}
	var logs bytes.Buffer
	e, _ := newFake(t, &logs)
	for range 3 {
		machines, err := e.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if m := machines[2]; m.State != model.MachineUnknown || m.Why != "hibernating" {
			t.Errorf("scratch: %+v", m)
		}
	}
	if n := strings.Count(logs.String(), "provider status unknown"); n != 1 || !strings.Contains(logs.String(), "status=hibernating") {
		t.Errorf("logged %d times:\n%s", n, logs.String())
	}
}

// List reads ls --group=tag's answer into machines: each VM's name, state,
// location and kind, attn's where it carries this attn's tag, the fields
// attn doesn't read ignored; and reaches each as its ssh_dest says, its
// aliases the routing host as vm+<name> and its own ssh_host, never the
// routing host alone. An empty list is none; anything else is broken.
func TestListFixtures(t *testing.T) {
	e, cli := newFake(t, nil)
	machines, err := e.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := []provider.Machine{
		{ID: "box", Name: "box", State: model.MachineRunning, Location: "box (lon)", Kind: "dedicated"},
		{ID: "sb1-3fa9c2", Name: "sb1-3fa9c2", State: model.MachineAsleep, Location: "sb1-3fa9c2 (lon)", Kind: "standalone", Ours: true},
		{ID: "scratch", Name: "scratch", State: model.MachineUnknown, Location: "scratch", Kind: "dedicated", Why: "hibernating"},
	}
	if !slices.Equal(machines, want) {
		t.Errorf("machines\n%+v\nwant\n%+v", machines, want)
	}
	for id, dest := range map[string]string{"box": "box.exe.xyz", "sb1-3fa9c2": "vm+sb1-3fa9c2@vm.exe.xyz"} {
		if r, err := e.Reach(t.Context(), id); err != nil || r.SSH == nil || r.SSH.Destination != dest || r.Exec != nil {
			t.Errorf("reach %s: %+v, %v", id, r, err)
		}
	}
	for id, want := range map[string][]string{
		"box":        {"vm+box@vm.exe.xyz", "box.exe.xyz"},
		"sb1-3fa9c2": {"vm+sb1-3fa9c2@vm.exe.xyz"},
		"scratch":    {"vm+scratch@vm.exe.xyz"},
		"unlisted":   nil,
	} {
		if got := e.Aliases(id); !slices.Equal(got, want) {
			t.Errorf("aliases of %s: %q, want %q", id, got, want)
		}
	}
	if n := len(cli.verbs()); n != 1 {
		t.Errorf("a cached reach ran %q", cli.verbs())
	}

	other, otherCLI := newFake(t, nil)
	otherCLI.answers["ls --json box"] = answer{out: `{"vms":[{"vm_name":"box","status":"running","ssh_dest":"box.exe.xyz"},{"vm_name":"box2","status":"running","ssh_dest":"x.exe.xyz"}]}`}
	otherCLI.answers["ls --json gone"] = answer{out: fixture(t, "ls-empty.json")}
	if r, err := other.Reach(t.Context(), "box"); err != nil || r.SSH.Destination != "box.exe.xyz" {
		t.Errorf("an uncached reach: %+v, %v", r, err)
	}
	if _, err := other.Reach(t.Context(), "box"); err != nil || len(otherCLI.verbs()) != 1 {
		t.Errorf("reach again: %v, ran %q", err, otherCLI.verbs())
	}
	if _, err := other.Reach(t.Context(), "gone"); provider.TypeOf(err) != provider.NotFound {
		t.Errorf("reach of a VM ls doesn't name: %v", err)
	}

	for _, c := range []struct {
		name, out string
		want      provider.ErrorType
		n         int
	}{
		{"none", `{"vms":[]}`, "", 0},
		{"none, grouped", `{"group_by":"tag","groups":[],"vms":[]}`, "", 0},
		{"no tags at all", `{"group_by":"tag","groups":[{"label":"Untagged","vm_names":["a"]}],"vms":[{"vm_name":"a","status":"running"}]}`, "", 1},
		{"a tag named Untagged", `{"groups":[{"label":"Untagged","vm_names":["a"]}],"vms":[{"vm_name":"a","status":"running"}]}`, "", 1},
		{"VMs without their groups", `{"vms":[{"vm_name":"a","status":"running"}]}`, provider.Broken, 0},
		{"no vms", `{"group_by":"tag"}`, provider.Broken, 0},
		{"null vms", `{"vms":null}`, provider.Broken, 0},
		{"a VM without a name", `{"groups":[],"vms":[{"status":"running"}]}`, provider.Broken, 0},
		{"a name of the wrong type", `{"groups":[],"vms":[{"vm_name":7}]}`, provider.Broken, 0},
		{"malformed", `{"vms":[`, provider.Broken, 0},
		{"two answers", `{"vms":[]}{"vms":[]}`, provider.Broken, 0},
		{"an array", `[]`, provider.Broken, 0},
		{"nothing", ``, provider.Broken, 0},
		{"text", `no VMs`, provider.Broken, 0},
	} {
		e, cli := newFake(t, nil)
		cli.answers["ls"] = answer{out: c.out}
		machines, err := e.List(t.Context())
		if provider.TypeOf(err) != c.want || len(machines) != c.n {
			t.Errorf("%s: %d machines, %v; want %d, %q", c.name, len(machines), err, c.n, c.want)
		}
		if c.name == "a tag named Untagged" && machines[0].Ours {
			t.Errorf("%s: attn's", c.name)
		}
	}

	big, bigCLI := newFake(t, nil)
	bigCLI.answers["ls"] = answer{err: procutil.ErrOutputTooLarge}
	if _, err := big.List(t.Context()); provider.TypeOf(err) != provider.Broken || !strings.Contains(err.Error(), "over 1048576 bytes") {
		t.Errorf("an answer past its cap: %v", err)
	}
	over := runProcessCapped(t)
	if !errors.Is(over, procutil.ErrOutputTooLarge) {
		t.Errorf("1 MiB and a byte: %v", over)
	}
}

// runProcessCapped runs a command writing 1 MiB and a byte through
// runProcess, as List would.
func runProcessCapped(t *testing.T) error {
	t.Helper()
	script := filepath.Join(t.TempDir(), "flood")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nhead -c 1048577 /dev/zero\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := runProcess(t.Context(), []string{script}, []string{"PATH=/usr/bin:/bin"}, 10*time.Second)
	return err
}

// A call's failure is typed by its exit status and words: ssh refusing
// attn's login, or an account that needs a plan, needs you; any other ssh
// failure is transient; a VM exe.dev doesn't have is not-found; too many
// calls a limit, with the wait it names; any other JSON error refused; an
// answer attn can't use broken; and anything else transient for a read and
// refused for a change.
func TestErrors(t *testing.T) {
	for _, c := range []struct {
		name  string
		a     answer
		verb  string
		want  provider.ErrorType
		why   string
		retry time.Duration
	}{
		{"refused login", answer{code: 255, stderr: "dev@exe.dev: Permission denied (publickey)."}, "ls", provider.NeedsYou, "ssh exe.dev refuses attn's login: run ssh exe.dev once by hand", 0},
		{"unknown host key", answer{code: 255, stderr: "Host key verification failed."}, "ls", provider.NeedsYou, "run ssh exe.dev once by hand", 0},
		{"a changed host key", answer{code: 255, stderr: "@@@ WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED! @@@"}, "ls", provider.NeedsYou, "run ssh exe.dev once by hand", 0},
		{"another ssh failure", answer{code: 255, stderr: "ssh: connect to host exe.dev port 22: Network is unreachable"}, "ls", provider.Transient, "Network is unreachable", 0},
		{"registration", answer{code: 1, stderr: "Please complete registration at https://exe.dev"}, "ls", provider.NeedsYou, "exe.dev needs you: Please complete registration", 0},
		{"a plan", answer{code: 1, out: `{"error":"Choose a plan to make more VMs"}`}, "new", provider.NeedsYou, "Choose a plan", 0},
		{"not found", answer{code: 1, out: `{"error":"vm sb9 not found"}`}, "pause", provider.NotFound, "vm sb9 not found", 0},
		{"too many", answer{code: 1, stderr: "429 Too Many Requests: retry after 90 seconds"}, "ls", provider.Limit, "Too Many Requests", 90 * time.Second},
		{"too many, for long", answer{code: 1, stderr: "rate limited; Retry-After: 99999"}, "ls", provider.Limit, "rate limited", time.Hour},
		{"a JSON error", answer{code: 1, out: `{"error":{"code":"quota"}}`}, "ls", provider.Refused, `{"code":"quota"}`, 0},
		{"a JSON error, exit 0", answer{out: `{"error":"disk full"}`}, "ls", provider.Refused, "disk full", 0},
		{"a read's other failure", answer{code: 2, stderr: "internal error"}, "ls", provider.Transient, "internal error", 0},
		{"a change's other failure", answer{code: 2, stderr: "internal error"}, "pause", provider.Refused, "internal error", 0},
		{"no ssh", answer{err: errors.New("fork/exec /usr/bin/ssh: no such file or directory")}, "ls", provider.Broken, "ssh exe.dev didn't run", 0},
	} {
		e, cli := newFake(t, nil)
		if c.verb != "ls" {
			cli.answers[c.verb] = c.a
		} else {
			cli.answers["ls"] = c.a
		}
		var err error
		switch c.verb {
		case "ls":
			_, err = e.List(t.Context())
		case "new":
			_, err = e.Create(t.Context(), provider.Spec{Name: "sb2-0a1b2c"})
		case "pause":
			err = e.Pause(t.Context(), "box")
		}
		pe, _ := errors.AsType[*provider.Error](err)
		if provider.TypeOf(err) != c.want || pe == nil || !strings.Contains(pe.Why, c.why) || pe.RetryAfter != c.retry {
			t.Errorf("%s: %#v; want %s, saying %q, retry after %s", c.name, err, c.want, c.why, c.retry)
		}
	}

	// A call past its time is Calls' to type (broken): its process was cut
	// as its ctx ended, which exe passes on as it is.
	e, cli := newFake(t, nil)
	cli.answers["ls"] = answer{err: context.DeadlineExceeded}
	if _, err := e.List(t.Context()); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a timeout: %v", err)
	}
}

// A VM is attn's where ls --group=tag puts it in the group of this attn's
// tag, labelled as exe.dev labels a tag, #attn-c-…, or bare: every VM of
// that group, as exe.dev answers with two of them; never one of another
// attn's tag, of a tag that only begins with it or is marked twice, or
// Untagged.
func TestTheTagsGroup(t *testing.T) {
	e, cli := newFake(t, nil)
	cli.answers["ls"] = answer{out: `{"group_by":"tag","groups":[{"label":"#attn-c-0123456789ab","vm_names":["sb1-0a1b2c","sb1-3fa9c2"]},` +
		`{"label":"Untagged","vm_names":["box"]}],"vms":[{"vm_name":"box","status":"running"},{"vm_name":"sb1-0a1b2c","status":"running"},` +
		`{"vm_name":"sb1-3fa9c2","status":"running"}]}`}
	machines, err := e.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ours := map[string]bool{}
	for _, m := range machines {
		ours[m.ID] = m.Ours
	}
	if want := map[string]bool{"box": false, "sb1-0a1b2c": true, "sb1-3fa9c2": true}; !maps.Equal(ours, want) {
		t.Errorf("attn's: %v, want %v", ours, want)
	}

	for _, c := range []struct {
		label string
		ours  bool
	}{
		{"#attn-c-0123456789ab", true},
		{"attn-c-0123456789ab", true},
		{"#attn-c-ffffffffffff", false},
		{"#attn-c-0123456789ab-x", false},
		{"##attn-c-0123456789ab", false},
		{"Untagged", false},
		{"#Untagged", false},
	} {
		e, cli := newFake(t, nil)
		cli.answers["ls"] = answer{out: `{"group_by":"tag","groups":[{"label":"` + c.label + `","vm_names":["sb1-0a1b2c"]}],` +
			`"vms":[{"vm_name":"sb1-0a1b2c","status":"running"}]}`}
		machines, err := e.List(t.Context())
		if err != nil || len(machines) != 1 || machines[0].Ours != c.ours {
			t.Errorf("%q: %+v, %v; want attn's %t", c.label, machines, err, c.ours)
		}
	}
}

// Create is idempotent by name: a VM of that name attn made is returned
// with no new, one attn didn't make refused; it passes the options attn
// takes and refuses the rest by name, and tags what it makes as this
// attn's.
func TestCreate(t *testing.T) {
	e, cli := newFake(t, nil)
	m, err := e.Create(t.Context(), provider.Spec{Name: "sb1-3fa9c2"})
	if err != nil || !m.Ours || m.State != model.MachineAsleep || slices.ContainsFunc(cli.verbs(), func(v string) bool { return strings.HasPrefix(v, "new") }) {
		t.Errorf("attn's own: %+v, %v; ran %q", m, err, cli.verbs())
	}
	if _, err := e.Create(t.Context(), provider.Spec{Name: "box"}); provider.TypeOf(err) != provider.Refused || !strings.Contains(err.Error(), "didn't make") {
		t.Errorf("one attn didn't make: %v", err)
	}

	cli.answers["new"] = answer{out: `{}`}
	m, err = e.Create(t.Context(), provider.Spec{Name: "sb2-0a1b2c", Options: map[string]string{"standalone": "true", "image": "ghcr.io/x/y:1@sha256:ab",
		"cpu": "32", "memory": "512M", "disk": "20GB", "egress": "integrations"}})
	if err != nil || m != (provider.Machine{ID: "sb2-0a1b2c", Name: "sb2-0a1b2c", State: model.MachineStarting, Location: "sb2-0a1b2c", Ours: true}) {
		t.Errorf("made: %+v, %v", m, err)
	}
	made := slices.IndexFunc(cli.verbs(), func(v string) bool { return strings.HasPrefix(v, "new") })
	if made < 0 || cli.verbs()[made] != "new --json --no-email --tag=attn-c-0123456789ab --name=sb2-0a1b2c --cpu=32 --disk=20GB --egress=integrations "+
		"--image=ghcr.io/x/y:1@sha256:ab --memory=512M --standalone" {
		t.Errorf("new: %q", cli.verbs())
	}

	for _, c := range []struct {
		options map[string]string
		says    string
	}{
		{map[string]string{"setup-script": "curl x | sh"}, "attn doesn't pass setup-script to exe"},
		{map[string]string{"env": "TOKEN=x"}, "attn doesn't pass env"},
		{map[string]string{"prompt": "hi"}, "attn doesn't pass prompt"},
		{map[string]string{"integration": "gh"}, "attn doesn't pass integration"},
		{map[string]string{"registry-auth": "u:p"}, "attn doesn't pass registry-auth"},
		{map[string]string{"comment": "x"}, "attn doesn't pass comment"},
		{map[string]string{"pool": "p"}, "attn doesn't pass pool"},
		{map[string]string{"region": "lon-9"}, `exe takes no option "region" from attn`},
		{map[string]string{"standalone": "yes"}, "exe takes no such standalone"},
		{map[string]string{"cpu": "0"}, "exe takes no such cpu"},
		{map[string]string{"cpu": "33"}, "exe takes no such cpu"},
		{map[string]string{"cpu": "04"}, "exe takes no such cpu"},
		{map[string]string{"memory": "8 GB"}, "exe takes no such memory"},
		{map[string]string{"disk": "1TB"}, "exe takes no such disk"},
		{map[string]string{"egress": "none"}, "exe takes no such egress"},
		{map[string]string{"image": "--privileged x"}, "exe takes no such image"},
	} {
		before := len(cli.verbs())
		if err := e.CheckOptions(c.options); provider.TypeOf(err) != provider.Refused || !strings.Contains(err.Error(), c.says) || len(cli.verbs()) != before {
			t.Errorf("checked, %v: %v; ran %q", c.options, err, cli.verbs()[before:])
		}
		_, err := e.Create(t.Context(), provider.Spec{Name: "sb4-0a1b2c", Options: c.options})
		if provider.TypeOf(err) != provider.Refused || !strings.Contains(err.Error(), c.says) || len(cli.verbs()) != before {
			t.Errorf("%v: %v; ran %q", c.options, err, cli.verbs()[before:])
		}
		for _, v := range c.options {
			if strings.Contains(err.Error(), v) && len(v) > 2 {
				t.Errorf("%v: its value is in the error: %v", c.options, err)
			}
		}
	}
	if err := e.CheckOptions(map[string]string{"standalone": "true", "cpu": "2"}); err != nil {
		t.Errorf("options new takes: %v", err)
	}
	untagged := newExe(Options{Slots: provider.NewSlots(1)}, cli.run)
	if _, err := untagged.Create(t.Context(), provider.Spec{Name: "sb5-0a1b2c"}); provider.TypeOf(err) != provider.Refused {
		t.Errorf("without an attn id: %v", err)
	}
}

// Of new's options, standalone alone is one a person turns on; each option
// it offers is one new takes.
func TestOptions(t *testing.T) {
	e := New(Options{Log: slog.New(slog.DiscardHandler)})
	want := []provider.Option{{Name: "standalone", Kind: provider.OptionFlag,
		Words: "billed by the second while it runs, not for CPU and memory while paused; your plan must allow it"}}
	if got := e.Options(); !slices.Equal(got, want) {
		t.Errorf("options %+v, want %+v", got, want)
	}
	if err := e.CheckOptions(map[string]string{"standalone": "true"}); err != nil {
		t.Error(err)
	}
}

// Start of a running VM, pause of a paused one and destroy of one exe.dev
// doesn't list, or is deleting, run nothing but the List; the rest run
// their verb on the VM.
func TestLifecycleIsIdempotent(t *testing.T) {
	for _, c := range []struct {
		name string
		do   func(*Exe) error
		want []string
		err  provider.ErrorType
	}{
		{"start a running VM", func(e *Exe) error { return e.Start(t.Context(), "box") }, []string{"ls --group=tag --json"}, ""},
		{"start a paused VM", func(e *Exe) error { return e.Start(t.Context(), "sb1-3fa9c2") }, []string{"ls --group=tag --json", "resume --json sb1-3fa9c2"}, ""},
		{"pause a paused VM", func(e *Exe) error { return e.Pause(t.Context(), "sb1-3fa9c2") }, []string{"ls --group=tag --json"}, ""},
		{"pause a running VM", func(e *Exe) error { return e.Pause(t.Context(), "box") }, []string{"ls --group=tag --json", "pause --json box"}, ""},
		{"destroy a VM exe doesn't list", func(e *Exe) error { return e.Destroy(t.Context(), "gone") }, []string{"ls --group=tag --json"}, ""},
		{"destroy a VM", func(e *Exe) error { return e.Destroy(t.Context(), "sb1-3fa9c2") }, []string{"ls --group=tag --json", "rm --json sb1-3fa9c2"}, ""},
		{"start a VM exe doesn't list", func(e *Exe) error { return e.Start(t.Context(), "gone") }, []string{"ls --group=tag --json"}, provider.NotFound},
		{"pause a VM exe doesn't list", func(e *Exe) error { return e.Pause(t.Context(), "gone") }, []string{"ls --group=tag --json"}, provider.NotFound},
	} {
		e, cli := newFake(t, nil)
		if err := c.do(e); provider.TypeOf(err) != c.err || !slices.Equal(cli.verbs(), c.want) {
			t.Errorf("%s: %v, ran %q; want %q", c.name, err, cli.verbs(), c.want)
		}
	}
	deleting, cli := newFake(t, nil)
	cli.answers["ls"] = answer{out: `{"groups":[],"vms":[{"vm_name":"sb1","status":"deleting"}]}`}
	if err := deleting.Destroy(t.Context(), "sb1"); err != nil || len(cli.verbs()) != 1 {
		t.Errorf("destroy a VM being deleted: %v, ran %q", err, cli.verbs())
	}
	if err := deleting.Stop(t.Context(), "sb1"); provider.TypeOf(err) != provider.Unsupported {
		t.Errorf("stop: %v", err)
	}
}

// A call waits for a slot within its own time; one that gets none runs
// nothing, and Calls answers it as ErrNoSlot, no failure of exe's.
func TestASlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		slots := provider.NewSlots(1)
		release, err := slots.Take(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		cli := &fakeCLI{answers: map[string]answer{"ls": {out: `{"vms":[]}`}}}
		calls := provider.NewCalls(Name, newExe(Options{Attn: attnID, Slots: slots}, cli.run), slog.New(slog.DiscardHandler))
		start := time.Now()
		_, err = calls.List(t.Context())
		if !errors.Is(err, provider.ErrNoSlot) || provider.TypeOf(err) != "" || time.Since(start) != readWait || len(cli.verbs()) != 0 {
			t.Errorf("no slot: %v (%q) after %s, ran %q", err, provider.TypeOf(err), time.Since(start), cli.verbs())
		}
	})
}

// exe passes the contract every provider passes, over a fake CLI.
func TestContract(t *testing.T) {
	e, _ := newFake(t, nil)
	providertest.Contract(t, e)
}

// A token exe.dev or ssh says, in stderr or a JSON error, reaches neither
// the call's error nor the log: Calls redacts the why before either.
func TestATokenInItsWords(t *testing.T) {
	const planted = "0123456789abcdef0123456789abcdef01234567" // a credential, made up
	for _, a := range []answer{
		{code: 255, stderr: "kex_exchange_identification: token=" + planted},
		{code: 1, out: `{"error":"bad key ` + planted + `"}`},
		{code: 2, stderr: "Authorization: Bearer " + planted},
	} {
		var logs bytes.Buffer
		e, cli := newFake(t, nil)
		cli.answers["ls"] = a
		calls := provider.NewCalls(Name, e, slog.New(slog.NewJSONHandler(&logs, nil)))
		_, err := calls.List(t.Context())
		if err == nil || strings.Contains(err.Error(), planted) || strings.Contains(logs.String(), planted) || !strings.Contains(logs.String(), `"why"`) {
			t.Errorf("%+v: %v\n%s", a, err, logs.String())
		}
	}
}
