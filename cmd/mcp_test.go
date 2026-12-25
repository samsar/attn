package cmd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samsar/attn/internal/api"
	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/node"
)

// rpcClient speaks raw JSON-RPC to attn mcp, one line each way, as an MCP
// client does over stdio.
type rpcClient struct {
	t     *testing.T
	in    io.WriteCloser
	lines *bufio.Scanner
}

func (c rpcClient) send(msg string) {
	c.t.Helper()
	if _, err := io.WriteString(c.in, msg+"\n"); err != nil {
		c.t.Fatal(err)
	}
}

// recv reads the next line attn mcp writes, which must be one JSON-RPC
// message.
func (c rpcClient) recv() map[string]any {
	c.t.Helper()
	if !c.lines.Scan() {
		c.t.Fatalf("stdout ended: %v", c.lines.Err())
	}
	var msg map[string]any
	if err := json.Unmarshal(c.lines.Bytes(), &msg); err != nil || msg["jsonrpc"] != "2.0" {
		c.t.Fatalf("stdout has %q, not a JSON-RPC message (%v)", c.lines.Text(), err)
	}
	return msg
}

// call sends a request and returns its response.
func (c rpcClient) call(id int, method, params string) map[string]any {
	c.t.Helper()
	c.send(`{"jsonrpc":"2.0","id":` + strconv.Itoa(id) + `,"method":"` + method + `","params":` + params + `}`)
	msg := c.recv()
	if got, ok := msg["id"].(float64); !ok || int(got) != id {
		c.t.Fatalf("answer %v to request %d", msg, id)
	}
	return msg
}

// requestLog captures the API's debug log as it serves.
type requestLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *requestLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// requests lists each request's client, method and route, in order.
func (l *requestLog) requests(t *testing.T) []string {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var got []string
	for line := range strings.SplitSeq(strings.TrimSpace(l.buf.String()), "\n") {
		var rec struct{ Msg, Client, Method, Route string }
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		if rec.Msg == "request" {
			got = append(got, rec.Client+" "+rec.Method+" "+rec.Route)
		}
	}
	return got
}

// attn mcp over stdio with a client at the handshake revision: the
// handshake, saying its tools change, the tool list, a tool answer from the
// daemon, an unknown agent as a tool error, a malformed request and an
// unknown tool as protocol errors, nothing but JSON-RPC on stdout, and a
// clean exit when stdin closes. It relays: it asks the daemon for its tools
// and holds a request for their next change, and posts each call, beneath
// which the daemon's own requests are reads, each named as attn-mcp's.
func TestMCP(t *testing.T) {
	var log requestLog
	n := apitest.NewNode(node.Snapshot{Runs: boardRuns(), Health: healthy})
	s := apitest.Start(t, n, apitest.Options{Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow }, API: func(o *api.Options) {
		o.Log = slog.New(slog.NewJSONHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}})
	t.Setenv("ATTN_HOME", s.Home)
	c := &testCLI{t: t}
	d := c.deps()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	d.stdin, d.stdout = inR, outW
	done := make(chan int, 1)
	go func() {
		done <- run(t.Context(), newRootCmd(d), []string{"mcp"}, outW, &c.stderr)
		outW.Close()
	}()
	rpc := rpcClient{t: t, in: inW, lines: bufio.NewScanner(outR)}
	rpc.lines.Buffer(nil, 1<<20)

	init := rpc.call(1, "initialize", `{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"raw","version":"0"}}`)
	result, _ := init["result"].(map[string]any)
	if info, _ := result["serverInfo"].(map[string]any); result["protocolVersion"] != "2025-06-18" || info["name"] != "attn" {
		t.Fatalf("initialize: %v", init)
	}
	if caps, err := json.Marshal(result["capabilities"]); err != nil || string(caps) != `{"tools":{"listChanged":true}}` {
		t.Errorf("capabilities %s (%v), want tools that change", caps, err)
	}
	rpc.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)

	list := rpc.call(2, "tools/list", `{}`)
	if tools, _ := list["result"].(map[string]any)["tools"].([]any); len(tools) != 20 {
		t.Errorf("tools/list: %v", list)
	}

	board := rpc.call(3, "tools/call", `{"name":"board","arguments":{}}`)
	answer, _ := board["result"].(map[string]any)
	text, err := json.Marshal(answer["content"])
	if err != nil {
		t.Fatal(err)
	}
	columns, _ := answer["structuredContent"].(map[string]any)["columns"].([]any)
	if isError, _ := answer["isError"].(bool); isError || len(columns) != 4 || !strings.Contains(string(text), "fix token refresh race") {
		t.Errorf("board: %v", board)
	}

	unknown := rpc.call(4, "tools/call", `{"name":"agent","arguments":{"id":"a-00000000ffff"}}`)
	if isError, _ := unknown["result"].(map[string]any)["isError"].(bool); !isError {
		t.Errorf("an unknown agent: %v, want the tool's error", unknown)
	}
	for id, params := range map[int]string{5: `{"name":"park","arguments":{"id":"a-00000000ffff"}}`, 6: `{"arguments":{}}`} {
		msg := rpc.call(id, "tools/call", params)
		if e, _ := msg["error"].(map[string]any); e["code"] != float64(-32602) {
			t.Errorf("tools/call %s: %v, want the protocol's invalid params", params, msg)
		}
	}

	inW.Close()
	select {
	case code := <-done:
		if code != 0 || c.stderr.Len() != 0 {
			t.Errorf("exit %d, stderr %q once stdin closed; want 0 and nothing", code, c.stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("attn mcp still runs 10 s after stdin closed")
	}
	if rpc.lines.Scan() {
		t.Errorf("stdout has more: %q", rpc.lines.Text())
	}
	if c.ensured != 1 {
		t.Errorf("ensured the daemon %d times, want once, as it starts", c.ensured)
	}
	const asked = "attn-mcp GET /v1/mcp/tools"
	got := log.requests(t)
	if lists := slices.DeleteFunc(slices.Clone(got), func(r string) bool { return r != asked }); len(lists) != 2 {
		t.Errorf("the daemon was asked for the tools %d times, want twice: as attn mcp started, then held", len(lists))
	}
	want := []string{
		"attn-mcp POST /v1/mcp/tools/{name}", "attn-mcp GET /v1/views/{name}", "attn-mcp GET /v1/status",
		"attn-mcp POST /v1/mcp/tools/{name}", "attn-mcp GET /v1/agents/{id}",
	}
	if calls := slices.DeleteFunc(got, func(r string) bool { return r == asked }); !slices.Equal(calls, want) {
		t.Errorf("the daemon served %q, want %q", calls, want)
	}
}

// attn mcp starts and fails like any command: a daemon that won't start
// is its error on stderr, and stdout stays empty.
func TestMCPWithoutADaemon(t *testing.T) {
	t.Setenv("ATTN_HOME", t.TempDir())
	c := &testCLI{t: t}
	d := c.deps()
	d.ensureDaemon = func(context.Context, home.Home) (daemon.Upgrade, error) {
		return daemon.Upgrade{}, errors.New("start the daemon: claude not found")
	}
	if code := run(t.Context(), newRootCmd(d), []string{"mcp"}, &c.stdout, &c.stderr); code != exitFailure || c.stdout.Len() != 0 ||
		!strings.HasPrefix(c.stderr.String(), "attn: start the daemon: ") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, c.stdout.String(), c.stderr.String())
	}
}

// The help says how to give attn to each client it names.
func TestMCPHelpNamesEachClient(t *testing.T) {
	c := &testCLI{t: t}
	if code := c.run("mcp", "--help"); code != 0 {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
	for _, says := range []string{"claude mcp add attn -- /path/to/attn mcp\n", `"attn": {"type": "local", "command": ["/path/to/attn", "mcp"]}`, "codex mcp add attn -- /path/to/attn mcp\n"} {
		if !strings.Contains(c.stdout.String(), says) {
			t.Errorf("no %q in:\n%s", says, c.stdout.String())
		}
	}
}
