package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// at is f's text with a | where its cursor is.
func at(f field) string {
	return strings.Join(f.text[:f.pos], "") + "|" + strings.Join(f.text[f.pos:], "")
}

// fieldAt is a field of limit runes holding text, its cursor at the | in
// text, or at the end without one.
func fieldAt(text string, limit int) field {
	before, after, _ := strings.Cut(text, "|")
	f := newField(before+after, limit)
	f.pos = len(segment(before))
	return f
}

// Each key edits the field at the cursor or moves it; a key that changes
// nothing reports so.
func TestFieldKeys(t *testing.T) {
	tests := []struct {
		name    string
		from    string
		keys    []string
		want    string
		changed bool // the last key's report
	}{
		{"left and right", "abc|", []string{"left", "left", "right"}, "ab|c", false},
		{"left stops at the start", "|abc", []string{"left"}, "|abc", false},
		{"right stops at the end", "abc|", []string{"right"}, "abc|", false},
		{"ctrl+b and ctrl+f", "abc|", []string{"ctrl+b", "ctrl+b", "ctrl+f"}, "ab|c", false},
		{"home and end", "a|bc", []string{"home"}, "|abc", false},
		{"end", "a|bc", []string{"end"}, "abc|", false},
		{"ctrl+a and ctrl+e", "a|bc", []string{"ctrl+a", "x", "ctrl+e", "y"}, "xabcy|", true},
		{"type in the middle", "fix race|", []string{"alt+b", "t", "o", "k", "e", "n", "space"}, "fix token |race", true},
		{"backspace in the middle", "abc|d", []string{"backspace"}, "ab|d", true},
		{"backspace at the start", "|abc", []string{"backspace"}, "|abc", false},
		{"ctrl+h is backspace", "abc|", []string{"ctrl+h"}, "ab|", true},
		{"delete forward", "ab|cd", []string{"delete"}, "ab|d", true},
		{"ctrl+d deletes forward", "ab|cd", []string{"ctrl+d", "ctrl+d"}, "ab|", true},
		{"delete at the end", "abc|", []string{"delete"}, "abc|", false},
		{"alt+b to the word before", "fix token-refresh race|", []string{"alt+b", "alt+b"}, "fix token-|refresh race", false},
		{"alt+b past spaces and punctuation", "fix token  --|", []string{"alt+b"}, "fix |token  --", false},
		{"alt+f to the word's end", "|fix token-refresh", []string{"alt+f", "alt+f"}, "fix token|-refresh", false},
		{"alt+left and alt+right", "fix token race|", []string{"alt+left", "alt+left", "alt+right"}, "fix token| race", false},
		{"ctrl+left and ctrl+right", "fix token|", []string{"ctrl+left", "ctrl+right", "ctrl+left"}, "fix |token", false},
		{"word moves stop at the ends", "|fix", []string{"alt+b"}, "|fix", false},
		{"ctrl+w deletes the word before", "fix token race|", []string{"ctrl+w"}, "fix token |", true},
		{"alt+backspace deletes the word before", "fix token| race", []string{"alt+backspace"}, "fix | race", true},
		{"alt+d deletes the word after", "fix| token race", []string{"alt+d"}, "fix| race", true},
		{"alt+delete deletes the word after", "|fix token", []string{"alt+delete"}, "| token", true},
		{"ctrl+k deletes to the end", "fix |token race", []string{"ctrl+k"}, "fix |", true},
		{"ctrl+u clears it", "fix |token race", []string{"ctrl+u"}, "|", true},
		{"ctrl+u on nothing", "|", []string{"ctrl+u"}, "|", false},
		{"a key that types nothing", "ab|", []string{"tab", "shift+right", "shift+tab"}, "ab|", false},
		{"wide runes, a cluster at a time", "日本語|", []string{"left", "backspace", "x"}, "日x|語", true},
		{"delete a wide rune forward", "日|本語", []string{"delete"}, "日|語", true},
		{"an emoji of several runes is one", "a👩‍💻|b", []string{"left", "delete"}, "a|b", true},
		{"a combining mark is one with its letter", "café|", []string{"left", "left"}, "ca|fé", false},
		{"a flag is one", "🇫🇷|x", []string{"backspace"}, "|x", true},
		{"wide runes are words", "fix 修复问题|", []string{"alt+b"}, "fix |修复问题", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := fieldAt(tt.from, 200)
			var changed bool
			for _, k := range tt.keys {
				changed = f.key(key(k))
			}
			if got := at(f); got != tt.want || changed != tt.changed {
				t.Errorf("%v from %q: %q (changed %v), want %q (changed %v)", tt.keys, tt.from, got, changed, tt.want, tt.changed)
			}
		})
	}
}

// Terminal byte sequences reach the field as Bubble Tea decodes them:
// option+arrows as iTerm2 and Ghostty send them by default (Esc b, Esc f),
// as modified arrows (CSI 1;3 D), or as Esc then the arrow; fn+delete; and
// option+delete as Esc+.
func TestFieldTakesWhatTerminalsSend(t *testing.T) {
	tests := []struct {
		name, sent, want string
	}{
		{"option+left, Esc+", "\x1bb", "fix token |race"},
		{"option+right, Esc+", "\x1bb\x1bb\x1bf", "fix token| race"},
		{"option+left, modifier", "\x1b[1;3D", "fix token |race"},
		{"option+left, Esc then the arrow", "\x1b\x1b[D", "fix token |race"},
		{"option+right, Esc then the arrow", "\x1b\x1b[D\x1b\x1b[D\x1b\x1b[C", "fix token| race"},
		{"the arrows", "\x1b[D\x1b[D\x1b[C", "fix token rac|e"},
		{"home and end", "\x1b[H\x1b[F\x1bOH", "|fix token race"},
		{"fn+delete", "\x1b[H\x1b[3~", "|ix token race"},
		{"option+delete, Esc+", "\x1b\x7f", "fix token |"},
		{"ctrl+w", "\x17", "fix token |"},
		{"ctrl+a, then type", "\x01ok ", "ok |fix token race"},
		{"ctrl+e", "\x01\x05", "fix token race|"},
		{"a bracketed paste", "\x1b[D\x1b[D\x1b[D\x1b[D\x1b[200~ fast\nand\x1b[201~", "fix token  fast and|race"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := fieldAt("fix token race|", 200)
			for _, msg := range decode(t, tt.sent) {
				switch msg := msg.(type) {
				case tea.KeyPressMsg:
					f.key(msg)
				case tea.PasteMsg:
					f.paste(msg.Content)
				}
			}
			if got := at(f); got != tt.want {
				t.Errorf("after %q: %q, want %q", tt.sent, got, tt.want)
			}
		})
	}
}

// decode is what Bubble Tea makes of bytes a terminal sent: key presses,
// with a bracketed paste as one message.
func decode(t *testing.T, sent string) []tea.Msg {
	t.Helper()
	var d uv.EventDecoder
	var out []tea.Msg
	var paste *strings.Builder
	for buf := []byte(sent); len(buf) > 0; {
		n, ev := d.Decode(buf)
		if n == 0 {
			t.Fatalf("can't decode %q", buf)
		}
		buf = buf[n:]
		switch ev := ev.(type) {
		case uv.PasteStartEvent:
			paste = &strings.Builder{}
		case uv.PasteEndEvent:
			out, paste = append(out, tea.PasteMsg{Content: paste.String()}), nil
		case uv.KeyPressEvent:
			if paste != nil {
				if ev.Text != "" {
					paste.WriteString(ev.Text)
				} else if ev.Code == tea.KeyEnter || ev.String() == "ctrl+j" {
					paste.WriteByte('\n')
				}
				continue
			}
			out = append(out, tea.KeyPressMsg(ev))
		default:
			t.Fatalf("%q decoded as %T", sent, ev)
		}
	}
	return out
}

// A paste goes in at the cursor on one line, as many whole clusters as the
// limit allows; anything that would move the terminal's cursor or reorder
// text is dropped.
func TestFieldPaste(t *testing.T) {
	tests := []struct {
		name, from, paste string
		limit             int
		want              string
		changed           bool
	}{
		{"in the middle", "fix | race", "token\nrefresh", 200, "fix token refresh| race", true},
		{"tabs and returns are spaces", "|", "a\tb\r\nc", 200, "a b  c|", true},
		{"escapes and bidi controls go", "|", "\x1b[31mred\u202e\x07", 200, "[31mred|", true},
		{"as far as the limit", "ab|", "cdef", 4, "abcd|", true},
		{"whole clusters", "ab|", "c👩‍💻", 5, "abc|", true},
		{"nothing fits", "abcd|", "e", 4, "abcd|", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := fieldAt(tt.from, tt.limit)
			changed := f.paste(tt.paste)
			if got := at(f); got != tt.want || changed != tt.changed {
				t.Errorf("%q into %q: %q (changed %v), want %q", tt.paste, tt.from, got, changed, tt.want)
			}
		})
	}
	if f := newField(strings.Repeat("é", 250), 200); len(f.text) != 200 || f.pos != 200 {
		t.Errorf("a field opened on too long a text: %d clusters, cursor at %d", len(f.text), f.pos)
	}
}

// plainField draws a field without color, marking the cursor with cur,
// which takes no cell: a NUL before the character under the cursor block,
// or before the block's own cell (end) after the text.
var plainField = fieldStyle{
	text:   lipgloss.NewStyle(),
	cursor: lipgloss.NewStyle().Transform(func(s string) string { return cur + s }),
	more:   lipgloss.NewStyle(),
}

const (
	cur = "\x00"
	end = cur + endCursor
)

// On one line, a field shows all its text when it fits; else the cursor
// with a third of the box after it and as much before as fits (from the
// start once that reaches it), with … where text is hidden. It is never
// wider than the box, wide runes included.
func TestFieldLine(t *testing.T) {
	tests := []struct {
		from string
		w    int
		want string
	}{
		{"fix token|", 20, "fix token" + end},
		{"fix |token", 20, "fix " + cur + "token"},
		{"|", 5, end},
		{"abcdefghijklmno|", 10, "…hijklmno" + end},
		{"abcdefghijklmn|o", 10, "…ghijklmn" + cur + "o"},
		{"abcdefghijk|lmno", 10, "…ghijk" + cur + "lmn…"},
		{"abcde|fghijklmno", 10, "abcde" + cur + "fghi…"},
		{"|abcdefghijklmno", 10, cur + "abcdefghi…"},
		{"修复问题修复问题|", 10, "…修复问题" + end},
		{"修复|问题修复问题", 10, "修复" + cur + "问题…"},
	}
	for _, tt := range tests {
		if got := ansi.Strip(fieldAt(tt.from, 200).line(tt.w, plainField)); got != tt.want {
			t.Errorf("%q in %d cells: %q, want %q", tt.from, tt.w, got, tt.want)
		}
	}
	for _, text := range []string{"abcdefghijklmnopqrstuvwxyz", "修复问题修复问题修复问题", "a修b复c问d题e👩‍💻f"} {
		f := newField(text, 200)
		for w := 3; w <= 30; w++ {
			for f.pos = 0; f.pos <= len(f.text); f.pos++ {
				line := ansi.Strip(f.line(w, plainField))
				if lipgloss.Width(line) > w || !strings.Contains(line, cur) {
					t.Fatalf("%q, cursor at %d, in %d cells: %q", text, f.pos, w, line)
				}
			}
		}
	}
}

// Wrapped, a field breaks at spaces when possible and inside words longer
// than a line, dropping the space broken at; the cursor is drawn in place
// and its line reported, shown or not.
func TestFieldLines(t *testing.T) {
	tests := []struct {
		from   string
		w      int
		cursor bool
		want   []string
		at     int
	}{
		{"Refresh tokens without the race|", 16, true, []string{"Refresh tokens ", "without the ", "race" + end}, 2},
		{"Refresh tokens without| the race", 16, true, []string{"Refresh tokens ", "without" + cur + " the race"}, 1},
		{"Refresh |tokens", 10, true, []string{"Refresh ", cur + "tokens"}, 1},
		{"|", 10, true, []string{end}, 0},
		{"", 10, false, []string{""}, 0},
		{"abcdefghijkl|", 5, true, []string{"abcde", "fghij", "kl" + end}, 2},
		{"修复问题修复|", 5, true, []string{"修复", "问题", "修复" + end}, 2},
		{"one two |three", 7, false, []string{"one two", "three"}, 1},
		{"one two three|", 7, false, []string{"one two", "three"}, 1},
	}
	for _, tt := range tests {
		lines, at := fieldAt(tt.from, 1000).lines(tt.w, plainField, tt.cursor)
		for i := range lines {
			lines[i] = ansi.Strip(lines[i])
		}
		if strings.Join(lines, "/") != strings.Join(tt.want, "/") || at != tt.at {
			t.Errorf("%q in %d cells: %q, line %d; want %q, line %d", tt.from, tt.w, lines, at, tt.want, tt.at)
		}
	}
	f := newField("a修b复c问d题e 👩‍💻 fix token refresh, safely, between two tabs", 1000)
	for w := 2; w <= 20; w++ {
		for f.pos = 0; f.pos <= len(f.text); f.pos++ {
			lines, at := f.lines(w, plainField, true)
			for _, l := range lines {
				if lipgloss.Width(l) > w {
					t.Fatalf("cursor at %d, in %d cells: %q is wider", f.pos, w, ansi.Strip(l))
				}
			}
			if !strings.Contains(lines[at], cur) {
				t.Fatalf("cursor at %d, in %d cells: line %d, %q, has no cursor", f.pos, w, at, ansi.Strip(lines[at]))
			}
		}
	}
}
