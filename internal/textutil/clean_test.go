package textutil

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestClean(t *testing.T) {
	tests := []struct {
		name string
		in   string
		max  int
		want string
	}{
		{"plain", "fix token refresh race", 0, "fix token refresh race"},
		{"SGR color", "\x1b[31mred\x1b[0m title", 0, "[31mred[0m title"},
		{"OSC 52 clipboard write ended by BEL", "a\x1b]52;c;aGVsbG8=\x07b", 0, "a]52;c;aGVsbG8=b"},
		{"CSI 2J clear", "x\x1b[2Jy", 0, "x[2Jy"},
		{"C1 CSI", "x\u009b2Jy", 0, "x2Jy"},
		{"other C1", "a\u0085b\u009fc", 0, "abc"},
		{"DEL and NUL", "a\x7fb\x00c", 0, "abc"},
		{"newlines and tabs", "line one\nline two\r\n\tindented", 0, "line one line two   indented"},
		{"bidi overrides", "abc\u202edcba\u202c \u2066x\u2069 \u200e\u200f", 0, "abcdcba x"},
		{"Arabic letter mark", "a\u061cb", 0, "ab"},
		{"byte order mark", "\ufefftitle\ufeff", 0, "title"},
		{"line and paragraph separators", "one\u2028two\u2029three", 0, "one two three"},
		{"invalid bytes", "ok\xff\xfeok", 0, "ok\ufffd\ufffdok"},
		{"trimmed", "  \t padded \n ", 0, "padded"},
		{"truncated", "abcdefghij", 5, "abcd…"},
		{"exactly the cap", "abcde", 5, "abcde"},
		{"truncation counts runes", "ééééééé", 4, "ééé…"},
		{"no space before the ellipsis", "abc defgh", 5, "abc…"},
		{"cap of one", "abc", 1, "…"},
		{"empty", "", 3, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Clean(tt.in, tt.max); got != tt.want {
				t.Errorf("Clean(%q, %d) = %q, want %q", tt.in, tt.max, got, tt.want)
			}
		})
	}
}

// OneLine sanitizes like Clean but keeps spaces and length.
func TestOneLine(t *testing.T) {
	tests := []struct{ in, want string }{
		{"  padded  ", "  padded  "},
		{"two\nlines\tand a tab", "two lines and a tab"},
		{"\x1b[31mred\u202e", "[31mred"},
		{strings.Repeat("é", 300), strings.Repeat("é", 300)},
	}
	for _, tt := range tests {
		if got := OneLine(tt.in); got != tt.want {
			t.Errorf("OneLine(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestLogValue(t *testing.T) {
	if got := LogValue("ok/path"); got != "ok/path" {
		t.Errorf("LogValue clean = %q", got)
	}
	if got := LogValue("a\r\nb\x1b[31mc"); got != "a  b[31mc" {
		t.Errorf("LogValue dirty = %q", got)
	}
	if got := LogError(nil); got != "" {
		t.Errorf("LogError(nil) = %q", got)
	}
	gotSlice := LogSlice([]string{"pid:1\n2", "ok"})
	if len(gotSlice) != 2 || gotSlice[0] != "pid:1 2" || gotSlice[1] != "ok" {
		t.Errorf("LogSlice = %q", gotSlice)
	}
}

func TestCleanIsIdempotent(t *testing.T) {
	for _, in := range []string{
		"\x1b]52;c;x\x07 hello\n\tworld  ",
		"abc defgh",
		"a\xffb\u202ec",
		strings.Repeat("ab ", 100),
	} {
		for _, maxRunes := range []int{0, 1, 5, 10} {
			once := Clean(in, maxRunes)
			if twice := Clean(once, maxRunes); twice != once {
				t.Errorf("Clean(Clean(%q, %d)) = %q, want %q", in, maxRunes, twice, once)
			}
		}
	}
}

func FuzzClean(f *testing.F) {
	for _, seed := range []string{"", "plain", "\x1b[2J", "\u009b31m", "a\nb\tc", "\xff\xfe", "\u202ex\u2069", "  é  ", "\ufeff\u2028\u061c"} {
		f.Add(seed, 8)
	}
	f.Fuzz(func(t *testing.T, s string, maxRunes int) {
		maxRunes %= 300
		got := Clean(s, maxRunes)
		if !utf8.ValidString(got) {
			t.Fatalf("Clean(%q) = %q is not valid UTF-8", s, got)
		}
		for _, r := range got {
			if forbidden(r) || lineBreak(r) {
				t.Fatalf("Clean(%q) = %q keeps %U", s, got, r)
			}
		}
		if maxRunes > 0 && utf8.RuneCountInString(got) > maxRunes {
			t.Fatalf("Clean(%q, %d) = %q is longer than the cap", s, maxRunes, got)
		}
		if again := Clean(got, maxRunes); again != got {
			t.Fatalf("Clean is not idempotent on %q: %q then %q", s, got, again)
		}
	})
}

func BenchmarkOneLineASCII(b *testing.B) {
	s := "Fix sqlite WAL read pool contention during hourly prune"
	b.ReportAllocs()
	for range b.N {
		_ = OneLine(s)
	}
}

func BenchmarkTildeNoMatch(b *testing.B) {
	s := "/var/log/attn/daemon.log: status ok with 12 active agents"
	b.ReportAllocs()
	for range b.N {
		_ = Tilde(s, "/Users/sam")
	}
}

func BenchmarkTextASCII(b *testing.B) {
	s := "Summary of changes:\n- Added read-only pool\n- Added missing SQLite indexes\n- Verified under -race"
	b.ReportAllocs()
	for range b.N {
		_, _ = Text(s, 500)
	}
}
