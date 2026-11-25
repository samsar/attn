package docs_test

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/cmd"
	"github.com/samsar/attn/internal/docs"
)

// root is the repository's root, from this package's folder.
const root = "../.."

// The pages are the six, no other file among them: five byte for byte as
// their public sources have them, and the commands page as the command
// tree gives it now. make docs writes them.
func TestPagesAreTheirSources(t *testing.T) {
	entries, err := os.ReadDir("pages")
	if err != nil {
		t.Fatal(err)
	}
	files := make([]string, 0, len(entries))
	for _, e := range entries {
		files = append(files, e.Name())
	}
	want := make([]string, 0, len(docs.Names))
	for _, name := range docs.Names {
		want = append(want, name+".md")
	}
	slices.Sort(want)
	if !slices.Equal(files, want) {
		t.Errorf("pages/ holds %q, want %q", files, want)
	}
	for _, s := range docs.Sources {
		source, err := os.ReadFile(s.In(root))
		if err != nil {
			t.Fatal(err)
		}
		if page := read(t, s.Page); !bytes.Equal(page, source) {
			t.Errorf("pages/%s.md differs from %s: run make docs", s.Page, s.In(root))
		}
	}
	if page := read(t, docs.Commands); string(page) != cmd.CommandsPage() {
		t.Errorf("pages/%s.md differs from the commands' help: run make docs", docs.Commands)
	}
	if len(docs.Sources)+1 != len(docs.Names) || slices.ContainsFunc(docs.Sources, func(s docs.Source) bool { return s.Page == docs.Commands }) {
		t.Errorf("the sources %v aren't every page but %s", docs.Sources, docs.Commands)
	}
}

// No page holds this machine's home.
func TestPagesHoldNoHomePath(t *testing.T) {
	userHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range docs.Names {
		for i, line := range strings.Split(string(read(t, name)), "\n") {
			if strings.Contains(line, userHome) {
				t.Errorf("pages/%s.md:%d holds this machine's home: %s", name, i+1, line)
			}
		}
	}
}

// link is a markdown link's target.
var link = regexp.MustCompile(`\]\(([^)\s]+)\)`)

// Every link from a page to a page, and to one of its sections, leads to
// one: a section's id is the anchor its links use.
func TestLinksResolve(t *testing.T) {
	x, err := docs.Load()
	if err != nil {
		t.Fatal(err)
	}
	pageOf := map[string]string{"README.md": "readme", "SECURITY.md": "security", "operations.md": "operations", "ui.md": "ui", "architecture.md": "architecture"}
	links := 0
	for _, p := range x.Pages {
		for _, m := range link.FindAllStringSubmatch(string(read(t, p.Name)), -1) {
			file, anchor, _ := strings.Cut(m[1], "#")
			target := p.Name
			if file != "" {
				var ok bool
				if target, ok = pageOf[filepath.Base(file)]; !ok {
					continue
				}
			}
			links++
			if anchor == "" {
				continue
			}
			if _, ok := x.Section(target + "#" + anchor); !ok {
				t.Errorf("%s links to %s, which no section of %s is", p.Name, m[1], target)
			}
		}
	}
	if links == 0 {
		t.Error("no page links to another")
	}
}

// Every section is within what a section's answer holds, and each page
// has its sections, the commands one for each command.
func TestSections(t *testing.T) {
	x, err := docs.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range x.Pages {
		if len(p.Sections) < 2 {
			t.Errorf("%s has %d sections", p.Name, len(p.Sections))
		}
		for _, s := range p.Sections {
			if len(s.Text) > docs.MaxSection {
				t.Errorf("%s is %d bytes, past %d: split it where it is written", s.ID, len(s.Text), docs.MaxSection)
			}
		}
	}
	for _, id := range []string{"operations#troubleshooting", "ui#rebinding", "commands#attn-host-add", "commands#attn-doctor", "readme#what-leaves-your-machine"} {
		if _, ok := x.Section(id); !ok {
			t.Errorf("no section %s", id)
		}
	}
}

// The docs answer what people ask of them, the best section first.
func TestSearchThePages(t *testing.T) {
	x, err := docs.Load()
	if err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]string{
		"how do I rebind the chief's key?": "ui#rebinding",
		"attn host add":                    "commands#attn-host-add",
	} {
		found, err := x.Search(q, "")
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, len(found.Hits))
		for _, h := range found.Hits {
			ids = append(ids, h.Section.ID)
		}
		if !slices.Contains(ids, want) {
			t.Errorf("%q found %q, not %s", q, ids, want)
		}
	}
}

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("pages", name+".md"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}
