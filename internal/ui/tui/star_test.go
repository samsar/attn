package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// AskedStar counts the asks recorded, failing with starErr when set.
func (f *fakeAPI) AskedStar(context.Context) (model.Ask, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stars++
	if f.starErr != nil {
		return model.Ask{}, f.starErr
	}
	return model.Ask{Name: model.AskStar, AskedAt: testNow}, nil
}

// starsAsked is how many asks the fake recorded.
func (f *fakeAPI) starsAsked() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stars
}

// fakeBrowser records the URLs the board opened, failing with err when set.
type fakeBrowser struct {
	urls []string
	err  error
}

func (b *fakeBrowser) open(_ context.Context, url string) error {
	b.urls = append(b.urls, url)
	return b.err
}

// starFixture is the mixed board, the daemon saying to ask for a star.
func starFixture(t *testing.T) fixture {
	t.Helper()
	f := loadFixture(t, "mixed")
	f.Board.AskStar = true
	return f
}

// starModel is the board at w×h over f, opening URLs in a fake browser,
// before a fetch lands on it at rest.
func starModel(t *testing.T, f fixture, w, h int) (Model, *fakeAPI, *fakeBrowser) {
	t.Helper()
	m, api := apiModel(t, f, w, h)
	b := &fakeBrowser{}
	m.browse = b.open
	return m, api, b
}

// fetched is m after the board's next fetch lands, as api serves it, with
// every command it brings run (recording the ask, when it asks).
func fetched(t *testing.T, m Model, api *fakeAPI) Model {
	t.Helper()
	km := api.keyMap()
	next, cmd := m.Update(dataMsg{board: api.f.Board, status: api.f.Status, usage: &api.f.Usage, keys: &km, at: testNow})
	return settle(t, next.(Model), cmd)
}

// askingModel is starModel once the fetch has drawn the ask.
func askingModel(t *testing.T, w, h int) (Model, *fakeAPI, *fakeBrowser) {
	t.Helper()
	m, api, b := starModel(t, starFixture(t), w, h)
	return fetched(t, m, api), api, b
}

// statusRow is the frame's last line, the status bar, without styling.
func statusRow(m Model) string {
	lines := strings.Split(ansi.Strip(m.View().Content), "\n")
	return lines[len(lines)-1]
}

const theAsk = "★ 5 agents in — if attn helps, a star helps it: github.com/samsar/attn"

// A board at rest whose daemon says to ask draws the ask in place of the
// status bar's hints, in full and in zen, and records it as it draws it,
// once; what keeps attn from trusting the board stays on the right, and a
// daemon out of reach hides the ask until it is back.
func TestStarAsks(t *testing.T) {
	m, api, b := starModel(t, starFixture(t), 120, 32)
	if m.star != starUnasked || strings.Contains(statusRow(m), "★") {
		t.Fatalf("asked before a fetch landed on it at rest: %q", statusRow(m))
	}
	m = fetched(t, m, api)
	if row := statusRow(m); !strings.Contains(row, theAsk+"    *  star ↗") || strings.Contains(row, "details") || strings.Contains(row, "show more") {
		t.Errorf("the status bar while it asks: %q", row)
	}
	if api.starsAsked() != 1 || len(b.urls) != 0 {
		t.Errorf("drawn: %d asks recorded, %q opened", api.starsAsked(), b.urls)
	}
	m = fetched(t, m, api)
	if api.starsAsked() != 1 {
		t.Errorf("a second fetch recorded the ask again: %d", api.starsAsked())
	}

	zen, zapi := zenModel(t, starFixture(t), 120, 32)
	if row := statusRow(zen); !strings.Contains(row, theAsk) || strings.Contains(row, "show more") {
		t.Errorf("in zen: %q", row)
	}
	if zapi.starsAsked() != 0 {
		t.Errorf("zen recorded it before its commands ran: %d", zapi.starsAsked())
	}

	m.status.Trust = model.Trust{Level: model.TrustDegraded, Summary: "linux-vm: no hook events for 72s, polling"}
	if row := statusRow(m); !strings.Contains(row, "★ 5 agents in — if attn helps, a star helps it    *  star ↗") ||
		!strings.HasSuffix(strings.TrimSpace(row), "⚠ linux-vm: no hook events for 72s, polling") {
		t.Errorf("with a warning: %q", row)
	}

	m = send(t, m, disconnectedMsg{err: "EOF", at: testNow})
	if row := statusRow(m); strings.Contains(row, "★") || !strings.Contains(row, "disconnected") {
		t.Errorf("disconnected, the status bar: %q", row)
	}
	if m.star != starAsking {
		t.Errorf("disconnected, the ask was dropped: %v", m.star)
	}
}

// The ask fits the width: the address goes first, then the count, the key
// always shown.
func TestStarAskNarrows(t *testing.T) {
	for _, tt := range []struct {
		w          int
		want, gone string
	}{
		{120, theAsk, ""},
		{80, " ★ 5 agents in — if attn helps, a star helps it    *  star ↗", "github"},
		{60, " ★ if attn helps, a star helps it    *  star ↗", "agents in"},
		{40, " ★    *  star ↗", "helps"},
	} {
		t.Run(strconv.Itoa(tt.w), func(t *testing.T) {
			m, _, _ := askingModel(t, tt.w, 24)
			row := statusRow(m)
			if !strings.Contains(row, tt.want) || (tt.gone != "" && strings.Contains(row, tt.gone)) || len([]rune(row)) != tt.w {
				t.Errorf("at %d: %q", tt.w, row)
			}
		})
	}
}

// Any key but * does what it always does, and the ask goes for the rest of
// the run, even if the daemon still says to ask (its record failed).
func TestStarAnyKeyClearsIt(t *testing.T) {
	m, api, b := askingModel(t, 120, 32)
	was := selectedTitle(m)
	m = press(t, m, "j")
	if m.star != starAsked || selectedTitle(m) == was || strings.Contains(statusRow(m), "★") || !strings.Contains(statusRow(m), "details →") {
		t.Errorf("after j: state %v, selected %q, status %q", m.star, selectedTitle(m), statusRow(m))
	}
	api.starErr = errors.New("no daemon")
	m = fetched(t, m, api)
	if m.star != starAsked || strings.Contains(statusRow(m), "★") || api.starsAsked() != 1 || len(b.urls) != 0 {
		t.Errorf("asked again in the same run: %v, %q, %d asks", m.star, statusRow(m), api.starsAsked())
	}

	// A key that opens an overlay opens it too.
	m, _, _ = askingModel(t, 120, 32)
	if m = press(t, m, ":"); !m.command.open || m.star != starAsked {
		t.Errorf(": while it asks: palette %v, state %v", m.command.open, m.star)
	}
}

// * opens attn's repository in the browser, records the ask, and thanks
// you; a browser that doesn't open says why, with the address. * does
// nothing while the board isn't asking.
func TestStarOpensTheRepository(t *testing.T) {
	m, api, b := askingModel(t, 120, 32)
	m, cmd := pressCmd(t, m, "*")
	m = run(t, m, cmd)
	if !slices.Equal(b.urls, []string{"https://github.com/samsar/attn"}) || api.starsAsked() != 2 || m.star != starAsked {
		t.Errorf("*: opened %q, %d asks recorded, state %v", b.urls, api.starsAsked(), m.star)
	}
	if len(m.toasts) != 1 || m.toasts[0].kind != toastStar || m.toasts[0].text != "thanks — opened GitHub" {
		t.Errorf("toasts %+v", m.toasts)
	}
	if strings.Contains(statusRow(m), "★") {
		t.Errorf("the ask stayed: %q", statusRow(m))
	}

	m, _, b = askingModel(t, 120, 32)
	b.err = errors.New("xdg-open: no method available for opening 'https://github.com/samsar/attn' (exit status 3)")
	m, cmd = pressCmd(t, m, "*")
	m = run(t, m, cmd)
	if len(m.toasts) != 1 || m.toasts[0].kind != toastErr ||
		m.toasts[0].text != "Your browser didn't open (xdg-open: no method available for opening 'https://github.com/samsar/attn' (exit status 3)): attn is at https://github.com/samsar/attn" {
		t.Errorf("a browser that didn't open: %+v", m.toasts)
	}

	m, api, b = starModel(t, loadFixture(t, "mixed"), 120, 32)
	if m, cmd = pressCmd(t, m, "*"); cmd != nil || len(b.urls) != 0 || api.starsAsked() != 0 || len(m.toasts) != 0 {
		t.Errorf("* on a board not asking: cmd %v, opened %q", cmd != nil, b.urls)
	}

	// While the ask is hidden, * opens nothing and the ask waits for rest.
	m, api, b = askingModel(t, 120, 32)
	m = send(t, m, disconnectedMsg{err: "EOF", at: testNow})
	m = press(t, m, "*")
	if len(b.urls) != 0 || api.starsAsked() != 1 || m.star != starAsking {
		t.Errorf("* with the ask hidden: opened %q, %d asks, state %v", b.urls, api.starsAsked(), m.star)
	}
	if m = send(t, m, connectedMsg{}); !strings.Contains(statusRow(m), theAsk) {
		t.Errorf("back in reach, the status bar: %q", statusRow(m))
	}
}

// The board asks only at rest: not over an overlay, while you type, one
// level in, in the chief's view or memory, or with the daemon out of
// reach. Back at rest, it asks within a tick.
func TestStarAsksOnlyAtRest(t *testing.T) {
	for _, tt := range []struct {
		name     string
		away     func(t *testing.T, m Model) Model
		backKeys []string
	}{
		{"the palette", func(t *testing.T, m Model) Model { return press(t, m, ":") }, []string{"esc"}},
		{"the keys", func(t *testing.T, m Model) Model { return press(t, m, "?") }, []string{"esc"}},
		{"a search typed", func(t *testing.T, m Model) Model { return press(t, m, "/", "d") }, []string{"esc"}},
		{"an agent's view", func(t *testing.T, m Model) Model { return press(t, m, "d") }, []string{"esc"}},
		{"the Agents view", func(t *testing.T, m Model) Model { return press(t, m, "2") }, []string{"1"}},
		{"Hosts", func(t *testing.T, m Model) Model { return press(t, m, "3") }, []string{"1"}},
		{"the chief's view", func(t *testing.T, m Model) Model { return press(t, m, "4") }, []string{"1"}},
		{"a form", func(t *testing.T, m Model) Model { return press(t, m, "w") }, []string{"esc"}},
		{"the daemon out of reach", func(t *testing.T, m Model) Model {
			return send(t, m, disconnectedMsg{err: "EOF", at: testNow})
		}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, api, _ := starModel(t, starFixture(t), 120, 32)
			m = fetched(t, tt.away(t, m), api)
			m = send(t, m, tickMsg(testNow.Add(time.Second)))
			if m.star != starUnasked || api.starsAsked() != 0 {
				t.Fatalf("away from rest: state %v, %d asks", m.star, api.starsAsked())
			}
			m = press(t, m, tt.backKeys...)
			if tt.backKeys == nil {
				m = send(t, m, connectedMsg{})
			}
			if m = send(t, m, tickMsg(testNow.Add(2*time.Second))); m.star != starAsking || !strings.Contains(statusRow(m), theAsk) {
				t.Errorf("back at rest: state %v, status %q", m.star, statusRow(m))
			}
		})
	}
}

// A fetch that fails keeps the board it had, and the board asks nothing
// until one works.
func TestStarWaitsOutAFailedFetch(t *testing.T) {
	m, api, _ := starModel(t, starFixture(t), 120, 32)
	m = send(t, m, dataMsg{err: errors.New("the daemon timed out"), at: testNow})
	if m = send(t, m, tickMsg(testNow.Add(time.Second))); m.star != starUnasked || api.starsAsked() != 0 {
		t.Fatalf("after a failed fetch: state %v, %d asks", m.star, api.starsAsked())
	}
	if m = fetched(t, m, api); m.star != starAsking || api.starsAsked() != 1 {
		t.Errorf("after a fetch that worked: state %v, %d asks", m.star, api.starsAsked())
	}
}

// A daemon that doesn't say to ask (one from before the ask, or one that
// asked, or turned off) never has the board ask.
func TestStarNotAskedWithoutTheDaemon(t *testing.T) {
	m, api, _ := starModel(t, loadFixture(t, "mixed"), 120, 32)
	m = fetched(t, m, api)
	m = send(t, m, tickMsg(testNow.Add(time.Second)))
	if m.star != starUnasked || strings.Contains(statusRow(m), "★") || api.starsAsked() != 0 {
		t.Errorf("state %v, status %q, %d asks", m.star, statusRow(m), api.starsAsked())
	}
}

// A record that fails leaves the ask showing, and says nothing: the board
// asked, and a later one asks again.
func TestStarRecordFails(t *testing.T) {
	m, api, _ := starModel(t, starFixture(t), 120, 32)
	api.starErr = errors.New("the daemon went away")
	m = fetched(t, m, api)
	if m.star != starAsking || !strings.Contains(statusRow(m), theAsk) || len(m.toasts) != 0 {
		t.Errorf("state %v, status %q, toasts %+v", m.star, statusRow(m), m.toasts)
	}
}

// The palette's row opens the repository, as * does, from the board, an
// agent's view, Archived, Agents, Hosts and the chief's view, whether or
// not the board asked.
func TestStarPaletteRow(t *testing.T) {
	for _, tt := range []struct {
		name string
		to   []string
	}{
		{"the board", nil},
		{"an agent's view", []string{"d"}},
		{"Archived", []string{"a"}},
		{"the Agents view", []string{"2"}},
		{"Hosts", []string{"3"}},
		{"the chief's view", []string{"4"}},
		{"the chief's memory", []string{"5"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, api, b := starModel(t, loadFixture(t, "mixed"), 120, 32)
			m = press(t, m, tt.to...)
			m = press(t, m, append([]string{":"}, strings.Split("github", "")...)...)
			if it, ok := m.command.selected(); !ok || it.name != starRow || it.label != "Star attn on GitHub ↗" {
				t.Fatalf("the first row for github: %+v", it)
			}
			m, cmd := pressCmd(t, m, "enter")
			m = run(t, m, cmd)
			if len(b.urls) != 1 || api.starsAsked() != 1 || m.star != starAsked || len(m.toasts) != 1 || m.toasts[0].kind != toastStar {
				t.Errorf("opened %q, %d asks, state %v, toasts %+v", b.urls, api.starsAsked(), m.star, m.toasts)
			}
		})
	}
}

// A snapshot draws the board as it is, never the ask, which only a board's
// run records.
func TestStarNotInASnapshot(t *testing.T) {
	f := starFixture(t)
	frame := Snapshot(Frame{Board: f.Board, Status: f.Status, Usage: f.Usage, Actions: registry()}, 120, 32, testNow)
	if strings.Contains(frame, "★") {
		t.Errorf("the snapshot asks:\n%s", frame)
	}
}

// Against the real API, with five agents: the first board asks and records
// it; a second board, or the first opened again, doesn't.
func TestStarTwoBoards(t *testing.T) {
	runs := make([]node.Run, 0, model.StarAgents)
	for i := range model.StarAgents {
		runs = append(runs, node.Run{Key: fmt.Sprintf("pid:%d:%d", i+1, i+1), Harness: "claude", PID: i + 1, Kind: model.KindInteractive,
			Cwd: fmt.Sprintf("/Users/test/p%d", i), Activity: model.ActivityRunning, ChangedAt: testNow,
			Conversation: node.Conversation{SessionID: fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1)}})
	}
	s := apitest.Start(t, apitest.NewNode(node.Snapshot{Runs: runs}), apitest.Options{})
	board := func() Model {
		m := newModel(t.Context(), s.Client, apps(&fakeTerminal{}), &fakeOpener{app: model.TerminalITerm2}, func() time.Time { return testNow })
		m.browse = (&fakeBrowser{}).open
		m = send(t, m, tea.WindowSizeMsg{Width: 120, Height: 32})
		next, cmd := m.Update(m.fetchCmd()())
		return settle(t, next.(Model), cmd)
	}
	first := board()
	if first.star != starAsking || !strings.Contains(statusRow(first), theAsk) {
		t.Fatalf("the first board: state %v, status %q", first.star, statusRow(first))
	}
	if second := board(); second.star != starUnasked || strings.Contains(statusRow(second), "★") {
		t.Errorf("the second board: state %v, status %q", second.star, statusRow(second))
	}
}

// The ask, the thanks and the palette's row, drawn.
func TestStarGolden(t *testing.T) {
	cases := []struct {
		name string
		w, h int
		make func(t *testing.T) Model
	}{
		{"star_ask_120x32", 120, 32, func(t *testing.T) Model { m, _, _ := askingModel(t, 120, 32); return m }},
		{"star_ask_80x24", 80, 24, func(t *testing.T) Model { m, _, _ := askingModel(t, 80, 24); return m }},
		{"zen_star_ask_120x32", 120, 32, func(t *testing.T) Model { m, _ := zenModel(t, starFixture(t), 120, 32); return m }},
		{"star_thanks_120x32", 120, 32, func(t *testing.T) Model {
			m, _, _ := askingModel(t, 120, 32)
			m, cmd := pressCmd(t, m, "*")
			return run(t, m, cmd)
		}},
		{"star_palette_120x32", 120, 32, func(t *testing.T) Model {
			m, _, _ := starModel(t, loadFixture(t, "mixed"), 120, 32)
			return press(t, m, append([]string{":"}, strings.Split("star", "")...)...)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := send(t, tc.make(t), tea.WindowSizeMsg{Width: tc.w, Height: tc.h})
			checkGolden(t, tc.name, ansi.Strip(m.View().Content))
		})
	}
}
