package codex

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// A transcript's records come from the lines Codex writes for its own
// screen, not the model's: what you typed is an item (UserMessage), while a
// message the model got as the user's may be a hook's or a subagent's. An
// item holds a call and its result together, since it is written once done.

const (
	// recordRunes caps a prompt's, Codex's or a notice's text.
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

// The names of tools as attn shows them: those Codex's own hooks give, but
// for WebSearch, view_image and image_generation, which have none.
const (
	toolBash     = "Bash"
	toolPatch    = "apply_patch"
	toolQuestion = "request_user_input"
	toolSearch   = "WebSearch"
	toolImage    = "view_image"
	toolMade     = "image_generation"
	toolSpawn    = "spawn_agent"
)

// recordsOf is what l adds to its thread's transcript; cwd is the thread's
// folder, which paths are shown from.
func recordsOf(l line, cwd string) []model.Record {
	out := recorder{line: l}
	switch l.kind {
	case typeItem:
		out.item(l.payload.Item, cwd)
	case typeTurnComplete:
		if e := l.payload.Error; e != nil {
			out.notice(model.NoticeError, cmp.Or(e.Message, errorDetail(e.code())))
		}
	case typeTurnAborted:
		if l.payload.Reason == abortedByYou {
			out.notice(model.NoticeInterrupted, "interrupted by you")
		} else {
			out.notice(model.NoticeInterrupted, "interrupted: "+strings.ReplaceAll(l.payload.Reason, "_", " "))
		}
	case typeAnswer:
		for _, q := range l.payload.Questions {
			out.tool(toolQuestion, q.Question, resultOf(q.Answer, false))
		}
	}
	return out.records
}

// abortedByYou is a turn's reason for ending when you stopped it; the others
// are Codex's (replaced, review_ended, budget_limited).
const abortedByYou = "interrupted"

// recorder makes one line's records.
type recorder struct {
	line    line
	records []model.Record
}

func (o *recorder) add(r model.Record) {
	r.ID, r.At = o.line.id(len(o.records)), o.line.at
	o.records = append(o.records, r)
}

func (o *recorder) text(kind model.RecordKind, notice model.NoticeKind, s string) {
	if text, cut := textutil.Text(s, recordRunes); text != "" {
		o.add(model.Record{Kind: kind, Notice: notice, Text: text, Cut: cut})
	}
}

func (o *recorder) notice(kind model.NoticeKind, s string) { o.text(model.RecordNotice, kind, s) }

func (o *recorder) tool(name, input string, result model.ToolResult) {
	o.add(model.Record{Kind: model.RecordTool, Tool: &model.ToolCall{Name: textutil.Clean(name, nameRunes), Input: oneLine(input), Result: &result}})
}

// item adds what it, done, shows. Reasoning is never shown, nor is an item
// of a type attn doesn't know.
func (o *recorder) item(it item, cwd string) {
	if o.line.long > 0 {
		o.notice(model.NoticeInfo, "a message or tool call of "+model.FormatBytes(uint64(o.line.long))+", too long to show")
		return
	}
	failed := it.Status == statusFailed || it.Status == statusDeclined
	switch it.Type {
	case itemPrompt:
		answers := answersOf(it)
		for _, a := range answers {
			o.tool(toolAsyncQuestion, a.Question, resultOf(a.Answer, false))
		}
		if len(answers) == 0 {
			o.text(model.RecordPrompt, "", promptOf(it))
		}
	case itemWords:
		o.text(model.RecordText, "", wordsOf(it))
	case itemPlan:
		o.text(model.RecordText, "", it.Text)
	case itemCompaction:
		o.notice(model.NoticeCompacted, "Conversation compacted")
	case itemCommand:
		o.tool(toolBash, scriptOf(it.Command), resultOf(commandOutput(it), failed))
	case itemEdit:
		o.tool(toolPatch, strings.Join(pathsOf(it, cwd), ", "), resultOf(cmp.Or(it.Stderr, declined(it)), failed))
	case itemMCP:
		o.tool(it.Server+" - "+it.Tool+" (MCP)", firstArgument(it.Arguments), mcpResult(it))
	case itemTool:
		o.tool(it.Tool, firstArgument(it.Arguments), resultOf(cmp.Or(textOf(it.Returned), stringOf(it.Error)), failed))
	case itemAgents:
		o.tool(it.Tool, cmp.Or(it.Prompt, nicknames(it)), resultOf(agentStates(it), failed))
	case itemAgent:
		o.notice(model.NoticeTask, "subagent "+cmp.Or(it.AgentPath, it.AgentThread)+" "+it.Kind)
	case itemSearch:
		o.tool(toolSearch, it.Query, model.ToolResult{})
	case itemImage:
		o.tool(toolImage, relative(pathOfURI(it.Path), cwd), model.ToolResult{})
	case itemMade:
		o.tool(toolMade, it.Revised, model.ToolResult{Error: failed})
	case itemReview:
		o.notice(model.NoticeInfo, strings.TrimSuffix("code review started: "+it.Hint, ": "))
	case itemExtension:
		switch it.Kind {
		case extensionSearch:
			o.tool(toolSearch, it.Query, model.ToolResult{})
		case extensionMade:
			o.tool(toolMade, it.RevisedExt, model.ToolResult{Error: failed})
		}
	}
}

// How a call ended, when it didn't go well.
const (
	statusFailed   = "failed"
	statusDeclined = "declined"
)

// promptMark ends what an editor's extension puts before what you typed.
const promptMark = "## My request for Codex:"

// promptOf is what you typed, without what an editor added before it.
func promptOf(it item) string {
	text := textOf(it.Content)
	if _, typed, ok := strings.Cut(text, promptMark); ok {
		return typed
	}
	return text
}

// answerTag surrounds the message in which Codex passes on your answers to
// questions that didn't wait for them, as JSON: an answer, or a list of them.
const answerTag = "send_user_message_question_reply>"

// asyncAnswer is your answer to one such question.
type asyncAnswer struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`
	// Item is a list as JSON: the tool, then its call, whose id the message that
	// asked has too.
	Item string `json:"questionItemId"`
}

// answersOf are the answers that message has; none for one you typed. One in
// another form is an answer whose question isn't known.
func answersOf(it item) []asyncAnswer {
	said, ok := strings.CutPrefix(strings.TrimSpace(promptOf(it)), "<"+answerTag)
	if !ok {
		return nil
	}
	said = strings.TrimSpace(strings.TrimSuffix(said, "</"+answerTag))
	var several []asyncAnswer
	if decode([]byte(said), &several) && len(several) > 0 && !slices.Contains(several, asyncAnswer{}) {
		return several
	}
	var one asyncAnswer
	if decode([]byte(said), &one) && one != (asyncAnswer{}) {
		return []asyncAnswer{one}
	}
	return []asyncAnswer{{Answer: said}}
}

// reply says which questions such a message answers: by the id of the message
// that asked each, or all, where an answer names none.
type reply struct {
	to  []string
	all bool
}

func (r reply) answers(message string) bool { return r.all || slices.Contains(r.to, message) }

func replyOf(answers []asyncAnswer) reply {
	var r reply
	for _, a := range answers {
		var call []string
		if !decode([]byte(a.Item), &call) || len(call) != 2 {
			return reply{all: true}
		}
		r.to = append(r.to, call[1])
	}
	return r
}

// wordsOf is a message of Codex's. One that asks without waiting for an answer
// has its questions, and their options, in its text; any that isn't there is
// added.
func wordsOf(it item) string {
	text := textOf(it.Content)
	words := []string{text}
	for _, q := range it.Questions {
		if !strings.Contains(text, q.Title) {
			words = append(words, strings.Join(append([]string{q.Title}, q.Options...), "\n- "))
		}
	}
	return strings.TrimSpace(strings.Join(words, "\n\n"))
}

// shellFlags are the flags after which a shell takes its script.
var shellFlags = []string{"-c", "-lc"}

// scriptOf is the command a shell ran, as Codex wrote it, or argv itself
// when no shell did.
func scriptOf(argv []string) string {
	if len(argv) == 3 && slices.Contains(shellFlags, argv[1]) {
		return argv[2]
	}
	return strings.Join(argv, " ")
}

// commandOutput is what a command wrote, or how it ended when it failed
// without a word.
func commandOutput(it item) string {
	switch {
	case strings.TrimSpace(it.Output) != "":
		return it.Output
	case it.Status == statusFailed && it.ExitCode != nil:
		return "exit status " + strconv.Itoa(*it.ExitCode)
	}
	return declined(it)
}

func declined(it item) string {
	if it.Status == statusDeclined {
		return "declined"
	}
	return ""
}

// pathsOf is the files an edit changed, sorted, those under cwd from there.
func pathsOf(it item, cwd string) []string {
	paths := make([]string, 0, len(it.Changes))
	for path := range it.Changes {
		paths = append(paths, relative(path, cwd))
	}
	slices.Sort(paths)
	return paths
}

func relative(path, cwd string) string {
	if rel, err := filepath.Rel(cwd, path); cwd != "" && err == nil && filepath.IsLocal(rel) {
		return rel
	}
	return path
}

// pathOfURI is the path a file: URI names, or s itself for anything else.
func pathOfURI(s string) string {
	if u, err := url.Parse(s); err == nil && u.Scheme == "file" {
		return u.Path
	}
	return s
}

// mcpResult is what an MCP tool returned: its text, or its error.
func mcpResult(it item) model.ToolResult {
	var returned struct {
		Content []content `json:"content"`
		IsError bool      `json:"isError"`
	}
	var refused struct {
		Message string `json:"message"`
	}
	if len(it.Error) > 0 && decode(it.Error, &refused) && refused.Message != "" {
		return resultOf(refused.Message, true)
	}
	if len(it.Result) > 0 && !decode(it.Result, &returned) {
		returned.Content = nil
	}
	return resultOf(textOf(returned.Content), returned.IsError || it.Status == statusFailed)
}

func nicknames(it item) string {
	names := make([]string, 0, len(it.Agents))
	for _, a := range it.Agents {
		names = append(names, cmp.Or(a.Nickname, a.Thread))
	}
	return strings.Join(names, ", ")
}

// agentStates says what the subagents a call reached were doing after it,
// each in a line, then what one that ended had to say.
func agentStates(it item) string {
	names := map[string]string{}
	for _, a := range it.Agents {
		names[a.Thread] = a.Nickname
	}
	var lines []string
	for _, thread := range slices.Sorted(maps.Keys(it.States)) {
		state, words := agentState(it.States[thread])
		lines = append(lines, cmp.Or(names[thread], thread)+": "+strings.ReplaceAll(state, "_", " "))
		if words != "" {
			lines = append(lines, words)
		}
	}
	return strings.Join(lines, "\n")
}

// agentState reads a subagent's state: a word, or an object whose one key
// is, with the subagent's last message or its error.
func agentState(raw json.RawMessage) (state, words string) {
	if state = stringOf(raw); state != "" {
		return state, ""
	}
	var ended map[string]string
	if decode(raw, &ended) {
		for state, words = range ended {
			return state, words
		}
	}
	return "unknown", ""
}

// stringOf is raw as a JSON string's text; "" for anything else.
func stringOf(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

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
		if s := stringOf(value); strings.TrimSpace(s) != "" {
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

// resultOf summarizes what a tool returned: how many lines, and the first
// of them.
func resultOf(s string, failed bool) model.ToolResult {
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

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
