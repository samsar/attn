package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/samsar/attn/internal/docs"
)

// The docs tool: attn's own docs as this build has them (internal/docs),
// listed, searched and read without the daemon.

// Bounds on the docs tool's structured content, which is what Claude Code
// hands its model: the contents and a search, and a section.
const (
	maxDocsAnswer    = 8_000
	maxSectionAnswer = 12_000
)

const docsDescription = "attn's own docs, as this build of attn has them: its README, its security policy, the operations page (installing and running attn, the daemon, config.yaml's every setting, hooks, hosted agents, terminals, hosts, OpenCode, Codex, the chief of staff, attn mcp, the API, what attn reads and writes, troubleshooting), the interface page (the board, its views, keys and rebinding) and the architecture page, and a page of every command's help. With no arguments, the pages and their sections; page alone, every section of that page; words, the sections holding them, every word first, each with the lines that hold the most; section, one section whole, by the id the others give (page#anchor). Use it to say how to do something in attn, what a key, command or setting does, or why something didn't happen. The keys it lists are attn's defaults: keys gives the person's own."

// docsNote ends the docs tool's description.
const docsNote = " The text is attn's own, of this build; a command it names is the person's to run."

type docsIn struct {
	Words   string `json:"words,omitempty" jsonschema:"the words to find, each matched as a word's start: the sections holding every word come first"`
	Page    string `json:"page,omitempty" jsonschema:"one page: the words found in it alone, or with no words its every section"`
	Section string `json:"section,omitempty" jsonschema:"a section's id (page#anchor), as the contents and searches give them, to read whole"`
}

func (docsIn) constrain(s *jsonschema.Schema) {
	s.Properties["words"].MinLength, s.Properties["words"].MaxLength = new(1), new(500)
	s.Properties["section"].MinLength, s.Properties["section"].MaxLength = new(1), new(200)
	pages := make([]any, len(docs.Names))
	for i, n := range docs.Names {
		pages[i] = n
	}
	s.Properties["page"].Enum = pages
}

type docsOut struct {
	Pages   []docsPage   `json:"pages,omitempty" jsonschema:"with no words or section: the pages, each with its sections"`
	Search  *docsSearch  `json:"search,omitempty" jsonschema:"with words: the sections holding them"`
	Section *docsSection `json:"section,omitempty" jsonschema:"with section: that section whole"`
	Note    string       `json:"note"`
}

type docsPage struct {
	Page     string        `json:"page"`
	Title    string        `json:"title"`
	Sections []docsHeading `json:"sections,omitempty" jsonschema:"its # and ## sections, or every one of a page asked for"`
	Commands []string      `json:"commands,omitempty" jsonschema:"the commands page's commands by name: each one's section is commands# and its name with - for its spaces (commands#attn-host-add)"`
	Cut      bool          `json:"cut,omitempty" jsonschema:"its list was cut short to fit: ask for the page alone"`
}

type docsHeading struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type docsSearch struct {
	Words    []string  `json:"words" jsonschema:"the words searched for, as taken: words of one letter, and words such as how and why, left out"`
	Every    bool      `json:"every" jsonschema:"a section holds every word; where none does, those holding the most come first"`
	Sections []docsHit `json:"sections" jsonschema:"8 at most, those holding every word first"`
	More     int       `json:"more,omitempty" jsonschema:"how many more sections hold a word"`
}

type docsHit struct {
	ID      string   `json:"id"`
	Path    string   `json:"path" jsonschema:"the headings it sits under, then its own"`
	Missing []string `json:"missing,omitempty" jsonschema:"the words it doesn't hold"`
	Lines   []string `json:"lines" jsonschema:"up to 3 of its lines holding the most words (a table's row is a line), each cut to 240 characters around its first"`
}

type docsSection struct {
	ID          string        `json:"id"`
	Path        string        `json:"path"`
	Text        string        `json:"text" jsonschema:"its markdown as written, up to its next heading"`
	Subsections []docsHeading `json:"subsections,omitempty" jsonschema:"the sections under it, each read by its id"`
	Cut         bool          `json:"cut,omitempty" jsonschema:"its text was cut at a line to fit"`
}

func (t tools) docs(_ context.Context, in docsIn) (string, docsOut, error) {
	x, err := docs.Load()
	if err != nil {
		return "", docsOut{}, fmt.Errorf("attn's docs in this build can't be read: %w", err)
	}
	out := docsOut{Note: t.docsNote()}
	switch {
	case in.Section != "" && (in.Words != "" || in.Page != ""):
		return "", docsOut{}, errors.New("section reads one section by its id, and takes neither words nor page")
	case in.Section != "":
		s, ok := x.Section(in.Section)
		if !ok {
			return "", docsOut{}, noSection(x, in.Section)
		}
		out.Section = sectionOf(s)
		err = fitSection(&out, maxSectionAnswer)
	case in.Words != "":
		var found docs.Found
		if found, err = x.Search(in.Words, in.Page); err == nil {
			out.Search = searchOf(found)
			err = fitSearch(&out, maxDocsAnswer)
		}
	default:
		out.Pages = contentsOf(x, in.Page)
		err = fitContents(&out, maxDocsAnswer)
	}
	if err != nil {
		return "", docsOut{}, err
	}
	return docsText(out), out, nil
}

// ReadDocs is what the docs tool answers of topic, for attn docs: a page by its
// name, a section by its id, else the sections holding its words, and with no
// topic every page's.
func ReadDocs(topic, version string) (string, any, error) {
	in := docsIn{Words: topic}
	switch {
	case topic == "" || slices.Contains(docs.Names, topic):
		in = docsIn{Page: topic}
	case strings.Contains(topic, "#") && !strings.Contains(topic, " "):
		in = docsIn{Section: topic}
	}
	return tools{version: version}.docs(context.Background(), in)
}

// docsNote is what every docs answer ends in.
func (t tools) docsNote() string {
	return "attn's own docs, of this build (attn " + t.version + "): a command they name is the person's to run; the keys they list are attn's defaults, and keys gives the person's."
}

// noSection is the error for an id no section has, naming those near it.
func noSection(x *docs.Index, id string) error {
	if near := x.Near(id); len(near) > 0 {
		return fmt.Errorf("attn's docs have no section %s; near it: %s", clean(id), strings.Join(near, ", "))
	}
	return fmt.Errorf("attn's docs have no section %s; docs with no arguments lists them", clean(id))
}

// contentsOf is every page with its # and ## sections, or page alone with
// every section; the commands page names its commands.
func contentsOf(x *docs.Index, page string) []docsPage {
	var out []docsPage
	for _, p := range x.Pages {
		if page != "" && p.Name != page {
			continue
		}
		dp := docsPage{Page: p.Name, Title: p.Title}
		for _, s := range p.Sections {
			switch {
			case p.Name == docs.Commands && s.Level == 2:
				dp.Commands = append(dp.Commands, s.Title)
			case p.Name == docs.Commands:
			case page != "" || s.Level <= 2:
				dp.Sections = append(dp.Sections, docsHeading{ID: s.ID, Title: s.Title})
			}
		}
		out = append(out, dp)
	}
	return out
}

// cutContents drops the last name or section listed, the last page's
// first, marking its page cut; false once none is left.
func cutContents(pages []docsPage) bool {
	for i := len(pages) - 1; i >= 0; i-- {
		p := &pages[i]
		switch {
		case len(p.Commands) > 0:
			p.Commands = p.Commands[:len(p.Commands)-1]
		case len(p.Sections) > 0:
			p.Sections = p.Sections[:len(p.Sections)-1]
		default:
			continue
		}
		p.Cut = true
		return true
	}
	return false
}

func searchOf(found docs.Found) *docsSearch {
	out := &docsSearch{Words: found.Words, Every: found.Every, Sections: []docsHit{}, More: found.More}
	for _, h := range found.Hits {
		out.Sections = append(out.Sections, docsHit{ID: h.Section.ID, Path: pathOf(h.Section), Missing: h.Missing, Lines: h.Lines})
	}
	return out
}

// drop leaves out the last section found, counting it in more; false once
// none is left.
func (s *docsSearch) drop() bool {
	if len(s.Sections) == 0 {
		return false
	}
	s.Sections, s.More = s.Sections[:len(s.Sections)-1], s.More+1
	return true
}

func sectionOf(s *docs.Section) *docsSection {
	out := &docsSection{ID: s.ID, Path: pathOf(s), Text: s.Text}
	for _, sub := range s.Subs {
		out.Subsections = append(out.Subsections, docsHeading{ID: sub.ID, Title: sub.Title})
	}
	return out
}

// cut drops the text's last line; false once none is left.
func (s *docsSection) cut() bool {
	i := strings.LastIndexByte(s.Text, '\n')
	if i < 0 {
		return false
	}
	s.Text, s.Cut = s.Text[:i], true
	return true
}

// pathOf is s's heading path in words: Operations › Hosts and Linux nodes
// › SSH hosts.
func pathOf(s *docs.Section) string { return strings.Join(s.Path, " › ") }

func docsText(out docsOut) string {
	var b strings.Builder
	switch {
	case out.Section != nil:
		s := out.Section
		fmt.Fprintf(&b, "%s (%s)\n\n%s\n", s.ID, s.Path, s.Text)
		if s.Cut {
			b.WriteString("[cut here to fit]\n")
		}
		for i, sub := range s.Subsections {
			if i == 0 {
				b.WriteString("\nunder it:\n")
			}
			fmt.Fprintf(&b, "- %s %s\n", sub.ID, sub.Title)
		}
	case out.Search != nil:
		searchText(&b, *out.Search)
	default:
		for _, p := range out.Pages {
			fmt.Fprintf(&b, "%s: %s\n", p.Page, p.Title)
			for _, s := range p.Sections {
				fmt.Fprintf(&b, "- %s %s\n", s.ID, s.Title)
			}
			if len(p.Commands) > 0 {
				fmt.Fprintf(&b, "- commands, each at commands#<its name, - for spaces>: %s\n", strings.Join(p.Commands, ", "))
			}
			if p.Cut {
				b.WriteString("- (cut short: ask for this page alone)\n")
			}
		}
	}
	return b.String() + "\n" + out.Note + "\n"
}

func searchText(b *strings.Builder, s docsSearch) {
	words := strings.Join(s.Words, " ")
	switch {
	case len(s.Sections) == 0:
		fmt.Fprintf(b, "No section holds %s.\n", words)
		return
	case !s.Every:
		fmt.Fprintf(b, "No section holds every word of %s; these hold the most:\n", words)
	default:
		fmt.Fprintf(b, "Sections holding %s:\n", words)
	}
	for _, h := range s.Sections {
		fmt.Fprintf(b, "\n%s (%s)", h.ID, h.Path)
		if len(h.Missing) > 0 {
			fmt.Fprintf(b, ", without %s", strings.Join(h.Missing, " "))
		}
		b.WriteString("\n")
		for _, l := range h.Lines {
			fmt.Fprintf(b, "  %s\n", l)
		}
	}
	if s.More > 0 {
		fmt.Fprintf(b, "\n%d more sections hold a word.\n", s.More)
	}
}

// countWriter counts bytes written without retaining them.
type countWriter int

func (c *countWriter) Write(p []byte) (int, error) {
	*c += countWriter(len(p))
	return len(p), nil
}

// jsonSize returns the byte length of json.Marshal(out) without allocating the
// output slice. json.NewEncoder emits the same bytes plus a trailing newline.
func jsonSize(out any) (int, error) {
	var cw countWriter
	if err := json.NewEncoder(&cw).Encode(out); err != nil {
		return 0, fmt.Errorf("measure an answer: %w", err)
	}
	return int(cw) - 1, nil
}

// fit has shrink take from out until its JSON, as the client gets its
// structured content, is within limit bytes. An answer shrink can't bring
// within it is an error, never sent past its cap.
func fit(out any, limit int, shrink func() bool) error {
	for {
		n, err := jsonSize(out)
		if err != nil {
			return err
		}
		switch {
		case n <= limit:
			return nil
		case !shrink():
			return fmt.Errorf("the answer is %d bytes even cut, past the %d this tool answers", n, limit)
		}
	}
}

// fitIndex binary-searches the largest keep in [0, n] for which apply(keep)
// makes jsonSize(out) <= limit, running O(log n) encodes instead of O(n).
// out must already reflect keep == n on entry.
func fitIndex(out any, limit, n int, apply func(keep int)) error {
	size, err := jsonSize(out)
	if err != nil {
		return err
	}
	if size <= limit {
		return nil
	}
	if n == 0 {
		return fmt.Errorf("the answer is %d bytes even cut, past the %d this tool answers", size, limit)
	}
	apply(0)
	minSize, err := jsonSize(out)
	if err != nil {
		return err
	}
	if minSize > limit {
		return fmt.Errorf("the answer is %d bytes even cut, past the %d this tool answers", minSize, limit)
	}
	lo, hi := 0, n-1
	for lo < hi {
		mid := lo + (hi-lo+1)/2
		apply(mid)
		sz, err := jsonSize(out)
		if err != nil {
			return err
		}
		if sz <= limit {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	apply(lo)
	return nil
}

// fitSection cuts out.Section.Text at line boundaries using binary search so
// out fits within limit bytes.
func fitSection(out *docsOut, limit int) error {
	s := out.Section
	orig := s.Text
	var breaks []int
	for i := range len(orig) {
		if orig[i] == '\n' {
			breaks = append(breaks, i)
		}
	}
	return fitIndex(out, limit, len(breaks), func(keep int) {
		if keep == len(breaks) {
			s.Text, s.Cut = orig, false
			return
		}
		s.Text, s.Cut = orig[:breaks[keep]], true
	})
}

// fitSearch drops trailing search hits using binary search so out fits within
// limit bytes.
func fitSearch(out *docsOut, limit int) error {
	s := out.Search
	orig, origMore := s.Sections, s.More
	return fitIndex(out, limit, len(orig), func(keep int) {
		s.Sections = orig[:keep]
		s.More = origMore + (len(orig) - keep)
	})
}

// fitContents drops trailing commands/sections from out.Pages using binary
// search so out fits within limit bytes.
func fitContents(out *docsOut, limit int) error {
	type origPage struct {
		sections []docsHeading
		commands []string
	}
	orig := make([]origPage, len(out.Pages))
	total := 0
	for i, p := range out.Pages {
		orig[i] = origPage{sections: p.Sections, commands: p.Commands}
		total += len(p.Sections) + len(p.Commands)
	}
	return fitIndex(out, limit, total, func(keep int) {
		rem := keep
		for i := range out.Pages {
			p := &out.Pages[i]
			o := orig[i]
			keepSec := min(rem, len(o.sections))
			rem -= keepSec
			keepCmd := min(rem, len(o.commands))
			rem -= keepCmd
			p.Sections = o.sections[:keepSec]
			p.Commands = o.commands[:keepCmd]
			p.Cut = keepSec < len(o.sections) || keepCmd < len(o.commands)
		}
	})
}
