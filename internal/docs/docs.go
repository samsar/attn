// Package docs is attn's own docs as this build has them, for attn mcp's
// docs tool: the public README, security policy, operations, interface and
// architecture pages, copied in by make docs, and a page of every command's
// help, generated from the command tree. Each page is split into sections
// at its headings, # to ###, which a search by words finds and a section's
// id reads whole.
package docs

import (
	"cmp"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode"
)

// pages is the pages as built in: make docs writes them, and a test holds
// each to its source.
//
//go:embed pages/*.md
var pages embed.FS

// Dir is where the pages are, from the repository's root.
const Dir = "internal/docs/pages"

// Names are the pages' names, in the order the contents lists them and a
// search breaks ties by. A page's file is its name with .md.
var Names = []string{"readme", "security", "operations", "agents", "ui", "architecture", "commands"}

// Commands is the page make docs writes from the command tree.
const Commands = "commands"

// MaxSection bounds a section's text, in bytes, which a test holds every
// page to: a longer one is split where it is written.
const MaxSection = 12_000

// Source is a page copied from the public docs, by name, never a glob.
type Source struct {
	Page string
	// Path is the page's source from the root of a tree whose public docs
	// are in public/; where there is no public/, the tree is the public one
	// itself, and Path is from public/.
	Path string
}

// Sources are the copied pages' sources: every page but Commands.
var Sources = []Source{
	{"readme", "public/README.md"},
	{"security", "public/SECURITY.md"},
	{"operations", "public/docs/operations.md"},
	{"agents", "public/docs/agents.md"},
	{"ui", "public/docs/ui.md"},
	{"architecture", "public/docs/architecture.md"},
}

// In is s's source in the tree at root: under public/ where it exists,
// else at the root.
func (s Source) In(root string) string {
	if _, err := os.Stat(filepath.Join(root, "public")); err == nil {
		return filepath.Join(root, s.Path)
	}
	return filepath.Join(root, strings.TrimPrefix(s.Path, "public/"))
}

// Page is one page, its title its # heading, and its sections in order.
type Page struct {
	Name     string
	Title    string
	Sections []*Section
}

// Section is a heading and what follows it up to the next heading.
type Section struct {
	// ID is page#anchor, the anchor GitHub gives the heading, which the
	// pages' own links use: operations#troubleshooting.
	ID    string
	Page  string
	Level int
	// Title is the heading as written; Path is the titles of the headings
	// it sits under, then its own.
	Title string
	Path  []string
	// Text is what follows the heading, as written, up to the next one.
	Text string
	// Subs are the sections directly under it.
	Subs []*Section

	heading, words []string
	lines          []string
}

// Index is every page and its sections, by id.
type Index struct {
	Pages []*Page
	byID  map[string]*Section
}

// Load is the index of the pages built in, made at its first use.
var Load = sync.OnceValues(func() (*Index, error) { return parse(pages) })

// parse indexes the pages in fsys, each Names' pages/<name>.md.
func parse(fsys fs.FS) (*Index, error) {
	x := &Index{byID: map[string]*Section{}}
	for _, name := range Names {
		b, err := fs.ReadFile(fsys, "pages/"+name+".md")
		if err != nil {
			return nil, fmt.Errorf("read the page %s: %w", name, err)
		}
		p, err := parsePage(name, string(b))
		if err != nil {
			return nil, err
		}
		x.Pages = append(x.Pages, p)
		for _, s := range p.Sections {
			x.byID[s.ID] = s
		}
	}
	return x, nil
}

// Page is the page called name.
func (x *Index) Page(name string) (*Page, bool) {
	for _, p := range x.Pages {
		if p.Name == name {
			return p, true
		}
	}
	return nil, false
}

// Section is the section of id.
func (x *Index) Section(id string) (*Section, bool) {
	s, ok := x.byID[id]
	return s, ok
}

// maxNear bounds the ids Near names.
const maxNear = 5

// Near is up to five ids whose anchors share a word with id's, as a
// search takes its words, for an id that names no section: those sharing
// the most first, then those of its page.
func (x *Index) Near(id string) []string {
	page, anchor, ok := strings.Cut(id, "#")
	if !ok {
		page, anchor = "", id
	}
	want := Query(anchor)
	type near struct {
		s      *Section
		shared int
	}
	var found []near
	for _, p := range x.Pages {
		for _, s := range p.Sections {
			_, a, _ := strings.Cut(s.ID, "#")
			shared := 0
			for _, w := range slices.Compact(slices.Sorted(slices.Values(Words(a)))) {
				if slices.Contains(want, w) {
					shared++
				}
			}
			if shared > 0 {
				found = append(found, near{s, shared})
			}
		}
	}
	ofPage := func(n near) int {
		if n.s.Page == page {
			return 1
		}
		return 0
	}
	slices.SortStableFunc(found, func(a, b near) int {
		return cmp.Or(cmp.Compare(b.shared, a.shared), cmp.Compare(ofPage(b), ofPage(a)))
	})
	ids := make([]string, 0, maxNear)
	for _, n := range found[:min(len(found), maxNear)] {
		ids = append(ids, n.s.ID)
	}
	return ids
}

// parsePage splits page name's text into its sections. Text before the
// first heading is a page's mistake.
func parsePage(name, text string) (*Page, error) {
	p := &Page{Name: name, Title: name}
	var (
		cur   *Section
		body  []string
		fence string
		// under is the latest section at each level, which a deeper one
		// sits under.
		under   [4]*Section
		anchors = map[string]int{}
	)
	end := func() {
		if cur != nil {
			cur.setText(strings.Join(body, "\n"))
		}
		body = body[:0]
	}
	for i, line := range strings.Split(text, "\n") {
		if fence == "" {
			if level, title, ok := heading(line); ok {
				end()
				cur = &Section{Page: name, Level: level, Title: title, ID: name + "#" + unique(anchors, Anchor(title))}
				cur.place(&under)
				if level == 1 && p.Title == name {
					p.Title = title
				}
				p.Sections = append(p.Sections, cur)
				continue
			}
		}
		fence = fenced(line, fence)
		if cur == nil && strings.TrimSpace(line) != "" {
			return nil, fmt.Errorf("the page %s has text before its first heading, at line %d", name, i+1)
		}
		body = append(body, line)
	}
	end()
	return p, nil
}

// place sets s's path from the latest section at each level above it,
// hangs it under the nearest, and makes it the latest at its own level.
func (s *Section) place(under *[4]*Section) {
	for l := 1; l < s.Level; l++ {
		if under[l] != nil {
			s.Path = append(s.Path, under[l].Title)
		}
	}
	s.Path = append(s.Path, s.Title)
	for l := s.Level - 1; l >= 1; l-- {
		if under[l] != nil {
			under[l].Subs = append(under[l].Subs, s)
			break
		}
	}
	under[s.Level] = s
	for l := s.Level + 1; l < len(under); l++ {
		under[l] = nil
	}
}

// setText sets s's text, and the words and lines a search reads.
func (s *Section) setText(text string) {
	s.Text = strings.Trim(text, "\n")
	s.heading = Words(strings.Join(s.Path, " "))
	s.words = Words(s.Text)
	for l := range strings.SplitSeq(s.Text, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			s.lines = append(s.lines, l)
		}
	}
}

// heading reads line as an ATX heading of level 1 to 3: up to three
// spaces, #, ## or ###, then a space and its title.
func heading(line string) (int, string, bool) {
	rest := strings.TrimLeft(line, " ")
	if len(line)-len(rest) > 3 {
		return 0, "", false
	}
	level := len(rest) - len(strings.TrimLeft(rest, "#"))
	title, spaced := strings.CutPrefix(rest[level:], " ")
	if level < 1 || level > 3 || !spaced || strings.TrimSpace(title) == "" {
		return 0, "", false
	}
	return level, strings.TrimSpace(title), true
}

// fenced is the code fence open after line, open being the one open
// before it ("" for none): a run of three or more ` or ~ opens one, and
// a run of its character at least as long, alone on its line, closes it.
func fenced(line, open string) string {
	rest := strings.TrimLeft(line, " ")
	if len(line)-len(rest) > 3 || rest == "" || (rest[0] != '`' && rest[0] != '~') {
		return open
	}
	run := rest[:len(rest)-len(strings.TrimLeft(rest, rest[:1]))]
	switch {
	case len(run) < 3:
		return open
	case open == "":
		return run
	case run[0] == open[0] && len(run) >= len(open) && strings.TrimSpace(rest[len(run):]) == "":
		return ""
	}
	return open
}

// Anchor is the anchor GitHub gives a heading: lower case, a space a -,
// and only letters, digits, - and _ kept.
func Anchor(title string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(title) {
		switch {
		case r == ' ':
			b.WriteByte('-')
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r):
			b.WriteRune(r)
		}
	}
	return b.String()
}

// unique is anchor as GitHub makes a page's repeats of it unique: the
// first as it is, then anchor-1, anchor-2.
func unique(seen map[string]int, anchor string) string {
	n := seen[anchor]
	seen[anchor]++
	if n == 0 {
		return anchor
	}
	return fmt.Sprintf("%s-%d", anchor, n)
}
