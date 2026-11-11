package termtest

import (
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// What a terminal could show changes with each screen switch, clear and
// draw, but not inside a synchronized update, whose end shows its drawing
// whole; a run of text draws at once.
func TestReplay(t *testing.T) {
	const (
		alt, main  = "\x1b[?1049h", "\x1b[?1049l"
		begin, end = "\x1b[?2026h", "\x1b[?2026l"
		erase      = "\x1b[H\x1b[2J"
	)
	for _, tt := range []struct {
		name, out string
		want      []Shown
	}{
		{"the shell's screen, then a program's", "$ " + alt + "board",
			[]Shown{{At: 2, Alt: false}, {At: 10, Alt: true, Blank: true}, {At: 15, Alt: true}}},
		{"a switch in an update", "$ " + alt + "board" + begin + main + alt + erase + "agent" + end,
			[]Shown{{At: 2}, {At: 10, Alt: true, Blank: true}, {At: 15, Alt: true}}},
		{"a switch outside one", "$ " + alt + "board" + main + alt + erase + "agent",
			[]Shown{{At: 2}, {At: 10, Alt: true, Blank: true}, {At: 15, Alt: true}, {At: 23}, {At: 31, Alt: true, Blank: true}, {At: 43, Alt: true}}},
		{"an update never ended", alt + "board" + begin + main,
			[]Shown{{At: 8, Alt: true, Blank: true}, {At: 13, Alt: true}}},
		{"a query, answered and dropped", alt + "\x1b[c\x1b[>c" + "board",
			[]Shown{{At: 8, Alt: true, Blank: true}, {At: 20, Alt: true}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := Replay([]byte(tt.out), 20, 4); !slices.Equal(got, tt.want) {
				t.Errorf("Replay = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// Screen reports the final screen, alternate or main, with queries
// answered and dropped.
func TestScreen(t *testing.T) {
	for _, tt := range []struct {
		name, out, want string
		alt             bool
	}{
		{"the shell's", "$ attn", "$ attn", false},
		{"a program's", "$ attn\x1b[?1049h\x1b[c\x1b[Hboard", "board", true},
		{"the shell's again", "$ attn\x1b[?1049hboard\x1b[?1049l", "$ attn", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			screen, alt := Screen([]byte(tt.out), 20, 4)
			if got := strings.TrimSpace(ansi.Strip(screen)); got != tt.want || alt != tt.alt {
				t.Errorf("Screen = %q, alternate %v; want %q, %v", got, alt, tt.want, tt.alt)
			}
		})
	}
}
