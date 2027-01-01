package desktop

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// hypr is a hyprctl: its lists of windows, one an asking and the last again
// after that, and what each dispatch says. It records the dispatches.
type hypr struct {
	lists      []string
	listErr    error
	lua, plain string
	luaErr     error
	asked      int
	dispatched [][]string
}

func (h *hypr) raise(t *testing.T, w Window) error {
	t.Helper()
	return Hyprland{Env: []string{HyprlandVar + "=one"}, Run: func(_ context.Context, env []string, args ...string) ([]byte, error) {
		if !slices.Equal(env, []string{HyprlandVar + "=one"}) {
			t.Errorf("env %q", env)
		}
		if args[0] == "clients" {
			i := min(h.asked, len(h.lists)-1)
			h.asked++
			return []byte(h.lists[i]), h.listErr
		}
		h.dispatched = append(h.dispatched, args)
		if strings.HasPrefix(args[1], "hl.") {
			return []byte(h.lua), h.luaErr
		}
		return []byte(h.plain), nil
	}}.Raise(t.Context(), w)
}

const (
	alone = `[{"address":"0xa1","mapped":true,"title":"✳ Fix it","pid":7},{"address":"0xb2","mapped":true,"title":"notes","pid":8}]`
	two   = `[{"address":"0xa1","mapped":true,"title":"attn","pid":7},{"address":"0xb2","mapped":true,"title":"✳ Fix it","pid":7},{"address":"0xc3","mapped":false,"title":"Fix it","pid":7}]`
	twins = `[{"address":"0xa1","mapped":true,"title":"Fix it","pid":7},{"address":"0xb2","mapped":true,"title":"✳ Fix it","pid":7}]`
	early = `[{"address":"0xa1","mapped":true,"title":"attn","pid":7},{"address":"0xb2","mapped":true,"title":"zsh","pid":7}]`
	odd   = `[{"address":"0xa1\" })","mapped":true,"title":"x","pid":7}]`
)

// A process's one window is focused whatever its title; of several, the one
// with the title, once it has it, and none where the title doesn't tell.
func TestHyprlandRaisesTheWindow(t *testing.T) {
	for _, tt := range []struct {
		name  string
		lists []string
		w     Window
		at    string
		want  error
	}{
		{"its process's only one", []string{alone}, Window{PID: 7}, "0xa1", nil},
		{"by title", []string{two}, Window{7, "Fix it"}, "0xb2", nil},
		{"the title a moment later", []string{early, early, two}, Window{7, "Fix it"}, "0xb2", nil},
		{"two of the title", []string{twins}, Window{7, "Fix it"}, "", ErrAmbiguous},
		{"none of the title", []string{two}, Window{7, "ix it"}, "", ErrAmbiguous},
		{"no title known", []string{two}, Window{PID: 7}, "", ErrAmbiguous},
		{"no window", []string{alone}, Window{9, "Fix it"}, "", ErrNotFound},
		{"an address that isn't one", []string{odd}, Window{PID: 7}, "", ErrFailed},
		{"no list", []string{"nonsense"}, Window{PID: 7}, "", ErrFailed},
	} {
		h := &hypr{lists: tt.lists, lua: "ok\n"}
		err := h.raise(t, tt.w)
		if !errors.Is(err, tt.want) {
			t.Errorf("%s: %v, want %v", tt.name, err, tt.want)
		}
		var want [][]string
		if tt.at != "" {
			want = [][]string{{"dispatch", `hl.dsp.focus({ window = "address:` + tt.at + `" })`}}
		}
		if !slices.EqualFunc(h.dispatched, want, slices.Equal) {
			t.Errorf("%s: dispatched %q", tt.name, h.dispatched)
		}
	}
}

// A Hyprland whose config isn't Lua takes the dispatcher's name. One that says
// anything but ok, though hyprctl succeeds, didn't do it.
func TestHyprlandDispatchForms(t *testing.T) {
	plain := []string{"dispatch", "focuswindow", "address:0xa1"}
	for _, tt := range []struct {
		name string
		h    hypr
		want error
	}{
		{"not Lua", hypr{lua: "Invalid dispatcher", plain: "ok"}, nil},
		{"not Lua, failing", hypr{luaErr: errors.New("exit 1"), plain: "ok"}, nil},
		{"gone meanwhile", hypr{lua: "warning: window not found", plain: "error"}, ErrFailed},
	} {
		tt.h.lists = []string{alone}
		if err := tt.h.raise(t, Window{PID: 7}); !errors.Is(err, tt.want) {
			t.Errorf("%s: %v", tt.name, err)
		}
		if len(tt.h.dispatched) != 2 || !slices.Equal(tt.h.dispatched[1], plain) {
			t.Errorf("%s: dispatched %q", tt.name, tt.h.dispatched)
		}
	}
	h := &hypr{lists: []string{alone}, listErr: errors.New("no Hyprland")}
	if err := h.raise(t, Window{PID: 7}); !errors.Is(err, ErrFailed) || len(h.dispatched) != 0 {
		t.Errorf("no list: %v, dispatched %q", err, h.dispatched)
	}
}
