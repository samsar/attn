package claude

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// The synthesized work fixtures (testdata/work) are one conversation's
// background work in 2.1.295's shapes, values made up: a finished
// subagent, a workflow stopped with one of two agents done, a running shell
// command and a backgrounded one that failed, a monitor whose event came
// before its end, a claude --bg session, and what must not count: an
// ordinary command, a sidechain's own call, and the end of a task a
// subagent started.
const (
	fixtureAgent    = "a0b1c2d3e4f500001"
	fixtureWorkflow = "wtk000001"
	fixtureRun      = "wf_000000000001"
	fixtureJob      = "7c0ffee1"
)

// workFixture is a TranscriptReader over a temporary config dir, with
// Claude's task output in its own temporary directory.
type workFixture struct {
	t          *testing.T
	reader     *TranscriptReader
	path       string // the conversation's transcript
	sessionDir string
	tasks      string // its tasks' output
}

func newWorkFixture(t *testing.T) *workFixture {
	t.Helper()
	config := t.TempDir()
	r := NewTranscriptReader(config, slog.New(slog.NewTextHandler(io.Discard, nil)))
	r.tasksRoot = t.TempDir()
	enc := encodeProjectDir(testCwd)
	f := &workFixture{t: t, reader: r, path: filepath.Join(config, "projects", enc, testSession+".jsonl")}
	f.sessionDir = strings.TrimSuffix(f.path, ".jsonl")
	f.tasks = filepath.Join(r.tasksRoot, enc, testSession, "tasks")
	return f
}

// install puts the fixtures where Claude keeps them, with the transcript's
// paths filled in, and returns its lines, each with its newline.
func (f *workFixture) install() []string {
	f.t.Helper()
	for _, c := range []struct{ from, to string }{{"subagents", filepath.Join(f.sessionDir, "subagents")}, {"tasks", f.tasks}} {
		if err := os.CopyFS(c.to, os.DirFS(filepath.Join("testdata", "work", c.from))); err != nil {
			f.t.Fatal(err)
		}
	}
	// A subagent's output file links to its transcript, as Claude's does.
	if err := os.Symlink(filepath.Join(f.sessionDir, "subagents", "agent-"+fixtureAgent+".jsonl"), filepath.Join(f.tasks, fixtureAgent+".output")); err != nil {
		f.t.Fatal(err)
	}
	lines := f.lines()
	writeFile(f.t, f.path, lines...)
	return lines
}

// lines returns the fixture transcript's lines, paths filled in.
func (f *workFixture) lines() []string {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "work", "transcript.jsonl"))
	if err != nil {
		f.t.Fatal(err)
	}
	s := strings.NewReplacer("{{SESSIONDIR}}", f.sessionDir, "{{TASKS}}", f.tasks).Replace(string(b))
	lines := strings.SplitAfter(s, "\n")
	return lines[:len(lines)-1]
}

func (f *workFixture) work() model.Work { return f.workSince(time.Time{}) }

// workSince returns the work as run by the process that began at since.
func (f *workFixture) workSince(since time.Time) model.Work {
	f.t.Helper()
	w, err := f.reader.Work(context.Background(), node.WorkQuery{SessionID: testSession, Cwd: testCwd, Since: since})
	if err != nil {
		f.t.Fatal(err)
	}
	return w
}

func (f *workFixture) running(since time.Time) (model.WorkCounts, []string) {
	return f.reader.Running(node.WorkQuery{SessionID: testSession, Cwd: testCwd, Since: since})
}

func (f *workFixture) item(id string, q node.TranscriptQuery) model.Transcript {
	f.t.Helper()
	q.SessionID, q.Cwd, q.Item = testSession, testCwd, id
	tr, err := f.reader.Read(context.Background(), q)
	if err != nil {
		f.t.Fatal(err)
	}
	return tr
}

// workBrief renders an item on one line for comparison.
func workBrief(it model.WorkItem) string {
	s := fmt.Sprintf("%s %s %s %q", it.Kind, it.ID, it.Status, it.Label)
	if it.Type != "" {
		s += " type=" + it.Type
	}
	if it.Parent != "" {
		s += " of " + it.Parent
	}
	if it.Readable {
		s += " readable"
	}
	return s
}

func workBriefs(items []model.WorkItem) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = workBrief(it)
	}
	return out
}

func at(sec int) time.Time {
	return time.Date(2026, 10, 8, 9, sec/60, sec%60, sec%1000*int(time.Millisecond), time.UTC)
}

func TestWorkFromTranscript(t *testing.T) {
	f := newWorkFixture(t)
	f.install()
	w := f.work()
	want := []string{
		`job 7c0ffee1 running "Start a background session"`,
		`monitor bmo000001 finished "Watch the build log"`,
		`shell bsh000002 failed "make build-all" readable`,
		`shell bsh000001 running "Run the tests" readable`,
		`workflow wtk000001 stopped "review-loop"`,
		`workflow_agent a0b1c2d3e4f500102 unknown "review the fix" type=review of wtk000001 readable`,
		`workflow_agent a0b1c2d3e4f500101 finished "implement the fix" type=build of wtk000001 readable`,
		`subagent a0b1c2d3e4f500001 finished "Survey the parser tests" type=Explore readable`,
	}
	if got := workBriefs(w.Items); !reflect.DeepEqual(got, want) {
		t.Errorf("work:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if w.Partial || w.Missing || w.SessionID != testSession {
		t.Errorf("partial %v, missing %v, session %q", w.Partial, w.Missing, w.SessionID)
	}
	// Whether the job runs is for Claude's list to say, not the transcript.
	if want := (model.WorkCounts{Shells: 1, Jobs: 1}); w.Running != want {
		t.Errorf("running %+v, want %+v", w.Running, want)
	}
	sub := w.Items[len(w.Items)-1]
	// The end Claude queued wins over its later delivery.
	if !sub.StartedAt.Equal(at(2)) || !sub.EndedAt.Equal(at(18)) {
		t.Errorf("subagent ran %v to %v, want %v to %v", sub.StartedAt, sub.EndedAt, at(2), at(18))
	}
	if shell := w.Items[3]; !shell.StartedAt.Equal(at(6)) || !shell.EndedAt.IsZero() {
		t.Errorf("shell ran %v to %v", shell.StartedAt, shell.EndedAt)
	}
	if wf := w.Items[4]; !wf.EndedAt.Equal(at(22)) {
		t.Errorf("the workflow stopped at %v, want its TaskStop's %v", wf.EndedAt, at(22))
	}
}

func TestWorkRunning(t *testing.T) {
	f := newWorkFixture(t)
	f.install()
	counts, jobs := f.running(time.Time{})
	if want := (model.WorkCounts{Shells: 1}); counts != want {
		t.Errorf("running %+v, want %+v", counts, want)
	}
	if !reflect.DeepEqual(jobs, []string{fixtureJob}) {
		t.Errorf("jobs %v, want [%s]", jobs, fixtureJob)
	}
	if counts, jobs := f.reader.Running(node.WorkQuery{SessionID: "not-a-session", Cwd: testCwd}); counts.Any() || jobs != nil {
		t.Errorf("a session that isn't one: %+v, %v", counts, jobs)
	}
}

func TestWorkFollowsTheTranscript(t *testing.T) {
	f := newWorkFixture(t)
	lines := f.install()
	// Up to the backgrounded shell, with half the next line written: a line
	// still being written waits for its newline.
	cut := 10
	writeFile(t, f.path, strings.Join(lines[:cut], "")+lines[cut][:20])
	counts, _ := f.running(time.Time{})
	if want := (model.WorkCounts{Subagents: 1, Workflows: 1, Shells: 2}); counts != want {
		t.Fatalf("first read: %+v, want %+v", counts, want)
	}
	appendFile(t, f.path, lines[cut][20:], strings.Join(lines[cut+1:], ""))
	counts, jobs := f.running(time.Time{})
	if want := (model.WorkCounts{Shells: 1}); counts != want || len(jobs) != 1 {
		t.Errorf("after the rest: %+v %v, want %+v", counts, jobs, want)
	}
}

func TestWorkReadsTheTail(t *testing.T) {
	f := newWorkFixture(t)
	lines := f.install()
	// The subagent's launch, then more than a read takes, then the rest.
	writeFile(t, f.path, strings.Join(lines[:4], ""), fillerBytes(workTail+1<<20), strings.Join(lines[4:], ""))
	w := f.work()
	if !w.Partial {
		t.Error("a read that began after the transcript's start isn't partial")
	}
	for _, it := range w.Items {
		if it.ID == fixtureAgent {
			t.Errorf("work launched before the tail was read: %s", workBrief(it))
		}
	}
	if len(w.Items) != 7 {
		t.Errorf("%d items, want the 7 launched in the tail:\n%s", len(w.Items), strings.Join(workBriefs(w.Items), "\n"))
	}
}

func TestWorkJumpsABurst(t *testing.T) {
	f := newWorkFixture(t)
	lines := f.install()
	writeFile(t, f.path, strings.Join(lines[:4], ""))
	if counts, _ := f.running(time.Time{}); counts.Subagents != 1 {
		t.Fatalf("first read: %+v", counts)
	}
	// More than a read takes, written at once: the subagent's end within it is
	// skipped, and reads are partial from then on.
	appendFile(t, f.path, lines[18], fillerBytes(workTail+1<<20), strings.Join(lines[4:8], ""))
	w := f.work()
	if !w.Partial {
		t.Error("a burst passed over doesn't make the work partial")
	}
	if want := (model.WorkCounts{Subagents: 1, Workflows: 1, Shells: 1}); w.Running != want {
		t.Errorf("running %+v, want %+v", w.Running, want)
	}
}

func TestWorkReplacedTranscript(t *testing.T) {
	f := newWorkFixture(t)
	lines := f.install()
	f.work()
	// Another file in its place, holding only the first launch.
	tmp := f.path + ".new"
	writeFile(t, tmp, strings.Join(lines[:4], ""))
	if err := os.Rename(tmp, f.path); err != nil {
		t.Fatal(err)
	}
	w := f.work()
	if got := workBriefs(w.Items); len(got) != 1 || !strings.HasPrefix(got[0], "subagent "+fixtureAgent+" running") {
		t.Errorf("after the transcript was replaced: %v", got)
	}
}

func TestWorkLinesThatAreNotIt(t *testing.T) {
	f := newWorkFixture(t)
	lines := f.install()
	call := func(id, name, input string) string {
		return `{"parentUuid":null,"isSidechain":false,"message":{"role":"assistant","content":[{"type":"tool_use","id":"` + id + `","name":"` + name + `","input":` + input + `}]},"type":"assistant","timestamp":"2026-10-08T10:00:00.000Z"}` + "\n"
	}
	res := func(id, result string) string {
		return `{"parentUuid":null,"isSidechain":false,"type":"user","message":{"role":"user","content":[{"tool_use_id":"` + id + `","type":"tool_result","content":"x"}]},"timestamp":"2026-10-08T10:00:01.000Z","toolUseResult":` + result + "}\n"
	}
	queued := func(task, status string) string {
		return `{"type":"queue-operation","operation":"enqueue","timestamp":"2026-10-08T10:00:02.000Z","content":"<task-notification>\n<task-id>` + task + `</task-id>\n<status>` + status + `</status>\n</task-notification>"}` + "\n"
	}
	writeFile(t, f.path, strings.Join(lines, ""),
		"{not json\n",
		`{"type":"assistant","message":{"content":"tool_use but not blocks"}}`+"\n",
		call("toolu_e1", "Agent", `{"description":"refused"}`), res("toolu_e1", `"Error: the agent couldn't start"`),
		call("toolu_e2", "Bash", `{"command":"sleep 9","run_in_background":true}`), res("toolu_e2", `{"backgroundTaskId":"../../etc/passwd"}`),
		call("toolu_e3", "Bash", `{"command":"sleep 9","run_in_background":true}`), res("toolu_e3", `{"backgroundTaskId":12}`),
		call("toolu_e4", "Agent", `{"description":"odd end","subagent_type":"Plan"}`), res("toolu_e4", `{"agentId":"a9999999999999999","status":"async_launched"}`),
		queued("a9999999999999999", "exploded"),
		queued("bsh000001", "completed"),
		res("toolu_never_called", `{"backgroundTaskId":"bsh000077"}`),
		// A user prompt quoting a notification is not a notification.
		`{"type":"user","message":{"role":"user","content":"<task-notification><task-id>bsh000002</task-id><status>completed</status></task-notification>"},"promptSource":"typed"}`+"\n",
	)
	got := workBriefs(f.work().Items)
	want := `subagent a9999999999999999 unknown "odd end" type=Plan`
	if got[0] != want {
		t.Errorf("newest %q, want %q", got[0], want)
	}
	for _, g := range got {
		if strings.Contains(g, "passwd") || strings.Contains(g, "bsh000077") || strings.Contains(g, "refused") {
			t.Errorf("listed what isn't work: %s", g)
		}
		if strings.HasPrefix(g, "shell bsh000002") && !strings.Contains(g, " failed ") {
			t.Errorf("a prompt of yours ended a task: %s", g)
		}
		if strings.HasPrefix(g, "shell bsh000001") && !strings.Contains(g, " finished ") {
			t.Errorf("a queued end wasn't taken: %s", g)
		}
	}
}

func TestWorkLongLines(t *testing.T) {
	f := newWorkFixture(t)
	lines := f.install()
	big := strings.Repeat("r", workLineBytes)
	writeFile(t, f.path, strings.Join(lines, ""),
		// A queued end too long to decode, with a huge result: its task and status
		// come first.
		`{"type":"queue-operation","operation":"enqueue","timestamp":"2026-10-08T10:00:00.000Z","sessionId":"`+testSession+`","content":"<task-notification>\n<task-id>bsh000001</task-id>\n<status>completed</status>\n<result>`+big+`</result></task-notification>"}`+"\n",
		// A user record as long, its end in the user's words: skipped.
		`{"type":"user","message":{"role":"user","content":"<task-notification><task-id>bsh000002</task-id><status>completed</status>`+big+`"}}`+"\n",
	)
	w := f.work()
	for _, it := range w.Items {
		switch it.ID {
		case "bsh000001":
			if it.Status != model.WorkFinished || !it.EndedAt.Equal(time.Date(2026, 10, 8, 10, 0, 0, 0, time.UTC)) {
				t.Errorf("long queued end: %s, ended %v", workBrief(it), it.EndedAt)
			}
		case "bsh000002":
			if it.Status != model.WorkFailed {
				t.Errorf("a long line not queued ended a task: %s", workBrief(it))
			}
		}
	}
}

func TestWorkSubagentRunsAgain(t *testing.T) {
	f := newWorkFixture(t)
	lines := f.install()
	writeFile(t, f.path, strings.Join(lines, ""),
		`{"parentUuid":null,"isSidechain":false,"message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_msg","name":"SendMessage","input":{"to":"`+fixtureAgent+`","message":"and the lexer"}}]},"type":"assistant","timestamp":"2026-10-08T10:00:00.000Z"}`+"\n",
		`{"parentUuid":null,"isSidechain":false,"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_msg","type":"tool_result","content":"sent"}]},"timestamp":"2026-10-08T10:00:01.000Z","toolUseResult":{"success":true,"message":"sent","resumedAgentId":"`+fixtureAgent+`"}}`+"\n",
	)
	counts, _ := f.running(time.Time{})
	if counts.Subagents != 1 {
		t.Errorf("a subagent resumed doesn't run again: %+v", counts)
	}
}

// Work an earlier process of the session began and never ended went with
// that process (after a resume, or a fork into a background job), so it
// isn't counted as running; a subagent the current process resumed runs
// again.
func TestWorkOfAnEarlierProcess(t *testing.T) {
	f := newWorkFixture(t)
	f.install()
	// The current process began after the shell command and before the claude
	// --bg job.
	since := at(11)
	counts, jobs := f.running(since)
	if counts.Any() || len(jobs) != 1 {
		t.Errorf("running since then: %+v %v, want nothing but the job", counts, jobs)
	}
	for _, it := range f.workSince(since).Items {
		if it.ID == "bsh000001" && (it.Status != model.WorkUnknown || it.Detail == "") {
			t.Errorf("the shell an earlier process began: %s %q", workBrief(it), it.Detail)
		}
	}
	appendFile(t, f.path,
		`{"parentUuid":null,"isSidechain":false,"message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_msg","name":"SendMessage","input":{"to":"`+fixtureAgent+`"}}]},"type":"assistant","timestamp":"2026-10-08T10:00:00.000Z"}`+"\n",
		`{"parentUuid":null,"isSidechain":false,"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_msg","type":"tool_result","content":"sent"}]},"timestamp":"2026-10-08T10:00:01.000Z","toolUseResult":{"success":true,"resumedAgentId":"`+fixtureAgent+`"}}`+"\n",
	)
	if counts, _ := f.running(since); counts.Subagents != 1 {
		t.Errorf("a subagent resumed since: %+v", counts)
	}
}

// A workflow begun by an earlier process and never stopped is unknown, as
// is each of its agents without a result; one that returned its result
// finished.
func TestWorkflowOfAnEarlierProcess(t *testing.T) {
	f := newWorkFixture(t)
	lines := f.install()
	// Up to, not including, the TaskStop that stops the workflow.
	writeFile(t, f.path, strings.Join(lines[:22], ""))
	got := map[string]model.WorkItem{}
	for _, it := range f.workSince(at(11)).Items {
		got[it.ID] = it
	}
	wf, open, done := got[fixtureWorkflow], got["a0b1c2d3e4f500102"], got["a0b1c2d3e4f500101"]
	if wf.Status != model.WorkUnknown || wf.Detail == "" {
		t.Errorf("the workflow: %s %q", workBrief(wf), wf.Detail)
	}
	if open.Status != model.WorkUnknown || open.Detail != wf.Detail {
		t.Errorf("its agent without a result: %s %q, want unknown %q", workBrief(open), open.Detail, wf.Detail)
	}
	if done.Status != model.WorkFinished {
		t.Errorf("its agent with a result: %s", workBrief(done))
	}
	// Run by the current process, the workflow and that agent are running.
	for _, it := range f.workSince(at(4)).Items {
		if (it.ID == fixtureWorkflow || it.ID == "a0b1c2d3e4f500102") && it.Status != model.WorkRunning {
			t.Errorf("begun by this process: %s", workBrief(it))
		}
	}
}

func TestWorkKeepsTheNewest(t *testing.T) {
	f := newWorkFixture(t)
	var b strings.Builder
	for i := range maxWorkItems + 10 {
		id := fmt.Sprintf("bsh%06d", i)
		fmt.Fprintf(&b, `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t%d","name":"Bash","input":{"command":"job %d","run_in_background":true}}]},"timestamp":"2026-10-08T10:00:00.000Z"}`+"\n", i, i)
		fmt.Fprintf(&b, `{"type":"user","message":{"content":[{"tool_use_id":"t%d","type":"tool_result","content":"x"}]},"toolUseResult":{"backgroundTaskId":"%s"}}`+"\n", i, id)
		if i%2 == 1 {
			fmt.Fprintf(&b, `{"type":"queue-operation","operation":"enqueue","content":"<task-notification><task-id>%s</task-id><status>completed</status></task-notification>"}`+"\n", id)
		}
	}
	writeFile(t, f.path, b.String())
	w := f.work()
	if len(w.Items) != maxWorkItems {
		t.Fatalf("%d items kept, want %d", len(w.Items), maxWorkItems)
	}
	// The oldest ended items go first; every running one is kept.
	if w.Running.Shells != (maxWorkItems+10)/2 {
		t.Errorf("%d running kept, want %d", w.Running.Shells, (maxWorkItems+10)/2)
	}
}

// A workflow's journal, however long, keeps its newest agents, the listed
// ones each with its result.
func TestWorkflowKeepsItsNewestAgents(t *testing.T) {
	var j journal
	for i := range maxWorkflowAgents + 30 {
		line := fmt.Sprintf(`{"type":"started","key":"k%d","agentId":"a%016d","label":"agent %d","phase":"build"}`, i, i, i)
		j.take([]byte(line), int64(len(line)))
	}
	done := fmt.Sprintf(`{"type":"result","key":"k","agentId":"a%016d","result":{}}`, maxWorkflowAgents+29)
	j.take([]byte(done), int64(len(done)))
	long := fmt.Sprintf(`{"type":"result","key":"k","agentId":"a%016d","result":{"summary":"`, maxWorkflowAgents+28)
	j.take([]byte(long), int64(len(long))+1<<20) // the first bytes of a line too long to decode
	if len(j.agents) != maxWorkflowAgents || j.agents[0].id != fmt.Sprintf("a%016d", 30) {
		t.Fatalf("%d agents kept, the oldest %s", len(j.agents), j.agents[0].id)
	}
	if last := j.agents[len(j.agents)-1]; !last.done || !j.agents[len(j.agents)-2].done || j.agents[0].done {
		t.Errorf("results: the last two %v %v, the first %v", last.done, j.agents[len(j.agents)-2].done, j.agents[0].done)
	}
}

// A log keeps no more than it shows: a workflow agent's label and phase,
// however long its journal line, and no path longer than any of Claude's.
func TestWorkKeepsWhatItShows(t *testing.T) {
	var j journal
	long := strings.Repeat("ab", 20<<10)
	line := `{"type":"started","agentId":"a0000000000000001","label":"` + long + `","phase":"` + long + `"}`
	j.take([]byte(line), int64(len(line)))
	if a := j.agents[0]; len([]rune(a.label)) > workRunes || len([]rune(a.phase)) > workRunes {
		t.Errorf("kept a label of %d runes and a phase of %d", len([]rune(a.label)), len([]rune(a.phase)))
	}
	w := newWorkLog(testSession, "/x.jsonl")
	far := "/" + strings.Repeat("d/", maxPathBytes)
	w.launched(workCall{name: toolAgent}, workResult{AgentID: "a0000000000000002", OutputFile: far}, at(1))
	w.launched(workCall{name: toolWorkflow}, workResult{TaskID: "wtk000009", TranscriptDir: far}, at(2))
	if w.items[0].agentFile != "" || w.items[1].dir != "" {
		t.Errorf("kept paths of %d and %d bytes", len(w.items[0].agentFile), len(w.items[1].dir))
	}
	w.launched(workCall{name: toolAgent}, workResult{AgentID: "a0000000000000003", OutputFile: "/tmp/tasks/a0000000000000003.output"}, at(3))
	if w.items[2].agentFile == "" {
		t.Error("a path of Claude's length was dropped")
	}
}

func TestWorkKeepsTheLatestLogs(t *testing.T) {
	f := newWorkFixture(t)
	for i := range maxWorkLogs + 5 {
		session := fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
		writeFile(t, filepath.Join(filepath.Dir(f.path), session+".jsonl"), `{"type":"user"}`+"\n")
		f.reader.Running(node.WorkQuery{SessionID: session, Cwd: testCwd})
	}
	if n := len(f.reader.work.logs); n != maxWorkLogs {
		t.Errorf("%d logs kept, want %d", n, maxWorkLogs)
	}
	if _, ok := f.reader.work.logs[fmt.Sprintf("00000000-0000-4000-8000-%012d", 0)]; ok {
		t.Error("the least lately read log was kept")
	}
	// A poll that reads more conversations keeps twice as many logs, so the
	// next poll reads on from where it stopped.
	f.reader.KeepWork(maxWorkLogs)
	for i := range 2*maxWorkLogs + 5 {
		session := fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
		writeFile(t, filepath.Join(filepath.Dir(f.path), session+".jsonl"), `{"type":"user"}`+"\n")
		f.reader.Running(node.WorkQuery{SessionID: session, Cwd: testCwd})
	}
	if n := len(f.reader.work.logs); n != 2*maxWorkLogs {
		t.Errorf("%d logs kept for a poll of %d, want %d", n, maxWorkLogs, 2*maxWorkLogs)
	}
}

// Each log has its own lock, so reading one conversation blocks no other.
func TestWorkLogsLockApart(t *testing.T) {
	f := newWorkFixture(t)
	f.install()
	other := "00000000-0000-4000-8000-0000000000bb"
	writeFile(t, filepath.Join(filepath.Dir(f.path), other+".jsonl"), `{"type":"user"}`+"\n")
	f.running(time.Time{})
	w := f.reader.work.log(testSession, f.path)
	w.mu.Lock()
	defer w.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.reader.Running(node.WorkQuery{SessionID: other, Cwd: testCwd})
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("a read of another conversation waited for this one's")
	}
}

// The poll's, views' and items' reads run concurrently on several
// conversations, as the daemon's do.
func TestWorkReadsAtOnce(t *testing.T) {
	f := newWorkFixture(t)
	f.install()
	other := "00000000-0000-4000-8000-0000000000bb"
	writeFile(t, filepath.Join(filepath.Dir(f.path), other+".jsonl"), `{"type":"user"}`+"\n")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 5 {
				f.reader.Running(node.WorkQuery{SessionID: other, Cwd: testCwd})
				if _, err := f.reader.Work(context.Background(), node.WorkQuery{SessionID: testSession, Cwd: testCwd}); err != nil {
					t.Error(err)
				}
				if _, err := f.reader.Read(context.Background(), node.TranscriptQuery{SessionID: testSession, Cwd: testCwd, Item: fixtureAgent}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if w := f.work(); len(w.Items) != 8 {
		t.Errorf("after the reads at once, %d items", len(w.Items))
	}
}

func TestWorkMissing(t *testing.T) {
	f := newWorkFixture(t)
	if w := f.work(); !w.Missing || w.Items == nil || len(w.Items) != 0 {
		t.Errorf("no transcript: %+v", w)
	}
}

func TestWorkItemTranscripts(t *testing.T) {
	f := newWorkFixture(t)
	f.install()
	tr := f.item(fixtureAgent, node.TranscriptQuery{})
	want := []string{
		"prompt: Find every test of the parser.",
		"text: I'll list the parser's tests.",
		"tool: Grep(func TestParse) → 2 lines [parser_test.go:12|parser_test.go:40]",
		"text: Twelve tests cover the parser.",
	}
	if got := briefs(tr.Records); !reflect.DeepEqual(got, want) || tr.Item != fixtureAgent || tr.Missing {
		t.Errorf("subagent's transcript %v (missing %v), want %v", got, tr.Missing, want)
	}
	if tr := f.item("a0b1c2d3e4f500102", node.TranscriptQuery{}); !reflect.DeepEqual(briefs(tr.Records), []string{"prompt: Do: review the fix", "text: Working on: review the fix"}) {
		t.Errorf("workflow agent's transcript %v", briefs(tr.Records))
	}
	out := f.item("bsh000001", node.TranscriptQuery{})
	if got := briefs(out.Records); !reflect.DeepEqual(got, []string{"output: === RUN   TestParse", "output: --- PASS: TestParse (0.01s)", "output: ok      example/parser    0.2s"}) {
		t.Errorf("shell's output %q", got)
	}
	// One the conversation ran before the work attn lists of it.
	writeFile(t, filepath.Join(f.sessionDir, "subagents", "agent-a0b1c2d3e4f5009ff.jsonl"),
		`{"type":"assistant","isSidechain":true,"message":{"role":"assistant","content":[{"type":"text","text":"Long since done."}]}}`+"\n")
	if tr := f.item("a0b1c2d3e4f5009ff", node.TranscriptQuery{At: "0.0"}); !reflect.DeepEqual(briefs(tr.Records), []string{"text: Long since done."}) {
		t.Errorf("an earlier subagent's transcript %v (missing %v)", briefs(tr.Records), tr.Missing)
	}
	// Following the output: what it prints next.
	appendFile(t, filepath.Join(f.tasks, "bsh000001.output"), "PASS\n")
	next := f.item("bsh000001", node.TranscriptQuery{After: out.End})
	if got := briefs(next.Records); !reflect.DeepEqual(got, []string{"output: PASS"}) {
		t.Errorf("followed output %q", got)
	}
	for _, id := range []string{fixtureWorkflow, fixtureJob, "bmo000001", "nobody", "../../../etc/passwd", ""} {
		if tr := f.item(id, node.TranscriptQuery{}); id != "" && (!tr.Missing || len(tr.Records) != 0) {
			t.Errorf("item %q: %d records, missing %v", id, len(tr.Records), tr.Missing)
		}
	}
}

func TestWorkSubagentOfAForkedConversation(t *testing.T) {
	f := newWorkFixture(t)
	f.install()
	// The conversation was forked from another session, whose directory has
	// the subagent's transcript.
	other := filepath.Join(filepath.Dir(f.path), "00000000-0000-4000-8000-0000000000bb")
	if err := os.Rename(f.sessionDir, other); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(f.tasks, fixtureAgent+".output")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	// Listed without its output file's link, it isn't known to be readable;
	// opened, it is searched for in the project's sessions.
	if it := last(f.work().Items); it.ID != fixtureAgent || it.Readable {
		t.Errorf("listed: %s", workBrief(it))
	}
	if tr := f.item(fixtureAgent, node.TranscriptQuery{}); tr.Missing || len(tr.Records) != 4 {
		t.Errorf("opened: %d records, missing %v", len(tr.Records), tr.Missing)
	}
	if err := os.Symlink(filepath.Join(other, "subagents", "agent-"+fixtureAgent+".jsonl"), link); err != nil {
		t.Fatal(err)
	}
	if it := last(f.work().Items); !it.Readable {
		t.Errorf("listed with its output file's link: %s", workBrief(it))
	}
}

// last returns the oldest of items, which come newest first.
func last(items []model.WorkItem) model.WorkItem { return items[len(items)-1] }

func TestWorkOutputFileMustBeTheTasks(t *testing.T) {
	dir := t.TempDir()
	tasks := filepath.Join(dir, "tasks")
	writeFile(t, filepath.Join(tasks, "bsh000001.output"), "ok\n")
	writeFile(t, filepath.Join(dir, "bsh000001.output"), "ok\n")
	if err := os.Symlink(filepath.Join(tasks, "bsh000001.output"), filepath.Join(tasks, "bsh000003.output")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path, id string
		ok       bool
	}{
		{filepath.Join(tasks, "bsh000001.output"), "bsh000001", true},
		{filepath.Join(tasks, "bsh000001.output"), "bsh000002", false},
		{filepath.Join(dir, "bsh000001.output"), "bsh000001", false},
		{tasks + "/../tasks/bsh000001.output", "bsh000001", false},
		{"tasks/bsh000001.output", "bsh000001", false},
		{filepath.Join(tasks, "bsh000003.output"), "bsh000003", false},
		{"", "bsh000001", false},
	} {
		if got := validOutput(c.path, c.id); got != c.ok {
			t.Errorf("validOutput(%q, %q) = %v", c.path, c.id, got)
		}
	}
}

func TestWorkOutputPagesWithinBounds(t *testing.T) {
	f := newWorkFixture(t)
	f.install()
	path := filepath.Join(f.tasks, "bsh000001.output")
	// 50 MB of output, including a 3 MB line.
	var b strings.Builder
	line := strings.Repeat("o", 500) + "\n"
	for b.Len() < 50<<20 {
		b.WriteString(line)
		if b.Len()%(10<<20) < len(line) {
			b.WriteString(strings.Repeat("x", 3<<20) + "\n")
		}
	}
	writeFile(t, path, b.String())
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	tr := f.item("bsh000001", node.TranscriptQuery{})
	for range 5 {
		tr = f.item("bsh000001", node.TranscriptQuery{Before: tr.Start})
	}
	runtime.ReadMemStats(&after)
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 16<<20 {
		t.Errorf("six pages of 50 MB of output allocated %d MB", alloc>>20)
	}
	if len(tr.Records) == 0 || tr.Start == "" {
		t.Errorf("a page back: %d records, start %q", len(tr.Records), tr.Start)
	}
}

func TestWorkReadsWithinBounds(t *testing.T) {
	f := newWorkFixture(t)
	lines := f.install()
	// 40 MB of transcript before the work: the first read takes its tail.
	writeFile(t, f.path, fillerBytes(40<<20), strings.Join(lines, ""))
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for range 3 {
		f.running(time.Time{})
	}
	runtime.ReadMemStats(&after)
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 8<<20 {
		t.Errorf("reading the work of a 40 MB transcript allocated %d MB", alloc>>20)
	}
}

func TestPrintedJobs(t *testing.T) {
	for _, c := range []struct {
		stdout string
		want   []string
	}{
		{"backgrounded · 7c0ffee1 · triage\n  claude attach 7c0ffee1", []string{"7c0ffee1"}},
		{"\x1b[2mbackgrounded · \x1b[36m0a1b2c3d\x1b[0m", []string{"0a1b2c3d"}},
		{"started 1234abcd, then deadbeef and 1234abcd", []string{"1234abcd", "deadbeef"}},
		{"nothing here", nil},
	} {
		if got := printedJobs(c.stdout); !reflect.DeepEqual(got, c.want) {
			t.Errorf("printedJobs(%q) = %v, want %v", c.stdout, got, c.want)
		}
	}
}

func TestClaudeBGCommand(t *testing.T) {
	for cmd, want := range map[string]bool{
		`claude --bg "fix it"`:                      true,
		`cd x && claude --model opus --bg "fix it"`: true,
		`claude --background`:                       true,
		`claude --resume abc --bg`:                  true,
		`~/.local/bin/claude --bg "fix it"`:         true,
		`"$HOME"/.local/bin/claude --bg x`:          true,
		`/usr/local/bin/claude --background`:        true,
		`claude -p "--bg is a flag"`:                false,
		`echo claude; ls --bg`:                      false,
		`myclaude --bg`:                             false,
		`/opt/bin/myclaude --bg`:                    false,
	} {
		if got := claudeBG.MatchString(cmd); got != want {
			t.Errorf("claudeBG(%q) = %v", cmd, got)
		}
	}
}
