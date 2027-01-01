package library

import (
	"regexp"
	"strings"

	"github.com/samsar/attn/internal/textutil"
)

// maxTitle and maxAbout bound a title and a paragraph, in runes: a list shows a
// line of each.
const (
	maxTitle = 120
	maxAbout = 240
)

var (
	heading = regexp.MustCompile(`^ {0,3}#{1,6}[ \t]+(.*?)[ \t]*#*[ \t]*$`)
	// marker begins a list's item or a quote's line.
	marker = regexp.MustCompile(`^\s*(?:[-*+]|\d{1,9}[.)]|>)[ \t]+`)
	rule   = regexp.MustCompile(`^ {0,3}(?:-[ \t]*){3,}$|^ {0,3}(?:\*[ \t]*){3,}$|^ {0,3}(?:_[ \t]*){3,}$`)
	// marks are what markdown puts around words: a link's address, and bold and
	// code.
	link  = regexp.MustCompile(`!?\[([^\]\n]*)\]\([^)\s]*\)`)
	marks = regexp.MustCompile("\\*\\*|__|`+")
)

// Title is the title of an item called name whose text is text: its first heading,
// else its name.
func Title(name, text string) string {
	for l := range prose(text) {
		if h := heading.FindStringSubmatch(l); h != nil && plain(h[1], maxTitle) != "" {
			return plain(h[1], maxTitle)
		}
	}
	return name
}

// about is text's first paragraph on one line, or, of a list, its first item;
// "" for none.
func about(text string) string {
	var lines []string
	for l := range prose(text) {
		blank := strings.TrimSpace(l) == "" || heading.MatchString(l) || rule.MatchString(l)
		switch {
		case blank && len(lines) == 0:
			continue
		case blank, len(lines) > 0 && marker.MatchString(l):
			return plain(strings.Join(lines, " "), maxAbout)
		}
		lines = append(lines, strings.TrimSpace(marker.ReplaceAllString(l, "")))
	}
	return plain(strings.Join(lines, " "), maxAbout)
}

// prose yields text's lines but for its code blocks', each a blank line, as a
// block ends the paragraph above it.
func prose(text string) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		fence := ""
		for l := range strings.Lines(text) {
			l = strings.TrimRight(l, "\r\n")
			bare := strings.TrimSpace(l)
			switch {
			case fence != "":
				if strings.HasPrefix(bare, fence) {
					fence = ""
				}
				l = ""
			case strings.HasPrefix(bare, "```"), strings.HasPrefix(bare, "~~~"):
				fence, l = bare[:3], ""
			}
			if !yield(l) {
				return
			}
		}
	}
}

// plain is s without markdown's marks, safe to draw, at most limit runes.
func plain(s string, limit int) string {
	return textutil.Clean(marks.ReplaceAllString(link.ReplaceAllString(s, "$1"), ""), limit)
}
