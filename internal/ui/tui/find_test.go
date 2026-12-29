package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
	wordrule "github.com/samsar/attn/internal/words"
)

// drawnLines is rows without their styles, a line each.
func drawnLines(rows []recordRow) string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = ansi.Strip(r.text)
	}
	return strings.Join(out, "\n")
}

// Records of findRecords, by what holds "lexer" in them.
const (
	recPrompt = "100.0" // the prompt says it
	recReply  = "300.0"
	recFolded = "400.0" // line 3 of an output, folded
	recMiddle = "600.0" // line 75 of an output of 120, past what its record holds
	recLong   = "800.0" // a message, past the characters its record holds
	recLast   = "1000.0"
)

// findRecords is a made-up conversation with "lexer" in six records, two of
// them past what the record holds, which long has whole.
func findRecords() (records []model.Record, long map[string]wordrule.Part) {
	at := func(m int) time.Time { return testNow.Add(time.Duration(m-60) * time.Minute) }
	output := make([]string, 120)
	for i := range output {
		output[i] = fmt.Sprintf("ok   widget/case%03d  0.0%ds", i+1, i%9+1)
	}
	output[74] = "FAIL widget/case075  lexer_test.go:214: two commas in a row"
	call := func(id string, m int, input string, lines []string) model.Record {
		res := &model.ToolResult{Lines: len(lines), Head: lines[:min(len(lines), 40)]}
		return model.Record{ID: id, At: at(m), Kind: model.RecordTool, Tool: &model.ToolCall{Name: "Bash", Input: input, Result: res}}
	}
	plan := make([]string, 90)
	for i := range plan {
		plan[i] = fmt.Sprintf("%d. a step of the plan, which says what to change and how to tell that it worked.", i+1)
	}
	plan[80] = "81. The Lexer goes last: it is the only part that nothing covers."
	shown := strings.Join(plan[:50], "\n")
	records = []model.Record{
		{ID: recPrompt, At: at(1), Kind: model.RecordPrompt, Text: "Why does the lexer read two commas as one?\nLook before you change anything."},
		{ID: "200.0", At: at(2), Kind: model.RecordText, Text: "I'll look at how it reads a separator."},
		{ID: recReply, At: at(3), Kind: model.RecordText, Text: "The lexer skips every separator it meets, and lexers don't count them. That is the bug."},
		call(recFolded, 4, "git status --short", []string{" M widget/parser.go", " M widget/parser_test.go", " M widget/lexer.go", "?? notes.md"}),
		{ID: "500.0", At: at(5), Kind: model.RecordText, Text: "Now the tests."},
		call(recMiddle, 6, "go test ./widget/... -v", output),
		{ID: "700.0", At: at(7), Kind: model.RecordPrompt, Text: "One fails. What is the plan?"},
		{ID: recLong, At: at(8), Kind: model.RecordText, Text: shown, Cut: true},
		{ID: "900.0", At: at(9), Kind: model.RecordPrompt, Text: "Fine, go on."},
		{ID: recLast, At: at(10), Kind: model.RecordText, Text: "Done: the lexer counts separators now."},
		{ID: "1100.0", At: at(11), Kind: model.RecordText, Text: "Nothing else changed."},
	}
	return records, map[string]wordrule.Part{
		recMiddle: {Text: strings.Join(output, "\n"), Shown: strings.Join(output[:40], "\n")},
		recLong:   {Text: strings.Join(plan, "\n"), Shown: shown},
	}
}

// findModel is an agent's transcript of findRecords at w×h, at its end, after
// pressed.
func findModel(t *testing.T, w, h int, pressed ...string) (Model, *fakeAPI) {
	t.Helper()
	m, api := apiModel(t, cardFixture(t), w, h)
	race := m.board.Columns[0].Rows[1]
	records, long := findRecords()
	api.transcripts, api.long = map[string][]model.Record{transcriptKey(race.ID, ""): records}, long
	return switchBy(t, press(t, m, "j"), append([]string{"t"}, pressed...)...), api
}

// typeFind types text into a transcript's search box, and lets the moment pass
// after which it is searched for.
func typeFind(t *testing.T, m Model, text string) Model {
	t.Helper()
	var timers []timedMsg
	for _, r := range text {
		var cmd tea.Cmd
		m, cmd = pressCmd(t, m, string(r))
		m, timers = settleTimers(t, m, cmd)
	}
	return findDue(t, m, timers)
}

// findDue delivers the search due among timers.
func findDue(t *testing.T, m Model, timers []timedMsg) Model {
	t.Helper()
	due, ok := timerOf[findDueMsg](timers)
	if !ok {
		t.Fatal("no search is due")
	}
	next, cmd := m.Update(due.msg)
	return settle(t, next.(Model), cmd)
}

func atRecord(m Model) string {
	r, _ := m.shownTranscript().selected()
	return r.ID
}

func inZen(t *testing.T, m Model, api *fakeAPI) Model {
	t.Helper()
	api.view = model.ViewZen
	return refetched(t, m, api)
}

// Golden frames of a search in a transcript: typed, kept, with nothing found,
// and at a match past what an output or a message shows, full and in zen.
func TestFindGolden(t *testing.T) {
	up := func(n int) []string { return strings.Split(strings.Repeat("N ", n-1)+"N", " ") }
	for _, tc := range []struct {
		name    string
		w, h    int
		typed   string
		pressed []string
		zen     bool
	}{
		{name: "find_typing_120x32", w: 120, h: 32, typed: "lexer"},
		{name: "find_typing_80x24", w: 80, h: 24, typed: "lexer"},
		{name: "find_none_120x32", w: 120, h: 32, typed: "zebra"},
		{name: "find_message_120x32", w: 120, h: 32, typed: "lexer", pressed: append([]string{"enter"}, up(1)...)},
		{name: "find_message_80x24", w: 80, h: 24, typed: "lexer", pressed: append([]string{"enter"}, up(1)...)},
		{name: "find_output_120x32", w: 120, h: 32, typed: "lexer", pressed: append([]string{"enter"}, up(2)...)},
		{name: "find_output_80x24", w: 80, h: 24, typed: "lexer", pressed: append([]string{"enter"}, up(2)...)},
		{name: "find_output_80x20", w: 80, h: 20, typed: "lexer", pressed: append([]string{"enter"}, up(2)...)},
		{name: "find_first_120x32", w: 120, h: 32, typed: "lexer", pressed: append([]string{"enter"}, up(5)...)},
		{name: "find_wrapped_120x32", w: 120, h: 32, typed: "lexer", pressed: []string{"enter", "n"}},
		{name: "find_zen_typing_120x32", w: 120, h: 32, typed: "lexer", zen: true},
		{name: "find_zen_120x32", w: 120, h: 32, typed: "lexer", pressed: append([]string{"enter"}, up(2)...), zen: true},
		{name: "find_zen_80x24", w: 80, h: 24, typed: "lexer", pressed: append([]string{"enter"}, up(2)...), zen: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, api := findModel(t, tc.w, tc.h, "/")
			if tc.zen {
				m = inZen(t, m, api)
			}
			m = switchBy(t, typeFind(t, m, tc.typed), tc.pressed...)
			golden(t, tc.name, m)
			fitsTheWindow(t, m)
		})
	}
}

// marksOn is the words marked in m's transcript: those of the match selected,
// on the accent, and the others, bold in it, each with the row it is on.
func marksOn(t *testing.T, m Model) (here, others []string) {
	t.Helper()
	screen := emulate(m.View().Content, m.w, m.h)
	top := m.bodyTop() + tabRows
	_, h := m.tabContentSize()
	for y := top; y < top+h; y++ {
		var word strings.Builder
		var into *[]string
		end := func() {
			if into != nil {
				*into = append(*into, word.String())
			}
			word.Reset()
			into = nil
		}
		for x := 1 + gutter; x < m.w; x++ {
			cell := screen.CellAt(x, y)
			var kind *[]string
			switch {
			case cell == nil || cell.Content == "›" || cell.Content == "":
			case sameColor(cell.Style.Bg, m.pal.accent):
				kind = &here
			case sameColor(cell.Style.Fg, m.pal.accent) && cell.Style.Attrs != 0:
				kind = &others
			}
			if kind != into {
				end()
				into = kind
			}
			if kind != nil {
				word.WriteString(cell.Content)
			}
		}
		end()
	}
	return here, others
}

func wantAt(t *testing.T, what string, m Model, record, count string) {
	t.Helper()
	if at, said := atRecord(m), m.shownTranscript().foundCount(); at != record || said != count {
		t.Errorf("%s: at %s, %q; want %s, %q", what, at, said, record, count)
	}
}

// A search goes to the match nearest above where / was pressed, or below where
// none is above, and looks from there again as the words change; Enter keeps
// it, and Esc drops it and goes back to where you were, following again if you
// were.
func TestFindGoesToTheNearest(t *testing.T) {
	m, api := findModel(t, 120, 32)
	if !m.open.transcript.following {
		t.Fatal("not following")
	}
	m = typeFind(t, press(t, m, "/"), "lexer")
	wantAt(t, "from the end", m, recLast, "6 of 6 · 2 in tool calls")
	if m.open.transcript.following {
		t.Error("going to a match leaves it following")
	}
	if m = switchBy(t, m, "enter"); m.open.transcript.find.search.typing || !strings.Contains(locationWords(m), "/lexer · 6 of 6 · 2 in tool calls") {
		t.Errorf("Enter: the location bar %q", locationWords(m))
	}
	if m = switchBy(t, m, "esc"); !m.open.transcript.following || atRecord(m) != "1100.0" || m.open.transcript.find.search.on() || m.open.id == "" {
		t.Errorf("Esc: at %s, following %v", atRecord(m), m.open.transcript.following)
	}

	// From the middle, the nearest above; from the top, the first below.
	m = switchBy(t, m, "k", "k", "k", "k")
	at := *m.shownTranscript()
	if at.following {
		t.Fatal("still following")
	}
	from := atRecord(m)
	m = typeFind(t, press(t, m, "/"), "separator")
	wantAt(t, "from "+from, m, recReply, "2 of 3")
	for _, k := range []string{"backspace", "backspace"} { // "separat": the same
		m = switchBy(t, m, k)
	}
	m = typeFind(t, m, "ors")
	wantAt(t, "typed on, none above", m, recLast, "1 of 1")
	m = switchBy(t, m, "esc")
	if now := m.shownTranscript(); atRecord(m) != from || now.off != at.off || now.following {
		t.Errorf("Esc: at %s, row %d; want %s, row %d", atRecord(m), now.off, from, at.off)
	}
	m = typeFind(t, press(t, switchBy(t, m, "g"), "/"), "tests")
	wantAt(t, "from the top", m, "500.0", "1 of 1")

	// Nothing typed, or found, is where you were.
	m = switchBy(t, m, "esc")
	m = typeFind(t, press(t, m, "/"), "lexer")
	wantAt(t, "on one", m, recPrompt, "1 of 6 · 2 in tool calls")
	m = typeFind(t, m, "x")
	wantAt(t, "nothing found", m, recPrompt, "no match")
	for range "lexerx" {
		m = switchBy(t, m, "backspace")
	}
	if f := m.shownTranscript().find; !f.search.typing || len(f.query) != 0 || atRecord(m) != recPrompt || m.shownTranscript().foundCount() != "" {
		t.Errorf("emptied: %+v", f)
	}
	if m = switchBy(t, m, "enter"); m.shownTranscript().find.search.typing || m.open.id == "" {
		t.Error("Enter on nothing doesn't close the box")
	}
	for _, q := range api.matchQueries {
		if q.Session != "" || q.Item != "" {
			t.Errorf("searched %+v", q)
		}
	}
}

// Typing searches once, for the words as they are when it stops; signs alone
// for nothing.
func TestFindWaitsForTheWords(t *testing.T) {
	m, api := findModel(t, 120, 32, "/")
	m = typeFind(t, m, "lexer")
	if len(api.matchQueries) != 1 || api.matchQueries[0].Search != "lexer" {
		t.Errorf("asked %+v", api.matchQueries)
	}
	for _, k := range []string{"ctrl+u", "-", "-"} {
		m = switchBy(t, m, k)
	}
	if len(api.matchQueries) != 1 || m.shownTranscript().foundCount() != "no match" {
		t.Errorf("signs: asked %+v, said %q", api.matchQueries, m.shownTranscript().foundCount())
	}

	// An answer to words since changed is dropped, and its search stopped.
	m, _ = findModel(t, 120, 32, "/")
	m = send(t, m, tea.PasteMsg{Content: "lexer"})
	tv := m.shownTranscript()
	next, cmd := m.Update(findDueMsg{gen: tv.find.gen})
	m = next.(Model)
	stopped := make(chan struct{})
	flight := m.finding
	cancel := flight.cancel
	flight.cancel = func() { cancel(); close(stopped) }
	m = send(t, m, key("x"))
	select {
	case <-stopped:
	default:
		t.Error("typing on doesn't stop the search in flight")
	}
	if m.finding != nil {
		t.Error("a stopped search is still in flight")
	}
	if m = settle(t, m, cmd); m.shownTranscript().find.have {
		t.Errorf("took what other words found: %+v", m.shownTranscript().find.found)
	}
}

// n goes down through the matches and N up, both around the ends, saying so.
// ↑ and ↓ do as you type.
func TestFindSteps(t *testing.T) {
	m, _ := findModel(t, 120, 32, "/")
	m = typeFind(t, m, "lexer")
	m = switchBy(t, m, "up")
	wantAt(t, "↑", m, recLong, "5 of 6 · 2 in tool calls")
	m = switchBy(t, m, "down")
	wantAt(t, "↓", m, recLast, "6 of 6 · 2 in tool calls")
	m = switchBy(t, m, "enter", "n")
	wantAt(t, "n at the last", m, recPrompt, "1 of 6 · 2 in tool calls · from the top again")
	for i, want := range []string{recReply, recFolded, recMiddle, recLong, recLast} {
		m = switchBy(t, m, "n")
		wantAt(t, "n", m, want, fmt.Sprintf("%d of 6 · 2 in tool calls", i+2))
	}
	m = switchBy(t, m, "g", "N")
	wantAt(t, "N at the first", m, recLast, "6 of 6 · 2 in tool calls · from the end again")
	m = switchBy(t, m, "k") // moving on drops what n said
	wantAt(t, "k", m, "900.0", "6 matches · 2 in tool calls")
	m = switchBy(t, m, "N")
	wantAt(t, "N between two", m, recLong, "5 of 6 · 2 in tool calls")
	m = switchBy(t, m, "j", "n")
	wantAt(t, "n between two", m, recLast, "6 of 6 · 2 in tool calls")

	m = switchBy(t, m, "esc")
	m = typeFind(t, press(t, m, "/"), "fine")
	m = switchBy(t, m, "enter", "n")
	wantAt(t, "the only one", m, "900.0", "1 of 1 · no other match")
	if m = switchBy(t, m, "esc", "n", "N"); m.shownTranscript().find.note != "" || !m.open.transcript.following {
		t.Error("n without a search does something")
	}
}

// Where a match's words run past the screen, n and N go on through it before
// they leave it.
func TestFindStepsWithinAMatch(t *testing.T) {
	m, api := findModel(t, 80, 24)
	race := m.board.Columns[0].Rows[1]
	lines := make([]string, 100)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %d", i)
	}
	lines[2], lines[4], lines[50], lines[98] = "zebra 1", "zebra 2", "zebra 3", "zebra 4"
	records := []model.Record{
		{ID: "1.0", Kind: model.RecordText, Text: "a zebra before"},
		{ID: "2.0", Kind: model.RecordText, Text: strings.Join(lines, "\n")},
		{ID: "3.0", Kind: model.RecordText, Text: "a zebra after"},
	}
	api.transcripts[transcriptKey(race.ID, "")] = records
	m = typeFind(t, press(t, switchBy(t, m, "esc", "t", "g"), "/"), "zebra")
	m = switchBy(t, m, "enter")
	shown := func() (at string, words []string) {
		here, _ := marksOn(t, m)
		return atRecord(m), here
	}
	for i, want := range []struct {
		key, record string
		first       string
		marks       int
	}{
		{"n", "2.0", "zebra 1", 2}, {"n", "2.0", "zebra 3", 1}, {"n", "2.0", "zebra 4", 1}, {"n", "3.0", "a zebra after", 1},
		{"N", "2.0", "zebra 4", 1}, {"N", "2.0", "zebra 3", 1}, {"N", "2.0", "zebra 2", 2}, {"N", "1.0", "a zebra before", 1},
	} {
		m = switchBy(t, m, want.key)
		at, marks := shown()
		if at != want.record || len(marks) != want.marks || !strings.Contains(stripped(m), want.first) {
			t.Errorf("%d, %s: at %s, %d marks; want %s, %d with %q\n%s", i, want.key, at, len(marks), want.record, want.marks, want.first, stripped(m))
		}
	}
}

// Every match on screen has its words marked, the one selected on the accent.
// A tool's output holding them is unfolded while the match is gone to, with
// the lines past what its record holds, and folded again as you leave, unless
// you had unfolded it; folded, what hides them is marked.
func TestFindMarks(t *testing.T) {
	m, _ := findModel(t, 120, 40, "/")
	m = switchBy(t, typeFind(t, m, "lexer"), "enter", "g")
	here, others := marksOn(t, m)
	if got := strings.Join(here, "|"); got != "lexer" {
		t.Errorf("the match selected: %q", got)
	}
	if got := strings.Join(others, "|"); got != "lexer|lexers|… +3 lines|… +119 lines" {
		t.Errorf("the others: %q", got)
	}
	m = switchBy(t, m, "n", "n") // the folded output
	if here, _ := marksOn(t, m); atRecord(m) != recFolded || strings.Join(here, "|") != "lexer" || !strings.Contains(stripped(m), "?? notes.md") {
		t.Errorf("at %s, %q\n%s", atRecord(m), here, stripped(m))
	}
	m = switchBy(t, m, "n") // past what the record holds
	screen := stripped(m)
	if here, _ := marksOn(t, m); atRecord(m) != recMiddle || strings.Join(here, "|") != "lexer_test" && strings.Join(here, "|") != "lexer" ||
		!strings.Contains(screen, "… 32 lines") || !strings.Contains(screen, "case075  lexer_test.go:214") || !strings.Contains(screen, "… 43 more lines, not shown here") {
		t.Errorf("at %s, %q\n%s", atRecord(m), here, screen)
	}
	if strings.Contains(screen, "?? notes.md") {
		t.Errorf("the match left is still unfolded:\n%s", screen)
	}
	// Enter folds it, and unfolds it for good.
	if m = switchBy(t, m, "enter"); strings.Contains(stripped(m), "case075") || !strings.Contains(stripped(m), "… +119 lines · ⏎ shows them") {
		t.Errorf("Enter:\n%s", stripped(m))
	}
	if m = switchBy(t, m, "enter", "n", "N", "n"); !m.shownTranscript().expanded[recMiddle] {
		t.Error("one you unfolded is folded as you leave")
	}
	// Without the search nothing is marked, and it stays unfolded.
	m = switchBy(t, m, "N", "esc", "g")
	if here, others := marksOn(t, m); len(here)+len(others) != 0 {
		t.Errorf("marked without a search: %q, %q", here, others)
	}
}

// Words past what the lines show of a call or an output are marked where they
// are cut, and shown in the match gone to.
func TestFindMarksWhatIsCut(t *testing.T) {
	m := boardModel(t, cardFixture(t), 120, 32)
	long := strings.Repeat("word ", 20)
	draw := func(typed string, tool model.ToolCall, past *model.Passage, whole bool) string {
		l := recordLook{whole: whole, query: wordrule.Parse(typed), mark: m.pal.found().Transform(func(s string) string { return "[" + s + "]" }), past: past}
		return drawnLines(m.recordLines(model.Record{Kind: model.RecordTool, Tool: &tool}, 50, l))
	}
	head := func(lines ...string) *model.ToolResult { return &model.ToolResult{Lines: len(lines), Head: lines} }
	for _, tc := range []struct {
		name          string
		tool          model.ToolCall
		past          *model.Passage
		folded, whole string
	}{
		{"the end of a call", model.ToolCall{Name: "Bash", Input: long + "zebra", Result: head("ok")}, nil,
			"wo[…]", "[zebra])"},
		{"what a call doesn't show", model.ToolCall{Name: "Write", Input: "a.go", Result: head("ok")}, &model.Passage{Input: true, Line: 4, Of: 9, Lines: []string{"a", "zebra", "b"}},
			"Write(a.go)[…]", "… 2 lines\n       a\n       [zebra]\n       b\n       … 3 more lines of what it was given\n  ⎿  ok"},
		{"the end of a line", model.ToolCall{Name: "Bash", Result: head(long + "zebra")}, nil,
			"wo[…]", "word word [zebra]"},
		{"a line cut before it", model.ToolCall{Name: "Bash", Result: head("a line…")}, &model.Passage{Line: 1, Of: 1, Lines: []string{"…a zebra"}},
			"[… cut short here]", "a line…\n       …a [zebra]"},
		{"output too long to hold", model.ToolCall{Name: "Bash", Result: &model.ToolResult{TooLong: true, Bytes: 3_000_000}}, &model.Passage{Line: 8, Of: 8, Lines: []string{"zebra"}},
			"too long to show]", "too long to show\n       … 7 lines\n       [zebra]"},
		{"a folded line", model.ToolCall{Name: "Bash", Result: head("a", "b", "zebra")}, nil,
			"[… +2 lines]", "b\n       [zebra]"},
		{"a path over a line's end", model.ToolCall{Name: "Bash", Result: head("a", "docs", "images")}, nil,
			"a\n       [… +2 lines]", "a\n       [docs]\n       [images]"},
		{"a path over the end of the line that shows", model.ToolCall{Name: "Bash", Result: head("docs", "images", "a")}, nil,
			"[docs]\n       [… +2 lines]", "[docs]\n       [images]\n       a"},
		{"a path over a line's end past it", model.ToolCall{Name: "Bash", Result: head("a")}, &model.Passage{Line: 2, Of: 3, Lines: []string{"docs", "images"}},
			"[… cut short here]", "a\n       [docs]\n       [images]"},
	} {
		typed := "zebra"
		if strings.HasPrefix(tc.name, "a path") {
			typed = "docs/images"
		}
		if got := draw(typed, tc.tool, tc.past, false); !strings.Contains(got, tc.folded) {
			t.Errorf("%s, folded, lacks %q:\n%s", tc.name, tc.folded, got)
		}
		if got := draw(typed, tc.tool, tc.past, true); !strings.Contains(got, tc.whole) {
			t.Errorf("%s, whole, lacks %q:\n%s", tc.name, tc.whole, got)
		}
	}
}

// Marking words changes nothing of a text but their style, however it is
// broken into lines.
func TestMarksKeepTheText(t *testing.T) {
	texts := []string{
		"", "comma", "a comma,  two  commas and a\n\n  comma-separated list: 文字化け comma🎉 comma",
		"  leading comma\ntrailing comma  \n" + strings.Repeat("comma", 30) + " Çomma", "a comma\u00a0stuck to it\u2003comma",
	}
	for _, text := range texts {
		for _, w := range []int{1, 2, 7, 20, 80} {
			marks := recordLook{query: wordrule.Parse("comma"), mark: palette{}.found()}
			spans := []span{{text: text}, {text: "(comma " + text + ")"}}
			if got, want := drawnLines(marks.wrap(w, spans...)), drawnLines(recordLook{}.wrap(w, spans...)); got != want {
				t.Errorf("%q in %d:\n%q\nwant\n%q", text, w, got, want)
			}
			line, _ := marks.cut(w, spans[1])
			plain, _ := recordLook{}.cut(w, spans[1])
			if got, want := drawnLines(line), drawnLines(plain); got != want {
				t.Errorf("%q cut to %d: %q, want %q", text, w, got, want)
			}
		}
	}
	bracketed := recordLook{query: wordrule.Parse("comma two"), mark: palette{}.found().Transform(func(s string) string { return "[" + s + "]" })}
	if got, want := drawnLines(bracketed.wrap(11, span{text: "a comma, two commas and two"})), "a [comma],\n[two] [commas]\nand [two]"; got != want {
		t.Errorf("marked %q, want %q", got, want)
	}
}

// What a live transcript writes is added to the count, its words marked at
// once, and moves nothing.
func TestFindTakesWhatIsWritten(t *testing.T) {
	m, api := findModel(t, 120, 32, "/")
	race := m.board.Columns[0].Rows[1]
	m = switchBy(t, typeFind(t, m, "lexer"), "enter")
	off := m.open.transcript.off
	key := transcriptKey(race.ID, "")
	added := []model.Record{{ID: "1200.0", Kind: model.RecordText, Text: "One more: the lexer again."},
		{ID: "1300.0", Kind: model.RecordTool, Tool: &model.ToolCall{Name: "Read", Input: "lexer.go"}}}
	api.transcripts[key] = append(api.transcripts[key], added...)
	next, cmd := m.Update(transcriptMsg{agent: race.ID, gen: m.open.transcript.gen, follow: true, from: m.open.transcript.end, t: model.Transcript{Records: added, End: "13"}})
	m = settle(t, next.(Model), cmd)
	if _, others := marksOn(t, m); len(others) == 0 || atRecord(m) != recLast || m.open.transcript.off != off {
		t.Errorf("at %s, row %d (was %d); others marked %q", atRecord(m), m.open.transcript.off, off, others)
	}
	next, cmd = m.Update(findDueMsg{gen: m.open.transcript.find.gen})
	m, timers := settleTimers(t, next.(Model), cmd)
	wantAt(t, "written since", m, recLast, "6 of 8 · 3 in tool calls")
	if last := api.matchQueries[len(api.matchQueries)-1]; last.After != "11" {
		t.Errorf("asked %+v, want what came after the last answer", last)
	}
	if due, ok := timerOf[findDueMsg](timers); !ok || due.d != findAgain {
		t.Errorf("the next is due %v", due.d)
	}
	m = switchBy(t, m, "n")
	wantAt(t, "n", m, "1200.0", "7 of 8 · 3 in tool calls")
}

// An answer from where the last one stopped has again an earlier call that got
// its result since, which counts once; one of the whole transcript replaces
// what was found.
func TestFindTakesAnswers(t *testing.T) {
	match := func(ids ...string) (out []model.Match) {
		for _, id := range ids {
			record, tool := strings.CutSuffix(id, "t")
			out = append(out, model.Match{Record: record, Tool: tool})
		}
		return out
	}
	ids := func(f transcriptFind) (out []string) {
		for _, m := range f.found.Matches {
			out = append(out, m.Record)
		}
		return out
	}
	first := model.Matches{Matches: match("90.0", "100.0t", "100.2"), Total: 5, InTools: 2, End: "a"}
	for _, tc := range []struct {
		name           string
		before, answer model.Matches
		fresh          bool
		want           string
		total, inTools int
		tooLong        int
	}{
		{"for other words", first, model.Matches{Matches: match("7.0"), Total: 1, End: "b"}, true, "7.0", 1, 0, 0},
		{"nothing new", first, model.Matches{End: "a"}, false, "90.0 100.0 100.2", 5, 2, 0},
		{"new ones", first, model.Matches{Matches: match("100.10", "2000.0t"), Total: 2, InTools: 1, End: "b"}, false, "90.0 100.0 100.2 100.10 2000.0", 7, 3, 0},
		{"a call again", first, model.Matches{Matches: match("100.0t", "101.0"), Total: 2, InTools: 1, End: "b"}, false, "90.0 100.0 100.2 101.0", 6, 2, 0},
		{"another transcript", first, model.Matches{Matches: match("7.0"), Total: 1, End: "b", Reset: true}, false, "7.0", 1, 0, 0},
		{"a transcript gone", first, model.Matches{Missing: true}, false, "", 0, 0, 0},
		{"the rest of one cut short", model.Matches{Matches: match("7.0"), Total: 1, End: "a", More: true, TooLong: 2}, model.Matches{Matches: match("8.0"), Total: 1, End: "b", TooLong: 1}, false, "7.0 8.0", 2, 0, 3},
	} {
		f := transcriptFind{found: tc.before, have: true, fresh: tc.fresh}
		f.take(tc.answer)
		if got := strings.Join(ids(f), " "); got != tc.want || f.found.Total != tc.total || f.found.InTools != tc.inTools || f.found.TooLong != tc.tooLong {
			t.Errorf("%s: %q, %d in all, %d in tools, %d too long; want %q, %d, %d, %d", tc.name, got, f.found.Total, f.found.InTools, f.found.TooLong, tc.want, tc.total, tc.inTools, tc.tooLong)
		}
	}
}

// A match that isn't loaded is read with the records around it, a third of the
// way down; Esc goes back the same way.
func TestFindReadsFarMatches(t *testing.T) {
	m, api := findModel(t, 120, 32)
	race := m.board.Columns[0].Rows[1]
	records := longTranscript(600)
	records[100].Text, records[300].Text, records[450].Text = "a zebra", "a second zebra", "a third zebra"
	api.transcripts[transcriptKey(race.ID, "")] = records
	m = switchBy(t, m, "esc", "t", "k", "k")
	from, off := atRecord(m), m.open.transcript.off
	m = typeFind(t, press(t, m, "/"), "zebra")
	wantAt(t, "the nearest above", m, "450.0", "3 of 3")
	asked := len(api.transcriptQueries)
	// N pressed again on the way goes on from the one it was going to.
	m, _ = pressCmd(t, press(t, m, "enter"), "N")
	m, cmd := pressCmd(t, m, "N")
	m = settle(t, m, cmd)
	wantAt(t, "far above", m, "100.0", "1 of 3")
	if q := api.transcriptQueries[asked]; q.At != "100.0" || m.open.transcript.following || len(m.open.transcript.records) > 200 {
		t.Errorf("read %+v, %d records", q, len(m.open.transcript.records))
	}
	_, h := m.transcriptArea(m.shownTranscript())
	if m.open.transcript.off != h/3 {
		t.Errorf("on row %d of %d", m.open.transcript.off, h)
	}
	m = switchBy(t, m, "esc")
	if atRecord(m) != from || m.open.transcript.off != off {
		t.Errorf("Esc: at %s, row %d; want %s, row %d", atRecord(m), m.open.transcript.off, from, off)
	}
}

// What the daemon ran out of time for is searched on at once, the count saying
// it isn't all; only the whole answer moves you.
func TestFindGoesOnWhereTimeRanOut(t *testing.T) {
	m, api := findModel(t, 120, 32, "/")
	api.late = 4
	next, cmd := m.Update(tea.PasteMsg{Content: "lexer"})
	_, timers := settleTimers(t, next.(Model), cmd)
	due, _ := timerOf[findDueMsg](timers)
	next, cmd = next.(Model).Update(due.msg)
	next, cmd = next.(Model).Update(cmd())
	m = next.(Model)
	wantAt(t, "a part", m, "1100.0", "3 matches so far · 1 in tool calls")
	m = settle(t, m, cmd)
	wantAt(t, "all of it", m, recLast, "6 of 6 · 2 in tool calls")
	if n := len(api.matchQueries); n != 3 || api.matchQueries[2].After != "8" {
		t.Errorf("asked %+v", api.matchQueries)
	}
}

// One that comes no further than the last isn't asked on from at once, again and
// again, but in a while.
func TestFindRestsWhereItComesNoFurther(t *testing.T) {
	m, api := findModel(t, 120, 32, "/")
	next, cmd := m.Update(tea.PasteMsg{Content: "lexer"})
	_, timers := settleTimers(t, next.(Model), cmd)
	due, _ := timerOf[findDueMsg](timers)
	m, _ = next.(Model).onFindDue(due.msg.(findDueMsg))
	gen := m.shownTranscript().find.gen
	next, cmd = m.Update(matchesMsg{gen: gen, found: model.Matches{End: "4", More: true}})
	if m = next.(Model); cmd == nil || m.finding == nil {
		t.Fatal("a part isn't asked on from at once")
	}
	next, cmd = m.Update(matchesMsg{gen: gen, found: model.Matches{End: "4", More: true}})
	asked := len(api.matchQueries)
	m, timers = settleTimers(t, next.(Model), cmd)
	if due, ok := timerOf[findDueMsg](timers); !ok || due.d != findAgain || len(api.matchQueries) != asked {
		t.Errorf("due %v, asked %+v", due.d, api.matchQueries[asked:])
	}
	wantAt(t, "a part", m, "1100.0", "no match so far")
}

// Moving before the answer comes keeps you where you moved, by keys, the wheel
// or a click.
func TestFindLeavesYouWhereYouMoved(t *testing.T) {
	for what, move := range map[string]func(Model) Model{
		"the wheel": func(m Model) Model { return wheel(t, m, m.w/2, m.h/2, tea.MouseWheelUp) },
		"a click":   func(m Model) Model { return click(t, m, "Fine, go on.") },
	} {
		m, _ := findModel(t, 120, 32, "/")
		next, cmd := m.Update(tea.PasteMsg{Content: "lexer"})
		m, timers := settleTimers(t, next.(Model), cmd)
		m = move(withMouse(press(t, m, "enter"), model.MouseOn))
		at, off := atRecord(m), m.shownTranscript().off
		if at == "1100.0" {
			t.Fatalf("%s moves nothing", what)
		}
		if m = findDue(t, m, timers); atRecord(m) != at || m.shownTranscript().off != off || !m.shownTranscript().find.have {
			t.Errorf("%s: at %s, row %d; want %s, row %d", what, atRecord(m), m.shownTranscript().off, at, off)
		}
	}
	m, _ := findModel(t, 120, 32, "/")
	next, cmd := m.Update(tea.PasteMsg{Content: "lexer"})
	m, timers := settleTimers(t, next.(Model), cmd)
	m = findDue(t, switchBy(t, m, "enter", "k", "k", "k"), timers)
	wantAt(t, "moved", m, recLong, "5 of 6 · 2 in tool calls")
	m = findDue(t, switchBy(t, m, "g", "j"), []timedMsg{{msg: findDueMsg{gen: m.shownTranscript().find.gen}}})
	wantAt(t, "a later answer", m, "200.0", "6 matches · 2 in tool calls")
}

// Why a transcript isn't searched is said once, whatever is typed: a daemon or a
// host from before it isn't asked again for the same words; one that is busy or
// doesn't answer is, unsaid.
func TestFindRefused(t *testing.T) {
	older := &client.APIError{Status: http.StatusNotFound, Problem: model.Problem{Detail: "no route for /v1/agents/a/transcript/matches"}}
	host := &client.APIError{Status: http.StatusConflict, Problem: model.Problem{Type: model.ProblemHostOlder, Detail: "its host's attn is older than this machine's, and can't search a transcript yet"}}
	unsearched := &client.APIError{Status: http.StatusConflict, Problem: model.Problem{Type: model.ProblemNotSearched, Detail: "attn can't search Codex's transcripts yet"}}
	long := &client.APIError{Status: http.StatusConflict, Problem: model.Problem{Type: model.ProblemTooLong, Detail: "this transcript is too long to search"}}
	busy := &client.APIError{Status: http.StatusServiceUnavailable, Problem: model.Problem{Detail: "busy"}}
	for _, tc := range []struct {
		err         error
		toast, says string
		again       bool
	}{
		{older, "this daemon can't search a transcript", "not searched", false},
		{host, host.Problem.Detail, "not searched", false},
		{unsearched, unsearched.Problem.Detail, "not searched", false},
		{long, "", "too long to search", false},
		{busy, "", "searching…", true},
		{fmt.Errorf("%w: connection refused", client.ErrDaemonUnreachable), "", "searching…", true},
		{fmt.Errorf("Get matches: %w", io.EOF), "", "searching…", true},
		{fmt.Errorf("read matches: %w", syscall.ECONNRESET), "", "searching…", true},
		{fmt.Errorf("Get matches: %w", context.DeadlineExceeded), "", "searching…", true},
		{errors.New("test failure"), "the transcript can't be searched: test failure", "not searched", true},
	} {
		m, api := findModel(t, 120, 32, "/")
		api.matchesErr = tc.err
		next, cmd := m.Update(tea.PasteMsg{Content: "lexer"})
		m, timers := settleTimers(t, next.(Model), cmd)
		for range 2 { // said once, however often it is asked
			due, ok := timerOf[findDueMsg](timers)
			if !ok {
				break
			}
			next, cmd = m.Update(due.msg)
			m, timers = settleTimers(t, next.(Model), cmd)
		}
		if _, again := timerOf[findDueMsg](timers); again != tc.again {
			t.Errorf("%v: due again %v", tc.err, again)
		}
		wantAt(t, tc.err.Error(), m, "1100.0", tc.says)
		asked := len(api.matchQueries)
		for _, more := range []string{"backspace", "r", "-"} {
			next, cmd = m.Update(key(more))
			m, timers = settleTimers(t, next.(Model), cmd)
			m = findDue(t, m, timers)
		}
		if n := len(api.matchQueries) - asked; n != 3 {
			t.Errorf("%v: %d searches of 3 for other words", tc.err, n)
		}
		m = switchBy(t, m, "backspace")
		toasts := 0
		for _, toast := range m.toasts {
			if tc.toast != "" && strings.Contains(toast.text, tc.toast) {
				toasts++
			}
		}
		if want := min(len(tc.toast), 1); toasts != want || len(m.toasts) != want {
			t.Errorf("%v: toasts %+v", tc.err, m.toasts)
		}
		// Other words try again; an answer clears it.
		api.matchesErr = nil
		if m = typeFind(t, m, "s"); m.shownTranscript().foundCount() != "1 of 1" {
			t.Errorf("%v: then %q", tc.err, m.shownTranscript().foundCount())
		}
		// One that fails for what was written since leaves the count, and isn't made
		// again where it would only be refused.
		api.matchesErr = tc.err
		next, cmd = m.Update(findDueMsg{gen: m.shownTranscript().find.gen})
		m, timers = settleTimers(t, next.(Model), cmd)
		want := "1 of 1"
		if !tc.again {
			want += " · what's new isn't searched"
		}
		if _, again := timerOf[findDueMsg](timers); again != tc.again || m.shownTranscript().foundCount() != want {
			t.Errorf("%v: a later one leaves %q, due again %v", tc.err, m.shownTranscript().foundCount(), again)
		}
		asked = len(api.matchQueries)
		if m = switchBy(t, m, "enter", "3", "2"); !tc.again && len(api.matchQueries) != asked {
			t.Errorf("%v: the same words are searched for again as you come back", tc.err)
		}
	}
}

// Words nothing has answered for yet don't keep the count, or the marks, of the
// words before them.
func TestFindUnansweredAfterAnAnswer(t *testing.T) {
	m, api := findModel(t, 120, 32, "/")
	if m = typeFind(t, m, "lexer"); m.shownTranscript().find.found.Total != 6 {
		t.Fatalf("found %+v", m.shownTranscript().find.found)
	}
	api.matchesErr = fmt.Errorf("%w: connection refused", client.ErrDaemonUnreachable)
	m = typeFind(t, m, "s")
	if f := m.shownTranscript().find; m.shownTranscript().foundCount() != "searching…" || len(f.query) != 0 || len(m.toasts) != 0 {
		t.Errorf("count %q, marks %v, toasts %+v", m.shownTranscript().foundCount(), f.query, m.toasts)
	}
	api.matchesErr = nil
	if m = findDue(t, m, []timedMsg{{msg: findDueMsg{gen: m.shownTranscript().find.gen}}}); m.shownTranscript().foundCount() != "1 of 1" {
		t.Errorf("answered, then %q", m.shownTranscript().foundCount())
	}
}

// A search stops with its transcript off the screen, and goes on as it is back:
// from where it was, or, unanswered, from the beginning.
func TestFindStopsOffScreen(t *testing.T) {
	m, api := findModel(t, 120, 32, "/")
	next, cmd := m.Update(tea.PasteMsg{Content: "lexer"})
	m, timers := settleTimers(t, next.(Model), cmd)
	due, _ := timerOf[findDueMsg](timers)
	next, answer := send(t, m, key("enter")).Update(due.msg)
	m = next.(Model)
	if m.finding == nil {
		t.Fatal("no search in flight")
	}
	m = switchBy(t, m, "3")
	if m.finding != nil {
		t.Error("a search goes on off the screen")
	}
	if m = settle(t, m, answer); m.open.transcript.find.have || len(m.toasts) != 0 {
		t.Errorf("a stopped search found %+v, said %+v", m.open.transcript.find.found, m.toasts)
	}
	m = switchBy(t, m, "2")
	wantAt(t, "back", m, recLast, "6 of 6 · 2 in tool calls")
	m = findDue(t, switchBy(t, m, "3"), []timedMsg{{msg: findDueMsg{gen: m.open.transcript.find.gen}}})
	asked := len(api.matchQueries)
	if m = switchBy(t, m, "2"); len(api.matchQueries) != asked+1 || api.matchQueries[asked].After != "11" || !m.open.transcript.find.search.on() {
		t.Errorf("back again: asked %+v", api.matchQueries[asked:])
	}
	// Another agent's transcript is searched for nothing.
	if m = switchBy(t, m, "]"); m.open.transcript.find.search.on() {
		t.Error("] takes the search along")
	}
}

// A transcript opened from what was found has the words marked at the message
// picked, counted, and n and N go on from it; Esc goes straight back. A search
// of yours in it is dropped first.
func TestFindCarriedFromSearch(t *testing.T) {
	m, api := foundCommas(t, 120, 32, "j", "j", "j", "j", "enter")
	wantAt(t, "opened", m, "300.0", "1 of 4 · 1 in tool calls")
	here, others := marksOn(t, m)
	if strings.Join(here, "|") != "comma|commas" || len(others) == 0 {
		t.Errorf("marked %q, %q", here, others)
	}
	if q := api.matchQueries[0]; q != (model.MatchQuery{Search: "comma", Session: sessionAlone}) {
		t.Errorf("searched %+v", q)
	}
	m = switchBy(t, m, "n")
	wantAt(t, "n", m, "400.0", "2 of 4 · 1 in tool calls")
	if back := switchBy(t, m, "esc"); back.said.reading() || !back.said.search.on() {
		t.Error("Esc doesn't go back to what was found")
	}
	if back := switchBy(t, m, "q"); back.said.reading() {
		t.Error("q doesn't go back to what was found")
	}
	// / edits the words, which are yours then.
	m = typeFind(t, press(t, m, "/"), "s")
	wantAt(t, "typed on", m, "400.0", "2 of 2")
	if !strings.Contains(statusWords(m), "enter keep · esc clear") {
		t.Errorf("the status bar %q", statusWords(m))
	}
	m = switchBy(t, m, "enter", "esc")
	if !m.said.reading() || m.said.read.find.search.on() || atRecord(m) != "400.0" {
		t.Errorf("Esc: %+v", m.said.read.find)
	}
	if m = switchBy(t, m, "esc"); m.said.reading() {
		t.Error("Esc again doesn't go back")
	}
}

// t on an Archived agent found by what was said does as Search does, in its
// current conversation and an earlier one.
func TestFindCarriedFromArchived(t *testing.T) {
	m, _ := saidArchived(t, 120, 32)
	at := switchBy(t, m, "j", "t")
	wantAt(t, "its current conversation", at, "300.0", "1 of 4 · 1 in tool calls")
	if at = switchBy(t, at, "esc"); !at.archived.open || at.open.id != "" {
		t.Error("Esc doesn't go back to Archived")
	}
	at = switchBy(t, m, "j", "j", "t")
	wantAt(t, "an earlier one", at, "400.0", "2 of 2")
}

// A message found whose words are past what its record holds is opened at them.
func TestFindOpensPastTheCut(t *testing.T) {
	m, api := saidModel(t, 120, 32)
	api.transcripts[transcriptKey("", sessionAlone)], api.long = findRecords()
	api.found = model.Found{Search: "lexer", Matching: 1, State: model.SearchReady, Conversations: []model.FoundConversation{api.found.Conversations[3]}}
	api.found.Conversations[0].Said = []model.SaidLine{{Session: sessionAlone, Record: recLong, Line: "81. The Lexer goes last"}}
	m = switchBy(t, typeText(t, m, "lexer"), "enter", "enter")
	wantAt(t, "opened", m, recLong, "5 of 6 · 2 in tool calls")
	if here, _ := marksOn(t, m); strings.Join(here, "|") != "Lexer" {
		t.Errorf("marked %q:\n%s", here, stripped(m))
	}
}

// What only the index kept is searched once, as nothing is added to it.
func TestFindInWhatTheIndexKept(t *testing.T) {
	m, api := foundCommas(t, 120, 32, "G", "enter")
	if !m.said.read.indexed || len(api.matchQueries) != 1 || m.said.read.foundCount() != "1 of 2" {
		t.Errorf("asked %+v, %q", api.matchQueries, m.said.read.foundCount())
	}
	next, cmd := m.Update(findDueMsg{gen: m.said.read.find.gen})
	if settle(t, next.(Model), cmd); len(api.matchQueries) != 1 {
		t.Errorf("asked again: %+v", api.matchQueries)
	}
}

// While you type a search every key is the box's, a paste too; a click on
// another tab closes it as Enter does.
func TestFindBoxTakesTheKeys(t *testing.T) {
	m, _ := findModel(t, 120, 32, "/")
	m = press(t, m, "q", "3", "?", ":")
	if m.open.id == "" || m.open.tab != tabTranscript || m.help.open || m.command.open || m.open.transcript.find.search.words() != "q3?:" {
		t.Errorf("typed %q", m.open.transcript.find.search.words())
	}
	m, _ = m.showTab(tabEvents)
	if f := m.open.transcript.find; f.search.typing || !f.search.on() {
		t.Errorf("another tab: %+v", f.search)
	}
	m, _ = findModel(t, 120, 32, "/")
	if m, _ = m.showTab(tabEvents); m.open.transcript.find.search.typing {
		t.Error("an empty box stays open")
	}
	if m = send(t, m, tea.PasteMsg{Content: "lexer"}); m.open.transcript.find.search.on() {
		t.Error("a paste with no box open is typed")
	}
}
