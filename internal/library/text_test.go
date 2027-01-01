package library

import (
	"strings"
	"testing"
)

func TestTitleAndAbout(t *testing.T) {
	for _, c := range []struct{ name, text, title, about string }{
		{"a heading and a paragraph", "# Comments\n\nPrefer none;\nshort if any.\n\nNot this.", "Comments", "Prefer none; short if any."},
		{"nothing", "", "", ""},
		{"no heading", "Prefer none.\n", "", "Prefer none."},
		{"a paragraph before the heading", "First.\n\n## Then a heading ##\n", "Then a heading", "First."},
		{"two headings", "# One\n## Two\ntext", "One", "text"},
		{"a list", "# Checks\n\n- Run the tests\n  to the end\n- Lint\n", "Checks", "Run the tests to the end"},
		{"a numbered list", "# Steps\n1. Plan\n2. Build", "Steps", "Plan"},
		{"marks", "# **Bold** `code`\n\nSee [the docs](https://example.com/x) and __this__.", "Bold code", "See the docs and this."},
		{"a heading in a code block", "```sh\n# not a title\n```\n# Title\n\n```\ncode\n```\n\nText.", "Title", "Text."},
		{"a code block after a line", "Run it:\n```\nmake\n```\nmore", "", "Run it:"},
		{"a rule", "# T\n\n---\n\nText", "T", "Text"},
		{"not a heading", "#hashtag\n", "", "#hashtag"},
		{"an empty heading", "#  \n# Real\n", "Real", ""},
		{"line ends of Windows", "# T\r\n\r\nOne\r\ntwo\r\n", "T", "One two"},
		{"control characters", "# T\x1b[31mred\n\na\x07b\u202ec", "T[31mred", "abc"},
	} {
		if got := Title("", c.text); got != c.title {
			t.Errorf("%s: title %q, want %q", c.name, got, c.title)
		}
		if got := about(c.text); got != c.about {
			t.Errorf("%s: about %q, want %q", c.name, got, c.about)
		}
	}
	if got := []rune(about(strings.Repeat("word ", 200))); len(got) > maxAbout || got[len(got)-1] != '…' {
		t.Errorf("a long paragraph: %d runes", len(got))
	}
}
