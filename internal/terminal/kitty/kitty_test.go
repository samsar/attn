package kitty

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/terminal"
)

const listed = `[{"id":1,"tabs":[
	{"id":1,"layout":"fat","windows":[{"id":1,"pid":101}]},
	{"id":2,"layout":"fat","windows":[{"id":2,"pid":102},{"id":3,"pid":103}]}]}]`

var attach = terminal.Command{Attn: "/usr/bin/attn", Verb: terminal.Attach, ID: "a-000000000001"}

// fake answers as the kitty of process 23, windows 1 to 3, and that of 77,
// window 1, keeping what it was asked.
type fake struct{ asked []string }

func (f *fake) run(_ context.Context, _ []string, args ...string) ([]byte, error) {
	line := strings.Join(args, " ")
	f.asked = append(f.asked, line)
	switch {
	case !strings.HasPrefix(line, "@ --to unix:/tmp/kitty-23 ") && !strings.HasPrefix(line, "@ --to unix:/tmp/kitty-77 "):
		return nil, &procutil.ExitError{Code: 1, Stderr: "Error: Failed to connect to unix /tmp/kitty-9 with error: no such file"}
	case strings.HasSuffix(line, " ls"):
		return []byte(listed), nil
	case strings.HasSuffix(line, "--match id:9"):
		return nil, &procutil.ExitError{Code: 1, Stderr: "Error: No matching windows for expression: id:9"}
	case strings.HasSuffix(line, "--match id:3"):
		return nil, &procutil.ExitError{Code: 1, Stderr: "Error: something new"}
	case strings.Contains(line, " launch "):
		return []byte("8\n"), nil
	}
	return nil, nil
}

func onTTY(pid int) (string, error) {
	if pid == 102 {
		return "/dev/pts/2", nil
	}
	return "", errors.New("gone")
}

func TestFocus(t *testing.T) {
	for _, tt := range []struct {
		name  string
		ref   terminal.Ref
		id    string
		err   error
		asked string
	}{
		{"by its id", terminal.Ref{ID: "kitty:23/2"}, "kitty:23/2", nil, "@ --to unix:/tmp/kitty-23 focus-window --match id:2"},
		{"in another kitty", terminal.Ref{ID: "kitty:77/1", TTY: "/dev/pts/9"}, "kitty:77/1", nil, "@ --to unix:/tmp/kitty-77 focus-window --match id:1"},
		{"by its tty", terminal.Ref{TTY: "/dev/pts/2"}, "kitty:23/2", nil, "@ --to unix:/tmp/kitty-23 focus-window --match id:2"},
		{"its kitty gone", terminal.Ref{ID: "kitty:9/1", TTY: "/dev/pts/2"}, "kitty:23/2", nil, "@ --to unix:/tmp/kitty-23 focus-window --match id:2"},
		{"gone", terminal.Ref{ID: "kitty:23/9"}, "", terminal.ErrNotFound, "@ --to unix:/tmp/kitty-23 focus-window --match id:9"},
		{"on no window's tty", terminal.Ref{TTY: "/dev/pts/5"}, "", terminal.ErrNotFound, "@ --to unix:/tmp/kitty-23 ls"},
		{"another failure", terminal.Ref{ID: "kitty:23/3"}, "kitty:23/3", terminal.ErrFailed, "@ --to unix:/tmp/kitty-23 focus-window --match id:3"},
	} {
		f := &fake{}
		id, err := New(Config{Run: f.run, TTYOf: onTTY, Board: "kitty:23/1", Listen: "unix:/tmp/kitty-23"}).Focus(t.Context(), tt.ref)
		if id != tt.id || !errors.Is(err, tt.err) || (tt.err == nil && err != nil) || f.asked[len(f.asked)-1] != tt.asked {
			t.Errorf("%s: %q, %v, asked %q", tt.name, id, err, f.asked)
		}
	}
	quiet := New(Config{Run: (&fake{}).run, Board: "kitty:23/1"})
	if _, err := quiet.Focus(t.Context(), terminal.Ref{ID: "kitty:23/2"}); !errors.Is(err, terminal.ErrNotListening) {
		t.Errorf("a kitty that doesn't listen: %v", err)
	}
	if New(Config{Run: (&fake{}).run}).CanFocus(terminal.Ref{ID: "kitty:23/2"}) {
		t.Error("a board outside kitty knows no socket to reach it by")
	}
}

// Of several kittys, each with a socket, the one with a window on the tty.
func TestFocusTTYInAnother(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"kitty-9", "kitty-23", "kitty-77", "kitty-old"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var focused string
	run := func(_ context.Context, _ []string, args ...string) ([]byte, error) {
		kitty := strings.TrimPrefix(args[2], "unix:"+dir+"/kitty-")
		switch {
		case kitty == "9":
			return nil, &procutil.ExitError{Code: 1, Stderr: "Error: Failed to connect to unix"}
		case args[3] == "focus-window":
			focused = kitty + " " + args[5]
			return nil, nil
		case kitty == "77":
			return []byte(`[{"tabs":[{"windows":[{"id":4,"pid":102}]}]}]`), nil
		}
		return []byte(`[{"tabs":[{"windows":[{"id":1,"pid":101}]}]}]`), nil
	}
	k := New(Config{Run: run, TTYOf: onTTY, Board: "kitty:23/1", Listen: "unix:" + dir + "/kitty-23"})
	if id, err := k.Focus(t.Context(), terminal.Ref{TTY: "/dev/pts/2"}); err != nil || id != "kitty:77/4" || focused != "77 id:4" {
		t.Errorf("%q, %v, focused %q", id, err, focused)
	}
}

func TestOpen(t *testing.T) {
	const to = "@ --to unix:/tmp/kitty-23 "
	for _, tt := range []struct {
		board string
		split bool
		want  []string
	}{
		{"kitty:23/1", false, []string{to + "launch --match window_id:1 --type=tab -- /usr/bin/attn attach a-000000000001"}},
		{"kitty:23/1", true, []string{to + "ls", to + "goto-layout --match window_id:1 splits",
			to + "launch --match window_id:1 --type=window --location=vsplit --next-to id:1 -- /usr/bin/attn attach a-000000000001"}},
		{"kitty:23/2", true, []string{to + "ls",
			to + "launch --match window_id:2 --type=window --location=vsplit --next-to id:2 -- /usr/bin/attn attach a-000000000001"}},
	} {
		f := &fake{}
		k := New(Config{Run: f.run, TTYOf: onTTY, Board: tt.board, Listen: "unix:/tmp/kitty-23"})
		open := k.OpenTab
		if tt.split {
			open = k.Split
		}
		if ref, err := open(t.Context(), terminal.Ref{ID: tt.board}, attach); err != nil || ref.ID != "kitty:23/8" || !slices.Equal(f.asked, tt.want) {
			t.Errorf("%s: %+v, %v\n%s", tt.board, ref, err, strings.Join(f.asked, "\n"))
		}
	}
	none := New(Config{Run: terminal.RunCLI(""), Board: "kitty:23/1", Listen: "unix:/tmp/kitty-23"})
	if _, err := none.OpenTab(t.Context(), terminal.Ref{ID: "kitty:23/1"}, attach); !errors.Is(err, terminal.ErrCantOpen) {
		t.Errorf("no kitten: %v", err)
	}
}
