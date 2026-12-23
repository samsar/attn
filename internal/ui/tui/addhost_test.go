package tui

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// fakeAttn is attn's commands as the board runs them: each is a child the
// test has say things and end.
type fakeAttn struct {
	ran []*fakeChild
	err error // fails the next start
}

func (a *fakeAttn) run(args []string, stdout, stderr io.Writer) (Child, error) {
	if a.err != nil {
		return nil, a.err
	}
	c := &fakeChild{args: args, stdout: stdout, stderr: stderr, ended: make(chan error, 1)}
	a.ran = append(a.ran, c)
	return c, nil
}

func (a *fakeAttn) last() *fakeChild { return a.ran[len(a.ran)-1] }

type fakeChild struct {
	args           []string
	stdout, stderr io.Writer
	ended          chan error
	signals        []string
	// interrupted and killed are what the child does as it is asked to stop
	// and killed, nil for nothing.
	interrupted, killed func()
}

func (c *fakeChild) Wait() error { return <-c.ended }

func (c *fakeChild) Interrupt() error {
	c.signals = append(c.signals, "interrupt")
	if c.interrupted != nil {
		c.interrupted()
	}
	return nil
}

func (c *fakeChild) Kill() error {
	c.signals = append(c.signals, "kill")
	if c.killed != nil {
		c.killed()
	}
	return nil
}

// say writes lines on the child's stdout, sayErr on its stderr.
func (c *fakeChild) say(t *testing.T, lines ...string) {
	t.Helper()
	writeLines(t, c.stdout, lines)
}

func (c *fakeChild) sayErr(t *testing.T, lines ...string) {
	t.Helper()
	writeLines(t, c.stderr, lines)
}

func writeLines(t *testing.T, w io.Writer, lines []string) {
	t.Helper()
	for _, l := range lines {
		if n, err := io.WriteString(w, l+"\n"); err != nil || n != len(l)+1 {
			t.Fatalf("wrote %d of %q: %v", n, l, err)
		}
	}
}

var (
	fakeProvider = model.Provider{Name: "fake", Capabilities: []string{"create", "destroy"}, MaxCreated: 3}
	errExit1     = errors.New("exit status 1")
)

// addModel is Hosts at w×h, holding someHosts, whose board runs attn's
// commands through the fake returned.
func addModel(t *testing.T, w, h int) (Model, *fakeAPI, *fakeAttn) {
	t.Helper()
	m, api := hostsModel(t, w, h, false)
	attn := &fakeAttn{}
	m.runs.attn = attn.run
	return switchBy(t, m, "3"), api, attn
}

// serve changes what the daemon serves and has the board read it.
func serve(t *testing.T, m Model, api *fakeAPI, change func()) Model {
	t.Helper()
	api.mu.Lock()
	change()
	api.mu.Unlock()
	return run(t, m, m.fetchCmd())
}

// typedIn is m with text typed, a key at a time.
func typedIn(t *testing.T, m Model, text string) Model {
	t.Helper()
	for _, r := range text {
		m = press(t, m, string(r))
	}
	return m
}

// adds is m with Enter pressed on the form, its add of name under way, and
// the command that waits for what its child says.
func adds(t *testing.T, m Model, name string) (Model, tea.Cmd) {
	t.Helper()
	m, cmd := pressCmd(t, m, "enter")
	if m.hostForm != nil || m.adding() != name || cmd == nil {
		t.Fatalf("Enter: form %+v, adding %q, command %v, toasts %q", m.hostForm, m.adding(), cmd != nil, toastTexts(m))
	}
	return m, cmd
}

// hears is m once it took in what its child said, and the command that waits
// for more.
func hears(t *testing.T, m Model, cmd tea.Cmd) (Model, tea.Cmd) {
	t.Helper()
	msg, ok := cmd().(addSaidMsg)
	if !ok {
		t.Fatalf("heard %T", msg)
	}
	next, cmd := m.Update(msg)
	return next.(Model), cmd
}

// ends has the last child end with err, and m take it in to the hosts read
// after it.
func ends(t *testing.T, m Model, cmd tea.Cmd, attn *fakeAttn, err error) Model {
	t.Helper()
	attn.last().ended <- err
	for {
		msg := cmd()
		next, then := m.Update(msg)
		m, cmd = next.(Model), then
		if _, ok := msg.(addHeldMsg); ok {
			return run(t, m, cmd)
		}
	}
}

// rowLine is the line of m's screen that holds the row of name, its cells
// one space apart.
func rowLine(t *testing.T, m Model, name string) string {
	t.Helper()
	for l := range strings.SplitSeq(ansi.Strip(m.View().Content), "\n") {
		if words := strings.Fields(strings.Trim(l, " │▌")); len(words) > 0 && words[0] == name {
			return strings.Join(words, " ")
		}
	}
	t.Fatalf("no row %s:\n%s", name, ansi.Strip(m.View().Content))
	return ""
}

// formWords is the open form's words, one space apart.
func formWords(m Model) string {
	if m.hostForm == nil {
		return ""
	}
	return strings.Join(strings.Fields(strings.ReplaceAll(ansi.Strip(m.hostFormBox(*m.hostForm)), "▌", " ")), " ")
}

func lastToast(m Model) string {
	if texts := toastTexts(m); len(texts) > 0 {
		return texts[len(texts)-1]
	}
	return ""
}

// The form takes a name as attn host new does, saying under it why one
// can't be a new host's as it is typed; Enter does nothing until it can.
func TestAddHostNames(t *testing.T) {
	m, _, attn := addModel(t, 120, 32)
	for _, c := range []struct{ name, why string }{
		{"", ""},
		{"Box", "lower-case letters, digits and -, at most 32"},
		{"local", "local is this Mac"},
		{"box", "box is a host already"},
		{strings.Repeat("a", 33), "lower-case letters, digits and -, at most 32"},
		{"-h", "a name doesn't begin with -"},
		{"sb-1", ""},
	} {
		at := typedIn(t, switchBy(t, m, "A"), c.name)
		if at.hostForm == nil || at.hostForm.name.value() != c.name {
			t.Fatalf("A, then %q: form %+v", c.name, at.hostForm)
		}
		box := strings.Split(ansi.Strip(at.hostFormBox(*at.hostForm)), "\n")
		i := slices.IndexFunc(box, func(l string) bool { return strings.HasPrefix(l, "▌ name ") })
		if why := strings.TrimSpace(strings.TrimPrefix(box[i+1], "▌")); why != c.why {
			t.Errorf("%q: %q under it, want %q", c.name, why, c.why)
		}
		if h := len(box); h != 15 {
			t.Errorf("%q: the form is %d rows tall, want 15 whatever is typed", c.name, h)
		}
		entered, cmd := pressCmd(t, at, "enter")
		if valid := c.name == "sb-1"; (entered.hostForm == nil) != valid || (cmd != nil) != valid {
			t.Errorf("Enter on %q: form %+v, command %v", c.name, entered.hostForm, cmd != nil)
		}
	}
	if len(attn.ran) != 1 {
		t.Errorf("%d commands ran, want sb-1's alone", len(attn.ran))
	}
}

// chosen is the machine m's form asks for: a provider's name, or ssh.
func chosen(m Model) string {
	if m.viaSSH(*m.hostForm) {
		return "ssh"
	}
	return m.hostForm.maker(m.makers()).Name
}

// tab and ↓ go down the form's rows, shift+tab and ↑ up, wrapping; space
// toggles where there is a toggle; ←/→ choose among the providers that make
// machines, then one reached by ssh, whose destination takes the flags'
// place; a paste goes into the name from any row but the destination; Esc
// closes it, making nothing.
func TestAddHostFormKeys(t *testing.T) {
	m, api, attn := addModel(t, 120, 32)
	asleep := model.Provider{Name: "rented", Capabilities: []string{"start", "pause"}}
	two := serve(t, switchBy(t, m, "A"), api, func() { api.providers = []model.Provider{exeProvider, asleep, fakeProvider} })
	if two.providersRead = false; two.hostForm == nil {
		t.Fatal("A opened no form")
	}
	two = run(t, two, two.fetchCmd())
	name, machine, standalone, hooks := formField{}, formField{kind: machineField}, formField{flagField, "standalone"}, formField{kind: hooksField}
	dest := formField{kind: destField}
	at := two
	for i, step := range []struct {
		key  string
		want formField
	}{
		{"tab", machine}, {"down", standalone}, {"tab", hooks}, {"tab", name}, {"up", hooks}, {"shift+tab", standalone}, {"up", machine}, {"up", name},
		{"tab", machine}, {"left", machine}, {"down", dest}, {"tab", hooks}, {"tab", name}, {"shift+tab", hooks}, {"up", dest}, {"up", machine}, {"right", machine}, {"up", name},
	} {
		if at = press(t, at, step.key); at.hostForm.at != step.want {
			t.Fatalf("%d: %s went to %+v, want %+v", i, step.key, at.hostForm.at, step.want)
		}
	}
	for i, step := range []struct {
		keys    string
		machine string
		flags   []string
		hooks   bool
	}{
		{"tab right", "fake", nil, true},
		{"right", "ssh", nil, true},
		{"right", "exe", nil, true},
		{"left", "ssh", nil, true},
		{"left", "fake", nil, true},
		{"left space", "exe", nil, true},
		{"tab space", "exe", []string{"standalone"}, true},
		{"right x space", "exe", nil, true},
		{"space", "exe", []string{"standalone"}, true},
		{"tab space", "exe", []string{"standalone"}, false},
		{"up up left", "ssh", []string{"standalone"}, false},
		{"tab space", "ssh", []string{"standalone"}, false},
	} {
		at = press(t, at, strings.Fields(step.keys)...)
		if f := at.hostForm; chosen(at) != step.machine || !slices.Equal(f.flags, step.flags) || f.hooks != step.hooks {
			t.Fatalf("%d: %s: %s, %+v, want %+v", i, step.keys, chosen(at), *f, step)
		}
	}
	if f := at.hostForm; f.at != dest || f.dest.value() != " " {
		t.Errorf("space on the destination: on %+v, %q", f.at, f.dest.value())
	}
	at = send(t, press(t, at, "backspace"), tea.PasteMsg{Content: "dev@vm.example\n"})
	if f := at.hostForm; f.dest.value() != "dev@vm.example " || !f.name.empty() || f.at != dest {
		t.Errorf("a paste on the destination: destination %q, name %q, on %+v", f.dest.value(), f.name.value(), f.at)
	}
	for _, key := range []string{"right", "left", "home"} {
		if moved := press(t, at, key); chosen(moved) != "ssh" || moved.hostForm.dest.value() != "dev@vm.example " {
			t.Errorf("%s on the destination: %s, %q", key, chosen(moved), moved.hostForm.dest.value())
		}
	}
	at = press(t, at, "tab")
	if f := at.hostForm; f.at != hooks {
		t.Errorf("tab from the destination went to %+v", f.at)
	}
	if one := press(t, switchBy(t, m, "A"), "tab", "right"); chosen(one) != "ssh" || chosen(press(t, one, "right")) != "exe" {
		t.Errorf("→ with one provider chose %q", chosen(one))
	}
	at = send(t, at, tea.PasteMsg{Content: "sb3\n"})
	if f := at.hostForm; f.name.value() != "sb3 " || f.at != name || f.dest.value() != "dev@vm.example " {
		t.Errorf("a paste on hooks: name %q, destination %q, on %+v", f.name.value(), f.dest.value(), f.at)
	}
	if closed := press(t, at, "backspace", "esc"); closed.hostForm != nil || len(closed.adds) != 0 || len(attn.ran) != 0 {
		t.Errorf("Esc: form %+v, adds %+v, %d commands ran", closed.hostForm, closed.adds, len(attn.ran))
	}
}

// sshModel is addModel without the host vm, which the ssh tests add.
func sshModel(t *testing.T, w, h int) (Model, *fakeAPI, *fakeAttn) {
	t.Helper()
	m, api, attn := addModel(t, w, h)
	return serve(t, m, api, func() {
		api.hosts = slices.DeleteFunc(slices.Clone(api.hosts), func(h model.Host) bool { return h.Name == "vm" })
	}), api, attn
}

// Each add's command is attn host new with the name, the provider, its
// flags that are on and the hooks, or attn host add with the name, ssh, the
// destination and the hooks, and nothing else.
func TestAddHostArgs(t *testing.T) {
	var all strings.Builder
	for _, c := range []struct {
		name       string
		host, keys string
		dest       string
	}{
		{"a name alone", "sb3", "", ""},
		{"standalone on", "sb3", "tab tab space", ""},
		{"standalone on, hooks off", "sb3", "tab tab space tab space", ""},
		{"at the fake provider", "sb3", "tab right", ""},
		{"standalone turned on at exe, then the fake provider", "sb3", "tab tab space up right", ""},
		{"by ssh", "vm", "tab left tab", "dev@vm.example"},
		{"by ssh, hooks off", "vm", "tab left tab tab space up", "dev@vm.example"},
		{"standalone turned on at exe, then by ssh", "vm", "tab tab space up left tab", "ssh://dev@vm.example:2222"},
	} {
		m, api, attn := sshModel(t, 120, 32)
		m.providersRead = false
		m = serve(t, m, api, func() { api.providers = []model.Provider{exeProvider, fakeProvider} })
		m = typedIn(t, press(t, typedIn(t, switchBy(t, m, "A"), c.host), strings.Fields(c.keys)...), c.dest)
		m, _ = adds(t, m, c.host)
		fmt.Fprintf(&all, "%s: %s\n", c.name, strings.Join(attn.last().args, " "))
		if len(m.toasts) != 0 {
			t.Errorf("%s: toasts %q", c.name, toastTexts(m))
		}
	}
	checkGolden(t, "addhost_args", strings.TrimSuffix(all.String(), "\n"))
}

// What a command writes is kept a line at a time: the host's name off the
// front, cleaned, cut at 300, the last 200 of them; its last named line is
// the row's STATUS, its error the last of stderr's, and its doctor's
// findings to look at are counted.
func TestAddHostHears(t *testing.T) {
	s := &saidSoFar{name: "sb3", news: make(chan struct{}, 1)}
	stdout, stderr := &saidLines{to: s}, &saidLines{to: s, stderr: true}
	for _, p := range []string{"sb3: asking exe for", " a machine, sb3-3fa9c2\nsb3: pushing 1%\rsb3: push", "ing 2%\r\n\n", "sb3: \x1b[31mred\x1b[0m\n"} {
		if _, err := io.WriteString(stdout, p); err != nil {
			t.Fatal(err)
		}
	}
	got := s.read()
	if want := []string{"asking exe for a machine, sb3-3fa9c2", "pushing 1%", "pushing 2%", "[31mred[0m"}; !slices.Equal(got.lines, want) || got.last != want[3] {
		t.Errorf("heard %q, the last %q, want %q", got.lines, got.last, want)
	}
	writeLines(t, stdout, []string{"on sb3:", "✓ tmux    3.5a", "! claude  isn't signed in", "✗ hooks   none", "sb30: not this host's"})
	writeLines(t, stderr, []string{"attn: replaced the daemon", "no error of attn's", "attn: sb3: exe didn't make sb3-3fa9c2: no credit"})
	if _, err := io.WriteString(stdout, "a line cut short"); err != nil {
		t.Fatal(err)
	}
	stdout.end()
	got = s.read()
	if len(got.toLook) != 2 || got.why != "exe didn't make sb3-3fa9c2: no credit" || got.last != "[31mred[0m" || got.lines[len(got.lines)-1] != "a line cut short" {
		t.Errorf("heard %+v", got)
	}

	for i := range 2 * maxSaid {
		writeLines(t, stdout, []string{fmt.Sprintf("line %d", i)})
	}
	writeLines(t, stdout, []string{strings.Repeat("é", 2*maxSaidBytes)})
	got = s.read()
	if len(got.lines) != maxSaid || got.lines[0] != fmt.Sprintf("line %d", maxSaid+1) {
		t.Errorf("%d lines kept, from %q", len(got.lines), got.lines[0])
	}
	if long := got.lines[maxSaid-1]; len([]rune(long)) != maxSaidRunes || !strings.HasSuffix(long, "é…") {
		t.Errorf("a long line is kept as %d runes ending %q", len([]rune(long)), string([]rune(long)[maxSaidRunes-3:]))
	}
}

// A command's output never waits on the board: 1 MiB of it is taken while
// the board takes no message, as while an agent fills its terminal, and the
// board then has its end.
func TestAddHostNeverBlocks(t *testing.T) {
	m, _, attn := addModel(t, 120, 32)
	m, cmd := adds(t, typedIn(t, switchBy(t, m, "A"), "sb3"), "sb3")
	written := make(chan error, 1)
	go func() {
		line := []byte("sb3: " + strings.Repeat("x", 100) + "\n")
		_, err := attn.last().stdout.Write(append(bytes.Repeat(line, 1<<20/len(line)), "sb3: the end\n"...))
		written <- err
	}()
	select {
	case err := <-written:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a write waited on the board")
	}
	if m, _ = hears(t, m, cmd); !strings.Contains(rowLine(t, m, "sb3"), " the end") || len(m.adds[0].said.lines) != maxSaid {
		t.Errorf("the row %q after %d lines", rowLine(t, m, "sb3"), len(m.adds[0].said.lines))
	}
}

// addSteps is what attn host new says as it goes, up to the host connected.
var addSteps = []string{
	"asking exe for a machine, sb3-3fa9c2", "exe made sb3-3fa9c2 (lon) · standalone, attn's", "waiting for sb3-3fa9c2 to run",
	"Linux x86_64 (bash); nothing of attn's there yet", "pushing attn dev (55cfe8f) for linux/amd64",
	"kept by systemd (attn-node.service); lingering is on", "holding it: restarting the daemon",
}

// addedHost is sb3 as the daemon holds it once it is added.
func addedHost(state model.HostState, why string) model.Host {
	in := true
	return model.Host{Harnesses: []model.HostHarness{{ID: model.HarnessClaude, Name: "Claude Code", SignedIn: &in, Hooks: true}}, Name: "sb3", Kind: model.HostKindSSH, State: state, Since: testNow, Why: why, Provider: "exe", Machine: "sb3-3fa9c2",
		MachineState: model.MachineRunning, Location: "sb3-3fa9c2 (lon)", MachineKind: "standalone", Ours: true}
}

// Enter adds a row at the hosts' end, selected, whose STATUS is each thing
// the command says. The daemon's own row of that name is hidden until the
// command ends, as it is held before it is done; then it takes the row's
// place, still selected, and a toast says the host is connected, and what
// its doctor found.
func TestAddHostAdded(t *testing.T) {
	for _, c := range []struct {
		name  string
		after []string
		toast string
	}{
		{"nothing to look at", []string{"on sb3:", "✓ tmux  3.5a"}, "sb3 added: connected"},
		{"a thing to look at", []string{"on sb3:", "! tmux  none"}, "sb3 added: connected; attn doctor --host sb3 has 1 thing to look at"},
		{"things to look at", []string{"on sb3:", "! claude  isn't signed in", "✗ tmux  none"}, "sb3 added: connected; attn doctor --host sb3 has 2 things to look at"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, api, attn := addModel(t, 160, 40)
			m, cmd := adds(t, typedIn(t, switchBy(t, m, "A"), "sb3"), "sb3")
			m.now = testNow.Add(2 * time.Minute)
			if got := rowLine(t, m, "sb3"); got != "sb3 adding 2m 0 – exe starting attn host new" {
				t.Errorf("the row before the command's first word: %q", got)
			}
			if rows := m.hostsShown(); rows[len(rows)-1].Name != "sb3" || m.hostSelected().Name != "sb3" {
				t.Errorf("sb3 isn't the last row, selected: on %s", m.hostSelected().Name)
			}
			for _, step := range addSteps {
				attn.last().say(t, "sb3: "+step)
				if m, cmd = hears(t, m, cmd); rowLine(t, m, "sb3") != "sb3 adding 2m 0 – exe "+step {
					t.Errorf("the row %q, want %q", rowLine(t, m, "sb3"), step)
				}
			}
			if got := styleAt(t, m, addSteps[len(addSteps)-1]).Fg; !sameColor(got, m.pal.subtle) {
				t.Errorf("the status in %v, want it subtle", got)
			}
			m = serve(t, m, api, func() { api.hosts = append(slices.Clone(api.hosts), addedHost(model.HostConnecting, "")) })
			if got := rowLine(t, m, "sb3"); !strings.HasPrefix(got, "sb3 adding") || len(m.hostsShown()) != 9 {
				t.Errorf("the daemon holding it already: %q among %d rows", got, len(m.hostsShown()))
			}
			serve(t, m, api, func() { api.hosts[len(api.hosts)-1] = addedHost(model.HostConnected, "") })
			attn.last().say(t, "sb3: added to config.yaml; restarted the daemon; sb3 connected")
			attn.last().say(t, c.after...)
			m = ends(t, m, cmd, attn, nil)
			if got := rowLine(t, m, "sb3"); !strings.HasPrefix(got, "sb3 connected") || m.hostSelected().Name != "sb3" || len(m.adds) != 0 || len(m.hostsShown()) != 9 {
				t.Errorf("added: %q, on %s, adds %+v, %d rows", got, m.hostSelected().Name, m.adds, len(m.hostsShown()))
			}
			if lastToast(m) != c.toast || m.toasts[len(m.toasts)-1].kind != toastOK {
				t.Errorf("toasts %q, want %q", toastTexts(m), c.toast)
			}
		})
	}
}

// A command that fails while the daemon holds the host leaves the daemon's
// row. The toast says the host is added, not connected yet, and why, only
// where the command got as far as holding it: one refused as another
// terminal added a host of that name meanwhile added none.
func TestAddHostHeldAlready(t *testing.T) {
	for _, c := range []struct{ said, err, want string }{
		{"sb3: added to config.yaml; restarted the daemon; sb3 isn't connected after 1m0s: ssh: connect: timed out", "",
			"sb3 added, not connected yet: ssh: connect: timed out"},
		{"sb3: holding it: restarting the daemon", "attn: sb3: restarting the daemon: it didn't stop", "sb3 added, not connected yet: restarting the daemon: it didn't stop"},
		{"sb3: holding it: restarting the daemon\nsb3: cut off; exe's machine sb3-3fa9c2 is kept", "", "sb3 added, not connected yet: cut off; exe's machine sb3-3fa9c2 is kept"},
		{"", "attn: config.yaml names sb3 already: attn host new makes a host by a new name", "Couldn't add sb3: config.yaml names sb3 already: attn host new makes a host by a new name"},
	} {
		m, api, attn := addModel(t, 160, 40)
		m, cmd := adds(t, typedIn(t, switchBy(t, m, "A"), "sb3"), "sb3")
		attn.last().say(t, c.said)
		if c.err != "" {
			attn.last().sayErr(t, c.err)
		}
		serve(t, m, api, func() { api.hosts = append(slices.Clone(api.hosts), addedHost(model.HostOffline, "timed out")) })
		m = ends(t, m, cmd, attn, errExit1)
		if got := rowLine(t, m, "sb3"); !strings.HasPrefix(got, "sb3 offline") || len(m.adds) != 0 {
			t.Errorf("%s: the row %q, adds %+v", c.said, got, m.adds)
		}
		if lastToast(m) != c.want {
			t.Errorf("%s: toasts %q, want %q", c.said, toastTexts(m), c.want)
		}
	}
}

// failedAdd is m with an add of sb3 that failed after its machine was made.
func failedAdd(t *testing.T, m Model, attn *fakeAttn) Model {
	t.Helper()
	m, cmd := adds(t, press(t, typedIn(t, switchBy(t, m, "A"), "sb3"), "tab", "tab", "space"), "sb3")
	attn.last().say(t, "sb3: "+addSteps[0], "sb3: "+addSteps[1], "sb3: "+addSteps[2])
	attn.last().sayErr(t, "attn: sb3: exe's machine sb3-3fa9c2 isn't running after 5m0s; exe's machine sb3-3fa9c2 is kept, attn's: attn host new sb3 exe again goes on with it, or ssh exe.dev rm sb3-3fa9c2 removes it")
	return ends(t, m, cmd, attn, errExit1)
}

// A failed add's row stays, saying why, its details what is next; A on it
// opens the form as it was, and adding it again takes the row's place. It
// goes once the host is held, however it was added.
func TestAddHostFailed(t *testing.T) {
	m, api, attn := addModel(t, 160, 40)
	m = failedAdd(t, m, attn)
	const why = "exe's machine sb3-3fa9c2 isn't running after 5m0s; exe's machine"
	if got := rowLine(t, m, "sb3"); !strings.HasPrefix(got, "sb3 failed 0 – exe "+why) {
		t.Errorf("the row %q", got)
	}
	for text, want := range map[string]any{"failed": m.pal.errored, why: m.pal.errored} {
		if got := styleAt(t, m, text).Fg; fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%q in %v, want %v", text, got, want)
		}
	}
	if toast := m.toasts[len(m.toasts)-1]; !strings.HasPrefix(toast.text, "Couldn't add sb3: "+why) || toast.kind != toastErr || toast.life() != longToastFor {
		t.Errorf("the toast %+v", toast)
	}
	again := press(t, m, "A")
	if f := again.hostForm; f == nil || f.name.value() != "sb3" || f.provider != "exe" || !slices.Equal(f.flags, []string{"standalone"}) || !f.hooks {
		t.Fatalf("A on the failed add: %+v", f)
	}
	fromDetails := press(t, m, "d", "A")
	if fromDetails.hostForm == nil || fromDetails.hostForm.name.value() != "sb3" || fromDetails.hostView.level != hostsLevel {
		t.Errorf("A on its details: %+v, level %d", fromDetails.hostForm, fromDetails.hostView.level)
	}
	again, cmd := adds(t, again, "sb3")
	if len(again.adds) != 1 || len(again.hostsShown()) != 9 || !strings.HasPrefix(rowLine(t, again, "sb3"), "sb3 adding") {
		t.Errorf("tried again: %+v among %d rows", again.adds, len(again.hostsShown()))
	}
	attn.last().ended <- errExit1
	for cmd != nil {
		msg := cmd()
		if _, ok := msg.(tea.BatchMsg); ok {
			break
		}
		next, then := again.Update(msg)
		again, cmd = next.(Model), then
		if _, ok := msg.(addHeldMsg); ok {
			break
		}
	}
	if got := rowLine(t, again, "sb3"); got != "sb3 failed 0 – exe attn host new ended: exit status 1" {
		t.Errorf("failed without a word: %q", got)
	}

	held := serve(t, m, api, func() { api.hosts = append(slices.Clone(api.hosts), addedHost(model.HostConnected, "")) })
	if len(held.adds) != 0 || !strings.HasPrefix(rowLine(t, held, "sb3"), "sb3 connected") {
		t.Errorf("held after all: adds %+v, the row %q", held.adds, rowLine(t, held, "sb3"))
	}
}

// X takes a failed add's row away at once, on the hosts and in its details,
// running nothing and leaving any other; a machine made for it shows then as
// one no host holds; an add under way it refuses.
func TestAddHostCleared(t *testing.T) {
	m, api, attn := addModel(t, 160, 40)
	m = failedAdd(t, m, attn)
	m.adds = append(slices.Clone(m.adds), hostAdd{name: "typo", dest: "dev@typo.example", since: m.now, failed: "no such host"})
	rows, ran := len(m.hostsShown()), len(attn.ran)
	if foot := words(onHost(t, m, "typo")); !strings.Contains(foot, " X clear it ") {
		t.Errorf("the status bar: %s", foot)
	}
	for at, sel := range map[string]Model{"the hosts": onHost(t, m, "typo"), "its details": press(t, onHost(t, m, "typo"), "d")} {
		got := press(t, sel, "X")
		if len(got.adds) != 1 || got.adds[0].name != "sb3" || len(got.hostsShown()) != rows-1 || got.destroying != nil ||
			got.hostView.level != hostsLevel || len(attn.ran) != ran || lastToast(got) != "typo cleared: attn never added it" {
			t.Errorf("X on %s: adds %+v, level %d, ran %d, the toast %q", at, got.adds, got.hostView.level, len(attn.ran)-ran, lastToast(got))
		}
	}
	kept := serve(t, m, api, func() {
		api.unheld = append(slices.Clone(api.unheld), model.KeptMachine{Name: "sb3", Provider: "exe", Machine: "sb3-3fa9c2", State: model.MachineRunning})
	})
	kept = press(t, onHost(t, kept, "sb3"), "X")
	if got := rowLine(t, kept, "sb3-3fa9c2"); !strings.HasPrefix(got, "sb3-3fa9c2 kept") {
		t.Errorf("the machine made for it: %q", got)
	}

	m, _, _ = sshModel(t, 160, 40)
	adding, _ := adds(t, typedIn(t, sshForm(t, m), "dev@vm.example"), "vm")
	if got := press(t, adding, "X"); len(got.adds) != 1 || lastToast(got) != "Still adding vm: one host at a time" {
		t.Errorf("X on an add under way: adds %+v, the toast %q", got.adds, lastToast(got))
	}
}

// A command interrupted from outside the board failed the add, for what it
// said as it was cut off.
func TestAddHostInterrupted(t *testing.T) {
	const why = "cut off; exe's machine sb3-3fa9c2 is kept, attn's: attn host new sb3 exe again goes on with it, or ssh exe.dev rm sb3-3fa9c2 removes it"
	m, _, attn := addModel(t, 160, 40)
	m, cmd := adds(t, typedIn(t, switchBy(t, m, "A"), "sb3"), "sb3")
	attn.last().sayErr(t, "attn: replaced the daemon (pid 7, attn dev) with this attn (pid 8)")
	attn.last().say(t, "sb3: waiting for sb3-3fa9c2 to run", "sb3: "+why)
	m = ends(t, m, cmd, attn, errors.New("exit status 130"))
	if len(m.adds) != 1 || m.adds[0].failed != why || lastToast(m) != "Couldn't add sb3: "+why {
		t.Errorf("adds %+v, toasts %q", m.adds, toastTexts(m))
	}
}

// A command that can't start fails the add at once, and one whose hosts
// can't be read after it failed stays failed.
func TestAddHostCantStart(t *testing.T) {
	m, api, attn := addModel(t, 160, 40)
	attn.err = errors.New("run /opt/attn: no such file or directory")
	at, cmd := pressCmd(t, typedIn(t, switchBy(t, m, "A"), "sb3"), "enter")
	if got := rowLine(t, at, "sb3"); cmd != nil || got != "sb3 failed 0 – exe run /opt/attn: no such file or directory" || lastToast(at) != "Couldn't add sb3: run /opt/attn: no such file or directory" {
		t.Errorf("the row %q, toasts %q", got, toastTexts(at))
	}
	attn.err = nil
	at, cmd = adds(t, press(t, at, "A"), "sb3")
	api.mu.Lock()
	api.hostsErr = errors.New("connection refused")
	api.mu.Unlock()
	attn.last().sayErr(t, "attn: sb3: restarting the daemon: it didn't start")
	if at = ends(t, at, cmd, attn, errExit1); len(at.adds) != 1 || at.adds[0].failed != "restarting the daemon: it didn't start" {
		t.Errorf("adds %+v", at.adds)
	}
}

// No second add starts while one runs; none starts from an outdated board,
// or while the daemon is out of reach. A toast says so, and neither Hosts
// nor the form opens. Where no provider makes machines, the form asks for
// one reached by ssh alone.
func TestAddHostRefused(t *testing.T) {
	board, api := hostsModel(t, 120, 32, false)
	hosts := switchBy(t, board, "3")
	hosts.runs.attn = (&fakeAttn{}).run
	adding, _ := adds(t, typedIn(t, switchBy(t, hosts, "A"), "sb3"), "sb3")
	lost := send(t, hosts, disconnectedMsg{err: "EOF", at: testNow})
	old := hosts
	old.oldBuild = true
	none := hosts
	none.providersRead = false
	none = serve(t, none, api, func() { api.providers = []model.Provider{{Name: "rented", Capabilities: []string{"start"}}} })
	rebound := withKeys(t, lost, yourKeys(map[string][]string{keys.AddHost: {"a"}}))
	for _, c := range []struct {
		name string
		m    Model
		key  string
		want string
	}{
		{"one runs", adding, "A", "Still adding sb3: one host at a time"},
		{"an outdated board", old, "A", "attn was upgraded: quit and reopen the board to add a host"},
		{"no daemon", lost, "A", "The daemon is out of reach: A works once it's back"},
		{"no daemon, the key rebound", rebound, "a", "The daemon is out of reach: a works once it's back"},
	} {
		at, cmd := pressCmd(t, c.m, c.key)
		if at.hostForm != nil || cmd != nil || lastToast(at) != c.want {
			t.Errorf("%s: form %+v, toasts %q, want %q", c.name, at.hostForm, toastTexts(at), c.want)
		}
	}
	if at := press(t, none, "A"); at.hostForm == nil || chosen(at) != "ssh" || len(at.toasts) != 0 ||
		!strings.Contains(formWords(at), " machine one you reach by ssh destination ") {
		t.Errorf("no provider that makes machines: %q, toasts %q", formWords(at), toastTexts(at))
	}
	board.oldBuild = true
	board = typePalette(t, press(t, board, ":"), "add a host")
	if at := press(t, board, "enter"); at.hostForm != nil || at.hostView.open || lastToast(at) != "attn was upgraded: quit and reopen the board to add a host" {
		t.Errorf("the palette's, outdated: form %+v, Hosts %v, toasts %q", at.hostForm, at.hostView.open, toastTexts(at))
	}

	// What changes while the form is open is checked as Enter is pressed.
	open := send(t, typedIn(t, switchBy(t, hosts, "A"), "sb4"), disconnectedMsg{err: "EOF", at: testNow})
	if at, cmd := pressCmd(t, open, "enter"); at.hostForm == nil || cmd != nil || lastToast(at) != "The daemon is out of reach: A works once it's back" {
		t.Errorf("Enter with the daemon gone: form %+v, toasts %q", at.hostForm, toastTexts(at))
	}
}

// On a row the daemon doesn't hold, N starts nothing and its agents are
// none, each saying why, and the status bar offers no new agent there.
func TestAddHostRowHasNoAgents(t *testing.T) {
	m, _, attn := addModel(t, 160, 40)
	failed := failedAdd(t, m, attn)
	m, _, _ = addModel(t, 160, 40)
	adding, _ := adds(t, typedIn(t, switchBy(t, m, "A"), "sb3"), "sb3")
	for _, c := range []struct {
		m   Model
		why string
		x   string
	}{{adding, "attn is adding it", ""}, {failed, "attn couldn't add it", "X clear it "}} {
		at, cmd := pressCmd(t, c.m, "N")
		if at.picker != nil || cmd != nil || lastToast(at) != "No agent can start on sb3: "+c.why {
			t.Errorf("N: picker %v, toasts %q", at.picker != nil, toastTexts(at))
		}
		at = press(t, c.m, "enter")
		if screen := ansi.Strip(at.View().Content); at.hostView.level != hostAgentsLevel || !strings.Contains(screen, "no agents on sb3: "+c.why) {
			t.Errorf("Enter, level %d:\n%s", at.hostView.level, screen)
		}
		if bar := statusWords(c.m); !strings.HasPrefix(bar, "⏎ its agents → d details → A add a host "+c.x+"j/k ↓/↑ esc board ←") {
			t.Errorf("the status bar %q", bar)
		}
	}
}

// The providers are read once per daemon connected to, with the board; the
// form says it is looking until they are, and why where they can't be.
func TestAddHostProviders(t *testing.T) {
	m, api := viewsModel(t, 120, 32)
	m.runs.attn = (&fakeAttn{}).run
	api.providersErr = errors.New("404 Not Found")
	m = switchBy(t, m, "3")
	m = press(t, m, "A")
	if !strings.Contains(formWords(m), " machine looking at the providers… hooks ") {
		t.Fatalf("A before they are read: %q", formWords(m))
	}
	m = run(t, typedIn(t, m, "sb3"), m.fetchCmd())
	if at := press(t, m, "enter"); !strings.Contains(formWords(at), " machine attn couldn't read the providers: 404 Not Found hooks ") {
		t.Errorf("the read failed: %q", formWords(at))
	}
	reads := api.providerReads
	m = serve(t, m, api, func() { api.providersErr = nil })
	m = run(t, m, m.fetchCmd())
	if !strings.Contains(formWords(m), " name sb3 machine ‹ a new one at exe › standalone ") || api.providerReads != reads+1 {
		t.Errorf("read, after %d more: %q", api.providerReads-reads, formWords(m))
	}
	m = send(t, m, connectedMsg{})
	m = run(t, m, m.fetchCmd())
	if api.providerReads != reads+2 {
		t.Errorf("read %d times after reconnecting, want once more", api.providerReads-reads-1)
	}
	m.providersRead = false
	m = serve(t, m, api, func() { api.providers = []model.Provider{} })
	if m.hostForm == nil || !strings.Contains(formWords(m), " machine one you reach by ssh destination ") {
		t.Errorf("no provider any more: %q, toasts %q", formWords(m), toastTexts(m))
	}
}

// The palette's Add a host opens Hosts, then the form, from any view; it is
// found by what you'd call it, the providers' names too.
func TestAddHostFromThePalette(t *testing.T) {
	board, _ := hostsModel(t, 120, 32, false)
	open := press(t, board, "d")
	for name, m := range map[string]Model{"the board": board, "an agent's view": open, "Archived": switchBy(t, board, "a"), "box's agents": press(t, onHost(t, switchBy(t, board, "3"), "box"), "enter")} {
		at := press(t, typePalette(t, press(t, m, ":"), "add a host"), "enter")
		if at.hostForm == nil || !at.onHosts() || at.hostView.level != hostsLevel || at.open.id != "" {
			t.Errorf("from %s: form %+v, %s", name, at.hostForm, shownView(at))
		}
	}
	for _, word := range []string{"new", "host", "machine", "vm", "create", "provider", "exe"} {
		m := typePalette(t, press(t, board, ":"), word)
		if !slices.ContainsFunc(m.command.lines, func(l paletteLine) bool { return l.item.label == "Add a host" }) {
			t.Errorf("%q doesn't find it: %q", word, paletteList(m))
		}
	}
	rebound := withKeys(t, switchBy(t, board, "3"), yourKeys(map[string][]string{keys.AddHost: {"a"}}))
	if at := press(t, rebound, "a"); at.hostForm == nil || press(t, rebound, "A").hostForm != nil {
		t.Errorf("rebound to a: %+v", at.hostForm)
	}
}

// Quitting with an add running interrupts its command and says where it
// left things, in the command's own words; one that doesn't end is killed
// after 10 s, and where it had no words yet, the board says what is kept of
// a machine it may have made. One done by then was added.
func TestAddHostCutOff(t *testing.T) {
	const kept = "exe's machine sb3-3fa9c2 is kept, attn's: attn host new sb3 exe again goes on with it, or ssh exe.dev rm sb3-3fa9c2 removes it"
	for _, c := range []struct {
		name, said, err, want string
		stuck                 bool
		exit                  error
		signals               []string
	}{
		{"after the machine was made", "cut off; " + kept, "", "sb3 was being added and was cut off: " + kept, false, errExit1, []string{"interrupt"}},
		{"while it was made", "cut off while exe made sb3-3fa9c2: if it was made, it is attn's, and attn host new sb3 exe again goes on with it", "",
			"sb3 was being added and was cut off while exe made sb3-3fa9c2: if it was made, it is attn's, and attn host new sb3 exe again goes on with it",
			false, errExit1, []string{"interrupt"}},
		{"before anything was made", "", "", "sb3 was being added and was cut off", false, errExit1, []string{"interrupt"}},
		{"as it failed", "asking exe for a machine, sb3-3fa9c2", "attn: sb3: exe didn't make sb3-3fa9c2: no credit",
			"sb3 was being added and was cut off: exe didn't make sb3-3fa9c2: no credit", false, errExit1, []string{"interrupt"}},
		{"as it was done", "added to config.yaml; restarted the daemon; sb3 connected", "", "sb3 was added", false, nil, []string{"interrupt"}},
		{"and it doesn't end, its words said", "cut off; " + kept, "", "sb3 was being added and was cut off: " + kept, true, errExit1, []string{"interrupt", "kill"}},
		{"and it doesn't end, nor say a word", "waiting for sb3-3fa9c2 to run", "attn: replaced the daemon (pid 7, attn dev) with this attn (pid 8)",
			"sb3 was being added and was cut off: any machine exe made for it is kept, attn's: attn host new sb3 exe again goes on with it, and attn host list names it",
			true, errExit1, []string{"interrupt", "kill"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m, _, attn := addModel(t, 120, 32)
				m, _ = adds(t, typedIn(t, switchBy(t, m, "A"), "sb3"), "sb3")
				child := attn.last()
				end := func() { child.ended <- c.exit }
				child.interrupted = func() {
					if c.said != "" {
						child.say(t, "sb3: "+c.said)
					}
					if c.err != "" {
						child.sayErr(t, c.err)
					}
					if !c.stuck {
						end()
					}
				}
				if c.stuck {
					child.killed = end
				}
				want := []string{c.want}
				if c.stuck {
					want = []string{"stopping the add of sb3, which may take 10s", c.want}
				}
				start := time.Now()
				var said []string
				say := func(words string) { said = append(said, words) }
				if err := m.runs.cutOff(say); err != nil || !slices.Equal(said, want) || !slices.Equal(child.signals, c.signals) {
					t.Errorf("said %q after %q, %v; want %q", said, child.signals, err, want)
				}
				if took := time.Since(start); c.stuck && took != cutOffWait || !c.stuck && took != 0 {
					t.Errorf("took %s", took)
				}
				said = nil
				if err := m.runs.cutOff(say); said != nil || err != nil {
					t.Errorf("cut off again: %q, %v", said, err)
				}
			})
		})
	}
	m, _, attn := addModel(t, 120, 32)
	m = failedAdd(t, m, attn)
	if err := m.runs.cutOff(func(words string) { t.Errorf("with none running: %q", words) }); err != nil {
		t.Errorf("with none running: %v", err)
	}
}

// someUnheld is machines attn made that no host holds: sb9's, asleep, and
// one whose name says no host.
func someUnheld() []model.KeptMachine {
	return []model.KeptMachine{
		{Provider: "exe", Machine: "sb9-0a1b2c", Name: "sb9", State: model.MachineAsleep, Location: "sb9-0a1b2c (lon)", Kind: "standalone"},
		{Provider: "exe", Machine: "odd", State: model.MachineRunning},
	}
}

// A machine attn made that no host holds is a row under the hosts. It has
// no agents and starts none; its details say both ways on; A on it opens
// the form for it, and its add goes on with it, named so nothing new is
// made where it is gone: no option is asked for or given.
func TestUnheldMachines(t *testing.T) {
	m, api, attn := addModel(t, 160, 40)
	m = serve(t, m, api, func() { api.unheld = someUnheld() })
	if got := rowLine(t, m, "sb9-0a1b2c"); got != "sb9-0a1b2c kept – – exe (lon) attn made it, no host holds it · asleep" {
		t.Errorf("the row %q", got)
	}
	if got := rowLine(t, m, "odd"); got != "odd kept – – exe attn made it, no host holds it" {
		t.Errorf("the row %q", got)
	}
	on := onHost(t, m, "sb9-0a1b2c")
	for key, want := range map[string]string{"enter": "No agents on sb9-0a1b2c: attn made it, no host holds it", "N": "No agent can start on sb9-0a1b2c: attn made it, no host holds it"} {
		if at, cmd := pressCmd(t, on, key); at.hostView.level != hostsLevel || at.picker != nil || cmd != nil || lastToast(at) != want {
			t.Errorf("%s: level %d, toasts %q", key, at.hostView.level, toastTexts(at))
		}
	}
	if bar := statusWords(on); !strings.HasPrefix(bar, "d details → A add a host j/k ↓/↑ esc board ←") {
		t.Errorf("the status bar %q", bar)
	}
	for host, want := range map[string][]string{
		"sb9-0a1b2c": {"fix A, with it selected, goes on with it as sb9", "ssh exe.dev rm sb9-0a1b2c removes it", "state asleep, as exe says", "location exe sb9-0a1b2c (lon) · standalone · attn's"},
		"odd":        {"fix attn host add <name> exe odd holds it", "ssh exe.dev rm odd removes it", "state running, as exe says"},
	} {
		screen := strings.ReplaceAll(words(press(t, onHost(t, m, host), "d")), " │ │ ", " ")
		for _, w := range want {
			if !strings.Contains(screen, w) {
				t.Errorf("%s's details lack %q: %s", host, w, screen)
			}
		}
	}
	if f := press(t, onHost(t, m, "odd"), "A").hostForm; f == nil || !f.name.empty() || f.provider != "exe" {
		t.Errorf("A on one no name was made for: %+v", f)
	}

	form := press(t, on, "A")
	if f := form.hostForm; f == nil || f.name.value() != "sb9" || f.provider != "exe" {
		t.Fatalf("A: %+v", f)
	}
	if !strings.Contains(formWords(form), "exe's sb9-0a1b2c, which attn made before, goes on: nothing new is made") {
		t.Errorf("the form: %q", formWords(form))
	}
	if fields := form.hostFields(*form.hostForm); slices.Contains(fields, formField{flagField, "standalone"}) {
		t.Errorf("the keys stop at %+v", fields)
	}
	if other := press(t, form, "x"); strings.Contains(formWords(other), "goes on") || !strings.Contains(formWords(other), "exe makes sb9x-<6 hex>") {
		t.Errorf("another name: %q", formWords(other))
	}
	form.hostForm.flags = []string{"standalone"}
	adding, cmd := adds(t, form, "sb9")
	if got := strings.Join(attn.last().args, " "); got != "host new sb9 exe --machine sb9-0a1b2c --hooks" {
		t.Errorf("ran %q", got)
	}
	if rows := adding.hostsShown(); len(rows) != 10 || adding.hostSelected().Name != "sb9" || rows[len(rows)-1].Name != "odd" {
		t.Errorf("%d rows, on %s, the last %s", len(rows), adding.hostSelected().Name, rows[len(rows)-1].Name)
	}
	if screen := words(press(t, adding, "d")); !strings.Contains(screen, "machine exe's sb9-0a1b2c, which attn made before") {
		t.Errorf("its details: %s", screen)
	}
	attn.last().sayErr(t, "attn: sb9: no")
	if failed := ends(t, adding, cmd, attn, errExit1); len(failed.hostsShown()) != 10 {
		t.Errorf("failed, %d rows: want the machine shown as its add alone", len(failed.hostsShown()))
	}
}

// The form, the rows and their details, at 120×32 and 80×24.
func TestAddHostGolden(t *testing.T) {
	for _, size := range [][2]int{{120, 32}, {80, 24}} {
		w, h := size[0], size[1]
		at := func(name string) string { return fmt.Sprintf("addhost_%s_%dx%d", name, w, h) }
		m, api, attn := addModel(t, w, h)
		form := switchBy(t, m, "A")
		golden(t, at("empty"), form)
		golden(t, at("filled"), typedIn(t, form, "sb3"))
		golden(t, at("wrong_name"), typedIn(t, form, "Box"))
		golden(t, at("standalone"), press(t, typedIn(t, form, "sb3"), "tab", "tab", "space"))
		two := form
		two.providersRead = false
		api.providers = []model.Provider{exeProvider, fakeProvider}
		two = run(t, two, two.fetchCmd())
		golden(t, at("two_providers"), press(t, typedIn(t, two, "sb3"), "tab"))
		golden(t, at("other_provider"), press(t, typedIn(t, two, "sb3"), "tab", "right"))

		adding, cmd := adds(t, press(t, typedIn(t, form, "sb3"), "tab", "tab", "space"), "sb3")
		adding.now = testNow.Add(2 * time.Minute)
		golden(t, at("starting"), adding)
		rows := append(make([]string, 0, 1+len(addSteps)), rowLine(t, adding, "sb3"))
		for _, step := range addSteps {
			attn.last().say(t, "sb3: "+step)
			adding, cmd = hears(t, adding, cmd)
			rows = append(rows, rowLine(t, adding, "sb3"))
		}
		checkGolden(t, at("steps"), strings.Join(rows, "\n"))
		golden(t, at("adding"), adding)
		golden(t, at("adding_details"), press(t, adding, "d"))
		golden(t, at("adding_agents"), press(t, adding, "enter"))
		for i := range 30 {
			attn.last().say(t, fmt.Sprintf("line %d", i))
		}
		adding, _ = hears(t, adding, cmd)
		golden(t, at("long_details"), press(t, adding, "d"))

		m, api, attn = addModel(t, w, h)
		failed := failedAdd(t, m, attn)
		failed.toasts = nil
		golden(t, at("failed"), failed)
		golden(t, at("failed_details"), press(t, failed, "d"))

		m, api, _ = addModel(t, w, h)
		unheld := onHost(t, serve(t, m, api, func() { api.unheld = someUnheld() }), "sb9-0a1b2c")
		golden(t, at("kept"), unheld)
		golden(t, at("kept_details"), press(t, unheld, "d"))
		golden(t, at("goes_on"), press(t, unheld, "A"))

		board, _ := hostsModel(t, w, h, false)
		golden(t, at("palette"), typePalette(t, press(t, board, ":"), "add host"))
		golden(t, at("keys"), typedIn(t, press(t, board, "?", "/"), "host"))
	}
}

// sshForm is m's form for vm reached by ssh, the keys on its destination.
func sshForm(t *testing.T, m Model) Model {
	t.Helper()
	m = press(t, typedIn(t, switchBy(t, m, "A"), "vm"), "tab", "left", "tab")
	if f := m.hostForm; f == nil || chosen(m) != "ssh" || f.at.kind != destField {
		t.Fatalf("the form by ssh: %+v", f)
	}
	return m
}

// lineUnder is the line of m's form under its row label, its words one space
// apart.
func lineUnder(t *testing.T, m Model, label string) string {
	t.Helper()
	box := strings.Split(ansi.Strip(m.hostFormBox(*m.hostForm)), "\n")
	i := slices.IndexFunc(box, func(l string) bool { return strings.HasPrefix(l, "▌ "+label+" ") })
	if i < 0 {
		t.Fatalf("no %s row:\n%s", label, strings.Join(box, "\n"))
	}
	return strings.Join(strings.Fields(strings.TrimPrefix(box[i+1], "▌")), " ")
}

// The destination is taken as attn host add takes it, saying under it why
// one can't be as it is typed, and that ssh would read a + in an ssh://
// user as a space; Enter does nothing until it can be, and the form is as
// tall as for a new machine. What Enter does is said with the destination
// in it, cut where it is long.
func TestAddHostDestinations(t *testing.T) {
	m, _, attn := sshModel(t, 120, 32)
	const rule = "letters, digits and ._-+@:[]/, no leading -, at most 255"
	for _, c := range []struct{ dest, why string }{
		{"", ""},
		{"dev@vm.example", ""},
		{"box", ""},
		{"vm+box@vm.exe.xyz", ""},
		{"ssh://dev@vm.example:2222", ""},
		{"ssh://dev@[::1]:22", ""},
		{"ssh://vm+box@vm.exe.xyz", "ssh reads + in an ssh:// user as a space: write user@host"},
		{"ssh://vm+box@vm.exe.xyz:22", "ssh reads + in an ssh:// user as a space: write user@host"},
		{"-oProxyCommand=sh", rule},
		{"dev vm", rule},
		{"dev@vm;sh", rule},
		{strings.Repeat("a", 256), rule},
	} {
		at := typedIn(t, sshForm(t, m), c.dest)
		if got := at.hostForm.dest.value(); got != c.dest {
			t.Fatalf("typed %q, the destination is %q", c.dest, got)
		}
		if why := lineUnder(t, at, destLabel); why != c.why {
			t.Errorf("%q: %q under it, want %q", c.dest, why, c.why)
		}
		if h := len(strings.Split(at.hostFormBox(*at.hostForm), "\n")); h != 15 {
			t.Errorf("%q: the form is %d rows tall, want 15 as for a new machine", c.dest, h)
		}
		ran := len(attn.ran)
		entered, cmd := pressCmd(t, at, "enter")
		if valid := c.dest != "" && c.why == ""; (entered.hostForm == nil) != valid || (cmd != nil) != valid || (len(attn.ran) > ran) != valid {
			t.Errorf("Enter on %q: form %+v, command %v", c.dest, entered.hostForm, cmd != nil)
		}
	}
	at := sshForm(t, m)
	if words := formWords(at); !strings.Contains(words, "Add a host a machine you reach by ssh, with attn put on it ") ||
		!strings.Contains(words, " machine ‹ one you reach by ssh › destination a ~/.ssh/config alias, user@host, or ssh://user@host:port hooks ") ||
		!strings.Contains(words, " attn puts itself on <destination> over your ssh, and holds it as vm ") {
		t.Errorf("the form by ssh, empty: %q", words)
	}
	if words := formWords(typedIn(t, at, "dev@vm.example")); !strings.Contains(words, " attn puts itself on dev@vm.example over your ssh, and holds it as vm ") {
		t.Errorf("the form by ssh, filled: %q", words)
	}
	long := strings.Repeat("d", 200) + "@vm.example"
	if words := formWords(typedIn(t, at, long)); !strings.Contains(words, " attn puts itself on "+strings.Repeat("d", shownDest-1)+"… over your ssh") {
		t.Errorf("a long destination: %q", words)
	}
	if words := formWords(press(t, typedIn(t, at, "dev@vm.example"), "shift+tab", "shift+tab", "backspace", "backspace")); !strings.Contains(words, " and holds it as <name> ") {
		t.Errorf("with no name: %q", words)
	}
}

// An add by ssh runs attn host add, its row at the hosts' end saying where
// it is (the destination) and what the command says as it goes; once it
// ends, the daemon's row takes its place, with a toast.
func TestAddHostBySSH(t *testing.T) {
	m, api, attn := sshModel(t, 240, 40)
	m, cmd := adds(t, typedIn(t, sshForm(t, m), "dev@vm.example"), "vm")
	m.now = testNow.Add(2 * time.Minute)
	if got := rowLine(t, m, "vm"); got != "vm adding 2m 0 – dev@vm.example starting attn host add" {
		t.Errorf("the row before the command's first word: %q", got)
	}
	for _, step := range []string{
		"Linux x86_64 (bash); nothing of attn's there yet", "pushing attn dev (55cfe8f) for linux/amd64",
		"pushing attn dev (55cfe8f) for linux/amd64: 9.8 MB … 3.1 s", "checked (sha256 6abdffedcd664c1b), in place at ~/.attn/builds/6abdffedcd664c1b",
		"kept detached: no systemd there", "attn's hooks put in /home/dev/.claude/settings.json, which attn backed up first", "holding it: restarting the daemon",
	} {
		attn.last().say(t, "vm: "+step)
		if m, cmd = hears(t, m, cmd); rowLine(t, m, "vm") != "vm adding 2m 0 – dev@vm.example "+step {
			t.Errorf("the row %q, want %q", rowLine(t, m, "vm"), step)
		}
	}
	if screen := words(press(t, m, "d")); !strings.Contains(screen, "machine one you reach by ssh") || !strings.Contains(screen, "location ssh dev@vm.example") ||
		!strings.Contains(screen, "hooks yes") || !strings.Contains(screen, "state adding since") {
		t.Errorf("its details: %s", screen)
	}
	vm := model.Host{Name: "vm", Kind: model.HostKindSSH, State: model.HostConnected, Since: testNow, SSH: "dev@vm.example",
		Harnesses: []model.HostHarness{{ID: model.HarnessClaude, Name: "Claude Code", Missing: true}}}
	serve(t, m, api, func() { api.hosts = append(slices.Clone(api.hosts), vm) })
	attn.last().say(t, "vm: added to config.yaml; restarted the daemon; vm connected", "on vm:", "✓ tmux  3.5a")
	m = ends(t, m, cmd, attn, nil)
	if got := rowLine(t, m, "vm"); !strings.HasPrefix(got, "vm connected 0 – dev@vm.example") || m.hostSelected().Name != "vm" || len(m.adds) != 0 {
		t.Errorf("added: %q, on %s, adds %+v", got, m.hostSelected().Name, m.adds)
	}
	if lastToast(m) != "vm added: connected" {
		t.Errorf("toasts %q", toastTexts(m))
	}
}

// vmKey is vm's host key, new to ssh, as attn host add shows it.
const vmKey = "SHA256:uNiVztksCsDhcc0u9e8BujQXVUpKZIDTMczCvj3tD2s"

// failedSSHAdd is m with an add of vm by ssh that failed as ssh didn't know
// the host's key, which the command shows.
func failedSSHAdd(t *testing.T, m Model, attn *fakeAttn) Model {
	t.Helper()
	m, cmd := adds(t, typedIn(t, sshForm(t, m), "dev@vm.example"), "vm")
	attn.last().sayErr(t, "attn: vm: needs you: dev@vm.example's host key is new to ssh: ED25519 "+vmKey+"; if it is the host's, --host-key "+vmKey+" trusts it")
	return ends(t, m, cmd, attn, errExit1)
}

// An add by ssh that the command refused is a failed row, its why the
// command's, which names its next step; its details say that A tries again,
// and A on it opens the form as that add was. A host key new to ssh is the
// why less the command's word on --host-key: the details show its whole
// fingerprint and say that A trusts it, and A on the row, in Hosts, runs
// the add again at once with --host-key and that fingerprint, its status
// bar saying so. Another key on that try is the why then, which A trusts.
func TestAddHostBySSHFailed(t *testing.T) {
	m, _, attn := sshModel(t, 160, 40)
	failed := failedSSHAdd(t, m, attn)
	const why = "needs you: dev@vm.example's host key is new to ssh: ED25519 " + vmKey
	if a := failed.adds; len(a) != 1 || a[0].failed != why || a[0].newKey != vmKey {
		t.Errorf("adds %+v", a)
	}
	if got := rowLine(t, failed, "vm"); !strings.HasPrefix(got, "vm failed 0 – dev@vm.example needs you: dev@vm.example's host key") {
		t.Errorf("the row %q", got)
	}
	if toast := lastToast(failed); toast != "Couldn't add vm: "+why {
		t.Errorf("the toast %q", toast)
	}
	if foot := words(failed); !strings.Contains(foot, " A trust its key ") || strings.Contains(foot, "add a host") {
		t.Errorf("the status bar: %s", foot)
	}
	details := press(t, failed, "d")
	screen := strings.ReplaceAll(words(details), " │ │ ", " ")
	for _, w := range []string{"why " + why + " fix", "fix A, with vm selected, trusts this key and tries again X clears this row machine", "machine one you reach by ssh",
		"location ssh dev@vm.example", "hooks yes"} {
		if !strings.Contains(screen, w) {
			t.Errorf("its details lack %q: %s", w, screen)
		}
	}
	if strings.Contains(screen, "--host-key") || strings.Contains(screen, "said") {
		t.Errorf("its details say the command's word on --host-key: %s", screen)
	}
	for at, sel := range map[string]Model{"the hosts": failed, "its details": details} {
		ran := len(attn.ran)
		again, cmd := pressCmd(t, sel, "A")
		if again.hostForm != nil || cmd == nil || len(attn.ran) != ran+1 ||
			strings.Join(attn.last().args, " ") != "host add vm ssh dev@vm.example --hooks --host-key "+vmKey || again.adding() != "vm" {
			t.Errorf("A in %s: form %+v, ran %q", at, again.hostForm, attn.last().args)
		}
		if got := rowLine(t, again, "vm"); !strings.HasPrefix(got, "vm adding") {
			t.Errorf("A in %s: the row %q", at, got)
		}
	}
	const other = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	again, cmd := pressCmd(t, failed, "A")
	attn.last().sayErr(t, "attn: vm: needs you: dev@vm.example's host key is new to ssh: ED25519 "+other+", not "+vmKey+
		", which you said to trust; if it is the host's, --host-key "+other+" trusts it")
	again = ends(t, again, cmd, attn, errExit1)
	if a := again.adds; len(a) != 1 || a[0].newKey != other ||
		a[0].failed != "needs you: dev@vm.example's host key is new to ssh: ED25519 "+other+", not "+vmKey+", which you said to trust" {
		t.Errorf("another key: adds %+v", a)
	}

	for _, c := range []struct{ said, why string }{
		{"attn: vm: looking at the host: needs you: ssh doesn't know dev@vm.example's host key (Host key verification failed.): run ssh dev@vm.example once by hand to check and accept it",
			"looking at the host: needs you: ssh doesn't know dev@vm.example's host key (Host key verification failed.): run ssh dev@vm.example once by hand to check and accept it"},
		{"attn: vm: needs you: dev@box's host key is new to ssh: ED25519 " + vmKey + "; if it is the host's, --host-key " + vmKey + " trusts it",
			"needs you: dev@box's host key is new to ssh: ED25519 " + vmKey + "; if it is the host's, --host-key " + vmKey + " trusts it"},
		{"attn: vm: needs you: dev@vm.example's host key is new to ssh: ED25519 SHA256:short; if it is the host's, --host-key SHA256:short trusts it",
			"needs you: dev@vm.example's host key is new to ssh: ED25519 SHA256:short; if it is the host's, --host-key SHA256:short trusts it"},
	} {
		m, _, attn := sshModel(t, 160, 40)
		m, cmd := adds(t, typedIn(t, sshForm(t, m), "dev@vm.example"), "vm")
		attn.last().sayErr(t, c.said)
		if m = ends(t, m, cmd, attn, errExit1); len(m.adds) != 1 || m.adds[0].failed != c.why || m.adds[0].newKey != "" {
			t.Errorf("%s: adds %+v", c.said, m.adds)
		}
		again := press(t, m, "A")
		if f := again.hostForm; f == nil || f.name.value() != "vm" || chosen(again) != "ssh" || f.dest.value() != "dev@vm.example" || !f.hooks {
			t.Fatalf("%s: A opened %+v", c.said, f)
		}
		if again, _ = adds(t, again, "vm"); strings.Join(attn.last().args, " ") != "host add vm ssh dev@vm.example --hooks" {
			t.Errorf("%s: tried again: %q", c.said, attn.last().args)
		}
	}

	for _, c := range []struct{ said, why string }{
		{"attn: refused: vm runs a node that follows another attn (a-1234abcd): attn host take vm follows it from this Mac",
			"refused: vm runs a node that follows another attn (a-1234abcd): attn host take vm follows it from this Mac"},
		{"attn: refused: vm runs Darwin; attn puts itself on Linux alone", "refused: vm runs Darwin; attn puts itself on Linux alone"},
		{"attn: refused: vm has a ~/.attn that isn't attn's (no .attn-home in it): move it aside, and attn makes its own",
			"refused: vm has a ~/.attn that isn't attn's (no .attn-home in it): move it aside, and attn makes its own"},
		{"attn: vm: pushing the build: interrupted; it took away the ~/.attn it made there", "pushing the build: interrupted; it took away the ~/.attn it made there"},
		{"", "attn host add ended: exit status 1"},
	} {
		m, _, attn := sshModel(t, 160, 40)
		m, cmd := adds(t, typedIn(t, sshForm(t, m), "dev@vm.example"), "vm")
		if c.said != "" {
			attn.last().sayErr(t, c.said)
		}
		if m = ends(t, m, cmd, attn, errExit1); len(m.adds) != 1 || m.adds[0].failed != c.why {
			t.Errorf("%s: adds %+v", c.said, m.adds)
		}
	}
}

// Quitting while an add by ssh runs says where it left the host: in the
// command's words, or, where it was killed before it said any, that what it
// put there is left, and the command that goes on with it.
func TestAddHostBySSHCutOff(t *testing.T) {
	for _, c := range []struct {
		name, said, want string
		stuck            bool
	}{
		{"saying so", "cut off; the ~/.attn it made there is left: the same attn host add again goes on with it",
			"vm was being added and was cut off: the ~/.attn it made there is left: the same attn host add again goes on with it", false},
		{"killed", "", "vm was being added and was cut off: any ~/.attn it made there is left: attn host add vm ssh dev@vm.example --hooks again goes on with it", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m, _, attn := sshModel(t, 120, 32)
				m, _ = adds(t, typedIn(t, sshForm(t, m), "dev@vm.example"), "vm")
				child := attn.last()
				end := func() { child.ended <- errExit1 }
				child.interrupted = func() {
					if c.said != "" {
						child.say(t, "vm: "+c.said)
					}
					if !c.stuck {
						end()
					}
				}
				child.killed = end
				var said []string
				if err := m.runs.cutOff(func(words string) { said = append(said, words) }); err != nil || said[len(said)-1] != c.want {
					t.Errorf("said %q, %v; want %q", said, err, c.want)
				}
			})
		})
	}
}

// With this Mac alone, the hosts say what A adds: a new machine at each
// provider that makes them, or one reached by ssh; that alone where none
// does.
func TestAddHostFoot(t *testing.T) {
	m, api := viewsModel(t, 120, 32)
	m.providersRead = false
	for _, c := range []struct {
		providers []model.Provider
		want      string
	}{
		{[]model.Provider{exeProvider, fakeProvider}, "A adds a host: a new machine at exe or fake, or one you reach by ssh"},
		{[]model.Provider{{Name: "rented", Capabilities: []string{"start"}}}, "A adds a host: one you reach by ssh"},
	} {
		at := serve(t, m, api, func() { api.providers = c.providers })
		if got := strings.Join(at.hostsFoot(), " "); !strings.Contains(ansi.Strip(got), c.want) {
			t.Errorf("%q, want %q", ansi.Strip(got), c.want)
		}
	}
}

// The form by ssh, empty, filled and with a destination ssh would misread;
// an add by ssh under way, failed, and its details; at 120×32 and 80×24.
func TestAddHostBySSHGolden(t *testing.T) {
	for _, size := range [][2]int{{120, 32}, {80, 24}} {
		w, h := size[0], size[1]
		at := func(name string) string { return fmt.Sprintf("addhost_ssh_%s_%dx%d", name, w, h) }
		m, _, attn := sshModel(t, w, h)
		form := sshForm(t, m)
		golden(t, at("empty"), form)
		golden(t, at("filled"), typedIn(t, form, "dev@vm.example"))
		golden(t, at("wrong_destination"), typedIn(t, form, "ssh://vm+box@vm.exe.xyz"))

		adding, cmd := adds(t, typedIn(t, form, "dev@vm.example"), "vm")
		attn.last().say(t, "vm: Linux x86_64 (bash); nothing of attn's there yet", "vm: pushing attn dev (55cfe8f) for linux/amd64")
		adding, _ = hears(t, adding, cmd)
		adding.now = testNow.Add(time.Minute)
		golden(t, at("adding"), adding)
		golden(t, at("adding_details"), press(t, adding, "d"))

		m, _, attn = sshModel(t, w, h)
		failed := failedSSHAdd(t, m, attn)
		failed.toasts = nil
		golden(t, at("failed"), failed)
		golden(t, at("failed_details"), press(t, failed, "d"))
	}
}
