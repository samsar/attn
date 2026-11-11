package tui

import (
	"cmp"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// The mixed fixture's "nightly import" is a background session Claude
// runs (claude --bg, or one handed over to Claude's background host).
const (
	nightlyID = "a-000000000004"
	paneRun   = "r-00000000000c"
)

// backgroundFixture is the mixed fixture with its background session
// changed by edit.
func backgroundFixture(t *testing.T, edit func(a *model.Agent)) fixture {
	t.Helper()
	f := loadFixture(t, "mixed")
	for ci := range f.Board.Columns {
		for ri := range f.Board.Columns[ci].Rows {
			if a := &f.Board.Columns[ci].Rows[ri]; a.ID == nightlyID {
				edit(a)
				return f
			}
		}
	}
	t.Fatalf("no %s in the mixed fixture", nightlyID)
	return f
}

// onAgent is m with the first column's agent id selected.
func onAgent(t *testing.T, m Model, id string) Model {
	t.Helper()
	m = press(t, m, "g")
	for range 20 {
		if a, ok := m.current(); ok && a.ID == id {
			return m
		}
		m = press(t, m, "j")
	}
	t.Fatalf("no agent %s in the first column", id)
	return m
}

// Enter, o and b on a background session no findable terminal shows (its
// own pty, visible only through claude attach) give the command that opens
// it, whole on its own line: claude attach with Claude's id, or claude
// agents when the id is missing or not Claude's shape. A session shown in
// the tab of the session that handed it over is gone to like any of yours;
// in your own tmux, attn can't switch to it. The status bar says what Enter
// does; nothing says it has no tab, and only where Enter went is marked read.
func TestEnterOnABackgroundSession(t *testing.T) {
	const opens = "claude attach 5f3e9a1c opens “nightly import” in a terminal: Claude runs it in the background, and no terminal attn can find shows it"
	const lists = "claude agents lists “nightly import”: Claude runs it in the background, and no terminal attn can find shows it"
	unshown := func(job string) func(a *model.Agent) {
		return func(a *model.Agent) { a.Job, a.TTY, a.Terminal = job, "/dev/ttys012", "" }
	}
	handedOver := func(terminal model.Terminal) func(a *model.Agent) {
		return func(a *model.Agent) { a.Job, a.TTY, a.Terminal = "5f3e9a1c", "/dev/ttys008", terminal }
	}
	for _, tt := range []struct {
		name  string
		edit  func(a *model.Agent)
		key   string
		hint  string
		asked bool   // whether the terminal app was asked for a tab
		toast string // "" for none: Enter went there
	}{
		{"no terminal shows it", unshown("5f3e9a1c"), "enter", "⏎  how to open it", false, opens},
		{"o, no terminal shows it", unshown("5f3e9a1c"), "o", "⏎  how to open it", false, opens},
		{"b, no terminal shows it", unshown("5f3e9a1c"), "b", "⏎  how to open it", false, opens},
		{"no id", unshown(""), "enter", "⏎  how to open it", false, lists},
		{"an id not of Claude's shape", unshown("5f3e 9a1c; rm -rf ~"), "enter", "⏎  how to open it", false, lists},
		{"handed over in iTerm2", handedOver(model.TerminalITerm2), "enter", "⏎  go to its iTerm2 tab ↗", true, ""},
		{"handed over in a tmux of yours", handedOver(model.TerminalTmux), "enter", "⏎  where is it", false,
			"attn can't switch to tmux yet: “nightly import” is on ttys008, in curio"},
		{"ended", func(a *model.Agent) { a.Activity, a.TTY, a.Terminal, a.PID = model.ActivityEnded, "", "", 0 }, "enter", "⏎  where is it", false,
			"“nightly import” has ended: it has no tab to go to (it was in curio)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, api, term := enterModel(t, backgroundFixture(t, tt.edit), 120, 32)
			m = onAgent(t, m, nightlyID)
			if bar := strings.TrimSpace(ansi.Strip(m.statusBar())); !strings.HasPrefix(bar, tt.hint) {
				t.Errorf("the status bar %q, want it to start %q", bar, tt.hint)
			}
			m, cmd := pressCmd(t, m, tt.key)
			if cmd != nil {
				m = runAll(t, m, cmd)
			}
			if asked := len(term.refs) > 0; asked != tt.asked {
				t.Errorf("the terminal app was asked: %v (%+v), want %v", asked, term.refs, tt.asked)
			}
			if asked := openerOf(m).asked(); len(asked) != 0 {
				t.Errorf("the board's terminal was asked to open %q", asked)
			}
			var want []string
			if tt.toast != "" {
				want = []string{tt.toast}
			}
			if got := toastTexts(m); !slices.Equal(got, want) {
				t.Errorf("toasts %q\nwant %q", got, want)
			}
			read := len(api.acts) == 1 && api.acts[0].id == nightlyID && api.acts[0].action == model.ActionSeen
			if read != (tt.toast == "") || len(api.acts) > 1 {
				t.Errorf("acts %+v; want it marked read only where Enter went", api.acts)
			}
		})
	}
}

// The agent view's needs-you line for a background session with no
// findable terminal gives the opening command, as Enter's toast does.
func TestNeedsYouOfABackgroundSession(t *testing.T) {
	for _, tt := range []struct{ job, want string }{
		{"5f3e9a1c", "claude attach 5f3e9a1c opens it"},
		{"", "claude agents lists it"},
		{"5f3e 9a1c; rm -rf ~", "claude agents lists it"},
	} {
		f := backgroundFixture(t, func(a *model.Agent) { a.Job, a.TTY, a.Terminal = tt.job, "/dev/ttys012", "" })
		m, _, _ := enterModel(t, f, 120, 32)
		a, _ := onAgent(t, m, nightlyID).current()
		lines := m.needsYou(a, 120)
		if got := ansi.Strip(lines[len(lines)-1]); !strings.HasSuffix(got, tt.want) {
			t.Errorf("job %q: the needs-you line %q, want it to end %q", tt.job, got, tt.want)
		}
	}
}

// shownModel is the mixed board with its background session shown by a run
// of attn's tmux (the session that handed it over), place being where the
// daemon last said a terminal shows that run and where GoTo finds it;
// selected.
func shownModel(t *testing.T, place model.Place, edit func(a *model.Agent)) (Model, *fakeAPI) {
	t.Helper()
	f := backgroundFixture(t, func(a *model.Agent) {
		a.Job, a.TTY, a.Terminal = "5f3e9a1c", "/dev/ttys010", model.TerminalTmux
		a.ShownBy = &model.ShownBy{RunID: paneRun, Attached: place != "", AttachedIn: place}
		if edit != nil {
			edit(a)
		}
	})
	m, api := apiModel(t, f, 120, 32)
	openerOf(m).shownIn = place
	return onAgent(t, m, nightlyID), api
}

// A background session shown in a pane of attn's tmux opens like an
// attn-hosted agent, by that run's id (which attn attach takes): Enter shows
// it in the board's terminal when no terminal shows the run, goes to the one
// that does, and zooms the board's split; o goes there too or opens a tab;
// b opens it beside the board. The status bar and palette say so. The board
// marks the agent read, never the run.
func TestEnterOnABackgroundSessionAttnsTmuxShows(t *testing.T) {
	for _, tt := range []struct {
		place    model.Place
		bar      string
		rows     []string
		handed   bool
		markRead bool
	}{
		{"", "⏎  open here   o  open in a tab ↗   b  open beside ↗", []string{"action Open here ⏎", "action Open in a tab ↗ o", "action Open it beside the board b"}, true, false},
		{model.PlaceTab, "⏎  go to it ↗   b  open beside ↗", []string{"action Go to it ↗ ⏎", "action Open it beside the board b"}, false, true},
		{model.PlaceSplit, "⏎  zoom   b  open beside ↗", []string{"action Zoom ⏎", "action Open it beside the board b"}, true, false},
	} {
		t.Run(cmp.Or(string(tt.place), "nowhere"), func(t *testing.T) {
			m, api := shownModel(t, tt.place, nil)
			here := openerOf(m)
			if bar := ansi.Strip(m.statusBar()); !strings.Contains(bar, tt.bar) {
				t.Errorf("the status bar %q, want %q", bar, tt.bar)
			}
			if got := listed(press(t, m, ":"), "ACTIONS"); len(got) < len(tt.rows) || !slices.Equal(got[:len(tt.rows)], tt.rows) {
				t.Errorf("the palette's actions %q, want them to start %q", got, tt.rows)
			}
			m, cmd := entered(t, m)
			want := []string{"go " + paneRun}
			if tt.handed {
				want = append(want, "here "+paneRun)
			}
			if !slices.Equal(here.asked(), want) || len(here.handovers) != len(want)-1 || cmd == nil {
				t.Fatalf("opened %q, handed over %d times; want %q", here.asked(), len(here.handovers), want)
			}
			if !tt.handed {
				m = runAll(t, m, cmd)
			}
			read := len(api.acts) == 1 && api.acts[0].id == nightlyID && api.acts[0].action == model.ActionSeen
			if read != tt.markRead || len(m.toasts) != 0 {
				t.Errorf("acts %+v, toasts %q; want it marked read %v, no toast", api.acts, toastTexts(m), tt.markRead)
			}
			if tt.place == model.PlaceSplit {
				// Back from the zoom, the board's split reopens that run.
				here.opened = nil
				a, _ := m.current()
				next, cmd := m.Update(backMsg{agent: a, zoomed: true})
				m = run(t, next.(Model), cmd)
				if !slices.Equal(here.asked(), []string{"split " + paneRun}) {
					t.Errorf("back from the zoom, opened %q; want the split on the run", here.asked())
				}
			}
		})
	}

	m, api := shownModel(t, "", nil)
	here := openerOf(m)
	runAll(t, m, cmdOf(t, m, "o"))
	if !slices.Equal(here.asked(), []string{"enter " + paneRun}) || len(api.acts) != 1 || api.acts[0].id != nightlyID {
		t.Errorf("o: opened %q, acts %+v; want a tab on the run, the agent marked read", here.asked(), api.acts)
	}
	m, _ = shownModel(t, "", nil)
	here = openerOf(m)
	run(t, m, cmdOf(t, m, "b"))
	if !slices.Equal(here.asked(), []string{"split " + paneRun}) {
		t.Errorf("b: opened %q; want the split on the run", here.asked())
	}
}

// When the board's terminal opens no tab, o on a background session shown
// by an unopened attn tmux run gives the command that opens that run; one
// whose run ended, or with a run id not of attn's shape, opens by its own
// place like any background session.
func TestOpenFallbacksOfABackgroundSessionAttnsTmuxShows(t *testing.T) {
	m, _ := shownModel(t, "", nil)
	here := openerOf(m)
	here.app = model.TerminalTmux
	m = press(t, m, "o")
	want := "attn attach " + paneRun + " opens “nightly import” in a terminal: the session that handed it over to Claude's background host shows it, in attn's tmux"
	if got := toastTexts(m); !slices.Equal(got, []string{want}) || len(here.asked()) != 0 {
		t.Errorf("toasts %q, opened %q; want %q alone", got, here.asked(), want)
	}

	for name, edit := range map[string]func(a *model.Agent){
		"its run ended":                func(a *model.Agent) { a.Activity, a.PID = model.ActivityEnded, 0 },
		"a run id not of attn's shape": func(a *model.Agent) { a.ShownBy.RunID = "r-; rm -rf ~" },
	} {
		m, _ := shownModel(t, "", edit)
		here := openerOf(m)
		if bar := ansi.Strip(m.statusBar()); strings.Contains(bar, "open here") || strings.Contains(bar, "open beside") {
			t.Errorf("%s: the status bar %q", name, bar)
		}
		m, cmd := pressCmd(t, m, "enter")
		if cmd != nil {
			runAll(t, m, cmd)
		}
		if asked := here.asked(); len(asked) != 0 {
			t.Errorf("%s: the board's terminal was asked to open %q", name, asked)
		}
	}
}
