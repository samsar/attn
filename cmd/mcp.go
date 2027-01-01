package cmd

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/chief"
	"github.com/samsar/attn/internal/mcpserver"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/version"
)

func newMCPCmd(d deps) *cobra.Command {
	var as string
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Serve attn's read tools to an MCP client, on stdin and stdout",
		Long: `Serve attn to an MCP client (Claude Code, OpenCode, Codex, any other) on
stdin and stdout, for the client to start: tools that read the board, the
archived agents, an agent, its events, its background work and its
transcript (prompts and replies, and a line per tool call, never a tool's
output), your usage and attn's status; and tools that explain attn: docs
(attn's own docs, of this build, by section, searched by words), keys
(your keys as they are now, and how to rebind one), doctor (what attn
doctor finds as the daemon runs it, and each host as attn holds it) and
api (the API's operations, from this build's spec). None of them changes
anything.
It starts the attn daemon if none is running as it starts, as every
command does; if the daemon stops later, each tool call is an error
until it answers again. It writes nothing on stdout but the protocol.

The tools are the daemon's: attn mcp relays each call to it, and when a
new build of attn brings other tools, the daemon the next attn command
starts serves them, and attn mcp tells its client within seconds
(notifications/tools/list_changed), the session going on. A daemon that
doesn't serve them, another attn's left running, gets this attn's own
tools served instead, which change only when the session restarts; so
does one that doesn't answer within 10 s as it starts. attn mcp says so
on stderr, and attn status names it once a daemon of another build
hears it.

Give the client attn's absolute path (command -v attn) as the command,
mcp as its argument. Claude Code, for this project or, with --scope user,
for all of them:
  claude mcp add attn -- /path/to/attn mcp
or for one session:
  claude --mcp-config '{"mcpServers":{"attn":{"command":"/path/to/attn","args":["mcp"]}}}'
OpenCode, an entry under "mcp" in its config (~/.config/opencode/opencode.jsonc):
  "attn": {"type": "local", "command": ["/path/to/attn", "mcp"]}
Codex, for every session of yours:
  codex mcp add attn -- /path/to/attn mcp
With ATTN_HOME set, give the client it too (claude mcp add -e ATTN_HOME=…;
OpenCode's "environment"; codex mcp add --env ATTN_HOME=…). attn writes
no client's config.

The chief of staff's desk (attn chief) runs it as attn mcp --as chief,
which says so with every request: the daemon serves it the chief's
tools, and its log names the chief beside attn-mcp. It gets the same
reads, its memory's tools beside them (memory_wake, memory_recall,
memory_note and memory_forget), its change tools (write_card, propose
and proposals) and those of its tasks (tasks, start_task, message_agent,
end_task, leave_alone and tell_person), which no other attn mcp serves.

An agent the chief starts gets one of its own, for its session alone, as
attn mcp --as task:<id>, the task's id: the reads, and card, which writes
the agent's own card and no other.`,
		Args: func(_ *cobra.Command, _ []string) error {
			if id, task := strings.CutPrefix(as, model.TaskActor); as != "" && as != chiefRef && (!task || id == "") {
				return fmt.Errorf("attn mcp --as takes chief or task:<id>, not %q", as)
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
			o := mcpserver.Options{Version: version.Version, Now: d.now, Log: d.stderr, Home: d.getenv("HOME"), Scrub: chief.ScrubRead}
			switch as {
			case "":
			case chiefRef:
				o.Memory, o.Proposals, o.Tasks = c, c, c
			default:
				o.OwnCard = c
			}
			return mcpserver.Relay(ctx, c, c, o, d.stdin, d.stdout)
		},
	}
	cmd.Flags().StringVar(&as, "as", "", "whom it serves, which chooses its tools and names it in the daemon's log: chief, for the chief of staff's desk, or task:<id>, for the agent of that task of its")
	return cmd
}
