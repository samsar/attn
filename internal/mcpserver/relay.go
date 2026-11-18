package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

// The relay: attn mcp serving the daemon's tools. It fetches its actor's
// list as it starts and serves each call by asking the daemon, which answers
// it with the code that answers it; a request it holds open tells the relay
// when the daemon's list changes (a new build, most often), and the relay
// replaces what changed, which the SDK announces to the client as
// notifications/tools/list_changed. Every failure leaves the tools it has.

// Daemon is how a relay reaches the daemon: the API client's tool routes,
// for its actor.
type Daemon interface {
	MCPTools(ctx context.Context, after string) (model.MCPTools, bool, error)
	CallMCPTool(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, string, error)
}

const (
	// firstRetry and lastRetry bound the wait before asking a daemon that
	// didn't answer again, doubling from the first; an answer resets it.
	firstRetry = time.Second
	lastRetry  = 30 * time.Second
	// askEvery is the least time between two asks for the list, so a daemon
	// that answers at once never makes a storm.
	askEvery = time.Second
	// replaceEvery is the least time between two replacements: each is a
	// notice the client answers with tools/list.
	replaceEvery = 10 * time.Second
	// maxTools and maxListBytes bound a list the relay takes.
	maxTools     = 128
	maxListBytes = 1 << 20
	// firstListWait bounds the list a relay asks for as it starts, before it
	// answers its client: the daemon, just started or found, answers in
	// milliseconds, and a client gives a server only so long to start.
	firstListWait = 10 * time.Second
	// firstListRetry is how often the relay asks again, as it starts, a
	// daemon that didn't answer: one being replaced answers within a second
	// or two.
	firstListRetry = 250 * time.Millisecond
)

// errAskedAgain ends a list request a call has the relay ask again.
var errAskedAgain = errors.New("asked again")

// errToolsChanged is a call of a tool the daemon's list no longer has.
var errToolsChanged = errors.New("attn's tools changed: ask for the list again")

// errNotServed is a call the daemon running refused for its route.
var errNotServed = errors.New("the attn daemon running doesn't serve attn mcp its tools: it may be another attn's; attn status says which")

// Relay serves the daemon's tools for d's actor on in and out until ctx
// ends or the client closes in, which returns no error. Where the daemon
// gives it no list as it starts (a daemon without the tool routes, one that
// doesn't serve its version or fails to, or none answering within
// firstListWait), it serves this attn's own tools, reading through r, as
// Serve does, and says so on o.Log.
func Relay(ctx context.Context, d Daemon, r Reader, o Options, in io.Reader, out io.Writer) error {
	if o.Log == nil {
		o.Log = io.Discard
	}
	list, err := firstList(ctx, d)
	var tools map[string]listed
	if err == nil {
		tools, err = check(list)
	}
	if err != nil {
		_, _ = fmt.Fprintln(o.Log, fallbackLine(err)) // if stderr fails there's no one left to tell
		return Serve(ctx, r, o, in, out)
	}
	rl := &relay{d: d, log: o.Log, daemon: &daemonLog{w: o.Log}, again: make(chan struct{}, 1), seen: list.Fingerprint, tools: tools}
	rl.server = mcp.NewServer(&mcp.Implementation{Name: "attn", Title: "attn", Version: o.Version}, &mcp.ServerOptions{
		Instructions: list.Instructions,
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{ListChanged: true}},
	})
	for name, t := range tools {
		rl.server.AddTool(t.tool, rl.call(name))
	}
	ctx, cancel := context.WithCancel(ctx)
	var following sync.WaitGroup
	following.Go(func() { rl.follow(ctx) })
	err = rl.server.Run(ctx, &mcp.IOTransport{Reader: io.NopCloser(in), Writer: nopWriteCloser{out}})
	cancel()
	following.Wait()
	return err
}

// firstList is the list the relay asks for as it starts, asked again every
// firstListRetry while the daemon doesn't answer (one being replaced, say),
// up to firstListWait. An answer ends it at once, a refusal among them.
func firstList(ctx context.Context, d Daemon) (model.MCPTools, error) {
	ctx, cancel := context.WithTimeout(ctx, firstListWait)
	defer cancel()
	for {
		list, _, err := d.MCPTools(ctx, "")
		if _, answered := errors.AsType[*client.APIError](err); err == nil || answered || ctx.Err() != nil {
			return list, err
		}
		if !sleep(ctx, firstListRetry, nil) {
			return list, err
		}
	}
}

// fallbackLine says why the relay serves this attn's own tools, naming no
// path.
func fallbackLine(err error) string {
	if notServed(err) {
		return "attn: the attn daemon doesn't serve attn mcp its tools; serving this attn's own, which change only when this session restarts"
	}
	return "attn: attn mcp didn't get its tools from the attn daemon; serving this attn's own, which change only when this session restarts"
}

// notServed reports whether err is the daemon refusing the tool routes
// themselves: none there, no tools for the actor, or not the relay's
// version.
func notServed(err error) bool {
	e, ok := errors.AsType[*client.APIError](err)
	return ok && (e.Status == http.StatusNotFound && e.Problem.Type != model.ProblemNoTool || e.Status == http.StatusConflict)
}

// relay is a running relay. Only follow changes its tools; a call reads
// only seen.
type relay struct {
	d      Daemon
	server *mcp.Server
	log    io.Writer
	daemon *daemonLog
	// tools are those served, each with the JSON it came in; refused is the
	// last list that failed its checks, said once.
	tools   map[string]listed
	refused string

	mu sync.Mutex
	// seen is the fingerprint of the newest list the daemon gave, taken or
	// refused, which the held request names.
	seen string
	// asking ends the list request in flight, nil while none is; again wakes
	// follow between requests. A call finding the daemon serving another
	// list uses whichever is there.
	asking context.CancelFunc
	again  chan struct{}
}

// follow holds the daemon's list request, asking again once it answers,
// and replaces the tools when the list changes, until ctx ends.
func (r *relay) follow(ctx context.Context) {
	var (
		wait            time.Duration
		asked, replaced time.Time
	)
	for {
		if !sleep(ctx, time.Until(asked.Add(askEvery)), nil) {
			return
		}
		asked = time.Now()
		list, changed, err := r.ask(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case errors.Is(err, errAskedAgain):
			continue
		case err != nil:
			wait = min(max(2*wait, firstRetry), lastRetry)
			if !sleep(ctx, wait, r.again) {
				return
			}
			continue
		}
		wait = 0
		if !changed {
			continue
		}
		if !sleep(ctx, time.Until(replaced.Add(replaceEvery)), nil) {
			return
		}
		if r.replace(list) {
			replaced = time.Now()
		}
	}
}

// ask asks the daemon for a list other than the one seen, a request
// askAgain ends, which is then errAskedAgain. Asking answers any call that
// asked before it.
func (r *relay) ask(ctx context.Context) (model.MCPTools, bool, error) {
	asking, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	r.mu.Lock()
	after := r.seen
	r.asking = func() { cancel(errAskedAgain) }
	select {
	case <-r.again:
	default:
	}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.asking = nil
		r.mu.Unlock()
	}()
	list, changed, err := r.d.MCPTools(asking, after)
	if err != nil && ctx.Err() == nil && errors.Is(context.Cause(asking), errAskedAgain) {
		return model.MCPTools{}, false, errAskedAgain
	}
	return list, changed, err
}

// sleep waits for d, or until wake has news; false once ctx ends.
func sleep(ctx context.Context, d time.Duration, wake <-chan struct{}) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
	case <-wake:
	}
	return true
}

// replace takes l: removes the tools it lacks, adds those it brings or
// changes (compared by their JSON), which the SDK announces as one notice,
// and reports whether anything changed. A list that fails its checks is
// refused whole, the tools before kept.
func (r *relay) replace(l model.MCPTools) bool {
	r.mu.Lock()
	r.seen = l.Fingerprint
	r.mu.Unlock()
	tools, err := check(l)
	if err != nil {
		if r.refused != l.Fingerprint {
			r.refused = l.Fingerprint
			r.say(fmt.Sprintf("attn: the attn daemon's tools fail attn mcp's checks (%v); it keeps the tools it has", err))
		}
		return false
	}
	var gone []string
	for name := range r.tools {
		if _, ok := tools[name]; !ok {
			gone = append(gone, name)
		}
	}
	if len(gone) > 0 {
		r.server.RemoveTools(gone...)
	}
	added, changed := 0, 0
	for name, t := range tools {
		was, ok := r.tools[name]
		switch {
		case !ok:
			added++
		case bytes.Equal(was.json, t.json):
			continue
		default:
			changed++
		}
		r.server.AddTool(t.tool, r.call(name))
	}
	r.tools = tools
	if added+changed+len(gone) == 0 {
		return false
	}
	r.say(fmt.Sprintf("attn: attn's tools changed: %d added, %d changed, %d removed", added, changed, len(gone)))
	return true
}

func (r *relay) say(line string) {
	_, _ = fmt.Fprintln(r.log, line) // if stderr fails there's no one left to tell
}

func (r *relay) fingerprint() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.seen
}

// askAgain has follow ask for the list again at once, askEvery after its
// last ask at most: it ends the request held, or wakes follow where it
// waits on a daemon away.
func (r *relay) askAgain() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.asking != nil {
		r.asking()
		return
	}
	select {
	case r.again <- struct{}{}:
	default:
	}
}

// call is tool name's handler: the call's arguments posted to the daemon
// ({} for none), its answer returned unchanged, never retried; the client's
// cancel ends the post. A failure is the tool's error in words.
func (r *relay) call(name string) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.Params.Arguments
		if len(args) == 0 || string(args) == "null" {
			args = json.RawMessage("{}")
		}
		b, served, err := r.d.CallMCPTool(ctx, name, args)
		r.daemon.saw(err)
		if served != "" && served != r.fingerprint() {
			r.askAgain()
		}
		if e, ok := errors.AsType[*client.APIError](err); ok && e.Problem.Type == model.ProblemNoTool {
			r.askAgain()
			return errorResult(errToolsChanged), nil
		}
		switch {
		case notServed(err):
			return errorResult(errNotServed), nil
		case err != nil:
			return errorResult(toolError(err)), nil
		}
		var res mcp.CallToolResult
		if err := json.Unmarshal(b, &res); err != nil {
			return errorResult(fmt.Errorf("the attn daemon's answer isn't one attn mcp can read (%w)", err)), nil
		}
		return &res, nil
	}
}

// check takes l's tools, each decoded with its JSON, by name; it refuses a
// list the SDK would refuse or panic on, or past its bounds: more than
// maxTools, over maxListBytes, two tools of one name, a name MCP doesn't
// take, an input schema not an object of type object, or a parameter
// header annotation.
func check(l model.MCPTools) (map[string]listed, error) {
	if len(l.Tools) > maxTools {
		return nil, fmt.Errorf("%d tools, past %d", len(l.Tools), maxTools)
	}
	size := len(l.Instructions)
	tools := make(map[string]listed, len(l.Tools))
	for _, raw := range l.Tools {
		size += len(raw)
		var t mcp.Tool
		if err := json.Unmarshal(raw, &t); err != nil {
			return nil, errors.New("a tool isn't MCP's tool")
		}
		if err := checkTool(&t, raw); err != nil {
			return nil, err
		}
		if _, twice := tools[t.Name]; twice {
			return nil, errors.New("two tools of one name")
		}
		tools[t.Name] = listed{tool: &t, json: raw}
	}
	if size > maxListBytes {
		return nil, fmt.Errorf("the list is over %d bytes", maxListBytes)
	}
	return tools, nil
}

func checkTool(t *mcp.Tool, raw json.RawMessage) error {
	schema, _ := t.InputSchema.(map[string]any)
	switch {
	case !validName(t.Name):
		return errors.New("a tool's name isn't one MCP takes")
	case schema["type"] != "object":
		return errors.New(`a tool's input schema isn't an object of type "object"`)
	case bytes.Contains(raw, []byte(`"x-mcp-header"`)):
		return errors.New("a tool annotates a parameter as a header")
	}
	return nil
}

// validName reports whether name is a tool's name as MCP takes it: 1 to
// 128 letters, digits, _, - and ..
func validName(name string) bool {
	return name != "" && len(name) <= 128 && !strings.ContainsFunc(name, func(c rune) bool {
		return (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' && c != '-' && c != '.'
	})
}
