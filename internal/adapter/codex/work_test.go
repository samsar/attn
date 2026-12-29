package codex

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

func (h *testHome) work(q node.WorkQuery) model.Work {
	h.t.Helper()
	w, err := h.read.Work(h.t.Context(), q)
	if err != nil {
		h.t.Fatal(err)
	}
	return w
}

// showWork is each item on a line, the last begun first.
func showWork(w model.Work) []string {
	out := make([]string, 0, len(w.Items))
	for _, it := range w.Items {
		s := fmt.Sprintf("%s %s %q %s", it.Kind, it.Status, it.Label, it.Type)
		if it.Readable {
			s += " readable"
		}
		if it.Detail != "" {
			s += " (" + it.Detail + ")"
		}
		out = append(out, strings.Join(strings.Fields(s), " "))
	}
	return out
}

func TestWorkOfRecordedThreads(t *testing.T) {
	for _, tt := range []struct {
		name    string
		rollout string
		upTo    int
		want    []string
	}{
		{"its command's call running", "turns", 28, nil},
		{"its call returned, the command running on", "turns", 29, []string{`shell running "echo fake; sleep 45"`}},
		{"the turn done, the command running on", "turns", 42, []string{`shell running "echo fake; sleep 45"`}},
		{"the command ended", "turns", 43, []string{`shell finished "echo fake; sleep 45" readable`}},
		{"a turn interrupted, its command running on", "turns", 114, []string{`shell running "sleep 60"`, `shell finished "echo fake; sleep 45" readable`}},
		{"both ended", "turns", 0, []string{`shell finished "sleep 60" readable`, `shell finished "echo fake; sleep 45" readable`}},
		{"a subagent, and a command that ended in its turn", "root", 0, []string{`subagent finished "fake prompt 89" Fakename readable`}},
		{"a command cut off with its process", "killed", 0, nil},
	} {
		h := newHome(t)
		content := fixture(t, "rollouts-0.180.0/"+tt.rollout+".jsonl")
		if tt.upTo > 0 {
			content = lines(t, tt.rollout, tt.upTo)
		}
		h.rollout(threadN(1), content)
		h.rollout(childThread, fixture(t, "rollouts-0.180.0/child.jsonl"))
		w := h.work(node.WorkQuery{SessionID: threadN(1)})
		if got := showWork(w); !slices.Equal(got, tt.want) && len(got)+len(tt.want) > 0 {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
		if w.Missing || w.Partial {
			t.Errorf("%s: %+v", tt.name, w)
		}
	}
}

func (s *script) spawn(thread, prompt string) *script {
	return s.item(itemAgents, fmt.Sprintf(`,"status":"completed","tool":"spawn_agent","prompt":%q,"receiver_agents":[{"thread_id":%q,"agent_nickname":"Fake"}]`, prompt, thread))
}

// A subagent is doing what its own thread says.
func TestWorkFollowsSubagents(t *testing.T) {
	for want, line := range map[string]func(*script){
		`subagent running "look" Fake readable`:  func(s *script) { s.turn().prompt("look") },
		`subagent finished "look" Fake readable`: func(s *script) { s.turn().prompt("look").done() },
		`subagent failed "look" Fake readable`: func(s *script) {
			s.turn().event(typeTurnComplete, `,"error":{"message":"x","codex_error_info":"other"}`)
		},
		`subagent stopped "look" Fake readable`: func(s *script) { s.turn().event(typeTurnAborted, `,"reason":"interrupted"`) },
		`subagent unknown "look" Fake`:          nil, // its rollout is gone
	} {
		h := newHome(t)
		h.rollout(threadN(1), begin(threadN(1), "").turn().spawn(threadN(2), "look\nhere").String())
		if line != nil {
			s := begin(threadN(2), "")
			line(s)
			h.rollout(threadN(2), s.String())
		}
		got := showWork(h.work(node.WorkQuery{SessionID: threadN(1)}))
		if want = strings.Replace(want, `"look"`, `"look …"`, 1); !slices.Equal(got, []string{want}) {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

// A process ends its subagents and commands with it, and nothing says so:
// what a session's present process didn't begin isn't running.
func TestWorkOfAnEarlierProcess(t *testing.T) {
	h := newHome(t)
	exec := `{"type":"function_call","call_id":"c","name":"exec_command","arguments":"{\"cmd\":\"sleep 60\"}"}`
	s := begin(threadN(1), "").turn().spawn(threadN(2), "look").line("response_item", exec).done()
	h.rollout(threadN(1), s.String())
	h.rollout(threadN(2), begin(threadN(2), "").turn().String())
	w := h.work(node.WorkQuery{SessionID: threadN(1), Since: at(0)})
	equalLines(t, showWork(w), []string{`shell running "sleep 60"`, `subagent running "look" Fake readable`})
	if w.Running.Shells != 1 || w.Running.Subagents != 1 {
		t.Errorf("running = %+v", w.Running)
	}
	w = h.work(node.WorkQuery{SessionID: threadN(1), Since: at(60)})
	equalLines(t, showWork(w), []string{`shell unknown "sleep 60" (` + earlierProcess + `)`, `subagent unknown "look" Fake readable (` + earlierProcess + `)`})
	if w.Running != (model.WorkCounts{}) {
		t.Errorf("running = %+v", w.Running)
	}
}

func (s *script) command(text, status string) *script {
	return s.item(itemCommand, fmt.Sprintf(`,"status":%q,"command":["/bin/zsh","-lc",%q],"exit_code":0,"aggregated_output":""`, status, text))
}

func TestWorkOfCommands(t *testing.T) {
	run := func(s *script, call string, commands ...string) *script {
		var b strings.Builder
		for _, c := range commands {
			fmt.Fprintf(&b, "await tools.exec_command({cmd:%q});", c)
		}
		return s.line("response_item", fmt.Sprintf(`{"type":"custom_tool_call","call_id":%q,"name":"exec","input":%q}`, call, b.String()))
	}
	script1 := func(s *script, input string) *script {
		return s.line("response_item", fmt.Sprintf(`{"type":"custom_tool_call","call_id":"a","name":"exec","input":%q}`, input))
	}
	returned := func(s *script, call string) *script {
		return s.line("response_item", fmt.Sprintf(`{"type":"custom_tool_call_output","call_id":%q,"output":"x"}`, call))
	}
	for _, tt := range []struct {
		name string
		line func(*script)
		want []string
	}{
		{"declined", func(s *script) { returned(run(s, "a", "rm x").command("rm x", "declined"), "a").done() }, nil},
		{"two of a script, one ended", func(s *script) { returned(run(s, "a", "one", "two").command("two", "completed"), "a").done() }, []string{`shell running "one"`}},
		{"two of a script, both running", func(s *script) { returned(run(s, "a", "one", "two"), "a").done() }, []string{`shell running "two"`, `shell running "one"`}},
		{"one run twice, once ended", func(s *script) {
			returned(run(returned(run(s, "a", "one"), "a"), "b", "one"), "b").command("one", "completed").done()
		}, []string{`shell running "one"`}},
		{"failed once its turn was done", func(s *script) { returned(run(s, "a", "one"), "a").done().command("one", "failed") }, []string{`shell failed "one" readable`}},
		{"declined once its turn was done", func(s *script) { returned(run(s, "a", "one"), "a").done().command("one", "declined") }, nil},
		{"one a script puts together", func(s *script) {
			returned(s.line("response_item", `{"type":"custom_tool_call","call_id":"a","name":"exec","input":"tools.exec_command({cmd: c})"}`), "a").done()
		}, nil},
		{"one a script adds to", func(s *script) {
			returned(script1(s, `tools.exec_command({cmd:"rg -n " + f})`).command("rg -n x", "completed"), "a").done()
		}, nil},
		{"one a script changes", func(s *script) {
			returned(script1(s, `tools.exec_command({cmd:"cat X".replace("X", f)})`).command("cat x", "completed"), "a").done()
		}, nil},
		{"a patch, which Codex applies itself", func(s *script) {
			returned(script1(s, "tools.exec_command({cmd:`apply_patch <<'EOF'\n*** Begin Patch\n*** End Patch\nEOF`})"), "a").done()
		}, nil},
		{"a patch in another folder", func(s *script) {
			returned(run(s, "a", "cd 'a b' && applypatch <<EOF\n*** Begin Patch\nEOF"), "a").done()
		}, nil},
		{"one that only names it", func(s *script) { returned(run(s, "a", "rg apply_patch <<x"), "a").done() }, []string{`shell running "rg apply_patch <<x"`}},
	} {
		h := newHome(t)
		s := begin(threadN(1), "").turn()
		tt.line(s)
		h.rollout(threadN(1), s.String())
		w := h.work(node.WorkQuery{SessionID: threadN(1)})
		if got := showWork(w); !slices.Equal(got, tt.want) && len(got)+len(tt.want) > 0 {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
		ids := map[string]bool{}
		for _, it := range w.Items {
			if ids[it.ID] || it.ID == "" {
				t.Errorf("%s: two items called %q", tt.name, it.ID)
			}
			ids[it.ID] = true
		}
	}
}

// A thread reverted goes on in another rollout, and what it began before
// that is still its own.
func TestWorkAndStatusAfterARevert(t *testing.T) {
	h := newHome(t)
	first := begin(threadN(1), "").turn().spawn(threadN(2), "look").done()
	h.rollout(threadN(1), first.String())
	h.rollout(threadN(2), begin(threadN(2), "").turn().String())
	base := fmt.Sprintf(`,"history_base":{"thread_id":%q,"end_ordinal_exclusive":%d,"end_byte_offset":%d}`, threadN(1), first.ordinal, first.Len())
	reverted := strings.Replace(h.path(threadN(1)), ".jsonl", "_"+threadN(3)+".jsonl", 1)
	h.write(reverted, begin(threadN(1), base).String())
	w := h.work(node.WorkQuery{SessionID: threadN(1)})
	equalLines(t, showWork(w), []string{`subagent running "look" Fake readable`})
	if w.Partial {
		t.Error("all of it was read")
	}
	if s, err := h.read.Status(t.Context(), threadN(1)); err != nil || s.Turn.Outcome != OutcomeDone || !s.Turn.Ended.Equal(at(first.ordinal-1)) {
		t.Errorf("status = %+v, %v; want its turn from before", s, err)
	}
	h.remove(h.path(threadN(1)))
	if w = h.work(node.WorkQuery{SessionID: threadN(1)}); len(w.Items) != 0 || !w.Partial {
		t.Errorf("its first rollout gone: %+v, want it said to be partial", w)
	}

	// A fork's parent's work is the parent's.
	h.rollout(threadN(1), first.String())
	h.rollout(threadN(4), begin(threadN(4), base).String())
	if w = h.work(node.WorkQuery{SessionID: threadN(4)}); len(w.Items) != 0 || w.Partial {
		t.Errorf("a fork's: %+v", w)
	}
	long := begin(threadN(5), "")
	for long.Len() < scanBytes+maxLine {
		long.line("compacted", fmt.Sprintf(`{"message":%q}`, strings.Repeat("x", maxLine/2)))
	}
	h.rollout(threadN(5), long.String())
	h.rollout(threadN(6), begin(threadN(6), fmt.Sprintf(`,"history_base":{"thread_id":%q,"end_ordinal_exclusive":%d,"end_byte_offset":%d}`, threadN(5), long.ordinal, long.Len())).String())
	if w = h.work(node.WorkQuery{SessionID: threadN(6)}); w.Partial {
		t.Error("a fork's own was all read, whatever is left of its parent's")
	}
}

// A subagent whose rollout is damaged leaves the rest of the work readable.
func TestWorkWithADamagedSubagent(t *testing.T) {
	h := newHome(t)
	h.rollout(threadN(1), begin(threadN(1), "").turn().spawn(threadN(2), "one").spawn(threadN(3), "two").String())
	h.write(h.path(threadN(2))+packedExt, "not zstd")
	h.rollout(threadN(3), begin(threadN(3), "").turn().String())
	equalLines(t, showWork(h.work(node.WorkQuery{SessionID: threadN(1)})), []string{`subagent running "two" Fake readable`, `subagent unknown "one" Fake`})
}

// A subagent told of twice is one.
func TestWorkCountsASubagentOnce(t *testing.T) {
	h := newHome(t)
	started := fmt.Sprintf(`,"kind":"started","agent_thread_id":%q,"agent_path":"/root/look"`, threadN(2))
	h.rollout(threadN(1), begin(threadN(1), "").turn().item(itemAgent, started).spawn(threadN(2), "look").String())
	equalLines(t, showWork(h.work(node.WorkQuery{SessionID: threadN(1)})), []string{`subagent unknown "/root/look"`})
}

// The list drops the oldest that ended, never what runs.
func TestWorkIsCapped(t *testing.T) {
	h := newHome(t)
	s := begin(threadN(1), "").turn().spawn(threadN(2), "look").done()
	for i := range maxWork + 5 {
		s.command(fmt.Sprintf("n%d", i), "completed")
	}
	h.rollout(threadN(1), s.String())
	h.rollout(threadN(2), begin(threadN(2), "").turn().String())
	w := h.work(node.WorkQuery{SessionID: threadN(1)})
	got := showWork(w)
	if len(got) != maxWork+1 || got[0] != `shell finished "n54" readable` || got[maxWork-1] != `shell finished "n5" readable` || w.Running.Subagents != 1 {
		t.Errorf("%d items: %q", len(got), got)
	}
}

func TestWorkMissing(t *testing.T) {
	if w := newHome(t).work(node.WorkQuery{SessionID: threadN(1)}); !w.Missing || w.Items == nil {
		t.Errorf("work = %+v", w)
	}
}

func TestFacts(t *testing.T) {
	h := newHome(t)
	s := begin(threadN(1), "").prompt("first").words("old words").command("git commit -m old", "completed")
	since := at(s.ordinal)
	s.prompt("second\nprompt").
		command("git commit -m 'fix: it'", "completed").
		command("git commit -m lost", "failed").
		item(itemEdit, `,"status":"completed","changes":{"/Users/test/projects/proj-1/a.go":{"type":"add"},"/Users/test/projects/proj-1/b.go":{"type":"add"}}`).
		item(itemEdit, `,"status":"completed","changes":{"/Users/test/projects/proj-1/a.go":{"type":"update"}}`).
		item(itemEdit, `,"status":"failed","changes":{"/Users/test/projects/proj-1/c.go":{"type":"add"}}`).
		words("done")
	h.rollout(threadN(1), s.String())
	f, err := h.read.Facts(t.Context(), node.FactsQuery{SessionID: threadN(1), Since: since})
	if err != nil {
		t.Fatal(err)
	}
	if f.Prompt.Text != "second\nprompt" || f.Words.Text != "done" || !f.Words.At.Equal(at(s.ordinal-1)) {
		t.Errorf("prompt %+v, words %+v", f.Prompt, f.Words)
	}
	if f.First == nil || f.First.Text != "first" || f.First.At.IsZero() || !f.First.At.Before(since) {
		t.Errorf("the first prompt: %+v", f.First)
	}
	if f.ToolCalls.Count != 5 || f.Files.Count != 2 || !slices.Equal(f.Files.Items, []string{"a.go", "b.go"}) || f.Commits.Count != 1 || !slices.Equal(f.Commits.Items, []string{"fix: it"}) {
		t.Errorf("calls %+v, files %+v, commits %+v", f.ToolCalls, f.Files, f.Commits)
	}
	if f.Partial || f.Missing || f.PRs != nil || f.Files.From != model.FromTranscript {
		t.Errorf("facts = %+v", f)
	}
	if f, err = h.read.Facts(t.Context(), node.FactsQuery{SessionID: threadN(1), Since: at(1000)}); err != nil || f.ToolCalls.Count != 0 || f.Words == nil || f.Prompt == nil {
		t.Errorf("since later: %+v, %v", f, err)
	}
	if f, err = h.read.Facts(t.Context(), node.FactsQuery{SessionID: threadN(2)}); err != nil || !f.Missing {
		t.Errorf("no rollout: %+v, %v", f, err)
	}
}

// An answer longer than a fact holds is cut, and keeps its last paragraph
// beside.
func TestFactsOfALongAnswer(t *testing.T) {
	h := newHome(t)
	h.rollout(threadN(1), begin(threadN(1), "").prompt("first").words(strings.Repeat("what I did ", 800)+"\n\nShall I push it?").String())
	f, err := h.read.Facts(t.Context(), node.FactsQuery{SessionID: threadN(1)})
	if err != nil || f.Words == nil || !f.Words.Cut || f.Words.End != "Shall I push it?" || strings.Contains(f.Words.Text, "push") {
		t.Errorf("words %+v, %v", f.Words, err)
	}
}

// Facts are bounded as every read is, and say so.
func TestFactsPartial(t *testing.T) {
	h := newHome(t)
	s := begin(threadN(1), "").prompt("first")
	for s.Len() < scanBytes+maxLine {
		s.line("compacted", fmt.Sprintf(`{"message":%q}`, strings.Repeat("x", maxLine/2)))
	}
	h.rollout(threadN(1), s.words("last").String())
	f, err := h.read.Facts(t.Context(), node.FactsQuery{SessionID: threadN(1), Since: time.Time{}})
	if err != nil || !f.Partial || f.Words == nil || f.Prompt != nil || f.First == nil || f.First.Text != "first" {
		t.Errorf("facts = %+v, %v", f, err)
	}
	if w := h.work(node.WorkQuery{SessionID: threadN(1)}); !w.Partial {
		t.Error("work read in part doesn't say so")
	}
}
