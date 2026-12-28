package tui

import (
	"errors"
	"fmt"
	"image/color"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// someHosts is this Mac and a host in each state (made-up names and
// values): box connected, with a gap in its log; lab offline; gpu refused
// after a failed upgrade; edge upgrading; fresh, whose Claude isn't signed
// in and whose tmux is too old; ci, without attn's hooks; vm, reached by its
// command, its agents in attn's own tmux.
func someHosts() (local model.Host, hosts []model.Host) {
	in, out := true, false
	build := func(machine, arch, version, commit string, skew int64) *model.HostNode {
		return &model.HostNode{ID: "n-" + machine, Machine: machine, OS: "linux", Arch: arch, Version: version, Commit: commit, SkewMS: skew}
	}
	const commit, older = "d2d4c1f9a8b7c6d5", "a1b2c3d4e5f6a7b8"
	claude := func(signedIn *bool, hooks bool) []model.HostHarness {
		return []model.HostHarness{{ID: model.HarnessClaude, Name: "Claude Code", Version: "2.1.328", SignedIn: signedIn, Method: "claude.ai", Hooks: hooks}}
	}
	systemd := &model.HostKept{By: model.KeptBySystemd, Unit: "attn-node.service"}
	tmux := &model.HostTmux{Version: "3.5a", Starts: true}
	local = model.Host{Name: model.HostLocal, Kind: model.HostKindLocal, State: model.HostConnected, Since: testNow.Add(-3 * time.Hour),
		Node: &model.HostNode{ID: "n-studio", Machine: "studio", OS: "darwin", Arch: "arm64", Version: "v0.9.0", Commit: commit}}
	hosts = []model.Host{
		{Name: "box", Kind: model.HostKindSSH, State: model.HostConnected, Since: testNow.Add(-2 * time.Hour), SSH: "dev@box.example", Home: "/home/dev",
			Node: build("box", "amd64", "v0.9.0", commit, 40), Kept: systemd, Tmux: tmux, Harnesses: claude(&in, true),
			Gap: &model.HostGap{From: testNow.Add(-90 * time.Minute), To: testNow.Add(-88 * time.Minute), Records: 12, Why: "its log passed its cap"}},
		{Name: "lab", Kind: model.HostKindSSH, State: model.HostOffline, Since: testNow.Add(-77*time.Minute - 53*time.Second),
			Why: "ssh: connect to host lab.example port 22: Operation timed out", SSH: "ops@lab.example", Home: "/home/ops",
			Node: build("lab", "arm64", "v0.9.0", commit, -1200), Kept: &model.HostKept{By: model.KeptDetached}, Tmux: tmux},
		{Name: "gpu", Kind: model.HostKindSSH, State: model.HostRefused, Since: testNow.Add(-58 * time.Minute),
			Why: "upgrading attn on gpu failed starting the new node: the node exited at once (exit status 1)", SSH: "ml@gpu.example", Home: "/home/ml",
			Node: build("gpu", "amd64", "v0.8.0", older, 0), Kept: systemd, Tmux: tmux,
			Upgrade: &model.HostUpgrade{To: "v0.9.0 (d2d4c1f)", Step: "starting the new node", Since: testNow.Add(-58 * time.Minute), Failed: "the node exited at once (exit status 1)"}},
		{Name: "edge", Kind: model.HostKindSSH, State: model.HostUpgrading, Since: testNow.Add(-2 * time.Minute), Why: "upgrading attn there", SSH: "pi@edge.example",
			Node: build("edge", "arm64", "v0.8.0", older, 0), Kept: systemd, Tmux: tmux,
			Upgrade: &model.HostUpgrade{To: "v0.9.0 (d2d4c1f)", Step: "pushing the build", Since: testNow.Add(-time.Minute)}},
		{Name: "fresh", Kind: model.HostKindSSH, State: model.HostConnected, Since: testNow.Add(-time.Hour), SSH: "me@fresh.example", Home: "/home/me",
			Node: build("fresh", "amd64", "v0.9.0", commit, 0), Kept: systemd, Harnesses: claude(&out, true),
			Tmux: &model.HostTmux{Version: "3.4", Why: "too old for attn to start agents (3.5 or later)"}},
		{Name: "ci", Kind: model.HostKindSSH, State: model.HostConnected, Since: testNow.Add(-time.Hour), SSH: "build@ci.example", Home: "/home/build",
			Node: build("ci", "amd64", "v0.9.0", commit, 0), Kept: systemd, Tmux: tmux, Harnesses: claude(&in, false)},
		{Name: "vm", Kind: model.HostKindExec, State: model.HostConnected, Since: testNow.Add(-time.Hour), Home: "/root",
			Node: build("vm", "amd64", "v0.9.0", commit, 0), Harnesses: claude(nil, true),
			Tmux: &model.HostTmux{Version: "3.8a", Starts: true, Own: "the system's 3.4 is too old"}},
	}
	return local, hosts
}

// hostsModel is viewsModel at w×h, in zen or full, with the daemon holding
// someHosts, Claude 2.1.304 on this Mac with attn's hooks in, and three of
// the board's agents elsewhere: two on box, one needing you, and one on
// lab.
func hostsModel(t *testing.T, w, h int, zen bool) (Model, *fakeAPI) {
	t.Helper()
	m, api := viewsModel(t, w, h)
	local, hosts := someHosts()
	api.mu.Lock()
	api.local, api.hosts = &local, hosts
	api.f.Status.Claude.Version, api.f.Status.Hooks.Installed = "2.1.304", true
	cols := api.f.Board.Columns
	cols[0].Rows[0].Host, cols[1].Rows[0].Host, cols[2].Rows[0].Host = "box", "box", "lab"
	if zen {
		api.view = model.ViewZen
	}
	api.mu.Unlock()
	m = run(t, m, m.fetchCmd())
	m.homeDir = pickerHome
	return m, api
}

// onHost is m with Hosts' selection moved down to host.
func onHost(t *testing.T, m Model, host string) Model {
	t.Helper()
	for range len(m.hostsShown()) {
		if m.hostSelected().Name == host {
			return m
		}
		m = press(t, m, "j")
	}
	t.Fatalf("no host %s in %+v", host, m.hostsShown())
	return m
}

// hostStates names a golden by the host it selects.
var hostStates = []struct{ host, state string }{
	{model.HostLocal, "this_mac"}, {"box", "connected"}, {"lab", "offline"}, {"gpu", "refused"},
	{"edge", "upgrading"}, {"fresh", "unsigned"}, {"ci", "hookless"},
}

// Hosts in both views with each host selected, then each host's details;
// this Mac alone, with how to add a host, and the hosts unreadable, this
// Mac's row and why under it; a host's agents (box's two, fresh's none,
// offline lab's one); and the table, details and a host's agents at 80×24.
func TestHostsGolden(t *testing.T) {
	for _, zen := range []bool{false, true} {
		look := "full"
		if zen {
			look = "zen"
		}
		for _, s := range hostStates {
			name := fmt.Sprintf("hosts_%s_%s_120x32", s.state, look)
			t.Run(name, func(t *testing.T) {
				m, _ := hostsModel(t, 120, 32, zen)
				golden(t, name, onHost(t, switchBy(t, m, "3"), s.host))
			})
		}
		for _, c := range []struct {
			name  string
			serve func(api *fakeAPI)
		}{
			{"no_hosts", func(api *fakeAPI) { api.hosts = nil }},
			{"unreadable", func(api *fakeAPI) { api.hostsErr = errors.New("GET /v1/hosts: 404 Not Found") }},
		} {
			name := fmt.Sprintf("hosts_%s_%s_120x32", c.name, look)
			t.Run(name, func(t *testing.T) {
				m, api := viewsModel(t, 120, 32)
				m.homeDir = pickerHome
				api.mu.Lock()
				local, _ := someHosts()
				api.local = &local
				api.f.Status.Claude.Version, api.f.Status.Hooks.Installed = "2.1.304", true
				c.serve(api)
				if zen {
					api.view = model.ViewZen
				}
				api.mu.Unlock()
				golden(t, name, switchBy(t, run(t, m, m.fetchCmd()), "3"))
			})
		}
	}
	for _, s := range hostStates {
		name := fmt.Sprintf("hosts_%s_details_120x32", s.state)
		t.Run(name, func(t *testing.T) {
			m, _ := hostsModel(t, 120, 32, false)
			golden(t, name, switchBy(t, onHost(t, switchBy(t, m, "3"), s.host), "d"))
		})
	}
	for _, c := range []struct{ host, name string }{{"box", "box"}, {"fresh", "empty"}, {"lab", "offline"}} {
		name := fmt.Sprintf("hosts_agents_%s_120x32", c.name)
		t.Run(name, func(t *testing.T) {
			m, _ := hostsModel(t, 120, 32, false)
			golden(t, name, switchBy(t, onHost(t, switchBy(t, m, "3"), c.host), "enter"))
		})
	}
	m, _ := hostsModel(t, 80, 24, false)
	m = onHost(t, switchBy(t, m, "3"), "lab")
	golden(t, "hosts_offline_full_80x24", m)
	golden(t, "hosts_offline_details_80x24", switchBy(t, m, "d"))
	golden(t, "hosts_agents_box_80x24", switchBy(t, onHost(t, switchBy(t, m, "g"), "box"), "enter"))
	zen, _ := hostsModel(t, 80, 24, true)
	golden(t, "hosts_offline_zen_80x24", onHost(t, switchBy(t, zen, "3"), "lab"))
}

// The table says each host's name, state, agents, system, location and
// what is wrong there, in a few words; its details say each whole, with
// what fixes it; the ssh destination of a host shows once in each.
func TestHostsWords(t *testing.T) {
	m, _ := hostsModel(t, 240, 40, false)
	m = switchBy(t, m, "3")
	screen := ansi.Strip(m.View().Content)
	for _, want := range []string{
		"╭─ hosts (8) ─", "NAME    STATE        AGENTS                   SYSTEM         LOCATION              STATUS",
		"local   connected    9 (◆ 4  ● 2  ◌ 1  ‖ 2)   darwin/arm64   this machine          ok",
		"box     connected    2 (◆ 1  ● 1)             linux/amd64    dev@box.example       a gap in its log",
		"lab     offline 1h   1 (◌ 1)                  linux/arm64    ops@lab.example       ssh: connect to host lab.example port 22: Operation timed out",
		"gpu     refused      0", "upgrade failed: the node exited at once (exit status 1)",
		"edge    upgrading", "pushing the build",
		"fresh   connected", "claude not signed in · tmux 3.4 too old for attn to start agents (3.5 or later)",
		"ci      connected", "build@ci.example      no hooks",
		"vm      connected    0                        linux/amd64    its command (exec:)   ok",
	} {
		if !strings.Contains(screen, want) {
			t.Errorf("Hosts lack %q:\n%s", want, screen)
		}
	}
	for _, h := range m.hostsShown() {
		if n := strings.Count(screen, h.SSH); h.SSH != "" && n != 1 {
			t.Errorf("the table shows %s's destination %d times", h.Name, n)
		}
	}
	for _, c := range []struct {
		host string
		want []string
	}{
		{model.HostLocal, []string{"╭─ local ─", "state     connected", "location  this machine", "machine   studio · darwin/arm64", "attn      v0.9.0 (d2d4c1f)",
			"claude    2.1.304 · hooks in", "home      /Users/test", "agents    9 (◆ 4  ● 2  ◌ 1  ‖ 2)"}},
		{"box", []string{
			"location  ssh dev@box.example · kept by systemd (attn-node.service)", "tmux      3.5a",
			"attn      v0.9.0 (d2d4c1f) · this machine's build · clock in step", "claude    2.1.328 · signed in (claude.ai) · hooks in",
			"home      /home/dev", "gap       a gap from 10:30:00 to 10:32:00, 12 records: its log passed its cap",
		}},
		{"lab", []string{
			"why       ssh: connect to host lab.example port 22: Operation timed out", "fix       attn doctor --host lab",
			"state     offline since 10:42:07", "location  ssh ops@lab.example · kept detached",
			"attn      v0.9.0 (d2d4c1f) · this machine's build · clock 1.2s behind", "claude    –", "agents    1 (◌ 1)",
		}},
		{"gpu", []string{"why       upgrading to v0.9.0 (d2d4c1f) failed starting the new node: the node exited at once (exit status 1)",
			"fix       attn doctor --host gpu", "state     refused since 11:02:00", "attn      v0.8.0 (a1b2c3d) · not this machine's v0.9.0 (d2d4c1f)"}},
		{"edge", []string{"attn      upgrading to v0.9.0 (d2d4c1f): pushing the build", "state     upgrading since 11:58:00"}},
		{"fresh", []string{"why       Claude isn't signed in there", "          tmux 3.4 is too old for attn to start agents (3.5 or later)",
			"fix       attn host signin fresh", "tmux      3.4", "claude    2.1.328 · not signed in · hooks in", "agents    0"}},
		{"ci", []string{"why       no hooks: attn can't tell its agents' state from Claude's hooks", "fix       attn host add ci --hooks",
			"claude    2.1.328 · signed in (claude.ai) · no hooks"}},
		{"vm", []string{"location  its command in config.yaml (exec:)", "tmux      3.8a, attn's own: the system's 3.4 is too old", "claude    2.1.328 · hooks in"}},
	} {
		at := switchBy(t, onHost(t, m, c.host), "d")
		screen := ansi.Strip(at.View().Content)
		for _, want := range c.want {
			if !strings.Contains(screen, want) {
				t.Errorf("%s's details lack %q:\n%s", c.host, want, screen)
			}
		}
		for _, h := range at.hostsShown() {
			if n := strings.Count(screen, h.SSH); h.SSH != "" && n != map[bool]int{true: 1, false: 0}[h.Name == c.host] {
				t.Errorf("in %s's details, %s's destination shows %d times", c.host, h.Name, n)
			}
		}
		if (c.host == model.HostLocal || c.host == "box" || c.host == "vm") && (strings.Contains(screen, "why ") || strings.Contains(screen, "fix ")) {
			t.Errorf("%s, with nothing wrong, has a why or a fix:\n%s", c.host, screen)
		}
	}
}

// styleAt is the style of the first cell of text's first appearance on m's
// screen.
func styleAt(t *testing.T, m Model, text string) uv.Style {
	t.Helper()
	frame := m.View().Content
	for y, line := range strings.Split(ansi.Strip(frame), "\n") {
		if strings.Contains(line, text) {
			return styleOf(t, emulate(frame, m.w, m.h), y, text)
		}
	}
	t.Fatalf("no %q on screen", text)
	return uv.Style{}
}

// The table's colors: connected in the running color, offline in the error
// color, a host that doesn't answer faint but for its state and status, ok
// green, what you should fix in the needs-you color; the header bright and
// bold, in both schemes.
func TestHostsColors(t *testing.T) {
	m, _ := hostsModel(t, 240, 40, false)
	m = switchBy(t, m, "3")
	for _, p := range []palette{darkPalette(), lightPalette()} {
		m.pal = p
		for _, c := range []struct {
			text string
			fg   color.Color
			bold bool
		}{
			{"NAME", p.strong, true}, {"STATUS", p.strong, true}, {"hosts", p.accent, true}, {"(8)", p.subtle, false},
			{"connected", p.running, false}, {"offline 1h", p.errored, false}, {"ssh: connect", p.errored, false},
			{"ops@lab", p.faint, false}, {"linux/arm64", p.faint, false}, {"ok", p.running, false},
			{"no hooks", p.needs, false}, {"claude not signed in", p.needs, false}, {"pushing the build", p.subtle, false},
		} {
			s := styleAt(t, m, c.text)
			if !sameColor(s.Fg, c.fg) || (s.Attrs&uv.AttrBold != 0) != c.bold {
				t.Errorf("%q: %v bold %v, want %v bold %v", c.text, s.Fg, s.Attrs&uv.AttrBold != 0, c.fg, c.bold)
			}
		}
	}
}

// Enter on a host shows its agents and d its details, one level in, the
// rule saying the path; Esc and q go back to the hosts, from which Esc goes
// to the board; 3 one level in goes back to the hosts. An agent opened from
// a host's agents says so in the rule and comes back to them.
func TestHostsLevels(t *testing.T) {
	m, _ := hostsModel(t, 120, 32, false)
	m = onHost(t, switchBy(t, m, "3"), "box")
	in := switchBy(t, m, "enter")
	if ruleWords(in) != "hosts › box" || in.keyView() != model.KeyViewAgents || !strings.Contains(ansi.Strip(in.View().Content), "╭─ agents (2) ─") {
		t.Fatalf("enter on box: the rule %q, keys of %s:\n%s", ruleWords(in), in.keyView(), ansi.Strip(in.View().Content))
	}
	if a, ok := in.current(); !ok || a.Title != "M5 weekly digest" {
		t.Errorf("box's first agent: %q", a.Title)
	}
	for _, back := range []string{"esc", "q", "3"} {
		if at := switchBy(t, in, back); at.hostView.level != hostsLevel || ruleWords(at) != boardRule || at.hostSelected().Name != "box" {
			t.Errorf("%s from box's agents: level %d, the rule %q, on %s", back, at.hostView.level, ruleWords(at), at.hostSelected().Name)
		}
	}
	details := switchBy(t, m, "d")
	if ruleWords(details) != "hosts › box › details" || details.keyView() != model.KeyViewHosts || !strings.Contains(ansi.Strip(details.View().Content), "╭─ box ─") {
		t.Fatalf("d on box: the rule %q:\n%s", ruleWords(details), ansi.Strip(details.View().Content))
	}
	if bar := statusWords(details); !strings.HasPrefix(bar, "⏎ its agents → N new agent on box X remove esc hosts ←") {
		t.Errorf("the details' status bar %q", bar)
	}
	if at := switchBy(t, details, "enter"); ruleWords(at) != "hosts › box" {
		t.Errorf("enter in the details: %q", ruleWords(at))
	}
	for _, back := range []string{"esc", "q"} {
		if at := switchBy(t, details, back); at.hostView.level != hostsLevel {
			t.Errorf("%s from the details: level %d", back, at.hostView.level)
		}
	}
	if at := press(t, m, "esc"); shownView(at) != viewBoard {
		t.Errorf("esc from the hosts: %s", shownView(at))
	}

	open := switchBy(t, in, "j", "d")
	if shownView(open) != "agent" || ruleWords(open) != "hosts › box › agent ingest pipeline perf" {
		t.Fatalf("d on box's second agent: %s, the rule %q", shownView(open), ruleWords(open))
	}
	if bar := statusWords(open); !strings.Contains(bar, "esc box ←") {
		t.Errorf("the agent's status bar %q, want esc back to box", bar)
	}
	if words := locationWords(open); !strings.Contains(words, "agent 2 of 2 on box") {
		t.Errorf("the agent's place %q", words)
	}
	if back := switchBy(t, open, "["); back.open.id == open.open.id {
		t.Errorf("[ didn't step to box's first agent")
	}
	back := press(t, open, "esc")
	if a, _ := back.current(); ruleWords(back) != "hosts › box" || a.Title != "ingest pipeline perf" {
		t.Errorf("esc from the agent: the rule %q, on %q", ruleWords(back), a.Title)
	}
	if bar := statusWords(in); !strings.Contains(bar, "esc hosts ←") || !strings.Contains(bar, "d details →") {
		t.Errorf("box's agents' status bar %q", bar)
	}
}

// / searches a host's agents as Agents' search does; Esc clears a search
// kept, then goes back to the hosts.
func TestHostsAgentsSearch(t *testing.T) {
	m, _ := hostsModel(t, 120, 32, false)
	m = switchBy(t, onHost(t, switchBy(t, m, "3"), "box"), "enter")
	m = typeText(t, press(t, m, "/"), "ingest")
	if s := statusWords(m); !strings.Contains(s, "1 of 2 match") {
		t.Errorf("typing: %q", s)
	}
	m = press(t, m, "enter")
	if a, _ := m.current(); a.Title != "ingest pipeline perf" || !strings.HasPrefix(locationWords(m), "/ingest") || !strings.Contains(ansi.Strip(m.View().Content), "agents (1 of 2)") {
		t.Errorf("kept: on %q, the location %q", a.Title, locationWords(m))
	}
	m = press(t, m, "esc")
	if m.hostView.level != hostAgentsLevel || m.hostView.agents.search.on() {
		t.Errorf("esc over the search: level %d, search %q", m.hostView.level, m.hostView.agents.search.words())
	}
	if m = press(t, m, "esc"); m.hostView.level != hostsLevel {
		t.Errorf("esc again: level %d", m.hostView.level)
	}
}

// N in Hosts, at every level, opens the new agent's picker on the host
// selected, as tab would pick it (this Mac for local), and the agent starts
// there; on a host no agent can start on now, it opens nothing, a toast
// saying why in the daemon's words. The palette's New agent does the same.
func TestHostsNewAgent(t *testing.T) {
	m, api := hostsModel(t, 120, 32, false)
	m = switchBy(t, m, "3")
	if at := switchBy(t, m, "N"); at.picker == nil || at.picker.host != model.HostLocal || at.picker.home != pickerHome {
		t.Fatalf("N on this machine: %+v", at.picker)
	}
	box := onHost(t, m, "box")
	for _, level := range [][]string{nil, {"enter"}, {"d"}} {
		at := switchBy(t, switchBy(t, box, level...), "N")
		if at.picker == nil || at.picker.host != "box" || at.picker.home != "/home/dev" {
			t.Fatalf("N on box after %v: %+v", level, at.picker)
		}
	}
	at := switchBy(t, box, "N")
	if screen := ansi.Strip(at.View().Content); !strings.Contains(screen, "New agent on box  Claude in attn's tmux") {
		t.Errorf("the picker on box:\n%s", screen)
	}
	at = typeText(t, at, "/home/dev/projects/keep")
	at, cmd := pressCmd(t, at, "enter")
	settle(t, at, cmd)
	if len(api.starts) != 1 || api.starts[0].Host != "box" || api.starts[0].Dir != "/home/dev/projects/keep" {
		t.Errorf("started %+v, want one on box", api.starts)
	}
	palette := typePalette(t, press(t, box, ":"), "new agent")
	if at := press(t, palette, "enter"); at.picker == nil || at.picker.host != "box" {
		t.Errorf("the palette's New agent on box: %+v", at.picker)
	}

	for _, c := range []struct{ host, why string }{
		{"lab", "No agent can start on lab: lab offline since 10:42:07 (ssh: connect to host lab.example port 22: Operation timed out)"},
		{"gpu", "No agent can start on gpu: gpu refused (upgrading attn on gpu failed starting the new node: the node exited at once (exit status 1))"},
		{"edge", "No agent can start on edge: edge upgrading (upgrading attn there)"},
		{"fresh", "No agent can start on fresh: tmux 3.4 there is too old for attn to start agents (3.5 or later)"},
	} {
		at, cmd := pressCmd(t, onHost(t, m, c.host), "N")
		if texts := toastTexts(at); at.picker != nil || cmd != nil || len(texts) == 0 || texts[len(texts)-1] != c.why {
			t.Errorf("N on %s: picker %v, toasts %q", c.host, at.picker != nil, texts)
		}
	}
	if bar := statusWords(box); !strings.HasPrefix(bar, "⏎ its agents → d details → N new agent on box X remove esc board ←") {
		t.Errorf("the status bar %q", bar)
	}
	if empty := ansi.Strip(switchBy(t, onHost(t, m, "ci"), "enter").View().Content); !strings.Contains(empty, "no agents on ci yet: N starts one") {
		t.Errorf("ci's agents:\n%s", empty)
	}
	if empty := ansi.Strip(switchBy(t, onHost(t, m, "fresh"), "enter").View().Content); !strings.Contains(empty, "│  no agents on fresh yet ") {
		t.Errorf("fresh's agents, where none can start:\n%s", empty)
	}
}

// 3 opens Hosts from the board, Agents, Archived, the chief's view and
// memory, reading nothing; the others leave it, Esc and q go to the board,
// and its selection is kept for the next switch to it. In an agent's view 3
// is its Conversations tab, and while you type it is text.
func TestHostsKey(t *testing.T) {
	for _, from := range []string{viewBoard, viewAgents, viewArchived, viewChief, memoryRow} {
		m, api := showing(t, from, 120, 32)
		api.mu.Lock()
		fetches := api.fetches
		api.mu.Unlock()
		m, cmd := pressCmd(t, m, "3")
		if shownView(m) != viewHosts || m.keyView() != model.KeyViewHosts || ruleWords(m) != boardRule {
			t.Errorf("3 from %s: %s shows, keys of %s, the rule %q", from, shownView(m), m.keyView(), ruleWords(m))
		}
		if cmd != nil && from != viewArchived && from != memoryRow {
			t.Errorf("3 from %s read something", from)
		}
		api.mu.Lock()
		if api.fetches != fetches {
			t.Errorf("3 from %s fetched the board", from)
		}
		api.mu.Unlock()
		if _, again := pressCmd(t, m, "3"); again != nil {
			t.Errorf("3 in Hosts did something")
		}
	}
	m, _ := hostsModel(t, 120, 32, false)
	m = switchBy(t, m, "3", "j", "j", "1", "2", "4", "5", "3")
	if m.hostSelected().Name != "lab" {
		t.Errorf("after switching away and back, %s selected, want lab", m.hostSelected().Name)
	}
	for _, back := range []string{"esc", "q"} {
		if at := press(t, m, back); shownView(at) != viewBoard {
			t.Errorf("%s from Hosts: %s", back, shownView(at))
		}
	}
	for _, to := range []struct{ key, view string }{{"1", viewBoard}, {"2", viewAgents}, {"4", viewChief}, {"5", memoryRow}} {
		if at := switchBy(t, m, to.key); shownView(at) != to.view || at.hostView.open {
			t.Errorf("%s from Hosts: %s, Hosts open %v", to.key, shownView(at), at.hostView.open)
		}
	}
	m = switchBy(t, m, "G")
	if m.hostSelected().Name != "vm" {
		t.Errorf("G: %s", m.hostSelected().Name)
	}
	if m = switchBy(t, m, "g"); m.hostSelected().Name != model.HostLocal {
		t.Errorf("g: %s", m.hostSelected().Name)
	}

	open, _ := openModel(t, cardFixture(t), 120, 32, 0, 1)
	if open = switchBy(t, open, "3"); shownView(open) != "agent" || open.open.tab != tabConversations || open.hostView.open {
		t.Errorf("3 in an agent's view: %s on %v", shownView(open), open.open.tab)
	}
	board, _ := showing(t, viewBoard, 120, 32)
	if typed := typeText(t, press(t, board, "/"), "3"); shownView(typed) != viewBoard || typed.search.words() != "3" {
		t.Errorf("the board's search: %s, %q", shownView(typed), typed.search.words())
	}
	memory, _ := showing(t, memoryRow, 120, 32)
	if typed := typeText(t, press(t, memory, "/"), "3"); shownView(typed) != memoryRow || typed.mem.search.words() != "3" {
		t.Errorf("memory's search: %s, %q", shownView(typed), typed.mem.search.words())
	}
	if typed := press(t, switchBy(t, m, ":"), "3"); shownView(typed) != viewHosts || typed.command.words() != "3" {
		t.Errorf("the palette over Hosts: %s, %q", shownView(typed), typed.command.words())
	}
}

// The rule names the views after their keys in full, a key of yours in
// place of the default, a view whose key is unbound by its name alone; in
// zen, Hosts alone; under 24 rows, the crumbs say hosts, and the path one
// level in.
func TestRuleNamesTheKeys(t *testing.T) {
	m, api := hostsModel(t, 120, 32, false)
	km := api.keyMap()
	for name, ks := range map[string][]string{keys.ViewHosts: {"H"}, keys.ViewChief: nil} {
		i := slices.IndexFunc(km.Bindings, func(b model.Binding) bool { return b.Name == name })
		km.Bindings[i].Keys, km.Bindings[i].Yours = ks, true
	}
	api.keys = &km
	m = refetched(t, m, api)
	if words := ruleWords(m); words != "1 board 2 agents H hosts chief 5 memory 6 search" {
		t.Errorf("the rule with keys of yours %q", words)
	}
	if m = switchBy(t, m, "3"); shownView(m) != viewBoard {
		t.Errorf("3, rebound away: %s", shownView(m))
	}
	if m = switchBy(t, m, "H"); shownView(m) != viewHosts || ruleWords(m) != "1 board 2 agents H hosts chief 5 memory 6 search" {
		t.Errorf("H, yours: %s, the rule %q", shownView(m), ruleWords(m))
	}

	zen, _ := hostsModel(t, 120, 32, true)
	if zen = switchBy(t, zen, "3"); ruleWords(zen) != "hosts" {
		t.Errorf("zen's rule %q", ruleWords(zen))
	}
	short, _ := hostsModel(t, 120, 23, false)
	if short = switchBy(t, short, "3"); locationWords(short) != "hosts" {
		t.Errorf("under 24 rows, the location bar %q", locationWords(short))
	}
	if short = switchBy(t, short, "enter"); locationWords(short) != "hosts › local" {
		t.Errorf("under 24 rows, a level in, the location bar %q", locationWords(short))
	}
}

// A failed read of the hosts keeps those last read and says so, in the box
// under them; one that works again clears it. The board's search kept
// narrows the agents counted, and the location bar says so.
func TestHostsReadFails(t *testing.T) {
	m, api := hostsModel(t, 120, 32, false)
	api.mu.Lock()
	api.hostsErr = errors.New("context deadline exceeded")
	api.mu.Unlock()
	m = switchBy(t, run(t, m, m.fetchCmd()), "3")
	screen := ansi.Strip(m.View().Content)
	if len(m.hostsShown()) != 8 || !strings.Contains(screen, "│  attn couldn't read the hosts just now: context deadline exceeded; they show as last read") {
		t.Errorf("a failed read:\n%s", screen)
	}
	api.mu.Lock()
	api.hostsErr = nil
	api.mu.Unlock()
	if m = run(t, m, m.fetchCmd()); m.hostsErr != "" || strings.Contains(ansi.Strip(m.View().Content), "couldn't read") {
		t.Errorf("read again: %q", m.hostsErr)
	}

	m = typeText(t, press(t, switchBy(t, m, "1"), "/"), "token")
	m = switchBy(t, m, "enter", "3")
	if words := locationWords(m); words != "the board's search /token narrows the agents" {
		t.Errorf("the location bar with the board's search kept %q", words)
	}
}

// With the mouse on, the wheel moves Hosts' selection as j and k do; a
// click selects a host, and a click on the one selected shows its agents.
func TestHostsMouse(t *testing.T) {
	m, _ := hostsModel(t, 120, 32, false)
	m = withMouse(switchBy(t, m, "3"), model.MouseOn)
	m = send(t, m, tea.MouseWheelMsg{X: 10, Y: 8, Button: tea.MouseWheelDown})
	if m.hostSelected().Name != "box" {
		t.Errorf("the wheel down: %s", m.hostSelected().Name)
	}
	if m = click(t, m, "lab "); m.hostSelected().Name != "lab" || m.hostView.level != hostsLevel {
		t.Errorf("a click on lab: %s, level %d", m.hostSelected().Name, m.hostView.level)
	}
	if m = click(t, m, "lab "); m.hostView.level != hostAgentsLevel {
		t.Errorf("a click on lab, selected: level %d", m.hostView.level)
	}
	if m = click(t, m, "TITLE"); m.hostView.level != hostAgentsLevel {
		t.Errorf("a click on the header did something: level %d", m.hostView.level)
	}
}
