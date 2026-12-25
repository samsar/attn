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

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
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

// input is c's arguments on one line; cwd is the folder paths are shown from.
func (c call) input(cwd string) string {
	a := c.arguments()
	switch {
	case a.CommandLine != "":
		return oneLine(a.CommandLine)
	case len(a.Questions) > 0:
		asked := make([]string, len(a.Questions))
		for i, q := range a.Questions {
			asked[i] = q.Question
		}
		return oneLine(strings.Join(asked, "\n"))
	case a.Prompt != "":
		return oneLine(a.Prompt)
	case a.Message != "":
		return oneLine(a.Message)
	case a.Path != "":
		return oneLine(relative(a.Path, cwd))
	}
	return firstArgument(c.Args)
}

// recorder makes a transcript's records from its lines, in order.
type recorder struct {
	conversation, parent, cwd string

	records []model.Record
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
		o.answer(at, resultOf(l))
		if ended := l.ended(); !ended.IsZero() {
			o.over[at] = ended
		}
		return
	}
	if l.goesOn() {
		o.settle()
	}
	n := 0
	add := func(r model.Record) {
		r.ID, r.At = strconv.FormatInt(l.start, cursorBase)+"."+strconv.Itoa(n), l.at
		o.records = append(o.records, r)
		n++
	}
	text := func(kind model.RecordKind, notice model.NoticeKind, s string) {
		if text, cut := textutil.Text(s, recordRunes); text != "" {
			add(model.Record{Kind: kind, Notice: notice, Text: text, Cut: cut})
		}
	}
	notice := func(kind model.NoticeKind, s string) { text(model.RecordNotice, kind, s) }
	if l.long && (l.begins() || l.Kind == lineResult) {
		notice(model.NoticeInfo, "a message or tool call of "+model.FormatBytes(uint64(l.size()))+", too long to show") //nolint:gosec // G115: a line has a length
		return
	}
	switch l.Kind {
	case linePrompt:
		text(model.RecordPrompt, "", typed(l.Content))
	case lineMessage:
		if m, ok := messageIn(l.Content); ok {
			kind, about := o.kindOf(m)
			text(kind, about, o.words(m))
		}
	case lineReply:
		text(model.RecordText, "", l.Content)
		for i, c := range l.Calls {
			if o.calls == nil {
				o.calls, o.made, o.over = map[int64]int{}, map[int]call{}, map[int]time.Time{}
			}
			o.calls[l.Step+1+int64(i)], o.made[len(o.records)] = len(o.records), c
			add(model.Record{Kind: model.RecordTool, Tool: &model.ToolCall{Name: textutil.Clean(c.Name, nameRunes), Input: c.input(o.cwd)}})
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
	case lineError:
		// Any more lines are for the model: what it is to do now.
		first, _, _ := strings.Cut(strings.TrimSpace(l.Error), "\n")
		notice(model.NoticeError, first)
	default:
		notice(model.NoticeError, l.Error)
	}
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
	o.records = append(o.records, model.Record{
		ID: "forked", At: l.at, Kind: model.RecordNotice, Notice: model.NoticeInfo,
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

// resultOf is what the call whose result l is gave back.
func resultOf(l entry) model.ToolResult {
	switch {
	case l.long:
		return model.ToolResult{Error: l.Status == wentWrong || l.Status == wentCanceled, TooLong: true, Bytes: l.size()}
	case l.Status == wentCanceled:
		return folded("canceled", true)
	case l.Status == wentWrong || l.Error != "":
		return folded(failure(l), true)
	case l.Status == wentBehind:
		if id := l.task(); id != "" {
			return folded("running in the background as "+id[strings.LastIndexByte(id, '_')+1:], false)
		}
	case strings.HasPrefix(returned(l.Content), agentBegun):
		return folded("started, and will say when it is done", false)
	}
	return folded(returned(l.Content), l.Exit != nil && *l.Exit != 0)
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

// firstArgument is the first text argument of a call, as name="value": an
// unknown tool's value says little without its name.
func firstArgument(args []byte) string {
	in := json.NewDecoder(bytes.NewReader(args))
	if open, err := in.Token(); err != nil || open != json.Delim('{') {
		return ""
	}
	for in.More() {
		name, err := in.Token()
		if err != nil {
			return ""
		}
		var value json.RawMessage
		if in.Decode(&value) != nil {
			return ""
		}
		var s string
		if json.Unmarshal(value, &s) == nil && strings.TrimSpace(s) != "" && name != aside {
			// Cut within the quotes, so they always close.
			return fmt.Sprintf("%v=%q", name, textutil.Clean(s, inputRunes/2))
		}
	}
	return ""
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
