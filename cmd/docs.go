package cmd

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/mcpserver"
	"github.com/samsar/attn/internal/version"
)

func newDocsCmd(d deps) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "docs [topic]",
		Short: "Read attn's own docs, as this build has them",
		Long: `Print attn's docs, which this attn carries: the README, the operations and
interface pages, the architecture, security, and every command's help.

With no topic, the pages and their sections. A topic is a page (operations), a
section by its id (operations#hooks), read whole, or words to find, the
sections holding every one first:

  attn docs start at login

It needs no daemon and no network. Agents given attn mcp have the same as its
docs tool. --json answers as that does.`,
		Args: cobra.ArbitraryArgs,
		RunE: func(_ *cobra.Command, args []string) error {
			text, out, err := mcpserver.ReadDocs(strings.Join(args, " "), version.Version)
			if err != nil {
				return err
			}
			if asJSON {
				return printJSON(d.stdout, out)
			}
			_, err = fmt.Fprint(d.stdout, text)
			return err
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "answer in JSON")
	return cmd
}
