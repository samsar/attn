package cmd

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/state"
)

func newKeysCmd(d deps) *cobra.Command {
	var asJSON, plain, free bool
	cmd := &cobra.Command{
		Use:   "keys",
		Short: "List the board's keys, view by view, yours from config.yaml marked",
		Long: `List every key the board takes, view by view: the board, Archived, an agent's
view, and the keys (?). Each binding is named as config.yaml's keys: names it,
and keys of yours are marked, with their defaults. A key bound twice in one
view is marked; then the mouse (config.yaml's mouse:, wheel by default), the
theme (theme:, auto by default), where tmux's status line shows in the
terminals showing the agents attn hosts (status_line:, on by default) and how
much the board's screens show (view:, zen by default); and
when config.yaml, as saved, has problems, they are listed: the keys and
settings shown are then the ones attn last read well. --free lists, instead, the keys still free in each view.
--plain prints one tab-separated line per key: view, key, name, and yours,
default or always (a reserved key); with --free, view and key. --json prints
them as the API serves them.

Change them in config.yaml, in the attn home:

  keys:
    archived: A
    done: ctrl+d
    move_down: [j, down]
  mouse: wheel       # or on, or off
  theme: auto        # or dark, or light
  status_line: on    # or board (the board's own terminal alone), or off
  view: zen          # or full (every hint, three-line cards, the usage always)

or from the board: its keys (?), select one, press r, then the new key; its
command palette (: or ctrl+k) for the mouse, the theme and the status line;
its zen key (ctrl+z) for the view.
attn keys check checks a file without loading it.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			_, c, err := d.connect(ctx)
			if err != nil {
				return err
			}
			km, err := c.Keys(ctx)
			if apiErr, ok := errors.AsType[*client.APIError](err); ok && apiErr.Status == http.StatusNotFound {
				return errors.New("this daemon is an attn from before your keys, and serves none (attn daemon restart runs this one)")
			}
			if err != nil {
				return err
			}
			switch {
			case free && asJSON:
				return printJSON(d.stdout, freeByView(km.Bindings))
			case free && plain:
				printFreePlain(d.stdout, km.Bindings)
				return nil
			case free:
				return printFree(d.stdout, km.Bindings)
			case asJSON:
				return printJSON(d.stdout, km)
			case plain:
				printKeysPlain(d.stdout, km)
				return nil
			}
			return printKeys(d.stdout, km, d.now())
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the keys as JSON")
	cmd.Flags().BoolVar(&plain, "plain", false, "print one tab-separated line per key")
	cmd.Flags().BoolVar(&free, "free", false, "list the keys still free in each view")
	cmd.MarkFlagsMutuallyExclusive("json", "plain")
	cmd.AddCommand(newKeysCheckCmd(d))
	return cmd
}

func newKeysCheckCmd(d deps) *cobra.Command {
	return &cobra.Command{
		Use:   "check [file]",
		Short: "Check a config.yaml without loading it: every problem, with its line",
		Long: `Check a config.yaml's keys and settings without loading them: file, or the attn
home's config.yaml. Every problem is printed as file:line:column: problem, the
way compilers say them, so an editor can go to it: YAML attn can't read, a
name attn doesn't have, a key it doesn't take, a reserved key (ctrl+c always
quits, esc always goes back), a key bound twice in one view, a mouse other
than wheel, on or off, a theme other than auto, dark or light, a
status_line other than on, board or off, a view other than zen or full, and
a harnesses: that names a harness attn doesn't run, or a path that isn't
absolute. It exits 1 on any. It never starts the daemon, which reloads the
home's file itself as you save it (and takes harnesses: at attn daemon
restart).`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			path, given := "", len(args) == 1
			if given {
				path = args[0]
			} else {
				h, err := home.Resolve()
				if err != nil {
					return err
				}
				path = h.Config()
			}
			exists, s, problems := config.Check(path, keys.Defaults(state.Actions()))
			switch {
			case !exists && given:
				return fmt.Errorf("there is no %s", path)
			case !exists:
				fmt.Fprintf(d.stdout, "%s: none yet, so attn takes its defaults (its keys, mouse: %s, theme: %s, status_line: %s and view: %s)\n",
					path, model.MouseWheel, model.ThemeAuto, model.StatusLineOn, model.ViewZen)
				return nil
			case len(problems) > 0:
				for _, p := range problems {
					fmt.Fprintln(d.stdout, located(path, p))
				}
				return exitCode(exitFailure)
			}
			fmt.Fprintf(d.stdout, "%s: ok, %s, mouse: %s, theme: %s, status_line: %s and view: %s\n", path, yoursWords(s.Bindings), s.Mouse, s.Theme,
				s.StatusLine, s.View)
			return nil
		},
	}
}

// located formats p as compilers do: file:line:column: problem.
func located(path string, p model.ConfigProblem) string {
	at := path
	if p.Line > 0 {
		at += fmt.Sprintf(":%d", p.Line)
	}
	if p.Column > 0 {
		at += fmt.Sprintf(":%d", p.Column)
	}
	return at + ": " + p.Message
}

func yoursWords(bindings []model.Binding) string {
	n := 0
	for _, b := range bindings {
		if b.Yours {
			n++
		}
	}
	switch n {
	case 0:
		return "with no keys of yours"
	case 1:
		return "1 binding with keys of yours"
	}
	return fmt.Sprintf("%d bindings with keys of yours", n)
}

// printKeys prints each view's bindings with their keys, yours marked with
// their defaults and shared keys flagged, then the reserved keys, mouse,
// theme and status line (omitted by older daemons), and their source.
func printKeys(w io.Writer, km model.KeyMap, now time.Time) error {
	var b strings.Builder
	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	conflicts := keys.Conflicts(km.Bindings)
	for i, v := range keys.Views {
		if i > 0 {
			fmt.Fprintln(tw)
		}
		fmt.Fprintln(tw, strings.ToUpper(keys.ViewWords(v)))
		for _, b := range keys.In(km.Bindings, v) {
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", keysText(b.Keys), b.Name, b.Label, bindingNote(b, v, conflicts))
		}
		for _, r := range km.Reserved {
			fmt.Fprintf(tw, "  %s\t\t%s\talways\n", r.Key, r.Label)
		}
	}
	fmt.Fprintln(tw)
	if km.Mouse != "" {
		fmt.Fprintf(tw, "mouse: %s\n", km.Mouse)
	}
	if km.Theme != "" {
		fmt.Fprintf(tw, "theme: %s\n", km.Theme)
	}
	if km.StatusLine != "" {
		fmt.Fprintf(tw, "status_line: %s\n", km.StatusLine)
	}
	if km.View != "" {
		fmt.Fprintf(tw, "view: %s\n", km.View)
	}
	fmt.Fprintln(tw, configWords(km.Config, now))
	for _, p := range km.Config.Problems {
		fmt.Fprintf(tw, "  %s\n", p)
	}
	if n := km.Config.MoreProblems; n > 0 {
		fmt.Fprintf(tw, "  and %d more: attn keys check lists every one\n", n)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	return writeTrimmed(w, b.String())
}

// writeTrimmed drops the trailing blanks a tabwriter pads empty last cells
// with.
func writeTrimmed(w io.Writer, text string) error {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " ")
	}
	_, err := io.WriteString(w, strings.Join(lines, "\n"))
	return err
}

// keysText joins keys as the CLI names them; – for none.
func keysText(ks []string) string {
	if len(ks) == 0 {
		return "–"
	}
	return strings.Join(ks, " ")
}

func bindingNote(b model.Binding, v model.KeyView, conflicts []keys.Conflict) string {
	var notes []string
	if b.Yours {
		notes = append(notes, "yours; "+keysText(b.Defaults)+" by default")
	}
	for _, c := range conflicts {
		if !slices.Contains(c.Views, v) || !slices.ContainsFunc(c.Bindings, func(o model.Binding) bool { return o.Name == b.Name }) {
			continue
		}
		var others []string
		for _, o := range c.Bindings {
			if o.Name != b.Name {
				others = append(others, o.Label)
			}
		}
		notes = append(notes, fmt.Sprintf("⚠ %s is %s's too", c.Key, strings.Join(others, " and ")))
	}
	return strings.Join(notes, " · ")
}

// configWords says where the keys come from, or why config.yaml as saved
// isn't in use.
func configWords(c model.ConfigFile, now time.Time) string {
	switch {
	case len(c.Problems) > 0:
		return fmt.Sprintf("⚠ %s, as saved, has %s, so the keys and settings above are the ones attn last read well:", c.Path, count(c.ProblemCount(), "problem"))
	case !c.Exists:
		return c.Path + ": none yet, so these are attn's default keys"
	}
	return fmt.Sprintf("%s: %s of yours, read %s ago", c.Path, count(c.Yours, "binding"), model.FormatSince(now.Sub(c.ReadAt)))
}

// printKeysPlain prints one tab-separated line per key: view, key, name,
// and yours, default or always.
func printKeysPlain(w io.Writer, km model.KeyMap) {
	for _, v := range keys.Views {
		for _, b := range keys.In(km.Bindings, v) {
			source := "default"
			if b.Yours {
				source = "yours"
			}
			for _, k := range b.Keys {
				fmt.Fprintln(w, strings.Join([]string{string(v), k, b.Name, source}, "\t"))
			}
		}
		for _, r := range km.Reserved {
			fmt.Fprintln(w, strings.Join([]string{string(v), r.Key, strings.ToLower(r.Label), "always"}, "\t"))
		}
	}
}

func freeByView(bindings []model.Binding) map[model.KeyView][]string {
	out := map[model.KeyView][]string{}
	for _, v := range keys.Views {
		out[v] = keys.Free(bindings, v)
	}
	return out
}

func printFree(w io.Writer, bindings []model.Binding) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for i, v := range keys.Views {
		if i > 0 {
			fmt.Fprintln(tw)
		}
		fmt.Fprintln(tw, strings.ToUpper(keys.ViewWords(v)))
		byKind := map[string][]string{}
		for _, k := range keys.Free(bindings, v) {
			byKind[kindOf(k)] = append(byKind[kindOf(k)], k)
		}
		for _, kind := range []string{"letters", "capitals", "digits", "symbols", "named", "ctrl"} {
			if ks := byKind[kind]; len(ks) > 0 {
				fmt.Fprintf(tw, "  %s\t%s\n", kind, strings.Join(ks, " "))
			}
		}
	}
	return tw.Flush()
}

// kindOf groups keys for --free.
func kindOf(k string) string {
	switch c := k[0]; {
	case strings.HasPrefix(k, "ctrl+"):
		return "ctrl"
	case len(k) > 1:
		return "named"
	case c >= 'a' && c <= 'z':
		return "letters"
	case c >= 'A' && c <= 'Z':
		return "capitals"
	case c >= '0' && c <= '9':
		return "digits"
	}
	return "symbols"
}

// printFreePlain prints one tab-separated line per free key: view, key.
func printFreePlain(w io.Writer, bindings []model.Binding) {
	for _, v := range keys.Views {
		for _, k := range keys.Free(bindings, v) {
			fmt.Fprintln(w, string(v)+"\t"+k)
		}
	}
}
