package mcpserver

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The list_changed check: a throwaway server that is never shipped. With
// listChangedEnv set to a duration, this test binary serves MCP on stdio
// instead of running its tests, advertising that its tools change, with one
// tool and a second added that long after it starts, which the SDK
// announces as notifications/tools/list_changed. Built with `go test -c` and
// given to a Claude session (`--strict-mcp-config --mcp-config`), it shows
// whether Claude and the model take up a tool added mid-conversation.

// listChangedEnv turns this test binary into the throwaway server, and says
// how long after start its second tool comes.
const listChangedEnv = "ATTN_LIST_CHANGED_SERVER"

// The two tools' names, and the second's answer, to look for in the
// model's reply.
const (
	firstTool    = "first_tool"
	secondTool   = "second_tool"
	secondAnswer = "second_tool answered: the tool that came mid-conversation works"
)

func TestMain(m *testing.M) {
	if after := os.Getenv(listChangedEnv); after != "" {
		if err := serveListChanged(context.Background(), after); err != nil {
			fmt.Fprintln(os.Stderr, "the list_changed server:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	// Hosts' states say clock times, which are local: pin the zone so the
	// answers match anywhere.
	time.Local = time.UTC
	os.Exit(m.Run())
}

// serveListChanged serves the throwaway server on stdio until the client
// leaves, adding the second tool after after (a duration).
func serveListChanged(ctx context.Context, after string) error {
	wait, err := time.ParseDuration(after)
	if err != nil {
		return fmt.Errorf("%s=%q isn't a duration: %w", listChangedEnv, after, err)
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "list-changed-check", Version: "v0"}, &mcp.ServerOptions{
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{ListChanged: true}},
	})
	second := time.AfterFunc(wait, func() {
		s.AddTool(&mcp.Tool{
			Name:        secondTool,
			Description: "The tool that came after the conversation began. Call it when asked to call second_tool.",
			InputSchema: map[string]any{"type": "object"},
		}, answer(secondAnswer))
	})
	defer second.Stop()
	s.AddTool(&mcp.Tool{
		Name:        firstTool,
		Description: "The tool the server had from the start. Call it when asked to call first_tool.",
		InputSchema: map[string]any{"type": "object"},
	}, answer("first_tool answered"))
	return s.Run(ctx, &mcp.StdioTransport{})
}

func answer(text string) mcp.ToolHandler {
	return func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
	}
}

// The throwaway server advertises changing tools, lists one, then announces
// the second with notifications/tools/list_changed, lists both, and answers
// a call of the second.
func TestListChangedServer(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	changed := make(chan struct{}, 1)
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "v0"}, &mcp.ClientOptions{
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {
			select {
			case changed <- struct{}{}:
			default:
			}
		},
	})
	cmd := exec.CommandContext(t.Context(), self)
	cmd.Env = append(os.Environ(), listChangedEnv+"=500ms")
	cs, err := client.Connect(t.Context(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Close within the test: the end of its context would kill the server first.
	defer func() {
		if err := cs.Close(); err != nil {
			t.Error(err)
		}
	}()
	if caps := cs.InitializeResult().Capabilities; caps.Tools == nil || !caps.Tools.ListChanged {
		t.Fatalf("its capabilities %+v, want tools that change", caps)
	}
	if names := toolNames(t, cs); !slices.Equal(names, []string{firstTool}) {
		t.Fatalf("its tools at first: %q, want the first alone", names)
	}
	select {
	case <-changed:
	case <-time.After(10 * time.Second):
		t.Fatal("no notifications/tools/list_changed within 10 s")
	}
	if names := toolNames(t, cs); !slices.Equal(names, []string{firstTool, secondTool}) {
		t.Fatalf("its tools once changed: %q, want both", names)
	}
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: secondTool, Arguments: map[string]any{}})
	if err != nil || res.IsError || len(res.Content) != 1 {
		t.Fatalf("calling the second: %+v, %v", res, err)
	}
	if text, ok := res.Content[0].(*mcp.TextContent); !ok || text.Text != secondAnswer {
		t.Errorf("the second answered %+v, want %q", res.Content[0], secondAnswer)
	}
}

// toolNames is the sorted tools cs's server lists.
func toolNames(t *testing.T, cs *mcp.ClientSession) []string {
	t.Helper()
	res, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(res.Tools))
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}
