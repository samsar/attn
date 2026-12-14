package tui

import (
	"fmt"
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

// actModel is Hosts at w×h holding someMachines and sb7, attn's, running
// and connected with two agents, one working, whose board runs attn's
// commands through the fake returned.
func actModel(t *testing.T, w, h int) (Model, *fakeAPI, *fakeAttn) {
	t.Helper()
	m, api := viewsModel(t, w, h)
	local, hosts := someMachines()
	sb7 := hosts[0]
	sb7.Name, sb7.Kind, sb7.State, sb7.Why, sb7.Machine, sb7.MachineState, sb7.Location = "sb7", model.HostKindSSH, model.HostConnected, "", "sb7-3fa9c2",
		model.MachineRunning, "sb7-3fa9c2 (lon)"
	m = serve(t, m, api, func() {
		hosts = append(hosts, sb7)
		api.local, api.hosts = &local, hosts
		api.f.Status.Claude.Version, api.f.Status.Hooks.Installed = "2.1.304", true
		cols := api.f.Board.Columns
		cols[0].Rows[0].Host, cols[1].Rows[0].Host = "sb7", "sb7"
	})
	m.homeDir = pickerHome
	attn := &fakeAttn{}
	m.runs.attn = attn.run
	return switchBy(t, m, "3"), api, attn
}

// acts is m with key pressed, host's command under way, and what waits for
// what it says.
func acts(t *testing.T, m Model, key, host string) (Model, tea.Cmd) {
	t.Helper()
	m, cmd := pressCmd(t, m, key)
	if m.act == nil || m.act.host != host || cmd == nil {
		t.Fatalf("%s: doing %+v, command %v, toasts %q", key, m.act, cmd != nil, toastTexts(m))
	}
	return m, cmd
}

// hearsAct is m once it took in what its command said.
func hearsAct(t *testing.T, m Model, cmd tea.Cmd) (Model, tea.Cmd) {
	t.Helper()
	msg, ok := cmd().(actSaidMsg)
	if !ok {
		t.Fatalf("heard %T", msg)
	}
	next, cmd := m.Update(msg)
	return next.(Model), cmd
}

// endsAct has the last command end with err, and m take that in.
func endsAct(t *testing.T, m Model, cmd tea.Cmd, attn *fakeAttn, err error) Model {
	t.Helper()
	attn.last().ended <- err
	for {
		msg := cmd()
		if _, ok := msg.(actHeldMsg); ok && m.act == nil {
			t.Fatal("the row said nothing as the hosts were read")
		}
		next, then := m.Update(msg)
		m, cmd = next.(Model), then
		if _, ok := msg.(actHeldMsg); ok {
			return run(t, m, cmd)
		}
	}
}

// p pauses the host selected and u resumes it, at once, by attn host pause
// and start: its row says what goes on, and a toast how it ended, how many
// agents it froze too.
func TestPauseAndResumeAHost(t *testing.T) {
	m, api, attn := actModel(t, 160, 40)
	m, cmd := acts(t, onHost(t, m, "sb7"), "p", "sb7")
	if got := strings.Join(attn.last().args, " "); got != "host pause sb7" {
		t.Errorf("p ran attn %s", got)
	}
	m.now = m.now.Add(2 * time.Minute)
	if row := rowLine(t, m, "sb7"); !strings.HasPrefix(row, "sb7 pausing 2m 2 ") || !strings.HasSuffix(row, "asking exe to pause it") {
		t.Errorf("pausing: %s", row)
	}
	attn.last().say(t, "sb7: waiting while attn changes it already")
	m, cmd = hearsAct(t, m, cmd)
	if row := rowLine(t, m, "sb7"); !strings.HasSuffix(row, "waiting while attn changes it already") {
		t.Errorf("another changing it: %s", row)
	}
	attn.last().say(t, "sb7: paused, freezing 1 agent mid-turn; attn host start sb7 goes on with them")
	m, cmd = hearsAct(t, m, cmd)
	if row := rowLine(t, m, "sb7"); !strings.HasSuffix(row, "exe paused it; waiting for it to be asleep") {
		t.Errorf("taken: %s", row)
	}
	if at := ansi.Strip(press(t, m, "d").View().Content); !strings.Contains(at, "now       pausing since ") || strings.Contains(at, "pausing 2m") {
		t.Errorf("its details:\n%s", at)
	}
	api.mu.Lock()
	api.hosts[len(api.hosts)-1].MachineState, api.hosts[len(api.hosts)-1].State = model.MachineAsleep, model.HostOffline
	api.mu.Unlock()
	m = endsAct(t, m, cmd, attn, nil)
	if got := lastToast(m); got != "sb7 paused, 1 agent frozen mid-turn: u resumes it" || m.act != nil || m.runs.act != nil {
		t.Errorf("paused: %q; doing %+v", got, m.act)
	}
	if row := rowLine(t, m, "sb7"); !strings.HasPrefix(row, "sb7 asleep ") || !strings.HasSuffix(row, " u resumes it") {
		t.Errorf("asleep: %s", row)
	}

	m, cmd = acts(t, m, "u", "sb7")
	if got := strings.Join(attn.last().args, " "); got != "host start sb7" {
		t.Errorf("u ran attn %s", got)
	}
	if row := rowLine(t, m, "sb7"); !strings.HasPrefix(row, "sb7 resuming ") || !strings.HasSuffix(row, "asking exe to resume it") {
		t.Errorf("resuming: %s", row)
	}
	attn.last().say(t, "sb7: starting; attn connects once it runs")
	m, cmd = hearsAct(t, m, cmd)
	if row := rowLine(t, m, "sb7"); !strings.HasSuffix(row, "exe started it; waiting for it to connect") {
		t.Errorf("taken: %s", row)
	}
	attn.last().say(t, "sb7: running; connected")
	if m = endsAct(t, m, cmd, attn, nil); lastToast(m) != "sb7 resumed: connected" {
		t.Errorf("resumed: %q", lastToast(m))
	}
}

// One that fails says why, as its command does; one the provider took whose
// host doesn't stand as asked in time says how it stands instead.
func TestHostActFailed(t *testing.T) {
	for _, c := range []struct {
		name, host, key  string
		said             []string
		err, toast, left string
	}{
		{"refused by exe", "sb7", "p", nil, "attn: sb7: exe didn't pause its machine sb7-3fa9c2: exe.dev unreachable",
			"Couldn't pause sb7: exe didn't pause its machine sb7-3fa9c2: exe.dev unreachable", ""},
		{"never asleep", "sb7", "p", []string{"sb7: paused; attn host start sb7 goes on with it", "sb7: running; connected"}, "attn: replaced the daemon (pid 7)",
			"sb7 paused, but it isn't asleep yet: running; connected", ""},
		{"never connected", "sb1", "u", []string{"sb1: starting; attn connects once it runs", "sb1: running; offline since 10:42: no route"}, "",
			"sb1 resumed, but it isn't connected yet: running; offline since 10:42: no route", ""},
		{"the daemon gone after exe took it", "sb1", "u", []string{"sb1: starting; attn connects once it runs"}, "attn: the daemon isn't answering",
			"Couldn't resume sb1: the daemon isn't answering", ""},
		{"without a word", "sb1", "u", nil, "", "Couldn't resume sb1: attn host start ended: exit status 1", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, _, attn := actModel(t, 120, 32)
			m, cmd := acts(t, onHost(t, m, c.host), c.key, c.host)
			attn.last().say(t, c.said...)
			if c.err != "" {
				attn.last().sayErr(t, c.err)
			}
			if m = endsAct(t, m, cmd, attn, errExit1); lastToast(m) != c.toast || m.act != nil {
				t.Errorf("%q, want %q; doing %+v", lastToast(m), c.toast, m.act)
			}
		})
	}
	m, _, attn := actModel(t, 120, 32)
	attn.err = errExit1
	if m = press(t, onHost(t, m, "sb7"), "p"); lastToast(m) != "Couldn't pause sb7: exit status 1" || m.act != nil {
		t.Errorf("a command that can't start: %q, doing %+v", lastToast(m), m.act)
	}
}

// X asks before it destroys the host selected, saying what goes with it. y
// alone is yes: Enter does nothing, and n, q and Esc close it. While it is
// destroyed no agent starts there and its agents no longer show; its row
// goes once the daemon no longer holds it.
func TestDestroyAHost(t *testing.T) {
	m, api, attn := actModel(t, 120, 32)
	asked := press(t, press(t, onHost(t, m, "sb7"), "d"), "X")
	box := strings.Join(strings.Fields(strings.ReplaceAll(ansi.Strip(asked.destroyBox("sb7")), "▌", " ")), " ")
	if want := "Destroy a host sb7 Destroy sb7, exe's machine sb7-3fa9c2? Its 2 agents end, and everything on it goes, transcripts included. " +
		"Nothing brings it back. y destroy n/esc cancel"; asked.destroying != "sb7" || box != want {
		t.Errorf("X asks about %q:\n%s\nwant\n%s", asked.destroying, box, want)
	}
	if box := ansi.Strip(asked.destroyBox("sb1")); !strings.Contains(box, "Everything on it goes") {
		t.Errorf("with no agents:\n%s", box)
	}
	for key, open := range map[string]bool{"enter": true, "X": true, "space": true, "j": true, "n": false, "q": false, "esc": false} {
		at := press(t, asked, key)
		if (at.destroying != "") != open || len(attn.ran) != 0 || at.hostSelected().Name != "sb7" {
			t.Errorf("%s: asking about %q, %d commands ran, on %s", key, at.destroying, len(attn.ran), at.hostSelected().Name)
		}
	}

	at, cmd := acts(t, asked, "y", "sb7")
	if got := strings.Join(attn.last().args, " "); got != "host destroy sb7 --yes --end" || at.destroying != "" || at.hostView.level != hostsLevel {
		t.Errorf("y ran attn %s; asking about %q, level %d", got, at.destroying, at.hostView.level)
	}
	if row := rowLine(t, at, "sb7"); !strings.HasPrefix(row, "sb7 destroying 0s 2 ") || !strings.Contains(row, " destroying exe's machine") {
		t.Errorf("destroying: %s", row)
	}
	if n := press(t, at, "N"); n.picker != nil || lastToast(n) != "No agent can start on sb7: attn is destroying it" {
		t.Errorf("N meanwhile: %q", lastToast(n))
	}
	api.mu.Lock()
	api.hosts = api.hosts[:len(api.hosts)-1]
	api.mu.Unlock()
	at = endsAct(t, at, cmd, attn, nil)
	if lastToast(at) != "sb7 destroyed" || at.holds("sb7") || strings.Contains(ansi.Strip(at.hostsBody(120, 20)), "sb7") {
		t.Errorf("destroyed: %q\n%s", lastToast(at), ansi.Strip(at.View().Content))
	}

	gone := serve(t, asked, api, func() {})
	if gone = press(t, gone, "y"); lastToast(gone) != "attn holds no sb7 any more" || len(attn.ran) != 1 {
		t.Errorf("y once it left the hosts: %q, %d commands ran", lastToast(gone), len(attn.ran))
	}
}

// What can't be done says why and runs nothing: to this Mac, a host that is
// no provider's, one its provider lists no more, one in that state already,
// one attn didn't make, a machine no host holds, with a verb its provider
// lacks, with the daemon out of reach or the board outdated.
func TestHostActRefused(t *testing.T) {
	m, api, attn := actModel(t, 160, 40)
	lab := model.Host{Name: "lab", Kind: model.HostKindSSH, State: model.HostConnected, SSH: "ops@lab.example"}
	m = serve(t, m, api, func() { api.hosts, api.unheld = append(api.hosts, lab), someUnheld() })
	stopOnly := m
	stopOnly.providers = []model.Provider{{Name: "exe", Capabilities: []string{"start", "destroy"}}}
	away, old := m, m
	away.disconnectedAt, old.oldBuild = testNow, true
	for _, c := range []struct {
		name            string
		m               Model
		host, key, says string
	}{
		{"pausing this Mac", m, "local", "p", "attn can't pause this Mac"},
		{"destroying this Mac", m, "local", "X", "attn can't destroy this Mac"},
		{"an ssh host", m, "lab", "p", "attn can't pause lab, which isn't a provider's machine"},
		{"an ssh host, destroyed", m, "lab", "X", "attn can't destroy lab, which isn't a provider's machine: attn host remove lab takes attn off it"},
		{"asleep", m, "sb1", "p", "sb1 is asleep already"},
		{"stopped", m, "sb2", "p", "sb2 is stopped already"},
		{"running", m, "sb7", "u", "sb7 is running already"},
		{"starting", m, "sb3", "u", "sb3 is starting already"},
		{"missing", m, "sb4", "X", "exe lists no sb4: attn host forget sb4 once it's gone"},
		{"not attn's", m, "box", "X", "attn didn't make box's machine: attn host destroy box --force destroys it all the same"},
		{"no host's, paused", m, "sb9-0a1b2c", "p", "No host holds sb9-0a1b2c: A goes on with it"},
		{"no host's, destroyed", m, "sb9-0a1b2c", "X", "No host holds sb9-0a1b2c: ssh exe.dev rm sb9-0a1b2c removes it"},
		{"a verb its provider lacks", stopOnly, "sb7", "p", "exe can't pause a machine"},
		{"the daemon out of reach", away, "sb7", "p", "The daemon is out of reach: p works once it's back"},
		{"an outdated board", old, "sb7", "X", "attn was upgraded: quit and reopen the board to destroy a host"},
	} {
		if at := press(t, onHost(t, c.m, c.host), c.key); lastToast(at) != c.says || at.act != nil || at.destroying != "" {
			t.Errorf("%s: %q, want %q; doing %+v, asking about %q", c.name, lastToast(at), c.says, at.act, at.destroying)
		}
	}
	if len(attn.ran) != 0 {
		t.Errorf("%d commands ran", len(attn.ran))
	}
	if box := press(t, onHost(t, m, "box"), "p"); box.act == nil {
		t.Errorf("a machine attn didn't make can be paused: %q", lastToast(box))
	}
}

// One command about a host runs at a time, an add or a verb: another says
// what goes on, from its key and from a question answered meanwhile.
func TestOneHostAtATime(t *testing.T) {
	m, _, _ := actModel(t, 120, 32)
	pausing, _ := acts(t, onHost(t, m, "sb7"), "p", "sb7")
	for _, key := range []string{"p", "u", "X", "A"} {
		if at := press(t, onHost(t, press(t, pausing, "g"), "sb1"), key); lastToast(at) != "Still pausing sb7: one host at a time" || at.hostForm != nil || at.destroying != "" {
			t.Errorf("%s while pausing: %q", key, lastToast(at))
		}
	}
	m, _, attn := actModel(t, 120, 32)
	adding, _ := adds(t, typedIn(t, switchBy(t, m, "A"), "sb8"), "sb8")
	if at := press(t, onHost(t, press(t, adding, "g"), "sb7"), "X"); lastToast(at) != "Still adding sb8: one host at a time" || len(attn.ran) != 1 {
		t.Errorf("X while adding: %q, %d commands ran", lastToast(at), len(attn.ran))
	}
	if at := press(t, onHost(t, press(t, adding, "g"), "sb8"), "p"); lastToast(at) != "Still adding sb8: one host at a time" {
		t.Errorf("p on the host being added: %q", lastToast(at))
	}
}

// Quitting waits for a command the provider hasn't taken, 10 s at most, and
// cuts off one only waiting for its host at once; it says what became of
// the host either way.
func TestHostActCutOff(t *testing.T) {
	const slow = "pausing sb7, which may take 10s"
	for _, c := range []struct {
		name, host, key string
		said, err       string
		ends            time.Duration // when the command ends by itself; 0 for never
		exit            error
		stuck           bool // deaf to the interrupt too
		want            []string
		signals         []string
		took            time.Duration
	}{
		{"exe took the pause", "sb7", "p", "paused; attn host start sb7 goes on with it", "", 0, nil, false, []string{"sb7 was paused"}, []string{"interrupt"}, 0},
		{"exe took the start", "sb1", "u", "starting; attn connects once it runs", "", 0, nil, false,
			[]string{"sb1 is starting: attn host list says once it's connected"}, []string{"interrupt"}, 0},
		{"the pause ends by itself", "sb7", "p", "", "", 3 * time.Second, nil, false, []string{slow, "sb7 was paused"}, nil, 3 * time.Second},
		{"the pause fails", "sb7", "p", "", "attn: sb7: exe didn't pause its machine: no", 500 * time.Millisecond, errExit1, false,
			[]string{"couldn't pause sb7: exe didn't pause its machine: no"}, nil, 500 * time.Millisecond},
		{"the pause hangs", "sb7", "p", "", "", 0, nil, true, []string{slow, "sb7 was being paused and was cut off: attn host list says how it stands"},
			[]string{"interrupt", "kill"}, 12 * time.Second},
		{"the destroy ends by itself", "sb7", "X", "", "", 4 * time.Second, nil, false,
			[]string{"destroying sb7, which may take 10s", "sb7 was destroyed"}, nil, 4 * time.Second},
		{"the destroy hangs", "sb7", "X", "", "", 0, nil, false,
			[]string{"destroying sb7, which may take 10s", "sb7 was being destroyed and was cut off: attn host destroy sb7 again finishes it"}, []string{"interrupt"}, 10 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m, _, attn := actModel(t, 120, 32)
				m = onHost(t, m, c.host)
				if c.key == "X" {
					m, _ = acts(t, press(t, m, "X"), "y", c.host)
				} else {
					m, _ = acts(t, m, c.key, c.host)
				}
				child := attn.last()
				if c.said != "" {
					child.say(t, c.host+": "+c.said)
				}
				if c.ends > 0 {
					time.AfterFunc(c.ends, func() {
						if c.err != "" {
							child.sayErr(t, c.err)
						}
						child.ended <- c.exit
					})
				}
				if c.stuck {
					child.killed = func() { child.ended <- errExit1 }
				} else {
					child.interrupted = func() { child.ended <- errExit1 }
				}
				start := time.Now()
				var said []string
				if err := m.runs.cutOff(func(words string) { said = append(said, words) }); err != nil || !slices.Equal(said, c.want) || !slices.Equal(child.signals, c.signals) {
					t.Errorf("said %q after %q, %v; want %q after %q", said, child.signals, err, c.want, c.signals)
				}
				if took := time.Since(start); took != c.took {
					t.Errorf("took %s, want %s", took, c.took)
				}
			})
		})
	}
}

// The status bar names what can be done to the host selected; the palette
// has a row for each in Hosts alone, the ones that can't saying why; each is
// rebound as any key is.
func TestHostVerbKeys(t *testing.T) {
	m, _, _ := actModel(t, 200, 40)
	for host, want := range map[string][]string{
		"local": nil, "sb7": {"p pause", "X destroy"}, "sb1": {"u resume", "X destroy"}, "sb3": {"X destroy"}, "box": {"p pause"}, "sb4": nil,
	} {
		for _, at := range []Model{onHost(t, m, host), press(t, onHost(t, m, host), "d")} {
			lines := strings.Split(ansi.Strip(at.View().Content), "\n")
			bar := strings.Join(strings.Fields(lines[len(lines)-1]+" "+lines[len(lines)-2]), " ")
			for _, hint := range []string{"p pause", "u resume", "X destroy"} {
				if strings.Contains(bar, hint) != slices.Contains(want, hint) {
					t.Errorf("%s: %q, want %q in it: %t", host, bar, hint, slices.Contains(want, hint))
				}
			}
		}
	}
	on := press(t, onHost(t, m, "sb1"), ":")
	for label, why := range map[string]string{"Pause sb1": "sb1 is asleep already", "Resume sb1": "", "Destroy sb1": ""} {
		i := slices.IndexFunc(on.paletteItems(), func(it paletteItem) bool { return it.label == label })
		if i < 0 || on.paletteItems()[i].why != why {
			t.Errorf("the palette's %s: %d", label, i)
		}
	}
	if at := press(t, typePalette(t, on, "wake"), "enter"); at.act == nil || at.act.verb != resumeVerb {
		t.Errorf("wake in the palette: %+v, %q", at.act, toastTexts(at))
	}
	if at := press(t, typePalette(t, press(t, onHost(t, m, "sb7"), ":"), "destroy"), "enter"); at.destroying != "sb7" {
		t.Errorf("destroy in the palette asks about %q", at.destroying)
	}
	board := switchBy(t, m, "1")
	if slices.ContainsFunc(press(t, board, ":").paletteItems(), func(it paletteItem) bool { return it.name == keys.DestroyHost }) {
		t.Error("the board's palette offers to destroy a host")
	}
	rebound := withKeys(t, m, yourKeys(map[string][]string{keys.PauseHost: {"P"}}))
	if at := press(t, onHost(t, rebound, "sb7"), "P"); at.act == nil || press(t, onHost(t, rebound, "sb7"), "p").act != nil {
		t.Errorf("rebound to P: %+v", at.act)
	}
	unbound := withKeys(t, m, yourKeys(map[string][]string{keys.ResumeHost: {}}))
	if row := rowLine(t, unbound, "sb1"); !strings.HasSuffix(row, "attn host start sb1 resumes it") {
		t.Errorf("with no key to resume: %s", row)
	}
}

// Hosts as one is paused, resumed and destroyed, its details, the question,
// and a sleeping one selected, at both sizes.
func TestHostActsGolden(t *testing.T) {
	for _, size := range [][2]int{{120, 32}, {80, 24}} {
		w, h := size[0], size[1]
		at := func(name string) string { return fmt.Sprintf("hostacts_%s_%dx%d", name, w, h) }
		m, _, attn := actModel(t, w, h)
		golden(t, at("asleep"), onHost(t, m, "sb1"))
		golden(t, at("asleep_details"), press(t, onHost(t, m, "sb1"), "d"))
		golden(t, at("running"), onHost(t, m, "sb7"))
		golden(t, at("asks"), press(t, onHost(t, m, "sb7"), "X"))
		golden(t, at("palette"), typePalette(t, press(t, onHost(t, m, "sb7"), ":"), "sb7"))
		pausing, cmd := acts(t, onHost(t, m, "sb7"), "p", "sb7")
		pausing.now = testNow.Add(time.Minute)
		attn.last().say(t, "sb7: paused; attn host start sb7 goes on with it")
		pausing, _ = hearsAct(t, pausing, cmd)
		golden(t, at("pausing"), pausing)
		golden(t, at("pausing_details"), press(t, pausing, "d"))
		m, _, _ = actModel(t, w, h)
		destroying, _ := acts(t, press(t, onHost(t, m, "sb7"), "X"), "y", "sb7")
		golden(t, at("destroying"), destroying)
	}
}
