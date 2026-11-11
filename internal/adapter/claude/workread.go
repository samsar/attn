package claude

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/textutil"
)

// A conversation's background work is kept by the transcript reader, one
// log per recently read conversation: the poll asks how much of each run's
// work is running, and an agent's view asks what the work is. Each log has
// its own lock, so a long first read of one conversation blocks no other.

const (
	// maxWorkflowAgents caps the agents kept and listed per workflow, keeping
	// the newest.
	maxWorkflowAgents = 50
	// journalLineBytes is the longest journal line decoded; a longer one (an
	// agent's long result) is read only for its type and agent.
	journalLineBytes = 64 << 10
	// maxProjectDirs caps the session directories searched for a subagent's
	// transcript that isn't beside its conversation's.
	maxProjectDirs = 512
)

var (
	journalType    = regexp.MustCompile(`"type":"([a-z]{1,20})"`)
	journalAgentID = regexp.MustCompile(`"agentId":"([A-Za-z0-9_-]{1,64})"`)
)

// workLogs holds the work of recently read conversations, by session.
type workLogs struct {
	mu   sync.Mutex // guards logs, tick, keep, and each log's used
	logs map[string]*workLog
	tick int64
	// keep is how many logs are kept: maxWorkLogs, or twice the conversations
	// the poll reads if more, so no poll rereads from scratch what the last
	// one read.
	keep int
	// scans are the read buffers, one per read in progress.
	scans sync.Pool
}

func newWorkLogs() *workLogs {
	return &workLogs{logs: map[string]*workLog{}, keep: maxWorkLogs, scans: sync.Pool{New: func() any { return newLineScan() }}}
}

type journalLine struct {
	Type    string `json:"type"`
	AgentID string `json:"agentId"`
	Label   string `json:"label"`
	Phase   string `json:"phase"`
}

// journal is what a workflow's journal says, read incrementally.
type journal struct {
	info   os.FileInfo
	offset int64
	agents []journalAgent
}

type journalAgent struct {
	id, label, phase string
	done             bool
}

// Running counts conversation q's background work running in the process
// that began at q.Since, by kind, except jobs, and returns the ids of the
// jobs it started, reading the transcript as far as it has grown. A
// transcript attn can't find or read gives none.
func (t *TranscriptReader) Running(q node.WorkQuery) (model.WorkCounts, []string) {
	var counts model.WorkCounts
	var jobs []string
	err := t.withWork(q.SessionID, q.Cwd, func(w *workLog, _ *lineScan) error {
		counts, jobs = w.running(q.Since)
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.log.Debug("background work unreadable", ErrAttr(err))
	}
	return counts, jobs
}

// KeepWork keeps the work of at least twice n conversations, n being how
// many the poll reads at once, so logs an agent's view reads between polls
// never push out the poll's.
func (t *TranscriptReader) KeepWork(n int) {
	t.work.mu.Lock()
	defer t.work.mu.Unlock()
	t.work.keep = max(maxWorkLogs, 2*n)
}

// Work returns conversation q's background work, newest first, each
// workflow followed by its agents: what runs, what ended and how, and
// whether attn can show its transcript or output. Work begun before
// q.Since that never reported an end can't be told.
func (t *TranscriptReader) Work(_ context.Context, q node.WorkQuery) (model.Work, error) {
	out := model.Work{SessionID: q.SessionID, Items: []model.WorkItem{}}
	err := t.withWork(q.SessionID, q.Cwd, func(w *workLog, scan *lineScan) error {
		out.Partial = w.partial
		for _, it := range slices.Backward(w.items) {
			shown := t.shown(w, it)
			if it.Status == model.WorkRunning && !it.runsIn(q.Since) {
				shown.Status, shown.Detail = model.WorkUnknown, "an earlier process of its session began it"
			}
			out.Items = append(out.Items, shown)
			if it.Kind == model.WorkWorkflow {
				out.Items = append(out.Items, t.workflowAgents(it, shown, scan)...)
			}
		}
		return nil
	})
	switch {
	case errors.Is(err, errNoTranscript), errors.Is(err, fs.ErrNotExist):
		out.Missing = true
		return out, nil
	case err != nil:
		return out, pathless(err)
	}
	out.Running = model.CountRunning(out.Items)
	return out, nil
}

// errNoTranscript: attn can't find the conversation's transcript.
var errNoTranscript = errors.New("no transcript")

// withWork reads conversation sessionID's work as far as its transcript
// has grown and passes it to fn, with the read buffers, under the log's
// lock.
func (t *TranscriptReader) withWork(sessionID, cwd string, fn func(*workLog, *lineScan) error) error {
	if !sessionIDShape.MatchString(sessionID) {
		return errNoTranscript
	}
	path, err := t.find(cwd, sessionID)
	switch {
	case err != nil:
		return err
	case path == "":
		return errNoTranscript
	}
	w := t.work.log(sessionID, path)
	w.mu.Lock()
	defer w.mu.Unlock()
	scan := t.work.scans.Get().(*lineScan)
	defer t.work.scans.Put(scan)
	if err := w.follow(scan); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			t.forget(sessionID)
			t.work.drop(w)
		}
		return err
	}
	return fn(w, scan)
}

// log returns the log of conversation sessionID, whose transcript is path:
// the kept one, or a new one, dropping the least recently read past keep.
func (l *workLogs) log(sessionID, path string) *workLog {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.tick++
	w := l.logs[sessionID]
	if w == nil || w.path != path {
		w = newWorkLog(sessionID, path)
		l.logs[sessionID] = w
	}
	w.used = l.tick
	for len(l.logs) > l.keep {
		oldest := ""
		for id, o := range l.logs {
			if oldest == "" || o.used < l.logs[oldest].used {
				oldest = id
			}
		}
		delete(l.logs, oldest)
	}
	return w
}

// drop forgets log w, whose transcript is gone, unless another replaced
// it.
func (l *workLogs) drop(w *workLog) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.logs[w.sessionID] == w {
		delete(l.logs, w.sessionID)
	}
}

// shown returns it as the agent's view shows it, including whether it has
// something to read.
func (t *TranscriptReader) shown(w *workLog, it *workItem) model.WorkItem {
	out := it.WorkItem
	switch it.Kind {
	case model.WorkSubagent:
		out.Readable = t.subagentFile(w, it, false) != ""
	case model.WorkShell, model.WorkMonitor:
		out.Readable = t.outputFile(w, it) != ""
	case model.WorkWorkflow, model.WorkWorkflowAgent, model.WorkJob:
	}
	return out
}

// sessionDir is where Claude keeps conversation w's things beside its
// transcript: its subagents' transcripts and its workflows' runs.
func sessionDir(w *workLog) string { return strings.TrimSuffix(w.path, ".jsonl") }

// subagentFile returns subagent it's transcript: beside its conversation's;
// or where its result's output file links to (a forked conversation's
// subagents are its source session's); or, with search, in any of the
// first maxProjectDirs session directories of the project. "" for nowhere.
func (t *TranscriptReader) subagentFile(w *workLog, it *workItem, search bool) string {
	name := "agent-" + it.ID + ".jsonl"
	if p := filepath.Join(sessionDir(w), "subagents", name); isRegular(p) {
		return p
	}
	if target, err := os.Readlink(it.agentFile); err == nil && filepath.Base(target) == name && t.underProjects(target) && isRegular(target) {
		return target
	}
	if !search {
		return ""
	}
	project := filepath.Dir(w.path)
	f, err := os.Open(project)
	if err != nil {
		return ""
	}
	defer f.Close()
	dirs, err := f.ReadDir(maxProjectDirs)
	if err != nil {
		return ""
	}
	for _, d := range dirs {
		if p := filepath.Join(project, d.Name(), "subagents", name); d.IsDir() && isRegular(p) {
			return p
		}
	}
	return ""
}

// underProjects reports whether path is a clean absolute path under the
// projects directory.
func (t *TranscriptReader) underProjects(path string) bool {
	rel, err := filepath.Rel(t.projectsDir, path)
	return err == nil && filepath.IsAbs(path) && filepath.Clean(path) == path && rel != "." && !strings.HasPrefix(rel, "..")
}

// outputFile returns shell or monitor it's output file while it exists:
// the file its end named, or where Claude writes a task's output
// (tasks/<id>.output under Claude's /tmp directory, by project and
// session); "" when neither is a regular file.
func (t *TranscriptReader) outputFile(w *workLog, it *workItem) string {
	if validOutput(it.output, it.ID) {
		return it.output
	}
	p := filepath.Join(t.tasksRoot, filepath.Base(filepath.Dir(w.path)), w.sessionID, "tasks", it.ID+".output")
	if validOutput(p, it.ID) {
		return p
	}
	return ""
}

// validOutput reports whether path is task id's output file: a clean
// absolute path to a regular file, never a link, named tasks/<id>.output.
func validOutput(path, id string) bool {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path ||
		filepath.Base(path) != id+".output" || filepath.Base(filepath.Dir(path)) != "tasks" {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

// workflowDir returns workflow it's run directory, as its result named it,
// if it is within its conversation's project.
func (t *TranscriptReader) workflowDir(it *workItem) string {
	d := it.dir
	if !t.underProjects(d) || !workflowDirName.MatchString(filepath.Base(d)) || filepath.Base(filepath.Dir(d)) != "workflows" {
		return ""
	}
	return d
}

// workflowAgents returns workflow it's agents, newest first, per its
// journal read as far as it has grown: done once an agent returned its
// result; otherwise as the workflow wf is shown (running while it runs,
// unknown once it ended or can't be told). Callers hold the log's lock.
func (t *TranscriptReader) workflowAgents(it *workItem, wf model.WorkItem, scan *lineScan) []model.WorkItem {
	dir := t.workflowDir(it)
	if dir == "" {
		return nil
	}
	if err := it.journal.follow(filepath.Join(dir, "journal.jsonl"), scan); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			t.log.Debug("workflow journal unreadable", ErrAttr(err))
		}
		return nil
	}
	out := make([]model.WorkItem, 0, len(it.journal.agents))
	for _, a := range slices.Backward(it.journal.agents) {
		item := model.WorkItem{ID: a.id, Kind: model.WorkWorkflowAgent, Parent: it.ID, Type: a.phase, Label: a.label}
		switch {
		case a.done:
			item.Status = model.WorkFinished
		case wf.Status == model.WorkRunning:
			item.Status = model.WorkRunning
		default:
			item.Status, item.Detail = model.WorkUnknown, wf.Detail
		}
		// The journal has no times; the agent's files say when it began (its meta,
		// written at start) and last wrote.
		base := filepath.Join(dir, "agent-"+a.id)
		if info, err := os.Stat(base + ".meta.json"); err == nil {
			item.StartedAt = info.ModTime()
		}
		if info, err := os.Stat(base + ".jsonl"); err == nil && info.Mode().IsRegular() {
			item.Readable = true
			if item.Status.Ended() {
				item.EndedAt = info.ModTime()
			}
		}
		out = append(out, item)
	}
	return out
}

// follow reads what was written to the journal at path since the last
// read: which agents started, and which returned their result.
func (j *journal) follow(path string, scan *lineScan) error {
	f, err := openRegular(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if j.info == nil || !os.SameFile(j.info, info) || info.Size() < j.offset {
		*j = journal{}
	}
	j.info = info
	end, err := scan.each(f, j.offset, info.Size(), journalLineBytes, func(line []byte, _, n int64) { j.take(line, n) })
	if err != nil {
		return err
	}
	j.offset = end
	return nil
}

// take takes in one journal line of size bytes, line being its first
// bytes: an agent started (kept among the newest maxWorkflowAgents, with
// its label and phase), or one returned its result.
func (j *journal) take(line []byte, size int64) {
	var l journalLine
	if int64(len(line)) == size {
		if json.Unmarshal(line, &l) != nil {
			return
		}
	} else {
		l.Type, l.AgentID = firstSubmatch(journalType, line), firstSubmatch(journalAgentID, line)
	}
	if !workID.MatchString(l.AgentID) {
		return
	}
	i := slices.IndexFunc(j.agents, func(a journalAgent) bool { return a.id == l.AgentID })
	switch {
	case l.Type == "started" && i < 0:
		j.agents = append(j.agents, journalAgent{id: l.AgentID, label: textutil.Clean(l.Label, workRunes), phase: textutil.Clean(l.Phase, workRunes)})
		if len(j.agents) > maxWorkflowAgents {
			j.agents = slices.Delete(j.agents, 0, 1)
		}
	case l.Type == "result" && i >= 0:
		j.agents[i].done = true
	}
}

// itemFile returns where item's transcript or output is and how to read
// it; "" when attn has none to show. Subagent and command files are looked
// up after releasing the log's lock, as a subagent's may be in any of the
// project's sessions.
func (t *TranscriptReader) itemFile(q node.TranscriptQuery) (string, fileMode, error) {
	var (
		w    *workLog
		item workItem
		path string
	)
	err := t.withWork(q.SessionID, q.Cwd, func(l *workLog, scan *lineScan) error {
		w = l
		for _, it := range w.items {
			switch {
			case it.ID == q.Item && (it.Kind == model.WorkSubagent || it.Kind == model.WorkShell || it.Kind == model.WorkMonitor):
				item = *it
				return nil
			case it.Kind == model.WorkWorkflow:
				if dir := t.workflowDir(it); dir != "" && t.workflowHas(it, dir, q.Item, scan) {
					path = filepath.Join(dir, "agent-"+q.Item+".jsonl")
					return nil
				}
			}
		}
		return nil
	})
	switch {
	case errors.Is(err, errNoTranscript):
		return "", modeConversation, nil
	case err != nil:
		return "", modeConversation, err
	case path != "":
		return path, modeSidechain, nil
	}
	switch item.Kind {
	case model.WorkSubagent:
		return t.subagentFile(w, &item, true), modeSidechain, nil
	case model.WorkShell, model.WorkMonitor:
		return t.outputFile(w, &item), modeOutput, nil
	case model.WorkWorkflow, model.WorkWorkflowAgent, model.WorkJob:
	}
	return "", modeConversation, nil
}

// workflowHas reports whether agent id belongs to workflow it, whose run
// directory is dir, per its journal. Callers hold the log's lock.
func (t *TranscriptReader) workflowHas(it *workItem, dir, id string, scan *lineScan) bool {
	if err := it.journal.follow(filepath.Join(dir, "journal.jsonl"), scan); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			t.log.Debug("workflow journal unreadable", ErrAttr(err))
		}
		return false
	}
	return slices.ContainsFunc(it.journal.agents, func(a journalAgent) bool { return a.id == id })
}

// tasksRoot is where Claude Code writes task output for user uid,
// /tmp/claude-<uid>, with a directory per project and session.
func tasksRoot(uid int) string { return filepath.Join("/tmp", "claude-"+strconv.Itoa(uid)) }
