package antigravity

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
	"github.com/samsar/attn/internal/words"
)

const (
	// recordRunes caps a prompt's, agy's or a notice's text.
	recordRunes = 4000
	// inputRunes caps a tool call's one-line input.
	inputRunes = 200
	// headLines and headRunes cap how many lines of a tool's result are kept,
	// and the length of each.
	headLines = 40
	headRunes = 240
	// nameRunes caps a tool's name.
	nameRunes = 120
)

// The tools attn reads more of than their name.
const (
	toolCommand  = "run_command"
	toolSubagent = "invoke_subagent"
)

// arguments are those attn knows the meaning of, whatever the tool.
type arguments struct {
	CommandLine string
	Path        string
	Message     string
	Prompt      string
	Role        string
	TypeName    string
	Questions   []struct {
		Question string `json:"question"`
	} `json:"questions"`
}

func (c call) arguments() arguments {
	var a arguments
	if !decode(c.Args, &a) {
		return arguments{}
	}
	return a
}

// shows is the text that c's line shows, whole, a path from cwd where it is in
// it, and the fields of c's arguments that it is from. known is false where attn
// doesn't know the tool's arguments, and the line names the field.
func (c call) shows(cwd string) (text string, fields []string, known bool) {
	a := c.arguments()
	switch {
	case a.CommandLine != "":
		return a.CommandLine, []string{"CommandLine"}, true
	case len(a.Questions) > 0:
		asked := make([]string, len(a.Questions))
		for i, q := range a.Questions {
			asked[i], fields = q.Question, append(fields, fmt.Sprintf("questions/%d/question", i))
		}
		return strings.Join(asked, "\n"), fields, true
	case a.Prompt != "":
		return a.Prompt, []string{"Prompt"}, true
	case a.Message != "":
		return a.Message, []string{"Message"}, true
	case a.Path != "":
		return relative(a.Path, cwd), []string{"Path"}, true
	}
	name, text := firstArgument(c.Args)
	return text, []string{name}, false
}

// input is c's arguments on one line; cwd is the folder paths are shown from.
func (c call) input(cwd string) string {
	text, fields, known := c.shows(cwd)
	switch {
	case known:
		return oneLine(text)
	case text == "":
		return ""
	}
	// Cut within the quotes, so they always close.
	return fmt.Sprintf("%s=%q", fields[0], textutil.Clean(text, inputRunes/2))
}

// given is all that c was given, for a search.
func (c call) given(cwd string) words.Part {
	text, fields, known := c.shows(cwd)
	shown := c.input(cwd)
	if !known {
		shown = harness.Unquoted(fields[0], shown)
	}
	return harness.InputPart(c.Args, fields, text, shown)
}

// recorder makes a transcript's records from its lines, in order.
type recorder struct {
	conversation, parent, cwd string
	// whole has parts kept, for a search: by record, the texts it shows the
	// beginnings of, whole.
	whole bool

	records []model.Record
	parts   [][]words.Part
	// calls are the last reply's, by the step each has its result at: where in
	// records.
	calls map[int64]int
	// made are the calls behind the records that show one, and over when each
	// ended that has a result saying so.
	made map[int]call
	over map[int]time.Time
}

// take adds what l shows.
func (o *recorder) take(l entry) {
	if at, ok := o.calls[l.Step]; ok && !l.begins() {
		r := resultOf(l)
		o.answer(at, r)
		if o.whole && !l.long {
			text, _ := l.gave()
			o.parts[at] = append(o.parts[at], allOf(text, strings.Join(r.Head, "\n")))
		}
		if ended := l.ended(); !ended.IsZero() {
			o.over[at] = ended
		}
		return
	}
	if l.goesOn() {
		o.settle()
	}
	n := 0
	add := func(r model.Record, parts ...words.Part) {
		n++
		r.ID, r.At = recordID(l.start, n), l.at
		o.records, o.parts = append(o.records, r), append(o.parts, parts)
	}
	text := func(kind model.RecordKind, notice model.NoticeKind, s string) {
		if text, cut := textutil.Text(s, recordRunes); text != "" {
			var parts []words.Part
			if cut && o.whole {
				parts = append(parts, allOf(s, text))
			}
			add(model.Record{Kind: kind, Notice: notice, Text: text, Cut: cut}, parts...)
		}
	}
	notice := func(kind model.NoticeKind, s string) { text(model.RecordNotice, kind, s) }
	if l.long && (l.begins() || l.Kind == lineResult) {
		notice(model.NoticeInfo, "a message or tool call of "+model.FormatBytes(uint64(l.size()))+", too long to show") //nolint:gosec // G115: a line has a length
		return
	}
	if kind, about, s := o.says(l); s != "" {
		text(kind, about, s)
	}
	switch l.Kind {
	case linePrompt, lineMessage:
	case lineReply:
		for i, c := range l.Calls {
			if o.calls == nil {
				o.calls, o.made, o.over = map[int64]int{}, map[int]call{}, map[int]time.Time{}
			}
			o.calls[l.Step+1+int64(i)], o.made[len(o.records)] = len(o.records), c
			var parts []words.Part
			if o.whole {
				parts = append(parts, c.given(o.cwd))
			}
			add(model.Record{Kind: model.RecordTool, Tool: &model.ToolCall{Name: textutil.Clean(c.Name, nameRunes), Input: c.input(o.cwd)}}, parts...)
		}
		switch l.Status {
		case wentCanceled:
			notice(model.NoticeInterrupted, "interrupted")
		case wentWrong:
			l.Content = "" // shown, and not why it failed
			notice(model.NoticeError, failure(l))
		}
	case lineCompaction:
		if l.Status == wentWrong || l.Status == wentCanceled {
			notice(model.NoticeInfo, "the conversation wasn't compacted")
		} else {
			notice(model.NoticeCompacted, "Conversation compacted")
		}
	case lineResult:
		notice(model.NoticeOutput, strings.Join(resultOf(l).Head, "\n"))
		if o.whole && n > 0 {
			all, _ := l.gave()
			o.parts[len(o.parts)-1] = []words.Part{allOf(all, o.records[len(o.records)-1].Text)}
		}
	case lineError:
		// Any more lines are for the model: what it is to do now.
		first, _, _ := strings.Cut(strings.TrimSpace(l.Error), "\n")
		notice(model.NoticeError, first)
	default:
		notice(model.NoticeError, l.Error)
	}
}

// says is what l says, whole, and as what: a prompt, words of agy's or a message.
func (o *recorder) says(l entry) (kind model.RecordKind, about model.NoticeKind, text string) {
	switch l.Kind {
	case linePrompt:
		return model.RecordPrompt, "", typed(l.Content)
	case lineReply:
		return model.RecordText, "", l.Content
	case lineMessage:
		if m, ok := messageIn(l.Content); ok {
			kind, about = o.kindOf(m)
			return kind, about, o.words(m)
		}
	}
	return "", "", ""
}

// recordID is the id of the nth record, from 1, of the line that starts at start,
// and with 0 of what attn says before it. Ids are in the order of the records.
func recordID(start int64, n int) string { return strconv.FormatInt(start, 10) + "." + strconv.Itoa(n) }

// allOf is text, of which a record shows shown, for a search.
func allOf(text, shown string) words.Part {
	text, _ = textutil.Text(text, 0)
	return words.Part{Text: text, Shown: shown}
}

// answer gives the call at records[at] its result. The call is made anew, so
// that what had been handed out stays as it was.
func (o *recorder) answer(at int, r model.ToolResult) {
	c := *o.records[at].Tool
	c.Result = &r
	o.records[at].Tool = &c
}

// settle ends the calls that have no result and will have none: agy was closed
// at them, or they were given up as it was opened again.
func (o *recorder) settle() {
	for _, at := range o.calls {
		if o.records[at].Tool.Result == nil {
			o.answer(at, folded("no result: agy ended before there was one", true))
		}
	}
	clear(o.calls)
}

// forked says that the transcript, whose first line is l, goes on from another
// conversation's: a fork has the steps of that one, and none of its lines.
func (o *recorder) forked(l entry) {
	o.parts = append(o.parts, nil)
	o.records = append(o.records, model.Record{
		ID: recordID(l.start, 0), At: l.at, Kind: model.RecordNotice, Notice: model.NoticeInfo,
		Text: "what came before this is in the conversation it was forked from",
	})
}

// results are those of o's records so far, nil for one without.
func (o *recorder) results() []*model.ToolResult {
	out := make([]*model.ToolResult, len(o.records))
	for i, r := range o.records {
		if r.Tool != nil {
			out[i] = r.Tool.Result
		}
	}
	return out
}

// records is how many records l makes, about.
func (l entry) records() int {
	switch {
	case l.Kind != lineReply:
		return 1
	case l.Content == "":
		return len(l.Calls)
	}
	return 1 + len(l.Calls)
}

// weight is how much text l adds to a page at most, in bytes.
func (l entry) weight() int {
	return min(len(l.Content), recordRunes*utf8.UTFMax) + len(l.Calls)*inputRunes
}

// The tags agy puts around what you typed, before what it adds itself.
const (
	typedBegins = "<USER_REQUEST>"
	typedEnds   = "</USER_REQUEST>"
)

// typed is what you typed of a prompt's content.
func typed(content string) string {
	rest, ok := strings.CutPrefix(content, typedBegins)
	if !ok {
		return content
	}
	if i := strings.LastIndex(rest, typedEnds); i >= 0 {
		rest = rest[:i]
	}
	return strings.Trim(rest, "\r\n")
}

// mail is what agy gave the model beside what you typed: its own (from
// "system"), a background command's or another agent's, each by attn's id. sent is
// zero where it doesn't say when.
type mail struct {
	from, text string
	sent       time.Time
}

const fromAgy = "system"

var messageShape = regexp.MustCompile(`(?s)\[Message\] timestamp=(\S*) sender=(\S+) priority=\S* content=(.*)$`)

func messageIn(content string) (mail, bool) {
	m := messageShape.FindStringSubmatch(content)
	if m == nil {
		return mail{}, false
	}
	text := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(m[3]), "</SYSTEM_MESSAGE>"))
	got := mail{from: idOf(m[2]), text: text}
	if at, err := time.Parse(time.RFC3339, m[1]); err == nil {
		got.sent = at.UTC()
	}
	return got, true
}

// kindOf is what m is in o's conversation: for a subagent, what the agent that
// began it says is what it is asked to do.
func (o *recorder) kindOf(m mail) (model.RecordKind, model.NoticeKind) {
	switch {
	case m.from == fromAgy:
		return model.RecordNotice, model.NoticeInfo
	case o.parent != "" && m.from == o.parent:
		return model.RecordPrompt, ""
	}
	return model.RecordNotice, model.NoticeTask
}

// asks reports whether l is a prompt.
func (o *recorder) asks(l entry) bool {
	if l.Kind != lineMessage {
		return l.Kind == linePrompt
	}
	m, ok := messageIn(l.Content)
	kind, _ := o.kindOf(m)
	return ok && kind == model.RecordPrompt
}

var (
	// taskEnded begins what a background command's end says, and taskLog is its
	// last line.
	taskEnded = regexp.MustCompile(`^Task id "[^"/]*/(task-\d+)" `)
	taskLog   = regexp.MustCompile(`\n?Log: file://\S*\s*$`)
)

// words are m's in o's conversation, as shown.
func (o *recorder) words(m mail) string {
	switch {
	case m.from == fromAgy && strings.Contains(m.text, allStopped):
		return "agy was opened again: its subagents and background commands were stopped"
	case m.from == fromAgy:
		return strings.TrimPrefix(m.text, "[Notice] ")
	case taskID.MatchString(m.from):
		return taskEnded.ReplaceAllString(taskLog.ReplaceAllString(m.text, ""), "$1 ")
	case m.from != o.parent:
		return "a subagent says: " + m.text
	}
	return m.text
}

// resultOf is the result l of a call.
func resultOf(l entry) model.ToolResult {
	if l.long {
		return model.ToolResult{Error: l.Status == wentWrong || l.Status == wentCanceled, TooLong: true, Bytes: l.size()}
	}
	return folded(l.gave())
}

// gave is what the call whose result l is gave back, and whether it failed.
func (l entry) gave() (text string, failed bool) {
	switch {
	case l.Status == wentCanceled:
		return "canceled", true
	case l.Status == wentWrong || l.Error != "":
		return failure(l), true
	case l.Status == wentBehind:
		if id := l.task(); id != "" {
			return "running in the background as " + id[strings.LastIndexByte(id, '_')+1:], false
		}
	case strings.HasPrefix(returned(l.Content), agentBegun):
		return "started, and will say when it is done", false
	}
	return returned(l.Content), l.Exit != nil && *l.Exit != 0
}

// refusal is in the error of a call you said no to. What follows there tells
// the model how to go on.
const refusal = "user denied permission"

// failure is why l's step failed.
func failure(l entry) string {
	switch {
	case strings.Contains(l.Error, refusal):
		return "refused by you"
	case l.Error != "":
		return l.Error
	}
	if text := returned(l.Content); text != "" {
		return text
	}
	return "it failed"
}

// taskOf is where a call's result says which background command it became.
var taskOf = regexp.MustCompile(`(?m)^Tool is running as a background task with task id: (\S+)$`)

// task is the id of the background command l's call became, "" for none.
func (l entry) task() string {
	m := taskOf.FindStringSubmatch(l.Content)
	if m == nil || !taskName.MatchString(m[1]) {
		return ""
	}
	return idOf(m[1])
}

// What agy puts around what a tool gave back.
var stamps = regexp.MustCompile(`^(?:(?:Created At|Completed At|Duration): .*(?:\n|$))+`)

// completed is the one of them that says when the call ended.
var completed = regexp.MustCompile(`(?m)^Completed At: (\S+)$`)

// ended is when the call ended whose result l is, or when it began for one that
// goes on behind the turn: the line itself is dated as the call began. It is
// zero for a line too long to read.
func (l entry) ended() time.Time {
	if m := completed.FindStringSubmatch(stamps.FindString(l.Content)); m != nil {
		if at, err := time.Parse(time.RFC3339, m[1]); err == nil {
			return at.UTC()
		}
	}
	return l.at
}

const (
	commandEnded  = "Command exited with code "
	commandWorked = commandEnded + "0."
	commandOutput = "Command output:"
	commandSilent = "No output from the command."
	// agentBegun begins the result of a call for a subagent, before its ids.
	agentBegun = "Created the following subagent"
)

// returned is what a tool gave back: a command's output, after its exit code
// where that isn't 0, and any other tool's words as they are.
func returned(content string) string {
	text := stamps.ReplaceAllString(content, "")
	first, rest, _ := strings.Cut(text, "\n")
	if !strings.HasPrefix(first, commandEnded) {
		return text
	}
	rest = strings.TrimPrefix(strings.TrimLeft(rest, "\n"), commandOutput)
	rest = strings.Trim(rest, "\n")
	if rest == commandSilent {
		rest = ""
	}
	if first == commandWorked {
		return rest
	}
	return strings.TrimSpace(first + "\n" + rest)
}

// relative is path from cwd, where it is in it.
func relative(path, cwd string) string {
	if rel, err := filepath.Rel(cwd, path); cwd != "" && err == nil && filepath.IsLocal(rel) {
		return rel
	}
	return path
}

// aside is an argument that says in other words what the call does.
const aside = "toolSummary"

// firstArgument is the first text argument of a call, and its name.
func firstArgument(args []byte) (name, text string) {
	in := json.NewDecoder(bytes.NewReader(args))
	if open, err := in.Token(); err != nil || open != json.Delim('{') {
		return "", ""
	}
	for in.More() {
		field, err := in.Token()
		if err != nil {
			return "", ""
		}
		var value json.RawMessage
		if in.Decode(&value) != nil {
			return "", ""
		}
		var s string
		if json.Unmarshal(value, &s) == nil && strings.TrimSpace(s) != "" && field != aside {
			return fmt.Sprint(field), s
		}
	}
	return "", ""
}

// oneLine is s on one line, as a call's input is shown: its first, with
// " …" when more follows.
func oneLine(s string) string {
	text, _ := textutil.Text(s, 0)
	first, rest, _ := strings.Cut(strings.TrimSpace(text), "\n")
	if strings.TrimSpace(rest) != "" {
		first += " …"
	}
	return textutil.Clean(first, inputRunes)
}

// folded is what a tool returned, s, as a client shows it: how many lines, and
// the first of them.
func folded(s string, failed bool) model.ToolResult {
	r := model.ToolResult{Error: failed}
	text, _ := textutil.Text(s, 0)
	if text == "" {
		return r
	}
	lines := strings.Split(text, "\n")
	r.Lines = len(lines)
	for _, l := range lines[:min(len(lines), headLines)] {
		r.Head = append(r.Head, cutRunes(l, headRunes))
	}
	return r
}

// cutRunes cuts s to n runes, the last being "…". Leading spaces stay, so a
// line of output keeps its indent.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}
