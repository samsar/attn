package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/node"
)

// fakeQueued is a message on the fake app-server's queue, which
// ATTN_TEST_QUEUE's file holds: a thread's, by its id there and its sender's.
type fakeQueued struct {
	Thread, ID, Client, Text string
}

// answerOfQueue answers line, a request about a thread's queue, as Codex does,
// or as mode has it: "refuses", "exits <what>" once it has done what (add, list
// or delete), "another form", and "keeps it", as one that a turn has just taken.
func answerOfQueue(mode, line string, experimental bool) error {
	path := os.Getenv("ATTN_TEST_QUEUE")
	var asked struct {
		Method string `json:"method"`
		Params struct {
			Thread string `json:"threadId"`
			Input  []struct{ Type, Text string }
			Client string `json:"clientUserMessageId"`
			ID     string `json:"queuedSubmissionId"`
			Limit  int
		} `json:"params"`
	}
	if err := json.Unmarshal([]byte(line), &asked); err != nil {
		return err
	}
	if !experimental || mode == "refuses" {
		_, err := fmt.Println(`{"id":2,"error":{"code":-32600,"message":"PLANTED requires experimentalApi capability"}}`)
		return err
	}
	queue, err := readFakeQueue(path)
	if err != nil {
		return err
	}
	var result any
	p, what := asked.Params, strings.TrimPrefix(asked.Method, "thread/queue/")
	on := func(q fakeQueued) bool { return q.Thread == p.Thread }
	switch what {
	case "add":
		q := fakeQueued{Thread: p.Thread, ID: fmt.Sprintf("q-%d", len(queue)+1), Client: p.Client, Text: p.Input[0].Text}
		queue, result = append(queue, q), map[string]any{"queuedSubmission": map[string]any{"id": q.ID, "input": p.Input}}
	case "list":
		data := []map[string]any{}
		for _, q := range queue {
			if on(q) && len(data) < p.Limit {
				data = append(data, map[string]any{"id": q.ID, "clientUserMessageId": q.Client, "input": []map[string]string{{"type": "text", "text": q.Text}}})
			}
		}
		result = map[string]any{"data": data, "nextCursor": nil}
	case "delete":
		left := slices.DeleteFunc(slices.Clone(queue), func(q fakeQueued) bool { return on(q) && q.ID == p.ID })
		result = map[string]any{"deleted": len(left) < len(queue) && mode != "keeps it"}
		queue = left
	}
	b, err := json.Marshal(queue)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return err
	}
	switch mode {
	case "exits " + what:
		return errors.New("gone")
	case "another form":
		result = map[string]any{"PLANTED": true}
	}
	b, err = json.Marshal(map[string]any{"id": 2, "result": result})
	if err != nil {
		return err
	}
	_, err = fmt.Println(string(b))
	return err
}

func readFakeQueue(path string) ([]fakeQueued, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var queue []fakeQueued
	return queue, json.Unmarshal(b, &queue)
}

// queueing is an adapter whose codex is this test's own binary, answering as
// mode has it, and what its threads' queues hold.
func (h *testHome) queueing(mode string) (*Adapter, func() []fakeQueued) {
	h.t.Helper()
	exe, err := os.Executable()
	if err != nil {
		h.t.Fatal(err)
	}
	path := filepath.Join(h.dir, "queue.json")
	a := New(Config{Bin: exe, Home: h.dir, Log: h.read.log, Env: []string{fakeMode + "=" + mode, "ATTN_TEST_QUEUE=" + path}})
	return a, func() []fakeQueued {
		h.t.Helper()
		queue, err := readFakeQueue(path)
		if err != nil {
			h.t.Fatal(err)
		}
		return queue
	}
}

// On a host, the login shell's Codex is asked, in that shell's environment, and
// one that isn't there is said to be missing in a host's words.
func TestQueueOnAHost(t *testing.T) {
	h := newHome(t)
	h.rollout(threadN(1), begin(threadN(1), "").turn().prompt("go").done().String())
	a, queue := h.queueing("refuses") // in the node's own environment
	login := []string{fakeMode + "=answer", "ATTN_TEST_QUEUE=" + filepath.Join(h.dir, "queue.json"), "HOME=" + h.dir, homeEnv + "=" + h.dir}
	dir := t.TempDir()
	if err := os.Symlink(a.cfg.Bin, filepath.Join(dir, "codex")); err != nil {
		t.Fatal(err)
	}
	a.cfg.Bin, a.cfg.OnHost, a.cfg.LookPath = "", true, func(string) (string, error) { return "", errors.New("none") }

	a.Login(append(login, "PATH="+dir))
	if err := a.Enqueue(t.Context(), threadN(1), "attn-1", "go on"); err != nil || len(queue()) != 1 {
		t.Fatalf("Enqueue: %v; the queue holds %+v", err, queue())
	}
	if on, err := a.Dequeue(t.Context(), threadN(1), "attn-1"); err != nil || !on || len(queue()) != 0 {
		t.Errorf("Dequeue: %t, %v; the queue holds %+v", on, err, queue())
	}
	a.Login(append(login, "PATH=/none"))
	if err := a.Enqueue(t.Context(), threadN(1), "attn-2", "go on"); err == nil || err.Error() != "there is no codex on the login PATH" {
		t.Errorf("with none there: %v", err)
	}
}

func TestEnqueueAndDequeue(t *testing.T) {
	h := newHome(t)
	h.rollout(threadN(1), begin(threadN(1), "").turn().prompt("go").done().String())
	h.rollout(threadN(2), begin(threadN(2), "").turn().prompt("go").done().String())
	a, queue := h.queueing("answer")

	const text = "a \"quoted\" 50%\n\tline"
	for i, id := range []string{"attn-1", "attn-2"} {
		if err := a.Enqueue(t.Context(), threadN(1), id, text+id); err != nil {
			t.Fatal(err)
		}
		if on := queue(); len(on) != i+1 || on[i] != (fakeQueued{Thread: threadN(1), ID: on[i].ID, Client: id, Text: text + id}) {
			t.Fatalf("the queue holds %+v", on)
		}
	}
	for _, tt := range []struct {
		thread, id string
		on         bool
	}{
		{threadN(1), "attn-2", true},
		{threadN(1), "attn-2", false}, // off it now
		{threadN(2), "attn-1", false}, // another thread's
		{threadN(1), "attn-1", true},
	} {
		if on, err := a.Dequeue(t.Context(), tt.thread, tt.id); err != nil || on != tt.on {
			t.Errorf("Dequeue %s of %s: %t, %v; want %t", tt.id, tt.thread, on, err, tt.on)
		}
	}
	if on := queue(); len(on) != 0 {
		t.Errorf("left on the queue: %+v", on)
	}
	if strings.Contains(h.log.String(), "quoted") {
		t.Errorf("a reply's words are in the log: %s", h.log.String())
	}
}

// A thread that would hold a message, or keeps no queue yet, is given none.
func TestEnqueueWhereCodexTakesNone(t *testing.T) {
	for name, tt := range map[string]struct {
		rollout string
		want    error
	}{
		"a turn you interrupted":           {begin(threadN(1), "").turn().prompt("go").event(typeTurnAborted, `,"turn_id":"t","reason":"interrupted"`).String(), node.ErrHeld},
		"nothing said in it":               {"", node.ErrNotBegun},
		"prompted since you interrupted":   {begin(threadN(1), "").turn().prompt("go").event(typeTurnAborted, `,"turn_id":"t","reason":"interrupted"`).turn().prompt("on").done().String(), nil},
		"its process killed in the middle": {begin(threadN(1), "").turn().prompt("go").String(), nil},
	} {
		h := newHome(t)
		if tt.rollout != "" {
			h.rollout(threadN(1), tt.rollout)
		}
		a, queue := h.queueing("answer")
		err := a.Enqueue(t.Context(), threadN(1), "attn-1", "yes")
		if !errors.Is(err, tt.want) || errors.Is(err, node.ErrMaybeTyped) {
			t.Errorf("%s: %v, want %v", name, err, tt.want)
		}
		if on := queue(); (len(on) == 1) != (tt.want == nil) {
			t.Errorf("%s: the queue holds %+v", name, on)
		}
	}
}

// Of a question that Codex didn't answer, attn says whether the message may be
// on the queue all the same, and never in its words.
func TestQueueUnanswered(t *testing.T) {
	for _, tt := range []struct {
		mode, method string
		maybe        bool
		says         string
	}{
		{"refuses", "add", false, "refused (code -32600)"},
		{"exits add", "add", true, "gave no answer"},
		{"another form", "add", true, "isn't of a form attn knows"},
		{"exits at hello", "add", false, "didn't start: exit status 1"},
		{"refuses", "remove", false, "refused (code -32600)"},
		{"exits at hello", "remove", false, "didn't start: exit status 1"},
		{"exits list", "remove", false, "gave no answer"},
		{"exits delete", "remove", false, "gave no answer"},
		{"another form", "remove", false, "isn't of a form attn knows"},
	} {
		h := newHome(t)
		h.rollout(threadN(1), begin(threadN(1), "").turn().prompt("go").done().String())
		a, _ := h.queueing("answer")
		if tt.method == "remove" {
			if err := a.Enqueue(t.Context(), threadN(1), "attn-1", "PLANTED"); err != nil {
				t.Fatal(err)
			}
		}
		a, queue := h.queueing(tt.mode)
		on, err := false, error(nil)
		if tt.method == "add" {
			err = a.Enqueue(t.Context(), threadN(1), "attn-1", "PLANTED")
		} else {
			on, err = a.Dequeue(t.Context(), threadN(1), "attn-1")
		}
		if on := queue(); tt.mode == "exits at hello" && tt.method == "add" && len(on) != 0 {
			t.Errorf("%s: the queue holds %+v", tt.mode, on)
		}
		if err == nil || on || errors.Is(err, node.ErrMaybeTyped) != tt.maybe || !strings.Contains(err.Error(), tt.says) || strings.Contains(err.Error(), planted) {
			t.Errorf("%s, asked to %s: %t, %v", tt.mode, tt.method, on, err)
		}
	}
}

// A message that a turn takes as it is taken back was there no more.
func TestDequeueAsATurnTakesIt(t *testing.T) {
	h := newHome(t)
	h.rollout(threadN(1), begin(threadN(1), "").turn().prompt("go").done().String())
	a, _ := h.queueing("keeps it")
	if err := a.Enqueue(t.Context(), threadN(1), "attn-1", "yes"); err != nil {
		t.Fatal(err)
	}
	if on, err := a.Dequeue(t.Context(), threadN(1), "attn-1"); on || err != nil {
		t.Errorf("Dequeue: %t, %v; want it gone", on, err)
	}
}

func TestQueueWithoutCodex(t *testing.T) {
	h := newHome(t)
	h.rollout(threadN(1), begin(threadN(1), "").turn().prompt("go").done().String())
	a := New(Config{Home: h.dir, Log: h.read.log, LookPath: func(string) (string, error) { return "", fs.ErrNotExist }})
	if err := a.Enqueue(t.Context(), threadN(1), "attn-1", "yes"); err == nil || errors.Is(err, node.ErrMaybeTyped) || !strings.Contains(err.Error(), "can't find codex") {
		t.Errorf("Enqueue: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	a, queue := h.queueing("answer")
	if _, err := a.Dequeue(ctx, threadN(1), "attn-1"); !errors.Is(err, context.Canceled) || len(queue()) != 0 {
		t.Errorf("Dequeue, called off: %v", err)
	}
}
