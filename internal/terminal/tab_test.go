package terminal

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/terminal/locate"
)

// typer is a test's iTerm2: it types the line attn runs into the tab ref
// finds.
type typer struct {
	fake
	typed []string
	refs  []Ref
}

func (t *typer) Type(_ context.Context, ref Ref, cmd Command) error {
	line, err := cmd.Line()
	if err != nil {
		return err
	}
	t.typed, t.refs = append(t.typed, line), append(t.refs, ref)
	return nil
}

// tabTable returns a process table for a tab whose shell, 300, runs
// Claude, 400, as a job in the terminal's foreground until back says the
// shell is again.
func tabTable(back bool) func(int) (platform.Proc, error) {
	began := time.Unix(1_800_000_000, 0)
	fg := 400
	if back {
		fg = 300
	}
	procs := map[int]platform.Proc{
		300: {PID: 300, PPID: 1, PGID: 300, TPGID: fg, TTY: "/dev/ttys004", Start: began},
		400: {PID: 400, PPID: 300, PGID: 400, TPGID: fg, TTY: "/dev/ttys004"},
	}
	return func(pid int) (platform.Proc, error) {
		p, ok := procs[pid]
		if !ok {
			return platform.Proc{}, platform.ErrNoProcess
		}
		return p, nil
	}
}

// Once a moved session's shell is back at its prompt, attn attach is typed
// into its tab, in iTerm2 or Rex; not while a user command runs, in an app
// that can't type, or where attn can't read processes.
func TestReattach(t *testing.T) {
	a := model.Agent{ID: "a-0123456789ab", PID: 400, TTY: "/dev/ttys004", Terminal: model.TerminalITerm2, TerminalID: "w0t1p0:x", Title: "fix it"}
	it := &typer{}
	h := &Here{Attn: "/opt/attn/bin/attn", Focus: Apps{model.TerminalITerm2: it, model.TerminalGhostty: &fake{}}, Shells: locate.Shells{Proc: tabTable(false)}}
	tab := h.TabOf(a)
	if tab.App != model.TerminalITerm2 || tab.Ref.TTY != a.TTY || tab.Ref.ID != a.TerminalID || tab.Shell.PID != 300 || !tab.Types {
		t.Fatalf("TabOf = %+v; want iTerm2's tab, typed into, and its shell, 300", tab)
	}
	inGhostty := a
	inGhostty.Terminal = model.TerminalGhostty
	if tab := h.TabOf(inGhostty); tab.Types {
		t.Errorf("TabOf = %+v; want Ghostty's tab, never typed into", tab)
	}
	if err := h.Reattach(t.Context(), tab, a.ID); !errors.Is(err, ErrNotAtPrompt) || len(it.typed) != 0 {
		t.Errorf("Claude still in its foreground: %v, typed %q", err, it.typed)
	}
	h.Shells = locate.Shells{Proc: tabTable(true)}
	if err := h.Reattach(t.Context(), tab, a.ID); err != nil {
		t.Fatalf("its shell back: %v", err)
	}
	if !slices.Equal(it.typed, []string{"/opt/attn/bin/attn attach a-0123456789ab"}) || it.refs[0] != tab.Ref {
		t.Errorf("typed %q at %+v", it.typed, it.refs)
	}

	ghostty := tab
	ghostty.App = model.TerminalGhostty
	for _, tt := range []struct {
		name string
		h    *Here
		tab  Tab
		id   string
		want error
	}{
		{"Ghostty", h, ghostty, a.ID, ErrCantOpen},
		{"no shell", h, Tab{App: model.TerminalITerm2, Ref: tab.Ref}, a.ID, ErrNotAtPrompt},
		{"no process table", &Here{Attn: h.Attn, Focus: h.Focus}, tab, a.ID, ErrNotAtPrompt},
		{"no attn", &Here{Focus: h.Focus, Shells: h.Shells}, tab, a.ID, ErrCantOpen},
	} {
		if err := tt.h.Reattach(t.Context(), tt.tab, tt.id); !errors.Is(err, tt.want) {
			t.Errorf("%s: %v, want %v", tt.name, err, tt.want)
		}
	}
	if err := h.Reattach(t.Context(), tab, `a-1; rm -rf /`); err == nil {
		t.Error("an id attn didn't make: typed")
	}
	if len(it.typed) != 1 {
		t.Errorf("typed %q, want the one line", it.typed)
	}
	if got := (&Here{}).TabOf(a); got.Shell != (locate.Shell{}) {
		t.Errorf("TabOf without a process table: %+v", got)
	}
}
