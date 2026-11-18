//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// probe is the tool a test build of attn adds to every list.
const probe = "relay_probe"

// TestRelay has attn mcp relay the daemon's tools end to end: the SDK's
// clients, at the handshake's revision and at the newest, each start attn
// mcp --as chief, which starts the daemon. attn is built again with a probe
// tool and the next command replaces the daemon, as TestUpgrade does: each
// client hears one notice within 15 s and lists the probe, which answers,
// from the same attn mcp. Built again without it: a notice, and it's gone.
// Built again with the same tools: no notice. attn status names no attn
// mcp, a relay being never behind, and each says on stderr what changed.
func TestRelay(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	launchctl, _ := fakeLaunchctl(t)
	bin := filepath.Join(t.TempDir(), "bin", "attn")
	buildProbed(t, bin, "e2e-old", launchctl, "")
	h := shortHome(t)
	stopDaemonAtEnd(t, h)
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+t.TempDir(),
		"ATTN_CLAUDE_BIN="+self,
		"ATTN_LOG_LEVEL=debug",
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, nil),
		"GORACE=atexit_sleep_ms=0",
	)
	clients := []*relayClient{startRelayClient(t, bin, env, "2025-06-18"), startRelayClient(t, bin, env, "")}
	pids := make([]int, 0, len(clients))
	for _, c := range clients {
		if slices.Contains(c.names(t), probe) {
			t.Fatalf("a probe before attn was built with one")
		}
		pids = append(pids, c.cmd.Process.Pid)
	}

	buildProbed(t, bin, "e2e-probe", launchctl, probe)
	replaceDaemon(t, bin, env)
	for i, c := range clients {
		c.notice(t, "the probe's build")
		if !slices.Contains(c.names(t), probe) {
			t.Errorf("client %d: no probe after the notice: %q", i, c.names(t))
		}
		if got := c.text(t, probe); !strings.Contains(got, "the probe answered") {
			t.Errorf("client %d: the probe answered %q", i, got)
		}
		if c.cmd.Process.Pid != pids[i] || c.cmd.ProcessState != nil {
			t.Errorf("client %d: attn mcp is pid %d, was %d (ended %v)", i, c.cmd.Process.Pid, pids[i], c.cmd.ProcessState)
		}
	}

	buildProbed(t, bin, "e2e-plain", launchctl, "")
	replaceDaemon(t, bin, env)
	for i, c := range clients {
		c.notice(t, "the build without the probe")
		if slices.Contains(c.names(t), probe) {
			t.Errorf("client %d: the probe still listed", i)
		}
	}
	replaced := time.Now()

	buildProbed(t, bin, "e2e-same", launchctl, "")
	logged := logSize(t, h.DaemonLog())
	replaceDaemon(t, bin, env)
	waitUntil(t, "each attn mcp asking the new daemon for its tools", func() bool {
		b, err := os.ReadFile(h.DaemonLog())
		return err == nil && int64(len(b)) > logged && bytes.Count(b[logged:], []byte(`"route":"/v1/mcp/tools"`)) >= len(clients)
	})
	// A list that changed would be taken at once, or 10 s after the last.
	quiet := max(time.Until(replaced.Add(11*time.Second)), 2*time.Second)
	for i, c := range clients {
		if c.heard(quiet) {
			t.Errorf("client %d: a notice for a build of the same tools", i)
		}
		quiet = 0
	}
	if out, code := attn(t, bin, env, "status"); code != 0 || strings.Contains(out, "attn mcp") {
		t.Errorf("attn status, two relays of older builds asking: exit %d\n%s", code, out)
	}

	want := "attn: attn's tools changed: 1 added, 0 changed, 0 removed\nattn: attn's tools changed: 0 added, 0 changed, 1 removed\n"
	for i, c := range clients {
		c.close(t)
		if got := c.stderr.String(); !strings.HasSuffix(got, want) || strings.Contains(got, "isn't answering") {
			t.Errorf("client %d's stderr:\n%s\nwant it to end:\n%s", i, got, want)
		}
	}
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, nil)
}

// buildProbed builds attn at path as make build does, with version, the
// given launchctl and, unless "", the probe tool tool.
func buildProbed(t *testing.T, path, version, launchctl, tool string) {
	t.Helper()
	ldflags := "-X github.com/samsar/attn/internal/version.Version=" + version + " -X github.com/samsar/attn/cmd.launchctl=" + launchctl
	if tool != "" {
		ldflags += " -X github.com/samsar/attn/internal/mcpserver.probeTool=" + tool
	}
	build(t, path, ldflags)
}

// replaceDaemon runs the next command, which replaces the daemon with the
// new build.
func replaceDaemon(t *testing.T, bin string, env []string) {
	t.Helper()
	if out, code := attn(t, bin, env, "agents", "--plain"); code != 0 || !strings.Contains(out, "replaced the daemon") {
		t.Fatalf("after the build: exit %d\n%s", code, out)
	}
}

func logSize(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}

// lockedBuffer is a process's stderr, written as it runs.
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

// relayClient is an SDK client of attn mcp --as chief at a protocol
// revision, counting the notices it hears.
type relayClient struct {
	cmd     *exec.Cmd
	cs      *mcp.ClientSession
	stderr  *lockedBuffer
	notices chan struct{}
}

// startRelayClient starts attn mcp --as chief from bin under a client at
// version ("" for the SDK's newest), closed as the test ends.
func startRelayClient(t *testing.T, bin string, env []string, version string) *relayClient {
	t.Helper()
	c := &relayClient{cmd: exec.CommandContext(t.Context(), bin, "mcp", "--as", "chief"), stderr: &lockedBuffer{}, notices: make(chan struct{}, 16)}
	c.cmd.Env, c.cmd.Stderr = env, c.stderr
	client := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "v0"}, &mcp.ClientOptions{
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) { c.notices <- struct{}{} },
	})
	cs, err := client.Connect(t.Context(), &mcp.CommandTransport{Command: c.cmd}, &mcp.ClientSessionOptions{ProtocolVersion: version})
	if err != nil {
		t.Fatalf("connect: %v\n%s", err, c.stderr)
	}
	c.cs = cs
	t.Cleanup(func() { c.close(t) })
	return c
}

// notice waits up to 15 s for one notice.
func (c *relayClient) notice(t *testing.T, what string) {
	t.Helper()
	select {
	case <-c.notices:
	case <-time.After(15 * time.Second):
		t.Fatalf("no notice within 15 s of %s", what)
	}
}

// heard reports whether a notice comes within d.
func (c *relayClient) heard(d time.Duration) bool {
	select {
	case <-c.notices:
		return true
	case <-time.After(d):
		return false
	}
}

func (c *relayClient) names(t *testing.T) []string {
	t.Helper()
	res, err := c.cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(res.Tools))
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	return names
}

// text is tool's answer, which must not be an error.
func (c *relayClient) text(t *testing.T, tool string) string {
	t.Helper()
	res, err := c.cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: map[string]any{}})
	if err != nil || res.IsError || len(res.Content) != 1 {
		t.Fatalf("%s: %+v, %v", tool, res, err)
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("%s answered %T", tool, res.Content[0])
	}
	return text.Text
}

// close ends the session, which ends attn mcp.
func (c *relayClient) close(t *testing.T) {
	t.Helper()
	if c.cs == nil {
		return
	}
	if err := c.cs.Close(); err != nil {
		t.Errorf("attn mcp's end: %v\n%s", err, c.stderr)
	}
	c.cs = nil
}
