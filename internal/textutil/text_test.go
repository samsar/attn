package textutil

import (
	"strings"
	"testing"
	"unicode/utf8"
	"unsafe"
)

func TestText(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		max     int
		want    string
		wantCut bool
	}{
		{"plain", "fix the parser", 0, "fix the parser", false},
		{"lines kept", "one\ntwo\n\nfour", 0, "one\ntwo\n\nfour", false},
		{"CR LF and a lone CR", "one\r\ntwo\rthree", 0, "one\ntwo\nthree", false},
		{"line and paragraph separators", "one\u2028two\u2029three", 0, "one\ntwo\nthree", false},
		{"a tab is four spaces", "\tif x {\n\t\treturn\n\t}", 0, "    if x {\n        return\n    }", false},
		{"SGR color, whole", "\x1b[1;31mFAIL\x1b[0m ok", 0, "FAIL ok", false},
		{"OSC 52 by BEL, and by ST", "a\x1b]52;c;aGVsbG8=\x07b\x1b]8;;http://x\x1b\\c", 0, "abc", false},
		{"C1 CSI", "x\u009b2Jy", 0, "xy", false},
		{"cursor moves", "x\x1b[2J\x1b[Hy", 0, "xy", false},
		{"an escape cut off", "x\x1b[31", 0, "x", false},
		{"other escapes", "a\x1bMb\x1b7c", 0, "abc", false},
		{"controls and bidi", "a\x00b\x7fc\u202ed\u2066e", 0, "abcde", false},
		{"invalid bytes", "ok\xffok", 0, "ok\ufffdok", false},
		{"trailing spaces and blank lines", "\n\n  indented  \n  \nlast   \n\n", 0, "  indented\n\nlast", false},
		{"cut at a line's end near the cap", "abcdefghijklmnop\nqr stuvwx", 20, "abcdefghijklmnop…", true},
		{"cut mid-line far from a line's end", "a\nbcdefghijklmnopqrstuvwxyz", 12, "a\nbcdefghij…", true},
		{"exactly the cap", "abc\nde", 6, "abc\nde", false},
		{"cut counts runes", "éééééé", 4, "ééé…", true},
		{"wide runes and emoji", "文字化け 🎉 ok", 0, "文字化け 🎉 ok", false},
		{"empty", "  \n\t\n", 0, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, cut := Text(tt.in, tt.max)
			if got != tt.want || cut != tt.wantCut {
				t.Errorf("Text(%q, %d) = %q, %v; want %q, %v", tt.in, tt.max, got, cut, tt.want, tt.wantCut)
			}
			if again, cutAgain := Text(got, tt.max); again != got || cutAgain {
				t.Errorf("not idempotent: Text(%q) = %q, cut %v", got, again, cutAgain)
			}
			if tt.max > 0 && utf8.RuneCountInString(got) > tt.max {
				t.Errorf("%d runes, over %d", utf8.RuneCountInString(got), tt.max)
			}
			if strings.ContainsAny(got, "\x1b\r\t\u009b") {
				t.Errorf("%q keeps a control", got)
			}
		})
	}
}

// What is kept of a long text mustn't keep all of it in memory, so Clean and Text
// return copies, of what they needn't change too.
func TestResultsAreCopies(t *testing.T) {
	long := strings.Repeat("x", 100) + " a title " + strings.Repeat("y", 100)
	part := long[101:108]
	text, _ := Text(part, 0)
	lone, _ := Text(long[100:109], 0) // its trailing space goes, the line stays a part
	for name, got := range map[string]string{"Clean": Clean(part, 0), "Text": text, "Text, of a lone line": lone} {
		if strings.TrimSpace(got) != "a title" {
			t.Errorf("%s: %q", name, got)
		}
		at := uintptr(unsafe.Pointer(unsafe.StringData(got)))
		from := uintptr(unsafe.Pointer(unsafe.StringData(long)))
		if at >= from && at < from+uintptr(len(long)) {
			t.Errorf("%s returned a part of the text it was given", name)
		}
	}
}
