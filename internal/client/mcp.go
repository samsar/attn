package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/samsar/attn/internal/model"
)

const (
	// mcpListTimeout bounds asking for attn mcp's tools: the daemon holds the
	// request up to 50s while its list is the one the client has.
	mcpListTimeout = 60 * time.Second
	// mcpCallTimeout bounds a tool's call: the daemon's own 25s, and a margin.
	mcpCallTimeout = 30 * time.Second
)

// MCPTools is attn mcp's tools for the client's actor, as a relay serves
// them. With after, the fingerprint of the list the relay has, the daemon
// holds the request while its list is that one, up to 50s, and false means
// it still was.
func (c *Client) MCPTools(ctx context.Context, after string) (model.MCPTools, bool, error) {
	path := "/v1/mcp/tools"
	if after != "" {
		path += "?" + url.Values{"after": {after}}.Encode()
	}
	ctx, cancel := context.WithTimeout(ctx, mcpListTimeout)
	defer cancel()
	resp, err := c.do(ctx, c.held, http.MethodGet, path, nil, relayHeader())
	if err != nil {
		return model.MCPTools{}, false, err
	}
	defer closeBody(resp)
	if resp.StatusCode == http.StatusNoContent {
		return model.MCPTools{}, false, nil
	}
	var l model.MCPTools
	if err := decodeAnswer(resp, path, &l); err != nil {
		return model.MCPTools{}, false, err
	}
	return l, true, nil
}

// CallMCPTool calls tool name for the client's actor with args, a JSON
// object, and returns MCP's CallToolResult as the daemon answered it (a
// tool's own error among them), with the fingerprint of the list it was
// served from. It is never retried: a call may have acted.
func (c *Client) CallMCPTool(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, string, error) {
	path := "/v1/mcp/tools/" + url.PathEscape(name)
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	ctx, cancel := context.WithTimeout(ctx, mcpCallTimeout)
	defer cancel()
	header := relayHeader()
	header.Set("Content-Type", "application/json")
	resp, err := c.do(ctx, c.held, http.MethodPost, path, args, header)
	if err != nil {
		return nil, "", err
	}
	defer closeBody(resp)
	b, err := readAnswer(resp, path)
	if err != nil {
		return nil, "", err
	}
	if !json.Valid(b) {
		return nil, "", fmt.Errorf("decode %s: not JSON", path)
	}
	return b, resp.Header.Get(model.ToolsHeader), nil
}

// relayHeader names the relay version a client of the tool routes speaks.
func relayHeader() http.Header {
	return http.Header{model.RelayHeader: {strconv.Itoa(model.Relay)}}
}
