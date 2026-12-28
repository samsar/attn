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
	if m.act[host] == nil || cmd == nil {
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
	if got := lastToast(m); got != "sb7 paused, 1 agent frozen mid-turn: u resumes it" || m.act != nil || len(m.runs.act) != 0 {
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
		{"still starting", "sb1", "u", []string{"sb1: starting; attn connects once it runs", "sb1: starting since 10:42, as exe says"}, "",
			"sb1 resumed, but it isn't connected yet: starting since 10:42, as exe says", ""},
		{"the daemon gone after exe took it", "sb1", "u", []string{"sb1: starting; attn connects once it runs"}, "attn: the daemon isn't answering",
			"sb1 resumed, but attn can't tell whether it's connected: the daemon isn't answering", ""},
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
	// A destroy whose provider listed no such machine may be one asked through
	// another account, its machine still there: it isn't said to be destroyed.
	m, _, attn := actModel(t, 120, 32)
	m, cmd := acts(t, press(t, onHost(t, m, "sb7"), "X"), "y", "sb7")
	attn.last().say(t, "sb7: out of config.yaml; restarted the daemon; exe lists no sb7-3fa9c2, gone already or another account's")
	if m = endsAct(t, m, cmd, attn, nil); lastToast(m) != "sb7 is off attn, but exe listed no sb7-3fa9c2 to destroy: it's gone, or another account's" {
		t.Errorf("a machine not listed: %q", lastToast(m))
	}
	m, _, attn = actModel(t, 120, 32)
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
	if asked.destroying == nil {
		t.Fatalf("X asks nothing: %q", toastTexts(asked))
	}
	box := strings.Join(strings.Fields(strings.ReplaceAll(ansi.Strip(asked.destroyBox(*asked.destroying)), "▌", " ")), " ")
	if want := "Destroy a host sb7 Destroy sb7, exe's machine sb7-3fa9c2? Its 2 agents end, and everything on it goes, transcripts included. " +
		"Nothing brings it back. y destroy n/esc cancel"; asked.destroying.host != "sb7" || box != want {
		t.Errorf("X asks about %q:\n%s\nwant\n%s", asked.destroying.host, box, want)
	}
	if box := ansi.Strip(asked.destroyBox(hostAct{host: "sb1", provider: "exe", machine: "sb1-3fa9c2"})); !strings.Contains(box, "Everything on it goes") {
		t.Errorf("with no agents:\n%s", box)
	}
	for key, open := range map[string]bool{"enter": true, "X": true, "space": true, "j": true, "n": false, "q": false, "esc": false} {
		at := press(t, asked, key)
		if (at.destroying != nil) != open || len(attn.ran) != 0 || at.hostSelected().Name != "sb7" {
			t.Errorf("%s: asking about %+v, %d commands ran, on %s", key, at.destroying, len(attn.ran), at.hostSelected().Name)
		}
	}

	at, cmd := acts(t, asked, "y", "sb7")
	if got := strings.Join(attn.last().args, " "); got != "host destroy sb7 --machine=sb7-3fa9c2 --yes --end" || at.destroying != nil || at.hostView.level != hostsLevel {
		t.Errorf("y ran attn %s; asking about %+v, level %d", got, at.destroying, at.hostView.level)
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
	attn.last().say(t, "sb7: out of config.yaml; restarted the daemon; exe's machine sb7-3fa9c2 destroyed")
	at = endsAct(t, at, cmd, attn, nil)
	if lastToast(at) != "sb7 destroyed" || at.holds("sb7") || strings.Contains(ansi.Strip(at.hostsBody(120, 20)), "sb7") {
		t.Errorf("destroyed: %q\n%s", lastToast(at), ansi.Strip(at.View().Content))
	}

}

// The question is about the machine it names. Once the host leaves, or is
// another machine, it closes, saying so; on a screen too small to show it, y
// answers nothing.
func TestDestroyQuestionGoesStale(t *testing.T) {
	m, api, attn := actModel(t, 120, 32)
	asked := press(t, onHost(t, m, "sb7"), "X")
	small := send(t, asked, tea.WindowSizeMsg{Width: minWidth - 1, Height: 32})
	if small = press(t, small, "y"); small.destroying == nil || small.act != nil || len(attn.ran) != 0 {
		t.Errorf("y on a screen too small: asking about %+v, %d commands ran", small.destroying, len(attn.ran))
	}
	if same := serve(t, asked, api, func() {}); same.destroying == nil {
		t.Errorf("closed as the hosts were read, unchanged: %q", toastTexts(same))
	}
	moved := serve(t, asked, api, func() { api.hosts = slices.Clone(api.hosts); api.hosts[len(api.hosts)-1].Machine = "sb7-0a1b2c" })
	if y := press(t, moved, "y"); moved.destroying != nil || lastToast(moved) != "sb7 is another machine now, sb7-0a1b2c: nothing is destroyed" || len(attn.ran) != 0 {
		t.Errorf("another machine: asking about %+v, %q; y ran %d commands, %q", moved.destroying, lastToast(moved), len(attn.ran), lastToast(y))
	}
	left := serve(t, asked, api, func() { api.hosts = api.hosts[:len(api.hosts)-1] })
	if y := press(t, left, "y"); left.destroying != nil || lastToast(left) != "attn holds no sb7 any more" || len(attn.ran) != 0 || y.act != nil {
		t.Errorf("the host left: asking about %+v, %q; y ran %d commands", left.destroying, lastToast(left), len(attn.ran))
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
	unlisted := m
	unlisted.hosts = slices.Clone(m.hosts)
	unlisted.hosts[slices.IndexFunc(m.hosts, func(h model.Host) bool { return h.Name == "fx" })].MachineUnlisted = true
	away, old := m, m
	away.disconnectedAt, old.oldBuild = testNow, true
	for _, c := range []struct {
		name            string
		m               Model
		host, key, says string
	}{
		{"pausing this machine", m, "local", "p", "attn can't pause this machine"},
		{"destroying this machine", m, "local", "X", "attn can't destroy this machine"},
		{"an ssh host", m, "lab", "p", "attn can't pause lab, which isn't a provider's machine"},
		{"asleep", m, "sb1", "p", "sb1 is asleep already"},
		{"stopped", m, "sb2", "p", "sb2 is stopped already"},
		{"running", m, "sb7", "u", "sb7 is running already"},
		{"starting", m, "sb3", "u", "sb3 is starting already"},
		{"missing", m, "sb4", "X", "exe lists no sb4: attn host forget sb4 once it's gone"},
		{"not listed", unlisted, "fx", "X", "exe lists no fx-3fa9c2: attn host remove fx --forget once it's gone"},
		{"not attn's", m, "box", "X", "attn didn't make box's machine: attn host destroy box --force destroys it all the same"},
		{"no host's, paused", m, "sb9-0a1b2c", "p", "No host holds sb9-0a1b2c: A goes on with it"},
		{"no host's, destroyed", m, "sb9-0a1b2c", "X", "No host holds sb9-0a1b2c: ssh exe.dev rm sb9-0a1b2c removes it"},
		{"a verb its provider lacks", stopOnly, "sb7", "p", "exe can't pause a machine"},
		{"the daemon out of reach", away, "sb7", "p", "The daemon is out of reach: p works once it's back"},
		{"an outdated board", old, "sb7", "X", "attn was upgraded: quit and reopen the board to destroy a host"},
	} {
		if at := press(t, onHost(t, c.m, c.host), c.key); lastToast(at) != c.says || at.act != nil || at.destroying != nil {
			t.Errorf("%s: %q, want %q; doing %+v, asking about %+v", c.name, lastToast(at), c.says, at.act, at.destroying)
		}
	}
	if len(attn.ran) != 0 {
		t.Errorf("%d commands ran", len(attn.ran))
	}
	if box := press(t, onHost(t, m, "box"), "p"); box.act == nil {
		t.Errorf("a machine attn didn't make can be paused: %q", lastToast(box))
	}
}

func TestConcurrentHostActions(t *testing.T) {
	m, _, attn := actModel(t, 120, 32)
	m, first := acts(t, onHost(t, press(t, m, "g"), "sb7"), "p", "sb7")
	one := attn.last()
	if at := press(t, m, "X"); at.destroying != nil || lastToast(at) != "Still pausing sb7" {
		t.Fatal(toastTexts(at))
	}
	m, second := acts(t, onHost(t, press(t, m, "g"), "sb1"), "u", "sb1")
	if len(m.act) != 2 || len(attn.ran) != 2 {
		t.Fatal(m.act)
	}
	m = endsAct(t, m, second, attn, nil)
	if m.act["sb7"] == nil || m.act["sb1"] != nil {
		t.Fatal(m.act)
	}
	m = endsAct(t, m, first, &fakeAttn{ran: []*fakeChild{one}}, nil)
	if len(m.act) != 0 || len(m.runs.act) != 0 {
		t.Fatal("commands still active")
	}
}

func TestConcurrentHostAdds(t *testing.T) {
	m, _, attn := actModel(t, 120, 32)
	m, _ = adds(t, typedIn(t, switchBy(t, m, "A"), "sb8"), "sb8")
	if at := press(t, m, "p"); lastToast(at) != "Still adding sb8" {
		t.Fatal(toastTexts(at))
	}
	m, _ = adds(t, typedIn(t, switchBy(t, m, "A"), "sb10"), "sb10")
	m, _ = acts(t, onHost(t, press(t, m, "g"), "sb7"), "p", "sb7")
	if len(attn.ran) != 3 || len(m.runs.add) != 2 || !m.addingHost("sb8") {
		t.Fatal(m.adds)
	}
	for _, child := range attn.ran {
		child.ended <- nil
	}
	for _, r := range m.runs.add {
		<-r.ended
	}
	<-m.runs.act["sb7"].ended
	if err := m.runs.cutOff(func(string) {}); err != nil {
		t.Fatal(err)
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
		{"the pause hangs, another daemon noticed", "sb7", "p", "", "attn: the daemon (pid 7) is another attn", 0, nil, false,
			[]string{slow, "sb7 was being paused and was cut off: attn host list says how it stands"}, []string{"interrupt"}, 10 * time.Second},
		{"the destroy ends by itself", "sb7", "X", "out of config.yaml; restarted the daemon; exe's machine sb7-3fa9c2 destroyed", "", 4 * time.Second, nil, false,
			[]string{"destroying sb7, which may take 10s", "sb7 was destroyed"}, nil, 4 * time.Second},
		{"the destroy finds no machine", "sb7", "X", "out of config.yaml; restarted the daemon; exe lists no sb7-3fa9c2, gone already or another account's", "", 2 * time.Second, nil, false,
			[]string{"destroying sb7, which may take 10s", "sb7 is off attn, but exe listed no sb7-3fa9c2 to destroy: it's gone, or another account's"}, nil, 2 * time.Second},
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
				switch {
				case c.ends > 0:
					time.AfterFunc(c.ends, func() {
						if c.err != "" {
							child.sayErr(t, c.err)
						}
						child.ended <- c.exit
					})
				case c.err != "":
					child.sayErr(t, c.err)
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
	m, api, _ := actModel(t, 200, 40)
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
	if at := press(t, typePalette(t, on, "wake"), "enter"); at.act["sb1"] == nil || at.act["sb1"].verb != resumeVerb {
		t.Errorf("wake in the palette: %+v, %q", at.act, toastTexts(at))
	}
	if at := press(t, typePalette(t, press(t, onHost(t, m, "sb7"), ":"), "destroy"), "enter"); at.destroying == nil || at.destroying.host != "sb7" {
		t.Errorf("destroy in the palette asks about %+v", at.destroying)
	}
	// The palette's rows stay the host's it opened on, and once that is gone
	// act on no other.
	sb7, api2, attn := actModel(t, 120, 32)
	sb7 = typePalette(t, press(t, onHost(t, sb7, "sb7"), ":"), "pause")
	left := press(t, serve(t, sb7, api2, func() { api2.hosts = api2.hosts[:len(api2.hosts)-1] }), "enter")
	i := slices.IndexFunc(left.paletteItems(), func(it paletteItem) bool { return it.label == "Pause sb7" })
	if i < 0 || left.paletteItems()[i].why != "it is no longer selected" || left.act != nil || len(attn.ran) != 0 {
		t.Errorf("Enter on Pause sb7 once it left: doing %+v, %d commands ran, its row %d", left.act, len(attn.ran), i)
	}
	// Until its provider has listed it, whose a machine is isn't known: no hint.
	unsaid := serve(t, m, api, func() {
		api.hosts = slices.Clone(api.hosts)
		api.hosts[len(api.hosts)-1].MachineState, api.hosts[len(api.hosts)-1].Ours = "", false
	})
	if bar := ansi.Strip(onHost(t, press(t, unsaid, "g"), "sb7").View().Content); strings.Contains(bar, "destroy") {
		t.Errorf("a machine not listed yet:\n%s", bar)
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

func TestRemoveSSHHost(t *testing.T) {
	m, api, attn := actModel(t, 120, 32)
	lab := model.Host{Name: "lab", Kind: model.HostKindSSH, State: model.HostConnected, SSH: "ops@lab.example"}
	m = serve(t, m, api, func() { api.hosts = append(api.hosts, lab) })
	ask := press(t, onHost(t, m, "lab"), "X")
	if ask.destroying == nil || !strings.Contains(stripped(ask), "ops@lab.example") || !strings.Contains(stripped(ask), "machine stays") {
		t.Fatal(stripped(ask))
	}
	if no := press(t, ask, "n"); no.destroying != nil || len(attn.ran) != 0 {
		t.Fatal("cancel")
	}
	stale := ask
	stale.hosts = slices.Clone(ask.hosts)
	for i := range stale.hosts {
		if stale.hosts[i].Name == "lab" {
			stale.hosts[i].SSH = "another"
		}
	}
	if m := press(t, stale, "y"); m.destroying != nil || len(attn.ran) != 0 {
		t.Fatal("destination changed")
	}
	m, cmd := acts(t, ask, "y", "lab")
	if got := strings.Join(attn.last().args, " "); got != "host remove lab --ssh=ops@lab.example --yes" {
		t.Fatal(got)
	}
	endsAct(t, m, cmd, attn, nil)
}
