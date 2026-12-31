package mcpserver

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

// The daemon's tools. As it starts, the daemon builds attn mcp's server for
// each actor, with an in-memory client of its own on it: a list is that
// client's tools/list, computed once, and a call its tools/call. So a call
// answers as attn mcp answered it when the tools ran inside it, through the
// SDK's own checks of arguments and results, whichever attn mcp relays it.

// Chief is the chief of staff's desk, the actor whose attn mcp runs as attn
// mcp --as chief and gets memory's tools beside the reads.
const Chief = "chief"

// taskAgent is the list of every agent the chief started, whichever task it acts
// as (model.TaskActor).
const taskAgent = "task"

// listOwner is whose list actor is served.
func listOwner(actor string) string {
	if id, ok := strings.CutPrefix(actor, model.TaskActor); ok && id != "" {
		return taskAgent
	}
	if actor == taskAgent {
		return "none" // no actor's own name
	}
	return actor
}

// callTimeout bounds a call in the daemon; sql's own 20s fits within it.
const callTimeout = 25 * time.Second

// requestMeta is the _meta key under which a call's request id crosses the
// in-memory session to the tool, whose reads send it (client.WithRequestID).
const requestMeta = "attn/request_id"

// actorMeta is the _meta key under which whom a call acts for crosses it, for the
// one server of every agent the chief started (client.ActingIn).
const actorMeta = "attn/actor"

// ErrNoTool is a call of a tool the actor's list doesn't have.
var ErrNoTool = errors.New("no such tool in its list")

// ChiefReader is how the chief's tools reach attn: the reads, its memory's
// calls, its proposals' and its tasks'.
type ChiefReader interface {
	Reader
	Memory
	Proposals
	Tasks
}

// AgentReader is how the tools of the chief's agents reach attn: the reads, and
// each one's write of its own card.
type AgentReader interface {
	Reader
	OwnCard
}

// Catalog is attn mcp's tools for each actor as the daemon runs them. It
// keeps no state of the relays it serves, and holds no lock while a tool
// runs, whose reads go through the daemon's own API.
type Catalog struct {
	actors map[string]*actorTools
}

// actorTools is one actor's server, reached through its client session,
// and the list it serves.
type actorTools struct {
	session *mcp.ClientSession
	list    List
	// tools are the list's tools, each with its JSON, by name.
	tools []listed
}

type listed struct {
	tool *mcp.Tool
	json json.RawMessage
}

// List is one actor's list as a relay is served it.
type List struct {
	model.MCPTools
	names map[string]bool
}

// Has reports whether the list holds tool name.
func (l List) Has(name string) bool { return l.names[name] }

// NewCatalog builds each actor's server: yours ("") reading through r, the
// chief's through chief, with its memory's, change and task tools, and that of
// the chief's agents through r, with card. o's Log is unused: a failure reaches
// the relay in its answer.
func NewCatalog(ctx context.Context, r AgentReader, chief ChiefReader, o Options) (*Catalog, error) {
	o.Log, o.Memory, o.Proposals, o.Tasks, o.OwnCard = nil, nil, nil, nil, nil
	yours, chiefs, agents := o, o, o
	chiefs.Memory, chiefs.Proposals, chiefs.Tasks = chief, chief, chief
	agents.OwnCard = r
	c := &Catalog{actors: map[string]*actorTools{}}
	for actor, s := range map[string]*mcp.Server{"": New(r, yours), Chief: New(chief, chiefs), taskAgent: New(r, agents)} {
		s.AddReceivingMiddleware(carryMeta)
		a, err := listen(ctx, s, o.Version)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("attn mcp's tools for %q: %w", actor, err), c.Close())
		}
		c.actors[actor] = a
	}
	return c, nil
}

// carryMeta gives a call's handler the request id its _meta carries, and whom it
// acts for, for the tool's requests to send.
func carryMeta(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if call, ok := req.(*mcp.CallToolRequest); ok && call.Params != nil {
			if id, ok := call.Params.Meta[requestMeta].(string); ok && id != "" {
				ctx = client.WithRequestID(ctx, id)
			}
			if actor, ok := call.Params.Meta[actorMeta].(string); ok && actor != "" {
				ctx = client.ActingIn(ctx, actor)
			}
		}
		return next(ctx, method, req)
	}
}

// listen connects an in-memory client to s and lists its tools. Where it
// fails, it closes both ends.
func listen(ctx context.Context, s *mcp.Server, version string) (*actorTools, error) {
	serverEnd, clientEnd := mcp.NewInMemoryTransports()
	ss, err := s.Connect(ctx, serverEnd, nil)
	if err != nil {
		return nil, fmt.Errorf("serve: %w", err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "attn", Version: version}, nil).Connect(ctx, clientEnd, nil)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("connect: %w", err), ss.Close())
	}
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("list: %w", err), cs.Close(), ss.Close())
	}
	a := &actorTools{session: cs, tools: make([]listed, 0, len(res.Tools))}
	for _, t := range res.Tools {
		b, err := json.Marshal(t)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("list %s: %w", t.Name, err), cs.Close(), ss.Close())
		}
		a.tools = append(a.tools, listed{tool: t, json: b})
	}
	slices.SortFunc(a.tools, func(x, y listed) int { return cmp.Compare(x.tool.Name, y.tool.Name) })
	a.list = listOf(cs.InitializeResult().Instructions, a.tools)
	return a, nil
}

// listOf is the list of tools with instructions, and its fingerprint: a
// hash of both, each piece length-prefixed, the tools in name order as their
// JSON gives them.
func listOf(instructions string, tools []listed) List {
	h := sha256.New()
	h.Write([]byte(strconv.Itoa(len(instructions)) + "\x00" + instructions))
	l := List{Relay: model.Relay, Instructions: instructions, Tools: make([]json.RawMessage, 0, len(tools)), names: map[string]bool{}}
	for _, t := range tools {
		h.Write([]byte(strconv.Itoa(len(t.json)) + "\x00"))
		h.Write(t.json)
		l.Tools = append(l.Tools, t.json)
		l.names[t.tool.Name] = true
	}
	l.Fingerprint = hex.EncodeToString(h.Sum(nil))
	return l
}

// List is actor's list without the tools named in without, its fingerprint
// its own; false for an actor the catalog serves none.
func (c *Catalog) List(actor string, without ...string) (List, bool) {
	a, ok := c.actors[listOwner(actor)]
	switch {
	case !ok:
		return List{}, false
	case !slices.ContainsFunc(without, a.list.Has):
		return a.list, true
	}
	kept := slices.DeleteFunc(slices.Clone(a.tools), func(t listed) bool { return slices.Contains(without, t.tool.Name) })
	return listOf(a.list.Instructions, kept), true
}

// Destructive is actor's tools marked destructive, by name: those a client
// asks the person about before each call.
func (c *Catalog) Destructive(actor string) []string {
	a, ok := c.actors[listOwner(actor)]
	if !ok {
		return nil
	}
	var out []string
	for _, t := range a.tools {
		if an := t.tool.Annotations; an != nil && an.DestructiveHint != nil && *an.DestructiveHint {
			out = append(out, t.tool.Name)
		}
	}
	return out
}

// Call calls tool name of actor's list with args, a JSON object, within
// callTimeout, and returns MCP's CallToolResult as JSON: a tool's failure,
// invalid arguments and the cut all a tool's error, as attn mcp has always
// answered them. The tool's reads send the request id ctx carries
// (client.WithRequestID). A tool not in actor's list is ErrNoTool; any
// other error means no answer.
func (c *Catalog) Call(ctx context.Context, actor, name string, args json.RawMessage) (json.RawMessage, error) {
	a, ok := c.actors[listOwner(actor)]
	if !ok || !a.list.Has(name) {
		return nil, ErrNoTool
	}
	cut, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	params := &mcp.CallToolParams{Name: name, Arguments: args}
	params.Meta = mcp.Meta{}
	if id := client.RequestID(ctx); id != "" {
		params.Meta[requestMeta] = id
	}
	if listOwner(actor) == taskAgent {
		params.Meta[actorMeta] = actor
	}
	res, err := a.session.CallTool(cut, params)
	if err != nil && ctx.Err() == nil && errors.Is(cut.Err(), context.DeadlineExceeded) {
		res, err = errorResult(toolError(context.DeadlineExceeded)), nil
	}
	if err != nil {
		return nil, fmt.Errorf("call %s: %w", name, err)
	}
	b, err := json.Marshal(res)
	if err != nil {
		return nil, fmt.Errorf("encode %s's answer: %w", name, err)
	}
	return b, nil
}

// Close ends every actor's session.
func (c *Catalog) Close() error {
	errs := make([]error, 0, len(c.actors))
	for _, a := range c.actors {
		errs = append(errs, a.session.Close())
	}
	return errors.Join(errs...)
}

// errorResult is a tool's error in words, as the SDK makes one.
func errorResult(err error) *mcp.CallToolResult {
	var res mcp.CallToolResult
	res.SetError(err)
	return &res
}
