package mcpserver

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samsar/attn/internal/docs"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/state"
)

// testHome is the made-up person's home, which the answers write as ~.
const testHome = "/Users/test"

// keysFixture is attn's default keys with the chief's rebound in
// config.yaml, which has more problems than an answer names, one of them
// with an escape sequence.
func keysFixture() model.KeyMap {
	bindings := keys.Defaults(state.Actions())
	i := slices.IndexFunc(bindings, func(b model.Binding) bool { return b.Name == keys.Chief })
	bindings[i].Keys, bindings[i].Yours = []string{"~", "K"}, true
	problems := []model.ConfigProblem{{Line: 3, Column: 3, Message: "there is no \"archivd\" \x1b[31m(did you mean archived?)\x1b[0m"}}
	for line := 4; line < 10; line++ {
		problems = append(problems, model.ConfigProblem{Line: line, Message: "theme takes auto, dark or light, not " + testHome + "/x"})
	}
	return model.KeyMap{
		Bindings: bindings, Reserved: keys.ReservedKeys(),
		Mouse: model.MouseWheel, Theme: model.ThemeAuto, StatusLine: model.StatusLineOn, View: model.ViewZen,
		Config: model.ConfigFile{Path: testHome + "/.attn/config.yaml", Exists: true, Yours: 1, Problems: problems, MoreProblems: 3},
	}
}

// explainCases are the calls of docs, keys and api whose answers the golden
// files hold, and the reads each makes: keys GET /v1/keys alone, docs and
// api nothing of the daemon's.
var explainCases = []toolCase{
	{"docs_contents", "docs", nil, nil},
	{"docs_page", "docs", map[string]any{"page": "security"}, nil},
	{"docs_words", "docs", map[string]any{"words": "report a vulnerability"}, nil},
	{"docs_section", "docs", map[string]any{"section": "readme#what-it-touches"}, nil},
	{"keys", "keys", nil, []string{"keys"}},
	{"keys_words", "keys", map[string]any{"words": "chief"}, []string{"keys"}},
	{"keys_key", "keys", map[string]any{"key": "~"}, []string{"keys"}},
	{"keys_view", "keys", map[string]any{"view": "chief"}, []string{"keys"}},
	{"api_operation", "api", map[string]any{"operation": "keys"}, nil},
	{"api_schema", "api", map[string]any{"schema": "Problem"}, nil},
}

// The docs, keys and api tools answer as their golden files have them,
// within their caps, reading only what they say.
func TestExplainTools(t *testing.T) {
	for _, tt := range explainCases {
		t.Run(tt.name, func(t *testing.T) {
			r := fixture()
			res := call(t, connectWith(t, r, "", Options{Home: testHome}), tt.tool, tt.args)
			checkGolden(t, tt.name, res)
			if !slices.Equal(r.reads, tt.reads) {
				t.Errorf("read %q, want %q", r.reads, tt.reads)
			}
			if limit := map[string]int{"docs": maxDocsAnswer, "keys": maxKeysAnswer, "api": maxAPIAnswer}[tt.tool]; structuredSize(t, res) > limit {
				t.Errorf("%d bytes of structured content, past %d", structuredSize(t, res), limit)
			}
		})
	}
}

// A section's answer, the contents and a search of words every page holds
// are within their caps, no section cut; a page's every section reads.
func TestDocsWithinCaps(t *testing.T) {
	x, err := docs.Load()
	if err != nil {
		t.Fatal(err)
	}
	cs := connectWith(t, fixture(), "", Options{Home: testHome})
	for _, p := range x.Pages {
		for _, s := range p.Sections {
			res := call(t, cs, "docs", map[string]any{"section": s.ID})
			var out docsOut
			if err := remarshal(res.StructuredContent, &out); err != nil {
				t.Fatal(err)
			}
			if res.IsError || out.Section == nil || out.Section.Cut || structuredSize(t, res) > maxSectionAnswer {
				t.Errorf("%s: error %v, cut %v, %d bytes", s.ID, res.IsError, out.Section != nil && out.Section.Cut, structuredSize(t, res))
			}
		}
	}
	for _, args := range []map[string]any{nil, {"words": "the attn agent board daemon"}, {"words": "a"}, {"page": "operations"}, {"page": "commands"}} {
		res := call(t, cs, "docs", args)
		var out docsOut
		if err := remarshal(res.StructuredContent, &out); err != nil {
			t.Fatal(err)
		}
		if size := structuredSize(t, res); res.IsError || size > maxDocsAnswer || slices.ContainsFunc(out.Pages, func(p docsPage) bool { return p.Cut }) {
			t.Errorf("docs %v: error %v, %d bytes, %+v", args, res.IsError, size, out.Pages)
		}
	}
}

// A long answer is cut to fit, saying so: a search keeps its best sections
// and counts the rest, a section ends at a line, the contents name what
// they left out.
func TestDocsCut(t *testing.T) {
	search := &docsSearch{Sections: []docsHit{{ID: "a", Lines: []string{strings.Repeat("x", 300)}}, {ID: "b", Lines: []string{strings.Repeat("y", 300)}}}}
	out := docsOut{Search: search}
	if err := fit(&out, 450, search.drop); err != nil {
		t.Fatal(err)
	}
	if len(search.Sections) != 1 || search.Sections[0].ID != "a" || search.More != 1 {
		t.Errorf("a cut search: %+v", search)
	}
	section := &docsSection{ID: "s", Text: "one\ntwo\n" + strings.Repeat("z", 100)}
	out = docsOut{Section: section}
	fits, err := json.Marshal(docsOut{Section: &docsSection{ID: "s", Text: "one\ntwo", Cut: true}})
	if err != nil {
		t.Fatal(err)
	}
	if err := fit(&out, len(fits), section.cut); err != nil {
		t.Fatal(err)
	}
	if section.Text != "one\ntwo" || !section.Cut {
		t.Errorf("a cut section: %+v", section)
	}
	pages := []docsPage{{Page: "a", Sections: []docsHeading{{ID: "a#x"}, {ID: "a#y"}}}, {Page: "b", Commands: []string{"attn"}}}
	if !cutContents(pages) || len(pages[1].Commands) != 0 || !pages[1].Cut || !cutContents(pages) || len(pages[0].Sections) != 1 || !pages[0].Cut {
		t.Errorf("cut contents: %+v", pages)
	}
}

// Each tool refuses what it can't answer, in words naming what it can.
func TestExplainErrors(t *testing.T) {
	cs := connectWith(t, fixture(), "", Options{Home: testHome})
	for _, tt := range []struct {
		name, tool string
		args       map[string]any
		want       string
	}{
		{"an unknown section", "docs", map[string]any{"section": "operations#ssh"}, "near it: operations#ssh-hosts"},
		{"a section and words", "docs", map[string]any{"section": "ui#keys", "words": "keys"}, "takes neither words nor page"},
		{"a section and a page", "docs", map[string]any{"section": "ui#keys", "page": "ui"}, "takes neither words nor page"},
		{"no word", "docs", map[string]any{"words": "- * ^"}, "holds no word"},
		{"an unknown page", "docs", map[string]any{"page": "roadmap"}, "page"},
		{"a key that isn't one", "keys", map[string]any{"key": "alt+x"}, `"alt+x" isn't a key attn takes`},
		{"an unknown view", "keys", map[string]any{"view": "inbox"}, "view"},
		{"an unknown operation", "api", map[string]any{"operation": "changeKey"}, "near it: changeKeys"},
		{"an unknown schema", "api", map[string]any{"schema": "Keymap"}, "attn's API has no schema Keymap"},
		{"an operation and a schema", "api", map[string]any{"operation": "keys", "schema": "KeyMap"}, "can't go together"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			res := call(t, cs, tt.tool, tt.args)
			if text := textOfResult(t, res); !res.IsError || !strings.Contains(text, tt.want) {
				t.Errorf("error %v, %q; want one saying %q", res.IsError, text, tt.want)
			}
		})
	}
}

// keys narrows by every word of a binding's name or label, by a key, and
// by a view, with its free keys; the path of config.yaml and its problems
// read from ~, cleaned.
func TestKeysNarrows(t *testing.T) {
	cs := connectWith(t, fixture(), "", Options{Home: testHome})
	get := func(args map[string]any) keysOut {
		t.Helper()
		var out keysOut
		if err := remarshal(call(t, cs, "keys", args).StructuredContent, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	names := func(out keysOut) []string {
		n := make([]string, 0, len(out.Bindings))
		for _, b := range out.Bindings {
			n = append(n, b.Name)
		}
		return n
	}
	all := get(nil)
	if len(all.Bindings) != len(keysFixture().Bindings) || all.Bindings[0].Views != nil || all.Config.Path != "~/.attn/config.yaml" {
		t.Errorf("every binding: %d, views %v, path %q", len(all.Bindings), all.Bindings[0].Views, all.Config.Path)
	}
	if p := all.Config.Problems; len(p) != maxProblems || strings.ContainsRune(p[0], 0x1b) || !strings.Contains(p[1], "~/x") || all.Config.MoreProblems != 5 {
		t.Errorf("problems %q, %d more", p, all.Config.MoreProblems)
	}
	if got := names(get(map[string]any{"words": "chief"})); !slices.Equal(got, []string{"view_chief", "view_memory", "chief", "open_chief_item", "answer_chief", "first_in_chief", "new_chief", "take_back_instructions", "accept_proposal", "decline_proposal"}) {
		t.Errorf("chief: %q", got)
	}
	chief := get(map[string]any{"words": "chief staff"})
	if b := chief.Bindings; len(b) != 1 || b[0].Name != "chief" || !b[0].Yours || !slices.Equal(b[0].Keys, []string{"~", "K"}) || !slices.Equal(b[0].Defaults, []string{"~", "`"}) {
		t.Errorf("chief: %+v", b)
	}
	if got := names(get(map[string]any{"words": "staff of"})); !slices.Equal(got, []string{"chief"}) {
		t.Errorf("by its label: %q", got)
	}
	tilde := get(map[string]any{"key": "~"})
	if b := tilde.Bindings; len(b) != 1 || !slices.Equal(b[0].Views, []string{"board", "chief"}) {
		t.Errorf("~: %+v", b)
	}
	view := get(map[string]any{"view": "chief"})
	if len(view.Free) == 0 || slices.Contains(view.Free, "K") || !slices.Contains(view.Free, "Z") {
		t.Errorf("the chief's view's free keys: %q", view.Free)
	}
	for _, b := range view.Bindings {
		if !slices.Contains(b.Views, "chief") {
			t.Errorf("%s doesn't act in the chief's view: %v", b.Name, b.Views)
		}
	}
	if got := names(get(map[string]any{"view": "board", "key": "K"})); !slices.Equal(got, []string{"chief"}) {
		t.Errorf("K on the board: %q", got)
	}
	if got := get(map[string]any{"words": "nothing binds this"}); len(got.Bindings) != 0 {
		t.Errorf("no binding: %+v", got.Bindings)
	}
}

// api lists every operation the spec has, in its order, with its
// conventions; every operation's answer and every schema's is within the
// cap, an operation's schemas left out largest first where it isn't.
func TestAPI(t *testing.T) {
	doc, err := openapi3.NewLoader().LoadFromFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, item := range doc.Paths.Map() {
		for _, op := range item.Operations() {
			want = append(want, op.OperationID)
		}
	}
	cs := connectWith(t, fixture(), "", Options{Home: testHome})
	res := call(t, cs, "api", nil)
	var list apiOut
	if err := remarshal(res.StructuredContent, &list); err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(list.Operations))
	for _, op := range list.Operations {
		got = append(got, op.ID)
		if res := call(t, cs, "api", map[string]any{"operation": op.ID}); res.IsError || structuredSize(t, res) > maxAPIAnswer {
			t.Errorf("%s: error %v, %d bytes", op.ID, res.IsError, structuredSize(t, res))
		}
	}
	if got[0] != "healthz" || !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
		t.Errorf("operations %q, want the spec's %q", got, want)
	}
	if !strings.Contains(list.Conventions, "snake_case") || structuredSize(t, res) > maxAPIAnswer {
		t.Errorf("conventions %q, %d bytes", list.Conventions, structuredSize(t, res))
	}

	sp, err := loadSpec()
	if err != nil {
		t.Fatal(err)
	}
	for name := range sp.schemas {
		if res := call(t, cs, "api", map[string]any{"schema": name}); res.IsError || structuredSize(t, res) > maxAPIAnswer {
			t.Errorf("schema %s: error %v, %d bytes", name, res.IsError, structuredSize(t, res))
		}
	}
	op, err := sp.operation("keys")
	if err != nil {
		t.Fatal(err)
	}
	op.Schemas["Small"] = map[string]any{"type": "string"}
	out := apiOut{Operation: op}
	if err := fit(&out, 2_000, op.drop); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(op.Dropped, []string{"KeyMap"}) || slices.Collect(maps.Keys(op.Schemas))[0] != "Small" {
		t.Errorf("dropped %q, kept %v", op.Dropped, slices.Collect(maps.Keys(op.Schemas)))
	}
}

// An answer that can't be cut within its cap is an error, never sent past
// it.
func TestFitRefuses(t *testing.T) {
	out := apiOut{Schema: &schemaOut{Name: "Big", Schema: map[string]any{"description": strings.Repeat("x", 100)}}}
	err := fit(&out, 50, func() bool { return false })
	if err == nil || !strings.Contains(err.Error(), "past the 50 this tool answers") {
		t.Errorf("an answer past its cap: %v", err)
	}
}

// The operation's schemas are those it names directly, one level: KeyMap,
// not the Binding it names in turn.
func TestAPIOperationSchemas(t *testing.T) {
	sp, err := loadSpec()
	if err != nil {
		t.Fatal(err)
	}
	op, err := sp.operation("changeKeys")
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(op.Schemas)); !slices.Contains(got, "KeyMap") || !slices.Contains(got, "KeyChange") || slices.Contains(got, "Binding") {
		t.Errorf("changeKeys names %q", got)
	}
	if _, err := parseSpec([]byte("openapi: 3.1.0\npaths: {}\n")); err == nil {
		t.Error("a spec with no operations parsed")
	}
	if _, err := parseSpec([]byte("paths:\n  /x:\n    get:\n      summary: no id\n")); err == nil {
		t.Error("an operation with no id parsed")
	}
}

func TestNameWords(t *testing.T) {
	for name, want := range map[string][]string{
		"changeKeys": {"change", "keys"}, "act": {"act"}, "stats_chief": {"stats", "chief"}, "KeyMap": {"key", "map"}, "callTool2": {"call", "tool2"},
	} {
		if got := nameWords(name); !slices.Equal(got, want) {
			t.Errorf("nameWords(%q) = %q, want %q", name, got, want)
		}
	}
}

// structuredSize is res's structured content as JSON, in bytes.
func structuredSize(t *testing.T, res *mcp.CallToolResult) int {
	t.Helper()
	b, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	return len(b)
}

func TestFitSectionExact(t *testing.T) {
	lines := make([]string, 400)
	for i := range lines {
		lines[i] = strings.Repeat("a", 80)
	}
	text := strings.Join(lines, "\n")
	outFast := docsOut{Note: "note", Section: &docsSection{ID: "s", Path: "p", Text: text}}
	outSlow := docsOut{Note: "note", Section: &docsSection{ID: "s", Path: "p", Text: text}}
	if err := fitSection(&outFast, maxSectionAnswer); err != nil {
		t.Fatal(err)
	}
	if err := fit(&outSlow, maxSectionAnswer, outSlow.Section.cut); err != nil {
		t.Fatal(err)
	}
	if outFast.Section.Text != outSlow.Section.Text || outFast.Section.Cut != outSlow.Section.Cut {
		t.Fatalf("fitSection differed from linear fit: len %d vs %d, cut %v vs %v",
			len(outFast.Section.Text), len(outSlow.Section.Text), outFast.Section.Cut, outSlow.Section.Cut)
	}
}

func BenchmarkFitSection500Lines(b *testing.B) {
	lines := make([]string, 500)
	for i := range lines {
		lines[i] = strings.Repeat("x", 80)
	}
	text := strings.Join(lines, "\n")
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		out := docsOut{Note: "note", Section: &docsSection{ID: "s", Path: "p", Text: text}}
		if err := fitSection(&out, maxSectionAnswer); err != nil {
			b.Fatal(err)
		}
	}
}
