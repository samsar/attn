package mcpserver

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

// The relay's tests run in a synctest bubble, on its clock: a fake daemon
// serves a catalog's list, holding the relay's request until it changes,
// and answers calls from that catalog.

// fakeDaemon is the daemon a relay asks. listErr fails every list request,
// after listErrs, which fail the next ones, one each; callErr fails every
// call; served is the list a call says it was served from, the list's own
// when "". With stalled, each call waits for its context to end, a minute
// at most, and sends why.
type fakeDaemon struct {
	mu       sync.Mutex
	cat      *Catalog
	list     model.MCPTools
	wake     chan struct{}
	listErr  error
	listErrs []error
	callErr  error
	served   string
	stalled  chan error
	asked    []time.Time
	calls    []string
	// holding is the list requests held now.
	holding int
}

func newFakeDaemon(cat *Catalog) *fakeDaemon {
	d := &fakeDaemon{wake: make(chan struct{})}
	d.serve(cat)
	return d
}

// serve has the daemon serve cat's list for you, and its calls.
func (d *fakeDaemon) serve(cat *Catalog) {
	l, _ := cat.List("")
	d.mu.Lock()
	d.cat = cat
	d.mu.Unlock()
	d.set(l.MCPTools)
}

// set has the daemon serve list, releasing a held request.
func (d *fakeDaemon) set(list model.MCPTools) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.list = list
	close(d.wake)
	d.wake = make(chan struct{})
}

// fail has every list request fail with err (nil for none), as for a daemon
// stopped, releasing a held request.
func (d *fakeDaemon) fail(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.listErr = err
	close(d.wake)
	d.wake = make(chan struct{})
}

func (d *fakeDaemon) MCPTools(ctx context.Context, after string) (model.MCPTools, bool, error) {
	d.mu.Lock()
	d.asked = append(d.asked, time.Now())
	list, wake, err := d.list, d.wake, d.listErr
	if len(d.listErrs) > 0 {
		err, d.listErrs = d.listErrs[0], d.listErrs[1:]
	}
	d.mu.Unlock()
	switch {
	case err != nil:
		return model.MCPTools{}, false, err
	case after != list.Fingerprint:
		return list, true, nil
	}
	d.mu.Lock()
	d.holding++
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.holding--
		d.mu.Unlock()
	}()
	t := time.NewTimer(50 * time.Second)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return model.MCPTools{}, false, ctx.Err()
	case <-t.C:
	case <-wake:
	}
	return model.MCPTools{}, false, nil
}

func (d *fakeDaemon) CallMCPTool(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, string, error) {
	d.mu.Lock()
	d.calls = append(d.calls, name+" "+string(args))
	cat, err, served, stalled := d.cat, d.callErr, cmp.Or(d.served, d.list.Fingerprint), d.stalled
	d.mu.Unlock()
	if stalled != nil {
		t := time.NewTimer(time.Minute)
		defer t.Stop()
		select {
		case <-ctx.Done():
		case <-t.C:
		}
		stalled <- ctx.Err()
		return nil, "", cmp.Or(ctx.Err(), io.ErrUnexpectedEOF)
	}
	if err != nil {
		return nil, "", err
	}
	b, err := cat.Call(ctx, "", name, args)
	if errors.Is(err, ErrNoTool) {
		return nil, served, &client.APIError{Status: http.StatusNotFound, Problem: model.Problem{Type: model.ProblemNoTool, Detail: "no such tool"}}
	}
	return b, served, err
}

// asks is how many times the relay asked for the list.
func (d *fakeDaemon) asks() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.asked)
}

// lockedBuffer is a relay's stderr, written from its goroutines.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// relayRun is a relay serving an SDK client at a protocol revision, which
// counts the notices it hears.
type relayRun struct {
	cs *mcp.ClientSession
	// stdin is the relay's stdin, the client's end of it.
	stdin   io.Closer
	stderr  *lockedBuffer
	notices chan struct{}
	done    chan error
}

// startRelay starts a relay over d, falling back to the fixture's reads,
// and a client of it at version ("" for the SDK's newest), both ended as
// the test ends.
func startRelay(t *testing.T, d Daemon, version string) *relayRun {
	t.Helper()
	clientIn, serverOut := io.Pipe()
	serverIn, clientOut := io.Pipe()
	r := &relayRun{stderr: &lockedBuffer{}, notices: make(chan struct{}, 16), done: make(chan error, 1)}
	go func() {
		r.done <- Relay(context.Background(), d, fixture(), Options{Version: "v0.4.0-test", Now: func() time.Time { return now }, Log: r.stderr}, serverIn, serverOut)
		serverOut.Close()
	}()
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "v0"}, &mcp.ClientOptions{
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) { r.notices <- struct{}{} },
	})
	cs, err := c.Connect(t.Context(), &mcp.IOTransport{Reader: clientIn, Writer: clientOut}, &mcp.ClientSessionOptions{ProtocolVersion: version})
	if err != nil {
		t.Fatal(err)
	}
	r.cs, r.stdin = cs, clientOut
	t.Cleanup(func() { r.close(t) })
	return r
}

// close closes the relay's stdin, as a client leaving does, which ends the
// relay without an error, then the client's session, which the relay's
// end has closed.
func (r *relayRun) close(t *testing.T) {
	t.Helper()
	if r.cs == nil {
		return
	}
	if err := r.stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-r.done; err != nil {
		t.Errorf("the relay ended with %v, want nil once its client left", err)
	}
	_ = r.cs.Close() // its connection is gone with the relay
	r.cs = nil
}

// heard is how many notices the client heard since the last ask.
func (r *relayRun) heard() int {
	n := 0
	for {
		select {
		case <-r.notices:
			n++
		default:
			return n
		}
	}
}

// names is the sorted tools the client lists.
func (r *relayRun) names(t *testing.T) []string {
	t.Helper()
	return toolNames(t, r.cs)
}

// pass lets the bubble's clock run d on, everything blocked after it.
func pass(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

// protocols are the revisions a relay's client may speak: the handshake's,
// which hears a notice on its session, and the newest, on its listen
// stream.
var protocols = []string{"2025-06-18", ""}

// A relay serves the daemon's list as attn mcp's own (the golden file),
// with the daemon's instructions, saying its tools change; a call's
// arguments reach the daemon and its answer the client unchanged, a tool's
// error among them, each posted once.
func TestRelayServes(t *testing.T) {
	for _, version := range protocols {
		synctest.Test(t, func(t *testing.T) {
			d := newFakeDaemon(newCatalog(t, fixture(), chiefOf{fixture(), &fakeMemory{}, &fakeProposals{}, &fakeTasks{}}))
			r := startRelay(t, d, version)
			res, err := r.cs.ListTools(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			b, err := json.MarshalIndent(res.Tools, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			golden(t, "tools.golden", string(b)+"\n")
			init := r.cs.InitializeResult()
			caps, err := json.Marshal(init.Capabilities)
			if err != nil || string(caps) != `{"tools":{"listChanged":true}}` || init.Instructions != instructions {
				t.Errorf("capabilities %s (%v), instructions %q", caps, err, init.Instructions)
			}
			checkGolden(t, "board_search", call(t, r.cs, "board", map[string]any{"search": "token"}))
			if res := call(t, r.cs, "agent", map[string]any{"id": "a-00000000ffff"}); !res.IsError || textOfResult(t, res) != "no agent a-00000000ffff" {
				t.Errorf("an unknown agent: %+v", res)
			}
			d.mu.Lock()
			d.callErr = io.ErrUnexpectedEOF
			d.mu.Unlock()
			if res := call(t, r.cs, "status", nil); !res.IsError {
				t.Errorf("a call whose answer was lost: %+v, want the tool's error", res)
			}
			d.mu.Lock()
			calls := slices.Clone(d.calls)
			d.mu.Unlock()
			if want := []string{`board {"search":"token"}`, `agent {"id":"a-00000000ffff"}`, "status {}"}; !slices.Equal(calls, want) {
				t.Errorf("posted %q, want %q, each once", calls, want)
			}
		})
	}
}

// A new list replaces the tools, one notice told on either revision, the
// new tool listed and answering; the same list again, or one whose tools
// are the same, tells nothing; a tool removed is gone after a notice.
func TestRelayReplaces(t *testing.T) {
	defer func(was string) { probeTool = was }(probeTool)
	for _, version := range protocols {
		synctest.Test(t, func(t *testing.T) {
			probeTool = ""
			before := newCatalog(t, fixture(), chiefOf{fixture(), &fakeMemory{}, &fakeProposals{}, &fakeTasks{}})
			probeTool = "relay_probe"
			probed := newCatalog(t, fixture(), chiefOf{fixture(), &fakeMemory{}, &fakeProposals{}, &fakeTasks{}})
			d := newFakeDaemon(before)
			r := startRelay(t, d, version)
			pass(time.Second)

			d.serve(probed)
			pass(2 * time.Second)
			if n := r.heard(); n != 1 {
				t.Fatalf("%d notices for a new tool, want one", n)
			}
			if names := r.names(t); !slices.Contains(names, "relay_probe") || len(names) != len(yourTools)+1 {
				t.Errorf("the tools after the notice: %q", names)
			}
			if got := textOfResult(t, call(t, r.cs, "relay_probe", nil)); got != probeAnswer+"\n" {
				t.Errorf("the new tool answered %q", got)
			}
			if got := r.stderr.String(); got != "attn: attn's tools changed: 1 added, 0 changed, 0 removed\n" {
				t.Errorf("stderr %q", got)
			}

			l, _ := probed.List("")
			d.set(l.MCPTools)
			l.Instructions, l.Fingerprint = "other words", "fp-other-words"
			pass(20 * time.Second)
			d.set(l.MCPTools)
			pass(20 * time.Second)
			if n := r.heard(); n != 0 {
				t.Errorf("%d notices for the same tools, want none", n)
			}

			d.serve(before)
			pass(20 * time.Second)
			if n, names := r.heard(), r.names(t); n != 1 || slices.Contains(names, "relay_probe") {
				t.Errorf("a tool removed: %d notices, the tools %q", n, names)
			}
		})
	}
}

// changedList is l with tool name's description replaced, and a
// fingerprint of its own.
func changedList(t *testing.T, l model.MCPTools, name, description string) model.MCPTools {
	t.Helper()
	tools := slices.Clone(l.Tools)
	for i, raw := range tools {
		var tool mcp.Tool
		if err := json.Unmarshal(raw, &tool); err != nil {
			t.Fatal(err)
		}
		if tool.Name != name {
			continue
		}
		tool.Description = description
		b, err := json.Marshal(&tool)
		if err != nil {
			t.Fatal(err)
		}
		tools[i] = b
	}
	l.Tools, l.Fingerprint = tools, l.Fingerprint+"+"+name+":"+description
	return l
}

// Replacements come one per 10 s at most, the newest list waiting its
// turn; a tool changed counts as changed.
func TestRelayReplacesOnceInTenSeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cat := newCatalog(t, fixture(), chiefOf{fixture(), &fakeMemory{}, &fakeProposals{}, &fakeTasks{}})
		d := newFakeDaemon(cat)
		r := startRelay(t, d, "")
		pass(time.Second)
		base, _ := cat.List("")
		d.set(changedList(t, base.MCPTools, "usage", "first"))
		pass(2 * time.Second)
		d.set(changedList(t, base.MCPTools, "usage", "second"))
		pass(5 * time.Second)
		if n := r.heard(); n != 1 {
			t.Fatalf("%d notices within 8 s of two changes, want one", n)
		}
		pass(5 * time.Second)
		if n := r.heard(); n != 1 {
			t.Fatalf("%d notices 10 s after the first, want the second", n)
		}
		res, err := r.cs.ListTools(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range res.Tools {
			if tool.Name == "usage" && tool.Description != "second" {
				t.Errorf("usage says %q, want the newest list's", tool.Description)
			}
		}
		if got := r.stderr.String(); strings.Count(got, "0 added, 1 changed, 0 removed\n") != 2 {
			t.Errorf("stderr %q", got)
		}
	})
}

// A list that fails its checks is refused whole, with no panic: the tools
// before kept, nothing told, one line on stderr.
func TestRelayRefusesABadList(t *testing.T) {
	tool := func(name, schema string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"name":%q,"inputSchema":%s}`, name, schema))
	}
	many := make([]json.RawMessage, maxTools+1)
	for i := range many {
		many[i] = tool(fmt.Sprintf("tool_%d", i), `{"type":"object"}`)
	}
	for _, c := range []struct {
		name  string
		tools []json.RawMessage
		says  string
	}{
		{"a schema not an object", []json.RawMessage{tool("board", `{"type":"string"}`)}, "input schema"},
		{"no schema", []json.RawMessage{json.RawMessage(`{"name":"board"}`)}, "input schema"},
		{"129 tools", many, "129 tools"},
		{"a bad name", []json.RawMessage{tool("two words", `{"type":"object"}`)}, "name"},
		{"a header", []json.RawMessage{tool("board", `{"type":"object","properties":{"a":{"type":"object","x-mcp-header":""}}}`)}, "header"},
		{"twice", []json.RawMessage{tool("board", `{"type":"object"}`), tool("board", `{"type":"object"}`)}, "two tools"},
		{"not a tool", []json.RawMessage{json.RawMessage(`[]`)}, "isn't MCP's tool"},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := newFakeDaemon(newCatalog(t, fixture(), chiefOf{fixture(), &fakeMemory{}, &fakeProposals{}, &fakeTasks{}}))
				r := startRelay(t, d, "")
				pass(time.Second)
				d.set(model.MCPTools{Relay: 1, Fingerprint: "fp-bad", Tools: c.tools})
				pass(20 * time.Second)
				if n, names := r.heard(), r.names(t); n != 0 || len(names) != len(yourTools) {
					t.Errorf("%d notices, the tools %q; want the ones before, nothing told", n, names)
				}
				if got := r.stderr.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "fail attn mcp's checks") || !strings.Contains(got, c.says) {
					t.Errorf("stderr %q, want one line saying %q", got, c.says)
				}
			})
		})
	}
}

// A call of a tool the daemon's list no longer has is the tool's error in
// words, and has the relay ask for the list at once, even while it waits
// on a daemon away; so does a call served from another list.
func TestRelayStaleCall(t *testing.T) {
	defer func(was string) { probeTool = was }(probeTool)
	synctest.Test(t, func(t *testing.T) {
		probeTool = ""
		before := newCatalog(t, fixture(), chiefOf{fixture(), &fakeMemory{}, &fakeProposals{}, &fakeTasks{}})
		probeTool = "relay_probe"
		probed := newCatalog(t, fixture(), chiefOf{fixture(), &fakeMemory{}, &fakeProposals{}, &fakeTasks{}})
		d := newFakeDaemon(probed)
		r := startRelay(t, d, "")
		pass(time.Second)
		d.fail(fmt.Errorf("get /v1/mcp/tools: %w", client.ErrDaemonUnreachable))
		pass(time.Minute)
		d.mu.Lock()
		d.cat, d.listErr = before, nil
		d.list, _ = func() (model.MCPTools, bool) { l, ok := before.List(""); return l.MCPTools, ok }()
		d.mu.Unlock()
		asked := d.asks()
		res := call(t, r.cs, "relay_probe", nil)
		if !res.IsError || textOfResult(t, res) != errToolsChanged.Error() {
			t.Errorf("a stale tool's call: %+v", res)
		}
		pass(time.Second)
		if d.asks() == asked {
			t.Fatal("the relay waited out its backoff after a stale call")
		}
		pass(time.Second)
		if n, names := r.heard(), r.names(t); n != 1 || slices.Contains(names, "relay_probe") {
			t.Errorf("after the stale call: %d notices, the tools %q", n, names)
		}

		d.fail(fmt.Errorf("get /v1/mcp/tools: %w", client.ErrDaemonUnreachable))
		pass(time.Minute)
		d.mu.Lock()
		d.listErr, d.served = nil, "fp-another"
		d.mu.Unlock()
		asked = d.asks()
		call(t, r.cs, "status", nil)
		pass(time.Second)
		if d.asks() == asked {
			t.Error("a call served from another list asked for nothing")
		}
	})
}

// While the relay holds a request for the list, a call served from another
// list ends it and asks again at once; more such calls ask once a second at
// most, none left over to ask later.
func TestRelayAsksAgainWhileHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newFakeDaemon(newCatalog(t, fixture(), chiefOf{fixture(), &fakeMemory{}, &fakeProposals{}, &fakeTasks{}}))
		r := startRelay(t, d, "")
		pass(time.Second)
		holding := func() int {
			d.mu.Lock()
			defer d.mu.Unlock()
			return d.holding
		}
		if n := holding(); n != 1 {
			t.Fatalf("%d list requests held, want one", n)
		}
		d.mu.Lock()
		d.served = "fp-another"
		d.mu.Unlock()
		asked := d.asks()
		call(t, r.cs, "status", nil)
		synctest.Wait()
		if n := d.asks(); n != asked+1 || holding() != 1 {
			t.Fatalf("asked %d times after the call, %d held; want once at once, held again", n-asked, holding())
		}
		call(t, r.cs, "status", nil)
		call(t, r.cs, "board", nil)
		synctest.Wait()
		if n := d.asks(); n != asked+1 {
			t.Errorf("asked %d times within the second, want once", n-asked)
		}
		pass(time.Second)
		if n := d.asks(); n != asked+2 {
			t.Errorf("asked %d times a second on, want twice", n-asked)
		}
		pass(10 * time.Second)
		if n := d.asks(); n != asked+2 || holding() != 1 {
			t.Errorf("asked %d times 10 s on, %d held; want nothing more", n-asked, holding())
		}
	})
}

// The client's cancel of a call reaches the daemon: the call's context
// there ends, and the client's call returns.
func TestRelayCallCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newFakeDaemon(newCatalog(t, fixture(), chiefOf{fixture(), &fakeMemory{}, &fakeProposals{}, &fakeTasks{}}))
		d.stalled = make(chan error, 1)
		r := startRelay(t, d, "")
		ctx, cancel := context.WithCancel(t.Context())
		returned := make(chan error, 1)
		go func() {
			_, err := r.cs.CallTool(ctx, &mcp.CallToolParams{Name: "sql", Arguments: map[string]any{"statement": "SELECT 1"}})
			returned <- err
		}()
		synctest.Wait()
		select {
		case err := <-d.stalled:
			t.Fatalf("the daemon's call ended before the cancel: %v", err)
		default:
		}
		cancel()
		synctest.Wait()
		select {
		case err := <-d.stalled:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("the daemon's call ended with %v, want context.Canceled", err)
			}
		default:
			t.Fatal("the daemon's call runs on after the client's cancel")
		}
		select {
		case err := <-returned:
			if err == nil {
				t.Error("the cancelled call answered")
			}
		default:
			t.Error("the client's call didn't return after its cancel")
		}
	})
}

// With the daemon away, each call is an error in words, said once on
// stderr; the relay asks after 1 s, doubling to 30 s, and takes the list of
// the daemon that answers, without restarting, its calls answered again.
func TestRelayFollowsTheDaemon(t *testing.T) {
	defer func(was string) { probeTool = was }(probeTool)
	synctest.Test(t, func(t *testing.T) {
		probeTool = ""
		before := newCatalog(t, fixture(), chiefOf{fixture(), &fakeMemory{}, &fakeProposals{}, &fakeTasks{}})
		probeTool = "relay_probe"
		probed := newCatalog(t, fixture(), chiefOf{fixture(), &fakeMemory{}, &fakeProposals{}, &fakeTasks{}})
		d := newFakeDaemon(before)
		r := startRelay(t, d, "")
		pass(time.Second)
		away := fmt.Errorf("dial: %w", client.ErrDaemonUnreachable)
		d.fail(away)
		d.mu.Lock()
		d.callErr = away
		d.mu.Unlock()
		for range 2 {
			if res := call(t, r.cs, "board", nil); !res.IsError || !strings.Contains(textOfResult(t, res), "isn't answering") {
				t.Errorf("a call with the daemon away: %+v", res)
			}
		}
		from := d.asks()
		pass(3 * time.Minute)
		d.mu.Lock()
		var gaps []time.Duration
		for i := from + 1; i < len(d.asked); i++ {
			gaps = append(gaps, d.asked[i].Sub(d.asked[i-1]))
		}
		d.mu.Unlock()
		s := time.Second
		if want := []time.Duration{2 * s, 4 * s, 8 * s, 16 * s, 30 * s, 30 * s, 30 * s, 30 * s}; !slices.Equal(gaps[:len(want)], want) {
			t.Errorf("asked with gaps %v, want doubling from 1 s to 30 s: %v", gaps, want)
		}

		d.mu.Lock()
		d.callErr = nil
		d.mu.Unlock()
		d.fail(nil)
		d.serve(probed)
		pass(30 * time.Second)
		if n, names := r.heard(), r.names(t); n != 1 || !slices.Contains(names, "relay_probe") {
			t.Errorf("the daemon back: %d notices, the tools %q", n, names)
		}
		if res := call(t, r.cs, "board", nil); res.IsError {
			t.Errorf("a call with the daemon back: %+v", res)
		}
		want := "attn: the attn daemon isn't answering; each tool call is an error until it does\n" +
			"attn: attn's tools changed: 1 added, 0 changed, 0 removed\n" +
			"attn: the attn daemon answers again\n"
		if got := r.stderr.String(); got != want {
			t.Errorf("stderr:\n%s\nwant:\n%s", got, want)
		}
	})
}

// A daemon without the tool routes, one that doesn't serve the relay's
// version, or one failing to, gets this attn's own tools served at once,
// which don't change, said once on stderr; so does one that gives no list
// within 10 s, asked again meanwhile where it doesn't answer.
func TestRelayFallsBack(t *testing.T) {
	for _, c := range []struct {
		name  string
		err   error
		stuck bool
		says  string
	}{
		{"no route", &client.APIError{Status: http.StatusNotFound, Problem: model.Problem{Type: "urn:attn:problem:not-found"}}, false, "doesn't serve attn mcp its tools"},
		{"another relay", &client.APIError{Status: http.StatusConflict, Problem: model.Problem{Type: model.ProblemRelayVersion}}, false, "doesn't serve attn mcp its tools"},
		{"a failing daemon", &client.APIError{Status: http.StatusInternalServerError, Problem: model.Problem{Type: "urn:attn:problem:internal"}}, false, "didn't get its tools"},
		{"no answer", fmt.Errorf("get /v1/mcp/tools: %w", client.ErrDaemonUnreachable), false, "didn't get its tools"},
		{"no answer in time", nil, true, "didn't get its tools"},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := newFakeDaemon(newCatalog(t, fixture(), chiefOf{fixture(), &fakeMemory{}, &fakeProposals{}, &fakeTasks{}}))
				d.fail(c.err)
				if c.stuck {
					d.set(model.MCPTools{}) // its fingerprint the relay's none: held
				}
				_, answered := errors.AsType[*client.APIError](c.err)
				start := time.Now()
				r := startRelay(t, d, "")
				asked := d.asks()
				switch waited := time.Since(start); {
				case answered && (waited != 0 || asked != 1):
					t.Errorf("served after %v, asked %d times; want at once, asked once", waited, asked)
				case !answered && waited != firstListWait:
					t.Errorf("served after %v, want the first list's %v", waited, firstListWait)
				case !answered && !c.stuck && asked < 2:
					t.Errorf("asked %d times in %v, want again while it doesn't answer", asked, firstListWait)
				}
				caps, err := json.Marshal(r.cs.InitializeResult().Capabilities)
				if err != nil || string(caps) != `{"tools":{}}` || len(r.names(t)) != len(yourTools) {
					t.Errorf("capabilities %s, %d tools", caps, len(r.names(t)))
				}
				if res := call(t, r.cs, "status", nil); res.IsError {
					t.Errorf("its own status tool: %+v", res)
				}
				if got := r.stderr.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, c.says) || !strings.Contains(got, "serving this attn's own") {
					t.Errorf("stderr %q", got)
				}
				pass(time.Minute)
				if n := d.asks(); n != asked {
					t.Errorf("asked for the list %d times, want only as it started (%d)", n, asked)
				}
			})
		})
	}
}

// A daemon that doesn't answer the relay's first ask (one being replaced)
// is asked again within 10 s: the relay serves its list once it answers,
// saying its tools change, with nothing on stderr.
func TestRelayFirstListAskedAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newFakeDaemon(newCatalog(t, fixture(), chiefOf{fixture(), &fakeMemory{}, &fakeProposals{}, &fakeTasks{}}))
		d.listErrs = []error{fmt.Errorf("get /v1/mcp/tools: %w", client.ErrDaemonUnreachable)}
		start := time.Now()
		r := startRelay(t, d, "")
		if waited := time.Since(start); waited != firstListRetry {
			t.Errorf("served after %v, want one retry's %v", waited, firstListRetry)
		}
		caps, err := json.Marshal(r.cs.InitializeResult().Capabilities)
		if err != nil || string(caps) != `{"tools":{"listChanged":true}}` || len(r.names(t)) != len(yourTools) {
			t.Errorf("capabilities %s, %d tools; want the daemon's, changing", caps, len(r.names(t)))
		}
		if got := r.stderr.String(); got != "" {
			t.Errorf("stderr %q, want nothing", got)
		}
	})
}

// The client closing stdin ends the relay without an error, and its held
// request with it.
func TestRelayEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newFakeDaemon(newCatalog(t, fixture(), chiefOf{fixture(), &fakeMemory{}, &fakeProposals{}, &fakeTasks{}}))
		r := startRelay(t, d, "")
		pass(time.Second)
		holding := func() int {
			d.mu.Lock()
			defer d.mu.Unlock()
			return d.holding
		}
		if n := holding(); n != 1 {
			t.Fatalf("%d list requests held, want one", n)
		}
		r.close(t)
		synctest.Wait()
		if n := holding(); n != 0 {
			t.Errorf("%d list requests held after the relay ended", n)
		}
	})
}
