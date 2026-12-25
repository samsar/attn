package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

// replyAPI serves the fixture board with a hosted agent at its prompt and
// attn's hooks installed. Its Claude takes what is typed, as its hooks
// report, unless send says otherwise.
func replyAPI(t *testing.T, send func(text string) error) *apitest.Server {
	t.Helper()
	hooked := withClaude(healthy, func(c *node.HarnessHealth) { c.Hooks.Installed = true })
	runs := append(boardRuns(), hostedFixtureRun())
	s := startAPI(t, runs, hooked)
	s.Node.SetSend(func(_ context.Context, _, text string) error {
		if send != nil {
			if err := send(text); err != nil {
				return err
			}
		}
		snap := s.Node.Snapshot()
		snap.Prompts = map[string][]node.Prompt{"pid:5:5": {{Hash: model.PromptHash(text), At: cliNow}}}
		s.Node.Set(snap)
		return nil
	})
	return s
}

// attn reply types the text (stdin's for -) at the hosted agent's prompt,
// bound to its current turn, waits for Claude to take it and exits 0.
// --json prints the reply's operation.
func TestReply(t *testing.T) {
	s := replyAPI(t, nil)
	id := state.AgentID("local", "pid:5:5")
	c := &testCLI{t: t}
	if code := c.run("reply", id, "yes, go ahead"); code != 0 {
		t.Fatalf("exit %d:\n%s%s", code, c.stdout.String(), c.stderr.String())
	}
	if got := c.stdout.String(); !strings.HasPrefix(got, id+"  ✓ delivered  Claude took the reply (o-") {
		t.Errorf("printed %q", got)
	}

	c.stdin = "first line\r\nsecond\tline\n"
	if code := c.run("reply", id, "-", "--json"); code != 0 {
		t.Fatalf("exit %d:\n%s%s", code, c.stdout.String(), c.stderr.String())
	}
	var op model.Operation
	if err := json.Unmarshal(c.stdout.Bytes(), &op); err != nil || op.State != model.OperationDelivered || op.Agent != id {
		t.Errorf("printed %+v (%v)", op, err)
	}
	want := []apitest.Sent{{Run: "r-0123456789ab", Text: "yes, go ahead"}, {Run: "r-0123456789ab", Text: "first line\nsecond\tline\n"}}
	if got := s.Node.Sends(); !slices.Equal(got, want) {
		t.Errorf("typed %+v, want %+v", got, want)
	}

	if code := c.run("reply", id, "/compact", "--command"); code != 0 {
		t.Errorf("a command: exit %d, %s", code, c.stderr.String())
	}
}

// What attn reply prints of a reply to a harness that keeps a queue.
func TestReplyThroughAQueue(t *testing.T) {
	for ended, want := range map[model.OperationState]string{
		model.OperationDelivered:   "a-1  ✓ delivered  Codex took the reply (o-1)\n",
		model.OperationFailed:      "a-1  ✖ not delivered  why (o-1)\n",
		model.OperationUnconfirmed: "a-1  ✖ not confirmed  why (o-1)\n",
		model.OperationSent:        "a-1  … still waiting for Codex (o-1): attn agent events a-1 says how it ends\n",
	} {
		op := model.Operation{ID: "o-1", Agent: "a-1", State: ended}
		if ended == model.OperationFailed || ended == model.OperationUnconfirmed {
			op.Detail = "why"
		}
		var out strings.Builder
		printReply(&out, op, model.HarnessWordsOf(model.HarnessCodex))
		if out.String() != want {
			t.Errorf("%s: printed %q, want %q", ended, out.String(), want)
		}
	}
	// On a host that stopped answering, it says that instead.
	var out strings.Builder
	printReply(&out, model.Operation{ID: "o-1", Agent: "a-1", State: model.OperationSent, Detail: "box stopped answering: why"}, model.HarnessWordsOf(model.HarnessCodex))
	if want := "a-1  … still waiting  box stopped answering: why (o-1): attn agent events a-1 says how it ends\n"; out.String() != want {
		t.Errorf("a host out of reach: printed %q, want %q", out.String(), want)
	}
}

// What attn reply refuses, before reaching the daemon and from it, and a
// reply refused or failed partway: exit 1, saying why.
func TestReplyRefused(t *testing.T) {
	id := state.AgentID("local", "pid:5:5")
	adopted := state.AgentID("local", "pid:2:2")
	for _, tt := range []struct {
		name  string
		args  []string
		stdin string
		send  error
		code  int
		says  string
		out   string
	}{
		{name: "not an id", args: []string{"reply", "design attn", "yes"}, code: exitUsage, says: "attn reply takes an agent's id"},
		{name: "no text", args: []string{"reply", id}, code: exitUsage, says: "accepts 2 arg(s)"},
		{name: "blank", args: []string{"reply", id, "  "}, code: exitFailure, says: "there is nothing to send"},
		{name: "a command not meant", args: []string{"reply", id, "!rm -rf build"}, code: exitFailure, says: "--command sends it as one"},
		{name: "stdin too long", args: []string{"reply", id, "-"}, stdin: strings.Repeat("x", model.MaxReplyBytes+1), code: exitFailure,
			says: "past the 8192 bytes a reply takes"},
		{name: "an adopted agent", args: []string{"reply", adopted, "yes"}, code: exitFailure,
			says: "attn: reply to " + adopted + ": it runs in a terminal of yours, which attn doesn't type into: attn replies only to the agents it started (attn new)"},
		{name: "another turn", args: []string{"reply", id, "yes", "--turn", "t-000000000000"}, code: exitFailure,
			says: "attn: reply to " + id + ": it moved on since you began the reply"},
		{name: "no such agent", args: []string{"reply", "a-ffffffffffff", "yes"}, code: exitFailure, says: "no agent a-ffffffffffff: attn agents lists them"},
		{name: "attached", args: []string{"reply", id, "yes"}, send: fmt.Errorf("%w: run r-1", node.ErrAttached), code: exitFailure,
			out: id + "  ✖ not typed  it's open in a terminal: reply there, or detach it (ctrl+\\) and try again (o-"},
		{name: "partway", args: []string{"reply", id, "yes"}, send: fmt.Errorf("%w: paste: timed out", node.ErrMaybeTyped), code: exitFailure,
			out: id + "  ✖ not confirmed  typing failed partway, so some or all of it may be in its prompt: look in its session (o-"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := replyAPI(t, func(string) error { return tt.send })
			c := &testCLI{t: t, stdin: tt.stdin}
			code := c.run(tt.args...)
			if code != tt.code || !strings.Contains(c.stderr.String(), tt.says) || !strings.HasPrefix(c.stdout.String(), tt.out) {
				t.Errorf("exit %d, stdout %q, stderr %q; want %d saying %q, printing %q", code, c.stdout.String(), c.stderr.String(), tt.code, tt.says, tt.out)
			}
			if typed := len(s.Node.Sends()); tt.send == nil && typed != 0 {
				t.Errorf("typed %d replies", typed)
			}
		})
	}
}

// An older daemon has no route for attn reply: it says how to run this
// one.
func TestReplyOnAnOlderDaemon(t *testing.T) {
	c := &testCLI{t: t}
	dir, err := os.MkdirTemp("", "attn")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", filepath.Join(dir, "attn.sock"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprintf(w, `{"type":"urn:attn:problem:not-found","title":"not found","status":404,"detail":"no route for %s","instance":%q,"request_id":"r"}`, r.URL.Path, r.URL.Path)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	t.Setenv("ATTN_HOME", dir)
	if code := c.run("reply", "a-000000000001", "yes", "--turn", "t-000000000001"); code != exitFailure ||
		!strings.Contains(c.stderr.String(), "this daemon is an attn from before attn reply; attn daemon restart runs this one") {
		t.Errorf("exit %d, %q", code, c.stderr.String())
	}
}

// A reply attn reply stops following before it ends prints as still
// waiting for Claude, never as unconfirmed, since the daemon may yet
// confirm it.
func TestReplyStillWaiting(t *testing.T) {
	dir, err := os.MkdirTemp("", "attn")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "attn.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var says atomic.Pointer[model.Operation] // asked as it stands; no answer while nil
	srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if op := says.Load(); op != nil && r.URL.Query().Get("wait") == "" {
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(op); err != nil {
				t.Error(err)
			}
			return
		}
		<-r.Context().Done() // the operation never ends in time
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	sent := model.Operation{ID: "o-0123456789ab", Agent: "a-000000000001", State: model.OperationSent}
	op, err := followReply(t.Context(), client.New(sock), sent, 50*time.Millisecond)
	if err != nil || op != sent {
		t.Fatalf("followReply = %+v, %v; want it as it was", op, err)
	}
	var out strings.Builder
	printReply(&out, op, model.HarnessWordsOf(model.HarnessClaude))
	if want := "a-000000000001  … still waiting for Claude (o-0123456789ab): attn agent events a-000000000001 says how it ends\n"; out.String() != want {
		t.Errorf("printed %q, want %q", out.String(), want)
	}

	// What it waits for is said as of now, not of the last read that waited.
	back, away := sent, sent
	away.Detail = "box stopped answering"
	for _, tt := range []struct{ read, now model.Operation }{{away, back}, {back, away}} {
		says.Store(&tt.now)
		if op, err := followReply(t.Context(), client.New(sock), tt.read, 50*time.Millisecond); err != nil || op.Detail != tt.now.Detail {
			t.Errorf("followReply = %+v, %v; want it to wait, saying %q", op, err, tt.now.Detail)
		}
	}

	// The caller giving up is an error, not a reply still waiting.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := followReply(ctx, client.New(sock), sent, time.Minute); err == nil {
		t.Error("followReply after the caller gave up: no error")
	}
}
