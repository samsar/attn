// Command gen writes the pages attn mcp's docs serve into
// internal/docs/pages: the public pages, copied by name from their
// sources, and the page of every command's help, from the command tree.
// make docs runs it from the repository's root.
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/samsar/attn/cmd"
	"github.com/samsar/attn/internal/docs"
)

func main() {
	if err := run("."); err != nil {
		fmt.Fprintln(os.Stderr, "docs:", err)
		os.Exit(1)
	}
}

// run writes the pages of the tree at root.
func run(root string) error {
	for _, s := range docs.Sources {
		b, err := os.ReadFile(s.In(root))
		if err != nil {
			return err
		}
		if err := write(root, s.Page, b); err != nil {
			return err
		}
	}
	return write(root, docs.Commands, []byte(cmd.CommandsPage()))
}

// write writes page name's file, as the repository's other files are.
func write(root, name string, b []byte) error {
	path := filepath.Join(root, docs.Dir, name+".md")
	if err := os.WriteFile(path, b, 0o644); err != nil { //nolint:gosec // G306: a page in the repository, which anyone reading it may read
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
