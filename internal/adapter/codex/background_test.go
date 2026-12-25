package codex

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/looks"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// runs writes a call whose script runs commands, and returned its end.
func (r *rollout) runs(call string, commands ...string) *rollout {
	var b strings.Builder
	for _, c := range commands {
		fmt.Fprintf(&b, "await tools.exec_command({cmd:%q});", c)
	}
	return r.line("response_item", fmt.Sprintf(`{"type":"custom_tool_call","call_id":%q,"name":"exec","input":%q}`, call, b.String()))
}

func (r *rollout) returned(call string) *rollout {
	return r.line("response_item", fmt.Sprintf(`{"type":"custom_tool_call_output","call_id":%q,"output":"x"}`, call))
}

func (r *rollout) ended(text string) *rollout {
	return r.line("event_msg", fmt.Sprintf(`{"type":"item_completed","turn_id":"t","item":{"type":%q,"id":"exec-%d","status":"completed","command":["/bin/zsh","-lc",%q],"exit_code":0,"aggregated_output":"x"}}`, itemCommand, r.n, text))
}

// subagent begins the rollout of a subagent of root, which parent started.
func (w *world) subagent(id, root, parent string) *rollout {
	r := &rollout{w: w, id: id}
	w.rollout(id, "")
	return r.line("session_meta", fmt.Sprintf(`{"id":%q,"session_id":%q,"parent_thread_id":%q,"timestamp":%q,"cwd":"/p","cli_version":"0.180.0","agent_nickname":"Fake","source":{"subagent":{"thread_spawn":{"parent_thread_id":%q,"depth":1}}},"history_mode":"paginated"}`,
		id, root, parent, w.now.Format(time.RFC3339Nano), parent))
}

// begins has p begin a process now, run with argv, whose environment can't be
// read, as an Apple program's.
func (w *world) begins(pid int, p *fakeProc, argv ...string) *fakeProc {
	c := w.run(pid, argv...)
	c.parent, c.start = p.pid, w.now
	return c
}

// helper has p begin one of its own, or an MCP server, whose environment names
// no thread.
func (w *world) helper(pid int, p *fakeProc, argv ...string) {
	w.begins(pid, p, argv...).env = []string{"PATH=/usr/bin"}
}

// of has c's environment name the thread it is a command of.
func (c *fakeProc) of(thread string) { c.env = []string{"PATH=/usr/bin", threadVar + "=" + thread} }

// background checks what t1's run has behind its turn, and that the list of
// its work agrees.
func (w *world) background(when string, want model.WorkCounts, left bool) {
	w.t.Helper()
	for _, r := range w.observe().Runs {
		if r.Conversation.SessionID != threadN(1) {
			continue
		}
		if r.Work != want || r.ShellLeft != left {
			w.t.Errorf("%s: %+v, shell left %v; want %+v, %v", when, r.Work, r.ShellLeft, want, left)
		}
		list, err := w.a.Work(w.t.Context(), node.WorkQuery{SessionID: threadN(1), Since: r.StartedAt})
		if err != nil || list.Running != want {
			w.t.Errorf("%s: listed %+v, %v; want %+v", when, showWork(list), err, want)
		}
		return
	}
	w.t.Errorf("%s: no run", when)
}

// The commands a thread left running are those its script wrote out that
// Codex has a process for.
func TestBackgroundCommands(t *testing.T) {
	w := newWorld(t)
	d := w.daemon(10)
	w.opens(d, threadN(1))
	w.helper(20, d, "node", "/opt/server.js")
	w.pass(time.Second)
	th := w.thread(threadN(1), "/p").turn("one")
	w.background("none yet", model.WorkCounts{}, false)

	w.pass(time.Second)
	th.runs("a", "make", "never reached")
	w.begins(21, d, "/bin/zsh", "-lc", "make")
	w.background("what the turn does is not behind it", model.WorkCounts{}, false)
	w.pass(time.Second)
	th.returned("a")
	w.background("its call returned", model.WorkCounts{Shells: 1}, false)
	w.pass(time.Second)
	th.runs("b", "make test")
	w.begins(22, d, "make", "test")
	w.background("another, which the turn waits for", model.WorkCounts{Shells: 1}, false)
	w.pass(time.Second)
	th.returned("b").done()
	w.background("the turn done", model.WorkCounts{Shells: 2}, true)
	delete(w.procs, 21)
	w.pass(time.Second)
	th.ended("make")
	w.background("one ended", model.WorkCounts{Shells: 1}, true)
	delete(w.procs, 22)
	w.pass(time.Second)
	th.ended("make test")
	w.background("both ended, the script never came to its last", model.WorkCounts{}, false)

	// Another thread's process is that one's command, not this one's.
	w.opens(d, threadN(2))
	w.pass(time.Second)
	w.thread(threadN(2), "/p").turn("two").runs("c", "sleep 1").returned("c")
	w.begins(23, d, "sleep", "1")
	w.background("another thread's", model.WorkCounts{}, false)
}

// A command whose process doesn't answer is as it was last known, and holds up
// another no longer than one look for each like it.
func TestBackgroundBesideACommandThatHangs(t *testing.T) {
	w := newWorld(t)
	w.a.begun = looks.New(nil, hangLimit, maxStuck)
	d := w.daemon(10)
	w.opens(d, threadN(1))
	w.pass(time.Second)
	th := w.thread(threadN(1), "/p").turn("one").runs("a", "make", "make install")
	known := w.begins(20, d, "make")
	w.pass(time.Second)
	th.returned("a")
	w.background("one runs", model.WorkCounts{Shells: 1}, false)
	hangs := make(chan struct{})
	defer close(hangs)
	known.hangs = hangs
	w.begins(21, d, "sh").hangs = hangs
	w.begins(22, d, "make", "install")
	for range 2 {
		w.observe()
		w.pass(time.Second)
	}
	for range 2 {
		w.background("two that hang", model.WorkCounts{Shells: 2}, false)
		w.pass(time.Second)
	}
}

// A command that has ended runs no longer, though Codex hasn't collected it.
func TestBackgroundOfACommandThatDied(t *testing.T) {
	w := newWorld(t)
	d := w.daemon(10)
	w.opens(d, threadN(1))
	w.pass(time.Second)
	th := w.thread(threadN(1), "/p").turn("one").runs("a", "make")
	c := w.begins(20, d, "make")
	w.pass(time.Second)
	th.returned("a").done()
	w.background("it runs", model.WorkCounts{Shells: 1}, true)
	c.dead = true
	w.pass(time.Second)
	w.background("it died", model.WorkCounts{}, false)
}

// What else Codex begins, during a turn or long after it, is no command: not one
// that a script held and never came to.
func TestBackgroundLeavesOutCodexsOwn(t *testing.T) {
	w := newWorld(t)
	d := w.daemon(10)
	w.opens(d, threadN(1))
	w.pass(time.Second)
	th := w.thread(threadN(1), "/p").turn("one").runs("a", "make", "make install")
	w.begins(20, d, "make")
	w.pass(20 * time.Millisecond)
	w.helper(21, d, "/opt/codex/codex-code-mode-host", "--listen", "grpc+stdio://")
	w.pass(time.Second)
	w.helper(22, d, "/opt/codex/codex", "--codex-run-as-fs-helper")
	w.helper(23, d, "node", "/opt/subagents-server.js")
	w.begins(24, d, "/usr/bin/python3", "/opt/apples-server.py")
	w.begins(25, d, "/bin/zsh", "-lc", "attn hook codex")
	th.returned("a")
	w.background("one runs", model.WorkCounts{Shells: 1}, false)
	delete(w.procs, 20)
	w.pass(time.Second)
	th.ended("make").done()
	w.background("the turn done", model.WorkCounts{}, false)
	w.pass(10 * time.Minute)
	w.opens(d, threadN(2))
	w.thread(threadN(2), "/p").turn("two")
	w.helper(26, d, "node", "/opt/server.js")
	w.begins(27, d, "/bin/sh", "/opt/serve.sh").env = []string{threadVar + "=" + threadN(9)} // a Codex begun in another's command
	w.pass(5 * time.Hour)
	w.background("hours after another thread's servers began", model.WorkCounts{}, false)
}

// On Linux a command's process is Codex's own sandbox, whose argv ends in a
// script that runs it: its thread's name tells whose it is.
func TestBackgroundInCodexsSandboxOnLinux(t *testing.T) {
	w := newWorld(t)
	d := w.run(10, "/opt/codex/codex", "--no-daemon")
	w.opens(d, threadN(1))
	w.pass(time.Second)
	th := w.thread(threadN(1), "/p").turn("one").runs("a", "sleep 600")
	const sandbox = "/opt/codex/codex-linux-sandbox"
	w.begins(20, d, sandbox, "--sandbox-policy-cwd", "/p", "--", "/bin/bash", "-c", `unset CODEX_LINUX_SANDBOX_ARGS; exec '/bin/bash' -c 'sleep 600'`).of(threadN(1))
	w.helper(21, d, "/opt/codex/codex-code-mode-host", "--listen", "grpc+stdio://")
	th.returned("a").done()
	w.background("it runs", model.WorkCounts{Shells: 1}, true)
	delete(w.procs, 20)
	w.pass(time.Second)
	th.ended("sleep 600")
	w.background("ended", model.WorkCounts{}, false)
}

// A process whose environment names its thread is a command of that one,
// whatever its argv has become.
func TestBackgroundByThread(t *testing.T) {
	w := newWorld(t)
	d := w.daemon(10)
	w.opens(d, threadN(1))
	w.opens(d, threadN(2))
	w.pass(time.Second)
	th := w.thread(threadN(1), "/p").turn("one").runs("a", "vite --port $PORT", "make")
	w.thread(threadN(2), "/p").turn("two").runs("b", "make").returned("b")
	w.begins(20, d, "node", "/opt/bin/vite", "--port", "5173").of(threadN(1))
	w.begins(21, d, "make").of(threadN(1))
	th.returned("a").done()
	w.background("both", model.WorkCounts{Shells: 2}, true)
	delete(w.procs, 21)
	w.pass(time.Second)
	th.ended("make")
	list, err := w.a.Work(t.Context(), node.WorkQuery{SessionID: threadN(1)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(showWork(list), "\n"), "shell running \"vite --port $PORT\"") {
		t.Errorf("listed %q", showWork(list))
	}
	w.background("the one whose words changed", model.WorkCounts{Shells: 1}, true)
	delete(w.procs, 20)
	w.pass(time.Second)
	w.background("none", model.WorkCounts{}, false)
}

func TestRuns(t *testing.T) {
	for _, tt := range []struct {
		text string
		argv []string
		want bool
	}{
		{"make; echo done", []string{"/bin/zsh", "-lc", "make; echo done"}, true},
		{"make; echo done", []string{"/usr/bin/sandbox-exec", "-p", "(version 1)", "--", "/bin/zsh", "-lc", "make; echo done"}, true},
		{"make", []string{"/bin/zsh", "-lfc", "export A='1'\nmake"}, true}, // with Codex's own lines before
		{"cd web && make test", []string{"make", "test"}, true},
		{"make", []string{"/Library/Developer/usr/bin/make"}, true},
		{`grep "a b" c`, []string{"grep", "a b", "c"}, true},
		{"./dev.sh --hot", []string{"/bin/bash", "./dev.sh", "--hot"}, true},
		{"dev.sh", []string{"/bin/bash", "-e", "/usr/local/bin/dev.sh"}, true},
		{"make test", []string{"make", "install"}, false},
		{"make", []string{"/bin/zsh", "-lc", "remake"}, false},
		{"echo python3 x.py", []string{"/usr/bin/python3", "/opt/server.py"}, false},
		{"tail log", []string{"/bin/sh", "tail"}, false},
		{"", []string{"sleep"}, false},
		{"make", nil, false},
	} {
		if got := runs(tt.argv, tt.text); got != tt.want {
			t.Errorf("%q runs %q: %v", tt.argv, tt.text, got)
		}
	}
}

// A Codex that goes on with a thread runs none of what an earlier one began,
// and one whose threads can't be seen says nothing of any.
func TestBackgroundOfAnotherProcess(t *testing.T) {
	w := newWorld(t)
	th := w.thread(threadN(1), "/p").turn("one").runs("a", "make").returned("a").done()
	w.pass(time.Minute)
	p := w.run(100, "codex", "--no-daemon")
	w.opens(p, threadN(1))
	w.pass(time.Second)
	w.begins(101, p, "make")
	w.background("resumed", model.WorkCounts{}, false)
	th.turn("two").runs("b", "make test")
	w.begins(102, p, "make", "test")
	th.returned("b").done()
	w.background("one of its own", model.WorkCounts{Shells: 1}, true)
	p.fails = errors.New("not now")
	w.observe()
	w.pass(time.Second)
	if r := w.observe().Runs[0]; r.Activity != model.ActivityUnknown || r.Work.Any() || r.ShellLeft {
		t.Errorf("unseen: %+v", r)
	}
}

// Subagents count while they are in a turn, those of a subagent's too, and the
// thread's reviewer never.
func TestBackgroundSubagents(t *testing.T) {
	w := newWorld(t)
	p := w.run(100, "codex", "--no-daemon")
	w.opens(p, threadN(1))
	w.pass(time.Second)
	th := w.thread(threadN(1), "/p").turn("one")
	spawned := func(r *rollout, id string) {
		r.line("event_msg", fmt.Sprintf(`{"type":"item_completed","turn_id":"t","item":{"type":%q,"id":"s","tool":"spawn_agent","status":"completed","prompt":"look","receiver_agents":[{"thread_id":%q,"agent_nickname":"Fake"}]}}`, itemAgents, id))
	}
	w.opens(p, threadN(2))
	child := w.subagent(threadN(2), threadN(1), threadN(1)).turn("look")
	spawned(th, threadN(2))
	w.background("one", model.WorkCounts{Subagents: 1}, false)
	w.pass(time.Second)
	w.opens(p, threadN(3))
	grandchild := w.subagent(threadN(3), threadN(1), threadN(2)).turn("look closer")
	spawned(child, threadN(3))
	w.opens(p, threadN(4))
	w.rollout(threadN(4), "")
	(&rollout{w: w, id: threadN(4)}).line("session_meta", fmt.Sprintf(`{"id":%q,"session_id":%q,"timestamp":"2026-01-02T13:00:00Z","cwd":"/p","source":"cli","thread_source":"guardian_review","history_mode":"paginated"}`, threadN(4), threadN(1))).turn("review")
	w.background("and one of its", model.WorkCounts{Subagents: 2}, false)
	list, err := w.a.Work(t.Context(), node.WorkQuery{SessionID: threadN(1)})
	if err != nil {
		t.Fatal(err)
	}
	equalLines(t, showWork(list), []string{`subagent running "look closer" Fake readable`, `subagent running "look" Fake readable`})
	if list.Items[0].Parent != threadN(2) || list.Items[1].Parent != "" {
		t.Errorf("parents: %+v", list.Items)
	}
	if tr := w.transcript(node.TranscriptQuery{SessionID: threadN(1), Item: threadN(3)}); !slices.Equal(showAll(tr.Records), []string{"prompt: look closer"}) {
		t.Errorf("its transcript: %q", showAll(tr.Records))
	}
	w.pass(time.Second)
	child.done()
	th.done()
	w.background("the turn done, one going on", model.WorkCounts{Subagents: 1}, true)
	w.pass(time.Second)
	grandchild.aborted()
	w.background("none left", model.WorkCounts{}, false)
}

// A TUI that runs several of your sessions, as one that a /new left in its turn,
// shows one, and what all of them do ends with it: their turns, their commands
// and their subagents.
func TestBackgroundOfTheOtherSessions(t *testing.T) {
	w := newWorld(t)
	p := w.run(100, "codex", "--no-daemon")
	w.opens(p, threadN(1))
	w.pass(time.Second)
	left := w.thread(threadN(1), "/p").turn("one").runs("a", "make")
	w.begins(20, p, "make")
	w.pass(time.Second)
	w.opens(p, threadN(2))
	w.pass(time.Second)
	w.thread(threadN(2), "/p").turn("two").done()
	check := func(when string, want model.WorkCounts) {
		t.Helper()
		runs := w.observe().Runs
		if len(runs) != 1 || runs[0].Conversation.SessionID != threadN(2) || runs[0].Because != model.BecauseTurnDone || runs[0].Unsure {
			t.Fatalf("%s: %+v; want the second session alone, its turn done", when, runs)
		}
		if r := runs[0]; r.Work != want || r.ShellLeft != want.Any() {
			t.Errorf("%s: %+v, left %v; want %+v", when, r.Work, r.ShellLeft, want)
		}
		w.pass(time.Second)
	}
	check("the first in its turn", model.WorkCounts{Sessions: 1})
	w.opens(p, threadN(3))
	child := w.subagent(threadN(3), threadN(1), threadN(1)).turn("look")
	check("with a subagent", model.WorkCounts{Subagents: 1, Sessions: 1})
	left.returned("a").done()
	check("its turn over, a command and the subagent going on", model.WorkCounts{Subagents: 1, Shells: 1})
	child.done()
	delete(w.procs, 20)
	left.ended("make")
	check("all over", model.WorkCounts{})
}

// A command that a subagent left running counts for the session it works for,
// though the subagent's own turn is over: it ends with the process, as the
// session's do. A subagent of the shared server's other session is that one's.
func TestBackgroundOfASubagentsCommand(t *testing.T) {
	for _, tt := range []struct {
		name string
		by   func(w *world) *fakeProc
	}{
		{"in a terminal", func(w *world) *fakeProc { return w.run(100, "codex", "--no-daemon") }},
		{"in the daemon", func(w *world) *fakeProc { return w.daemon(100) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			p := tt.by(w)
			w.opens(p, threadN(1))
			w.pass(time.Second)
			th := w.thread(threadN(1), "/p").turn("one")
			w.pass(time.Second)
			w.opens(p, threadN(2))
			child := w.subagent(threadN(2), threadN(1), threadN(1)).turn("serve it").runs("a", "make serve")
			w.begins(20, p, "make", "serve").of(threadN(2))
			w.pass(time.Second)
			w.opens(p, threadN(3))
			grandchild := w.subagent(threadN(3), threadN(1), threadN(2)).turn("watch it").runs("b", "make watch")
			w.begins(21, p, "make", "watch").of(threadN(3))
			check := func(when string, want model.WorkCounts, left bool) {
				t.Helper()
				runs := w.observe().Runs
				if len(runs) != 1 || runs[0].Work != want || runs[0].ShellLeft != left || runs[0].Unsure {
					t.Errorf("%s: %+v; want %+v, left %v", when, runs, want, left)
				}
				w.pass(time.Second)
			}
			w.pass(time.Second)
			check("both at work", model.WorkCounts{Subagents: 2}, false)
			child.returned("a").done()
			grandchild.returned("b").done()
			th.done()
			check("all turns over", model.WorkCounts{Shells: 2}, true)
			delete(w.procs, 20)
			child.ended("make serve")
			delete(w.procs, 21)
			grandchild.ended("make watch")
			check("the commands too", model.WorkCounts{}, false)
		})
	}
}

// A look that couldn't see all that a run does says so, at the first one that
// missed it too, whose word is still the last one's: of its process, of another
// session's rollout, and of the run itself.
func TestALookThatIsntSure(t *testing.T) {
	w := newWorld(t)
	p := w.run(100, "codex", "--no-daemon")
	w.opens(p, threadN(1))
	w.pass(time.Second)
	w.thread(threadN(1), "/p").turn("one").done()
	check := func(when string, unsure bool) {
		t.Helper()
		runs := w.observe().Runs
		if len(runs) != 1 || runs[0].Unsure != unsure || runs[0].Because != model.BecauseTurnDone {
			t.Errorf("%s: %+v; want its turn done, unsure %v", when, runs, unsure)
		}
		w.pass(time.Second)
	}
	check("alone", false)
	w.opens(p, threadN(2))
	w.pass(time.Second)
	other := w.thread(threadN(2), "/p")
	check("with another", false)
	p.fails = errors.New("not now")
	check("its process doesn't answer", true)
	p.fails = nil
	check("it does again", false)
	if os.Getuid() != 0 {
		other.turn("two")
		if err := os.Chmod(w.path(threadN(2)), 0); err != nil {
			t.Fatal(err)
		}
		check("the other's rollout can't be read", true)
		check("nor again", true)
		if err := os.Chmod(w.path(threadN(2)), 0o600); err != nil {
			t.Fatal(err)
		}
		other.aborted()
		check("it can", false)
	}
	delete(w.procs, 100)
	check("missed once", true)
}

// A look is sure of a Codex that idles, whether you prompted it yet or not, so that
// done and drop end it unasked. One that reads it as holding no thread has another
// follow a second later, once, rather than leave it so until the next look is due.
func TestALookIsSureOfAnIdleCodex(t *testing.T) {
	w := newWorld(t)
	p := w.run(100, "codex", "--no-daemon")
	check := func(when string, unsure, again bool) {
		t.Helper()
		obs := w.observe()
		if len(obs.Runs) != 1 || obs.Runs[0].Because != model.BecauseTurnDone || obs.Runs[0].Unsure != unsure || obs.Runs[0].Work.Any() {
			t.Errorf("%s: %+v; want it idle, unsure %v", when, obs.Runs, unsure)
		}
		if want := w.now.Add(agreeAfter); obs.Due.Equal(want) != again || !again && !obs.Due.IsZero() {
			t.Errorf("%s: the next look due %s; want one %s later: %v", when, obs.Due, agreeAfter, again)
		}
		w.pass(agreeAfter)
	}
	w.opens(p, threadN(1))
	check("not prompted yet", false, false)
	w.thread(threadN(1), "/p").turn("one").done()
	check("its turn done", false, false)
	w.pass(time.Hour)
	check("an hour on", false, false)
	w.opens(p, threadN(2))
	check("after a /new", false, false)
	p.closes(threadN(1))
	check("the one it left closed", false, false)

	holds := p.holds
	p.holds = nil
	check("holding none", true, true)
	p.holds = holds
	check("read again", false, false)
	p.holds = nil
	check("holding none again", true, true)
	check("holding none still", true, false)
}

// One look can miss a Codex, or read one as holding no thread. It isn't sure then,
// and what its sessions do is as the last one had it. A second that reads it as
// holding none can say nothing of them, until a look reads them.
func TestALookThatMissesItsThreads(t *testing.T) {
	no := errors.New("not now")
	for name, misses := range map[string][]func(*world, *fakeProc){
		"it holds none": {func(_ *world, p *fakeProc) { p.holds = nil }},
		"it isn't in the list": {
			func(w *world, p *fakeProc) { delete(w.procs, p.pid) },
			func(w *world, p *fakeProc) { w.procs[p.pid], p.fails = p, no },
		},
	} {
		w := newWorld(t)
		p := w.run(100, "codex", "--no-daemon")
		w.opens(p, threadN(1))
		w.pass(time.Second)
		left := w.thread(threadN(1), "/p").turn("one").runs("a", "make")
		w.begins(20, p, "make")
		w.pass(time.Second)
		w.opens(p, threadN(2))
		w.pass(time.Second)
		shown := w.thread(threadN(2), "/p").turn("two").runs("b", "sleep 60")
		w.begins(21, p, "sleep 60")
		w.pass(time.Second)
		shown.returned("b").done()
		holds := p.holds
		check := func(when string, unsure bool, want model.WorkCounts) {
			t.Helper()
			runs := w.observe().Runs
			if len(runs) != 1 || runs[0].Because != model.BecauseTurnDone || runs[0].Unsure != unsure || runs[0].Work != want || runs[0].ShellLeft != want.Any() {
				t.Errorf("%s, %s: %+v; want its turn done, unsure %v, with %+v", name, when, runs, unsure, want)
			}
			w.pass(100 * time.Millisecond)
		}
		both := model.WorkCounts{Shells: 1, Sessions: 1}
		check("before", false, both)
		for i, miss := range misses {
			miss(w, p)
			check(fmt.Sprintf("look %d", i+1), true, both)
		}
		if p.holds == nil {
			check("none still", true, model.WorkCounts{})
		}
		w.procs[p.pid], p.fails, p.holds = p, nil, holds
		check("read again", false, both)
		left.returned("a").done()
		check("the other's turn over", false, model.WorkCounts{Shells: 2})
	}
}

// A look goes on from the commands the last one read, and again from the
// thread's beginning once it is in another rollout.
func TestCommandsGoOn(t *testing.T) {
	h := newHome(t)
	s := begin(threadN(1), "").turn()
	call := func(id string) {
		s.line("response_item", fmt.Sprintf(`{"type":"function_call","call_id":%q,"name":"exec_command","arguments":%q}`, id, fmt.Sprintf(`{"cmd":%q}`, "run "+id)))
	}
	call("a")
	h.rollout(threadN(1), s.String())
	read := func(last commands) commands {
		t.Helper()
		all, err := h.read.rollouts()
		if err != nil {
			t.Fatal(err)
		}
		now, err := all.commands(t.Context(), threadN(1), time.Time{}, last)
		if err != nil {
			t.Fatal(err)
		}
		return now
	}
	texts := func(c commands) string {
		out := make([]string, 0, len(c.log.begun))
		for _, b := range c.log.begun {
			out = append(out, b.text)
		}
		return strings.Join(out, ", ")
	}
	first := read(commands{})
	call("b")
	s.command("run a", "completed")
	h.rollout(threadN(1), s.String())
	second := read(first)
	if texts(first) != "run a" || texts(second) != "run b" || second.end != int64(s.Len()) {
		t.Errorf("read %q, then %q", texts(first), texts(second))
	}
	marked := second
	marked.log = second.log.clone()
	marked.log.begun[0].text = "from the last look"
	call("c")
	h.rollout(threadN(1), s.String())
	if got := texts(read(marked)); got != "from the last look, run c" {
		t.Errorf("went on with %q", got)
	}
	marked.end--
	if got := texts(read(marked)); got != "run b, run c" {
		t.Errorf("from where no line begins: %q", got)
	}
	base := fmt.Sprintf(`,"history_base":{"thread_id":%q,"end_ordinal_exclusive":%d,"end_byte_offset":%d}`, threadN(1), s.ordinal, s.Len())
	h.write(strings.Replace(h.path(threadN(1)), ".jsonl", "_"+threadN(3)+".jsonl", 1), begin(threadN(1), base).String())
	if got := texts(read(second)); got != "run b, run c" {
		t.Errorf("reverted: %q", got)
	}
}
