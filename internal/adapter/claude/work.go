package claude

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// An agent's background work, read from its transcript as Claude Code
// 2.1.295 writes it. A launch is a tool call and its result, written as the
// tool returns:
//   - Agent (formerly Task): the result's agentId; the subagent runs in the
//     background, its transcript subagents/agent-<id>.jsonl beside the
//     conversation's;
//   - Workflow: the result's taskId and the run's directory
//     (transcriptDir), whose journal.jsonl says which agents it started
//     and which returned;
//   - Bash run in the background, or sent there while running: the
//     result's backgroundTaskId, its output in Claude's tasks/<id>.output;
//     Monitor likewise, by its taskId;
//   - Bash running claude --bg: the job, by the id claude --bg prints.
// An end is a <task-notification> Claude queues for the session (a
// queue-operation record, then the user record or attachment delivering
// it), with task-id, status and output-file; a monitor's events come the
// same way without a status. A TaskStop result stops a task, and a
// SendMessage that resumes a subagent runs it again. Only the
// conversation's own launches are listed, though notifications of its
// subagents' and workflow agents' tasks reach the session too.

const (
	// workTail is how much of a transcript the first read takes, and the most
	// any later read takes; unanswered launches have been seen within 2.5 MB
	// of the end.
	workTail = 4 << 20
	// workLineBytes is the longest line decoded; lines that launch or end work
	// have been seen up to 62 KB. Of a longer line only the first workPeekBytes
	// are read, for a queued notification's task and status, which come first.
	workLineBytes = 256 << 10
	workPeekBytes = peekBytes
	// maxWorkItems caps the work items kept per conversation, dropping the
	// oldest ended first; maxWorkCalls caps tool calls awaiting results.
	maxWorkItems = 50
	maxWorkCalls = 64
	// maxWorkLogs caps the conversations whose work is kept, dropping the
	// least recently read, unless the poll asks for more (KeepWork).
	maxWorkLogs = 64
	// maxJobIDs caps the ids taken from what claude --bg printed.
	maxJobIDs = 4
	// workRunes caps a label: a description, or a command's first line.
	workRunes = inputRunes
	// maxPathBytes is the longest path kept from a result; a longer one isn't
	// Claude's.
	maxPathBytes = 4 << 10
)

// The tools whose calls and results say what work a conversation started.
const (
	toolAgent    = "Agent"
	toolTask     = "Task"
	toolWorkflow = "Workflow"
	toolBash     = "Bash"
	toolMonitor  = "Monitor"
	toolTaskStop = "TaskStop"
	toolSendMsg  = "SendMessage"
	// statusDoneNow is the result status of a subagent that ran in the
	// foreground and finished with its call; a background one is
	// async_launched.
	statusDoneNow = "completed"
)

var (
	// What a line may mention if it says something of the work: a task's end;
	// a call of a tool that launches or stops work; a tool result naming a
	// task, as every launching or stopping result does except claude --bg's.
	notificationMarker = []byte("<task-notification>")
	resultMarker       = []byte(`"toolUseResult"`)
	callMarker         = []byte(`"tool_use"`)
	callNames          = wrapped(`"name":"`, `"`, toolAgent, toolTask, toolWorkflow, toolBash, toolMonitor, toolTaskStop, toolSendMsg)
	resultKeys         = wrapped(`"`, `":"`, "agentId", "taskId", "backgroundTaskId", "task_id", "resumedAgentId")
	// notificationBlock is one notification of a queued prompt, which can hold
	// several; taskIDTag and the rest are its parts.
	notificationBlock = regexp.MustCompile(`(?s)<task-notification>(.*?)(?:</task-notification>|$)`)
	taskIDTag         = regexp.MustCompile(`<task-id>([A-Za-z0-9_-]{1,64})</task-id>`)
	statusTag         = regexp.MustCompile(`<status>([a-z_]{1,40})</status>`)
	outputFileTag     = regexp.MustCompile(`<output-file>([^<\n]{1,1000})</output-file>`)
	timestampField    = regexp.MustCompile(`"timestamp":"([^"]{1,40})"`)
	// claudeBG matches a shell command that starts a background session, by
	// name or path.
	claudeBG = regexp.MustCompile(`(?:^|[\s;&|(/])claude(?:\s[^;&|\n]*)?\s--(?:bg|background)(?:\s|$)`)
	// printedJob is the id claude --bg prints after "backgrounded ·"; jobToken
	// is any word shaped like one.
	printedJob      = regexp.MustCompile(`backgrounded\s*·\s*([0-9a-f]{8})\b`)
	jobToken        = regexp.MustCompile(`\b[0-9a-f]{8}\b`)
	workflowDirName = regexp.MustCompile(`^wf_[A-Za-z0-9_-]{1,64}$`)
	// workID is the shape of a task id, which names its files.
	workID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

// workLog is what attn keeps of one conversation's background work, read
// from its transcript incrementally.
type workLog struct {
	sessionID string
	path      string
	// used is when it was last asked for, by the logs' counter, under their
	// lock; mu guards its workState.
	used int64
	mu   sync.Mutex
	workState
}

// workState is what the transcript said of the work, as far as it was
// read.
type workState struct {
	info   os.FileInfo // the file offset belongs to
	offset int64       // where the next read begins: a line's start
	// partial: reading began after the transcript's start, so earlier work is
	// unknown.
	partial bool
	// calls are tool calls that may launch or stop work, by id, awaiting their
	// results; callOrder is their order, oldest first.
	calls     map[string]workCall
	callOrder []string
	// items is the work, in start order.
	items []*workItem
}

type workCall struct {
	name, label, typ string
	claudeBG         bool
	at               time.Time
}

// workItem is one piece of work, with where its files are.
type workItem struct {
	model.WorkItem
	// output is its output file, as its end named it; dir a workflow's run
	// directory; agentFile a subagent's transcript, as its result's outputFile
	// links to it; jobIDs the ids a claude --bg command printed.
	output, dir, agentFile string
	jobIDs                 []string
	// ranFrom is when it last began running: its launch, or a resume.
	ranFrom time.Time
	// journal is a workflow's journal, as far as it was read.
	journal journal
}

// runsIn reports whether it runs in the process that began at since: it
// hasn't ended, and began running since then. Work begun by an earlier
// process of the session went with that process.
func (it *workItem) runsIn(since time.Time) bool {
	return it.Status == model.WorkRunning && (since.IsZero() || !it.ranFrom.Before(since))
}

type workLine struct {
	Type         string          `json:"type"`
	Operation    string          `json:"operation"`
	Content      json.RawMessage `json:"content"`
	Timestamp    string          `json:"timestamp"`
	PromptSource string          `json:"promptSource"`
	IsSidechain  bool            `json:"isSidechain"`
	Message      struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	ToolUseResult json.RawMessage `json:"toolUseResult"`
	Attachment    struct {
		Type        string `json:"type"`
		CommandMode string `json:"commandMode"`
		Prompt      string `json:"prompt"`
	} `json:"attachment"`
}

type workBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
}

type workInput struct {
	Description  string `json:"description"`
	SubagentType string `json:"subagent_type"`
	Command      string `json:"command"`
	Name         string `json:"name"`
	ScriptPath   string `json:"scriptPath"`
}

// workResult is what attn reads of a tool result, which Claude records
// beside the result's block (toolUseResult).
type workResult struct {
	AgentID          string `json:"agentId"`
	Status           string `json:"status"`
	Description      string `json:"description"`
	OutputFile       string `json:"outputFile"`
	TaskID           string `json:"taskId"`
	WorkflowName     string `json:"workflowName"`
	TranscriptDir    string `json:"transcriptDir"`
	BackgroundTaskID string `json:"backgroundTaskId"`
	Stdout           string `json:"stdout"`
	StoppedTaskID    string `json:"task_id"`
	ResumedAgentID   string `json:"resumedAgentId"`
}

// newWorkLog returns the unread work log of conversation sessionID, whose
// transcript is path.
func newWorkLog(sessionID, path string) *workLog {
	return &workLog{sessionID: sessionID, path: path, calls: map[string]workCall{}}
}

// follow reads what was written since the last read: the transcript's last
// workTail on the first read, after a replacement or truncation, or when
// more than that was written; otherwise what was appended. A line still
// being written waits for its newline.
func (w *workLog) follow(scan *lineScan) error {
	f, err := openRegular(w.path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	size := info.Size()
	start, skipFirst := w.offset, false
	switch {
	case w.info == nil || !os.SameFile(w.info, info) || size < w.offset:
		// A file new to attn, or a replacement: forget the old one.
		w.workState = workState{calls: map[string]workCall{}}
		start = max(0, size-workTail)
		w.partial = start > 0
	case size-w.offset > workTail:
		// More was written at once than a read takes, so work started in the
		// skipped part is unknown.
		start, w.partial = size-workTail, true
	}
	w.info = info
	if start > 0 && start != w.offset {
		// Mid-line: skip the line it begins in. Starting a byte early, a line
		// that begins exactly at start is read whole.
		start, skipFirst = start-1, true
	}
	end, err := scan.each(f, start, size, workLineBytes, func(line []byte, _, n int64) {
		if skipFirst {
			skipFirst = false
			return
		}
		w.consider(line, n)
	})
	if err != nil {
		return err
	}
	w.offset = end
	return nil
}

// wrapped returns each of names between before and after, as bytes to look
// for in a line.
func wrapped(before, after string, names ...string) [][]byte {
	out := make([][]byte, len(names))
	for i, n := range names {
		out[i] = []byte(before + n + after)
	}
	return out
}

func containsAny(line []byte, ms [][]byte) bool {
	return slices.ContainsFunc(ms, func(m []byte) bool { return bytes.Contains(line, m) })
}

// consider takes in what one line says of the work; line is its first
// bytes, of size bytes in all. Only lines that can say something are
// decoded; a tool result naming no task, the most common line, only
// releases its call.
func (w *workLog) consider(line []byte, size int64) {
	switch {
	case int64(len(line)) < size:
		w.peek(line[:min(len(line), workPeekBytes)])
		return
	case bytes.Contains(line, notificationMarker):
	case bytes.Contains(line, resultMarker):
		if !containsAny(line, resultKeys) && !w.answersClaudeBG(line) {
			if m := toolUseIDPeek.FindSubmatch(line[:min(len(line), workPeekBytes)]); m != nil {
				w.takeCall(string(m[1]))
			}
			return
		}
	case bytes.Contains(line, callMarker):
		if !containsAny(line, callNames) {
			return
		}
	default:
		return
	}
	var l workLine
	err := json.Unmarshal(line, &l)
	if _, mistyped := errors.AsType[*json.UnmarshalTypeError](err); err != nil && !mistyped {
		return
	}
	if l.IsSidechain {
		return
	}
	at := parseTime(l.Timestamp)
	switch l.Type {
	case "assistant":
		w.called(l.Message.Content, at)
	case "user":
		w.answered(l, at)
	case "queue-operation":
		if l.Operation == "enqueue" {
			w.notified(stringOf(l.Content), at)
		}
	case "attachment":
		if a := l.Attachment; a.Type == "queued_command" && a.CommandMode == "task-notification" {
			w.notified([]byte(a.Prompt), at)
		}
	}
}

// peek takes in the first bytes of a line too long to decode: a queued
// notification's task, status and queue time come first. A user record's
// time comes after its message, and Claude queues a notification before
// delivering it.
func (w *workLog) peek(prefix []byte) {
	if !bytes.HasPrefix(prefix, []byte(`{"type":"queue-operation"`)) || !bytes.Contains(prefix, []byte(`"operation":"enqueue"`)) {
		return
	}
	w.notified(prefix, parseTime(firstSubmatch(timestampField, prefix)))
}

// stringOf returns raw as a JSON string's text, or nil if it isn't one.
func stringOf(raw json.RawMessage) []byte {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return nil
	}
	return []byte(s)
}

// called keeps a response's calls that may launch or stop work.
func (w *workLog) called(content json.RawMessage, at time.Time) {
	var blocks []workBlock
	if json.Unmarshal(content, &blocks) != nil {
		return
	}
	for _, b := range blocks {
		if b.Type != "tool_use" || b.ID == "" {
			continue
		}
		switch b.Name {
		case toolAgent, toolTask, toolWorkflow, toolBash, toolMonitor, toolTaskStop, toolSendMsg:
		default:
			continue
		}
		var in workInput
		if json.Unmarshal(b.Input, &in) != nil {
			continue
		}
		c := workCall{name: b.Name, at: at, typ: textutil.Clean(in.SubagentType, workRunes)}
		switch b.Name {
		case toolWorkflow:
			c.label = cmp.Or(in.Name, strings.TrimSuffix(filepath.Base(in.ScriptPath), filepath.Ext(in.ScriptPath)))
		case toolBash, toolMonitor:
			c.label = cmp.Or(in.Description, firstLine(in.Command))
			c.claudeBG = b.Name == toolBash && claudeBG.MatchString(in.Command)
		default:
			c.label = in.Description
		}
		c.label = textutil.Clean(c.label, workRunes)
		w.keepCall(b.ID, c)
	}
}

// keepCall keeps call id until its result comes, dropping the oldest past
// maxWorkCalls; a result comes as its tool returns.
func (w *workLog) keepCall(id string, c workCall) {
	if _, ok := w.calls[id]; !ok {
		w.callOrder = append(w.callOrder, id)
	}
	w.calls[id] = c
	for len(w.callOrder) > maxWorkCalls {
		delete(w.calls, w.callOrder[0])
		w.callOrder = w.callOrder[1:]
	}
}

// answersClaudeBG reports whether line is the result of a kept claude --bg
// call, which names no task: the job id is in its output.
func (w *workLog) answersClaudeBG(line []byte) bool {
	for id, c := range w.calls {
		if c.claudeBG && bytes.Contains(line, []byte(`"tool_use_id":"`+id+`"`)) {
			return true
		}
	}
	return false
}

// takeCall returns call id and releases it, its result having come.
func (w *workLog) takeCall(id string) (workCall, bool) {
	c, ok := w.calls[id]
	if ok {
		delete(w.calls, id)
		w.callOrder = slices.DeleteFunc(w.callOrder, func(s string) bool { return s == id })
	}
	return c, ok
}

// answered takes in a user record: a tool result, which may launch or stop
// work, or a notification Claude delivered as the user.
func (w *workLog) answered(l workLine, at time.Time) {
	if l.PromptSource == "system" {
		if s := stringOf(l.Message.Content); s != nil {
			w.notified(s, at)
			return
		}
	}
	var blocks []workBlock
	if json.Unmarshal(l.Message.Content, &blocks) != nil {
		return
	}
	for _, b := range blocks {
		if b.Type != "tool_result" {
			continue
		}
		c, ok := w.takeCall(b.ToolUseID)
		if !ok {
			continue
		}
		var r workResult
		if json.Unmarshal(l.ToolUseResult, &r) != nil {
			continue // an error, in words
		}
		w.launched(c, r, at)
	}
}

// launched takes in what call c's result r says: a launch, a stop, or a
// subagent run again.
func (w *workLog) launched(c workCall, r workResult, at time.Time) {
	started := c.at
	if started.IsZero() {
		started = at
	}
	item := &workItem{Label: c.label, Status: model.WorkRunning, StartedAt: started, ranFrom: started}
	switch {
	case (c.name == toolAgent || c.name == toolTask) && r.AgentID != "":
		item.ID, item.Kind, item.Type = r.AgentID, model.WorkSubagent, c.typ
		item.Label = cmp.Or(item.Label, textutil.Clean(r.Description, workRunes))
		item.agentFile = keptPath(r.OutputFile)
		if r.Status == statusDoneNow {
			// It ran in the foreground and finished with its call.
			item.Status, item.EndedAt = model.WorkFinished, at
		}
	case c.name == toolWorkflow && r.TaskID != "":
		item.ID, item.Kind, item.dir = r.TaskID, model.WorkWorkflow, keptPath(r.TranscriptDir)
		item.Label = cmp.Or(textutil.Clean(r.WorkflowName, workRunes), item.Label)
	case c.name == toolBash && r.BackgroundTaskID != "":
		item.ID, item.Kind = r.BackgroundTaskID, model.WorkShell
	case c.name == toolMonitor && r.TaskID != "":
		item.ID, item.Kind = r.TaskID, model.WorkMonitor
	case c.name == toolBash && c.claudeBG:
		ids := printedJobs(r.Stdout)
		if len(ids) == 0 {
			return
		}
		item.ID, item.Kind, item.jobIDs = ids[0], model.WorkJob, ids
	case c.name == toolTaskStop && r.StoppedTaskID != "":
		w.ended(r.StoppedTaskID, model.WorkStopped, at, "")
		return
	case c.name == toolSendMsg && r.ResumedAgentID != "":
		if it := w.item(r.ResumedAgentID); it != nil && it.Kind == model.WorkSubagent {
			it.Status, it.EndedAt, it.ranFrom = model.WorkRunning, time.Time{}, at
		}
		return
	default:
		return
	}
	if !workID.MatchString(item.ID) || w.item(item.ID) != nil {
		return
	}
	w.add(item)
}

// keptPath returns p, a path a result names, or "" if longer than any of
// Claude's.
func keptPath(p string) string {
	if len(p) > maxPathBytes {
		return ""
	}
	return p
}

// printedJobs returns the ids of the jobs claude --bg printed it started:
// the one after "backgrounded ·", else every word shaped like one, which
// the jobs Claude lists tell apart.
func printedJobs(stdout string) []string {
	text, _ := textutil.Text(stdout, 0)
	if m := printedJob.FindStringSubmatch(text); m != nil {
		return []string{m[1]}
	}
	var ids []string
	for _, id := range jobToken.FindAllString(text, -1) {
		if !slices.Contains(ids, id) && len(ids) < maxJobIDs {
			ids = append(ids, id)
		}
	}
	return ids
}

// add keeps item, dropping the oldest ended item past maxWorkItems, or the
// oldest when none has ended.
func (w *workLog) add(item *workItem) {
	w.items = append(w.items, item)
	if len(w.items) <= maxWorkItems {
		return
	}
	i := slices.IndexFunc(w.items, func(it *workItem) bool { return it.Status != model.WorkRunning })
	w.items = slices.Delete(w.items, max(i, 0), max(i, 0)+1)
}

func (w *workLog) item(id string) *workItem {
	for _, it := range w.items {
		if it.ID == id {
			return it
		}
	}
	return nil
}

// notified takes in the task notifications of a prompt Claude queued: each
// with a status is its task's end. A monitor's events have none.
func (w *workLog) notified(prompt []byte, at time.Time) {
	for _, m := range notificationBlock.FindAllSubmatch(prompt, -1) {
		block := m[1]
		id, status := firstSubmatch(taskIDTag, block), firstSubmatch(statusTag, block)
		if id == "" || status == "" {
			continue
		}
		w.ended(id, endStatus(status), at, firstSubmatch(outputFileTag, block))
	}
}

// ended ends work id with status at at, its output in output. The first end
// stands: a notification is queued, then delivered, and each reports it.
func (w *workLog) ended(id string, status model.WorkStatus, at time.Time, output string) {
	it := w.item(id)
	if it == nil {
		return // a task this conversation's own calls didn't start
	}
	if output != "" && it.output == "" {
		it.output = output
	}
	if it.Status != model.WorkRunning {
		return
	}
	it.Status, it.EndedAt = status, at
}

// endStatus maps a notification's status to its task's end.
func endStatus(s string) model.WorkStatus {
	switch s {
	case "completed":
		return model.WorkFinished
	case "failed":
		return model.WorkFailed
	case "stopped", "killed", "cancelled":
		return model.WorkStopped
	}
	return model.WorkUnknown
}

// running counts the work running in the process that began at since, by
// kind, except jobs, which Claude's own list reports; and returns the ids
// of the jobs its claude --bg commands started.
func (w *workLog) running(since time.Time) (model.WorkCounts, []string) {
	var counts model.WorkCounts
	var jobs []string
	for _, it := range w.items {
		switch {
		case it.Kind == model.WorkJob:
			jobs = append(jobs, it.jobIDs...)
		case it.runsIn(since):
			counts.Add(it.Kind)
		}
	}
	return counts, jobs
}

// lineScan reads a file's lines in blocks through buffers it reuses, so
// reading allocates nothing.
type lineScan struct {
	block, line []byte
}

func newLineScan() *lineScan {
	return &lineScan{block: make([]byte, blockBytes), line: make([]byte, 0, workLineBytes)}
}

// each visits the complete lines of f in [start, end): each line's first
// maxLine bytes without its newline, its start, and its full length. It
// returns where the line it stopped in begins: end, or the start of a line
// still being written.
func (s *lineScan) each(f io.ReaderAt, start, end int64, maxLine int, visit func(line []byte, at, size int64)) (int64, error) {
	lineStart := start
	s.line = s.line[:0]
	for pos := start; pos < end; {
		n, err := f.ReadAt(s.block[:min(int64(len(s.block)), end-pos)], pos)
		if err != nil && !errors.Is(err, io.EOF) {
			return lineStart, err
		}
		if n == 0 {
			break
		}
		b := s.block[:n]
		for at := pos; len(b) > 0; {
			i := bytes.IndexByte(b, '\n')
			chunk := b
			if i >= 0 {
				chunk = b[:i]
			}
			if room := maxLine - len(s.line); room > 0 {
				s.line = append(s.line, chunk[:min(len(chunk), room)]...)
			}
			if i < 0 {
				break
			}
			stop := at + int64(i) + 1
			visit(s.line, lineStart, stop-lineStart-1)
			s.line, lineStart, at, b = s.line[:0], stop, stop, b[i+1:]
		}
		pos += int64(n)
	}
	return lineStart, nil
}

func firstSubmatch(re *regexp.Regexp, b []byte) string {
	if m := re.FindSubmatch(b); m != nil {
		return string(m[1])
	}
	return ""
}

// firstLine returns s's first non-blank line.
func firstLine(s string) string {
	for l := range strings.SplitSeq(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return ""
}
