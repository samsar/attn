package terminal

import (
	"context"
	"errors"
	"testing"

	"github.com/samsar/attn/internal/desktop"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
	"github.com/samsar/attn/internal/terminal/locate"
)

type ttyApp struct {
	err error
	ref Ref
}

func (*ttyApp) FindsByTTY()       {}
func (*ttyApp) CanFocus(Ref) bool { return true }
func (a *ttyApp) Focus(_ context.Context, ref Ref) (string, error) {
	a.ref = ref
	return "", a.err
}

type windows struct {
	err    error
	raised []desktop.Window
}

func (w *windows) Raise(_ context.Context, one desktop.Window) error {
	w.raised = append(w.raised, one)
	return w.err
}

// The window comes forward after its tab does, and by itself where the app
// can't reach the terminal. An app that failed otherwise is all there is to say.
func TestWindowedFocus(t *testing.T) {
	const tty = "/dev/pts/3"
	unread := errors.New("read /proc")
	for _, tt := range []struct {
		name          string
		app, desk, on error
		pid           int
		want          error
		raises        bool
	}{
		{"tab, then window", nil, nil, nil, 7, nil, true},
		{"another process's, by its window", ErrNotFound, nil, nil, 7, nil, true},
		{"the window stays", nil, desktop.ErrAmbiguous, nil, 7, ErrWindowBehind, true},
		{"no process", nil, nil, nil, 0, ErrWindowBehind, false},
		{"the process unread", nil, nil, unread, 0, ErrWindowBehind, false},
		{"neither", ErrNotFound, desktop.ErrNotFound, nil, 7, ErrNotFound, true},
		{"the app failing", ErrFailed, nil, nil, 7, ErrFailed, false},
	} {
		app, desk := &ttyApp{err: tt.app}, &windows{err: tt.desk}
		w := Windowed{Terminal: app, Desktop: desk, ProcessOn: func(on string) (int, error) {
			if on != tty {
				t.Errorf("%s: asked of %s", tt.name, on)
			}
			return tt.pid, tt.on
		}}
		_, err := w.Focus(t.Context(), Ref{TTY: tty, Title: "Fix it"})
		if !errors.Is(err, tt.want) || errors.Is(err, ErrWindowBehind) != errors.Is(tt.want, ErrWindowBehind) {
			t.Errorf("%s: %v, want %v", tt.name, err, tt.want)
		}
		if (len(desk.raised) == 1) != tt.raises || (tt.raises && desk.raised[0] != desktop.Window{PID: 7, Title: "Fix it"}) {
			t.Errorf("%s: raised %v", tt.name, desk.raised)
		}
	}
}

// Enter on a hosted agent passes its title on, to tell its window by.
func TestGoToRaisesTheWindow(t *testing.T) {
	desk := &windows{}
	a := model.Agent{ID: "a-1", RunID: "r-1", Host: "", Title: "mine", TitleSource: model.TitleFromYou, SessionTitle: "Fix it", Runtime: model.RuntimeTmux}
	h := &Here{
		Focus:  Apps{model.TerminalGhostty: Windowed{Terminal: &ttyApp{}, Desktop: desk, ProcessOn: func(string) (int, error) { return 7, nil }}},
		Locate: func(int) (locate.Place, error) { return locate.Place{App: model.TerminalGhostty}, nil },
	}
	if err := h.focusOn(t.Context(), a, model.TerminalGhostty, tmux.Viewer{TTY: "/dev/pts/3"}); err != nil {
		t.Fatal(err)
	}
	if len(desk.raised) != 1 || desk.raised[0].Title != "Fix it" {
		t.Errorf("raised %v", desk.raised)
	}
}
