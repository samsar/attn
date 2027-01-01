package tui

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/runtime/tmux"
	"github.com/samsar/attn/internal/terminal"
	"github.com/samsar/attn/internal/terminal/locate"
	"github.com/samsar/attn/internal/terminal/rex"
)

// hostedFixture is cardFixture with "token refresh, safely" (needing your
// approval) hosted by attn (attn new) in its tmux, unread.
func hostedFixture(t *testing.T) fixture {
	t.Helper()
	f := cardFixture(t)
	race := &f.Board.Columns[0].Rows[1]
	race.Terminal, race.TTY, race.Runtime, race.RunID = model.TerminalTmux, "/dev/ttys010", model.RuntimeTmux, "r-0123456789ab"
	race.Unread = true
	return f
}

// hostedModel is the hosted fixture's board at w×h in terminal app, with
// the hosted agent selected.
func hostedModel(t *testing.T, app model.Terminal, w, h int) (Model, *fakeAPI, *fakeOpener) {
	t.Helper()
	m, api := apiModel(t, hostedFixture(t), w, h)
	openerOf(m).app = app
	return press(t, m, "j"), api, openerOf(m)
}

// b opens the board's split with the daemon-served status line setting and
// the board's current view, which decide the split's line: after z's
// switch, the next split's line follows it.
func TestSplitWithTheStatusLine(t *testing.T) {
	m, api, here := hostedModel(t, model.TerminalITerm2, 120, 32)
	api.mu.Lock()
	km := api.keyMap()
	km.StatusLine = model.StatusLineBoard
	api.keys = &km
	api.mu.Unlock()
	m = run(t, m, m.fetchCmd())
	run(t, m, cmdOf(t, m, "b"))
	full := switchZen(t, m)
	run(t, full, cmdOf(t, full, "b"))
	if !slices.Equal(here.lines, []model.StatusLine{model.StatusLineBoard, model.StatusLineBoard}) {
		t.Errorf("split with %q, want board", here.lines)
	}
	if want := []model.View{model.ViewFull, model.ViewZen}; !slices.Equal(here.views, want) {
		t.Errorf("split in %q, want %q", here.views, want)
	}
}

// entered is m after Enter on its current attn-hosted agent has found where
// it is, with what that brings: the handover, when Enter shows it in the
// board's own terminal.
func entered(t *testing.T, m Model) (Model, tea.Cmd) {
	t.Helper()
	m, cmd := pressCmd(t, m, "enter")
	if m.opening == nil || !strings.HasPrefix(m.opening.what, "Going to “") {
		t.Fatalf("Enter: opening %v, want it going to the agent", m.opening)
	}
	goTo, _ := opens(t, cmd)
	next, cmd := m.Update(goTo())
	return next.(Model), cmd
}

// Enter on an attn-hosted agent open nowhere hands the board's terminal to
// attn attach, which shows it in the board's place and marks it read.
// Meanwhile the board's scheme-change notices are off and alternate scroll
// mode is restored to the terminal's; both return afterwards with the
// board's title, and nothing is held where the terminal hasn't said it does
// synchronized updates. One at a time. o opens it in a tab and marks it
// read. The status bar shows both, then b.
func TestEnterOnAHostedAgent(t *testing.T) {
	m, api, here := hostedModel(t, model.TerminalITerm2, 120, 32)
	m.scroll = altScroll{had: ansi.ModeReset, sent: ansi.ModeSet}
	race := m.board.Columns[0].Rows[1]
	bar := ansi.Strip(m.statusBar())
	if !strings.Contains(bar, "⏎  open here   o  open in a tab ↗   b  open beside ↗   d  details →") {
		t.Errorf("the status bar: %q", bar)
	}
	m, cmd := entered(t, m)
	if cmd == nil || m.opening == nil || m.opening.what != "Opening “token refresh, safely” here" {
		t.Fatalf("Enter: cmd %v, opening %v", cmd != nil, m.opening)
	}
	if !slices.Equal(here.opened, []string{"go " + race.ID, "here " + race.ID}) || len(here.handovers) != 1 {
		t.Fatalf("opened %q, handed over %d times", here.opened, len(here.handovers))
	}
	if h := here.handovers[0]; h.Before != noticesOff+ansi.ResetMode(modeAltScroll) || h.After != ansi.SetMode(modeAltScroll)+noticesOn+titled(5) || here.synced[0] {
		t.Errorf("around the handover: %q, then %q; held %v", h.Before, h.After, here.synced[0])
	}
	for _, key := range []string{"enter", "o", "b"} {
		if _, again := pressCmd(t, m, key); again != nil {
			t.Errorf("%s went ahead while the board's terminal was handed over", key)
		}
	}
	if len(api.acts) != 0 {
		t.Errorf("the board marked it read: %+v; attn attach does", api.acts)
	}

	m, api, here = hostedModel(t, model.TerminalITerm2, 120, 32)
	m, cmd = pressCmd(t, m, "o")
	m = runAll(t, m, cmd)
	if !slices.Equal(here.opened, []string{"enter " + race.ID}) {
		t.Errorf("o opened %q", here.opened)
	}
	if len(api.acts) != 1 || api.acts[0].id != race.ID || api.acts[0].action != model.ActionSeen {
		t.Errorf("acts %+v, want it marked read", api.acts)
	}
	if m.opening != nil || len(m.toasts) != 0 {
		t.Errorf("after o: opening %v, toasts %+v", m.opening, m.toasts)
	}
}

// An attn-hosted agent whose run ended has nothing to show in the board's
// place: Enter hands nothing over and acts as o, which says so; neither
// hint says it opens here.
func TestEnterOnAHostedAgentThatEnded(t *testing.T) {
	f := hostedFixture(t)
	race := &f.Board.Columns[0].Rows[1]
	race.Activity = model.ActivityEnded
	m, _ := apiModel(t, f, 120, 32)
	m = press(t, m, "j")
	here := openerOf(m)
	here.err = terminal.ErrRunEnded
	if bar := ansi.Strip(m.statusBar()); strings.Contains(bar, "open here") || strings.Count(bar, "open in a tab") > 1 {
		t.Errorf("the status bar: %q", bar)
	}
	m, cmd := pressCmd(t, m, "enter")
	m = runAll(t, m, cmd)
	if len(here.handovers) != 0 || !slices.Equal(here.opened, []string{"enter " + race.ID}) {
		t.Errorf("opened %q, handed over %d times; want o's, alone", here.opened, len(here.handovers))
	}
	if got := toastTexts(m); !slices.Equal(got, []string{"“token refresh, safely” has ended: attn's tmux no longer runs it"}) {
		t.Errorf("toasts %q", got)
	}
}

// Back from showing an agent, the board is unchanged with the agent
// selected, its clock updated, earlier toasts gone, and it fetches changes
// at once. An attn attach failure is reported in its last words; a Bubble
// Tea handover failure in its error's.
func TestBackFromTheAgent(t *testing.T) {
	m, _, _ := hostedModel(t, model.TerminalITerm2, 120, 32)
	race := m.board.Columns[0].Rows[1]
	m.addToast(toastOK, "something from before")
	m, _ = entered(t, m)
	later := testNow.Add(10 * time.Minute)
	m.clock = func() time.Time { return later }
	m.fetching = false
	for _, tt := range []struct {
		name  string
		err   error
		toast string
	}{
		{"detached", nil, ""},
		{"refused", &terminal.HandoverError{Said: race.ID + " has ended: its process is gone", Err: errors.New("exit status 1")},
			"Couldn't show “token refresh, safely” here: " + race.ID + " has ended: its process is gone"},
		{"the terminal not handed over", errors.New("bubbletea: error restoring console: bad file descriptor"),
			"Couldn't show “token refresh, safely” here: bubbletea: error restoring console: bad file descriptor"},
	} {
		next, cmd := m.Update(backMsg{agent: race, err: tt.err})
		back := next.(Model)
		if back.opening != nil || !back.now.Equal(later) || cmd == nil || !back.fetching {
			t.Errorf("%s: opening %v, now %s, fetching %v", tt.name, back.opening, back.now, back.fetching)
		}
		if a, ok := back.current(); !ok || a.ID != race.ID {
			t.Errorf("%s: selected %+v, want the agent", tt.name, a)
		}
		var want []string
		if tt.toast != "" {
			want = []string{tt.toast}
		}
		if got := toastTexts(back); !slices.Equal(got, want) {
			t.Errorf("%s: toasts %q, want %q", tt.name, got, want)
		}
	}
	golden(t, "back_refused_80x24", send(t, send(t, m, backMsg{agent: race, err: &terminal.HandoverError{Said: "lost server", Err: errors.New("exit status 1")}}), tea.WindowSizeMsg{Width: 80, Height: 24}))
}

// An agent on a host that ssh didn't reach says so of the host, not how ssh
// reaches it, as ssh's own line does; one here is told as attn attach said.
func TestNotShownNamesTheHost(t *testing.T) {
	h := terminal.NewHandover(t.Context(), []string{"/bin/sh", "-c", `echo "k3y-s3cret@vm.example.invalid: Permission denied (publickey)."; exit 255`})
	h.SetStdin(strings.NewReader(""))
	h.SetStdout(&bytes.Buffer{})
	err := h.Run()
	for host, want := range map[string]string{
		"sb6":           "Couldn't show “tidy” here: ssh can't log in to sb6 by itself: attn host login sb6 asks you",
		model.HostLocal: "Couldn't show “tidy” here: k3y-s3cret@vm.example.invalid: Permission denied (publickey).",
	} {
		if got := notShown(model.Agent{Title: "tidy", Host: host}, err); got != want {
			t.Errorf("on %s: %q, want %q", host, got, want)
		}
	}
}

// placedModel is hostedModel with its agent in place, as the daemon last
// said and where GoTo finds it.
func placedModel(t *testing.T, place model.Place) (Model, *fakeAPI, *fakeOpener) {
	t.Helper()
	f := hostedFixture(t)
	race := &f.Board.Columns[0].Rows[1]
	race.Attached, race.AttachedIn = place != "", place
	m, api := apiModel(t, f, 120, 32)
	openerOf(m).shownIn = place
	return press(t, m, "j"), api, openerOf(m)
}

// Enter goes to an attn-hosted agent where it is: open nowhere, it shows it
// in the board's terminal; in a tab (or another board's split or own tab),
// it goes there as o does, handing nothing over and marking it read; in the
// board's split, it zooms it into the board's terminal, reopening the split
// on it once the board is back. The status bar and palette say what Enter
// does, and offer o only when it does more: a tab, for one open nowhere.
func TestEnterGoesWhereItIs(t *testing.T) {
	for _, tt := range []struct {
		place    model.Place
		bar      string
		rows     []string
		handed   bool
		markRead bool
	}{
		{"", "⏎  open here   o  open in a tab ↗   b  open beside ↗   d  details →", []string{"action Open here ⏎", "action Open in a tab ↗ o", "action Open it beside the board b"}, true, false},
		{model.PlaceTab, "⏎  go to it ↗   b  open beside ↗   d  details →", []string{"action Go to it ↗ ⏎", "action Open it beside the board b"}, false, true},
		{model.PlaceBoard, "⏎  go to it ↗   b  open beside ↗   d  details →", []string{"action Go to it ↗ ⏎", "action Open it beside the board b"}, false, true},
		{model.PlaceSplit, "⏎  zoom   b  open beside ↗   d  details →", []string{"action Zoom ⏎", "action Open it beside the board b"}, true, false},
	} {
		t.Run(cmp.Or(string(tt.place), "nowhere"), func(t *testing.T) {
			m, api, here := placedModel(t, tt.place)
			race := m.board.Columns[0].Rows[1]
			if bar := ansi.Strip(m.statusBar()); !strings.Contains(bar, tt.bar) {
				t.Errorf("the status bar %q, want %q", bar, tt.bar)
			}
			if got := listed(press(t, m, ":"), "ACTIONS"); !slices.Equal(got[:len(tt.rows)], tt.rows) {
				t.Errorf("the palette's actions start %q, want %q", got[:len(tt.rows)], tt.rows)
			}
			m, cmd := entered(t, m)
			want := []string{"go " + race.ID}
			if tt.handed {
				want = append(want, "here "+race.ID)
			}
			if !slices.Equal(here.opened, want) || len(here.handovers) != len(want)-1 || cmd == nil {
				t.Fatalf("opened %q, handed over %d times, cmd %v; want %q", here.opened, len(here.handovers), cmd != nil, want)
			}
			if !tt.handed {
				m = runAll(t, m, cmd)
			}
			if read := len(api.acts) == 1 && api.acts[0].action == model.ActionSeen; read != tt.markRead || len(m.toasts) != 0 {
				t.Errorf("marked read %v (%+v), toasts %q; want %v, none", read, api.acts, toastTexts(m), tt.markRead)
			}
			if !tt.handed && m.opening != nil {
				t.Errorf("gone to it, still opening %v", m.opening)
			}
		})
	}
}

// Back from an agent Enter zoomed out of the board's split, the board
// reopens the split on it, as b does, with the served status line: zooming
// out undoes the zoom. One whose run ended meanwhile (/exit) reopens nothing,
// silently. One b couldn't open says why, as b would. Back from an agent
// shown from nowhere, no split opens; if its attach failed, that is said
// and its split still reopens while it runs.
func TestBackFromAZoom(t *testing.T) {
	denied := fmt.Errorf("iTerm2: %w", terminal.ErrNotPermitted)
	for _, tt := range []struct {
		name     string
		zoomed   bool
		attach   error
		splitErr error
		split    bool
		toasts   []string
	}{
		{"zoomed", true, nil, nil, true, nil},
		{"not zoomed", false, nil, nil, false, nil},
		{"its run ended while zoomed", true, nil, fmt.Errorf("%w: %w", terminal.ErrRunEnded, tmux.ErrNoSession), true, nil},
		{"the split not opened", true, nil, denied, true, []string{"attn attach a-000000000002 opens “token refresh, safely” in a terminal. macOS doesn't let attn control iTerm2: allow it in System Settings › Privacy & Security › Automation, under the terminal attn runs in"}},
		{"its attach failed", true, &terminal.HandoverError{Said: "lost server", Err: errors.New("exit status 1")}, nil, true, []string{"Couldn't show “token refresh, safely” here: lost server"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, _, here := placedModel(t, model.PlaceSplit)
			race := m.board.Columns[0].Rows[1]
			m, _ = entered(t, m)
			here.opened, here.err = nil, tt.splitErr
			next, cmd := m.Update(backMsg{agent: race, err: tt.attach, zoomed: tt.zoomed})
			m = next.(Model)
			if !m.fetching {
				t.Error("back, the board fetches nothing")
			}
			if tt.split && (m.opening == nil || m.opening.what != "Opening “token refresh, safely” beside the board") {
				t.Errorf("back: opening %v, want the split opening", m.opening)
			}
			m = run(t, m, cmd)
			if opened := slices.Equal(here.opened, []string{"split " + race.ID}); opened != tt.split || len(here.opened) > 1 {
				t.Errorf("opened %q; want the split %v", here.opened, tt.split)
			}
			if tt.split && !slices.Equal(here.lines, []model.StatusLine{model.StatusLineOn}) {
				t.Errorf("the split with %q, want on", here.lines)
			}
			if got := toastTexts(m); !slices.Equal(got, tt.toasts) || m.opening != nil {
				t.Errorf("toasts %q, opening %v; want %q, none", got, m.opening, tt.toasts)
			}
		})
	}
}

// Enter on an attn-hosted agent open in a terminal attn can't bring forward
// (another app, over ssh, or a failed attempt) says where it is and why,
// offering a second Enter to bring it here; it hands nothing over and marks
// nothing read. Enter again while that toast shows brings it here without
// asking, and the toast goes; once the toast is gone, Enter asks again.
// Enter on another agent meanwhile doesn't count. While the toast shows, the
// status bar and palette say Enter brings it here.
func TestEnterOffersToBringItHere(t *testing.T) {
	said := "“token refresh, safely” is open in another terminal: go there, or ⏎ again brings it here"
	elsewhere := func(err error) error { return fmt.Errorf("%w: %w", terminal.ErrShownElsewhere, err) }
	for _, tt := range []struct {
		name string
		err  error
		kind toastKind
		text string
	}{
		{"none it can bring to the front", fmt.Errorf("no terminal attn can bring to the front shows it: %w", terminal.ErrShownElsewhere), toastInfo, said},
		{"focusing denied", elsewhere(fmt.Errorf("iTerm2: %w", terminal.ErrNotPermitted)), toastErr,
			said + ". macOS doesn't let attn control that terminal: allow it in System Settings › Privacy & Security › Automation, under the terminal attn runs in"},
		{"in Rex, Remote Control off", elsewhere(fmt.Errorf("Rex: %w", terminal.ErrRemoteControlOff)), toastErr,
			said + ". If Rex shows another tab, turn on Remote Control in Rex's Settings, under Rex Server: Rex switches tabs for attn only with it on"},
		{"in Rex, its app closed", elsewhere(fmt.Errorf("Rex: %w", terminal.ErrAppClosed)), toastErr, said + ". Rex isn't open"},
		{"in Rex, its CLI failing", elsewhere(fmt.Errorf("ask Rex: %w: %w", terminal.ErrFailed, &rex.CLIError{Exit: &procutil.ExitError{Code: 1, Stderr: "Error: boom"}})), toastErr,
			said + ". attn couldn't bring it to the front (rex exited 1)"},
		{"no answer", elsewhere(fmt.Errorf("ask iTerm2: %w: interrupted: %w", terminal.ErrFailed, context.DeadlineExceeded)), toastErr,
			said + ". That terminal didn't answer in time: if macOS asks whether attn may control it, allow it"},
		{"an AppleScript error", elsewhere(fmt.Errorf("ask iTerm2: %w: %w", terminal.ErrFailed,
			&procutil.ExitError{Code: 1, Stderr: "execution error: iTerm2 got an error: Can’t get window 1. (-1728)"})), toastErr,
			said + ". attn couldn't bring it to the front (AppleScript error -1728)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, api, here := placedModel(t, model.PlaceTab)
			race := m.board.Columns[0].Rows[1]
			here.err = tt.err
			m, cmd := entered(t, m)
			if cmd != nil || len(m.toasts) != 1 || m.toasts[0].kind != tt.kind || m.toasts[0].text != tt.text || !m.offered(race) {
				t.Fatalf("cmd %v, toasts %+v\nwant %q, offering Enter", cmd != nil, m.toasts, tt.text)
			}
			if len(here.handovers) != 0 || len(api.acts) != 0 {
				t.Errorf("handed over %d times, acted %+v; want neither", len(here.handovers), api.acts)
			}
			m, cmd = pressCmd(t, m, "enter")
			if cmd == nil || !slices.Equal(here.opened, []string{"go " + race.ID, "here " + race.ID}) || len(m.toasts) != 0 {
				t.Errorf("Enter again: cmd %v, opened %q, toasts %q; want it here, nothing asked, the toast gone", cmd != nil, here.opened, toastTexts(m))
			}
		})
	}

	m, _, here := placedModel(t, model.PlaceTab)
	race := m.board.Columns[0].Rows[1]
	here.err = terminal.ErrShownElsewhere
	m, _ = entered(t, m)
	golden(t, "enter_offers_here_80x24", send(t, m, tea.WindowSizeMsg{Width: 80, Height: 24}))
	if bar := ansi.Strip(m.statusBar()); !strings.Contains(bar, "⏎  bring it here   b  open beside ↗") {
		t.Errorf("the toast showing, the status bar %q", bar)
	}
	// The agent view's needs-you line says so too, as its status bar does.
	if plain, bar := agentViewOf(t, m); !strings.Contains(plain, "▌ ⏎ bring it here") || !strings.Contains(bar, "⏎  bring it here") {
		t.Errorf("the toast showing, the agent's view says\n%s\nits status bar %q", plain, bar)
	}
	if got := listed(press(t, m, ":"), "ACTIONS"); len(got) == 0 || got[0] != "action Bring it here ⏎" {
		t.Errorf("the toast showing, the palette's actions %q", got)
	}
	other := press(t, m, "k")
	if _, cmd := pressCmd(t, other, "enter"); cmd == nil || other.offered(other.board.Columns[0].Rows[0]) {
		t.Error("Enter on another agent: nothing done, or offered")
	}
	if back := press(t, other, "j"); !back.offered(race) {
		t.Error("back on it, the toast showing still: not offered")
	}
	m = send(t, m, tickMsg(testNow.Add(longToastFor)))
	if m.offered(race) || len(m.toasts) != 0 {
		t.Fatalf("the toast gone: offered %v, toasts %q", m.offered(race), toastTexts(m))
	}
	if bar := ansi.Strip(m.statusBar()); !strings.Contains(bar, "⏎  go to it ↗   b  open beside ↗") {
		t.Errorf("the toast gone, the status bar %q", bar)
	}
	if plain, _ := agentViewOf(t, m); !strings.Contains(plain, "▌ ⏎ goes to it ↗") {
		t.Errorf("the toast gone, the agent's view says\n%s", plain)
	}
	if m, _ = pressCmd(t, m, "enter"); m.opening == nil || !strings.HasPrefix(m.opening.what, "Going to") {
		t.Errorf("Enter once the toast has gone: opening %v, want it asking again", m.opening)
	}
}

// agentViewOf is the view d opens for m's agent, as text, and its status
// bar.
func agentViewOf(t *testing.T, m Model) (plain, bar string) {
	t.Helper()
	v, cmd := pressCmd(t, m, "d")
	v = settle(t, v, cmd)
	return ansi.Strip(v.View().Content), ansi.Strip(v.statusBar())
}

// o, b and u on an agent a toast offers to bring here withdraw the offer as
// they start moving it, so Enter looks again: after b, Enter zooms the split
// instead of handing it over unzoomed and closing the split for good; after
// o, Enter goes to the new tab; u restores an agent whose run ended. Keys
// that move nothing keep the offer: s; b or o where the terminal opens no
// split or tab; u with no resume; a key pressed while another is in flight.
func TestOpeningKeysTakeTheOfferAway(t *testing.T) {
	offered := func(t *testing.T) (Model, *fakeOpener, model.Agent) {
		t.Helper()
		m, _, here := placedModel(t, model.PlaceTab)
		here.err = terminal.ErrShownElsewhere
		m, _ = entered(t, m)
		race := m.board.Columns[0].Rows[1]
		if !m.offered(race) {
			t.Fatalf("Enter: toasts %q, want the offer", toastTexts(m))
		}
		return m, here, race
	}
	for _, tt := range []struct {
		key, asks string
		then      model.Place // where Enter finds the agent after the key
	}{
		{"b", "split", model.PlaceSplit},
		{"o", "enter", model.PlaceTab},
	} {
		t.Run(tt.key, func(t *testing.T) {
			m, here, race := offered(t)
			here.err, here.shownIn = nil, tt.then
			m, cmd := pressCmd(t, m, tt.key)
			if m = runAll(t, m, cmd); m.offered(race) || len(m.toasts) != 0 {
				t.Errorf("after %s: offered %v, toasts %q; want the offer gone", tt.key, m.offered(race), toastTexts(m))
			}
			m, _ = entered(t, m)
			want := []string{"go " + race.ID, tt.asks + " " + race.ID, "go " + race.ID}
			if tt.then == model.PlaceSplit {
				want = append(want, "here "+race.ID) // zoomed: GoTo found it in the split
			}
			if !slices.Equal(here.opened, want) {
				t.Errorf("asked %q, want %q", here.opened, want)
			}
		})
	}

	// ended is m with its offered agent's run ended, per the next poll, the
	// toast still showing; u restores it.
	ended := func(m Model) Model {
		a := &m.board.Columns[0].Rows[1]
		a.Activity, a.Actions = model.ActivityEnded, append(slices.Clone(a.Actions), model.ActionResume)
		return m
	}
	t.Run("u", func(t *testing.T) {
		m, _, race := offered(t)
		if m, _ = pressCmd(t, ended(m), "u"); m.offered(race) || m.opening == nil {
			t.Errorf("u: offered %v, opening %v; want it bringing it back, the offer gone", m.offered(race), m.opening)
		}
	})

	noTabs := func(_ *Model, here *fakeOpener) { here.app = model.TerminalApple }
	for _, tt := range []struct {
		name, key string
		cant      func(m *Model, here *fakeOpener) // what keeps the key from moving it
		asks      string                           // what the key asks of the board's terminal
	}{
		{"s, whose shell moves no agent", "s", func(*Model, *fakeOpener) {}, "shell"},
		{"b, the board's terminal not splitting", "b", noTabs, ""},
		{"o, the board's terminal opening no tab for one open nowhere", "o", func(m *Model, here *fakeOpener) {
			noTabs(m, here)
			m.board.Columns[0].Rows[1].Attached = false // per the next poll, the toast still showing
		}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, here, race := offered(t)
			here.err = nil
			tt.cant(&m, here)
			m, cmd := pressCmd(t, m, tt.key)
			if cmd != nil {
				m = runAll(t, m, cmd)
			}
			if !m.offered(race) {
				t.Fatalf("after %s: toasts %q; want the offer kept", tt.key, toastTexts(m))
			}
			want := []string{"go " + race.ID}
			if tt.asks != "" {
				want = append(want, tt.asks+" "+race.ID)
			}
			if _, cmd := pressCmd(t, m, "enter"); cmd == nil || !slices.Equal(here.opened, append(want, "here "+race.ID)) {
				t.Errorf("Enter after %s: cmd %v, asked %q; want it brought here, nothing asked first", tt.key, cmd != nil, here.opened)
			}
		})
	}

	t.Run("u, the daemon serving no resume", func(t *testing.T) {
		m, _, race := offered(t)
		m = ended(m)
		m.actions = slices.DeleteFunc(slices.Clone(m.actions), func(act model.Action) bool { return act.Name == model.ActionResume })
		if m, cmd := pressCmd(t, m, "u"); cmd != nil || m.opening != nil || !m.offered(race) {
			t.Errorf("u: cmd %v, opening %v, offered %v; want nothing done, the offer kept", cmd != nil, m.opening, m.offered(race))
		}
	})

	t.Run("while another is in flight", func(t *testing.T) {
		m, _, race := offered(t)
		if m, _ = pressCmd(t, press(t, m, "k"), "o"); m.opening == nil {
			t.Fatal("o on another agent: nothing in flight")
		}
		if m, cmd := pressCmd(t, press(t, m, "j"), "b"); cmd != nil || !m.offered(race) {
			t.Errorf("b while o is in flight: cmd %v, offered %v; want nothing done, the offer kept", cmd != nil, m.offered(race))
		}
	})
}

// The board with an attn-hosted agent selected, at each checked size: the
// status bar has Enter opening a tab, then b beside the board, as far as
// they fit.
func TestHostedBoardGolden(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {120, 32}, {160, 40}, {200, 50}} {
		m, _, _ := hostedModel(t, model.TerminalITerm2, size[0], size[1])
		golden(t, fmt.Sprintf("hosted_selected_%dx%d", size[0], size[1]), m)
	}
}

// From a board in a terminal attn doesn't script (tmux, Terminal.app, VS
// Code, or unknown), Enter still shows an attn-hosted agent in the board's
// place, while o opens nothing, marks nothing read, and gives the attn
// attach command (left out of the status bar, since Enter does more). From
// a board in a pane of attn's own tmux, which shows no agent in its place,
// Enter acts as o, and its hint says so.
func TestEnterOnAHostedAgentFromABoardInTmux(t *testing.T) {
	for _, app := range []model.Terminal{model.TerminalTmux, model.TerminalApple, ""} {
		m, api, here := hostedModel(t, app, 120, 32)
		if hint := ansi.Strip(m.statusBar()); !strings.Contains(hint, "⏎  open here   d  details →") {
			t.Errorf("%q: the status bar %q", app, hint)
		}
		if _, cmd := entered(t, m); cmd == nil || !slices.Equal(here.opened, []string{"go a-000000000002", "here a-000000000002"}) {
			t.Errorf("%q: Enter showed it in the board's place: %v, %q", app, cmd != nil, here.opened)
		}
		here.opened = nil
		m, cmd := pressCmd(t, m, "o")
		if cmd != nil || m.opening != nil {
			t.Errorf("%q: o went to a tab: cmd %v, opening %v", app, cmd != nil, m.opening)
		}
		want := "attn attach " + m.board.Columns[0].Rows[1].ID + " opens “token refresh, safely” in a terminal: it runs in attn's tmux"
		if len(m.toasts) != 1 || m.toasts[0].kind != toastInfo || m.toasts[0].text != want {
			t.Errorf("%q: toasts %+v, want %q", app, m.toasts, want)
		}
		if len(here.opened) != 0 || len(api.acts) != 0 {
			t.Errorf("%q: opened %q, acted %+v; want neither", app, here.opened, api.acts)
		}
		if app == model.TerminalTmux {
			golden(t, "enter_hosted_120x32", send(t, m, tea.WindowSizeMsg{Width: 120, Height: 32}))
		}
	}
	m, _, here := hostedModel(t, model.TerminalTmux, 120, 32)
	here.inAttnTmux = true
	if hint := ansi.Strip(m.statusBar()); !strings.Contains(hint, "⏎  how to open it   d  details →") {
		t.Errorf("in attn's tmux: the status bar %q", hint)
	}
	if m, cmd := pressCmd(t, m, "enter"); cmd != nil || len(here.opened) != 0 || len(m.toasts) != 1 || !strings.HasPrefix(m.toasts[0].text, "attn attach ") {
		t.Errorf("in attn's tmux: Enter %v, opened %q, toasts %+v; want o's toast", cmd != nil, here.opened, m.toasts)
	}
}

// When attn couldn't open a tab or split, or Enter couldn't find the agent,
// a toast says why in the board's own words after the manual command, whole
// on its line; nothing is handed over and the agent stays unread. An agent
// b put in (or found in) the split that attn couldn't bring forward is said
// to be there, with no command, which would pull it out of the split.
func TestOpenFallbacks(t *testing.T) {
	denied := fmt.Errorf("iTerm2: %w: %w", terminal.ErrNotPermitted,
		&procutil.ExitError{Code: 1, Stderr: "execution error: Not authorized to send Apple events to iTerm2. (-1743)"})
	scriptErr := fmt.Errorf("ask iTerm2: %w: %w", terminal.ErrFailed,
		&procutil.ExitError{Code: 1, Stderr: "execution error: iTerm2 got an error: Can’t get window 1. (-1728)"})
	stuck := fmt.Errorf("find the terminals showing it: %w: list the terminals showing run r-0123456789ab: interrupted: %w", terminal.ErrTmuxStuck, context.DeadlineExceeded)
	notFocused := func(err error) error { return fmt.Errorf("%w: %w", terminal.ErrShownNotFocused, err) }
	inSplit := "“token refresh, safely” is in the split beside the board, but attn couldn't bring it to the front: "
	attach := "attn attach a-000000000002 opens “token refresh, safely” in a terminal"
	shell := "attn shell a-000000000002 opens a shell in the folder of “token refresh, safely”"
	allow := ". macOS doesn't let attn control iTerm2: allow it in System Settings › Privacy & Security › Automation, under the terminal attn runs in"
	asks := map[string]string{"enter": "go", "o": "enter", "b": "split", "s": "shell"} // what each key asks of the board's terminal
	for _, tt := range []struct {
		name string
		key  string
		err  error
		kind toastKind
		text string
	}{
		{"o, scripting denied", "o", denied, toastErr, attach + allow},
		{"b, scripting denied", "b", denied, toastErr, attach + allow},
		{"s, scripting denied", "s", denied, toastErr, shell + allow},
		{"o, its run ended", "o", fmt.Errorf("%w: no server", terminal.ErrRunEnded), toastInfo, "“token refresh, safely” has ended: attn's tmux no longer runs it"},
		{"o, attn's path", "o", fmt.Errorf("%w: %q", terminal.ErrPath, "/My Tools/attn"), toastErr,
			attach + ": attn's own path has a space or a character a terminal's command line would change, so it can't open a tab"},
		{"s, attn's path", "s", fmt.Errorf("%w: %q", terminal.ErrPath, "/My Tools/attn"), toastErr,
			shell + ": attn's own path has a space or a character a terminal's command line would change, so it can't open a split"},
		{"b, the board's window not found", "b", fmt.Errorf("iTerm2: %w", terminal.ErrNotFound), toastErr,
			attach + ": attn couldn't find its own window in iTerm2 to open a split in"},
		{"o, no answer", "o", context.DeadlineExceeded, toastErr, attach + ": nothing answered in 5s, so attn stopped. If macOS asks whether attn may control iTerm2, allow it, then try again"},
		{"o, attn's tmux stuck", "o", stuck, toastErr, attach + ": attn's tmux didn't answer, so attn stopped. Try again in a moment"},
		{"s, its folder gone", "s", terminal.ErrNoFolder, toastInfo, "“token refresh, safely”'s folder is gone: there is no shell to open in /Users/test/projects/atlas"},
		{"o, an AppleScript error", "o", scriptErr, toastErr, "Couldn't open a tab in iTerm2 (AppleScript error -1728): " + attach},
		{"b, something else", "b", fmt.Errorf("find the terminals showing it: %w", errors.New("tmux: protocol version mismatch")), toastErr,
			"Couldn't open a split in iTerm2: " + attach},
		{"b, in the split, scripting denied", "b", notFocused(denied), toastErr, inSplit + allow[2:]},
		{"b, in the split, no answer", "b", notFocused(fmt.Errorf("ask iTerm2: %w: interrupted: %w", terminal.ErrFailed, context.DeadlineExceeded)), toastErr,
			inSplit + "iTerm2 didn't answer in time. If macOS asks whether attn may control iTerm2, allow it, then try again"},
		{"b, in the split, an AppleScript error", "b", notFocused(scriptErr), toastErr, inSplit + "AppleScript error -1728"},
		{"b, in the split, something else", "b", notFocused(errors.New("iTerm2 answered \"what\"")), toastErr, inSplit + "iTerm2 didn't do it"},
		{"Enter, attn's tmux stuck", "enter", stuck, toastErr, attach + ": attn's tmux didn't answer, so attn stopped. Try again in a moment"},
		{"Enter, its run ended", "enter", fmt.Errorf("%w: %w", terminal.ErrRunEnded, tmux.ErrNoSession), toastInfo, "“token refresh, safely” has ended: attn's tmux no longer runs it"},
		{"Enter, no answer", "enter", context.DeadlineExceeded, toastErr, attach + ": nothing answered in 5s, so attn stopped. If macOS asks whether attn may control iTerm2, allow it, then try again"},
		{"o, in Rex, Remote Control off", "o", fmt.Errorf("Rex: %w", terminal.ErrRemoteControlOff), toastErr,
			"“token refresh, safely” is in front in its Rex session. If Rex shows another tab, turn on Remote Control in Rex's Settings, under Rex Server: Rex switches tabs for attn only with it on"},
		{"o, in Rex, its app closed", "o", fmt.Errorf("Rex: %w", terminal.ErrAppClosed), toastErr, "Rex isn't open: “token refresh, safely” is in front in its Rex session"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, api, here := hostedModel(t, model.TerminalITerm2, 120, 32)
			here.err = tt.err
			m = runAll(t, m, cmdOf(t, m, tt.key)) // run what the failure brings too, so a mark-read would reach api
			if len(m.toasts) != 1 || m.toasts[0].kind != tt.kind || m.toasts[0].text != tt.text {
				t.Errorf("toasts %+v\nwant %q", m.toasts, tt.text)
			}
			if len(api.acts) != 0 || m.opening != nil {
				t.Errorf("acted %+v, opening %v", api.acts, m.opening)
			}
			if want := []string{asks[tt.key] + " a-000000000002"}; !slices.Equal(here.opened, want) || len(here.handovers) != 0 {
				t.Errorf("asked %q, handed over %d times; want %q alone", here.opened, len(here.handovers), want)
			}
		})
	}
	// Rex, reached through its CLI, has macOS ask nothing; each CLI call ends
	// before Enter's 5s, so no time is given; and an unknown failure gives the
	// CLI's exit status.
	m, _, here := hostedModel(t, model.TerminalRex, 120, 32)
	here.err = context.DeadlineExceeded
	if m = runAll(t, m, cmdOf(t, m, "o")); len(m.toasts) != 1 || m.toasts[0].text != attach+": nothing answered in time, so attn stopped" {
		t.Errorf("o in Rex, no answer: toasts %+v", m.toasts)
	}
	m, _, here = hostedModel(t, model.TerminalRex, 120, 32)
	here.err = fmt.Errorf("ask Rex: %w: %w", terminal.ErrFailed, &rex.CLIError{Exit: &procutil.ExitError{Code: 2, Stderr: "Error: unknown flag"}})
	if m = runAll(t, m, cmdOf(t, m, "o")); len(m.toasts) != 1 || m.toasts[0].text != "Couldn't open a tab in Rex (rex exited 2): "+attach {
		t.Errorf("o in Rex, its CLI failing: toasts %+v", m.toasts)
	}
	m, _, here = hostedModel(t, model.TerminalITerm2, 120, 32)
	here.err = denied
	golden(t, "enter_hosted_not_permitted_120x32", run(t, m, cmdOf(t, m, "o")))
	m, _, here = hostedModel(t, model.TerminalITerm2, 120, 32)
	here.err = notFocused(denied)
	golden(t, "split_not_focused_120x32", run(t, m, cmdOf(t, m, "b")))

	// An unknown folder doesn't count as a deleted one.
	unknown := m.board.Columns[0].Rows[1]
	unknown.Cwd = ""
	if kind, text := m.openFallback(unknown, terminal.Shell, true, terminal.ErrNoFolder); kind != toastInfo || text != "attn doesn't know the folder of “token refresh, safely”: there is no shell to open" {
		t.Errorf("its folder unknown: %v %q", kind, text)
	}
}

// A slow o, b or s says so: after openSlow, a toast says what it does and
// stays, not fading, until it ends. An Enter, o, b or s pressed meanwhile
// does nothing, and the toast says so rather than ignoring the key. When it
// ends the toast goes; the next toast reports the outcome. A timer due for
// one that already ended says nothing.
func TestOpeningSaysItIsUnderWay(t *testing.T) {
	m, _, here := hostedModel(t, model.TerminalITerm2, 120, 32)
	id := m.board.Columns[0].Rows[1].ID
	m, cmd := pressCmd(t, m, "o")
	open, due := opens(t, cmd)
	if due.d != openSlow || len(m.toasts) != 0 {
		t.Fatalf("a toast due after %s, toasts %+v; want one after %s, none yet", due.d, m.toasts, openSlow)
	}
	m = send(t, m, due.msg)
	if want := []toast{{text: "Going to “token refresh, safely”…", kind: toastInfo, at: testNow, held: true}}; !slices.Equal(m.toasts, want) {
		t.Errorf("once slow: toasts %+v, want %+v", m.toasts, want)
	}
	golden(t, "enter_opening_120x32", m)
	still := toast{text: "Still going to “token refresh, safely”: one at a time, so that did nothing", kind: toastInfo, at: testNow, held: true}
	for _, key := range []string{"enter", "o", "b", "s"} {
		var again tea.Cmd
		if m, again = pressCmd(t, m, key); again != nil || !slices.Equal(m.toasts, []toast{still}) {
			t.Errorf("%s meanwhile: cmd %v, toasts %+v; want nothing done, and said", key, again != nil, m.toasts)
		}
	}
	if m = send(t, m, tickMsg(testNow.Add(time.Minute))); len(m.toasts) != 1 {
		t.Errorf("a minute on: toasts %+v; want it still there", m.toasts)
	}
	m = send(t, m, open())
	if m.opening != nil || len(m.toasts) != 0 || !slices.Equal(here.opened, []string{"enter " + id}) {
		t.Errorf("once done: opening %v, toasts %+v, opened %q", m.opening, m.toasts, here.opened)
	}
	if m = send(t, m, due.msg); len(m.toasts) != 0 {
		t.Errorf("a timer due for an o that ended: toasts %+v", m.toasts)
	}

	// The next one has its own timer, and says what it does.
	for key, text := range map[string]string{
		"b": "Opening “token refresh, safely” beside the board…",
		"s": "Opening a shell in the folder of “token refresh, safely”…",
	} {
		next, cmd := pressCmd(t, m, key)
		_, due2 := opens(t, cmd)
		if next = send(t, next, due2.msg); due2.msg == due.msg || len(next.toasts) != 1 || next.toasts[0].text != text {
			t.Errorf("%s: due %+v, toasts %+v; want %q", key, due2.msg, next.toasts, text)
		}
	}
}

// opens splits the command an Enter, b or s brings into its two parts:
// what opens, and the timer that later says it's under way.
func opens(t *testing.T, cmd tea.Cmd) (tea.Cmd, timedMsg) {
	t.Helper()
	if cmd == nil {
		t.Fatal("no command")
	}
	batch, ok := cmd().(tea.BatchMsg)
	if !ok || len(batch) != 2 {
		t.Fatalf("brought %T, want an opening and its timer", batch)
	}
	due, ok := batch[1]().(timedMsg)
	if !ok {
		t.Fatal("no timer")
	}
	return batch[0], due
}

// An o, b or s gets openBudget in total: an unresponsive terminal app or
// attn tmux is cut off then, and the toast gives the manual command, then
// why, noting macOS may be asking whether attn may control the app. Time is
// synctest's.
func TestOpeningTimesOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, api, here := hostedModel(t, model.TerminalITerm2, 120, 32)
		here.hangs = true
		why := ": nothing answered in 5s, so attn stopped. If macOS asks whether attn may control iTerm2, allow it, then try again"
		for key, command := range map[string]string{
			"o": "attn attach a-000000000002 opens “token refresh, safely” in a terminal",
			"b": "attn attach a-000000000002 opens “token refresh, safely” in a terminal",
			"s": "attn shell a-000000000002 opens a shell in the folder of “token refresh, safely”",
		} {
			start := time.Now()
			next := run(t, m, cmdOf(t, m, key))
			if took := time.Since(start); took != openBudget {
				t.Errorf("%s took %s, want %s", key, took, openBudget)
			}
			if len(next.toasts) != 1 || next.toasts[0].kind != toastErr || next.toasts[0].text != command+why || next.opening != nil {
				t.Errorf("%s: toasts %+v, opening %v\nwant %q", key, next.toasts, next.opening, command+why)
			}
			if key == "o" {
				golden(t, "enter_hosted_timed_out_80x24", send(t, next, tea.WindowSizeMsg{Width: 80, Height: 24}))
			}
		}
		if len(api.acts) != 0 {
			t.Errorf("marked read: %+v", api.acts)
		}
	})
}

// An o, b or s ends at openBudget even when what it runs ignores its context
// (a stat on a hung network mount, a command whose output a stopped tmux
// holds open): the toast says it ran out of time and the next proceeds,
// while the stuck one finishes ignored. Time is synctest's.
func TestOpeningEndsWhateverItRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _, here := hostedModel(t, model.TerminalITerm2, 120, 32)
		stuck := make(chan struct{})
		here.stuck = stuck
		start := time.Now()
		m = run(t, m, cmdOf(t, m, "s"))
		want := "attn shell a-000000000002 opens a shell in the folder of “token refresh, safely”: nothing answered in 5s, so attn stopped. If macOS asks whether attn may control iTerm2, allow it, then try again"
		if took := time.Since(start); took != openBudget || m.opening != nil || len(m.toasts) != 1 || m.toasts[0].text != want {
			t.Errorf("took %s, opening %v, toasts %+v\nwant %s, none, %q", took, m.opening, m.toasts, openBudget, want)
		}
		next, cmd := pressCmd(t, m, "o")
		close(stuck)
		synctest.Wait() // the stuck one ends, ignored
		if cmd == nil || next.opening == nil {
			t.Fatalf("the next o: cmd %v, opening %v; want it to go ahead", cmd != nil, next.opening)
		}
		if next = run(t, next, cmd); next.opening != nil || len(here.opened) != 2 {
			t.Errorf("the next o: opening %v, opened %q", next.opening, here.opened)
		}
	})
}

// The under-way toast for an Enter, b or s stays as other toasts come:
// past maxToasts, the oldest of the others goes. An earlier copy of the
// board still shows what it showed.
func TestHeldToastOutlastsOthers(t *testing.T) {
	m := boardModel(t, cardFixture(t), 120, 32)
	m.holdToast("Going to “x”…")
	m.addToast(toastInfo, "first")
	m.addToast(toastInfo, "second")
	before := m
	m.addToast(toastInfo, "third")
	if got := toastTexts(m); !slices.Equal(got, []string{"Going to “x”…", "second", "third"}) {
		t.Errorf("toasts %q", got)
	}
	if got := toastTexts(before); !slices.Equal(got, []string{"Going to “x”…", "first", "second"}) {
		t.Errorf("the copy from before: toasts %q", got)
	}
}

// toastTexts is what m's toasts say, oldest first.
func toastTexts(m Model) []string {
	texts := make([]string, len(m.toasts))
	for i, t := range m.toasts {
		texts[i] = t.text
	}
	return texts
}

// b opens an attn-hosted agent beside the board, and s a shell in any
// agent's folder there (ended or adopted too), each by id alone; b on an
// agent attn didn't start, or an ended one, says why not, and from a
// terminal that doesn't split, both give the command. Neither marks the
// agent read; attn attach does when it shows it.
func TestSplitAndShellKeys(t *testing.T) {
	m, api, here := hostedModel(t, model.TerminalGhostty, 120, 32)
	race, digest, flaky := m.board.Columns[0].Rows[1], m.board.Columns[0].Rows[0], m.board.Columns[3].Rows[1]
	for _, step := range []struct {
		moves []string
		key   string
	}{
		{nil, "b"},                          // the hosted agent, beside the board
		{nil, "s"},                          // a shell in its folder
		{[]string{"k"}, "s"},                // an agent in iTerm2
		{[]string{"l", "l", "l", "j"}, "s"}, // one whose process ended
	} {
		m = press(t, m, step.moves...)
		m = run(t, m, cmdOf(t, m, step.key))
	}
	want := []string{"split " + race.ID, "shell " + race.ID, "shell " + digest.ID, "shell " + flaky.ID}
	if !slices.Equal(here.opened, want) || len(m.toasts) != 0 || len(api.acts) != 0 {
		t.Errorf("opened %q, toasts %+v, acts %+v; want %q", here.opened, m.toasts, api.acts, want)
	}

	for _, tt := range []struct {
		name string
		keys []string
		text string
	}{
		{"b on an agent attn didn't start", []string{"k"}, "Only the agents attn started open beside the board: “M5 weekly digest” is in iTerm2, on ttys001, in curio"},
		{"b on an agent that ended", []string{"l", "l", "l", "j"}, "“flaky test hunt” has ended: there is nothing to open beside the board"},
	} {
		m, _, here := hostedModel(t, model.TerminalITerm2, 120, 32)
		m, cmd := pressCmd(t, press(t, m, tt.keys...), "b")
		if cmd != nil || len(here.opened) != 0 || len(m.toasts) != 1 || m.toasts[0].text != tt.text {
			t.Errorf("%s: cmd %v, opened %q, toasts %+v; want %q", tt.name, cmd != nil, here.opened, m.toasts, tt.text)
		}
	}

	m, _, here = hostedModel(t, model.TerminalTmux, 120, 32)
	for key, text := range map[string]string{
		"b": "attn attach a-000000000002 opens “token refresh, safely” in a terminal: attn can't split panes in tmux",
		"s": "attn shell a-000000000002 opens a shell in the folder of “token refresh, safely”: attn can't split panes in tmux",
	} {
		next, cmd := pressCmd(t, m, key)
		if cmd != nil || len(here.opened) != 0 || len(next.toasts) != 1 || next.toasts[0].text != text {
			t.Errorf("%s from a board in tmux: cmd %v, toasts %+v; want %q", key, cmd != nil, next.toasts, text)
		}
	}
}

// b and s act on the agent in its view, on any tab, as on the board; an
// attn-hosted agent's view says in its needs-you line that b opens it beside
// the board, and its status bar has o and b after Enter and Esc.
func TestSplitFromTheAgentView(t *testing.T) {
	m, _ := openModel(t, hostedFixture(t), 120, 32, 0, 1)
	race := m.board.Columns[0].Rows[1]
	plain := ansi.Strip(m.View().Content)
	for _, want := range []string{"▌ b opens it beside the board ↗", "⏎  open here   o  open in a tab ↗   esc  board ←   b  open beside ↗"} {
		if !strings.Contains(plain, want) {
			t.Errorf("the view lacks %q", want)
		}
	}
	m = run(t, m, cmdOf(t, m, "b"))
	m = run(t, press(t, m, "2"), cmdOf(t, press(t, m, "2"), "s"))
	if here := openerOf(m); !slices.Equal(here.opened, []string{"split " + race.ID, "shell " + race.ID}) {
		t.Errorf("opened %q", here.opened)
	}
}

// An attn-hosted agent's view says it runs in attn's tmux and how to open
// it: in its header, in its needs-you line (b, beside the board), and where
// it runs.
func TestHostedAgentViewGolden(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {120, 32}, {160, 40}, {200, 50}} {
		w, h := size[0], size[1]
		t.Run(fmt.Sprintf("%dx%d", w, h), func(t *testing.T) {
			m, _ := openModel(t, hostedFixture(t), w, h, 0, 1)
			golden(t, fmt.Sprintf("agent_hosted_%dx%d", w, h), m)
		})
	}
	m, _ := openModel(t, hostedFixture(t), 200, 50, 0, 1)
	plain := ansi.Strip(m.View().Content)
	id := m.board.Columns[0].Rows[1].ID
	for _, want := range []string{
		"attn's tmux ttys010",
		"▌ b opens it beside the board ↗",
		"terminal  attn's tmux ttys010",
		"attach    attn attach " + id,
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("the view lacks %q", want)
		}
	}
	// From a board that can't split, the needs-you line names Enter, which
	// shows it in the board's place; from one that can't do that either, the
	// command.
	openerOf(m).app = model.TerminalTmux
	if plain := ansi.Strip(m.View().Content); !strings.Contains(plain, "▌ ⏎ opens it here") {
		t.Error("from a board in tmux, the view doesn't name Enter")
	}
	openerOf(m).inAttnTmux = true
	if plain := ansi.Strip(m.View().Content); !strings.Contains(plain, "▌ attn attach "+id+" opens it") {
		t.Error("from a board in attn's tmux, the view doesn't name attn attach")
	}
}

// For an attn-hosted agent, the palette offers opening it here, in a tab,
// beside the board, and a shell there, with their keys; for one attn didn't
// start, opening it goes to its tab, there's no separate tab row, beside is
// dimmed with why, and the shell isn't. Running a row does what its key
// does.
func TestPaletteOpensBeside(t *testing.T) {
	m, _, here := hostedModel(t, model.TerminalITerm2, 120, 32)
	got := listed(press(t, m, ":"), "ACTIONS")
	if want := []string{"action Open here ⏎", "action Open in a tab ↗ o", "action Open it beside the board b", "action Shell beside the board s"}; !slices.Equal(got[:4], want) {
		t.Errorf("a hosted agent's actions start %q, want %q", got[:4], want)
	}
	m = runPalette(t, m, "open beside")
	if len(here.opened) != 1 || !strings.HasPrefix(here.opened[0], "split ") {
		t.Errorf("ran %q", here.opened)
	}
	m = runPalette(t, m, "open in a tab")
	if len(here.opened) != 2 || !strings.HasPrefix(here.opened[1], "enter ") {
		t.Errorf("ran %q", here.opened)
	}
	adopted := press(t, m, "k", ":")
	got = listed(adopted, "ACTIONS")
	if !slices.Contains(got, "action Open it beside the board (only for agents attn started)") || !slices.Contains(got, "action Shell beside the board s") ||
		got[0] != "action Go to its iTerm2 tab ↗ ⏎" || slices.ContainsFunc(got, func(row string) bool { return strings.HasSuffix(row, " o") }) {
		t.Errorf("an adopted agent's actions: %q", got)
	}
}

// noViewers is attn's tmux showing no run anywhere.
type noViewers struct{}

func (noViewers) Viewers(context.Context, string) ([]tmux.Viewer, error) { return nil, nil }
func (noViewers) Clients(context.Context) ([]tmux.Viewer, error)         { return nil, nil }
func (noViewers) Title(context.Context, string) (string, error)          { return "", nil }
func (noViewers) Move(context.Context, tmux.Viewer, string, model.StatusLine, model.View) error {
	return nil
}

// The board's terminal is where it runs, as where reports for the board's
// process: in iTerm2, Ghostty and Rex it shows agents in the board's place
// and opens tabs and splits running attn's path with ATTN_HOME's home, and
// finds terminals showing a run through attn's tmux, placed by where; in
// Rex, and only there, it knows its own pane from the environment. A board
// attn can't place opens no tabs or splits but shows agents in its place; one
// in a pane of attn's own tmux the reverse; one with no attn path neither;
// each still finds and focuses a terminal showing a run.
func TestHere(t *testing.T) {
	apps := []model.Terminal{model.TerminalRex, model.TerminalKitty, model.TerminalWezTerm}
	board := locate.Place{App: model.TerminalKitty, TTY: "/dev/ttys001"}
	if terminal.Scriptable {
		apps = append(apps, model.TerminalITerm2, model.TerminalGhostty)
		board.App = model.TerminalGhostty
	}
	var asked []int
	where := func(pid int) (locate.Place, error) {
		asked = append(asked, pid)
		return board, nil
	}
	const session, block = "session:01a19caf-0000-7000-8000-00000000000a", "block:01a19caf-0000-7000-8000-00000000000b"
	env := map[string]string{"REX_SESSION": session, "REX_BLOCK": block}
	getenv := func(name string) string { return env[name] }
	shells := locate.Shells{Proc: func(int) (platform.Proc, error) { return platform.Proc{}, platform.ErrNoProcess }}
	h := Here("/Users/test/projects/attn/bin/attn", "/var/folders/T/attn1/h", noViewers{}, where, shells, false, getenv)
	if !h.CanOpen() || !h.InPlace() || h.Place != board || h.Attn != "/Users/test/projects/attn/bin/attn" || h.Home != "/var/folders/T/attn1/h" ||
		h.Tmux != (noViewers{}) || h.Shells.Proc == nil || h.Pane != "" {
		t.Errorf("Here = %+v", h)
	}
	inRex := func(int) (locate.Place, error) { return locate.Place{App: model.TerminalRex, TTY: "/dev/ttys006"}, nil }
	if r := Here("/a/attn", "", noViewers{}, inRex, shells, false, getenv); !r.CanOpen() || r.Pane != session+"/"+block {
		t.Errorf("a board in Rex: opens tabs %v, its pane %q", r.CanOpen(), r.Pane)
	}
	for _, app := range apps {
		if _, ok := h.Open[app]; !ok {
			t.Errorf("opens nothing in %s", app)
		}
		if _, ok := h.Focus[app]; !ok {
			t.Errorf("focuses nothing in %s", app)
		}
	}
	if _, err := h.Locate(4242); err != nil || !slices.Equal(asked, []int{os.Getpid(), 4242}) {
		t.Errorf("asked where %v ran: %v", asked, err)
	}
	unplaced := func(int) (locate.Place, error) { return locate.Place{}, errors.New("sysctl: no such process") }
	for _, tt := range []struct {
		name           string
		h              *terminal.Here
		opens, inPlace bool
	}{
		{"a board whose attn has no path", Here("", "", noViewers{}, where, locate.Shells{}, false, getenv), false, false},
		{"a board attn can't place", Here("/a/attn", "", noViewers{}, unplaced, locate.Shells{}, false, getenv), false, true},
		{"a board in attn's own tmux", Here("/a/attn", "", noViewers{}, where, locate.Shells{}, true, getenv), true, false},
	} {
		if tt.h.CanOpen() != tt.opens || tt.h.InPlace() != tt.inPlace {
			t.Errorf("%s: opens tabs %v, shows agents in its place %v; want %v, %v", tt.name, tt.h.CanOpen(), tt.h.InPlace(), tt.opens, tt.inPlace)
		}
		if _, ok := tt.h.Focus[model.TerminalRex]; !ok || tt.h.Tmux != (noViewers{}) || tt.h.Locate == nil {
			t.Errorf("%s can't find and focus a terminal showing a run: %+v", tt.name, tt.h)
		}
	}
}

// atPromptFixture is hostedFixture with "token refresh, safely" waiting at
// its prompt, turn done.
func atPromptFixture(t *testing.T) fixture {
	t.Helper()
	f := hostedFixture(t)
	race := &f.Board.Columns[0].Rows[1]
	race.Because, race.Detail, race.Pending = model.BecauseTurnDone, "turn done", nil
	race.Display = model.DisplayFor(model.StateNeedsYou, model.BecauseTurnDone)
	return f
}

// openElsewhereModel is the at-prompt fixture's board at w×h with a
// terminal showing the selected hosted agent, edited by edit.
func openElsewhereModel(t *testing.T, w, h int, edit func(*model.Agent)) (Model, *fakeAPI, *fakeOpener) {
	t.Helper()
	f := atPromptFixture(t)
	race := &f.Board.Columns[0].Rows[1]
	race.Attached = true
	if edit != nil {
		edit(race)
	}
	m, api := apiModel(t, f, w, h)
	return press(t, m, "j"), api, openerOf(m)
}

// An agent a terminal shows is open there, its one place: the status bar
// says what Enter does whatever the agent is doing (goes to it, or zooms the
// board's split) and offers no o, which would do the same. From a board that
// shows no agent in its place, Enter goes there as o does, the split too.
func TestStatusBarOfAnAgentOpenElsewhere(t *testing.T) {
	for _, tt := range []struct {
		name       string
		edit       func(*model.Agent)
		inAttnTmux bool
		bar        string
	}{
		{name: "at its prompt"},
		{name: "working", edit: func(a *model.Agent) { a.Activity, a.Because = model.ActivityRunning, "" }},
		{name: "asking", edit: func(a *model.Agent) {
			a.Because, a.Pending = model.BecauseApproval, &model.Pending{ID: "r-1", Kind: model.PendingApproval, Tool: "Bash"}
		}},
		{name: "in a tab", edit: func(a *model.Agent) { a.AttachedIn = model.PlaceTab }},
		{name: "in the split", edit: func(a *model.Agent) { a.AttachedIn = model.PlaceSplit }, bar: "⏎  zoom   b  open beside ↗   d  details →"},
		{name: "a board in attn's tmux", inAttnTmux: true, bar: "⏎  go to it ↗   d  details →"},
		{name: "in the split, a board in attn's tmux", edit: func(a *model.Agent) { a.AttachedIn = model.PlaceSplit }, inAttnTmux: true,
			bar: "⏎  go to it ↗   d  details →"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, _, here := openElsewhereModel(t, 120, 32, tt.edit)
			if tt.inAttnTmux {
				here.app, here.inAttnTmux = model.TerminalTmux, true
			}
			want := cmp.Or(tt.bar, "⏎  go to it ↗   b  open beside ↗   d  details →")
			if bar := ansi.Strip(m.statusBar()); !strings.Contains(bar, want) || strings.Contains(bar, "o  ") {
				t.Errorf("the status bar %q, want %q and no o", bar, want)
			}
		})
	}
}

// o on an agent a terminal shows goes there (Here's Enter, which never
// moves it) and marks it read, from a board in iTerm2 or Ghostty and from
// an unscripted terminal (where it would otherwise only give the command);
// it isn't hinted, since Enter goes there too. When only a terminal attn
// can't bring forward shows it, a toast says to go there or that Enter
// brings it here, offering that while shown; or, from a board that shows no
// agent in its place, to detach it and press Enter, offering nothing.
// Nothing is marked read.
func TestOpenTabOnAnAgentOpenElsewhere(t *testing.T) {
	for _, app := range []model.Terminal{model.TerminalITerm2, model.TerminalTmux} {
		m, api, here := openElsewhereModel(t, 120, 32, nil)
		here.app = app
		race := m.board.Columns[0].Rows[1]
		if hint := ansi.Strip(m.statusBar()); !strings.Contains(hint, "⏎  go to it ↗") || strings.Contains(hint, "o  ") {
			t.Errorf("%q: the status bar %q", app, hint)
		}
		m = runAll(t, m, cmdOf(t, m, "o"))
		if !slices.Equal(here.opened, []string{"enter " + race.ID}) || len(api.acts) != 1 || api.acts[0].action != model.ActionSeen {
			t.Errorf("%q: asked %q, acts %+v; want it gone to and marked read", app, here.opened, api.acts)
		}
	}
	elsewhere := fmt.Errorf("no terminal attn can bring to the front shows it: %w", terminal.ErrShownElsewhere)
	for _, tt := range []struct {
		inAttnTmux bool
		key, want  string
		offers     bool
	}{
		{false, "o", "“token refresh, safely” is open in another terminal: go there, or ⏎ brings it here", true},
		{true, "enter", "“token refresh, safely” is open in another terminal: go there, or detach it (ctrl+\\) and press ⏎ again", false},
	} {
		m, api, here := openElsewhereModel(t, 120, 32, nil)
		here.err, here.inAttnTmux = elsewhere, tt.inAttnTmux
		m = runAll(t, m, cmdOf(t, m, tt.key))
		if len(m.toasts) != 1 || m.toasts[0].text != tt.want || len(api.acts) != 0 {
			t.Errorf("toasts %+v, acts %+v; want %q, it left unread", m.toasts, api.acts, tt.want)
		}
		if race := m.board.Columns[0].Rows[1]; m.offered(race) != tt.offers {
			t.Errorf("%s: the toast offers Enter %v, want %v", tt.key, m.offered(race), tt.offers)
		}
		if !tt.inAttnTmux {
			golden(t, "enter_open_elsewhere_80x24", send(t, m, tea.WindowSizeMsg{Width: 80, Height: 24}))
		}
	}
}

// The view of an agent a terminal shows says in its needs-you line that
// Enter goes to it, or zooms the board's split.
func TestTheViewOfAnAgentOpenElsewhere(t *testing.T) {
	f := atPromptFixture(t)
	race := &f.Board.Columns[0].Rows[1]
	race.Attached, race.Because, race.Detail = true, model.BecauseApproval, "approve Bash: ls"
	for _, tt := range []struct {
		place model.Place
		want  string
	}{
		{"", "⏎ goes to it ↗"},
		{model.PlaceTab, "⏎ goes to it ↗"},
		{model.PlaceSplit, "⏎ zooms it"},
	} {
		race.AttachedIn = tt.place
		v, _ := openModel(t, f, 120, 32, 0, 1)
		if plain := ansi.Strip(v.View().Content); !strings.Contains(plain, tt.want) {
			t.Errorf("in %q, the agent's view lacks %q:\n%s", tt.place, tt.want, plain)
		}
	}
}

// The board with an agent a terminal shows selected, at each checked size,
// its status bar saying Enter goes to it.
func TestHostedOpenGolden(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {120, 32}, {160, 40}, {200, 50}} {
		m, _, _ := openElsewhereModel(t, size[0], size[1], nil)
		golden(t, fmt.Sprintf("hosted_open_%dx%d", size[0], size[1]), m)
	}
}

// In a terminal that opens windows in place of splits (Ghostty on Linux), b, s
// and u work and are hinted as where it splits, and what is said of one calls it
// a window: its card, and why it couldn't open or come forward.
func TestWindowsForSplits(t *testing.T) {
	m, _, here := hostedModel(t, model.TerminalGhostty, 200, 50)
	here.windows = true
	a, _ := m.current()
	if !m.splits(a) || !m.resumesBeside(resumable(a)) {
		t.Errorf("hints b %v, u %v", m.splits(a), m.resumesBeside(resumable(a)))
	}
	for _, tt := range []struct {
		key  string
		err  error
		text string
	}{
		{"b", nil, ""},
		{"s", nil, ""},
		{"b", errors.New("boom"), "Couldn't open a window in Ghostty: attn attach a-000000000002 opens “token refresh, safely” in a terminal"},
		{"b", fmt.Errorf("%w: %w", terminal.ErrShownNotFocused, terminal.ErrWindowBehind),
			"“token refresh, safely” is in the window beside the board, but attn couldn't bring it to the front: switch to it yourself"},
	} {
		here.err, here.opened = tt.err, nil
		after := run(t, m, cmdOf(t, m, tt.key))
		var got []string
		for _, toast := range after.toasts {
			got = append(got, toast.text)
		}
		if strings.Join(got, "|") != tt.text || len(here.opened) != 1 {
			t.Errorf("%s, %v: toasts %q, opened %q; want %q", tt.key, tt.err, got, here.opened, tt.text)
		}
	}
	a.Attached, a.AttachedIn = true, model.PlaceSplit
	if got := ansi.Strip(m.place(a, longPlace)); got != "attached in a window" {
		t.Errorf("its card says %q", got)
	}
}

// In a terminal that opens tabs but no splits or windows, o opens a tab
// and is hinted; b and s say how to open it, and b isn't hinted.
func TestTabsWithoutSplits(t *testing.T) {
	m, _, here := hostedModel(t, model.TerminalGhostty, 120, 32)
	here.noSplits = true
	a, _ := m.current()
	if !m.opensTab(a) || m.splits(a) {
		t.Errorf("hints a tab %v, a split %v", m.opensTab(a), m.splits(a))
	}
	for key, text := range map[string]string{
		"b": "attn attach a-000000000002 opens “token refresh, safely” in a terminal: attn can't split panes in Ghostty",
		"s": "attn shell a-000000000002 opens a shell in the folder of “token refresh, safely”: attn can't split panes in Ghostty",
	} {
		m, cmd := pressCmd(t, m, key)
		if cmd != nil || len(here.opened) != 0 || len(m.toasts) != 1 || m.toasts[0].text != text {
			t.Errorf("%s: cmd %v, opened %q, toasts %+v; want %q", key, cmd != nil, here.opened, m.toasts, text)
		}
	}
	m = run(t, m, cmdOf(t, m, "o"))
	if len(here.opened) != 1 || len(m.toasts) != 0 {
		t.Errorf("o opened %q, toasts %+v", here.opened, m.toasts)
	}
	ended := resumable(a)
	if m.resumesBeside(ended) {
		t.Error("u opens a split")
	}
}

// macOS's permission is spoken of only where attn scripts the app: never for
// Ghostty on Linux.
func TestAskedOfGhostty(t *testing.T) {
	if got := asked(model.TerminalGhostty.Name()); (got != "") != terminal.Scriptable {
		t.Errorf("asked = %q, where attn scripts apps: %v", got, terminal.Scriptable)
	}
}
