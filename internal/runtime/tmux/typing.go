package tmux

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// attn types to the chief's desk by itself, so it must know that nothing of
// yours waits there: what is typed at a prompt and not sent is the program's
// own, which tmux can't tell attn. So tmux notes it (Spec.Typing), from the keys
// alone and none of what they were: the first key since the last Enter marks the
// run (draftOption), and Enter takes the mark off and notes when it was pressed
// (enterOption). Whether that Enter sent the prompt, rather than begin a line in
// it, is the caller's to know: the program's hooks say when it took one
// (Rest.Prompted). Where attn can't tell, it takes it that something is typed.

const (
	// restTable is the key table of a terminal that typed nothing since its last
	// Enter, or since it came to show the run, and typeTable of one that did.
	restTable, typeTable = "attn-rest", "attn-type"
	// watchOption is on a run whose keys are noted so; draftOption while
	// something may be typed at its prompt; and enterOption is when Enter was last
	// pressed there after something was, in Unix seconds.
	watchOption, draftOption, enterOption = "@attn_typing", "@attn_draft", "@attn_enter"
	// ownOption is when attn last typed there itself (SendAtRest), in Unix
	// milliseconds: until the program says it took a prompt since, that may be
	// there still.
	ownOption = "@attn_own"
	// restFormat reads a run's pane as sendFormat does, whether it is in one of
	// tmux's own modes, and the options above; clientFormat a terminal showing it.
	restFormat   = "#{" + runOption + "}|#{session_attached}|#{bracket_paste_flag}|#{pane_in_mode}|#{" + watchOption + "}|#{" + draftOption + "}|#{" + enterOption + "}|#{" + ownOption + "}"
	clientFormat = "#{client_tty}|#{client_key_table}|#{client_activity}"
	// untouchedFormat says that no key was typed at a run's prompt since its last
	// Enter, and that its program still takes what attn typed there.
	untouchedFormat = "#{&&:#{==:#{" + draftOption + "},},#{&&:#{==:#{bracket_paste_flag},1},#{==:#{pane_in_mode},0}}}"
)

// ErrTyped means that something may be typed at the run's prompt that wasn't
// sent, which what attn types would go with.
var ErrTyped = errors.New("something may be typed at its prompt")

// Rest is what a run's prompt is at rest by: Prompted, when its program last took
// a prompt, as its hooks said (zero for never), and Quiet, how long a terminal
// showing it has had no key.
type Rest struct {
	Prompted time.Time
	Quiet    time.Duration
}

// noteTyping is the commands that have tmux note what is typed at run id's
// prompt, which is empty now. Only a tmux that tells whether a program takes a
// paste does, which attn types to no other: an older one is left as it is, where
// restTable without typeTable for the session's own would lose keys.
func noteTyping(id string) []string {
	target := paneTarget(id)
	entered := "set-option -F " + enterOption + " '#{client_activity}' ; set-option -u " + draftOption
	args := make([]string, 0, 80)
	args = append(args,
		";", "set-option", "-t", target, watchOption, "1",
		";", "set-option", "-u", "-t", target, draftOption,
		";", "set-option", "-u", "-t", target, enterOption,
		";", "set-option", "-u", "-t", target, ownOption,
		";", "if-shell", "-F", "-t", target, "#{!=:#{bracket_paste_flag},}",
		"set-hook -t '"+target+"' client-session-changed 'switch-client -T "+restTable+"' ; set-option -t '"+target+"' key-table "+typeTable,
	)
	for _, b := range []struct{ table, key, command string }{
		{typeTable, "C-\\", "detach-client"},
		{typeTable, "Enter", "send-keys Enter ; " + entered + " ; switch-client -T " + restTable},
		{restTable, "C-\\", "detach-client"},
		{restTable, "Enter", "send-keys Enter ; if-shell -F '#{" + draftOption + "}' { " + entered + " } ; switch-client -T " + restTable},
		{restTable, "PageUp", "send-keys PageUp ; switch-client -T " + restTable},
		{restTable, "PageDown", "send-keys PageDown ; switch-client -T " + restTable},
		// With no key named, send-keys passes on the one pressed, as it came.
		{restTable, "Any", "send-keys ; set-option " + draftOption + " 1 ; switch-client -T " + typeTable},
	} {
		args = append(args, ";", "bind-key", "-T", b.table, b.key, b.command)
	}
	return args
}

// showing is a terminal that shows a run: its tty, the key table it is in, and
// when it last had a key.
type showing struct {
	tty, table string
	key        time.Time
}

// typing is what tmux noted of a run's prompt.
type typing struct {
	attached     bool
	paste        string
	mode         bool
	watched      bool
	draft        bool
	entered, own time.Time
	terminals    []showing
}

// typing reads what tmux noted of run id's prompt.
func (s *Server) typing(ctx context.Context, bin, id string) (typing, error) {
	out, err := s.tmux(ctx, bin, "display-message", "-p", "-t", paneTarget(id), restFormat, ";", "list-clients", "-t", sessionTarget(id), "-F", clientFormat)
	if err != nil {
		return typing{}, fmt.Errorf("look at run %s in attn's tmux: %w", id, err)
	}
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	f := strings.Split(lines[0], "|")
	if len(f) != 8 || f[0] != id {
		return typing{}, fmt.Errorf("%w: %s", ErrNoSession, id)
	}
	t := typing{attached: f[1] != "0", paste: f[2], mode: f[3] != "0", watched: f[4] != "", draft: f[5] != ""}
	if at, _ := strconv.ParseInt(f[6], 10, 64); at > 0 {
		t.entered = time.Unix(at, 0)
	}
	if at, _ := strconv.ParseInt(f[7], 10, 64); at > 0 {
		t.own = time.UnixMilli(at)
	}
	for _, line := range lines[1:] {
		c := strings.Split(line, "|")
		if len(c) != 3 {
			return typing{}, fmt.Errorf("look at the terminals showing run %s: tmux said %q", id, line)
		}
		at, err := strconv.ParseInt(c[2], 10, 64)
		if err != nil {
			return typing{}, fmt.Errorf("look at the terminals showing run %s: tmux said %q", id, line)
		}
		t.terminals = append(t.terminals, showing{tty: c[0], table: c[1], key: time.Unix(at, 0)})
	}
	return t, nil
}

// empty reports whether t's run surely has nothing typed at its prompt, whose
// program last took one at prompted.
func (t typing) empty(prompted time.Time) bool {
	switch {
	case !t.watched, t.draft, t.entered.After(prompted), t.own.After(prompted):
		return false
	}
	for _, c := range t.terminals {
		if c.table != restTable {
			return false
		}
	}
	return true
}

// lastKey is when a terminal showing t's run last had a key; zero for none.
func (t typing) lastKey() time.Time {
	var last time.Time
	for _, c := range t.terminals {
		if c.key.After(last) {
			last = c.key
		}
	}
	return last
}

// atRest says why t's run id isn't at rest, nil where it is.
func (t typing) atRest(id string, rest Rest, now time.Time) error {
	switch {
	case t.paste == "":
		return fmt.Errorf("%w to type: that needs tmux %s or later, the first to say whether a program is taking a paste", ErrTooOld, pasteVersion)
	case t.attached && now.Sub(t.lastKey()) < rest.Quiet:
		return fmt.Errorf("%w: run %s", ErrAttached, id)
	case !t.empty(rest.Prompted):
		return fmt.Errorf("%w: run %s", ErrTyped, id)
	case t.paste != "1", t.mode:
		return fmt.Errorf("%w: run %s", ErrNotReady, id)
	}
	return nil
}

// AtRest says why what attn types at run id's prompt now could go with words of
// yours, or answer something else: a terminal showing it had a key within
// rest.Quiet (ErrAttached), something may be typed there (ErrTyped), or it takes no
// paste (ErrNotReady). It returns nil where nothing says so.
func (s *Server) AtRest(ctx context.Context, id string, rest Rest) error {
	_, t, err := s.looked(ctx, id)
	if err != nil {
		return err
	}
	return t.atRest(id, rest, time.Now())
}

// SendAtRest is Send for a run at rest, whose prompt a terminal may show: it looks
// before the paste, and has tmux look again as it presses Enter. An error wrapping
// ErrNoEnter left the text there, unsent, one wrapping ErrMaybeTyped may have sent
// it, and any other typed nothing.
func (s *Server) SendAtRest(ctx context.Context, id, text string, rest Rest) error {
	if !isText(text) {
		return ErrNotText
	}
	bin, t, err := s.looked(ctx, id)
	if err == nil {
		err = t.atRest(id, rest, time.Now())
	}
	if err != nil {
		return err
	}
	// Before the paste, so that it stands if attn ends midway.
	own := []string{"set-option", "-t", paneTarget(id), ownOption, strconv.FormatInt(time.Now().UnixMilli(), 10)}
	if _, err := s.tmux(ctx, bin, own...); err != nil {
		return fmt.Errorf("mark run %s in attn's tmux: %w", id, err)
	}
	if err := s.paste(ctx, bin, id, text); err != nil {
		if !errors.Is(err, ErrMaybeTyped) {
			_, uerr := s.tmux(ctx, bin, "set-option", "-u", "-t", paneTarget(id), ownOption)
			err = errors.Join(err, uerr)
		}
		return err
	}
	settle := time.NewTimer(submitSettle)
	defer settle.Stop()
	select {
	case <-ctx.Done():
		return fmt.Errorf("%w: run %s has the text, not Enter: %w", ErrNoEnter, id, ctx.Err())
	case <-settle.C:
	}
	return s.enterIf(ctx, bin, id, untouchedFormat)
}

// Empty reports whether run id surely has nothing typed at its prompt, whose
// program last took one at prompted, and no terminal had a key since.
func (s *Server) Empty(ctx context.Context, id string, prompted, since time.Time) (bool, error) {
	_, t, err := s.looked(ctx, id)
	return err == nil && t.empty(prompted) && !t.lastKey().After(since), err
}

// Answered takes in that what run id's program asked was answered by since, its
// prompt being empty before it asked: the keys until then were the answer, not
// words at its prompt. It does nothing where one came after, or no terminal shows
// the run any more, as tmux can't tell then.
func (s *Server) Answered(ctx context.Context, id string, since time.Time) error {
	bin, t, err := s.looked(ctx, id)
	if err != nil || len(t.terminals) == 0 || t.lastKey().After(since) {
		return err
	}
	args := []string{"set-option", "-u", "-t", paneTarget(id), draftOption, ";", "set-option", "-u", "-t", paneTarget(id), enterOption}
	return s.restAll(ctx, bin, id, t.terminals, args)
}

// looked is what tmux noted of run id's prompt, and the tmux to go on with.
func (s *Server) looked(ctx context.Context, id string) (bin string, _ typing, _ error) {
	if !runIDPattern.MatchString(id) {
		return "", typing{}, fmt.Errorf("%w: %q", ErrNoSession, id)
	}
	if !s.alive(ctx) {
		return "", typing{}, noServer(ctx)
	}
	c, err := s.client(ctx)
	if err != nil {
		return "", typing{}, err
	}
	t, err := s.typing(ctx, c.Path, id)
	return c.Path, t, err
}

// restAll runs args, and puts each of the terminals in the table of one that
// typed nothing.
func (s *Server) restAll(ctx context.Context, bin, id string, terminals []showing, args []string) error {
	for _, c := range terminals {
		args = append(args, ";", "switch-client", "-c", c.tty, "-T", restTable)
	}
	if _, err := s.tmux(ctx, bin, args...); err != nil {
		return fmt.Errorf("note that nothing is typed at the prompt of run %s: %w", id, err)
	}
	return nil
}
