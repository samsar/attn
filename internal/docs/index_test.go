package docs

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// testPages are made-up pages, one for each name, which the search tests
// read.
var testPages = map[string]string{
	"agents":   "# Agents\n",
	"readme":   "# attn\n\nA board of your agents.\n\n## Install\n\nmake build, then attn.\n",
	"security": "# Security\n\n## Reporting\n\nWrite to us.\n",
	"operations": `# Operations

Running attn.

## The daemon

The daemon starts with any command. It keeps the board.

### Logs

It writes what it does to a file; at debug, every request.

## Hosts and Linux nodes

### SSH hosts

| Symptom | Fix |
|---|---|
| offline since 14:02 | ssh <destination> by hand once |

A host that needs you is asked again every 15 minutes.

## Troubleshooting

The daemon isn't answering: any attn command starts it. Rebinding a key that doesn't take: attn keys check.
`,
	"ui":           "# Interface\n\n## Keys\n\nThe chief's key is ~.\n\n### Rebinding\n\nOn the board, ? opens the keys: select one, press r, then the new key. The chief rebinds like any.\n",
	"architecture": "# Architecture\n\n## The node\n\nThe node runs the agents.\n",
	"commands":     "# Commands\n\n## attn host add\n\nPut attn on a host.\n",
}

func testIndex(t *testing.T) *Index {
	t.Helper()
	fsys := fstest.MapFS{}
	for name, text := range testPages {
		fsys["pages/"+name+".md"] = &fstest.MapFile{Data: []byte(text)}
	}
	x, err := parse(fsys)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

// A page splits at its headings, # to ###, outside code fences alone: a #
// in a code block is a line of its section. Each section's id is GitHub's
// anchor for its heading, a repeat's numbered; its path is the headings it
// sits under; its subsections are those directly under it.
func TestSections(t *testing.T) {
	page := strings.Join([]string{
		"# The `attn` home",
		"intro",
		"## What lives in `ATTN_HOME`",
		"```sh",
		"# a comment, not a heading",
		"## nor this",
		"```",
		"~~~~",
		"```",
		"### still code",
		"~~~~",
		"#### a fourth level is text",
		"#not a heading",
		"## status_line: on | off",
		"### Repeat",
		"one",
		"### Repeat",
		"two",
		"   ## Indented three",
		"    ## Indented four is code",
	}, "\n")
	p, err := parsePage("ops", page)
	if err != nil {
		t.Fatal(err)
	}
	ids, paths := make([]string, 0, len(p.Sections)), make([]string, 0, len(p.Sections))
	for _, s := range p.Sections {
		ids = append(ids, s.ID)
		paths = append(paths, strings.Join(s.Path, " › "))
	}
	if want := []string{
		"ops#the-attn-home", "ops#what-lives-in-attn_home", "ops#status_line-on--off", "ops#repeat", "ops#repeat-1", "ops#indented-three",
	}; !slices.Equal(ids, want) {
		t.Errorf("ids %q, want %q", ids, want)
	}
	if want := "The `attn` home › status_line: on | off › Repeat"; paths[4] != want {
		t.Errorf("a repeat's path %q, want %q", paths[4], want)
	}
	if p.Title != "The `attn` home" {
		t.Errorf("title %q", p.Title)
	}
	code := p.Sections[1].Text
	for _, line := range []string{"# a comment, not a heading", "## nor this", "### still code", "#### a fourth level is text", "#not a heading"} {
		if !strings.Contains(code, line) {
			t.Errorf("the section lost %q:\n%s", line, code)
		}
	}
	if subs := p.Sections[2].Subs; len(subs) != 2 || subs[0].ID != "ops#repeat" || subs[1].ID != "ops#repeat-1" {
		t.Errorf("the subsections of %s: %v", p.Sections[2].ID, subs)
	}
	if got := p.Sections[5].Text; got != "    ## Indented four is code" {
		t.Errorf("the last section's text %q", got)
	}
	if _, err := parsePage("bad", "text first\n# then a heading\n"); err == nil {
		t.Error("a page with text before its first heading parsed")
	}
}

func TestAnchor(t *testing.T) {
	for title, want := range map[string]string{
		"SSH hosts":                   "ssh-hosts",
		"attn mcp":                    "attn-mcp",
		"What lives in `ATTN_HOME`":   "what-lives-in-attn_home",
		"config.yaml":                 "configyaml",
		"Hosts and Linux nodes":       "hosts-and-linux-nodes",
		"What `attn doctor` says":     "what-attn-doctor-says",
		"Moving a session in — 2":     "moving-a-session-in--2",
		"Zen and full (ctrl+z)":       "zen-and-full-ctrlz",
		"attn host add":               "attn-host-add",
		"Recovery after a restart.":   "recovery-after-a-restart",
		"Ünïcode letters stay":        "ünïcode-letters-stay",
		"the API: `GET /v1/doctor`":   "the-api-get-v1doctor",
		"keys: <name>: <key>":         "keys-name-key",
		"Tabs & splits":               "tabs--splits",
		"what's free, and what isn't": "whats-free-and-what-isnt",
	} {
		if got := Anchor(title); got != want {
			t.Errorf("Anchor(%q) = %q, want %q", title, got, want)
		}
	}
}

// A search takes each word as a word's start, answers the sections holding
// every word first, then those holding the most, saying whether any holds
// them all; weighs a word in the heading path over one in the text; drops
// one-letter words and stop words unless they are all it has; takes FTS5's
// syntax as words; narrows to a page; and finds nothing where nothing
// holds a word.
func TestSearch(t *testing.T) {
	x := testIndex(t)
	for _, tt := range []struct {
		name, q, page string
		// first are the first hits, in order.
		first []string
		every bool
		words []string
	}{
		{name: "a word's start", q: "rebind", first: []string{"ui#rebinding", "operations#troubleshooting"}, every: true, words: []string{"rebind"}},
		{name: "every word first", q: "rebind chief", first: []string{"ui#rebinding", "operations#troubleshooting", "ui#keys"}, every: true},
		{name: "the most where none holds every word", q: "rebind nowhere", first: []string{"ui#rebinding", "operations#troubleshooting"}, every: false},
		{name: "the heading weighs more", q: "daemon", first: []string{"operations#the-daemon", "operations#logs", "operations#troubleshooting"}, every: true},
		{name: "a question's words", q: "How do I rebind the chief's key?", first: []string{"ui#rebinding", "ui#keys", "operations#troubleshooting"}, every: true,
			words: []string{"rebind", "chief", "key"}},
		{name: "only stop words", q: "how is it", first: []string{"operations#troubleshooting"}, every: false, words: []string{"how", "is", "it"}},
		{name: "FTS5's syntax as words", q: `"ssh" host* NEAR(hand) -once ^asked col:minutes`, first: []string{"operations#ssh-hosts"}, every: false,
			words: []string{"ssh", "host", "near", "hand", "once", "asked", "col", "minutes"}},
		{name: "a page", q: "daemon", page: "readme"},
		{name: "nothing", q: "zebra"},
		{name: "case folded", q: "LINUX", first: []string{"operations#hosts-and-linux-nodes", "operations#ssh-hosts"}, every: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			found, err := x.Search(tt.q, tt.page)
			if err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, h := range found.Hits {
				ids = append(ids, h.Section.ID)
			}
			if len(ids) < len(tt.first) || !slices.Equal(ids[:len(tt.first)], tt.first) || (tt.first == nil && ids != nil) || (ids != nil && found.Every != tt.every) {
				t.Errorf("found %q (every word: %v), want first %q (%v)", ids, found.Every, tt.first, tt.every)
			}
			if tt.words != nil && !slices.Equal(found.Words, tt.words) {
				t.Errorf("searched for %q, want %q", found.Words, tt.words)
			}
		})
	}
	found, err := x.Search("rebind chief", "")
	if err != nil {
		t.Fatal(err)
	}
	if h := found.Hits; len(h) < 3 || h[0].Missing != nil || !slices.Equal(h[1].Missing, []string{"chief"}) || !slices.Equal(h[2].Missing, []string{"rebind"}) {
		t.Errorf("the words each hit misses: %+v", h)
	}
	if _, err := x.Search("daemon", "nowhere"); err == nil || !strings.Contains(err.Error(), "readme, security, operations") {
		t.Errorf("an unknown page: %v", err)
	}
	if _, err := x.Search("- * ^", ""); err == nil {
		t.Error("a query with no word searched")
	}
}

// A query keeps 16 words of 64 runes at most, as a recall does.
func TestQueryBounds(t *testing.T) {
	words := Query(strings.Repeat("word ", 10) + strings.Repeat("x", 100) + " " + strings.Join(strings.Fields("aa bb cc dd ee ff gg hh"), " "))
	if len(words) > 16 || slices.ContainsFunc(words, func(w string) bool { return len([]rune(w)) > 64 }) {
		t.Errorf("query %q", words)
	}
	if !slices.Contains(words, strings.Repeat("x", 64)) {
		t.Errorf("a long word isn't cut to 64 runes: %q", words)
	}
}

// A hit's lines are up to three of those holding the most words, in the
// section's order, a long one cut to 240 runes around its first hit, a
// table row whole; more counts the sections past the eighth.
func TestHitLines(t *testing.T) {
	long := strings.Repeat("filler ", 60) + "needle in the middle " + strings.Repeat("padding ", 60)
	page := "# Lines\n\n## Here\n\nneedle one\nnothing\n| needle | thread | row |\nneedle thread two\n" + long + "\nneedle thread three\n"
	p, err := parsePage("lines", page)
	if err != nil {
		t.Fatal(err)
	}
	lines := p.Sections[1].linesHolding([]string{"needle", "thread"})
	if len(lines) != 3 || lines[0] != "| needle | thread | row |" || lines[1] != "needle thread two" || lines[2] != "needle thread three" {
		t.Errorf("lines %q", lines)
	}
	cut := excerpt(long, []string{"needle"})
	if n := len([]rune(cut)); n > maxLineRunes || !strings.HasPrefix(cut, "…") || !strings.HasSuffix(cut, "…") || !strings.Contains(cut, "needle in the middle") {
		t.Errorf("a long line cut to %d runes: %q", n, cut)
	}

	var many strings.Builder
	many.WriteString("# Many\n")
	for i := range MaxHits + 3 {
		many.WriteString("\n## Part " + strings.Repeat("i", i+1) + "\n\nthe needle\n")
	}
	x := testIndex(t)
	mp, err := parsePage("operations", many.String())
	if err != nil {
		t.Fatal(err)
	}
	x.Pages[2] = mp
	found, err := x.Search("needle", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(found.Hits) != MaxHits || found.More != 3 {
		t.Errorf("%d hits, %d more; want %d and 3", len(found.Hits), found.More, MaxHits)
	}
}

// An id that names no section has near ones: those sharing a word, the
// most first.
func TestNear(t *testing.T) {
	x := testIndex(t)
	if s, ok := x.Section("operations#ssh-hosts"); !ok || s.Path[1] != "Hosts and Linux nodes" {
		t.Fatalf("operations#ssh-hosts: %v", s)
	}
	if near := x.Near("operations#hosts"); !slices.Equal(near, []string{"operations#hosts-and-linux-nodes", "operations#ssh-hosts"}) {
		t.Errorf("near operations#hosts: %q", near)
	}
	if near := x.Near("ui#the-daemon"); !slices.Equal(near, []string{"operations#the-daemon"}) {
		t.Errorf("near ui#the-daemon: %q", near)
	}
	if near := x.Near("zebra"); len(near) != 0 {
		t.Errorf("near zebra: %q", near)
	}
}
