package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/texteditor"
	"github.com/samsar/attn/internal/textutil"
)

// maxAboutCells bounds ABOUT in the library's table, whose last column it is.
const maxAboutCells = 72

// maxAdded bounds what attn library add reads of its input. It is past what the
// daemon takes of a file, so that the daemon is what refuses one too long.
const maxAdded = 1 << 20

func newLibraryCmd(d deps) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "library",
		Short: "Your rules, workflows and notes, as files",
		Long: `The library is one place for how you want work done: rules for every task,
workflows for one kind of task, and notes on why. Each is a markdown file in
~/.attn/library's rules, workflows or notes folder: change them there as you
like, and attn reads them as they are. The board shows them on 7.

An item's title is its file's first heading. They are plain text: keep
passwords, keys and tokens out of them.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(newLibraryListCmd(d), newLibraryShowCmd(d), newLibraryAddCmd(d), newLibraryEditCmd(d), newLibraryRemoveCmd(d))
	return cmd
}

func newLibraryListCmd(d deps) *cobra.Command {
	var (
		asJSON bool
		search string
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List what is in the library",
		Long: `List what is in the library: the rules, then the workflows, then the notes,
each by title. A file attn doesn't read is listed with the reason.

--search keeps those that hold each of its words, in any case. --json prints
them as the API serves them.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := d.libraryClient(cmd.Context())
			if err != nil {
				return err
			}
			l, err := c.Library(cmd.Context(), search)
			if err != nil {
				return whyNoLibrary(err)
			}
			if asJSON {
				return printJSON(d.stdout, l)
			}
			return printLibrary(d.stdout, l, d.now())
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the library as JSON")
	cmd.Flags().StringVar(&search, "search", "", "only those that hold each of these words")
	return cmd
}

func newLibraryShowCmd(d deps) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "show <kind> <name>",
		Short: "Print one item",
		Long: `Print one item's text, as its file has it. The kind is rule, workflow or note.

--json prints it with its title, its file and its version, as the API serves
it.`,
		Example: `  attn library show rule scope`,
		Args:    libraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := d.libraryClient(cmd.Context())
			if err != nil {
				return err
			}
			it, err := c.LibraryItem(cmd.Context(), args[0], args[1])
			switch {
			case err != nil:
				return err
			case asJSON:
				return printJSON(d.stdout, it)
			}
			text := it.Text
			if d.toTerminal() {
				text, _ = textutil.Text(text, 0)
			}
			if !strings.HasSuffix(text, "\n") {
				text += "\n"
			}
			_, err = io.WriteString(d.stdout, text)
			return err
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the item as JSON")
	return cmd
}

func newLibraryAddCmd(d deps) *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use:   "add <kind> <name>",
		Short: "Add an item, from a file or stdin",
		Long: `Add an item: a rule, workflow or note. Its text is what is on stdin, or in
--file, which attn copies. It never replaces an item: attn library edit changes
one.

A name is letters, digits, - and _, 64 at most, and a text 64 KiB at most. Keep
passwords, keys and tokens out of it.`,
		Example: `  attn library add rule scope --file scope.md
  pbpaste | attn library add workflow large-feature`,
		Args: libraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			text, err := d.addedText(file)
			if err != nil {
				return err
			}
			c, err := d.libraryClient(cmd.Context())
			if err != nil {
				return err
			}
			it, err := c.WriteLibraryItem(cmd.Context(), args[0], args[1], text, "")
			if apiErr, ok := errors.AsType[*client.APIError](err); ok && apiErr.Problem.Type == model.ProblemLibraryExists {
				return fmt.Errorf("%w: attn library edit %s %s changes it", err, args[0], args[1])
			}
			if err != nil {
				return whyNoLibrary(err)
			}
			fmt.Fprintf(d.stdout, "added the %s %s: %s\n", it.Kind, it.Name, it.Path)
			return nil
		},
	}
	cmd.Flags().StringVar(&file, "file", "", "the file whose text to add, instead of stdin")
	return cmd
}

func newLibraryEditCmd(d deps) *cobra.Command {
	return &cobra.Command{
		Use:   "edit <kind> <name>",
		Short: "Open an item in your editor",
		Long: `Open an item's file in your editor: $VISUAL, else $EDITOR, else vi. Either can
hold arguments, as in "code --wait".`,
		Example: `  attn library edit rule scope`,
		Args:    libraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !d.isTerminal() {
				return errors.New("attn library edit opens your editor in this terminal, and this isn't one")
			}
			_, it, err := d.libraryItem(cmd.Context(), args[0], args[1])
			switch {
			case err != nil:
				return err
			case it.Path == "":
				return unusable(it)
			}
			argv, err := texteditor.Command(d.getenv, it.Path)
			if err != nil {
				return err
			}
			if err := d.runEditor(cmd.Context(), argv); err != nil {
				return texteditor.Failure(argv[0], err)
			}
			return nil
		},
	}
}

func newLibraryRemoveCmd(d deps) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "remove <kind> <name>",
		Short: "Take an item out of the library",
		Long: `Take an item out of the library. It asks first, and --yes answers it. The file
isn't deleted: it moves to ~/.attn/library/.removed, where it stays until you
delete it.`,
		Example: `  attn library remove note old-idea`,
		Args:    libraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, it, err := d.libraryItem(cmd.Context(), args[0], args[1])
			switch {
			case err != nil:
				return err
			case !it.Named():
				return fmt.Errorf("%w: remove it by hand", unusable(it))
			}
			if err := d.confirm(fmt.Sprintf("The %s %s moves to the library's .removed folder. Remove it?", it.Kind, it.Name), yes, "attn library remove"); err != nil {
				return err
			}
			gone, err := c.RemoveLibraryItem(cmd.Context(), it.Kind, it.Name, it.Version)
			if err != nil {
				return err
			}
			fmt.Fprintf(d.stdout, "removed the %s %s: its file is now %s\n", it.Kind, it.Name, gone.Path)
			return nil
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "don't ask first")
	return cmd
}

// libraryArgs takes a kind and a name.
func libraryArgs(cmd *cobra.Command, args []string) error {
	if err := cobra.ExactArgs(2)(cmd, args); err != nil {
		return err
	}
	if !slices.Contains(model.LibraryKinds, args[0]) {
		return fmt.Errorf("a kind is %s, not %q", anyOf(model.LibraryKinds), args[0])
	}
	return nil
}

func (d deps) libraryClient(ctx context.Context) (*client.Client, error) {
	_, c, err := d.connect(ctx)
	return c, err
}

// libraryItem is the item kind and name are of, as the library lists it: one
// attn doesn't read has a file to open or remove all the same. Of two things of a
// name, it is the one the name leads to.
func (d deps) libraryItem(ctx context.Context, kind, name string) (*client.Client, model.LibraryItem, error) {
	c, err := d.libraryClient(ctx)
	if err != nil {
		return nil, model.LibraryItem{}, err
	}
	l, err := c.Library(ctx, "")
	if err != nil {
		return nil, model.LibraryItem{}, whyNoLibrary(err)
	}
	of := func(it model.LibraryItem) bool { return it.Kind == kind && it.Name == name }
	i := slices.IndexFunc(l.Items, func(it model.LibraryItem) bool { return of(it) && it.Named() })
	if i < 0 {
		i = slices.IndexFunc(l.Items, of)
	}
	if i < 0 {
		return nil, model.LibraryItem{}, fmt.Errorf("your library has no %s %s: attn library list shows what it has, and attn library add adds one", kind, name)
	}
	return c, l.Items[i], nil
}

func unusable(it model.LibraryItem) error {
	return fmt.Errorf("the %s %s %s", it.Kind, it.Name, textutil.OneLine(it.Problem))
}

// whyNoLibrary says of a daemon that doesn't know the library which it is.
func whyNoLibrary(err error) error {
	if apiErr, ok := errors.AsType[*client.APIError](err); ok && apiErr.Status == http.StatusNotFound {
		return errors.New("this daemon is an attn from before the library; attn daemon restart runs this one")
	}
	return err
}

// addedText is the text to add: file's, or, for "", what is on stdin.
func (d deps) addedText(file string) (string, error) {
	from, name := d.stdin, "stdin"
	switch {
	case file != "":
		f, err := os.Open(file)
		if err != nil {
			return "", err
		}
		defer f.Close()
		from, name = f, file
	case d.inTerminal():
		return "", usageError{errors.New("give the text on stdin, or name its file with --file")}
	}
	b, err := io.ReadAll(io.LimitReader(from, maxAdded))
	switch {
	case err != nil:
		return "", fmt.Errorf("read %s: %w", name, err)
	case strings.TrimSpace(string(b)) == "":
		return "", fmt.Errorf("%s has no text to add", name)
	}
	return string(b), nil
}

func printLibrary(w io.Writer, l model.Library, now time.Time) error {
	if len(l.Items) == 0 {
		if l.Search != "" {
			fmt.Fprintf(w, "nothing in the library holds %q\n", l.Search)
		} else {
			fmt.Fprintf(w, "no rules, workflows or notes yet: attn library add adds one, and so does a markdown file in rules, workflows or notes in %s\n", l.Dir)
		}
	} else {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "KIND\tNAME\tTITLE\tCHANGED\tABOUT")
		for _, it := range l.Items {
			about := it.About
			if it.Problem != "" {
				about = "⚠ " + it.Problem
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", it.Kind, textutil.OneLine(it.Name), ansi.Truncate(textutil.OneLine(it.Title), maxTitleCells, "…"),
				model.FormatSince(now.Sub(it.ChangedAt)), ansi.Truncate(textutil.OneLine(about), maxAboutCells, "…"))
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	for _, p := range l.Problems {
		fmt.Fprintf(w, "⚠ %s\n", textutil.OneLine(p))
	}
	return nil
}
