package cmd

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/chief"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
)

func newInstructionsCmd(d deps) *cobra.Command {
	var undo bool
	cmd := &cobra.Command{
		Use:   "instructions",
		Short: "Show the chief's own instructions, or take back the last change",
		Long: `Show your part of the chief of staff's instructions: the file
$ATTN_HOME/chief/prompt.local.md, which comes after attn's own part. You may
edit it at any time. attn writes it only where you accept a change that the
chief proposes, and keeps each version. --undo puts the version before the
last back. The desk goes by them from its next safe point.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			h, err := home.Resolve()
			if err != nil {
				return err
			}
			_, c, err := d.connect(cmd.Context())
			if err != nil {
				return err
			}
			ch, err := c.Chief(cmd.Context())
			if err != nil {
				return err
			}
			if undo {
				if ch.Instructions == nil {
					fmt.Fprintln(d.stdout, "attn: the chief's instructions were never changed, so there is nothing to take back.")
					return nil
				}
				if ch, err = c.UndoInstructions(cmd.Context(), ch.Instructions.Now.Version); err != nil {
					return err
				}
				fmt.Fprintln(d.stdout, "attn: the version before is back.")
			}
			text, err := chief.ReadInstructions(h.Chief())
			if err != nil {
				return err
			}
			if text = strings.TrimSpace(text); text == "" {
				text = "(nothing in them)"
			}
			fmt.Fprintln(d.stdout, text)
			if in := ch.Instructions; in != nil {
				fmt.Fprintf(d.stdout, "\n%s\n", versionWords(in.Now))
				if in.Before != nil {
					fmt.Fprintln(d.stdout, versionWords(*in.Before))
				}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&undo, "undo", false, "put the version before the last change back")
	return cmd
}

// versionWords is v on a line: who wrote it, when and why, and how its tasks went.
func versionWords(v model.InstructionsVersion) string {
	by, since := "yours", "from the start"
	if v.By == model.AuthorChief {
		by = "the chief's, accepted"
	}
	if !v.At.IsZero() {
		since = v.At.Local().Format("2006-01-02 15:04")
	}
	line := fmt.Sprintf("version %d, %s, %s: %d tasks ended, %d needed you, %d dropped", v.Version, by, since, v.Tasks, v.Needed, v.Dropped)
	if v.Why != "" {
		line += " (" + v.Why + ")"
	}
	return line
}
