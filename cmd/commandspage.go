package cmd

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

// CommandsPage is a page of every command's help, in markdown, for attn
// mcp's docs: each command attn --help lists, hidden ones left out, a
// section each, with its usage, its short and long help, and its flags
// with their defaults as declared. No flag's default comes from the
// environment, so nothing in it is the machine's that makes it.
func CommandsPage() string {
	var b strings.Builder
	b.WriteString("# Commands\n\nEvery command attn has, as its --help says it: a section each, named as you type it.\n")
	writeCommand(&b, newRootCmd(defaultDeps()))
	return b.String()
}

// writeCommand writes c's section, then each of its commands'.
func writeCommand(b *strings.Builder, c *cobra.Command) {
	fmt.Fprintf(b, "\n## %s\n\n%s\n", c.CommandPath(), c.Short)
	writeBlock(b, "", c.UseLine())
	if c.Long != "" {
		writeBlock(b, "", c.Long)
	}
	if flags := c.NonInheritedFlags().FlagUsages(); flags != "" {
		writeBlock(b, "Flags:", flags)
	}
	for _, sub := range c.Commands() {
		if sub.IsAvailableCommand() {
			writeCommand(b, sub)
		}
	}
}

// writeBlock writes text, under label where one is given, in a code fence
// longer than any run of backticks in it, so none of its lines is read as
// markdown: a heading, a link or the fence's end.
func writeBlock(b *strings.Builder, label, text string) {
	fence := "```"
	for strings.Contains(text, fence) {
		fence += "`"
	}
	if label != "" {
		fmt.Fprintf(b, "\n%s\n", label)
	}
	fmt.Fprintf(b, "\n%stext\n%s\n%s\n", fence, strings.TrimRight(text, "\n"), fence)
}
