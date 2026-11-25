package claude

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// A transcript's lines become the records an agent's view shows, in Claude
// Code's own shape. As of Claude Code 2.1.292 a transcript holds one JSON
// object per line:
//   - user: the user's prompts (message.content a string, or text and image
//     blocks), tool results given to Claude (tool_result blocks), and what
//     Claude Code says as the user: a slash command and its output
//     (<command-name>, <local-command-stdout>), a background task's end
//     (<task-notification>, promptSource "system"), an interruption
//     ([Request interrupted…]), a compaction's summary (isCompactSummary).
//     isMeta marks what Claude Code adds for the model alone;
//   - assistant: one record per content block of a response: text,
//     tool_use, thinking (left out), and API errors (isApiErrorMessage);
//   - attachment: what Claude Code attaches to a turn; only a prompt typed
//     while Claude worked (queued_command, commandMode "prompt") is the
//     user's;
//   - system: a compaction (compact_boundary), warnings and refusals;
//   - bookkeeping Claude Code keeps for itself (ai-title, mode, last-prompt,
//     file-history-snapshot, queue-operation…), which aren't records.
// A subagent's records (isSidechain) live in their own transcripts; the
// parent shows the subagent as its Agent or Task tool call.

const (
	// recordRunes caps a prompt's, Claude's or a notice's text.
	recordRunes = 4000
	// inputRunes caps a tool call's one-line input.
	inputRunes = 200
	// headLines and headRunes cap how many lines of a tool's result are kept,
	// and the length of each.
	headLines = 40
	headRunes = 240
)

// decoded marks the lines worth decoding: user, assistant and system
// records, and a prompt typed while Claude worked. The rest, most
// attachments included, are skipped undecoded.
var decoded = [][]byte{[]byte(`"type":"user"`), []byte(`"type":"assistant"`), []byte(`"type":"system"`), []byte(`"queued_command"`)}

// toolUseIDPeek finds a tool result's call, and toolUsePeek a tool call's
// id and name, in the first bytes of a line too long to decode. As of
// 2.1.292 a response's message gives its role, then its content, whose one
// block (a call) gives its type, id and name before its input.
var (
	toolUseIDPeek = regexp.MustCompile(`"tool_use_id":"([A-Za-z0-9_-]{1,100})"`)
	toolUsePeek   = regexp.MustCompile(`"role":"assistant","content":\[\{"type":"tool_use","id":"([A-Za-z0-9_-]{1,100})","name":"([A-Za-z0-9_.:-]{1,200})","input":`)
)

// entries is what a line holds: records in order, the tool call id beside
// each record that is a call, and the tool results it gives, by call.
type entries struct {
	records []model.Record
	callIDs []string // beside records: the tool call's id, or ""
	results map[string]model.ToolResult
}

func (e *entries) add(r model.Record, callID string) {
	e.records = append(e.records, r)
	e.callIDs = append(e.callIDs, callID)
}

func (e *entries) result(callID string, r model.ToolResult) {
	if e.results == nil {
		e.results = map[string]model.ToolResult{}
	}
	e.results[callID] = r
}

type rawLine struct {
	Type              string          `json:"type"`
	Subtype           string          `json:"subtype"`
	Timestamp         string          `json:"timestamp"`
	IsSidechain       bool            `json:"isSidechain"`
	IsMeta            bool            `json:"isMeta"`
	IsCompactSummary  bool            `json:"isCompactSummary"`
	IsAPIErrorMessage bool            `json:"isApiErrorMessage"`
	PromptSource      string          `json:"promptSource"`
	Cwd               string          `json:"cwd"`
	Content           json.RawMessage `json:"content"`
	Message           struct {
		Model   string          `json:"model"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Attachment struct {
		Type        string `json:"type"`
		CommandMode string `json:"commandMode"`
		Prompt      string `json:"prompt"`
		IsMeta      bool   `json:"isMeta"`
	} `json:"attachment"`
}

type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

// parseLine parses the transcript line starting at offset. size is the
// line's full length: line may be only its first bytes for a line too long
// to decode, of which only a tool result's call is read. In a
// conversation's transcript, subagent records (isSidechain) are left out;
// in a subagent's own transcript (sidechain), every record counts.
func parseLine(line []byte, offset, size int64, sidechain bool) entries {
	var out entries
	if int64(len(line)) < size {
		peekLine(&out, line, offset, size, sidechain)
		return out
	}
	if !slices.ContainsFunc(decoded, func(m []byte) bool { return bytes.Contains(line, m) }) {
		return out
	}
	// A field of an unexpected type is left zero rather than losing the rest
	// of the record.
	var raw rawLine
	err := json.Unmarshal(line, &raw)
	if _, mistyped := errors.AsType[*json.UnmarshalTypeError](err); err != nil && !mistyped {
		return out
	}
	if raw.IsSidechain && !sidechain {
		return out
	}
	p := parser{out: &out, offset: offset, at: parseTime(raw.Timestamp), cwd: raw.Cwd}
	switch raw.Type {
	case "user":
		p.user(raw)
	case "assistant":
		p.assistant(raw)
	case "system":
		p.system(raw)
	case "attachment":
		if a := raw.Attachment; a.Type == "queued_command" && a.CommandMode == "prompt" && !a.IsMeta {
			p.prompt(a.Prompt)
		}
	}
	return out
}

// peekLine reads the first bytes of a line too long to decode: a tool
// result, described by its size; a tool call (a Write of a large file) from
// its input's first fields; or a user message too long to show. Fields
// after the message (time, folder, isMeta) are out of reach, so such a
// record has no time and its path stays whole.
func peekLine(out *entries, line []byte, offset, size int64, sidechain bool) {
	if !sidechain && bytes.Contains(line, []byte(`"isSidechain":true`)) {
		return
	}
	p := parser{out: out, offset: offset}
	switch {
	case bytes.Contains(line, []byte(`"type":"user"`)):
		if m := toolUseIDPeek.FindSubmatch(line); m != nil {
			out.result(string(m[1]), model.ToolResult{TooLong: true, Bytes: size})
			return
		}
		p.text(model.RecordNotice, model.NoticeInfo, "a message of "+model.FormatBytes(uint64(max(size, 0)))+", too long to show")
	default:
		if m := toolUsePeek.FindSubmatchIndex(line); m != nil {
			name := string(line[m[4]:m[5]])
			p.add(model.Record{Kind: model.RecordTool, Tool: &model.ToolCall{Name: toolName(name), Input: callInput(name, line[m[1]:], "")}}, string(line[m[2]:m[3]]))
		}
	}
}

// parser makes one line's records, each named by its line's offset and its
// place in the line.
type parser struct {
	out    *entries
	offset int64
	at     time.Time
	cwd    string
}

func (p parser) id() string { return fmt.Sprintf("%d.%d", p.offset, len(p.out.records)) }

func (p parser) add(r model.Record, callID string) {
	r.ID, r.At = p.id(), p.at
	p.out.add(r, callID)
}

func (p parser) text(kind model.RecordKind, notice model.NoticeKind, s string) {
	text, cut := textutil.Text(s, recordRunes)
	if text == "" {
		return
	}
	p.add(model.Record{Kind: kind, Notice: notice, Text: text, Cut: cut}, "")
}

func (p parser) prompt(s string) { p.text(model.RecordPrompt, "", s) }

// user handles a user record: what the user typed, tool results given to
// Claude, and what Claude Code says as the user. What it adds for the model
// alone (isMeta), and a compaction's summary, which the compaction's own
// notice stands for, aren't records.
func (p parser) user(raw rawLine) {
	if raw.IsMeta || raw.IsCompactSummary {
		return
	}
	system := raw.PromptSource == "system"
	var s string
	if json.Unmarshal(raw.Message.Content, &s) == nil {
		p.said(s, system)
		return
	}
	var blocks []block
	if json.Unmarshal(raw.Message.Content, &blocks) != nil {
		return
	}
	images := 0
	for _, b := range blocks {
		switch b.Type {
		case "text":
			p.said(b.Text, system)
		case "image":
			images++
		case "tool_result":
			p.out.result(b.ToolUseID, toolResult(b))
		}
	}
	if images > 0 && !system {
		p.prompt(strings.Repeat("[image] ", images))
	}
}

// taggedNames are the tags Claude Code wraps a command's output in, and a
// shell command (!) or memory (#) the user typed.
const taggedNames = `local-command-stdout|local-command-stderr|bash-input|bash-stdout|bash-stderr|user-memory-input`

// commandName and the rest are the tags Claude Code writes non-prompt user
// actions in, as of 2.1.292.
var (
	commandName = regexp.MustCompile(`(?s)<command-name>(.*?)</command-name>`)
	commandArgs = regexp.MustCompile(`(?s)<command-args>(.*?)</command-args>`)
	tagged      = regexp.MustCompile(`(?s)<(` + taggedNames + `)>(.*?)</(?:` + taggedNames + `)>`)
	taskStatus  = regexp.MustCompile(`(?s)<status>(.*?)</status>`)
	taskSummary = regexp.MustCompile(`(?s)<summary>(.*?)</summary>`)
)

// said handles a user record's text: a prompt, unless Claude Code wrote it
// as the user (system) or it has one of the shapes of a non-prompt action.
func (p parser) said(s string, system bool) {
	t := strings.TrimSpace(s)
	switch {
	case strings.HasPrefix(t, "<task-notification>"):
		p.task(t)
	case system, strings.HasPrefix(t, "<local-command-caveat>"):
	case strings.HasPrefix(t, "[Request interrupted"):
		p.text(model.RecordNotice, model.NoticeInterrupted, "interrupted by you")
	case strings.HasPrefix(t, "<command-name>"):
		name, args := firstGroup(commandName, t), firstGroup(commandArgs, t)
		p.prompt(strings.TrimSpace(name + " " + args))
	case tagged.MatchString(t):
		for _, m := range tagged.FindAllStringSubmatch(t, -1) {
			switch m[1] {
			case "bash-input":
				p.prompt("! " + m[2])
			case "user-memory-input":
				p.prompt("# " + m[2])
			default:
				p.text(model.RecordNotice, model.NoticeOutput, m[2])
			}
		}
	default:
		p.prompt(s)
	}
}

// task handles a background task's end, as Claude Code tells the session.
func (p parser) task(s string) {
	text := "a background task " + cmp.Or(firstGroup(taskStatus, s), "ended")
	if summary := firstGroup(taskSummary, s); summary != "" {
		text += ": " + summary
	}
	p.text(model.RecordNotice, model.NoticeTask, text)
}

// assistant handles one block of Claude's response: words or a tool call.
// Thinking isn't shown. API errors, and what Claude Code says in Claude's
// place (model "<synthetic>"), are notices.
func (p parser) assistant(raw rawLine) {
	var blocks []block
	if json.Unmarshal(raw.Message.Content, &blocks) != nil {
		var s string
		if json.Unmarshal(raw.Message.Content, &s) == nil {
			blocks = []block{{Type: "text", Text: s}}
		}
	}
	for _, b := range blocks {
		switch {
		case b.Type == "text" && raw.IsAPIErrorMessage:
			p.text(model.RecordNotice, model.NoticeError, b.Text)
		case b.Type == "text" && raw.Message.Model == "<synthetic>":
			p.text(model.RecordNotice, model.NoticeInfo, b.Text)
		case b.Type == "text":
			p.text(model.RecordText, "", b.Text)
		case b.Type == "tool_use":
			p.add(model.Record{Kind: model.RecordTool, Tool: &model.ToolCall{Name: toolName(b.Name), Input: callInput(b.Name, b.Input, p.cwd)}}, b.ID)
		}
	}
}

// system handles what Claude Code says beside the conversation: a
// compaction, warning, refusal or error. Bookkeeping (turn durations, hook
// results, recaps) isn't shown.
func (p parser) system(raw rawLine) {
	var content string
	if json.Unmarshal(raw.Content, &content) != nil && raw.Subtype != "compact_boundary" {
		return
	}
	switch {
	case raw.Subtype == "compact_boundary":
		p.text(model.RecordNotice, model.NoticeCompacted, cmp.Or(content, "Conversation compacted"))
	case raw.Subtype == "informational":
		p.text(model.RecordNotice, model.NoticeInfo, content)
	case strings.Contains(raw.Subtype, "refusal"), strings.Contains(raw.Subtype, "error"):
		p.text(model.RecordNotice, model.NoticeError, content)
	}
}

// toolResult summarizes a tool result block: its line count, the first
// lines, and whether it failed. Images and other blocks count a line each.
func toolResult(b block) model.ToolResult {
	var s string
	if json.Unmarshal(b.Content, &s) != nil {
		var parts []block
		if json.Unmarshal(b.Content, &parts) == nil {
			lines := make([]string, 0, len(parts))
			for _, part := range parts {
				switch part.Type {
				case "text":
					lines = append(lines, part.Text)
				default:
					lines = append(lines, "["+strings.ReplaceAll(part.Type, "_", " ")+"]")
				}
			}
			s = strings.Join(lines, "\n")
		}
	}
	if b.IsError {
		s = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(s), "<tool_use_error>"), "</tool_use_error>")
	}
	text, _ := textutil.Text(s, 0)
	r := model.ToolResult{Error: b.IsError}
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

// toolName names a tool as Claude Code shows it: an MCP tool as
// "server - tool (MCP)", any other as is.
func toolName(name string) string {
	if rest, ok := strings.CutPrefix(name, "mcp__"); ok {
		if server, tool, ok := strings.Cut(rest, "__"); ok {
			name = server + " - " + tool + " (MCP)"
		}
	}
	return textutil.Clean(name, maxTitleRunes)
}

// inputFields lists, per tool, the input fields that say what it was given,
// as Claude Code shows the call. Other tools show their first text field.
var inputFields = map[string][]string{
	"Bash": {"command"}, "Monitor": {"command"},
	"Read": {"file_path"}, "Write": {"file_path"}, "Edit": {"file_path"}, "MultiEdit": {"file_path"},
	"NotebookEdit": {"notebook_path"}, "NotebookRead": {"notebook_path"},
	"Glob": {"pattern"}, "Grep": {"pattern"},
	"WebFetch": {"url"}, "WebSearch": {"query"},
	"Agent": {"description"}, "Task": {"description"},
	"Skill": {"skill"}, "ToolSearch": {"query"}, "Workflow": {"name", "scriptPath"},
	"TaskOutput": {"task_id"}, "TaskStop": {"task_id"},
	"BashOutput": {"bash_id"}, "KillShell": {"shell_id"}, "SlashCommand": {"command"},
}

// pathFields are the fields that name a file, shown relative to the
// session's folder.
var pathFields = map[string]bool{"file_path": true, "notebook_path": true, "scriptPath": true}

// callInput returns a tool call's input on one line, with escape sequences
// removed whole. input may be truncated, from a line too long to decode;
// the fields before the cut are read.
func callInput(name string, input []byte, cwd string) string {
	fields := textFields(input)
	field, value := "", ""
	known := false
	if want, ok := inputFields[name]; ok {
		known = true
		for _, f := range want {
			if i := slices.IndexFunc(fields, func(kv [2]string) bool { return kv[0] == f }); i >= 0 {
				field, value = fields[i][0], fields[i][1]
				break
			}
		}
	} else if len(fields) > 0 {
		field, value = fields[0][0], fields[0][1]
	}
	if pathFields[field] && cwd != "" {
		if rel, err := filepath.Rel(cwd, value); err == nil && !strings.HasPrefix(rel, "..") {
			value = rel
		}
	}
	value, _ = textutil.Text(value, 0)
	first, rest, more := strings.Cut(strings.TrimSpace(value), "\n")
	if more && strings.TrimSpace(rest) != "" {
		first += " …"
	}
	// An unknown tool's field names its value; without it the chief sees a
	// bare value it has no name to recognize. Known tools' fields are their
	// own context and stay off the line.
	if !known && field != "" && first != "" {
		// Quote the value so a secret with spaces is one value the errand's
		// scrubber can take whole, not its first word. Cut inside the quotes
		// if it would not fit, so the closing quote the scrubber needs is
		// never the part that falls off.
		room := inputRunes - utf8.RuneCountInString(field) - 1
		q := strconv.Quote(first)
		if n := utf8.RuneCountInString(q); n > room {
			if room <= 2 {
				q = `""`
			} else {
				q = string([]rune(q)[:room-2]) + `…"`
			}
		}
		first = field + "=" + q
	}
	return textutil.Clean(first, inputRunes)
}

// textFields returns an object's non-blank text fields in order, as far as
// it can be read.
func textFields(input []byte) [][2]string {
	dec := json.NewDecoder(bytes.NewReader(input))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil
	}
	var out [][2]string
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return out
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return out
		}
		var s string
		if k, ok := key.(string); ok && json.Unmarshal(v, &s) == nil && strings.TrimSpace(s) != "" {
			out = append(out, [2]string{k, s})
		}
	}
	return out
}

// cutRunes cuts s to n runes, the last being "…". Leading spaces stay, so
// a line of output keeps its indent.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	i := 0
	for j := range s {
		if i == n-1 {
			return s[:j] + "…"
		}
		i++
	}
	return s
}

func firstGroup(re *regexp.Regexp, s string) string {
	if m := re.FindStringSubmatch(s); m != nil {
		return strings.TrimSpace(m[1])
	}
	return ""
}

// parseTime parses a record's timestamp; zero when it has none attn reads.
func parseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}
