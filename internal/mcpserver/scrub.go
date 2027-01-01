package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samsar/attn/internal/model"
)

// ownWords are the tools whose answers hold attn's words and the person's
// settings, none of what an agent wrote or read. An example in the docs may look
// like a secret.
var ownWords = []string{"docs", "keys", "doctor", "api"}

// scrubAnswers takes the secrets scrub knows out of every answer but ownWords'. The
// chief reads all agents and searches the web, so what it reads could leave in the
// words of a search. A secret written in a way scrub doesn't know passes.
func scrubAnswers(scrub func(string) (string, int)) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			res, err := next(ctx, method, req)
			call, isCall := req.(*mcp.CallToolRequest)
			answer, answers := res.(*mcp.CallToolResult)
			if err != nil || !isCall || !answers || answer == nil || slices.Contains(ownWords, call.Params.Name) {
				return res, err
			}
			for _, c := range answer.Content {
				if text, ok := c.(*mcp.TextContent); ok {
					text.Text, _ = scrub(text.Text)
				}
			}
			if answer.StructuredContent != nil {
				if answer.StructuredContent, err = scrubValue(answer.StructuredContent, scrub); err != nil {
					return nil, fmt.Errorf("take the secrets out of %s's answer: %w", call.Params.Name, err)
				}
			}
			return answer, nil
		}
	}
}

// scrubRecords scrubs a transcript's records whole, before a budget cuts the start
// off one: a key without its first line, or a token without its prefix, is not known
// for one.
func scrubRecords(records []model.Record, scrub func(string) (string, int)) {
	for i, r := range records {
		records[i].Text, _ = scrub(r.Text)
		if r.Tool != nil {
			call := *r.Tool
			call.Input, _ = scrub(call.Input)
			records[i].Tool = &call
		}
	}
}

// scrubValue is v, a JSON value, with each of its strings scrubbed.
func scrubValue(v any, scrub func(string) (string, int)) (json.RawMessage, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var tree any
	if err := d.Decode(&tree); err != nil {
		return nil, err
	}
	return json.Marshal(scrubTree(tree, scrub))
}

func scrubTree(v any, scrub func(string) (string, int)) any {
	switch v := v.(type) {
	case string:
		s, _ := scrub(v)
		return s
	case []any:
		for i := range v {
			v[i] = scrubTree(v[i], scrub)
		}
	case map[string]any:
		for k := range v {
			v[k] = scrubTree(v[k], scrub)
		}
	}
	return v
}
