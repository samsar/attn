package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/mcpserver"
	"github.com/samsar/attn/internal/version"
)

func newMCPCmd(d deps) *cobra.Command {
	var as string
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Serve attn's read tools to an MCP client, on stdin and stdout",
		Long: `Serve attn to an MCP client (Claude Code, OpenCode, any other) on stdin
and stdout, for the client to start: tools that read the board, the
archived agents, an agent, its events, its background work and its
transcript (prompts and replies, and a line per tool call, never a tool's
output), your usage and attn's status. None of them changes anything.
It starts the attn daemon if none is running as it starts, as every
command does; if the daemon stops later, each tool call is an error
until it answers again. It writes nothing on stdout but the protocol.

Give the client attn's absolute path (command -v attn) as the command,
mcp as its argument. Claude Code, for this project or, with --scope user,
for all of them:
  claude mcp add attn -- /path/to/attn mcp
or for one session:
  claude --mcp-config '{"mcpServers":{"attn":{"command":"/path/to/attn","args":["mcp"]}}}'
OpenCode, an entry under "mcp" in its config (~/.config/opencode/opencode.jsonc):
  "attn": {"type": "local", "command": ["/path/to/attn", "mcp"]}
With ATTN_HOME set, give the client it too (claude mcp add -e ATTN_HOME=…;
OpenCode's "environment"). attn writes no client's config.

The chief of staff's desk (attn chief) runs it as attn mcp --as chief,
which says so with every request: the daemon's log names the chief
beside attn-mcp. It gets the same reads, and its memory's tools beside
them (memory_wake, memory_recall, memory_zoom, memory_note and
memory_forget), which no other attn mcp serves.`,
		Args: func(_ *cobra.Command, _ []string) error {
			if as != "" && as != chiefRef {
				return fmt.Errorf("attn mcp --as takes chief, not %q", as)
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			_, c, err := d.connect(ctx)
			if err != nil {
				return err
			}
			c = c.As("attn-mcp")
			if as != "" {
				c = c.Acting(as)
			}
			o := mcpserver.Options{Version: version.Version, Now: d.now, Log: d.stderr}
			if as == chiefRef {
				o.Memory = c
			}
			return mcpserver.Serve(ctx, c, o, d.stdin, d.stdout)
		},
	}
	cmd.Flags().StringVar(&as, "as", "", "whom it serves, for the daemon's log: chief, for the chief of staff's desk")
	return cmd
}
