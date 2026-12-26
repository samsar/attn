package tui

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// deskAgent is the chief's desk as an attn-hosted agent in its home,
// waiting on you for an hour, unread unless read.
func deskAgent(read bool) model.Agent {
	return model.Agent{
		ID: "a-00000000c41e", Title: "chief", Folder: "chief", Cwd: "/Users/test/.attn/chief",
		Runtime: model.RuntimeTmux, RunID: "r-00000000c41e", Terminal: model.TerminalTmux, TTY: "/dev/ttys019",
		State: model.StateNeedsYou, Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone, Detail: "turn done",
		Display: model.DisplayFor(model.StateNeedsYou, model.BecauseTurnDone), Since: testNow.Add(-time.Hour), CreatedAt: testNow.Add(-24 * time.Hour),
		Unread: !read, Model: "claude-opus-5-5", Version: "2.1.304",
	}
}

// chiefOf is the desk as GET /v1/chief serves it: running with desk, or
// never started without one; off mirrors chief:, cantStart says why attn
// can't start it.
func chiefOf(desk *model.Agent, running bool) model.Chief {
	c := model.Chief{Harness: "claude", Home: "/Users/test/.attn/chief", Config: "/Users/test/.attn/chief-config/claude", Running: running, Desk: desk}
	if running {
		c.Run = &model.HostedRun{ID: "r-00000000c41e", Runtime: model.RuntimeTmux, Dir: c.Home}
	}
	return c
}

// chiefModel is the card fixture's board at w×h with the daemon serving c
// as the chief's desk.
func chiefModel(t *testing.T, c model.Chief, w, h int) (Model, *fakeAPI, *fakeOpener) {
	t.Helper()
	m, api := apiModel(t, cardFixture(t), w, h)
	api.chief = c
	m = send(t, m, dataMsg{board: api.f.Board, status: api.f.Status, usage: &api.f.Usage, chief: &c, at: testNow})
	return m, api, openerOf(m)
}

// ~ asks the daemon for the desk, which starts it, then shows it in the
// board's place as Enter does an attn-hosted agent (attn attach, held by
// the board's terminal); one at a time; back, the board is unchanged.
func TestChiefKeyStartsTheDesk(t *testing.T) {
	desk := deskAgent(false)
	m, api, here := chiefModel(t, chiefOf(nil, false), 120, 32)
	api.startedChief = chiefOf(&desk, true)
	m, cmd := pressCmd(t, m, "~")
	if m.opening == nil || m.opening.what != "Starting the chief" {
		t.Fatalf("~: opening %v", m.opening)
	}
	start, _ := opens(t, cmd)
	if _, again := pressCmd(t, m, "~"); again != nil {
		t.Error("a second ~ went ahead while the first was under way")
	}
	next, cmd := m.Update(start())
	m = next.(Model)
	if len(api.chiefStarts) != 1 || api.chiefStarts[0].New || !slices.Equal(api.chiefStarts[0].Env, m.environ()) {
		t.Errorf("asked %+v", api.chiefStarts)
	}
	if m.opening == nil || !strings.HasPrefix(m.opening.what, "Going to “chief”") {
		t.Fatalf("then: opening %v, want Enter's on the desk", m.opening)
	}
	goTo, _ := opens(t, cmd)
	next, _ = m.Update(goTo())
	m = next.(Model)
	if !slices.Equal(here.opened, []string{"go " + desk.ID, "here " + desk.ID}) || len(here.handovers) != 1 {
		t.Fatalf("opened %q, handed over %d times", here.opened, len(here.handovers))
	}
	back := send(t, m, backMsg{agent: desk})
	if back.opening != nil || len(back.toasts) != 0 {
		t.Errorf("back: opening %v, toasts %q", back.opening, toastTexts(back))
	}
}

// ~ on a running desk goes to it; one Claude hasn't listed yet is shown by
// its run's id.
func TestChiefKeyGoesToTheDesk(t *testing.T) {
	desk := deskAgent(true)
	m, api, here := chiefModel(t, chiefOf(&desk, true), 120, 32)
	api.startedChief = chiefOf(nil, true)
	m, cmd := pressCmd(t, m, "~")
	if m.opening == nil || m.opening.what != "Going to the chief" {
		t.Fatalf("~: opening %v", m.opening)
	}
	m = runAll(t, m, cmd)
	if !slices.Equal(here.opened, []string{"go r-00000000c41e", "here r-00000000c41e"}) {
		t.Errorf("opened %q, want the desk by its run's id", here.opened)
	}
}

// ~ on a resuming desk that Claude hasn't listed yet (its agent shows ended
// until then) shows it by run id and never says it has ended.
func TestChiefKeyGoesToTheDeskResuming(t *testing.T) {
	desk := deskAgent(true)
	desk.Runtime, desk.RunID, desk.Terminal, desk.TTY = "", "", "", ""
	desk.Activity, desk.Because, desk.Detail = model.ActivityEnded, "", "ended"
	m, api, here := chiefModel(t, chiefOf(nil, false), 120, 32)
	api.startedChief = chiefOf(&desk, true)
	m, cmd := pressCmd(t, m, "~")
	m = runAll(t, m, cmd)
	if !slices.Equal(here.opened, []string{"go r-00000000c41e", "here r-00000000c41e"}) || len(toastTexts(m)) != 0 {
		t.Errorf("opened %q, toasts %q; want the desk by its run's id", here.opened, toastTexts(m))
	}
}

// When the daemon won't start the desk, a toast says why; a daemon that
// predates the chief says so.
func TestChiefKeyRefused(t *testing.T) {
	m, api, here := chiefModel(t, chiefOf(nil, false), 120, 32)
	api.chiefErr = &client.APIError{Status: http.StatusConflict, Problem: model.Problem{
		Type: model.ProblemCantStartChief, Detail: "config.yaml says chief: off, so attn starts no chief until you take it out",
	}}
	m, cmd := pressCmd(t, m, "~")
	m = runAll(t, m, cmd)
	want := "Couldn't open the chief: config.yaml says chief: off, so attn starts no chief until you take it out"
	if got := toastTexts(m); !slices.Equal(got, []string{want}) || len(here.opened) != 0 || m.opening != nil {
		t.Errorf("toasts %q, opened %q", got, here.opened)
	}
	api.chiefErr, api.noChief = nil, true
	m, cmd = pressCmd(t, m, "~")
	m = runAll(t, m, cmd)
	if got := toastTexts(m); !slices.Contains(got, "This daemon is an attn from before the chief: attn daemon restart runs this one") {
		t.Errorf("toasts %q", got)
	}
}

// ~ goes to the desk, and by default so does `, however the terminal sends
// them: ~ as itself, via xterm's modifyOtherKeys, or under the kitty
// keyboard protocol as shift+`, which Bubble Tea reports as ~ when the
// terminal names the shifted key and ` when it doesn't. Hints name ~. Your
// own chief key, from config.yaml or the keys (?), replaces both.
func TestChiefKeyIsTildeAndBacktick(t *testing.T) {
	desk := deskAgent(true)
	for _, tt := range []struct{ name, sent, pressed string }{
		{"~", "~", "~"},
		{"`", "`", "`"},
		{"xterm's modifyOtherKeys", "\x1b[27;2;126~", "~"},
		{"kitty's shift+` naming ~", "\x1b[96:126;2u", "~"},
		{"kitty's shift+` alone", "\x1b[96;2u", "`"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, _, _ := chiefModel(t, chiefOf(&desk, true), 120, 32)
			msgs := decode(t, tt.sent)
			if len(msgs) != 1 {
				t.Fatalf("%q decoded as %d messages", tt.sent, len(msgs))
			}
			if k, ok := msgs[0].(tea.KeyPressMsg); !ok || k.String() != tt.pressed {
				t.Fatalf("%q decoded as %v, want %q", tt.sent, msgs[0], tt.pressed)
			}
			next, cmd := m.Update(msgs[0])
			if m = next.(Model); cmd == nil || m.opening == nil || m.opening.what != "Going to the chief" {
				t.Errorf("%q: opening %v", tt.sent, m.opening)
			}
		})
	}
	m, _, _ := chiefModel(t, chiefOf(&desk, true), 120, 32)
	if bar := locationWords(m); !strings.Contains(bar, "~ chief a archived →") || strings.Contains(bar, "`") {
		t.Errorf("the location bar %q, want ~ chief alone", bar)
	}
	if overlay := ansi.Strip(press(t, m, "?").View().Content); !strings.Contains(overlay, "~ `") {
		t.Errorf("the keys (?) don't name ~ and `:\n%s", overlay)
	}

	// Yours from config.yaml.
	rebound := withKeys(t, m, yourKeys(map[string][]string{keys.Chief: {"c"}}))
	notChief(t, rebound, "c chief a archived →")

	// Yours from the keys (?): only that key is saved.
	m, api, _ := chiefModel(t, chiefOf(&desk, true), 120, 32)
	m, cmd := pressCmd(t, press(t, selectRow(t, press(t, m, "?"), keys.Chief), "r"), "c")
	m = run(t, m, cmd)
	if len(api.changes) != 1 || !slices.Equal(api.changes[0].Set[keys.Chief], []string{"c"}) {
		t.Fatalf("changes %+v, want the chief's c alone", api.changes)
	}
	notChief(t, press(t, m, "esc"), "c chief a archived →")
}

// notChief checks that m, with the chief rebound to c, opens the desk only
// on c, the location bar reading bar.
func notChief(t *testing.T, m Model, bar string) {
	t.Helper()
	for _, k := range []string{"~", "`"} {
		if next, cmd := pressCmd(t, m, k); cmd != nil || next.opening != nil {
			t.Errorf("%s, rebound: opening %v", k, next.opening)
		}
	}
	if got := locationWords(m); !strings.Contains(got, bar) || strings.Contains(got, "~") {
		t.Errorf("the location bar %q, want %q", got, bar)
	}
	if next, _ := pressCmd(t, m, "c"); next.opening == nil || next.opening.what != "Going to the chief" {
		t.Errorf("c, rebound: opening %v", next.opening)
	}
}

// While the desk waits on you and you haven't looked since, the app bar's
// top line says why at its right (with no counts after it on the board),
// and the tab title says so after the agent count. Read, working or not
// running, the top line is the logo alone and the title counts agents only.
// The chief hint is plain either way; the second line is the logo's foot and
// usage; and the top line is silent while the board's data is untrusted.
func TestChiefWaitsOnYou(t *testing.T) {
	unread, read := deskAgent(false), deskAgent(true)
	working := deskAgent(false)
	working.State, working.Activity, working.Because = model.StateRunning, model.ActivityRunning, ""
	for _, tt := range []struct {
		name  string
		chief model.Chief
		says  bool
	}{
		{"waiting, unread", chiefOf(&unread, true), true},
		{"waiting, read", chiefOf(&read, true), false},
		{"working", chiefOf(&working, true), false},
		{"waiting, attn having lost sight of it just now", lostSightOf(unread, false), true},
		{"ended", chiefOf(&unread, false), false},
		{"never started", chiefOf(nil, false), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, _, _ := chiefModel(t, tt.chief, 120, 32)
			if bar := locationWords(m); !strings.Contains(bar, "~ chief a archived →") {
				t.Errorf("the location bar %q lacks ~ chief a archived →", bar)
			}
			top := logoRows[0]
			if tt.says {
				top += " chief replied"
			}
			if got := topWords(m); got != top {
				t.Errorf("the top line %q, want %q", got, top)
			}
			if foot := footWords(m); strings.Contains(foot, "chief") || !strings.HasPrefix(foot, logoRows[1]+" claude ") {
				t.Errorf("the second line %q, want the logo's foot and the usage alone", foot)
			}
			want := statusApp + " · " + strconv.Itoa(m.board.Counts.NeedsYou) + " need you"
			if tt.says {
				want += " · chief"
			}
			if m.title() != want {
				t.Errorf("title %q, want %q", m.title(), want)
			}
		})
	}
	m, _, _ := chiefModel(t, chiefOf(&unread, true), 120, 32)
	m = send(t, m, disconnectedMsg{err: "EOF", at: testNow})
	if n := news(m); n != "" {
		t.Errorf("disconnected, the top line says %q", n)
	}
}

// The top line, and the tab title when no agent needs you, say what the
// desk waits on you for: one case per reason.
func TestChiefHintSaysWhy(t *testing.T) {
	for _, tt := range []struct {
		because model.Because
		says    string
	}{
		{model.BecauseTurnDone, "chief replied"},
		{model.BecauseQuestion, "chief has a question"},
		{model.BecauseApproval, "chief needs your OK"},
		{model.BecauseDialog, "chief needs your OK"},
		{model.BecauseError, "chief stopped"},
		{model.BecauseExited, "chief stopped"},
		{"", "chief is waiting"},
		{"a reason from a newer attn", "chief is waiting"},
	} {
		t.Run(cmp.Or(string(tt.because), "none"), func(t *testing.T) {
			desk := deskAgent(false)
			desk.Because = tt.because
			m, _, _ := chiefModel(t, chiefOf(&desk, true), 120, 32)
			if n := news(m); n != tt.says {
				t.Errorf("the top line %q, want %s at its right", topWords(m), tt.says)
			}
			m.board.Counts.NeedsYou = 0
			if want := statusApp + " · " + tt.says; m.title() != want {
				t.Errorf("title %q, want %q", m.title(), want)
			}
			m.board.Counts.NeedsYou = 1
			if want := statusApp + " · 1 needs you · chief"; m.title() != want {
				t.Errorf("title %q, want %q", m.title(), want)
			}
		})
	}
}

// chief: off hides the hint and the key starts nothing, but a running desk
// still says at the top right that it waits. When attn can't start it for
// another reason the hint stays and ~ says why.
func TestChiefHintOff(t *testing.T) {
	ended, waiting := deskAgent(true), deskAgent(false)
	ended.State, ended.Activity, ended.Because = model.StateEnded, model.ActivityEnded, ""
	off := chiefOf(&ended, false)
	off.Off, off.CantStart = true, "config.yaml says chief: off, so attn starts no chief until you take it out"
	offRunning := chiefOf(&waiting, true)
	offRunning.Off = true
	old := chiefOf(&ended, false)
	old.CantStart = "Claude 2.1.200 is too old for the chief"
	for _, tt := range []struct {
		name  string
		chief model.Chief
		want  string
		says  bool
	}{
		{"off", off, "a archived →", false},
		{"off, a desk running on", offRunning, "a archived →", true},
		{"a Claude too old", old, "~ chief a archived →", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, _, _ := chiefModel(t, tt.chief, 120, 32)
			bar := locationWords(m)
			if !strings.Contains(bar, tt.want) || (tt.chief.Off && strings.Contains(bar, "~")) {
				t.Errorf("the location bar %q, want %q", bar, tt.want)
			}
			if top := topWords(m); strings.Contains(top, "chief replied") != tt.says {
				t.Errorf("the top line %q, chief replied: want %v", top, tt.says)
			}
		})
	}
}

// The top line says the desk waits wherever you are, before the counts on
// screens that have them. The hint shows only where its key opens the desk:
// not in Archived or an agent view, where it opens nothing, nor in the
// chief view, whose status bar already names the key.
func TestChiefHintInEveryView(t *testing.T) {
	ended := deskAgent(true)
	ended.State, ended.Activity, ended.Because = model.StateEnded, model.ActivityEnded, ""
	for _, tt := range []struct {
		name string
		open func(t *testing.T, m Model) Model
	}{
		{"Archived", func(t *testing.T, m Model) Model { m, cmd := pressCmd(t, m, "a"); return settle(t, m, cmd) }},
		{"an agent's view", func(t *testing.T, m Model) Model { return press(t, m, "d") }},
		{"the chief's view", func(_ *testing.T, m Model) Model { m, _ = m.openChief(); return m }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			lit := tt.open(t, chiefWaitingModel(t, 120, 32))
			if top := topWords(lit); top != logoRows[0]+" chief replied ◆ 5 ● 3 ◌ 2 ‖ 2" {
				t.Errorf("waiting, the top line %q, want the logo, chief replied and the counts", top)
			}
			if bar := locationWords(lit); strings.Contains(bar, "~") || strings.Contains(bar, "replied") {
				t.Errorf("waiting, the location bar %q names the chief", bar)
			}
			plain, _, _ := chiefModel(t, chiefOf(&ended, false), 120, 32)
			if bar := locationWords(tt.open(t, plain)); strings.Contains(bar, "~ chief") {
				t.Errorf("the location bar %q shows ~ chief", bar)
			}
		})
	}
}

// When narrow, the location bar's hints drop as they don't fit beside the
// board's description (and its crumbs below 24 rows): the chief's first,
// then the others from the last, ? keys after them. From 24 rows the rule
// says board. At the top right, "chief" alone says the desk waits when its
// words don't fit beside the logo and counts; the second line is the logo's
// foot and the whole usage either way.
func TestChiefHintNarrow(t *testing.T) {
	ended := deskAgent(true)
	ended.State, ended.Activity, ended.Because = model.StateEnded, model.ActivityEnded, ""
	for _, tt := range []struct {
		name    string
		w, h    int
		want    string
		without []string
	}{
		{"80 wide", 80, 24, "~ chief a archived → ? keys", nil},
		{"60 wide", 60, 24, "~ chief a archived → ? keys", nil},
		{"40 wide", 40, 24, "a archived → ? keys", []string{"chief", "search"}},
		{"40 wide, 23 rows", 40, 23, "? keys", []string{"chief", "archived", "search"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, _, _ := chiefModel(t, chiefOf(&ended, false), tt.w, tt.h)
			bar := locationWords(m)
			if !strings.HasSuffix(bar, tt.want) {
				t.Errorf("the location bar %q, want it to end %q", bar, tt.want)
			}
			for _, w := range tt.without {
				if strings.Contains(bar, w) {
					t.Errorf("the location bar %q shows %q", bar, w)
				}
			}
			switch {
			case lipgloss.Width(m.locationBar()) != tt.w:
				t.Errorf("the location bar %q, %d cells, want %d", bar, lipgloss.Width(m.locationBar()), tt.w)
			case tt.h < roomyHeight && !strings.HasPrefix(bar, "board"):
				t.Errorf("the location bar %q, want the crumbs first", bar)
			case tt.h >= roomyHeight && (strings.HasPrefix(bar, "board") || ruleWords(m) != narrowRule(tt.w)):
				t.Errorf("the location bar %q, the rule %q, want the views in the rule alone", bar, ruleWords(m))
			}
		})
	}
	const usage = "claude 5h ▰▰▰▱▱ 61% resets in 2 hrs 7d ▰▰▱▱▱ 34%"
	for _, tt := range []struct {
		w         int
		counts    bool
		top, foot string
	}{
		{200, true, "chief replied ◆ 5 ● 3 ◌ 2 ‖ 2", usage},
		{80, true, "chief replied ◆ 5 ● 3 ◌ 2 ‖ 2", usage},
		{40, true, "chief ◆ 5 ● 3 ◌ 2 ‖ 2", "claude 5h 61% 7d 34%"},
		{200, false, "chief replied", usage},
		{80, false, "chief replied", usage},
		{40, false, "chief replied", "claude 5h 61% 7d 34%"},
	} {
		t.Run(fmt.Sprintf("waiting, %d wide, counts %v", tt.w, tt.counts), func(t *testing.T) {
			m := chiefWaitingModel(t, tt.w, 24)
			if tt.counts {
				m = inArchived(m)
			}
			if top := topWords(m); top != logoRows[0]+" "+tt.top {
				t.Errorf("the top line %q, want %q", top, logoRows[0]+" "+tt.top)
			}
			if foot := footWords(m); foot != logoRows[1]+" "+tt.foot {
				t.Errorf("the second line %q, want %q", foot, logoRows[1]+" "+tt.foot)
			}
			for i, row := range m.appBar() {
				if w := lipgloss.Width(row); w != tt.w {
					t.Errorf("line %d is %d cells, want %d", i+1, w, tt.w)
				}
			}
		})
	}
}

// The palette offers the desk by its key, and the chief view, which shows
// where the desk is and how to start it; Esc returns to the board and its
// key opens the desk.
func TestChiefView(t *testing.T) {
	desk := deskAgent(false)
	m, api, here := chiefModel(t, chiefOf(&desk, true), 120, 32)
	m = typePalette(t, press(t, m, ":"), "chief")
	if got := paletteList(m); len(got) < 3 || got[0] != "action Chief of staff ~" || got[1] != "action New chief desk" || got[2] != "view Chief 4" {
		t.Fatalf("the palette for chief: %q", got)
	}
	m = press(t, m, "down", "down", "enter")
	if !m.chiefOpen || m.keyView() != model.KeyViewChief {
		t.Fatalf("Chief didn't open the chief's view")
	}
	if _, ok := m.current(); ok {
		t.Error("the chief's view acts on an agent")
	}
	bar := ansi.Strip(m.statusBar())
	if !strings.Contains(bar, "~  open the desk") || !strings.Contains(bar, "esc  board ←") {
		t.Errorf("the status bar: %q", bar)
	}
	api.startedChief = chiefOf(&desk, true)
	m, cmd := pressCmd(t, m, "~")
	m = runAll(t, m, cmd)
	if len(here.handovers) != 1 {
		t.Errorf("~ in the chief's view handed over %d times", len(here.handovers))
	}
	m = press(t, m, "esc")
	if m.chiefOpen {
		t.Error("Esc left the chief's view open")
	}
}

// The palette's New chief desk asks for a new desk, then goes to it. While
// one is working, the daemon says the new one starts when that turn ends; a
// toast says so and nothing opens. n in the chief view does the same.
func TestNewChiefDesk(t *testing.T) {
	ended := deskAgent(true)
	ended.State, ended.Activity, ended.Because = model.StateEnded, model.ActivityEnded, ""
	m, api, here := chiefModel(t, chiefOf(&ended, false), 120, 32)
	fresh := deskAgent(false)
	api.startedChief = chiefOf(&fresh, true)
	m = typePalette(t, press(t, m, ":"), "new chief desk")
	if got := paletteList(m); len(got) == 0 || got[0] != "action New chief desk" {
		t.Fatalf("the palette for new chief desk: %q", got)
	}
	m, cmd := pressCmd(t, m, "enter")
	if m.opening == nil || m.opening.what != "Starting a new chief desk" {
		t.Fatalf("enter: opening %v", m.opening)
	}
	m = runAll(t, m, cmd)
	if len(api.chiefStarts) != 1 || !api.chiefStarts[0].New {
		t.Errorf("asked %+v, want a new desk", api.chiefStarts)
	}
	if !slices.Contains(here.opened, "here "+fresh.ID) {
		t.Errorf("opened %q, want the new desk", here.opened)
	}

	running, api, here := chiefModel(t, chiefOf(&fresh, true), 120, 32)
	waits := chiefOf(&fresh, true)
	waits.Lifecycle = &model.ChiefLifecycle{NewDesk: &model.ChiefNewDesk{AskedAt: testNow, Waits: "its turn to end"}}
	api.startedChief = waits
	running = typePalette(t, press(t, running, ":"), "new chief desk")
	if got := paletteList(running); len(got) == 0 || got[0] != "action New chief desk" {
		t.Errorf("the palette, the desk running: %q", got)
	}
	running, cmd = pressCmd(t, running, "enter")
	running = runAll(t, running, cmd)
	if len(api.chiefStarts) != 1 || !api.chiefStarts[0].New || len(here.handovers) != 0 || len(here.opened) != 0 {
		t.Errorf("asked %+v, handed over %d, opened %q; want a new desk asked, nothing opened", api.chiefStarts, len(here.handovers), here.opened)
	}
	if got := toastTexts(running); !slices.Contains(got, newDeskWaits) {
		t.Errorf("toasts %q, want %q", got, newDeskWaits)
	}

	// n in the chief's view asks the same.
	running, _ = running.openChief()
	running, cmd = pressCmd(t, running, "n")
	running = runAll(t, running, cmd)
	if len(api.chiefStarts) != 2 || !api.chiefStarts[1].New {
		t.Errorf("n in the chief's view asked %+v, want a new desk", api.chiefStarts)
	}
	if bar := ansi.Strip(running.statusBar()); !strings.Contains(bar, "n  new desk") {
		t.Errorf("the chief's view's status bar: %q", bar)
	}
}

// The chief view's golden frames: a desk waiting on you; an ended one with
// chief: off, saying why attn can't start it; one whose last resume failed,
// saying why; one never started.
func TestChiefViewGolden(t *testing.T) {
	waiting, ended := deskAgent(false), deskAgent(true)
	ended.State, ended.Activity, ended.Because = model.StateEnded, model.ActivityEnded, ""
	ended.Display = model.DisplayFor(model.StateEnded, "")
	off := chiefOf(&ended, false)
	off.Off, off.CantStart = true, "config.yaml says chief: off, so attn starts no chief until you take it out"
	unresumed := deskAgent(false)
	unresumed.Activity, unresumed.Because = model.ActivityEnded, model.BecauseExited
	unresumed.Display = model.DisplayFor(model.StateNeedsYou, model.BecauseExited)
	unresumed.Detail = "couldn't resume: its conversation's transcript is gone"
	for _, tt := range []struct {
		name  string
		chief model.Chief
		w, h  int
	}{
		{"chief_view_120x32", chiefOf(&waiting, true), 120, 32},
		{"chief_view_80x24", chiefOf(&waiting, true), 80, 24},
		{"chief_view_off_120x32", off, 120, 32},
		{"chief_view_unresumed_120x32", chiefOf(&unresumed, false), 120, 32},
		{"chief_view_never_120x32", chiefOf(nil, false), 120, 32},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, _, _ := chiefModel(t, tt.chief, tt.w, tt.h)
			m, _ = m.openChief()
			golden(t, tt.name, send(t, m, tea.WindowSizeMsg{Width: tt.w, Height: tt.h}))
		})
	}
}

// The chief view's lifecycle frames at each size: a reload waiting (onto a
// new build and newer Claude) for its turn to end, plus the last reload;
// then a desk with no recorded start, a failed last reload and a waiting
// new desk.
func TestChiefLifecycleGolden(t *testing.T) {
	desk := deskAgent(false)
	desk.Context = &model.Context{UsedTokens: 84_000, WindowTokens: 200_000, UsedPercent: 42}
	waiting := chiefOf(&desk, true)
	waiting.Lifecycle = &model.ChiefLifecycle{
		StartedAt: testNow.Add(-3 * time.Hour), Build: "v0.8.0", Claude: "2.1.304", Installed: "2.1.306", Context: desk.Context,
		Reload: model.ChiefReload{
			Waiting: &model.ReloadWaiting{Operation: "o-000000000001", State: model.OperationWaiting, Causes: []model.ReloadCause{model.ReloadBuild, model.ReloadClaude},
				Waits: "its turn to end", Build: "v0.9.0", Claude: "2.1.306"},
			Last: &model.ReloadLast{At: testNow.Add(-26 * time.Hour), Causes: []model.ReloadCause{model.ReloadPrompt}, State: model.OperationStarted},
		},
	}
	unknown := chiefOf(&desk, true)
	unknown.Lifecycle = &model.ChiefLifecycle{
		Claude: "2.1.304", Installed: "2.1.304",
		Reload: model.ChiefReload{Last: &model.ReloadLast{At: testNow.Add(-10 * time.Minute), Causes: []model.ReloadCause{model.ReloadBuild},
			State: model.OperationFailed, Why: "the chief needs Claude Code 2.1.304 or later"}},
		NewDesk: &model.ChiefNewDesk{AskedAt: testNow.Add(-time.Minute), Waits: "you to answer it"},
	}
	for _, tt := range []struct {
		name  string
		chief model.Chief
		w, h  int
	}{
		{"chief_lifecycle_80x24", waiting, 80, 24},
		{"chief_lifecycle_120x32", waiting, 120, 32},
		{"chief_lifecycle_160x40", waiting, 160, 40},
		{"chief_lifecycle_200x50", waiting, 200, 50},
		{"chief_lifecycle_unknown_120x32", unknown, 120, 32},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, _, _ := chiefModel(t, tt.chief, tt.w, tt.h)
			m.status.Daemon.Version = "v0.9.0"
			m, _ = m.openChief()
			golden(t, tt.name, send(t, m, tea.WindowSizeMsg{Width: tt.w, Height: tt.h}))
		})
	}
}

// The board's frames with the desk waiting: the reason at the top right,
// the chief hint plain and first among the location bar's keys; at 60
// cells, it drops first.
func TestChiefNeedsYouGolden(t *testing.T) {
	for _, size := range [][2]int{{60, 24}, {80, 24}, {120, 32}} {
		name := fmt.Sprintf("chief_needs_you_%dx%d", size[0], size[1])
		t.Run(name, func(t *testing.T) { golden(t, name, chiefWaitingModel(t, size[0], size[1])) })
	}
}

// inArchived is m with the Archived view open, whose top line has per-state
// counts after the chief's words, as every screen but the board does.
func inArchived(m Model) Model {
	m.archived.open = true
	return m
}

// topWords is m's top line as words, one space apart.
func topWords(m Model) string {
	return strings.Join(strings.Fields(ansi.Strip(m.appBar()[0])), " ")
}

// footWords is the app bar's second line (logo foot and usage) as words.
func footWords(m Model) string {
	return strings.Join(strings.Fields(ansi.Strip(m.appBar()[1])), " ")
}

// news is topWords(m) minus the logo's top and any counts: the chief's
// pause and word.
func news(m Model) string {
	words := strings.TrimPrefix(topWords(m), logoRows[0])
	if m.open.id != "" || m.chiefOpen || m.hostView.open || m.archived.open {
		words = strings.TrimSuffix(words, strings.Join(strings.Fields(ansi.Strip(m.counts())), " "))
	}
	return strings.TrimSpace(words)
}

// locationWords is m's location bar as words, one space apart.
func locationWords(m Model) string {
	return strings.Join(strings.Fields(ansi.Strip(m.locationBar())), " ")
}

// ruleWords is the rule under m's app bar on a roomy screen (pathRule) as
// words, dashes dropped: where you are.
func ruleWords(m Model) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(ansi.Strip(m.pathRule()), "─", " ")), " ")
}

// boardRule is the rule's words on the board in full: every top-level view's
// name after its key, the board's lit.
const boardRule = "1 board 2 agents 3 hosts 4 chief 5 memory 6 search"

// narrowRule is the rule's words on the board in full, w wide: the views
// after their keys; under 63 cells, where they don't fit, their names
// alone; under 51, the board's alone.
func narrowRule(w int) string {
	switch {
	case w < 51:
		return "board"
	case w < 63:
		return "board agents hosts chief memory search"
	}
	return boardRule
}

// chiefWaitingModel is the board at w×h with the desk waiting on you.
func chiefWaitingModel(t *testing.T, w, h int) Model {
	t.Helper()
	desk := deskAgent(false)
	m, _, _ := chiefModel(t, chiefOf(&desk, true), w, h)
	return m
}

// chiefViewModel is the chief view at w×h with the desk waiting on you.
func chiefViewModel(t *testing.T, w, h int) Model {
	t.Helper()
	m, _ := chiefWaitingModel(t, w, h).openChief()
	return m
}

// The top-right words are bold in the needs-you color in every scheme (the
// paint maps keep them flat on the page, like the rest of the app bar).
func TestChiefWaitsInTheNeedsColor(t *testing.T) {
	for _, s := range []struct {
		name string
		pal  palette
	}{
		{"dark", darkPalette()},
		{"light", lightPalette()},
		{"auto over a dark terminal", autoPalette(hex("#0d1117"))},
		{"auto over a light terminal", autoPalette(hex("#ffffff"))},
	} {
		t.Run(s.name, func(t *testing.T) {
			m := chiefWaitingModel(t, 120, 32)
			m.pal = s.pal
			screen := emulate(m.View().Content, 120, 32)
			top := ansi.Strip(m.appBar()[0])
			before, after, ok := strings.Cut(top, "chief replied")
			if !ok || strings.TrimRight(before, " ") != " "+logoRows[0] || after != " " {
				t.Fatalf("the top line %q lacks chief replied at its right", top)
			}
			cell := screen.CellAt(len([]rune(before)), 0)
			if cell == nil || cell.Content != "c" || !sameColor(cell.Style.Fg, s.pal.needs) || cell.Style.Attrs&uv.AttrBold == 0 {
				t.Errorf("the words' cell %+v, want c, bold in the needs-you color", cell)
			}
		})
	}
}

// someErrands are the errands as GET /v1/chief/errands serves them: one
// done, one that left one of your fields, one failed, one tripwire-started
// and running; a stuck agent; paused at 83% of 5h.
func someErrands() model.Errands {
	at := func(ago time.Duration) time.Time { return testNow.Add(-ago) }
	return model.Errands{
		Today:  model.ErrandsDay{Count: 12, Cap: 150, TokensIn: 104_000, TokensOut: 9_100, TokensCached: 610_000, CostUSD: 0.42},
		Paused: "5h at 83%",
		Stuck:  []model.Stuck{{Agent: "a-000000000002", Title: "token refresh, safely", Why: "TestRefresh failed 4 times the same way", At: at(3 * time.Minute)}},
		Errands: []model.Errand{
			{ID: "e-000000000004", Agent: "a-000000000002", Title: "token refresh, safely", Why: model.ErrandTripwire, Tripwire: model.TripRepeatedFailure,
				State: model.ErrandRunning, TokensIn: 0, StartedAt: at(20 * time.Second)},
			{ID: "e-000000000003", Agent: "a-000000000001", Title: "parser: trailing commas", Why: model.ErrandAfterTurn, State: model.ErrandDone,
				TokensIn: 9_100, TokensOut: 640, Wrote: []string{"stands", "next_step", "health"}, Verdict: model.VerdictFine,
				StartedAt: at(6 * time.Minute), EndedAt: at(6*time.Minute - 14*time.Second)},
			{ID: "e-000000000002", Agent: "a-000000000003", Title: "migrate the docs site", Why: model.ErrandOpened, State: model.ErrandDone,
				TokensIn: 8_400, TokensOut: 510, Wrote: []string{"health"}, Yours: []string{"stands"}, Verdict: model.VerdictWatch,
				StartedAt: at(25 * time.Minute), EndedAt: at(25*time.Minute - 11*time.Second)},
			{ID: "e-000000000001", Agent: "a-000000000001", Title: "parser: trailing commas", Why: model.ErrandAfterTurn, State: model.ErrandFailed,
				TokensIn: 30_000, TokensOut: 900, Turns: 3, Detail: "its turns ran out before it answered",
				StartedAt: at(48 * time.Minute), EndedAt: at(47 * time.Minute)},
		},
	}
}

// pausedChief is c with its errands paused at 83% of 5h.
func pausedChief(c model.Chief) model.Chief {
	c.Paused = "5h at 83%"
	return c
}

// pausedModel is chiefModel with errands paused at 83% of 5h, matching the
// account usage on the second line.
func pausedModel(t *testing.T, c model.Chief, w, h int) (Model, *fakeAPI) {
	t.Helper()
	m, api, _ := chiefModel(t, pausedChief(c), w, h)
	api.f.Usage.Accounts[0].Limits[0].Windows[0].UsedPercent = new(83.0)
	return send(t, m, dataMsg{board: api.f.Board, status: api.f.Status, usage: &api.f.Usage, chief: &api.chief, at: testNow}), api
}

// The app bar never says the errands are paused, on any screen or at any
// width: the chief's view says it, under its errands (TestChiefErrands). The
// chief's word still shortens when narrow, and the second line is the
// logo's foot and usage alone.
func TestChiefPauseNotAtTheTop(t *testing.T) {
	waiting, read := deskAgent(false), deskAgent(true)
	for _, tt := range []struct {
		name   string
		chief  model.Chief
		w      int
		counts bool
		want   string
	}{
		{"alone", chiefOf(&read, true), 200, true, ""},
		{"alone, 60 wide", chiefOf(&read, true), 60, true, ""},
		{"with the chief's word", chiefOf(&waiting, true), 200, true, "chief replied"},
		{"with the chief's word, 60 wide", chiefOf(&waiting, true), 60, true, "chief replied"},
		{"narrower: the word shortens", chiefOf(&waiting, true), 40, true, "chief"},
		{"the board, 80 wide", chiefOf(&waiting, true), 80, false, "chief replied"},
		{"the board, 40 wide", chiefOf(&waiting, true), 40, false, "chief replied"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, _ := pausedModel(t, tt.chief, tt.w, 24)
			if tt.counts {
				m = inArchived(m)
			}
			if n := news(m); n != tt.want {
				t.Errorf("the top line %q, want %q at its right", topWords(m), tt.want)
			}
			if top := topWords(m); strings.Contains(top, "paused") {
				t.Errorf("the top line %q says the errands are paused", top)
			}
			if tt.counts && !strings.HasSuffix(topWords(m), "◆ 5 ● 3 ◌ 2 ‖ 2") {
				t.Errorf("the top line %q, want it to end in the counts", topWords(m))
			}
			if foot := footWords(m); !strings.HasPrefix(foot, logoRows[1]+" claude 5h ") || strings.Contains(foot, "chief") || strings.Contains(foot, "paused") {
				t.Errorf("the second line %q, want the logo's foot and the usage alone", foot)
			}
			for i, row := range m.appBar() {
				if w := lipgloss.Width(row); w != tt.w {
					t.Errorf("line %d is %d cells, want %d", i+1, w, tt.w)
				}
			}
		})
	}
	m, _, _ := chiefModel(t, pausedChief(chiefOf(&read, true)), 120, 32)
	if top := topWords(m); strings.Contains(top, "paused") {
		t.Errorf("in the chief's view, the top line says %q", top)
	}
}

// The board's frames with errands paused: nothing about it at the top, at
// 120 cells or 60.
func TestChiefPausedGolden(t *testing.T) {
	desk := deskAgent(false)
	for _, size := range [][2]int{{60, 24}, {120, 32}} {
		name := fmt.Sprintf("chief_paused_%dx%d", size[0], size[1])
		t.Run(name, func(t *testing.T) {
			m, _ := pausedModel(t, chiefOf(&desk, true), size[0], size[1])
			golden(t, name, m)
		})
	}
}

// errandsModel is the chief view at w×h with errands e fetched.
func errandsModel(t *testing.T, e model.Errands, w, h int) (Model, *fakeAPI) {
	t.Helper()
	desk := deskAgent(true)
	m, api := pausedModel(t, chiefOf(&desk, true), w, h)
	api.errands = e
	m, _ = m.openChief()
	return send(t, m, dataMsg{board: api.f.Board, status: api.f.Status, usage: &api.f.Usage, chief: &api.chief, errands: &errandsMsg{errands: e}, at: testNow}), api
}

// The chief view lists errands newest first, with the day's count and
// spend, the pause and stuck agents; ↓ and ↑ move, Enter opens the selected
// errand's agent, and Esc there returns to the chief view.
func TestChiefErrands(t *testing.T) {
	m, _ := errandsModel(t, someErrands(), 120, 32)
	body := ansi.Strip(m.chiefBody(116, 26))
	for _, want := range []string{
		"ERRANDS  12 of 150 today · 104.0k in · 9.1k out · 610.0k cached · $0.42",
		"paused: 5h at 83%",
		"stuck token refresh, safely  TestRefresh failed 4 times the same way · 3m ago",
		"tripwire: same failure", "running",
		"wrote where it stands, next step, how it",
		"wrote how it's going; left 1 of yours",
		"failed: its turns ran out before it answered",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the chief's view lacks %q:\n%s", want, body)
		}
	}
	if bar := ansi.Strip(m.statusBar()); !strings.Contains(bar, "⏎  its agent") {
		t.Errorf("the status bar %q lacks ⏎ its agent", bar)
	}
	m = press(t, m, "j", "j", "k")
	if e, ok := m.errandSelected(); !ok || e.ID != "e-000000000003" {
		t.Fatalf("selected %+v, want the second errand", e)
	}
	m = press(t, m, "G")
	if e, _ := m.errandSelected(); e.ID != "e-000000000001" {
		t.Errorf("G selected %s, want the last", e.ID)
	}
	m = press(t, m, "g", "j", "enter")
	if m.open.id != "a-000000000001" || m.open.tab != tabOverview {
		t.Fatalf("Enter opened %q on %v, want the errand's agent's view", m.open.id, m.open.tab)
	}
	m = press(t, m, "esc")
	if m.open.id != "" || !m.chiefOpen {
		t.Errorf("Esc from its agent: open %q, chief's view %v", m.open.id, m.chiefOpen)
	}
	empty, _ := errandsModel(t, model.Errands{Today: model.ErrandsDay{Cap: 150}}, 120, 32)
	if body := ansi.Strip(empty.chiefBody(116, 26)); !strings.Contains(body, "none yet: an agent's card is kept after its turn ends") {
		t.Errorf("no errands:\n%s", body)
	}
	if empty = press(t, empty, "enter"); empty.open.id != "" {
		t.Errorf("Enter with no errand opened %q", empty.open.id)
	}
}

// A refusal's reason can be read to its end, on as many lines as it takes, in the
// pause it brings and after it.
func TestChiefErrandsRefused(t *testing.T) {
	const why = "codex is set to another provider than OpenAI (model_provider in its config.toml), and attn runs errands on a ChatGPT plan alone"
	for _, tt := range []struct{ paused, want string }{
		{why + "; attn tries again at 15:04", "paused: " + why + "; attn tries again at 15:04; they run again once it lifts"},
		{"", "the last one was refused: " + why + "; the next one due tries again"},
	} {
		m, _ := errandsModel(t, model.Errands{Paused: tt.paused, Refused: why, Today: model.ErrandsDay{Cap: 150}}, 80, 24)
		head := m.errandsHead(60)
		if got := strings.Join(strings.Fields(ansi.Strip(strings.Join(head[1:], " "))), " "); got != tt.want {
			t.Errorf("the head says %q, want %q", got, tt.want)
		}
		for _, line := range head {
			if w := lipgloss.Width(line); w > 60 {
				t.Errorf("a line of %d cells: %q", w, ansi.Strip(line))
			}
		}
	}
}

// With the errands on Codex, and on at all, the view says who gets what they read.
func TestChiefErrandsGoTo(t *testing.T) {
	const words = "on Codex: what they read, Claude agents' text included, goes to OpenAI"
	for _, tt := range []struct {
		harness, off string
		says         bool
	}{{"codex", "", true}, {"codex", "chief: errands: turns them on", false}, {"claude", "", false}} {
		c := chiefOf(nil, false)
		c.Harness = tt.harness
		m, api, _ := chiefModel(t, c, 80, 24)
		e := model.Errands{Off: tt.off, Paused: "5h at 83%", Today: model.ErrandsDay{Cap: 150}}
		api.errands = e
		m, _ = m.openChief()
		m = send(t, m, dataMsg{board: api.f.Board, status: api.f.Status, usage: &api.f.Usage, chief: &api.chief, errands: &errandsMsg{errands: e}, at: testNow})
		if body := ansi.Strip(m.chiefBody(76, 20)); strings.Contains(body, words) != tt.says {
			t.Errorf("on %s, off %q: says who gets it is not %v:\n%s", tt.harness, tt.off, tt.says, body)
		}
	}
}

// Errands of a harness that names no cost aren't shown as costing nothing.
func TestErrandsWithNoCostNamed(t *testing.T) {
	m, _ := errandsModel(t, model.Errands{Today: model.ErrandsDay{Count: 3, Cap: 150, TokensIn: 12_000, TokensOut: 900}}, 120, 32)
	if head := ansi.Strip(m.errandsHead(116)[0]); !strings.HasSuffix(head, "3 of 150 today · 12.0k in · 900 out · 0 cached") {
		t.Errorf("the head: %q", head)
	}
}

// The chief view's golden frames with errands.
func TestChiefErrandsGolden(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {120, 32}} {
		name := fmt.Sprintf("chief_view_errands_%dx%d", size[0], size[1])
		t.Run(name, func(t *testing.T) {
			m, _ := errandsModel(t, someErrands(), size[0], size[1])
			golden(t, name, m)
		})
	}
}

// The build row names the build that started the desk and whether its
// tools are attn's: started by attn's build, relayed by its attn mcp
// whatever build started it, or neither.
func TestBuildWords(t *testing.T) {
	var m Model
	m.status.Daemon.Version = "v0.9.0"
	for _, c := range []struct {
		l    model.ChiefLifecycle
		want string
	}{
		{model.ChiefLifecycle{Build: "v0.9.0", BuildCurrent: true, ToolsCurrent: true}, "v0.9.0 · attn's"},
		{model.ChiefLifecycle{Build: "v0.8.0", ToolsCurrent: true}, "v0.8.0 · tools current"},
		{model.ChiefLifecycle{Build: "v0.8.0"}, "v0.8.0 · attn is v0.9.0 now"},
		{model.ChiefLifecycle{}, "unknown: attn reloads the desk once it can"},
	} {
		if got := m.buildWords(c.l); got != c.want {
			t.Errorf("%+v: %q, want %q", c.l, got, c.want)
		}
	}
}
