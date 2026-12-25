//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
)

const (
	// codexQueues is the folder of a fake Codex's home that keeps each thread's
	// queue: a folder of its own, with a file for each message.
	codexQueues = "e2e-queues"
	// codexAdds is the file that keeps what was ever put on one.
	codexAdds = "e2e-adds"
)

// codexQueued is a message on a fake Codex's queue.
type codexQueued struct {
	ID     string `json:"id"`
	Client string `json:"clientUserMessageId"`
	Text   string `json:"text"`
}

// queuedIn are the messages on thread's queue, the first one first.
func queuedIn(dir, thread string) ([]codexQueued, error) {
	files, err := filepath.Glob(filepath.Join(dir, codexQueues, thread, "*"))
	if err != nil {
		return nil, err
	}
	list := []codexQueued{}
	for _, path := range files {
		var q codexQueued
		b, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue // taken since
		}
		if err := errors.Join(err, json.Unmarshal(b, &q)); err != nil {
			return nil, err
		}
		list = append(list, q)
	}
	return list, nil
}

// answerQueue does what method asks of a thread's queue in dir, Codex's home.
func answerQueue(dir, method string, params []byte) (any, error) {
	var p struct {
		Thread string `json:"threadId"`
		Input  []struct {
			Text string `json:"text"`
		} `json:"input"`
		Client string `json:"clientUserMessageId"`
		Queued string `json:"queuedSubmissionId"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	queue := filepath.Join(dir, codexQueues, p.Thread)
	switch method {
	case "thread/queue/add":
		adds, err := os.ReadFile(filepath.Join(dir, codexAdds))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		q := codexQueued{ID: fmt.Sprintf("q%03d", strings.Count(string(adds), "\n")), Client: p.Client, Text: p.Input[0].Text}
		b, err := json.Marshal(q)
		if err := errors.Join(err, appendLine(filepath.Join(dir, codexAdds), q), os.MkdirAll(queue, 0o700)); err != nil {
			return nil, err
		}
		tmp := filepath.Join(dir, "e2e-"+q.ID)
		return map[string]any{"queuedSubmission": q}, errors.Join(os.WriteFile(tmp, b, 0o600), os.Rename(tmp, filepath.Join(queue, q.ID)))
	case "thread/queue/delete":
		err := os.Remove(filepath.Join(queue, p.Queued))
		if errors.Is(err, os.ErrNotExist) {
			return map[string]any{"deleted": false}, nil
		}
		return map[string]any{"deleted": true}, err
	}
	list, err := queuedIn(dir, p.Thread)
	return map[string]any{"data": list}, err
}

// takeQueued takes the first message on thread's queue as Codex does: its prompt
// hook runs, then the message leaves the queue.
func takeQueued(dir, thread string) ([]byte, error) {
	list, err := queuedIn(dir, thread)
	if err != nil || len(list) == 0 {
		return nil, errors.Join(errors.New("nothing on its queue"), err)
	}
	input, err := json.Marshal(map[string]string{"hook_event_name": "UserPromptSubmit", "session_id": thread, "prompt": list[0].Text})
	if err != nil {
		return nil, err
	}
	out, err := runCodexHook(dir, "UserPromptSubmit "+string(input))
	return out, errors.Join(err, os.Remove(filepath.Join(dir, codexQueues, thread, list[0].ID)))
}

// installCodex installs a Codex of version where its own installer does, and
// has c's codex be that one.
func (c codexTest) installCodex(t *testing.T, version string) {
	t.Helper()
	root := filepath.Dir(c.codex)
	bin := filepath.Join(root, "releases", version+"-aarch64-apple-darwin", "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "next")
	if err := errors.Join(os.Symlink(copyAs(t, self, bin, "codex"), link), os.Rename(link, c.codex)); err != nil {
		t.Fatal(err)
	}
}

// ran is how a command of attn's ended.
type ran struct {
	out  string
	code int
}

// TestCodexReplies replies to a Codex that attn hosts, and restarts it onto a new
// version, through the queue Codex keeps (the real tmux, a fake codex): each
// refusal; a reply taken; one that Codex takes while no daemon runs, and one left
// behind by another prompt, neither put there twice; the save prompt, then the
// new Codex in the same run. No file of attn's holds a reply.
func TestCodexReplies(t *testing.T) {
	c, _, _ := codexHosting(t)
	h := c.attnHome
	c.installCodex(t, "0.180.0")
	if err := os.WriteFile(h.Config(), []byte("harnesses:\n  codex:\n    enabled: true\n"+fullView), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, code := attn(t, c.bin, c.env, "install", "hooks"); code != 0 {
		t.Fatalf("attn install hooks: exit %d\n%s", code, out)
	}
	c.restart(t)

	work := c.folder(t, "e2e-work")
	out, code := attn(t, c.bin, c.env, "new", "--harness", "codex", work)
	id, run := startedAgent(t, out, code)
	agent := func() model.Agent { t.Helper(); return hostedAgent(t, c.bin, c.env, id) }
	starts := c.starts(t)
	codex := starts[len(starts)-1].PID
	refused := func(says string, args ...string) {
		t.Helper()
		if out, code := attn(t, c.bin, c.env, args...); code == 0 || !strings.Contains(out, says) || strings.Contains(out, "typed") {
			t.Errorf("attn %q: exit %d\n%s\nwant it refused, saying %q", args, code, out, says)
		}
	}
	// reply replies with text and returns, once it is on the queue, how that ends.
	reply := func(text string) <-chan ran {
		t.Helper()
		end := make(chan ran, 1)
		go func() {
			out, code := attn(t, c.bin, c.env, "reply", id, text)
			end <- ran{out, code}
		}()
		waitUntil(t, "a reply on the queue", func() bool {
			on, err := queuedIn(c.home, codexThread(1))
			return err == nil && slices.ContainsFunc(on, func(q codexQueued) bool { return q.Text == text })
		})
		return end
	}
	turn := func(text, title string) {
		t.Helper()
		c.write(t, 1, codexTurn, codexPrompt(text), codexDone)
		waitUntil(t, "its turn to end", func() bool {
			a := agent()
			return a.Activity == model.ActivityNeedsYou && a.Title == title
		})
	}
	const title = "e2e first task"

	// The refusals, each saying what to do about it.
	waiting := "attn's hooks in it wait for you: run codex, then /hooks, and trust attn's"
	refused(waiting, "reply", id, "hello")
	if err := os.WriteFile(filepath.Join(c.home, "config.toml"), []byte("# trusted\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.restart(t)
	waitUntil(t, "attn to see that you trust its hooks", func() bool { _, st := c.status(t); return st.Hooks.Installed })
	refused("its conversation hasn't begun", "reply", id, "hello")
	c.write(t, 1, codexBegin(1, 0, work))
	turn(title, title)
	refused("Codex's queue takes words, not commands", "reply", id, "/compact", "--command")
	c.write(t, 1, codexTurn, codexPrompt("e2e second task"), `event_msg {"type":"turn_aborted","turn_id":"t","reason":"interrupted"}`)
	waitUntil(t, "the turn you interrupted", func() bool { return strings.Contains(agent().Detail, "interrupted") })
	refused("you interrupted its last turn", "reply", id, "hello")
	turn("e2e third task", title)
	if adds := ocLines[codexQueued](t, c.home, codexAdds); len(adds) != 0 {
		t.Errorf("%d put on its queue, want none", len(adds))
	}

	// One that Codex takes.
	end := reply("e2e first reply")
	c.tell(t, codex, "take "+codexThread(1))
	if r := <-end; r.code != 0 || !strings.Contains(r.out, "✓ delivered  Codex took the reply") {
		t.Errorf("the first reply: exit %d\n%s", r.code, r.out)
	}
	turn("e2e first reply", title)

	// One that Codex takes while no daemon runs.
	end = reply("e2e second reply")
	waitUntil(t, "the daemon to know it's there", func() bool { return strings.Contains(lastReply(t, c, id), "attn put it on Codex's queue") })
	stopDaemon(t, c.bin, c.env, h, daemonPID(t, h))
	<-end
	c.tell(t, codex, "take "+codexThread(1))
	c.write(t, 1, codexTurn, codexPrompt("e2e second reply"), codexDone)
	c.restart(t)
	waitUntil(t, "the second reply to be known as delivered", func() bool { return lastReply(t, c, id) == "Codex took your reply" })

	// One left behind as another prompt goes first, attn's daemon restarted
	// meanwhile.
	end = reply("e2e third reply")
	waitUntil(t, "the daemon to know it's there", func() bool { return strings.Contains(lastReply(t, c, id), "attn put it on Codex's queue") })
	c.restart(t)
	<-end
	c.tell(t, codex, c.hook("UserPromptSubmit", 1, 0, `,"prompt":"e2e fourth task"`))
	waitUntil(t, "the third reply to be taken back", func() bool {
		return lastReply(t, c, id) == "your reply wasn't delivered: Codex took another prompt first, so attn took it back"
	})
	if on, err := queuedIn(c.home, codexThread(1)); err != nil || len(on) != 0 {
		t.Errorf("%d left on its queue, %v", len(on), err)
	}
	turn("e2e fourth task", title)

	// Onto a new version, saving first.
	refused("it runs Codex 0.180.0, the one installed", "agent", "restart", id)
	c.installCodex(t, "0.181.0")
	waitUntil(t, "attn to see the new Codex", func() bool { _, st := c.status(t); return st.Version == "0.181.0" })
	if out, code := attn(t, c.bin, c.env, "agent", "restart", id); code != 0 {
		t.Fatalf("attn agent restart: exit %d\n%s", code, out)
	}
	waitUntil(t, "the save prompt on its queue", func() bool {
		on, err := queuedIn(c.home, codexThread(1))
		return err == nil && len(on) == 1
	})
	c.tell(t, codex, "take "+codexThread(1))
	c.write(t, 1, codexTurn, codexPrompt("e2e save"), codexDone)
	// It can be there for a look before attn knows that it is in this run.
	waitUntil(t, "the new Codex", func() bool {
		a := agent()
		return a.PID != 0 && a.PID != codex && a.Version == "0.181.0" && a.RunID == run && a.Restart == nil
	})
	starts = c.starts(t)
	last := starts[len(starts)-1]
	if a := agent(); a.RunID != run || a.PID != last.PID || a.SessionID != codexThread(1) || a.Detail != "restarted on Codex 0.181.0" {
		t.Errorf("restarted: %+v", a)
	}
	if want := []string{"resume", codexThread(1)}; !slices.Equal(last.Args[:2], want) || last.Cwd != work || alive(codex) {
		t.Errorf("the new Codex: %+v, the old one alive: %t", last, alive(codex))
	}
	if ends := c.ends(t); !slices.Equal(ends, []codexEnd{{codex, codexQuit}}) {
		t.Errorf("how Codexes ended: %+v, want the old one quit", ends)
	}

	// Each was put on the queue once, and attn keeps no word of them.
	adds := ocLines[codexQueued](t, c.home, codexAdds)
	added := make([]string, len(adds))
	for i, q := range adds {
		added[i] = q.Text
	}
	if len(added) != 4 || !slices.Equal(added[:3], []string{"e2e first reply", "e2e second reply", "e2e third reply"}) {
		t.Errorf("put on its queue: %q", added)
	}
	stopDaemon(t, c.bin, c.env, h, daemonPID(t, h))
	checkLog(t, h, slices.Concat(added, []string{codexThread(1), title, work}))
	// With the space, as each text here has one after it: an id is hex, and can have e2e in it.
	if b, err := os.ReadFile(h.QueuedReplies()); err != nil || strings.Contains(string(b), "e2e ") {
		t.Errorf("%s: %v\n%s", h.QueuedReplies(), err, b)
	}
}

// lastReply is the latest of an agent's events that says what became of a reply.
func lastReply(t *testing.T, c codexTest, id string) string {
	t.Helper()
	for _, e := range eventsOf(t, c.bin, c.env, id) { // the latest first
		if strings.Contains(e, "repl") {
			return e
		}
	}
	return ""
}
