package terminal

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/samsar/attn/internal/model"
)

// fake is a terminal app that records what it was asked to focus, or fails
// with err. It finds a tab by the requested id unless that is in gone,
// else by the rest of the ref, as the tab found, and answers with the
// found tab's id.
type fake struct {
	refs  []Ref
	found string
	gone  map[string]bool
	err   error
}

func (*fake) CanFocus(ref Ref) bool { return ref.TTY != "" || ref.ID != "" }

func (f *fake) Focus(_ context.Context, ref Ref) (string, error) {
	f.refs = append(f.refs, ref)
	switch {
	case f.err != nil:
		return "", f.err
	case ref.ID != "" && !f.gone[ref.ID]:
		return ref.ID, nil
	}
	return f.found, nil
}

// The ids below are made up.
const (
	sessionID = "0D5F2A6E-1111-4222-8333-944455556666"
	otherID   = "7F1A9C2E-0B44-4D0B-9E55-0C1D2E3F4A5B"
)

// Tabs focuses an agent in its run's app, finding its tab by tty,
// directory and title, and the id its run's hooks gave. An agent whose run
// ended, or in a terminal attn can't script, isn't looked for, and one
// whose app can't find a tab from what attn knows can't be focused.
func TestTabs(t *testing.T) {
	iterm, ghostty := &fake{}, &fake{err: ErrAmbiguous}
	tabs := NewTabs(Apps{model.TerminalITerm2: iterm, model.TerminalGhostty: ghostty})
	agent := model.Agent{
		Title: "fix token refresh race", TitleSource: model.TitleFromAITitle, Cwd: "/Users/test/projects/atlas", PID: 4002,
		TTY: "/dev/ttys003", Terminal: model.TerminalITerm2, TerminalID: sessionID, Activity: model.ActivityNeedsYou,
	}

	if !tabs.CanFocus(agent) {
		t.Error("CanFocus = false for an agent in iTerm2")
	}
	if err := tabs.Focus(t.Context(), agent); err != nil {
		t.Fatal(err)
	}
	if want := (Ref{TTY: "/dev/ttys003", Cwd: "/Users/test/projects/atlas", Title: "fix token refresh race", TitleSource: model.TitleFromAITitle, ID: sessionID}); len(iterm.refs) != 1 || iterm.refs[0] != want {
		t.Errorf("iTerm2 asked for %+v, want %+v", iterm.refs, want)
	}

	inGhostty := agent
	inGhostty.Terminal, inGhostty.TerminalID = model.TerminalGhostty, ""
	if err := tabs.Focus(t.Context(), inGhostty); !errors.Is(err, ErrAmbiguous) || len(ghostty.refs) != 1 {
		t.Errorf("Ghostty: %v, asked %d times", err, len(ghostty.refs))
	}

	ended := agent
	ended.PID, ended.Activity = 0, model.ActivityEnded
	inTmux := agent
	inTmux.Terminal = model.TerminalTmux
	unplaced := agent
	unplaced.Terminal = ""
	// A background job Claude lists without a pid is running, with no
	// terminal.
	job := model.Agent{Kind: model.KindBackground, Activity: model.ActivityRunning}
	for _, tt := range []struct {
		name  string
		agent model.Agent
		want  error
	}{
		{"its run ended", ended, ErrRunEnded},
		{"in tmux", inTmux, ErrUnsupported},
		{"in a terminal attn can't tell", unplaced, ErrUnsupported},
		{"a background job without a pid", job, ErrUnsupported},
	} {
		if tabs.CanFocus(tt.agent) {
			t.Errorf("%s: CanFocus = true", tt.name)
		}
		if err := tabs.Focus(t.Context(), tt.agent); !errors.Is(err, tt.want) {
			t.Errorf("%s: %v, want %v", tt.name, err, tt.want)
		}
	}
	if len(iterm.refs) != 1 {
		t.Errorf("iTerm2 was asked about agents it can't show: %+v", iterm.refs)
	}

	noTTY := agent
	noTTY.TTY, noTTY.TerminalID = "", ""
	if tabs.CanFocus(noTTY) {
		t.Error("CanFocus = true for an agent its app can't find a tab for")
	}
}

// Tabs remembers the app's id for each run's tab and asks by it next time,
// whatever the hooks said. A search finding none or several forgets it;
// other failures keep it. A new run of the agent, or a run without a pid,
// never inherits it.
func TestTabsKeepWhatTheyFound(t *testing.T) {
	ghostty := &fake{found: otherID}
	iterm := &fake{found: otherID, gone: map[string]bool{sessionID: true}}
	tabs := NewTabs(Apps{model.TerminalITerm2: iterm, model.TerminalGhostty: ghostty})
	a := model.Agent{
		ID: "a-0123456789ab", Title: "fix it", TitleSource: model.TitleFromAITitle, Cwd: "/Users/test/projects/atlas", PID: 4002,
		TTY: "/dev/ttys003", Terminal: model.TerminalGhostty, Activity: model.ActivityNeedsYou,
	}
	focus := func(when string, b model.Agent, app *fake, wantID string) {
		t.Helper()
		if err := tabs.Focus(t.Context(), b); !errors.Is(err, app.err) {
			t.Errorf("%s: %v, want %v", when, err, app.err)
		}
		if got := app.refs[len(app.refs)-1].ID; got != wantID {
			t.Errorf("%s: asked with id %q, want %q", when, got, wantID)
		}
	}
	focus("Ghostty, the first time", a, ghostty, "")
	focus("Ghostty, again", a, ghostty, otherID)
	resumed := a
	resumed.PID = 5005
	ghostty.found = sessionID
	focus("a new run of the agent, the first time", resumed, ghostty, "")
	focus("the new run, again", resumed, ghostty, sessionID)
	focus("the agent's old run, its own", a, ghostty, otherID)
	ghostty.err = fmt.Errorf("Ghostty: %w", ErrNotPermitted)
	focus("Ghostty, not permitted", a, ghostty, otherID)
	focus("Ghostty, after macOS said no", a, ghostty, otherID)
	ghostty.err = fmt.Errorf("Ghostty: %w", ErrNotFound)
	focus("Ghostty, its terminal closed", a, ghostty, otherID)
	focus("Ghostty, once none was found", a, ghostty, "")
	ghostty.err = fmt.Errorf("Ghostty: %w", ErrAmbiguous)
	focus("Ghostty, the new run", resumed, ghostty, sessionID)
	focus("Ghostty, the new run, once several were found", resumed, ghostty, "")
	ghostty.err = nil

	inITerm := a
	inITerm.Terminal, inITerm.TerminalID, inITerm.PID = model.TerminalITerm2, sessionID, 6006
	focus("iTerm2, the hooks' id, which iTerm2 doesn't have", inITerm, iterm, sessionID)
	focus("iTerm2, the id it found the tab by its tty", inITerm, iterm, otherID)

	noPID := inITerm
	noPID.PID = 0
	focus("no pid, the hooks' id", noPID, iterm, sessionID)
	focus("no pid, again", noPID, iterm, sessionID)
}

// unshown is Rex with Remote Control off, or its app closed: it focuses
// the pane on the agent's tty and reports it, but its app won't show the
// pane's session (err).
type unshown struct {
	err  error
	refs []Ref
}

func (*unshown) CanFocus(Ref) bool { return true }

func (u *unshown) Focus(_ context.Context, ref Ref) (string, error) {
	u.refs = append(u.refs, ref)
	return rexPane, fmt.Errorf("Rex: %w", u.err)
}

// rexPane is a made-up Rex pane id.
const rexPane = "session:01a19caf-0000-7000-8000-00000000000a/block:01a19caf-0000-7000-8000-00000000000b"

// A tab Rex focused in a session its app won't show, or with its app
// closed, is still the agent's: Tabs keeps the id it was found by and says
// why it isn't in front.
func TestTabsKeepATabFocusedButNotShown(t *testing.T) {
	for _, why := range []error{ErrRemoteControlOff, ErrAppClosed} {
		rex := &unshown{err: why}
		tabs := NewTabs(Apps{model.TerminalRex: rex})
		a := model.Agent{ID: "a-0123456789ab", PID: 4002, TTY: "/dev/ttys003", Terminal: model.TerminalRex, Activity: model.ActivityNeedsYou}
		for range 2 {
			if err := tabs.Focus(t.Context(), a); !errors.Is(err, why) {
				t.Errorf("Focus = %v, want %v", err, why)
			}
		}
		if len(rex.refs) != 2 || rex.refs[0].ID != "" || rex.refs[1].ID != rexPane {
			t.Errorf("%v: Rex asked for %+v; want by tty, then by the pane it found", why, rex.refs)
		}
	}
}

// Tabs keeps at most maxFound tabs; past it, it forgets them all and finds
// each again.
func TestTabsAreBounded(t *testing.T) {
	ghostty := &fake{found: otherID}
	tabs := NewTabs(Apps{model.TerminalGhostty: ghostty})
	a := model.Agent{ID: "a-0123456789ab", Title: "t", TitleSource: model.TitleFromAITitle, Cwd: "/a", Terminal: model.TerminalGhostty, Activity: model.ActivityNeedsYou}
	for pid := 1; pid <= maxFound+1; pid++ {
		a.PID = pid
		if err := tabs.Focus(t.Context(), a); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(tabs.found); n != 1 {
		t.Errorf("kept %d tabs, want the last alone", n)
	}
}

// An agent the user titled is found by Claude's session title, which its
// terminal shows, never by the user's.
func TestYourTitleFindsClaudes(t *testing.T) {
	ghostty := &fake{}
	agent := model.Agent{
		Title: "token refresh, safely", TitleSource: model.TitleFromYou,
		SessionTitle: "fix token refresh race", SessionTitleSource: model.TitleFromAITitle,
		Cwd: "/Users/test/projects/atlas", Terminal: model.TerminalGhostty, Activity: model.ActivityNeedsYou,
	}
	if err := NewTabs(Apps{model.TerminalGhostty: ghostty}).Focus(t.Context(), agent); err != nil {
		t.Fatal(err)
	}
	if want := (Ref{Cwd: "/Users/test/projects/atlas", Title: "fix token refresh race", TitleSource: model.TitleFromAITitle}); len(ghostty.refs) != 1 || ghostty.refs[0] != want {
		t.Errorf("Ghostty asked for %+v, want %+v", ghostty.refs, want)
	}
}
