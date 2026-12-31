package tui

import (
	"cmp"
	"fmt"
	"image/color"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// The Overview (docs/ui.md, "Agent"): what the agent is for and how it is, then
// what it needs from you and what was last said, one part under the other, and in
// a box at the foot what it runs on and where.

const (
	// partMargin is the width of a part's header, and partBar of the bar after it.
	partMargin, partBar = 10, 2
	// partText is the widest a part's text gets, to stay easy to read, and
	// partWhen the room at the right for when it was said, on a page of at least
	// whenWidth.
	partText, partWhen, whenWidth = 100, 13, 60
	// partLines is how many lines a part shows but for the answer, which has the
	// rows left: answerLines at least before anything else gives way, and
	// leastAnswer after that.
	partLines, answerLines, leastAnswer = 3, 7, 2
	// loosePage is the height from which the page keeps a blank row over its box and
	// the box has all its rows.
	loosePage = 20
	// leastPage is the fewest rows left for the parts with the box kept in view: on
	// a shorter screen the box scrolls with them.
	leastPage = 5
	// threeColumns and twoColumns are the box's widths for as many columns.
	threeColumns, twoColumns = 104, 64
	runtimeLabel             = 10
	// shortAsk is the longest answer, in runes, that is all question.
	shortAsk = 250
	// transcriptGoes is how soon a transcript's end is worth a row.
	transcriptGoes = 7 * 24 * time.Hour
)

// part is one part of the page: its header and color, its lines, and when it was
// said.
type part struct {
	label string
	color color.Color
	lines []string
	at    time.Time
	// answer is the agent's last answer, cut to the rows left; more says that its
	// lines aren't all of it.
	answer, more bool
	// extra is left out first, on a screen too short for every part, where others may
	// say less, on a line (brief).
	extra bool
	brief string
	// wide gives its header a cell more, on a page with labels as long as "done
	// when".
	wide bool
}

// overviewLines is a's Overview, w×h: the lines that scroll, and those kept in
// view under them (its runtime; none where the screen is too short for that).
func (m Model) overviewLines(a model.Agent, w, h int) (page, pinned []string) {
	if m.narrowAgent() {
		return m.narrowOverview(a, w), nil
	}
	return m.pageLines(m.overviewHead(a, w), m.overviewParts(a, m.partWidth(w)), m.runtimeBox(a, w, h), w, h)
}

// pageLines lays out a page of parts, w×h, between its head and the box at its foot:
// the lines that scroll, and those kept in view under them, none where that would
// leave the parts too little.
func (m Model) pageLines(head []string, parts []part, box []string, w, h int) (page, pinned []string) {
	room := h - len(box) - len(head)
	if room < leastPage {
		return slices.Concat(head, m.drawParts(parts, w, answerLines, false), []string{""}, box), nil
	}
	if h >= loosePage {
		room--
	}
	return append(head, m.fitParts(parts, w, room)...), box
}

// overviewShown is the Overview on screen, and overviewRoom how many of its rows
// scroll.
func (m Model) overviewShown(a model.Agent, w, h int) []string {
	page, pinned := m.overviewLines(a, w, h)
	return m.overPinned(page, pinned, h, m.open.scroll)
}

// overPinned is page, scrolled to scroll, over the lines kept in view under it, in h
// rows.
func (m Model) overPinned(page, pinned []string, h, scroll int) []string {
	room := h - len(pinned)
	page = m.scrolled(page, room, scroll)
	if len(pinned) == 0 {
		return page
	}
	for len(page) < room {
		page = append(page, "")
	}
	return append(page, pinned...)
}

func (m Model) overviewRoom() int {
	w, h := m.tabContentSize()
	if a, ok := m.openAgentNow(); ok {
		_, pinned := m.overviewLines(a, w, h)
		h -= len(pinned)
	}
	return h
}

// maxScroll is the furthest the Overview scrolls: until its end shows.
func (m Model) maxScroll() int {
	a, ok := m.openAgentNow()
	if !ok {
		return 0
	}
	w, h := m.tabContentSize()
	page, pinned := m.overviewLines(a, w, h)
	return max(len(page)-(h-len(pinned)), 0)
}

// partSides is what a page w wide has beside a part's text.
func partSides(w int) int {
	if w < whenWidth {
		return partMargin + partBar
	}
	return partMargin + partBar + partWhen
}

// partHeader is a part's name, in its color.
func partHeader(c color.Color, label string) string {
	return " " + lipgloss.NewStyle().Foreground(c).Bold(true).Render(fit(label, partMargin-1))
}

// overviewHead is what a is for, where something says, and what you asked the chief
// for, of one it started; then its state, why and for how long, and a blank line.
func (m Model) overviewHead(a model.Agent, w int) []string {
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	col := m.pal.token(a.Display.Token)
	var lines []string
	if label, text := m.goalOf(a); text != "" {
		strong := lipgloss.NewStyle().Foreground(m.pal.strong).Bold(true)
		room := max(w-partMargin-partBar-1, 1)
		for _, l := range cutLines(wrapped(strong, text, room), room, 2, strong.Render("…")) {
			lines = append(lines, partHeader(m.pal.cyan, label)+spaces(partBar)+l)
			label = ""
		}
	}
	if r, ok := m.requestOf(a.Task); ok && r.Text != "" {
		lines = append(lines, partHeader(m.pal.cyan, "you asked")+spaces(partBar)+subtle.Render(quoted(r.Text, max(w-partMargin-partBar-1, 1))))
	}
	state := m.machineLead(a) + m.statusStyle(a.Display.Token).Render(a.Display.Glyph+" "+a.Display.Label) +
		lipgloss.NewStyle().Foreground(col).Render(reasonText(a))
	since := subtle.Render(" · " + model.FormatSince(m.now.Sub(a.Since)))
	state = ansi.Truncate(state, max(w-partMargin-partBar-lipgloss.Width(since), 1), "…") + since
	return append(lines, partHeader(col, "state")+spaces(partBar)+state, "")
}

// goalOf is what a is for: its goal, else what you asked first where that isn't
// also what you asked last.
func (m Model) goalOf(a model.Agent) (label, text string) {
	if c := m.open.card; c != nil && c.Goal.Value != "" {
		return "goal", oneParagraph(c.Goal.Value)
	}
	if a.Goal != "" {
		return "goal", oneParagraph(a.Goal)
	}
	f := m.open.facts
	if f == nil || f.First == nil || f.Prompt != nil && f.Prompt.At.Equal(f.First.At) && f.Prompt.Text == f.First.Text {
		return "", ""
	}
	return "began as", oneParagraph(f.First.Text)
}

func oneParagraph(s string) string { return strings.Join(strings.Fields(s), " ") }

// overviewParts are the page's parts, their text w cells wide: what a needs from
// you, what the chief proposes, the harness's recap, your last prompt (or the
// chief's, which began its task), its answer, and what it runs in the background.
func (m Model) overviewParts(a model.Agent, w int) []part {
	col := m.pal.token(a.Display.Token)
	strong := lipgloss.NewStyle().Foreground(m.pal.strong)
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	loud := lipgloss.NewStyle().Foreground(col).Bold(true)
	short := func(style lipgloss.Style, s string) []string {
		return cutLines(wrapped(style, s, w), w, m.partMost(), style.Render("…"))
	}
	var parts []part
	add := func(p part) { parts = append(parts, p) }

	said, why := m.saidOf(a)
	if label, what, where := m.needsYou(a); label != "" {
		add(part{label: label, color: col, lines: append(short(loud, what), wrapped(subtle, where, w)...)})
	} else if said.ask != "" {
		asks := part{label: "asks you", color: col, lines: short(loud, oneParagraph(said.ask))}
		if said.body == "" {
			asks.at = said.words.At
		}
		add(asks)
	}
	if lines := m.proposalLines(a, w); len(lines) > 0 {
		add(part{label: "proposed", color: m.pal.accent, lines: lines})
	}
	if said.recap != nil {
		add(part{label: "in short", color: m.pal.strong, lines: short(strong, oneParagraph(said.recap.Text)), at: said.recap.At, extra: true})
	}
	switch {
	case said.fresh:
		begin := "nothing yet"
		switch {
		case m.open.desk:
			begin = strings.TrimSuffix("nothing yet · "+m.keys.says(keys.Chief, "opens the desk, for your first prompt"), " · ")
		case live(a):
			begin = strings.TrimSuffix("nothing yet · "+m.keys.says(keys.GoToTab, "opens it, for its first prompt"), " · ")
		}
		add(part{label: "you", color: m.pal.accent, lines: wrapped(subtle, begin, w)})
	case said.prompt != nil:
		who := "you"
		if first := m.open.facts.First; a.Task != "" && first != nil && first.At.Equal(said.prompt.At) {
			who = "the chief"
		}
		prompt := oneParagraph(said.prompt.Text)
		if news, ok := deskNews(prompt); ok && m.open.desk {
			who, prompt = "attn", news
		}
		add(part{label: who, color: m.pal.accent, lines: short(strong, prompt), at: said.prompt.At,
			brief: strong.Render(ansi.Truncate(prompt, w, "…"))})
	}
	its := part{label: ansi.Truncate(strings.ToLower(m.harnessWord(a)), partMargin-2, "…"), color: m.pal.tags[4][0]}
	if m.open.desk {
		its.label = "the chief"
	}
	switch {
	case why != "":
		its.lines = wrapped(subtle, why, w)
		add(its)
	case said.body != "":
		its.lines, its.at, its.answer, its.more = m.prose(said.body, w), said.words.At, true, said.words.Cut
		add(its)
	}
	if lines, brief := m.runningLines(w); len(lines) > 0 {
		add(part{label: "running", color: m.pal.running, lines: lines, brief: brief})
	}
	return parts
}

// saying is what the page shows of a conversation: your last prompt, its last answer
// (body), without what that asks you at its end (ask), and its harness's recap.
// fresh is a conversation in which nothing was said yet.
type saying struct {
	prompt, words, recap *model.Fact
	body, ask            string
	fresh                bool
}

// saidOf is what a's conversation says, and why it says nothing here where attn
// can't read it.
func (m Model) saidOf(a model.Agent) (s saying, why string) {
	f := m.open.facts
	if why := m.unreadWhy(a, "what its session says"); why != "" {
		return saying{}, why
	}
	switch {
	case a.SessionID == "":
		return saying{fresh: true}, ""
	case f == nil && !m.open.based && m.open.cardErr != "":
		return saying{}, "can't read its card: " + m.open.cardErr // the facts wait for it
	case f == nil && m.open.factsErr != "":
		return saying{}, "can't read its transcript: " + m.open.factsErr
	case f == nil:
		return saying{}, "reading its transcript…"
	case f.Missing:
		if m.deletedWords("") == "" && model.HarnessWordsOf(a.Harness).Unwritten != "" {
			return saying{fresh: true}, ""
		}
		return saying{}, m.noTranscript(a, "attn's copy is in the Transcript tab")
	}
	s = saying{prompt: f.Prompt, words: f.Words, recap: f.Recap, fresh: f.Prompt == nil && f.Words == nil && !f.Partial}
	if f.Words == nil {
		return s, ""
	}
	s.body = f.Words.Text
	if a.State == model.StateNeedsYou && a.Because == model.BecauseTurnDone {
		s.body, s.ask = askedIn(*f.Words)
	}
	return s, ""
}

// askedIn splits an answer into what it says and what it asks you: its last
// paragraph, where that ends in a question.
func askedIn(words model.Fact) (body, ask string) {
	body = strings.TrimSpace(words.Text)
	if words.Cut {
		if isQuestion(words.End) {
			return body, plainText(words.End)
		}
		return body, ""
	}
	if !isQuestion(body) {
		return body, ""
	}
	if i := strings.LastIndex(body, "\n\n"); i >= 0 {
		return strings.TrimSpace(body[:i]), plainText(body[i:])
	}
	if utf8.RuneCountInString(body) <= shortAsk {
		return "", plainText(body)
	}
	return body, ""
}

func isQuestion(s string) bool { return strings.HasSuffix(strings.TrimRight(s, " \n*_)\"”"), "?") }

// runningLines are the pieces of background work still going, a line each; a
// workflow's agents are the workflow's. brief says them all on one.
func (m Model) runningLines(w int) (lines []string, brief string) {
	lines = m.workLines(m.open.work.work.Items, w)
	n := len(lines)
	if n > 1 {
		brief = m.moreIn(strconv.Itoa(n), keys.BackgroundTab, "Background")
	}
	if n > partLines+1 {
		lines = append(lines[:partLines], m.moreIn(fmt.Sprintf("%d more", n-partLines), keys.BackgroundTab, "Background"))
	}
	return lines, brief
}

// workLines are those of items still going, a line each.
func (m Model) workLines(items []model.WorkItem, w int) []string {
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	text := lipgloss.NewStyle().Foreground(m.pal.text)
	var lines []string
	for _, it := range items {
		if it.Status.Ended() || it.Parent != "" {
			continue
		}
		d := it.Status.Display()
		tail := faint.Render("  " + it.Kind.Words() + " · " + it.RanWords(m.now))
		lines = append(lines, lipgloss.NewStyle().Foreground(m.pal.token(d.Token)).Render(d.Glyph)+" "+
			text.Render(ansi.Truncate(it.Label, max(w-2-lipgloss.Width(tail), 1), "…"))+tail)
	}
	return lines
}

// moreIn says what is left out here, and the tab that has it, with its key.
func (m Model) moreIn(what, binding, tab string) string {
	if m.open.desk {
		binding, tab = keys.Chief, "the desk"
	}
	if t, ok := tabFor(binding); ok && m.narrowAgent() {
		w, _ := m.bodySize()
		tab = tabNames(w)[t]
	}
	return lipgloss.NewStyle().Foreground(m.pal.faint).Render("… "+what+" in ") +
		lipgloss.NewStyle().Foreground(m.pal.subtle).Render(strings.TrimSpace(m.keys.cap(binding)+" "+tab))
}

// fitParts draws parts w wide in room rows: the answer cut first, then no blank
// rows between them, and the answer cut to less, then without what is extra, then with others brief. Where even
// that is too much, the page scrolls.
func (m Model) fitParts(parts []part, w, room int) []string {
	most := func(parts []part, tight bool, least int) []string {
		others := len(m.drawParts(parts, w, 0, tight))
		return m.drawParts(parts, w, max(room-others, least), tight)
	}
	needed := slices.DeleteFunc(slices.Clone(parts), func(p part) bool { return p.extra })
	least := slices.Clone(needed)
	for i, p := range least {
		if p.brief != "" {
			least[i].lines = []string{p.brief}
		}
	}
	for _, try := range []struct {
		parts  []part
		tight  bool
		answer int
	}{
		{parts, false, answerLines}, {parts, true, leastAnswer},
		{needed, false, answerLines}, {needed, true, leastAnswer}, {least, true, leastAnswer},
	} {
		if lines := most(try.parts, try.tight, try.answer); len(lines) <= room {
			return lines
		}
	}
	return most(parts, false, answerLines)
}

// drawParts draws parts w wide, the answer in at most n lines, a blank row between
// two unless tight.
func (m Model) drawParts(parts []part, w, n int, tight bool) []string {
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	var out []string
	for i, p := range parts {
		if i > 0 && !tight {
			out = append(out, "")
		}
		lines := p.lines
		if p.answer {
			lines = m.cutAnswer(lines, n, p.more)
		}
		bar := lipgloss.NewStyle().Foreground(p.color).Render("▌ ")
		for j, l := range lines {
			label, when := "", ""
			if j == 0 {
				label = p.label
				if !p.at.IsZero() && w >= whenWidth {
					when = subtle.Render(model.FormatSince(m.now.Sub(p.at))+" ago") + " "
				}
			}
			line := partHeader(p.color, label) + bar + l
			if p.wide {
				line = partHeader(p.color, label) + " " + bar + l
			}
			if when != "" {
				line = spread(line, when, w)
			}
			out = append(out, ansi.Truncate(line, w, "…"))
		}
	}
	return out
}

// cutAnswer is the first of lines, at most n, the last saying how many more there
// are, or that there is more (more) than lines has. In few it has no blank ones.
func (m Model) cutAnswer(lines []string, n int, more bool) []string {
	if len(lines) <= n && !more || n <= 0 {
		return lines[:min(len(lines), max(n, 0))]
	}
	if n <= answerLines {
		lines = slices.DeleteFunc(slices.Clone(lines), func(l string) bool { return l == "" })
	}
	if len(lines) <= n && !more {
		return lines
	}
	kept := lines[:min(max(n-1, 0), len(lines))]
	for len(kept) > 0 && kept[len(kept)-1] == "" {
		kept = kept[:len(kept)-1]
	}
	what := "the rest"
	if left := len(lines) - len(kept); !more {
		what = fmt.Sprintf("%d more %s", left, plural(left, "line", "lines"))
	}
	return append(slices.Clone(kept), m.moreIn(what, keys.TranscriptTab, "Transcript"))
}

// cutLines is the first n of lines, w wide, the last ending in end where there are
// more.
func cutLines(lines []string, w, n int, end string) []string {
	if len(lines) <= n {
		return lines
	}
	lines = slices.Clone(lines[:n])
	lines[n-1] = strings.TrimRight(ansi.Truncate(lines[n-1], max(w-lipgloss.Width(end), 0), ""), " ") + end
	return lines
}

// ── An answer's text ────────────────────────────────────────────────────

var (
	bulletMark  = regexp.MustCompile(`^(\s*)[-*•] +(.*)$`)
	numberMark  = regexp.MustCompile(`^(\s*)(\d+[.)]) +(.*)$`)
	headingMark = regexp.MustCompile(`^#{1,6} +(.*)$`)
	// inlineMark is bold text, or code.
	inlineMark = regexp.MustCompile("\\*\\*([^*]+)\\*\\*|`([^`]+)`")
	// bulletName is what a bullet is about, a file say: a word before a colon.
	bulletName = regexp.MustCompile(`^([^\s:]+): `)
	// linkMark is a link, of which its words are shown.
	linkMark = regexp.MustCompile(`\[([^\]\n]+)\]\([^)\s]+\)`)
	// tableRow is a table's row, its cells between tableCells; tableRule is the line
	// under its header.
	tableRow   = regexp.MustCompile(`^\s*\|\s*(.*?)\s*\|\s*$`)
	tableCells = regexp.MustCompile(`\s*\|\s*`)
	tableRule  = regexp.MustCompile(`^[\s|:-]+$`)
)

// plainText is s without the marks of markdown, code in bold's included.
func plainText(s string) string {
	bare := inlineMark.ReplaceAllString(linkMark.ReplaceAllString(s, "$1"), "$1$2")
	return strings.TrimSpace(inlineMark.ReplaceAllString(bare, "$1$2"))
}

// prose is an answer as lines at most w cells wide: its markdown drawn, not shown,
// and at most one blank line in a row.
func (m Model) prose(s string, w int) []string {
	text := lipgloss.NewStyle().Foreground(m.pal.text)
	strong := lipgloss.NewStyle().Foreground(m.pal.strong)
	accent := lipgloss.NewStyle().Foreground(m.pal.accent)
	var out []string
	hang := func(mark, rest string, indent int) {
		indent = min(indent, max(w-1, 0))
		for i, l := range m.inline(rest, max(w-lipgloss.Width(mark)-indent, 1)) {
			lead := spaces(indent) + mark
			if i > 0 {
				lead = spaces(indent + lipgloss.Width(mark))
			}
			out = append(out, ansi.Truncate(lead+l, w, ""))
		}
	}
	code := false
	for l := range strings.SplitSeq(strings.TrimSpace(s), "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			code = !code
			continue
		}
		if strings.TrimSpace(l) == "" {
			if len(out) > 0 && out[len(out)-1] != "" {
				out = append(out, "")
			}
			continue
		}
		if code {
			out = append(out, text.Render(ansi.Truncate(l, w, "…")))
			continue
		}
		l = linkMark.ReplaceAllString(l, "$1")
		if row := tableRow.FindStringSubmatch(l); row != nil {
			if !tableRule.MatchString(l) {
				hang("", tableCells.ReplaceAllString(row[1], " · "), 0)
			}
			continue
		}
		if h := headingMark.FindStringSubmatch(l); h != nil {
			out = append(out, wrapped(strong.Bold(true), plainText(h[1]), w)...)
			continue
		}
		if b := bulletMark.FindStringSubmatch(l); b != nil {
			hang(accent.Render("•")+" ", bulletName.ReplaceAllString(b[2], "**$1**: "), len(b[1]))
			continue
		}
		if n := numberMark.FindStringSubmatch(l); n != nil {
			hang(accent.Render(n[2])+" ", n[3], len(n[1]))
			continue
		}
		hang("", l, 0)
	}
	return out
}

// inline is one paragraph wrapped to w, its bold and its code standing out. It is
// wrapped without its marks, then each letter drawn as it was marked.
func (m Model) inline(s string, w int) []string {
	const plain, bold, code = 0, 1, 2
	styles := [...]lipgloss.Style{
		plain: lipgloss.NewStyle().Foreground(m.pal.text),
		bold:  lipgloss.NewStyle().Foreground(m.pal.strong).Bold(true),
		code:  lipgloss.NewStyle().Foreground(m.pal.strong),
	}
	var letters []rune
	var marks []int
	take := func(s string, mark int) {
		for _, r := range s {
			letters, marks = append(letters, r), append(marks, mark)
		}
	}
	at := 0
	for _, i := range inlineMark.FindAllStringSubmatchIndex(s, -1) {
		take(s[at:i[0]], plain)
		if i[2] >= 0 {
			take(strings.ReplaceAll(s[i[2]:i[3]], "`", ""), bold)
		} else {
			take(s[i[4]:i[5]], code)
		}
		at = i[1]
	}
	take(s[at:], plain)

	lines := strings.Split(ansi.Wrap(string(letters), w, ""), "\n")
	next := 0
	for i, l := range lines {
		var b, run strings.Builder
		mark := plain
		flush := func() {
			if run.Len() > 0 {
				b.WriteString(styles[mark].Render(run.String()))
				run.Reset()
			}
		}
		for _, r := range l {
			for next < len(letters) && letters[next] != r {
				next++ // a space the wrap took
			}
			if next < len(letters) {
				if marks[next] != mark {
					flush()
					mark = marks[next]
				}
				next++
			}
			run.WriteRune(r)
		}
		flush()
		lines[i] = b.String()
	}
	return lines
}

// ── The runtime ─────────────────────────────────────────────────────────

// cell is one thing the runtime box says: its label, and its value drawn, cut from
// its start where its end says most (tail).
type cell struct {
	label, value string
	tail         bool
}

// runtimeBox is what a runs on and where, in a cyan frame w wide: in three columns,
// two, or one; under them, whole, what is only there at times. On a page of fewer
// than loosePage rows it has only what matters most.
func (m Model) runtimeBox(a model.Agent, w, h int) []string {
	inner := max(w-4, 1)
	roomy := h >= loosePage
	on, where, use := m.runsOn(a), m.runsWhere(a), m.uses(a)
	var cols [][]cell
	switch {
	case m.narrow():
		cols = [][]cell{slices.Concat(on, where, use)}
	case w >= threeColumns:
		cols = [][]cell{on, where, use}
	case w >= twoColumns && roomy:
		cols = [][]cell{append(on[:2:2], use[0]), where[:3:3]}
		for i, c := range use[1:] {
			cols[i%2] = append(cols[i%2], c)
		}
	case w >= twoColumns:
		cols = [][]cell{append(on[:2:2], use[0]), where[:3]}
	case roomy:
		cols = [][]cell{{on[0], on[1], where[0], where[2], use[0]}}
	default:
		cols = [][]cell{{on[0], on[1], where[0]}}
	}
	n := 0
	for _, c := range cols {
		n = max(n, len(c))
	}
	rows := m.runtimeRows(a, roomy)
	lines := make([]string, n, n+len(rows))
	for i := range lines {
		for j, c := range cols {
			// Every column is as wide, the last with what is left over.
			cw := inner / len(cols)
			if j == len(cols)-1 {
				cw = inner - cw*(len(cols)-1)
			}
			text := ""
			if i < len(c) {
				text = m.runtimeCell(c[i], cw)
			}
			lines[i] += fit(text, cw)
		}
	}
	for _, c := range rows {
		lines = append(lines, m.runtimeCell(c, inner))
	}
	return m.runtimeFrame(lines, w)
}

func (m Model) runtimeCell(c cell, w int) string {
	label := max(runtimeLabel, lipgloss.Width(c.label)+1)
	room := max(w-label-2, 1)
	value := ansi.Truncate(c.value, room, "…")
	if over := lipgloss.Width(c.value) - room; c.tail && over > 0 {
		value = ansi.TruncateLeft(c.value, over+1, m.pal.styles().subtle.Render("…"))
	}
	return m.pal.styles().subtle.Render(fit(c.label, label)) + value
}

func (m Model) runtimeFrame(lines []string, w int) []string {
	edge := lipgloss.NewStyle().Foreground(m.pal.cyan)
	const title = " Runtime "
	out := []string{edge.Render("╭─") + edge.Bold(true).Render(title) + edge.Render(strings.Repeat("─", max(w-3-len(title), 0))+"╮")}
	for _, l := range lines {
		out = append(out, edge.Render("│")+" "+fit(l, max(w-4, 0))+" "+edge.Render("│"))
	}
	return append(out, edge.Render("╰"+strings.Repeat("─", max(w-2, 0))+"╯"))
}

// runsOn is a's model, context, harness (with the version installed, where it runs an
// older one) and conversation.
func (m Model) runsOn(a model.Agent) []cell {
	st := m.pal.styles()
	mdl := st.faint.Render("–")
	if a.Model != "" {
		mdl = st.strongBold.Render(strings.TrimPrefix(a.Model, "claude-"))
	}
	context := m.contextText(a.Context, meterForm{bar: 8})
	if c := a.Context; c != nil && c.WindowTokens > 0 {
		context += st.subtle.Render(" of " + strings.Replace(tokens(c.WindowTokens), ".0", "", 1))
	}
	harness := st.text.Render(strings.TrimSpace(m.harnessName(cmp.Or(a.Harness, model.HarnessClaude)) + " " + a.Version))
	if installed := m.installed(a.Harness); a.Version != "" {
		// Behind the one installed, under its short name, so both versions fit.
		if order, ok := model.CompareVersions(a.Version, installed); ok && order < 0 {
			harness = st.text.Render(m.harnessWord(a)+" "+a.Version) + st.subtle.Render(" → "+installed)
		}
	}
	chat := "…"
	if d := m.open.detail; m.open.have {
		chat = fmt.Sprintf("%d of %d", d.Conversation, d.Conversations)
		if d.Conversation == 0 {
			chat = fmt.Sprintf("– (%d seen)", d.Conversations)
		}
	}
	chat = st.text.Render(chat)
	if a.SessionID != "" {
		chat += st.subtle.Render(" · " + shortID(a.SessionID))
	}
	return []cell{{label: "model", value: mdl}, {label: "context", value: context}, {label: "harness", value: harness}, {label: "chat", value: chat}}
}

// runsWhere is a's folder, terminal (with its place among the tabs of a TUI that
// has several), host, and when it started.
func (m Model) runsWhere(a model.Agent) []cell {
	st := m.pal.styles()
	terminal := st.faint.Render("–")
	switch t := terminalText(a); {
	case !live(a):
	case t != "":
		terminal = st.text.Render(t)
	default:
		terminal += st.subtle.Render(" attn can't tell")
	}
	if t := a.Tab; live(a) && t != nil && t.Of > 1 {
		terminal += st.subtle.Render(" · " + t.Words())
	}
	host := st.text.Render("this machine")
	if a.Host != "" && a.Host != model.HostLocal {
		host = st.strongBold.Render(a.Host)
	}
	return []cell{
		{label: "folder", value: m.folderText(a), tail: true},
		{label: "terminal", value: terminal},
		{label: "host", value: host},
		{label: "started", value: st.text.Render(model.FormatSince(m.now.Sub(a.CreatedAt)) + " ago")},
	}
}

// folderText is a's folder, its host's home as ~ and its own name standing out.
func (m Model) folderText(a model.Agent) string {
	home := m.homeDir
	if a.Host != "" && a.Host != model.HostLocal {
		home = ""
		if i := slices.IndexFunc(m.hosts, func(h model.Host) bool { return h.Name == a.Host }); i >= 0 {
			home = m.hosts[i].Home
		}
	}
	return m.pathText(a.Cwd, home)
}

// pathText is path, its home as ~ and its own name standing out.
func (m Model) pathText(path, home string) string {
	st := m.pal.styles()
	if home != "" && (path == home || strings.HasPrefix(path, home+"/")) {
		path = textutil.Tilde(path, home)
	}
	i := strings.LastIndex(path, "/")
	return st.subtle.Render(path[:i+1]) + st.strongBold.Render(path[i+1:])
}

// uses is the last process-use read for a and its descendants, then what its
// conversation has spent, where its harness records that. A session its harness
// serves (OpenCode's) has no process of its own: it is read in the TUI showing it
// and in the server, which runs all its sessions and their commands; a background
// one in the server alone. A Claude job with no pid (parked or background) has no
// TUI or server to name, so its process has ended.
func (m Model) uses(a model.Agent) []cell {
	st := m.pal.styles()
	none := func(why string) string { return st.faint.Render("–") + st.subtle.Render(" "+why) }
	p, h := m.open.process, m.harnessWords(a)
	served := live(a) && h.Served && a.PID == 0
	unshown := "none shows it"
	if h.Facts.Unplaced {
		unshown = "attn can't tell"
	}
	var cells []cell
	switch {
	case served && m.open.gone:
		cells = []cell{{label: "its TUI", value: none(unshown)}, {label: "server", value: none("not running")}}
	case !live(a), m.open.gone:
		cells = []cell{{label: "process", value: none("ended")}}
	case m.open.processErr != "":
		cells = []cell{{label: "process", value: none("can't read it: " + m.open.processErr)}}
	case p == nil:
		cells = []cell{{label: "process", value: st.faint.Render("…")}, {label: "cpu", value: st.faint.Render("…")}, {label: "memory", value: st.faint.Render("…")}}
	case p.Shows == 0 && p.Server == nil:
		cells = []cell{
			{label: "process", value: st.text.Render(strconv.Itoa(p.PID)) + st.subtle.Render(" · up "+model.FormatSince(m.now.Sub(p.StartedAt)))},
			{label: "cpu", value: st.text.Render(fmt.Sprintf("%.0f%%", p.CPUPercent)) + st.subtle.Render(" of one core")},
			{label: "memory", value: st.text.Render(model.FormatBytes(p.MemoryBytes)) + st.subtle.Render(" · "+processesText(*p))},
		}
	default:
		tui, server := none(unshown), none("not running")
		if p.PID != 0 {
			tui = m.useText(*p)
		}
		if p.Server != nil {
			server = m.useText(*p.Server)
		}
		cells = []cell{{label: "its TUI", value: tui}, {label: "server", value: server}}
	}
	if s := a.Spent; s != nil && s.Tokens() > 0 {
		spent := st.text.Render(tokens(s.Tokens()) + " tokens")
		if s.CostUSD > 0 {
			spent += st.subtle.Render(fmt.Sprintf(" · $%.2f", s.CostUSD))
		}
		cells = append(cells, cell{label: "spent", value: spent})
	}
	return cells
}

// useText is p's use on one line, for two processes that a session is read in.
func (m Model) useText(p model.Process) string {
	st := m.pal.styles()
	return st.text.Render(strconv.Itoa(p.PID)) + st.subtle.Render(fmt.Sprintf(" · %.0f%% · %s", p.CPUPercent, model.FormatBytes(p.MemoryBytes)))
}

// processesText counts p's processes, and those that couldn't be read.
func processesText(p model.Process) string {
	if p.Unreadable > 0 {
		return fmt.Sprintf("%d of %d processes", p.Processes-p.Unreadable, p.Processes)
	}
	return fmt.Sprintf("%d %s", p.Processes, plural(p.Processes, "process", "processes"))
}

// runtimeRows are the box's whole rows: the command that opens an agent attn hosts,
// on a roomy page, when Claude deletes its transcript where that is soon and attn has
// no copy, and a move or a restart under way.
func (m Model) runtimeRows(a model.Agent, roomy bool) []cell {
	st := m.pal.styles()
	if m.open.desk {
		return m.deskRows(roomy)
	}
	var rows []cell
	if a.Hosted() && roomy {
		rows = append(rows, cell{label: "attach", value: st.text.Render(a.AttachCommand())})
	}
	if t := m.open.detail.Transcript; t != nil && t.KeptAt.IsZero() && !t.DeletesAt.IsZero() && t.DeletesAt.Sub(m.now) < transcriptGoes {
		rows = append(rows, cell{label: "transcript", value: st.text.Render(t.Words(m.now.Local()))})
	}
	if mv := a.Move; mv != nil {
		rows = append(rows, cell{label: "move", value: st.text.Render(mv.Words(a.Harness))})
	}
	if r := a.Restart; r != nil {
		rows = append(rows, cell{label: "restart", value: st.text.Render(r.Words(a.Harness))})
	}
	return rows
}

// tokens formats n tokens: 940, 9.1k, 1.2M.
func tokens(n int64) string {
	switch {
	case n < 1000:
		return strconv.FormatInt(n, 10)
	case n < 1_000_000:
		return strconv.FormatFloat(float64(n)/1000, 'f', 1, 64) + "k"
	}
	return strconv.FormatFloat(float64(n)/1_000_000, 'f', 1, 64) + "M"
}
