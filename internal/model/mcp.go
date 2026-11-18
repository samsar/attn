package model

import "encoding/json"

// attn mcp relays its tools: the daemon defines and runs them for each
// actor, and attn mcp fetches its actor's list, serves each call by asking
// the daemon, and replaces its tools when the daemon's list changes.

const (
	// Relay is the version of the routes a relay speaks, which it sends in
	// RelayHeader with each request: MCP's own Tool and CallToolResult, so a
	// later daemon serves an earlier relay until it says it doesn't (409
	// ProblemRelayVersion).
	Relay       = 1
	RelayHeader = "X-Attn-Relay"
	// ToolsHeader is the fingerprint of the list a call was served from, so
	// a relay holding another list fetches it.
	ToolsHeader = "X-Attn-Tools"
)

// Problems the tool routes answer, which a relay branches on.
const (
	// ProblemNoTool: the actor's list has no such tool (404).
	ProblemNoTool = "urn:attn:problem:no-tool"
	// ProblemNoActor: the daemon serves no tools to that actor (404).
	ProblemNoActor = "urn:attn:problem:no-actor"
	// ProblemRelayVersion: the daemon doesn't serve that relay's version, or
	// the request named none (409).
	ProblemRelayVersion = "urn:attn:problem:relay-version"
)

// MCPTools is one actor's tools as the daemon serves them to a relay: its
// instructions, which a client reads once, as it starts; its tools, each as
// MCP's tools/list gives it, by name; and the fingerprint of both.
type MCPTools struct {
	Relay        int               `json:"relay"`
	Fingerprint  string            `json:"fingerprint"`
	Instructions string            `json:"instructions"`
	Tools        []json.RawMessage `json:"tools"`
}
